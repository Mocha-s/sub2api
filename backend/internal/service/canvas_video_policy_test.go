//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func canvasTestSalesPricing() map[string]any {
	return map[string]any{"tiers": []any{
		map[string]any{"tier_label": "480p", "price_usd": 1, "reference_price_usd": 0},
		map[string]any{"tier_label": "720p", "price_usd": 1, "reference_price_usd": 0},
		map[string]any{"tier_label": "1080p", "price_usd": 1, "reference_price_usd": 0},
	}}
}

func canvasTestFamily(family string, models ...string) map[string]any {
	return map[string]any{"family": family, "source_models": models, "balanced_min_success_rate": 90, "economy_max_usd": 4, "billing_mode": "video", "sales_pricing": canvasTestSalesPricing()}
}

func canvasLegacyTestFamily(family string, models ...string) map[string]any {
	return map[string]any{"family": family, "source_models": models, "balanced_min_success_rate": 90, "economy_max_usd": 4}
}

func canvasVideoCandidateFixture(t *testing.T, pricing ChannelModelPricing) (*CanvasVideoPolicyService, *canvasVideoCatalog, canvasVideoRoute) {
	t.Helper()
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const model = family + "-generic"
	pricing.Models = []string{model}
	rows[0].ModelPricing = []ChannelModelPricing{pricing}
	rows[1].ModelPricing = nil
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, model)}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {{
		ID: 1, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example", "model_mapping": map[string]any{model: "upstream-generic"}},
	}}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	saleChannel, err := cs.exclusiveSalesChannel(ctx, sale.ID)
	require.NoError(t, err)
	cat, err := policy.catalog(ctx, saleChannel)
	require.NoError(t, err)
	routes := policy.routes(cat, cat.config.Families[0])
	require.Len(t, routes, 1)
	return policy, cat, routes[0]
}

func TestCanvasVideoQuotePricesOnlyCompatibleAccounts(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const sec = "seedance-2.0-fast-sec-a"
	const item = "seedance-2.0-fast-task-a"
	rows[1].ModelPricing = nil
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily("seedance-2.0-fast", sec, item)}}}
	rows[0].ModelMapping = map[string]map[string]string{PlatformOpenAI: {sec: "alias-sec", item: "alias-item"}}
	ac := Account{ID: 17, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "model_mapping": map[string]any{"alias-sec": "ep-1", "alias-item": "ep-2"}}}
	broken := ac
	broken.ID = 18
	broken.Credentials = map[string]any{VideoAdapterMetadataKey: VideoAdapterSeedanceAPIV1, "api_key": "test-only"} // no required base URL
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {broken, ac}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	strategies, err := policy.List(ctx, sale.ID)
	require.NoError(t, err)
	require.Len(t, strategies, 3)
	const body = `{"model":"seedance-2.0-fast-reliable","prompt":"sea","seconds":10,"resolution":"720p"}`
	plan, err := policy.Quote(ctx, 0, sale.ID, "seedance-2.0-fast-reliable", []byte(body), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 2)
	require.Equal(t, 8., plan.PriceUSD)
	require.Equal(t, int64(17), plan.Candidates[0].AccountID)
	require.Equal(t, "ep-1", plan.Candidates[0].UpstreamModel)
	require.Equal(t, sec, plan.Candidates[0].SourceModel)
	require.Equal(t, "alias-sec", plan.Candidates[0].MappedModel)
	require.Equal(t, VideoAdapterMegaAi, plan.Candidates[0].Adapter)
	require.Contains(t, string(plan.Candidates[0].Payload), "ep-1")
	baseCost := plan.Candidates[0].Quote.GrossCostUSD
	resolver := &fakeVideoTaskPricingResolver{events: &videoTaskServiceTestEvents{}, selection: VideoTaskPricingSelection{BillingModel: sec, Pricing: &rows[0].ModelPricing[0], ChannelID: rows[0].ID, RateMultiplier: 2}}
	policy.videos.pricingResolver = resolver
	buyerPlan, err := policy.Quote(ctx, 37, sale.ID, "seedance-2.0-fast-reliable", []byte(body), false)
	require.NoError(t, err)
	require.Equal(t, baseCost*2, buyerPlan.PriceUSD)
	require.Equal(t, int64(37), resolver.lastInput.UserID)
	require.Equal(t, source.ID, resolver.lastInput.GroupID)
}

