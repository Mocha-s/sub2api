//go:build integration

package repository

import (
	"context"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestBatchImageTeamWalletCancellationAndSettlement(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	f := newVideoSettlementFixture(t, false, false)
	team, _, err := NewTeamRepository(integrationDB).CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: f.userID, Name: "Batch team", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2, TeamPaymentEnabled: true,
	})
	require.NoError(t, err)
	hash := strings.Repeat("b", 64)
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1,team_key_hash=$2,team_key_prefix='team_batch' WHERE id=$3`, team.ID, hash, f.apiKeyID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET balance=5 WHERE id=$1`, team.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.Exec(`DELETE FROM settings WHERE key=$1`, service.SettingKeyTeamsEnabled)
	})
	cache := service.NewBillingCacheService(NewBillingCache(testRedis(t)), nil, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(cache.Stop)
	repo := ProvideBatchImageRepository(integrationDB, cache)
	amount := 2.0
	create := func() *service.BatchImageJob {
		t.Helper()
		job, err := repo.CreateBatchImageJob(service.WithStudioChargeRef(ctx, "batch.C"), service.CreateBatchImageJobParams{
			BatchID: "batch_" + uuid.NewString(), UserID: f.userID, APIKeyID: &f.apiKeyID, GroupID: &f.groupID,
			AccountID: &f.accountID, TeamID: &team.ID, TeamKeyHash: hash,
			Provider: service.BatchImageProviderGeminiAPI, Model: "gemini-2.5-flash-image", Status: service.BatchImageJobStatusCreated,
			ItemCount: 2, EstimatedCost: amount, HoldAmount: &amount, BillableUnitPrice: 1,
		})
		require.NoError(t, err)
		return job
	}
	checkMoney := func(available, frozen, used float64) {
		t.Helper()
		var b, hold, quota float64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT t.balance,t.frozen_balance,m.quota_used FROM teams t JOIN team_members m ON m.team_id=t.id WHERE t.id=$1 AND m.user_id=$2`, team.ID, f.userID).Scan(&b, &hold, &quota))
		require.Equal(t, []float64{available, frozen, used}, []float64{b, hold, quota})
		assertUserMoney(t, f.userID, 20, 0)
	}
	cancelled := create()
	checkMoney(3, 2, 2)
	require.NoError(t, repo.TransitionBatchImageJobStatus(ctx, cancelled.BatchID, service.BatchImageJobStatusCancelled, service.BatchImageTransitionOptions{}))
	checkMoney(5, 0, 0)

	job := create()
	checkMoney(3, 2, 2)
	for _, status := range []string{service.BatchImageJobStatusSubmitted, service.BatchImageJobStatusIndexing, service.BatchImageJobStatusSettling} {
		require.NoError(t, repo.TransitionBatchImageJobStatus(ctx, job.BatchID, status, service.BatchImageTransitionOptions{}))
	}
	_, err = integrationDB.ExecContext(ctx, `UPDATE batch_image_jobs SET success_count=1,fail_count=1 WHERE batch_id=$1`, job.BatchID)
	require.NoError(t, err)
	job, err = repo.GetBatchImageJobByBatchID(ctx, job.BatchID)
	require.NoError(t, err)
	settle := service.MarkBatchImageJobSettledParams{BatchID: job.BatchID, ActualCost: 1, ManifestHash: service.BuildBatchImageSettlementManifestHash(job)}
	require.NoError(t, repo.MarkBatchImageJobSettled(ctx, settle))
	require.ErrorIs(t, repo.MarkBatchImageJobSettled(ctx, settle), service.ErrBatchImageAlreadySettled)
	checkMoney(4, 0, 1)
	require.Equal(t, 1.0, studioReceipts(t, team.ID, "batch.C", 1)[0].ActualCost)

	refund := &service.MediaUsageRefundCommand{RequestID: service.BatchImageCaptureRequestID(job.BatchID), APIKeyID: f.apiKeyID, Scope: "image", RequestedUnits: 1}
	result, err := NewUsageBillingRepository(client, integrationDB).RefundMediaUsage(ctx, refund)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Equal(t, &team.ID, result.TeamID)
	checkMoney(5, 0, 0)
	require.Equal(t, 1.0, studioReceipts(t, team.ID, "batch.C", 1)[0].RefundedCost)
}
