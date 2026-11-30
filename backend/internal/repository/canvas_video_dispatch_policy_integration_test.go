//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCanvasVideoPriceOnlyPolicyChangeKeepsFrozenQuote(t *testing.T) {
	ctx := context.Background()
	q := canvasQuoteFixture(t, false)
	oldPolicy := json.RawMessage(`{"families":[{"family":"seedance-2.0","source_models":["source-video"],"balanced_min_success_rate":90,"economy_max_usd":2,"billing_mode":"per_request","sales_pricing":{"tiers":[{"tier_label":"480p","price_usd":2,"reference_price_usd":3},{"tier_label":"720p","price_usd":2,"reference_price_usd":3},{"tier_label":"1080p","price_usd":2,"reference_price_usd":3}]}}]}`)
	newPolicy := json.RawMessage(`{"families":[{"family":"seedance-2.0","source_models":["source-video"],"balanced_min_success_rate":90,"economy_max_usd":2,"billing_mode":"per_request","sales_pricing":{"tiers":[{"tier_label":"480p","price_usd":4,"reference_price_usd":5},{"tier_label":"720p","price_usd":4,"reference_price_usd":5},{"tier_label":"1080p","price_usd":4,"reference_price_usd":5}]}}]}`)
	_, err := integrationDB.Exec(`UPDATE channels SET features_config=jsonb_build_object('canvas_video',$2::jsonb) WHERE id=$1`, q.Scope.ChannelID, oldPolicy)
	require.NoError(t, err)
	q.Policy = oldPolicy
	_, err = integrationDB.Exec(`INSERT INTO channel_model_pricing(channel_id,platform,models,billing_mode,per_request_price) VALUES ($1,'openai',$2::jsonb,'per_request',.5)`, q.SourceChannelID, `["source-video"]`)
	require.NoError(t, err)
	r := NewCanvasVideoRepository(integrationDB)
	require.NoError(t, r.SaveQuote(ctx, q))
	job, err := r.CreateJob(ctx, q.Scope, q.ID, "price-only", q.Fingerprint)
	require.NoError(t, err)
	require.NotNil(t, job)
	_, err = integrationDB.Exec(`UPDATE channels SET features_config=jsonb_build_object('canvas_video',$2::jsonb) WHERE id=$1`, q.Scope.ChannelID, newPolicy)
	require.NoError(t, err)

	claim, err := r.Claim(ctx, "price-only-claim", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.Equal(t, job.ID, claim.JobID)
}