func TestCanvasVideoPreviewAndQuoteRankCompatibleRoutes(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family, sec, item = "seedance-2.0-fast", "seedance-2.0-fast-sec-a", "seedance-2.0-fast-task-a"
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, sec, item)}}}
	account := func(id int64, model, mapped, host string) Account {
		return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://" + host, "model_mapping": map[string]any{model: mapped}}}
	}
	accounts := []Account{account(4, item, "item", "offline.example"), account(3, item, "item", "stale.example"), account(2, item, "item", "low.example"), account(1, sec, "sec-720p-10s", "top.example"), account(5, item, "item", "threshold.example")}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: accounts}}
	rate := func(n float64, at time.Time) upstreamStatusRecord {
		return upstreamStatusRecord{UpstreamModelStatus: UpstreamModelStatus{SuccessRate: &n, UpdatedAt: at}}
	}
	now := time.Now()
	status := &UpstreamModelStatusService{}
	status.view.Store(&upstreamStatusView{byHost: map[string]map[string]upstreamStatusRecord{
		"top.example": {"sec-720p-10s": rate(99, now)}, "threshold.example": {"item": rate(90, now)}, "low.example": {"item": rate(89.99, now)}, "stale.example": {"item": rate(100, now.Add(-upstreamStatusMaxAge))},
	}})
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, status)
	preview, err := policy.Preview(ctx, &rows[1], 10, "720p")
	require.NoError(t, err)
	require.Len(t, preview, 3)
	for i, test := range []struct {
		mode string
		ids  []int64
		max  float64
	}{
		{"reliable", []int64{1, 5, 2, 3, 4}, 8}, {"balanced", []int64{5, 1}, 8}, {"economy", []int64{5, 2, 3, 4}, 4},
	} {
		plan, err := policy.Quote(ctx, 0, sale.ID, family+"-"+test.mode, []byte(`{"prompt":"preview","seconds":10,"resolution":"720p"}`), true)
		require.NoError(t, err)
		require.Equal(t, test.max, plan.PriceUSD)
		require.Len(t, plan.Candidates, len(test.ids))
		require.Equal(t, test.mode, preview[i].Mode)
		require.Len(t, preview[i].Candidates, len(test.ids))
		for j, id := range test.ids {
			require.Equal(t, id, plan.Candidates[j].AccountID)
			require.Equal(t, id, preview[i].Candidates[j].AccountID)
			require.Equal(t, plan.Candidates[j].Quote.ActualCostUSD, preview[i].Candidates[j].PriceUSD)
		}
	}
	require.Nil(t, preview[0].Candidates[3].SuccessRate)
	source.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{sec}}
	for _, b := range []string{`{"prompt":"p","seconds":5,"resolution":"720p"}`, `{"prompt":"p","seconds":10,"resolution":"1080p"}`} {
		_, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(b), false)
		require.ErrorIs(t, err, ErrCanvasVideoUnavailable)
	}
	strategies, err := policy.List(ctx, sale.ID)
	require.NoError(t, err)
	require.NotEmpty(t, strategies, "fixed 10s SKU is discoverable even when default duration is 5s")
	accounts[3].Credentials[VideoAdapterMetadataKey] = VideoAdapterOpenAIVideosDuration
	_, err = policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":10,"resolution":"720p","seed":0}`), false)
	require.ErrorIs(t, err, ErrCanvasVideoUnavailable, "a seeded request must not use an adapter that discards seed")
	sale.ModelAllowlist = GroupModelAllowlist{Enabled: true, Models: []string{family + "-economy"}}
	_, err = policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{}`), false)
	require.ErrorIs(t, err, ErrCanvasVideoNotFound)
}

func TestCanvasVideoQuoteFallbackStaysOnRequestedResolution(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const model720 = family + "-720p.source"
	const model1080 = family + "-1080p.source"
	price720, price1080 := 0.2, 0.4
	rows[0].ModelPricing = []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{model720}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price720, VideoDefaultSeconds: testPtrInt(4), Intervals: []PricingInterval{
			{TierLabel: "720p", VideoPricePerSecond: &price720}, {TierLabel: "1080p", VideoPricePerSecond: &price1080},
		}},
		{Platform: PlatformOpenAI, Models: []string{model1080}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price1080, VideoDefaultSeconds: testPtrInt(4), Intervals: []PricingInterval{
			{TierLabel: "720p", VideoPricePerSecond: &price720}, {TierLabel: "1080p", VideoPricePerSecond: &price1080},
		}},
	}
	rows[1].ModelPricing = nil
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, model720, model1080)}}}
	account := func(id int64, requested, upstream string) Account {
		return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			VideoAdapterMetadataKey: VideoAdapterMegaAi,
			"api_key":               "test-only",
			"base_url":              "https://video.example",
			"model_mapping":         map[string]any{requested: upstream},
		}}
	}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{
		source.ID: {account(1, model720, "upstream-720"), account(2, model1080, "upstream-1080")},
	}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"preview","seconds":4,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	require.Equal(t, int64(1), plan.Candidates[0].AccountID)
	require.Equal(t, model720, plan.Candidates[0].SourceModel)
	require.Equal(t, model720, plan.Candidates[0].MappedModel)
	require.Equal(t, "upstream-720", plan.Candidates[0].UpstreamModel)
	require.Equal(t, 0.8, plan.Candidates[0].Quote.GrossCostUSD)
}

func TestCanvasVideoQuoteKeepsGenericBaseVideoPricing(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const model = family + "-generic"
	price := 0.2
	rows[0].ModelPricing = []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeVideo,
		VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(4),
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

	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"preview","seconds":4,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	require.Equal(t, model, plan.Candidates[0].SourceModel)
	require.Equal(t, 0.8, plan.Candidates[0].Quote.GrossCostUSD)
}

func TestCanvasVideoQuoteResolutionTiersFilterGenericModels(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, _ := cs.repo.ListAll(ctx)
	const family = "seedance-2.0-fast"
	const tieredModel = family + "-tiered"
	const missingModel = family + "-missing-720"
	baseTiered, tier720, tier1080, baseMissing := 0.1, 0.2, 0.4, 0.3
	rows[0].ModelPricing = []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{tieredModel}, BillingMode: BillingModeVideo, VideoPricePerSecond: &baseTiered, VideoDefaultSeconds: testPtrInt(4), Intervals: []PricingInterval{
			{TierLabel: "720p", VideoPricePerSecond: &tier720},
			{TierLabel: "1080p", VideoPricePerSecond: &tier1080},
		}},
		{Platform: PlatformOpenAI, Models: []string{missingModel}, BillingMode: BillingModeVideo, VideoPricePerSecond: &baseMissing, VideoDefaultSeconds: testPtrInt(4), Intervals: []PricingInterval{
			{TierLabel: "1080p", VideoPricePerSecond: &tier1080},
		}},
	}
	rows[1].ModelPricing = nil
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, tieredModel, missingModel)}}}
	account := func(id int64, model string) Account {
		return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example",
			"model_mapping": map[string]any{model: "upstream-" + model},
		}}
	}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {account(1, tieredModel), account(2, missingModel)}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"preview","seconds":4,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	require.Equal(t, int64(1), plan.Candidates[0].AccountID)
	require.Equal(t, tier720*4, plan.Candidates[0].Quote.GrossCostUSD)
}

func TestCanvasVideoCandidatePerRequestResolutionTier(t *testing.T) {
	base, tier720, tier1080 := 0.3, 0.8, 1.2
	policy, cat, route := canvasVideoCandidateFixture(t, ChannelModelPricing{
		Platform: PlatformOpenAI, BillingMode: BillingModePerRequest, PerRequestPrice: &base,
		Intervals: []PricingInterval{{TierLabel: "720p", PerRequestPrice: &tier720}, {TierLabel: "1080p", PerRequestPrice: &tier1080}},
	})
	candidate, ok := policy.candidate(context.Background(), cat, route, []byte(`{"prompt":"p","resolution":"720p"}`))
	require.True(t, ok)
	require.Equal(t, tier720, candidate.Quote.UnitPriceUSD)

	missing := route
	missing.price = &ChannelModelPricing{BillingMode: BillingModePerRequest, PerRequestPrice: &base, Intervals: []PricingInterval{{TierLabel: "1080p", PerRequestPrice: &tier1080}}}
	_, ok = policy.candidate(context.Background(), cat, missing, []byte(`{"prompt":"p","resolution":"720p"}`))
	require.False(t, ok)
}

func TestCanvasVideoCandidateReferencePricingKeepsBothPricePaths(t *testing.T) {
	base, reference, tier, referenceTier := 0.2, 0.6, 0.3, 0.7
	policy, cat, route := canvasVideoCandidateFixture(t, ChannelModelPricing{
		Platform: PlatformOpenAI, BillingMode: BillingModeVideoReference, VideoPricePerSecond: &base,
		VideoReferencePricePerSecond: &reference, VideoDefaultSeconds: testPtrInt(4),
		Intervals: []PricingInterval{{TierLabel: "720p", VideoPricePerSecond: &tier, VideoReferencePricePerSecond: &referenceTier}},
	})
	candidate, ok := policy.candidate(context.Background(), cat, route, []byte(`{"prompt":"p","seconds":4,"resolution":"720p"}`))
	require.True(t, ok)
	require.Equal(t, tier, candidate.Quote.UnitPriceUSD)

	candidate, ok = policy.candidate(context.Background(), cat, route, []byte(`{"prompt":"p","seconds":4,"resolution":"720p","videos":["https://example.invalid/reference.mp4"]}`))
	require.True(t, ok)
	require.Equal(t, referenceTier, candidate.Quote.UnitPriceUSD)
}

func TestCanvasVideoPolicyDiscoversSourceModelsWithoutRoster(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family = "seedance-2.0-fast"
	const primary = "seedance-2.0-fast-sec-a"
	const discovered = "seedance-2.0-fast-sec-b"
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family)}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {{
		ID: 7, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example", "model_mapping": map[string]any{
			primary: "upstream-primary", discovered: "upstream-discovered", family + "-reliable": "strategy-must-not-leak",
		}},
	}}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	strategies, err := policy.List(ctx, sale.ID)
	require.NoError(t, err)
	require.Len(t, strategies, 3)
	preview, err := policy.Preview(ctx, rows[1].Clone(), 5, "720p")
	require.NoError(t, err)
	require.Len(t, preview[0].Candidates, 2)

	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":5,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 2)
	require.Equal(t, []string{primary, discovered}, []string{plan.Candidates[0].SourceModel, plan.Candidates[1].SourceModel})
}

func TestCanvasVideoPolicyRequiresSalesPricingForLegacyConfig(t *testing.T) {
	_, _, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	_, err := cs.Update(context.Background(), 2, &UpdateChannelInput{FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": []any{canvasLegacyTestFamily("seedance-2.0-fast", "seedance-2.0-fast-sec-a")}}}})
	require.Error(t, err)
	require.Equal(t, "CANVAS_VIDEO_SALES_PRICING_REQUIRED", infraerrors.Reason(err))
}

func TestCanvasVideoSalesPricingValidation(t *testing.T) {
	_, _, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"invalid billing mode", func(f map[string]any) { f["billing_mode"] = "source" }},
		{"missing required tier", func(f map[string]any) {
			f["sales_pricing"] = map[string]any{"tiers": []any{map[string]any{"tier_label": "480p", "price_usd": 1, "reference_price_usd": 0}}}
		}},
		{"duplicate canonical tier", func(f map[string]any) {
			f["sales_pricing"] = map[string]any{"tiers": []any{
				map[string]any{"tier_label": "480", "price_usd": 1, "reference_price_usd": 0},
				map[string]any{"tier_label": "480p", "price_usd": 1, "reference_price_usd": 0},
				map[string]any{"tier_label": "720p", "price_usd": 1, "reference_price_usd": 0},
				map[string]any{"tier_label": "1080p", "price_usd": 1, "reference_price_usd": 0},
			}}
		}},
		{"missing reference price", func(f map[string]any) {
			tiers := f["sales_pricing"].(map[string]any)["tiers"].([]any)
			delete(tiers[0].(map[string]any), "reference_price_usd")
		}},
		{"negative price", func(f map[string]any) {
			tiers := f["sales_pricing"].(map[string]any)["tiers"].([]any)
			tiers[0].(map[string]any)["price_usd"] = -1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			family := canvasTestFamily("seedance-2.0-fast", "seedance-2.0-fast-sec-a")
			tc.edit(family)
			_, err := cs.Update(context.Background(), 2, &UpdateChannelInput{FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": []any{family}}}})
			require.Error(t, err)
		})
	}
}

func TestCanvasVideoChannelPolicyValidation(t *testing.T) {
	_, _, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	fast := canvasLegacyTestFamily("seedance-2.0-fast", "ep-opaque", "agmg-seedance2.0-fast-sec")
	for _, tc := range []struct {
		name      string
		channelID int64
		families  []any
		valid     bool
	}{
		{"explicit source-only policy", 2, []any{canvasTestFamily("seedance-2.0-fast", "ep-opaque", "agmg-seedance2.0-fast-sec")}, true},
		{"ordinary channel", 1, []any{fast}, false},
		{"missing families", 2, nil, false},
		{"standard cannot fill fast", 2, []any{canvasTestFamily("seedance-2.0-fast", "seedance-2.0-720p")}, false},
		{"mixed versions", 2, []any{canvasTestFamily("seedance-2.0-fast", "agmg-seedance2.5-mini")}, false},
		{"variant after provider variant number", 2, []any{canvasTestFamily("seedance-2.0-fast", "seedance2.0-413-mini")}, false},
		{"duplicate opaque candidate across families", 2, []any{fast, canvasTestFamily("seedance-2.5-mini", "ep-opaque")}, false},
		{"wildcard cannot stand for a source model", 2, []any{canvasTestFamily("seedance-2.0-fast", "*")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cs.Update(context.Background(), tc.channelID, &UpdateChannelInput{FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": tc.families}}})
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
