//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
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

func TestResolveCanvasSalesPriceUsesFixedTierAndReference(t *testing.T) {
	family := canvasVideoFamily{BillingMode: BillingModeVideo, SalesPricing: canvasVideoSalesPricing{Tiers: []canvasVideoSalesTier{
		{TierLabel: "480p", PriceUSD: 0.5, ReferencePriceUSD: 0.75},
		{TierLabel: "720p", PriceUSD: 1, ReferencePriceUSD: 1.5},
		{TierLabel: "1080p", PriceUSD: 2, ReferencePriceUSD: 3},
	}}}
	unit, order, err := resolveCanvasSalesPrice(family, "720p", false, 4)
	require.NoError(t, err)
	require.Equal(t, 1., unit)
	require.Equal(t, 4., order)
	unit, order, err = resolveCanvasSalesPrice(family, "720p", true, 4)
	require.NoError(t, err)
	require.Equal(t, 1.5, unit)
	require.Equal(t, 6., order)
	family.BillingMode = BillingModePerRequest
	unit, order, err = resolveCanvasSalesPrice(family, "1080p", false, 4)
	require.NoError(t, err)
	require.Equal(t, 2., unit)
	require.Equal(t, 2., order)
}

func TestResolveCanvasSalesPriceAllowsExplicitZeroOnly(t *testing.T) {
	family := canvasVideoFamily{BillingMode: BillingModePerRequest, SalesPricing: canvasVideoSalesPricing{Tiers: []canvasVideoSalesTier{{TierLabel: "720p", PriceUSD: 0, ReferencePriceUSD: 1}}}}
	unit, order, err := resolveCanvasSalesPrice(family, "720p", false, 1)
	require.NoError(t, err)
	require.Zero(t, unit)
	require.Zero(t, order)
	_, _, err = resolveCanvasSalesPrice(family, "720p", false, 0)
	require.Error(t, err)
}

