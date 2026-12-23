//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func canvasQuoteFixture(t *testing.T, subscription bool) *service.CanvasVideoQuote {
	t.Helper()
	f := newVideoSettlementFixture(t, subscription, false)
	src := mustCreateGroup(t, testEntClient(t), &service.Group{Name: "canvas-source-" + uuid.NewString(), Platform: service.PlatformOpenAI})
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := integrationDB.Exec(query, args...)
		require.NoError(t, err)
	}
	subType := service.SubscriptionTypeStandard
	if subscription {
		subType = service.SubscriptionTypeSubscription
	}
	exec(`UPDATE groups SET is_exclusive=true,allow_video_generation=true,subscription_type=$2 WHERE id=$1`, f.groupID, subType)
	exec(`UPDATE groups SET allow_video_generation=true WHERE id=$1`, src.ID)
	exec(`UPDATE account_groups SET group_id=$2 WHERE account_id=$1`, f.accountID, src.ID)
	exec(`INSERT INTO user_allowed_groups(user_id,group_id) VALUES ($1,$2)`, f.userID, f.groupID)
	channel := func(group int64) int64 {
		t.Helper()
		var id int64
		require.NoError(t, integrationDB.QueryRow(`INSERT INTO channels(name) VALUES ($1) RETURNING id`, uuid.NewString()).Scan(&id))
		exec(`INSERT INTO channel_groups(channel_id,group_id) VALUES ($1,$2)`, id, group)
		return id
	}
	saleID, srcID := channel(f.groupID), channel(src.ID)
	policy := json.RawMessage(`{"families":[{"family":"seedance-2.0","balanced_min_success_rate":90,"economy_max_usd":3,"billing_mode":"per_request","sales_pricing":{"tiers":[{"tier_label":"480p","price_usd":1.25,"reference_price_usd":1.25},{"tier_label":"720p","price_usd":1.25,"reference_price_usd":1.25},{"tier_label":"1080p","price_usd":1.25,"reference_price_usd":1.25}]}}]}`)
	exec(`UPDATE channels SET source_group_id=$2,features_config=jsonb_build_object('canvas_video',$3::jsonb) WHERE id=$1`, saleID, src.ID, []byte(policy))
	return &service.CanvasVideoQuote{ID: "cq_" + uuid.NewString(), Scope: service.CanvasVideoScope{UserID: f.userID, APIKeyID: f.apiKeyID, SalesGroupID: f.groupID, ChannelID: saleID}, SourceGroupID: src.ID, SourceChannelID: srcID, Family: "seedance-2.0", Policy: policy, Model: "canvas-model", Strategy: "fixed", Fingerprint: "frozen-fingerprint", Price: 1.25, ExpiresAt: time.Now().Add(time.Minute), Candidates: []service.CanvasVideoCandidate{{AccountID: f.accountID, Platform: service.PlatformOpenAI, Adapter: "openai", SourceModel: "source-video", MappedModel: "mapped-video", UpstreamModel: "upstream-video", Payload: json.RawMessage(`{"prompt":"hello"}`), Quote: service.VideoTaskQuote{BillingModel: "source-video", BillingMode: service.BillingModePerRequest, RateMultiplier: 1, AccountRateMultiplier: 1, UnitPriceUSD: .5, GrossCostUSD: .5, ActualCostUSD: .5, AccountCostUSD: .5, AccountBaseCostUSD: .5, AccountUnitPriceUSD: .5, Effective: service.VideoTaskEffectiveParams{VideoCount: 1}}}}}
}

