//go:build unit

package service

import (
	"context"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestCanvasVideoQuoteBillsReferenceVideoDuration(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const model = family + "-generic"
	rows[0].ModelPricing = []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeVideoReference, VideoExtraSeconds: 2,
		VideoPricePerSecond: testPtrFloat64(0.2), VideoReferencePricePerSecond: testPtrFloat64(0.5), VideoDefaultSeconds: testPtrInt(4),
	}}
	rows[1].ModelPricing = nil
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, model)}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{
		source.ID: {{ID: 1, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example",
			"model_mapping": map[string]any{model: "upstream-generic"},
		}}},
	}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	body := `{"prompt":"p","seconds":4,"resolution":"720p","videos":["` + testMP4DataURI(1000, 7200) + `"]}`
	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(body), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	c := plan.Candidates[0]
	require.Equal(t, 4, c.Quote.Effective.Seconds)
	require.Equal(t, 12, c.Quote.BillingSeconds) // 4 + ceil(7.2)，不加额外计费秒数
	require.Equal(t, 8, c.Quote.ReferenceVideoSeconds)
	require.Equal(t, 4.8, c.Quote.GrossCostUSD) // 来源成本：4 × 0.2 + 8 × 0.5
	require.Equal(t, 12, c.Sale.Seconds)
	require.Zero(t, plan.SalesPriceUSD) // 独立销售矩阵的带参考售价为零
	require.True(t, plan.SalesReference)

	// 无参考视频：生成秒数 + 额外计费秒数。
	plan, err = policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":4,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Equal(t, 6, plan.Candidates[0].Quote.BillingSeconds)

	_, err = policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":4,"resolution":"720p","videos":["https://example.invalid/r.mp4"]}`), true)
	require.Equal(t, "VIDEO_TASK_REFERENCE_DURATION_UNREADABLE", infraerrors.Reason(err))
}

func TestCanvasVideoQuoteDropsFallbackWithDifferentReferenceBillingSeconds(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const refModel, plainModel = family + "-a", family + "-b"
	rows[0].ModelPricing = []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{refModel}, BillingMode: BillingModeVideoReference, VideoPricePerSecond: testPtrFloat64(0.2), VideoReferencePricePerSecond: testPtrFloat64(0.5), VideoDefaultSeconds: testPtrInt(4)},
		{Platform: PlatformOpenAI, Models: []string{plainModel}, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(0.2), VideoDefaultSeconds: testPtrInt(4)},
	}
	rows[1].ModelPricing = nil
	pricing := map[string]any{"tiers": []any{
		map[string]any{"tier_label": "480p", "price_usd": 1, "reference_price_usd": 1},
		map[string]any{"tier_label": "720p", "price_usd": 1, "reference_price_usd": 1},
		map[string]any{"tier_label": "1080p", "price_usd": 1, "reference_price_usd": 1},
	}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{map[string]any{
		"family": family, "source_models": []string{refModel, plainModel}, "balanced_min_success_rate": 90, "economy_max_usd": 10, "billing_mode": "video", "sales_pricing": pricing,
	}}}}
	account := func(id int64, model string) Account {
		return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example",
			"model_mapping": map[string]any{model: "upstream-" + model},
		}}
	}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {account(1, refModel), account(2, plainModel)}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	body := `{"prompt":"p","seconds":4,"resolution":"720p","videos":["` + testMP4DataURI(1000, 8000) + `"]}`
	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(body), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	price, err := plan.Candidates[0].Sale.OrderPrice()
	require.NoError(t, err)
	require.Equal(t, plan.SalesPriceUSD, price)
}