func canvasTestFamily(family string, models ...string) map[string]any {
	return map[string]any{"family": family, "source_models": models, "balanced_min_success_rate": 90, "economy_max_usd": 10, "billing_mode": "video", "sales_pricing": canvasTestSalesPricing()}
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
	routes := cat.routesByFamily[family]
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
	require.Equal(t, 10., plan.PriceUSD)
	require.Equal(t, int64(17), plan.Candidates[0].AccountID)
	require.Equal(t, "ep-1", plan.Candidates[0].UpstreamModel)
	require.Equal(t, sec, plan.Candidates[0].SourceModel)
	require.Equal(t, "alias-sec", plan.Candidates[0].MappedModel)
	require.Equal(t, VideoAdapterMegaAi, plan.Candidates[0].Adapter)
	require.Contains(t, string(plan.Candidates[0].Payload), "ep-1")
	resolver := &fakeVideoTaskPricingResolver{events: &videoTaskServiceTestEvents{}, selection: VideoTaskPricingSelection{BillingModel: sec, Pricing: &rows[0].ModelPricing[0], ChannelID: rows[0].ID, RateMultiplier: 2}}
	policy.videos.pricingResolver = resolver
	buyerPlan, err := policy.Quote(ctx, 37, sale.ID, "seedance-2.0-fast-reliable", []byte(body), false)
	require.NoError(t, err)
	require.Equal(t, 10., buyerPlan.PriceUSD)
	require.Equal(t, int64(37), resolver.lastInput.UserID)
	require.Equal(t, source.ID, resolver.lastInput.GroupID)

	ctx = context.WithValue(ctx, ctxkey.TeamID, int64(5))
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, int64(92))
	teamPlan, err := policy.Quote(ctx, 37, sale.ID, "seedance-2.0-fast-reliable", []byte(body), false)
	require.NoError(t, err)
	require.Equal(t, int64(92), resolver.lastInput.UserID)
	require.Equal(t, buyerPlan.PriceUSD, teamPlan.PriceUSD)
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
		{"reliable", []int64{1, 5, 2, 3, 4}, 10}, {"balanced", []int64{5, 1}, 10}, {"economy", []int64{1, 5, 2, 3, 4}, 10},
	} {
		plan, err := policy.Quote(ctx, 0, sale.ID, family+"-"+test.mode, []byte(`{"prompt":"preview","seconds":10,"resolution":"720p"}`), true)
		require.NoError(t, err)
		require.Equal(t, test.max, plan.PriceUSD)
		require.Len(t, plan.Candidates, len(test.ids))
		require.Equal(t, test.mode, preview[i].Mode)
		require.Len(t, preview[i].Candidates, len(test.ids))
		for j := range test.ids {
			require.Equal(t, plan.Candidates[j].AccountID, preview[i].Candidates[j].AccountID)
			require.Equal(t, plan.PriceUSD, preview[i].Candidates[j].SalesOrderPriceUSD)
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
	candidate, ok := policy.candidate(context.Background(), cat, cat.config.Families[0], route, []byte(`{"prompt":"p","resolution":"720p"}`))
	require.True(t, ok)
	require.Equal(t, tier720, candidate.Quote.UnitPriceUSD)

	missing := route
	missing.price = &ChannelModelPricing{BillingMode: BillingModePerRequest, PerRequestPrice: &base, Intervals: []PricingInterval{{TierLabel: "1080p", PerRequestPrice: &tier1080}}}
	_, ok = policy.candidate(context.Background(), cat, cat.config.Families[0], missing, []byte(`{"prompt":"p","resolution":"720p"}`))
	require.False(t, ok)
}

func TestCanvasVideoCandidateReferencePricingKeepsBothPricePaths(t *testing.T) {
	base, reference, tier, referenceTier := 0.2, 0.6, 0.3, 0.7
	policy, cat, route := canvasVideoCandidateFixture(t, ChannelModelPricing{
		Platform: PlatformOpenAI, BillingMode: BillingModeVideoReference, VideoPricePerSecond: &base,
		VideoReferencePricePerSecond: &reference, VideoDefaultSeconds: testPtrInt(4),
		Intervals: []PricingInterval{{TierLabel: "720p", VideoPricePerSecond: &tier, VideoReferencePricePerSecond: &referenceTier}},
	})
	candidate, ok := policy.candidate(context.Background(), cat, cat.config.Families[0], route, []byte(`{"prompt":"p","seconds":4,"resolution":"720p"}`))
	require.True(t, ok)
	require.Equal(t, tier, candidate.Quote.UnitPriceUSD)

	candidate, ok = policy.candidate(context.Background(), cat, cat.config.Families[0], route, []byte(`{"prompt":"p","seconds":4,"resolution":"720p","videos":["https://example.invalid/reference.mp4"]}`))
	require.True(t, ok)
	require.Equal(t, referenceTier, candidate.Quote.UnitPriceUSD)
}

func TestCanvasVideoPolicyDiscoversSourceModelsWithoutRoster(t *testing.T) {
	ctx := context.Background()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family = "seedance-2.5"
	const channelA, channelB, mappingOnly, newChannel = family + "-a", family + "-b", family + "-c", family + "-d"
	const strategy, channelStrategy, upstreamStrategy = family + "-reliable", family + "-f", family + "-g"
	const legacyOnly = family + "-legacy"
	price := .2
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{family + "*"}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}}
	rows[0].ModelMapping = map[string]map[string]string{PlatformOpenAI: {channelA: "only-channel-a", channelB: "only-channel-b", channelStrategy: strategy}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family, legacyOnly)}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {
		canvasTestAccount(7, map[string]any{"only-channel-*": "provider-opaque"}),
		canvasTestAccount(8, map[string]any{mappingOnly: "provider-c", strategy: "provider-opaque", upstreamStrategy: strategy}),
		canvasTestAccount(9, map[string]any{legacyOnly + "*": "provider-opaque"}),
	}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	check := func(want ...string) {
		t.Helper()
		strategies, err := policy.List(ctx, sale.ID)
		require.NoError(t, err)
		require.Equal(t, []CanvasVideoStrategy{{strategy, family, "reliable"}, {family + "-balanced", family, "balanced"}, {family + "-economy", family, "economy"}}, strategies)
		preview, err := policy.Preview(ctx, rows[1].Clone(), 5, "720x1280")
		require.NoError(t, err)
		require.Len(t, preview[0].Candidates, len(want))
		plan, err := policy.Quote(ctx, 0, sale.ID, strategy, []byte(`{"prompt":"p","seconds":5,"resolution":"720p"}`), true)
		require.NoError(t, err)
		require.Len(t, plan.Candidates, len(want))
		for i, name := range want {
			require.Equal(t, name, preview[0].Candidates[i].SourceModel)
			require.Equal(t, name, plan.Candidates[i].SourceModel)
		}
	}
	check(channelA, channelB, mappingOnly)
	rows[0].ModelMapping[PlatformOpenAI][newChannel] = "only-channel-d"
	check(channelA, channelB, mappingOnly, newChannel)
}