func TestCanvasVideoTeamFundingAndRefundAfterKeyRevocation(t *testing.T) {
	ctx := context.Background()
	q := canvasQuoteFixture(t, false)
	team, _, err := NewTeamRepository(integrationDB).CreateTeamAtomic(ctx, service.TeamCreateInput{OwnerUserID: q.Scope.UserID, Name: "Canvas team", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2, TeamPaymentEnabled: true})
	require.NoError(t, err)
	q.Scope.TeamID = &team.ID
	q.Scope.TeamKeyHash = strings.Repeat("c", 64)
	_, err = integrationDB.Exec(`INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.Exec(`DELETE FROM settings WHERE key=$1`, service.SettingKeyTeamsEnabled)
	})
	_, err = integrationDB.Exec(`UPDATE teams SET balance=4 WHERE id=$1`, team.ID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE api_keys SET team_id=$1,team_key_hash=$3,team_key_prefix='team_canvas',key='team_canvas_'||id WHERE id=$2`, team.ID, q.Scope.APIKeyID, q.Scope.TeamKeyHash)
	require.NoError(t, err)
	billingCache := service.NewBillingCacheService(NewBillingCache(testRedis(t)), nil, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(billingCache.Stop)
	r := &canvasVideoRepository{db: integrationDB, exposure: billingCache}
	q.Candidates = append(q.Candidates, q.Candidates[0])
	require.NoError(t, r.SaveQuote(ctx, q))
	j, err := r.CreateJob(service.WithStudioChargeRef(ctx, "canvas.B"), q.Scope, q.ID, "team-order", q.Fingerprint)
	require.NoError(t, err)
	assertUserMoney(t, q.Scope.UserID, 20, 0)
	balance := func(want, frozen float64) {
		t.Helper()
		var b, f float64
		require.NoError(t, integrationDB.QueryRow(`SELECT balance,frozen_balance FROM teams WHERE id=$1`, team.ID).Scan(&b, &f))
		require.Equal(t, want, b)
		require.Equal(t, frozen, f)
	}
	balance(2.75, 1.25)
	_, err = r.CreateJob(service.WithStudioChargeRef(ctx, "changed"), q.Scope, q.ID, "team-order", q.Fingerprint)
	require.ErrorIs(t, err, service.ErrCanvasVideoConflict)
	_, err = r.ReplayJob(service.WithStudioChargeRef(ctx, "changed"), q.Scope, q.ID, "team-order", q.Fingerprint)
	require.ErrorIs(t, err, service.ErrCanvasVideoConflict)
	studioReceipts(t, team.ID, "canvas.B", 0)
	logs := NewTaskLogRepository(integrationDB)
	list := func(status string) []service.TaskLog {
		t.Helper()
		rows, page, err := logs.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 5}, service.TaskLogFilter{
			ViewerID: q.Scope.UserID, Type: service.TaskLogTypeVideo, TaskID: j.ID, Status: status,
		})
		require.NoError(t, err)
		require.EqualValues(t, len(rows), page.Total)
		return rows
	}
	rows := list(service.TaskLogStatusQueued)
	require.Len(t, rows, 1)
	require.Equal(t, q.Model, rows[0].Model)
	require.Equal(t, "hello", rows[0].Prompt)
	require.Zero(t, rows[0].Progress)
	require.False(t, rows[0].HasResult)
	_, err = integrationDB.Exec(`UPDATE api_keys SET deleted_at=now() WHERE id=$1`, q.Scope.APIKeyID)
	require.NoError(t, err)
	claim, err := r.Claim(ctx, "team-order", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.Equal(t, j.ID, claim.JobID)
	require.NoError(t, r.Advance(ctx, claim, "team-order", service.CanvasVideoOutcome{State: "failed", ErrorCode: "upstream_capacity"}))
	rows = list(service.TaskLogStatusQueued)
	require.Len(t, rows, 1)
	require.Empty(t, rows[0].ErrorCode)
	claim, err = r.Claim(ctx, "team-order", time.Minute)
	require.NoError(t, err)
	require.Equal(t, 2, claim.Attempt)
	progress := 54
	require.NoError(t, r.Advance(ctx, claim, "team-order", service.CanvasVideoOutcome{State: "accepted", ProviderID: "team-accepted", Progress: &progress}))
	rows = list(service.TaskLogStatusRunning)
	require.Len(t, rows, 1)
	require.Equal(t, progress, rows[0].Progress)
	require.Nil(t, rows[0].FinishedAt)
	claim, err = r.Claim(ctx, "team-order", time.Minute)
	require.NoError(t, err)
	require.NoError(t, r.Advance(ctx, claim, "team-order", service.CanvasVideoOutcome{State: "succeeded", ProviderID: "team-accepted"}))
	balance(2.75, 0)
	refund := &service.MediaUsageRefundCommand{RequestID: service.VideoTaskChargeRequestID(j.ID), APIKeyID: q.Scope.APIKeyID, Scope: "video", RequestedUnits: 2, DeliveredUnits: 1}
	billing := NewUsageBillingRepository(nil, integrationDB)
	result, err := billing.RefundMediaUsage(ctx, refund)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Equal(t, q.Scope.TeamID, result.TeamID)
	balance(3.375, 0)
	result, err = billing.RefundMediaUsage(ctx, refund)
	require.NoError(t, err)
	require.False(t, result.Applied)
	balance(3.375, 0)
	receipt := studioReceipts(t, team.ID, "canvas.B", 1)[0]
	require.Equal(t, 1.25, receipt.ActualCost)
	require.Equal(t, .625, receipt.RefundedCost)
	assertUserMoney(t, q.Scope.UserID, 20, 0)
	rows = list(service.TaskLogStatusSucceeded)
	require.Len(t, rows, 1)
	require.True(t, rows[0].HasResult)
	require.Equal(t, 100, rows[0].Progress)
	require.NotNil(t, rows[0].FinishedAt)
	require.Empty(t, rows[0].ResultURL)
	require.Equal(t, .625, rows[0].CostUSD)
	_, err = integrationDB.Exec(`UPDATE canvas_video_attempts SET updated_at=now()-interval '72 hours' WHERE job_id=$1 AND attempt=2`, j.ID)
	require.NoError(t, err)
	require.Empty(t, list(""))
}

