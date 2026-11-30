//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 免费的是买家的这笔订单，不是上游账号。失败不能冲销买家的其他用量。
func TestCanvasVideoExplicitFreeSettlement(t *testing.T) {
	for _, outcome := range []string{"succeeded", "final_failed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			r := NewCanvasVideoRepository(integrationDB)
			q := canvasQuoteFixture(t, false)
			q.Price = 0
			q.Family, q.Strategy, q.Model = "seedance-2.0", "reliable", "seedance-2.0-reliable"
			q.Policy = []byte(`{"families":[{"family":"seedance-2.0","billing_mode":"per_request","balanced_min_success_rate":90,"economy_max_usd":2,"sales_pricing":{"tiers":[{"tier_label":"480p","price_usd":1,"reference_price_usd":1},{"tier_label":"720p","price_usd":0,"reference_price_usd":1},{"tier_label":"1080p","price_usd":1,"reference_price_usd":1}]}}]}`)
			_, err := integrationDB.Exec(`UPDATE channels SET features_config=jsonb_build_object('canvas_video',$2::jsonb) WHERE id=$1`, q.Scope.ChannelID, []byte(q.Policy))
			require.NoError(t, err)
			unit := .5
			_, err = integrationDB.Exec(`INSERT INTO channel_model_pricing(channel_id,platform,models,billing_mode,per_request_price) VALUES ($1,'openai',$2::jsonb,'per_request',$3)`, q.SourceChannelID, `["source-video"]`, unit)
			require.NoError(t, err)
			_, err = integrationDB.Exec(`UPDATE api_keys SET quota_used=.25 WHERE id=$1`, q.Scope.APIKeyID)
			require.NoError(t, err)
			q.Candidates[0].Payload = []byte(`{"model":"upstream-video","seconds":4,"resolution":"720p","prompt":"free"}`)
			q.Candidates[0].Quote.Effective.Resolution = "720p"
			q.Candidates[0].Quote.Effective.Seconds = 4
			require.ErrorIs(t, r.SaveQuote(ctx, q), service.ErrCanvasVideoUnavailable)
			sale := &service.CanvasVideoSale{BillingMode: service.BillingModePerRequest, Seconds: 4, Resolution: "720p"}
			q.Candidates[0].Sale = sale
			require.ErrorIs(t, r.SaveQuote(ctx, q), service.ErrCanvasVideoUnavailable, "缺价不能产生免费订单")
			zero := 0.0
			sale.UnitPriceUSD = &zero
			require.NoError(t, r.SaveQuote(ctx, q))
			saved, err := r.GetQuote(ctx, q.Scope, q.ID)
			require.NoError(t, err)
			require.Equal(t, sale, saved.Candidates[0].Sale)
			require.Positive(t, saved.Candidates[0].Quote.AccountCostUSD)
			j, err := r.CreateJob(ctx, q.Scope, q.ID, "one-click", q.Fingerprint)
			require.NoError(t, err)
			again, err := r.CreateJob(ctx, q.Scope, q.ID, "one-click", q.Fingerprint)
			require.NoError(t, err)
			require.Equal(t, j.ID, again.ID)
			assertUserMoney(t, q.Scope.UserID, 20, 0)
			claim, err := r.Claim(ctx, "free-submit", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, claim)
			require.Equal(t, j.ID, claim.JobID)
			out := service.CanvasVideoOutcome{State: outcome}
			if outcome == "succeeded" {
				sourceCost := .75
				out.ProviderID, out.Cost = "provider-free-job", &sourceCost
			}
			require.NoError(t, r.Advance(ctx, claim, "free-submit", out))
			require.ErrorIs(t, r.Advance(ctx, claim, "free-submit", out), service.ErrCanvasVideoClaimLost)
			assertUserMoney(t, q.Scope.UserID, 20, 0)
			var keyUsed, charged, sourceCost float64
			var rows int
			require.NoError(t, integrationDB.QueryRow(`SELECT quota_used FROM api_keys WHERE id=$1`, q.Scope.APIKeyID).Scan(&keyUsed))
			require.Equal(t, .25, keyUsed)
			require.NoError(t, integrationDB.QueryRow(`SELECT count(*),coalesce(sum(actual_cost),0),coalesce(sum(account_stats_cost),0) FROM usage_logs WHERE request_id=$1`, service.VideoTaskChargeRequestID(j.ID)).Scan(&rows, &charged, &sourceCost))
			require.Zero(t, charged)
			if outcome == "succeeded" {
				require.Equal(t, 1, rows)
				require.Equal(t, .75, sourceCost)
			} else {
				require.Zero(t, rows)
			}
		})
	}
}