func canvasTestAccount(id int64, mapping map[string]any) Account {
	return Account{ID: id, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterMegaAi, "api_key": "test-only", "base_url": "https://video.example", "model_mapping": mapping}}
}

func TestCanvasVideoPolicyKeepsExactMappingAndDeduplicatesCase(t *testing.T) {
	ctx := t.Context()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family, lower, upper = "seedance-2.5", "seedance-2.5-a", "SEEDANCE-2.5-A"
	price := .2
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{upper}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family)}}}
	mapping := map[string]any{lower: "Provider-Opaque"}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {canvasTestAccount(7, mapping)}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	for _, wildcard := range []bool{false, true} {
		if wildcard {
			mapping["SEEDANCE-2.5-*"] = "provider-opaque"
		}
		plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":5,"resolution":"720p"}`), true)
		require.NoError(t, err)
		require.Len(t, plan.Candidates, 1)
		require.Equal(t, lower, plan.Candidates[0].SourceModel)
		require.Equal(t, lower, plan.Candidates[0].MappedModel)
	}
}

func TestCanvasVideoPolicyAssignsOpaqueModelWhenFamilyIsUnambiguous(t *testing.T) {
	ctx := t.Context()
	source, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family, model = "seedance-2.5", "seedance-2.5-standard"
	price := .2
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family)}}}
	// 账户侧使用不透明 EP 别名（无版本号）：单家族配置下应归入 seedance-2.5
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {canvasTestAccount(7, map[string]any{model: "ep-opaque-id"})}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)

	plan, err := policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":5,"resolution":"720p"}`), true)
	require.NoError(t, err)
	require.Len(t, plan.Candidates, 1)
	require.Equal(t, model, plan.Candidates[0].SourceModel)
}

