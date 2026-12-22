//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTeamUsageBillingSettlesOnceAndUsesDissolutionOwner(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	repo := NewUsageBillingRepository(client, integrationDB)
	owner := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 20})
	member := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash", Balance: 10})
	group := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString()})
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.SettingKeyTeamsEnabled)
	})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: member.ID, Key: uuid.NewString(), Name: "team"})
	var teamID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO teams (owner_user_id,name,balance,daily_limit_usd,daily_usage_usd,daily_window_start,team_payment_enabled)
		VALUES ($1,'billing',10,2,99,NOW()-INTERVAL '25 hours',TRUE) RETURNING id`, owner.ID).Scan(&teamID))
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO team_members(team_id,user_id,quota_limit) VALUES ($1,$2,3)`, teamID, member.ID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1,group_id=$3,team_key_hash=$4 WHERE id=$2`, teamID, key.ID, group.ID, "original-digest")
	require.NoError(t, err)
	payerKey := &service.APIKey{TeamID: &teamID, ID: key.ID, UserID: member.ID, GroupID: &group.ID, TeamKeyHash: "rotated"}
	require.ErrorIs(t, repo.CheckTeamBillingAdmission(ctx, payerKey, 0, "", nil), service.ErrTeamForbidden)
	payerKey.TeamKeyHash = "original-digest"
	admission, lateAdmission, unused := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{lateAdmission, unused} {
		require.NoError(t, repo.CheckTeamBillingAdmission(ctx, payerKey, 0, id, nil))
	}
	require.NoError(t, repo.DiscardUnbilledTeamAdmission(ctx, unused))
	require.NoError(t, repo.CheckTeamBillingAdmission(ctx, payerKey, 2, admission, nil), "expired day must reset for exact-limit charge")
	account := mustCreateAccount(t, client, &service.Account{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
	reqID := uuid.NewString()
	log := &service.UsageLog{RequestID: reqID, UserID: member.ID, APIKeyID: key.ID, AccountID: account.ID,
		GroupID: &group.ID, TeamID: &teamID, Model: "team-model", TotalCost: 1.5, ActualCost: 2}
	cmd := &service.UsageBillingCommand{RequestID: reqID, APIKeyID: key.ID, UserID: member.ID, AccountID: account.ID,
		TeamID: &teamID, BalanceCost: 2, TeamUsageTotalCost: 1.5, TeamAdmissionID: admission, TeamUsageLog: log}
	log.UserID = owner.ID
	_, err = repo.Apply(ctx, cmd)
	require.ErrorIs(t, err, service.ErrTeamUsageBillingUnavailable)
	log.UserID = member.ID
	result, err := repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Nil(t, result.PayerUserID)
	result, err = repo.Apply(ctx, cmd)
	require.NoError(t, err)
	require.False(t, result.Applied)
	balance, err := repo.GetTeamBalance(ctx, teamID)
	require.NoError(t, err)
	require.Equal(t, 8.0, balance)
	var logCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_logs WHERE request_id=$1 AND api_key_id=$2 AND team_id=$3 AND actual_cost=2`, reqID, key.ID, teamID).Scan(&logCount))
	require.Equal(t, 1, logCount)
	require.ErrorIs(t, repo.CheckTeamBillingAdmission(ctx, payerKey, 0, "", nil), service.ErrTeamBudgetExceeded)
	var daily, monthly, used float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT daily_usage_usd,monthly_usage_usd,quota_used FROM teams JOIN team_members ON teams.id=team_members.team_id WHERE teams.id=$1`, teamID).Scan(&daily, &monthly, &used))
	require.Equal(t, []float64{2, 2, 2}, []float64{daily, monthly, used})

	_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET balance=0,deleted_at=NOW() WHERE id=$1`, teamID)
	require.NoError(t, err)
	late := &service.UsageBillingCommand{RequestID: uuid.NewString(), APIKeyID: key.ID, UserID: member.ID, TeamID: &teamID, BalanceCost: 3, TeamAdmissionID: unused}
	_, err = repo.Apply(ctx, late)
	require.ErrorIs(t, err, service.ErrTeamUsageBillingUnavailable)
	late.TeamAdmissionID = lateAdmission
	late.AccountID = account.ID
	late.TeamUsageLog = &service.UsageLog{TeamID: &teamID, UserID: member.ID, AccountID: account.ID, APIKeyID: key.ID, RequestID: late.RequestID, Model: "team-model", ActualCost: 3, StudioChargeRef: "owner"}
	result, err = repo.Apply(ctx, late)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Equal(t, &owner.ID, result.PayerUserID)
	studioReceipts(t, teamID, "owner", 0)
	result, err = repo.Apply(ctx, late)
	require.NoError(t, err)
	require.False(t, result.Applied)
	for _, want := range []struct {
		id      int64
		balance float64
	}{{owner.ID, 17}, {member.ID, 10}} {
		var actual float64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, want.id).Scan(&actual))
		require.Equal(t, want.balance, actual)
	}
	var actorUserID, apiKeyID int64
	var proof string
	var payerUserID sql.NullInt64
	var amount float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT actor_user_id,payer_user_id,api_key_id,amount,admission_id FROM team_wallet_ledger WHERE team_id=$1 AND request_id=$2`, teamID, late.RequestID).Scan(&actorUserID, &payerUserID, &apiKeyID, &amount, &proof))
	require.Equal(t, member.ID, actorUserID)
	require.Equal(t, sql.NullInt64{Int64: owner.ID, Valid: true}, payerUserID)
	require.Equal(t, key.ID, apiKeyID)
	require.Equal(t, -3.0, amount)
	require.Equal(t, lateAdmission, proof)
	late.RequestID = uuid.NewString()
	_, err = repo.Apply(ctx, late)
	require.ErrorIs(t, err, service.ErrTeamUsageBillingUnavailable)
}
