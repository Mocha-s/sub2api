//go:build integration

package repository

import (
	"fmt"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestVideoTaskTeamWalletLifecycle(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.Exec(`DELETE FROM settings WHERE key=$1`, service.SettingKeyTeamsEnabled)
	})
	cache := service.NewBillingCacheService(NewBillingCache(testRedis(t)), nil, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(cache.Stop)
	repo := ProvideVideoTaskSettlementRepository(integrationDB, cache)
	tasks := NewVideoTaskRepository(client, integrationDB)
	settlements := service.NewVideoTaskSettlementService(repo, tasks, nil, nil, nil, nil, nil)

	for _, mode := range []string{"释放冻结", "撤销凭据后结算并退款"} {
		t.Run(mode, func(t *testing.T) {
			f := newVideoSettlementFixture(t, false, false)
			teams := NewTeamRepository(integrationDB)
			team, _, err := teams.CreateTeamAtomic(ctx, service.TeamCreateInput{
				OwnerUserID: f.userID, Name: "Video team", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2, TeamPaymentEnabled: true,
			})
			require.NoError(t, err)
			digest := fmt.Sprintf("%064x", f.apiKeyID)
			_, err = integrationDB.ExecContext(ctx, `UPDATE teams SET balance=5 WHERE id=$1`, team.ID)
			require.NoError(t, err)
			_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1,team_key_hash=$2,team_key_prefix='team_video',rate_limit_5h=2 WHERE id=$3`, team.ID, digest, f.apiKeyID)
			require.NoError(t, err)
			group := &service.Group{ID: f.groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, SubscriptionType: service.SubscriptionTypeStandard}
			key := &service.APIKey{ID: f.apiKeyID, UserID: f.userID, TeamID: &team.ID, TeamKeyHash: digest, GroupID: &f.groupID, Group: group, Quota: 2, RateLimit5h: 2}
			cmd, err := settlements.Prepare(service.WithStudioChargeRef(ctx, "video.A"), service.VideoTaskSettlementCreateInput{
				PublicTaskID: f.publicID, RequestedModel: "video", UpstreamModel: "video",
				Params:  service.VideoTaskCreateParams{APIKey: key, User: &service.User{ID: f.userID}},
				Account: &service.Account{ID: f.accountID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey},
				Quote: service.VideoTaskQuote{
					BillingModel: "video", BillingMode: service.BillingModePerRequest, Effective: service.VideoTaskEffectiveParams{VideoCount: 1},
					UnitPriceUSD: 1, GrossCostUSD: 1, ActualCostUSD: 1, RateMultiplier: 1,
					AccountUnitPriceUSD: .5, AccountBaseCostUSD: .5, AccountCostUSD: .5, AccountRateMultiplier: 1,
				},
			})
			require.NoError(t, err)
			checkMoney := func(available, frozen, used float64) {
				t.Helper()
				var b, hold, memberUsed, keyUsed, windowUsed float64
				require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT t.balance,t.frozen_balance,m.quota_used,k.quota_used,k.usage_5h
					FROM teams t JOIN team_members m ON m.team_id=t.id JOIN api_keys k ON k.team_id=t.id AND k.user_id=m.user_id
					WHERE t.id=$1 AND k.id=$2`, team.ID, f.apiKeyID).Scan(&b, &hold, &memberUsed, &keyUsed, &windowUsed))
				require.Equal(t, []float64{available, frozen, used, used, used}, []float64{b, hold, memberUsed, keyUsed, windowUsed})
				assertUserMoney(t, f.userID, 20, 0)
			}
			result, err := repo.Reserve(ctx, cmd)
			require.NoError(t, err)
			require.True(t, result.Applied)
			require.Equal(t, &team.ID, result.Settlement.TeamID)
			checkMoney(4, 1, 1)
			studioReceipts(t, team.ID, "video.A", 0)
			cmd.Admission.StudioChargeRef = "changed"
			_, err = repo.Reserve(ctx, cmd)
			require.ErrorIs(t, err, service.ErrVideoTaskSettlementIntegrity)
			cmd.Admission.StudioChargeRef = "video.A"
			result, err = repo.Reserve(ctx, cmd)
			require.NoError(t, err)
			require.False(t, result.Applied)

			if mode == "释放冻结" {
				require.NoError(t, settlements.FailAndRelease(ctx, f.publicID, nil))
				checkMoney(5, 0, 0)
				return
			}
			_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET deleted_at=now() WHERE id=$1`, f.apiKeyID)
			require.NoError(t, err)
			markVideoTaskProviderAccepted(t, f.publicID)
			capture := &service.VideoTaskSettlementCaptureCommand{PublicTaskID: f.publicID}
			result, err = repo.Capture(ctx, capture)
			require.NoError(t, err)
			require.True(t, result.Applied)
			result, err = repo.Capture(ctx, capture)
			require.NoError(t, err)
			require.False(t, result.Applied)
			checkMoney(4, 0, 1)
			require.Equal(t, 1.0, studioReceipts(t, team.ID, "video.A", 1)[0].ActualCost)
			_, err = teams.DissolveTeamAtomic(ctx, team.ID, f.userID, "before-provider-completion", nil)
			require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)

			_, err = integrationDB.ExecContext(ctx, `UPDATE video_tasks SET status='failed' WHERE public_task_id=$1`, f.publicID)
			require.NoError(t, err)
			_, err = teams.DissolveTeamAtomic(ctx, team.ID, f.userID, "before-refund", nil)
			require.ErrorIs(t, err, service.ErrTeamFrozenBalanceNonZero)
			refund := &service.VideoTaskSettlementRefundCommand{PublicTaskID: f.publicID, Reason: "upstream failed"}
			result, err = repo.RefundFailed(ctx, refund)
			require.NoError(t, err)
			require.True(t, result.Applied)
			result, err = repo.RefundFailed(ctx, refund)
			require.NoError(t, err)
			require.False(t, result.Applied)
			checkMoney(5, 0, 0)
			require.Equal(t, 1.0, studioReceipts(t, team.ID, "video.A", 1)[0].RefundedCost)
		})
	}
}