func TestCanvasVideoPolicyAssignsEachSourceToOneFamily(t *testing.T) {
	ctx := t.Context()
	source, _, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family = "seedance-2.5"
	const standard, turbo, combined = family + "-standard", family + "-turbo", family + "-pro-ultra"
	const mappedAlias, upstreamAlias, opaque, conflicting = "ep-mapped", "ep-upstream", "ep-opaque", "ep-conflicting"
	price := .2
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{standard, turbo, combined, mappedAlias, upstreamAlias, opaque, conflicting, "minimax-h3", "seedance-2.0", family + "-mini"}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}}
	rows[0].ModelMapping = map[string]map[string]string{PlatformOpenAI: {mappedAlias: family + "-turbo-sku"}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{
		canvasTestFamily(family), canvasTestFamily(family + "-turbo"), canvasTestFamily(family + "-pro-ultra"),
	}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {
		canvasTestAccount(7, map[string]any{standard: "provider-opaque", turbo: "provider-opaque", combined: "provider-" + family + "-ultra-pro", family + "-turbo-sku": "provider-opaque", upstreamAlias: "provider-" + family + "-turbo", opaque: "provider-opaque", conflicting: family, "minimax-h3": "minimax-h3", "seedance-2.0": family, family + "-mini": "provider-opaque"}),
		canvasTestAccount(8, map[string]any{conflicting: family + "-turbo"}),
	}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	preview, err := policy.Preview(ctx, rows[1].Clone(), 5, "720p")
	require.NoError(t, err)
	want := map[string][]string{family: {standard}, family + "-turbo": {mappedAlias, upstreamAlias, turbo}, family + "-pro-ultra": {combined}}
	for _, row := range preview {
		if row.Mode == "reliable" {
			got := []string{}
			for _, c := range row.Candidates {
				got = append(got, c.SourceModel)
			}
			require.Equal(t, want[row.Family], got, row.Family)
		}
	}
}

func TestCanvasVideoPolicyKeepsVariantsDistinct(t *testing.T) {
	ctx := t.Context()
	source, _, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const base = "seedance-2.0"
	const fast = base + "-fast"
	const mini = base + "-mini"
	price := .2
	rows[0].ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{base, fast, mini}, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(5)}}
	rows[1].FeaturesConfig = map[string]any{"canvas_video": map[string]any{"families": []any{
		canvasTestFamily(base), canvasTestFamily(fast), canvasTestFamily(mini),
	}}}
	cs.mediaAccounts = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{source.ID: {
		canvasTestAccount(1, map[string]any{base: "provider-base", fast: "provider-fast", mini: "provider-mini"}),
	}}}
	policy := NewCanvasVideoPolicyService(cs, &VideoTaskService{provider: NewAccountVideoTaskProvider(nil, nil)}, nil)
	preview, err := policy.Preview(ctx, rows[1].Clone(), 5, "720p")
	require.NoError(t, err)
	want := map[string]string{base: base, fast: fast, mini: mini}
	for _, row := range preview {
		if row.Mode == "reliable" {
			require.Len(t, row.Candidates, 1)
			require.Equal(t, want[row.Family], row.Candidates[0].SourceModel, row.Family)
		}
	}
}