func TestCanvasVideoRetriesCommittedCacheInvalidation(t *testing.T) {
	ctx := context.Background()
	q := canvasQuoteFixture(t, false)
	r := &canvasVideoRepository{db: integrationDB}
	var invalidations int
	r.invalidate = func(_ context.Context, claim service.VideoTaskCacheInvalidationClaim) error {
		if claim.UserID != q.Scope.UserID {
			return nil
		}
		require.Equal(t, q.Scope.APIKeyID, claim.APIKeyID)
		require.Equal(t, q.Price, claim.Effects.BalanceCost)
		require.Equal(t, q.Price, claim.Effects.APIKeyQuotaCost)
		invalidations++
		if invalidations == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	require.NoError(t, r.SaveQuote(ctx, q))
	j, err := r.CreateJob(ctx, q.Scope, q.ID, "cache-retry", q.Fingerprint)
	require.NoError(t, err)
	require.Equal(t, 1, invalidations)
	assertUserMoney(t, q.Scope.UserID, 18.75, 1.25)
	_, err = integrationDB.Exec(`UPDATE canvas_video_jobs SET cache_due_at='-infinity' WHERE id=$1 AND cache_due_at IS NOT NULL`, j.ID)
	require.NoError(t, err)
	restarted := &canvasVideoRepository{db: integrationDB, invalidate: r.invalidate}
	c, err := restarted.Claim(ctx, "recover", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)
	require.Equal(t, j.ID, c.JobID)
	require.Equal(t, 2, invalidations)
	require.NoError(t, restarted.Advance(ctx, c, "recover", service.CanvasVideoOutcome{State: "failed"}))
	require.Equal(t, 3, invalidations)
	var pending bool
	require.NoError(t, integrationDB.QueryRow(`SELECT cache_due_at IS NOT NULL FROM canvas_video_jobs WHERE id=$1`, j.ID).Scan(&pending))
	require.False(t, pending)
	assertUserMoney(t, q.Scope.UserID, 20, 0)
}

func TestCanvasVideoQuoteIsolationAndExpiry(t *testing.T) {
	ctx := context.Background()
	repo := NewCanvasVideoRepository(integrationDB)
	q := canvasQuoteFixture(t, false)
	require.NoError(t, repo.SaveQuote(ctx, q))
	got, err := repo.GetQuote(ctx, q.Scope, q.ID)
	require.NoError(t, err)
	require.Equal(t, q.Candidates[0].AccountID, got.Candidates[0].AccountID)
	require.JSONEq(t, string(q.Candidates[0].Payload), string(got.Candidates[0].Payload))
	other := q.Scope
	other.APIKeyID++
	_, err = repo.GetQuote(ctx, other, q.ID)
	require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	_, err = integrationDB.Exec(`UPDATE canvas_video_quotes SET expires_at=now()-interval '1 second' WHERE id=$1`, q.ID)
	require.NoError(t, err)
	_, err = repo.GetQuote(ctx, q.Scope, q.ID)
	require.ErrorIs(t, err, service.ErrCanvasVideoQuoteExpired)
}

func TestCanvasVideoIdempotencyScopedToSalesChannel(t *testing.T) {
	ctx := context.Background()
	r := NewCanvasVideoRepository(integrationDB)
	q := canvasQuoteFixture(t, false)
	require.NoError(t, r.SaveQuote(ctx, q))
	old, err := r.CreateJob(ctx, q.Scope, q.ID, "operation", q.Fingerprint)
	require.NoError(t, err)
	c, err := r.Claim(ctx, "old", time.Minute)
	require.NoError(t, err)
	require.NoError(t, r.Advance(ctx, c, "old", service.CanvasVideoOutcome{State: "final_failed"}))

	oldScope := q.Scope
	q.ID = "cq_" + uuid.NewString()
	tx, err := integrationDB.Begin()
	require.NoError(t, err)
	defer tx.Rollback()
	require.NoError(t, tx.QueryRow(`INSERT INTO channels(name,source_group_id,features_config) SELECT $1,source_group_id,features_config FROM channels WHERE id=$2 RETURNING id`, uuid.NewString(), oldScope.ChannelID).Scan(&q.Scope.ChannelID))
	_, err = tx.Exec(`UPDATE channels SET source_group_id=NULL WHERE id=$1`, oldScope.ChannelID)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE channel_groups SET channel_id=$1 WHERE group_id=$2`, q.Scope.ChannelID, q.Scope.SalesGroupID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	_, err = r.GetJob(ctx, q.Scope, old.ID)
	require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	require.NoError(t, r.SaveQuote(ctx, q))
	j, err := r.CreateJob(ctx, q.Scope, q.ID, "operation", q.Fingerprint)
	require.NoError(t, err)
	require.NotEqual(t, old.ID, j.ID)
	c, err = r.Claim(ctx, "new", time.Minute)
	require.NoError(t, err)
	require.NoError(t, r.Advance(ctx, c, "new", service.CanvasVideoOutcome{State: "failed"}))
}

func TestCanvasVideoPlatformWriteBehind(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		subscription, limited bool
	}{
		{"limited balance", false, true}, {"unlimited balance", false, false}, {"subscription", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			r := &canvasVideoRepository{db: integrationDB, platformWriteBehind: true}
			q := canvasQuoteFixture(t, tc.subscription)
			tx, err := integrationDB.Begin()
			require.NoError(t, err)
			defer tx.Rollback()
			_, err = tx.Exec(`UPDATE groups SET platform='composite' WHERE id=$1`, q.Scope.SalesGroupID)
			require.NoError(t, err)
			_, err = tx.Exec(`INSERT INTO composite_group_targets(composite_group_id,target_group_id) VALUES($1,$2)`, q.Scope.SalesGroupID, q.SourceGroupID)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			if tc.limited {
				_, err = integrationDB.Exec(`INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd) VALUES($1,'openai',4)`, q.Scope.UserID)
				require.NoError(t, err)
			}
			require.NoError(t, r.SaveQuote(ctx, q))
			j, err := r.CreateJob(ctx, q.Scope, q.ID, "flusher", q.Fingerprint)
			if tc.limited && !tc.subscription {
				require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
				require.Nil(t, j)
				assertUserMoney(t, q.Scope.UserID, 20, 0)
				var used, platform float64
				var consumed bool
				require.NoError(t, integrationDB.QueryRow(`SELECT k.quota_used,p.daily_usage_usd,q.consumed FROM api_keys k JOIN user_platform_quotas p ON p.user_id=k.user_id JOIN canvas_video_quotes q ON k.id=q.api_key_id WHERE q.id=$1`, q.ID).Scan(&used, &platform, &consumed))
				require.Zero(t, used)
				require.Zero(t, platform)
				require.False(t, consumed)
				// With database-backed accounting the resolved OpenAI limit applies on a composite sale.
				r.platformWriteBehind = false
				_, err = integrationDB.Exec(`UPDATE user_platform_quotas SET daily_limit_usd=0 WHERE user_id=$1`, q.Scope.UserID)
				require.NoError(t, err)
				_, err = r.CreateJob(ctx, q.Scope, q.ID, "flusher", q.Fingerprint)
				require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, j)
			c, err := r.Claim(ctx, "done", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, c)
			require.Equal(t, j.ID, c.JobID)
			require.NoError(t, r.Advance(ctx, c, "done", service.CanvasVideoOutcome{State: "final_failed"}))
			assertUserMoney(t, q.Scope.UserID, 20, 0)
		})
	}
}

func TestCanvasVideoPlatformHoldUsesGatewayWindows(t *testing.T) {
	previous := timezone.Name()
	require.NoError(t, timezone.Init("Asia/Shanghai"))
	t.Cleanup(func() { require.NoError(t, timezone.Init(previous)) })
	ctx := context.Background()
	r := NewCanvasVideoRepository(integrationDB)
	q := canvasQuoteFixture(t, false)
	require.NoError(t, r.SaveQuote(ctx, q))
	now := time.Now()
	_, err := integrationDB.Exec(`INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd,daily_usage_usd,daily_window_start,weekly_usage_usd,weekly_window_start) VALUES($1,'openai',2,1,$2,2,$3)`, q.Scope.UserID, timezone.StartOfDay(now), timezone.StartOfWeek(now))
	require.NoError(t, err)
	_, err = r.CreateJob(ctx, q.Scope, q.ID, "platform", q.Fingerprint)
	require.ErrorIs(t, err, service.ErrUserPlatformDailyQuotaExhausted)
	assertUserMoney(t, q.Scope.UserID, 20, 0)
	_, err = integrationDB.Exec(`UPDATE user_platform_quotas SET daily_limit_usd=5 WHERE user_id=$1`, q.Scope.UserID)
	require.NoError(t, err)
	_, err = r.CreateJob(ctx, q.Scope, q.ID, "platform", q.Fingerprint)
	require.NoError(t, err)
	var d, w, m float64
	read := func() {
		t.Helper()
		require.NoError(t, integrationDB.QueryRow(`SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd FROM user_platform_quotas WHERE user_id=$1`, q.Scope.UserID).Scan(&d, &w, &m))
	}
	read()
	require.Equal(t, []float64{2.25, 3.25, 1.25}, []float64{d, w, m})
	_, err = integrationDB.Exec(`UPDATE user_platform_quotas SET daily_window_start=daily_window_start+interval '1 day',daily_usage_usd=4 WHERE user_id=$1`, q.Scope.UserID)
	require.NoError(t, err)
	c, err := r.Claim(ctx, "release", time.Minute)
	require.NoError(t, err)
	require.NoError(t, r.Advance(ctx, c, "release", service.CanvasVideoOutcome{State: "failed"}))
	read()
	require.Equal(t, []float64{4, 2, 0}, []float64{d, w, m})
}

func TestCanvasVideoCaptureOnce(t *testing.T) {
	for _, sub := range []bool{false, true} {
		t.Run(map[bool]string{false: "balance", true: "subscription"}[sub], func(t *testing.T) {
			ctx := context.Background()
			r := NewCanvasVideoRepository(integrationDB)
			q := canvasQuoteFixture(t, sub)
			otherKey := mustCreateApiKey(t, testEntClient(t), &service.APIKey{UserID: q.Scope.UserID, GroupID: &q.Scope.SalesGroupID, Key: "sk-" + uuid.NewString(), Name: "other key"})
			_, err := integrationDB.Exec(`UPDATE api_keys SET rate_limit_5h=5 WHERE id=$1`, q.Scope.APIKeyID)
			require.NoError(t, err)
			_, err = integrationDB.Exec(`INSERT INTO user_platform_quotas(user_id,platform,daily_limit_usd) VALUES ($1,'openai',5)`, q.Scope.UserID)
			require.NoError(t, err)
			require.NoError(t, r.SaveQuote(ctx, q))
			j, err := r.CreateJob(ctx, q.Scope, q.ID, "once", q.Fingerprint)
			require.NoError(t, err)
			c, err := r.Claim(ctx, "submit", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, c)
			require.Equal(t, j.ID, c.JobID)
			cost := 0.75
			require.NoError(t, r.Advance(ctx, c, "submit", service.CanvasVideoOutcome{State: "accepted", ProviderID: "private-id", Cost: &cost}))
			c, err = r.Claim(ctx, "poll", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, c)
			require.Equal(t, "poll", c.Action)
			out := service.CanvasVideoOutcome{State: "succeeded", ProviderID: "private-id", Metadata: map[string]any{"result_url": "https://provider.invalid/private", "headers": "secret"}, Result: json.RawMessage(`{"model":"upstream-video"}`)}
			done := make(chan error, 2)
			for range 2 {
				go func() { done <- r.Advance(ctx, c, "poll", out) }()
			}
			first, second := <-done, <-done
			if first != nil {
				first, second = second, first
			}
			require.NoError(t, first)
			require.ErrorIs(t, second, service.ErrCanvasVideoClaimLost)
			got, err := r.GetJob(ctx, q.Scope, j.ID)
			require.NoError(t, err)
			require.Equal(t, "completed", got.Status)
			require.Equal(t, q.Model, got.Model)
			require.Empty(t, got.Result)
			winner, err := r.GetWinner(ctx, q.Scope, j.ID)
			require.NoError(t, err)
			require.Equal(t, "private-id", winner.ProviderID)
			require.Empty(t, winner.Candidate.Payload)
			require.NotContains(t, winner.Metadata, "headers")
			for _, wrong := range []service.CanvasVideoScope{{UserID: q.Scope.UserID, APIKeyID: otherKey.ID, SalesGroupID: q.Scope.SalesGroupID, ChannelID: q.Scope.ChannelID}, {UserID: q.Scope.UserID, APIKeyID: q.Scope.APIKeyID, SalesGroupID: q.Scope.SalesGroupID, ChannelID: q.SourceChannelID}} {
				_, err = r.GetQuote(ctx, wrong, q.ID)
				require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
				_, err = r.CreateJob(ctx, wrong, q.ID, "once", q.Fingerprint)
				require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
				_, err = r.GetJob(ctx, wrong, j.ID)
				require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
				_, err = r.GetWinner(ctx, wrong, j.ID)
				require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
			}
			balance, platform := 18.75, 1.25
			if sub {
				balance, platform = 20, 0
				var d, w, m float64
				require.NoError(t, integrationDB.QueryRow(`SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd FROM user_subscriptions WHERE user_id=$1`, q.Scope.UserID).Scan(&d, &w, &m))
				require.Equal(t, []float64{1.25, 1.25, 1.25}, []float64{d, w, m})
			}
			assertUserMoney(t, q.Scope.UserID, balance, 0)
			var used, h, p float64
			require.NoError(t, integrationDB.QueryRow(`SELECT k.quota_used,k.usage_5h,p.daily_usage_usd FROM api_keys k JOIN user_platform_quotas p ON p.user_id=k.user_id WHERE k.id=$1`, q.Scope.APIKeyID).Scan(&used, &h, &p))
			require.Equal(t, []float64{1.25, 1.25, platform}, []float64{used, h, p})
			var price, stats, upquota float64
			var model string
			require.NoError(t, integrationDB.QueryRow(`SELECT l.requested_model,l.actual_cost,l.account_stats_cost,(a.extra->>'quota_used')::numeric FROM usage_logs l JOIN accounts a ON a.id=l.account_id WHERE l.request_id=$1 AND l.api_key_id=$2 AND l.group_id=$3 AND l.channel_id=$4`, service.VideoTaskChargeRequestID(j.ID), q.Scope.APIKeyID, q.Scope.SalesGroupID, q.Scope.ChannelID).Scan(&model, &price, &stats, &upquota))
			require.Equal(t, q.Model, model)
			require.Equal(t, []float64{1.25, 0.75, 0.75}, []float64{price, stats, upquota})
			var snapshots int
			require.NoError(t, integrationDB.QueryRow(`SELECT count(*) FROM media_usage_refund_snapshots WHERE request_id=$1 AND actual_cost=1.25 AND account_stats_cost=.75`, service.VideoTaskChargeRequestID(j.ID)).Scan(&snapshots))
			require.Equal(t, 1, snapshots)
		})
	}
}

func TestCanvasVideoUnknownExpiresOnce(t *testing.T) {
	ctx := context.Background()
	r := NewCanvasVideoRepository(integrationDB)
	q := canvasQuoteFixture(t, true)
	q.Candidates = append(q.Candidates, q.Candidates[0])
	_, err := integrationDB.Exec(`UPDATE groups SET daily_limit_usd=2 WHERE id=$1`, q.Scope.SalesGroupID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE user_subscriptions SET daily_window_start=now(),daily_usage_usd=.5, weekly_window_start=now(),weekly_usage_usd=.5,monthly_window_start=now(),monthly_usage_usd=.5 WHERE user_id=$1`, q.Scope.UserID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE api_keys SET quota=1.25,rate_limit_5h=2 WHERE id=$1`, q.Scope.APIKeyID)
	require.NoError(t, err)
	require.NoError(t, r.SaveQuote(ctx, q))
	j, err := r.CreateJob(ctx, q.Scope, q.ID, "unknown", q.Fingerprint)
	require.NoError(t, err)
	c, err := r.Claim(ctx, "crashed", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)
	require.WithinDuration(t, j.CreatedAt.Add(24*time.Hour), c.Deadline, time.Second)
	_, err = integrationDB.Exec(`UPDATE canvas_video_jobs SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, j.ID)
	require.NoError(t, err)
	for range 2 {
		got, err := r.Claim(ctx, "recovered", time.Minute)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	require.ErrorIs(t, r.Advance(ctx, c, "crashed", service.CanvasVideoOutcome{State: "failed"}), service.ErrCanvasVideoClaimLost)
	got, err := r.GetJob(ctx, q.Scope, j.ID)
	require.NoError(t, err)
	require.Equal(t, "in_progress", got.Status)
	_, err = integrationDB.Exec(`UPDATE user_subscriptions SET daily_window_start=daily_window_start+interval '1 day',daily_usage_usd=4 WHERE user_id=$1`, q.Scope.UserID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE api_keys SET window_5h_start=window_5h_start+interval '5 hours',usage_5h=1 WHERE id=$1`, q.Scope.APIKeyID)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE canvas_video_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE id=$1`, j.ID)
	require.NoError(t, err)
	for range 2 {
		got, err := r.Claim(ctx, "expired", time.Minute)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	got, err = r.GetJob(ctx, q.Scope, j.ID)
	require.NoError(t, err)
	require.Equal(t, "failed", got.Status)
	var d, w, m, quota, h float64
	var status string
	require.NoError(t, integrationDB.QueryRow(`SELECT s.daily_usage_usd,s.weekly_usage_usd,s.monthly_usage_usd,k.quota_used,k.usage_5h,k.status FROM user_subscriptions s JOIN api_keys k ON k.user_id=s.user_id WHERE k.id=$1`, q.Scope.APIKeyID).Scan(&d, &w, &m, &quota, &h, &status))
	require.Equal(t, []float64{4, .5, .5, 0, 1}, []float64{d, w, m, quota, h})
	require.Equal(t, service.StatusAPIKeyActive, status)
	var attempts, logs int
	require.NoError(t, integrationDB.QueryRow(`SELECT (SELECT count(*) FROM canvas_video_attempts WHERE job_id=$1),(SELECT count(*) FROM usage_logs WHERE request_id=$2)`, j.ID, service.VideoTaskChargeRequestID(j.ID)).Scan(&attempts, &logs))
	require.Equal(t, 1, attempts)
	require.Zero(t, logs)
}

func TestCanvasVideoConcurrentFundingAcrossKeys(t *testing.T) {
	for _, sub := range []bool{false, true} {
		t.Run(map[bool]string{false: "balance", true: "subscription"}[sub], func(t *testing.T) {
			ctx := context.Background()
			r := NewCanvasVideoRepository(integrationDB)
			q := canvasQuoteFixture(t, sub)
			other := *q
			other.ID = "cq_" + uuid.NewString()
			other.Scope.APIKeyID = mustCreateApiKey(t, testEntClient(t), &service.APIKey{UserID: q.Scope.UserID, GroupID: &q.Scope.SalesGroupID, Key: "sk-" + uuid.NewString(), Name: "other"}).ID
			wantErr := error(service.ErrInsufficientBalance)
			balance := 1.75
			var err error
			if sub {
				balance = 20
				wantErr = service.ErrCanvasVideoFunding
				_, err = integrationDB.Exec(`UPDATE groups SET weekly_limit_usd=1.75 WHERE id=$1`, q.Scope.SalesGroupID)
			} else {
				_, err = integrationDB.Exec(`UPDATE users SET balance=1.75 WHERE id=$1`, q.Scope.UserID)
			}
			require.NoError(t, err)
			require.NoError(t, r.SaveQuote(ctx, q))
			require.NoError(t, r.SaveQuote(ctx, &other))
			done := make(chan error, 2)
			for _, quote := range []*service.CanvasVideoQuote{q, &other} {
				go func() {
					_, e := r.CreateJob(ctx, quote.Scope, quote.ID, "same-idempotency", quote.Fingerprint)
					done <- e
				}()
			}
			first, second := <-done, <-done
			if first != nil {
				first, second = second, first
			}
			require.NoError(t, first)
			require.ErrorIs(t, second, wantErr)
			c, err := r.Claim(ctx, "release", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, c)
			require.NoError(t, r.Advance(ctx, c, "release", service.CanvasVideoOutcome{State: "failed"}))
			assertUserMoney(t, q.Scope.UserID, balance, 0)
		})
	}
}

func TestCanvasVideoConcurrentAdmissionAndRelease(t *testing.T) {
	ctx := context.Background()
	r := NewCanvasVideoRepository(integrationDB)
	q := canvasQuoteFixture(t, false)
	require.NoError(t, r.SaveQuote(ctx, q))
	type response struct {
		job *service.CanvasVideoJob
		err error
	}
	replies := make(chan response, 8)
	for i := 0; i < cap(replies); i++ {
		go func() { j, e := r.CreateJob(ctx, q.Scope, q.ID, "operation", q.Fingerprint); replies <- response{j, e} }()
	}
	var id string
	for i := 0; i < cap(replies); i++ {
		res := <-replies
		require.NoError(t, res.err)
		if id == "" {
			id = res.job.ID
		}
		require.Equal(t, id, res.job.ID)
	}
	assertUserMoney(t, q.Scope.UserID, 18.75, 1.25)
	_, err := r.CreateJob(ctx, q.Scope, q.ID, "different", q.Fingerprint)
	require.ErrorIs(t, err, service.ErrCanvasVideoConflict)
	_, err = r.CreateJob(ctx, q.Scope, q.ID, "operation", "different")
	require.ErrorIs(t, err, service.ErrCanvasVideoConflict)
	second := *q
	second.ID = "cq_" + uuid.NewString()
	require.NoError(t, r.SaveQuote(ctx, &second))
	_, err = r.CreateJob(ctx, second.Scope, second.ID, "operation", second.Fingerprint)
	require.ErrorIs(t, err, service.ErrCanvasVideoConflict)
	_, err = r.CreateJob(ctx, second.Scope, second.ID, "operation2", second.Fingerprint)
	require.ErrorIs(t, err, service.ErrAPIKeyQuotaExhausted)
	assertUserMoney(t, q.Scope.UserID, 18.75, 1.25)
	r = NewCanvasVideoRepository(integrationDB)
	c, err := r.Claim(ctx, "worker", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)
	require.Equal(t, id, c.JobID)
	require.Equal(t, "submit", c.Action)
	require.NoError(t, r.Advance(ctx, c, "worker", service.CanvasVideoOutcome{State: "failed"}))
	require.ErrorIs(t, r.Advance(ctx, c, "worker", service.CanvasVideoOutcome{State: "failed"}), service.ErrCanvasVideoClaimLost)
	assertUserMoney(t, q.Scope.UserID, 20, 0)
	j, err := r.GetJob(ctx, q.Scope, id)
	require.NoError(t, err)
	require.Equal(t, "failed", j.Status)
	var quota float64
	require.NoError(t, integrationDB.QueryRow(`SELECT quota_used FROM api_keys WHERE id=$1`, q.Scope.APIKeyID).Scan(&quota))
	require.Zero(t, quota)
}