func TestCanvasVideoRequestMatchesModelSizeAliases(t *testing.T) {
	price := .2
	policy, cat, generic := canvasVideoCandidateFixture(t, ChannelModelPricing{
		Platform: PlatformOpenAI, BillingMode: BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: testPtrInt(4),
	})
	for _, name := range []string{"upstream-1920x1080", "upstream-1080x1920", "upstream-999x999"} {
		t.Run(name, func(t *testing.T) {
			route := generic
			route.candidate.UpstreamModel = name
			_, ok := policy.candidate(t.Context(), cat, cat.config.Families[0], route, []byte(`{"prompt":"p","seconds":4,"resolution":"720p"}`))
			require.Equal(t, name == "upstream-999x999", ok)
			_, ok = policy.candidate(t.Context(), cat, cat.config.Families[0], route, []byte(`{"prompt":"p","seconds":4,"resolution":"1080p"}`))
			require.True(t, ok)
		})
	}
	parsed, err := parseCanvasVideoRequest([]byte(`{"model":"seedance-2.5-reliable","prompt":"p","seconds":4,"resolution":"1080x1920"}`), false)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"seedance-2.5-reliable","prompt":"p","seconds":4,"resolution":"1080p"}`, string(parsed.payload))
}

func TestCanvasVideoPolicyRequiresSalesPricingForLegacyConfig(t *testing.T) {
	ctx := t.Context()
	_, sale, cs := exclusiveMediaChannelFixture(PlatformOpenAI)
	rows, err := cs.repo.ListAll(ctx)
	require.NoError(t, err)
	const family = "seedance-2.0-fast"
	legacy := map[string]any{"canvas_video": map[string]any{"families": []any{canvasLegacyTestFamily(family, family+"-sec-a")}}}
	rows[1].FeaturesConfig = legacy
	cs.repo.(*mockChannelRepository).updateFn = func(_ context.Context, ch *Channel) error { rows[1] = *ch; return nil }
	policy := NewCanvasVideoPolicyService(cs, nil, nil)
	_, err = policy.Quote(ctx, 0, sale.ID, family+"-reliable", []byte(`{"prompt":"p","seconds":5,"resolution":"720p"}`), true)
	require.Equal(t, "CANVAS_VIDEO_SALES_PRICING_REQUIRED", infraerrors.Reason(err))
	_, err = cs.Update(ctx, 2, &UpdateChannelInput{Status: StatusDisabled, FeaturesConfig: legacy})
	require.Equal(t, "CANVAS_VIDEO_SALES_PRICING_REQUIRED", infraerrors.Reason(err))
	ch, err := cs.Update(ctx, 2, &UpdateChannelInput{Status: StatusDisabled})
	require.NoError(t, err)
	require.Equal(t, StatusDisabled, ch.Status)
	require.Equal(t, legacy, ch.FeaturesConfig)
	_, err = cs.Update(ctx, 2, &UpdateChannelInput{Status: StatusActive})
	require.Equal(t, "CANVAS_VIDEO_SALES_PRICING_REQUIRED", infraerrors.Reason(err))
	_, err = cs.Update(ctx, 2, &UpdateChannelInput{Status: StatusActive, FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": []any{canvasTestFamily(family)}}}})
	require.NoError(t, err)
}

func TestCanvasVideoSalesPricingValidatesExplicitNumbers(t *testing.T) {
	const family = "seedance-2.5"
	for _, field := range []string{"price_usd", "reference_price_usd"} {
		for _, tc := range []struct {
			name  string
			value any
		}{
			{"zero", 0}, {"null", nil}, {"missing", nil}, {"string", "0"}, {"boolean", false}, {"negative", -1}, {"overflow", json.Number("1e999")},
		} {
			t.Run(field+"/"+tc.name, func(t *testing.T) {
				f := canvasTestFamily(family)
				tier := f["sales_pricing"].(map[string]any)["tiers"].([]any)[1].(map[string]any)
				tier["tier_label"] = "720x1280"
				if tc.name == "missing" {
					delete(tier, field)
				} else {
					tier[field] = tc.value
				}
				ch := &Channel{SourceGroupID: new(int64), FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": []any{f}}}}
				cfg, _, err := readCanvasVideoConfig(ch)
				if tc.name == "zero" {
					require.NoError(t, err)
					require.Len(t, cfg.Families[0].SalesPricing.Tiers, 3)
					require.Equal(t, "720p", cfg.Families[0].SalesPricing.Tiers[1].TierLabel)
				} else {
					require.Equal(t, "INVALID_CANVAS_VIDEO_POLICY", infraerrors.Reason(err))
					require.ErrorContains(t, err, family)
					require.ErrorContains(t, err, "720p")
					require.ErrorContains(t, err, field)
				}
			})
		}
	}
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
				map[string]any{"tier_label": "480x854", "price_usd": 1, "reference_price_usd": 0},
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
		{"optional informational roster", 2, []any{canvasTestFamily("seedance-2.0-fast", "ep-opaque", "agmg-seedance2.5-mini")}, true},
		{"ordinary channel", 1, []any{fast}, false},
		{"missing families", 2, nil, false},
		{"noncanonical family", 2, []any{canvasTestFamily("minimax-h3")}, false},
		{"duplicate family", 2, []any{canvasTestFamily("seedance-2.5"), canvasTestFamily("seedance-2.5")}, false},
		{"ambiguous combination of variants", 2, []any{canvasTestFamily("seedance-2.5-pro-ultra"), canvasTestFamily("seedance-2.5-ultra-pro")}, false},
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
