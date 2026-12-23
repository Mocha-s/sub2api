//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newCompositePlazaService(dynamic bool) *ModelPlazaService {
	groups := []Group{
		{ID: 10, Name: "composite", Platform: PlatformComposite, RateMultiplier: 1, Status: StatusActive, DynamicRateBillingEnabled: dynamic},
		{ID: 20, Name: "oa", Platform: PlatformOpenAI, RateMultiplier: 0.5, Status: StatusActive},
		{ID: 30, Name: "an", Platform: PlatformAnthropic, RateMultiplier: 0.8, Status: StatusActive},
	}
	channels := []Channel{
		plazaPricedChannel(1, "oa", []int64{20}, PlatformOpenAI, "gpt-5.5"),
		plazaPricedChannel(2, "an", []int64{30}, PlatformAnthropic, "claude-sonnet-4-5"),
		plazaPricedChannel(3, "direct", []int64{10}, PlatformOpenAI, "legacy-direct"),
	}
	resolver := NewCompositeRouteResolver(compositeRouteRepoStub{})
	resolver.SetTargetRepository(compositeTargetRepoStub{targets: []CompositeGroupTarget{
		{ID: 1, CompositeGroupID: 10, TargetGroupID: 20, Priority: 1, Enabled: true, TargetGroup: &groups[1]},
		{ID: 2, CompositeGroupID: 10, TargetGroupID: 30, Priority: 2, Enabled: true, TargetGroup: &groups[2]},
	}})
	svc := newPlazaService(channels, groups, nil)
	svc.SetCompositeSupport(resolver)
	return svc
}

func plazaGroupByID(t *testing.T, groups []PlazaGroup, id int64) PlazaGroup {
	t.Helper()
	for _, g := range groups {
		if g.ID == id {
			return g
		}
	}
	t.Fatalf("group %d not listed", id)
	return PlazaGroup{}
}

func TestListPlazaGroups_CompositeExpandsTargetsWithTheirRates(t *testing.T) {
	out, err := newCompositePlazaService(true).ListGroups(context.Background())
	require.NoError(t, err)
	composite := plazaGroupByID(t, out, 10)
	require.Len(t, composite.Models, 2)
	claude, gpt := composite.Models[0], composite.Models[1]
	require.Equal(t, "claude-sonnet-4-5", claude.Name)
	require.Equal(t, testPtrFloat64(0.8), claude.RateMultiplier)
	require.Equal(t, int64(30), claude.RateGroupID)
	require.Equal(t, "gpt-5.5", gpt.Name)
	require.Equal(t, PlatformOpenAI, gpt.Platform)
	require.Equal(t, testPtrFloat64(0.5), gpt.RateMultiplier)
	require.Equal(t, int64(20), gpt.RateGroupID)
	target := plazaGroupByID(t, out, 20)
	require.Equal(t, target.Models[0].Pricing, gpt.Pricing)
	require.Nil(t, target.Models[0].RateMultiplier)
}

func TestListPlazaGroups_CompositeSourceIndependentMediaRateOverridesTargetRate(t *testing.T) {
	imagePrice := 1.5
	groups := []Group{
		{ID: 10, Name: "composite", Platform: PlatformComposite, RateMultiplier: 1, Status: StatusActive,
			DynamicRateBillingEnabled: true, ImageRateIndependent: true, ImageRateMultiplier: .4},
		{ID: 20, Name: "image-target", Platform: PlatformOpenAI, RateMultiplier: 2, Status: StatusActive},
	}
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{20}, ModelPricing: []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{"gpt-image-2"}, BillingMode: BillingModeImage, PerRequestPrice: &imagePrice,
	}}}
	resolver := NewCompositeRouteResolver(compositeRouteRepoStub{})
	resolver.SetTargetRepository(compositeTargetRepoStub{targets: []CompositeGroupTarget{{
		ID: 1, CompositeGroupID: 10, TargetGroupID: 20, Enabled: true, TargetGroup: &groups[1],
	}}})
	svc := newPlazaService([]Channel{channel}, groups, nil)
	svc.SetCompositeSupport(resolver)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	model := plazaModelsByName(plazaGroupByID(t, out, 10).Models)["gpt-image-2"]
	require.Equal(t, testPtrFloat64(.4), model.RateMultiplier,
		"source independent image rate must take precedence over the target group's 2x default")
	require.Equal(t, int64(20), model.RateGroupID)
	require.InDelta(t, 2, model.RateGroupDefault, 1e-12)
}

func TestListPlazaGroups_CompositeGeminiQuoteFollowsGroupSwitch(t *testing.T) {
	const banana, banana8K = "gemini-nano-banana-3", "gemini-nano-banana-3-8K"
	groups := []Group{
		{ID: 15, Platform: PlatformGemini, Status: StatusActive, RateMultiplier: 0.151, AllowImageGeneration: true},
		{ID: 41, Platform: PlatformComposite, Status: StatusActive, RateMultiplier: 1, DynamicRateBillingEnabled: true},
	}
	channel := Channel{Status: StatusActive, GroupIDs: []int64{15}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformGemini, Models: []string{banana}, BillingMode: BillingModeImage, PerRequestPrice: testPtrFloat64(1.5)},
		{Platform: PlatformGemini, Models: []string{banana8K}, BillingMode: BillingModeImage, PerRequestPrice: testPtrFloat64(2.5), Intervals: []PricingInterval{{TierLabel: "8K", PerRequestPrice: testPtrFloat64(2.5)}}},
	}}
	resolver := NewCompositeRouteResolver(compositeRouteRepoStub{})
	resolver.SetTargetRepository(compositeTargetRepoStub{targets: []CompositeGroupTarget{
		{CompositeGroupID: 41, TargetGroupID: 15, Enabled: true, TargetGroup: &groups[0]},
	}})
	svc := newPlazaService([]Channel{channel}, groups, nil)
	svc.SetCompositeSupport(resolver)
	quote := func() map[string]PlazaModel {
		t.Helper()
		out, err := svc.ListGroups(context.Background())
		require.NoError(t, err)
		models := plazaModelsByName(plazaGroupByID(t, out, 41).Models)
		require.Len(t, models, 2)
		return models
	}
	models := quote()
	for _, name := range []string{banana, banana8K} {
		require.Equal(t, testPtrFloat64(0.151), models[name].RateMultiplier, name)
	}
	require.InDelta(t, 0.2265, *models[banana].Pricing.PerRequestPrice**models[banana].RateMultiplier, 1e-12)
	require.InDelta(t, 0.3775, *models[banana8K].Pricing.PerRequestPrice**models[banana8K].RateMultiplier, 1e-12)

	// 复用同一份路由缓存，目标组倍率和开关应立即反映在报价上。
	groups[0].RateMultiplier = 0.2
	models = quote()
	for _, name := range []string{banana, banana8K} {
		require.Equal(t, testPtrFloat64(0.2), models[name].RateMultiplier, name)
	}
	groups[1].DynamicRateBillingEnabled = false
	groups[1].RateMultiplier = 0.8
	models = quote()
	for _, name := range []string{banana, banana8K} {
		require.Nil(t, models[name].RateMultiplier, name)
	}
}

func TestListPlazaGroups_CompositeWithoutTargetsKeepsDirectChannels(t *testing.T) {
	groups := []Group{{ID: 10, Name: "composite", Platform: PlatformComposite, RateMultiplier: .4, Status: StatusActive}}
	svc := newPlazaService([]Channel{plazaPricedChannel(1, "direct", []int64{10}, PlatformOpenAI, "gpt-5.5")}, groups, nil)
	resolver := NewCompositeRouteResolver(compositeRouteRepoStub{})
	resolver.SetTargetRepository(compositeTargetRepoStub{})
	svc.SetCompositeSupport(resolver)

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, []string{"gpt-5.5"}, []string{out[0].Models[0].Name})
	require.Nil(t, out[0].Models[0].RateMultiplier)
	groups[0].DynamicRateBillingEnabled = true
	out, err = svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Equal(t, testPtrFloat64(.4), out[0].Models[0].RateMultiplier)
}

func TestListPlazaGroups_CompositeKeepsUpstreamStatus(t *testing.T) {
	svc := newCompositePlazaService(false)
	status := &UpstreamModelStatusService{}
	status.view.Store(&upstreamStatusView{byModel: map[upstreamStatusKey][]UpstreamModelStatus{
		{20, PlatformOpenAI, "gpt-5.5"}: {{Level: UpstreamStatusOK, UpdatedAt: time.Now()}},
	}})
	svc.statusService = status

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.NotNil(t, plazaGroupByID(t, out, 20).Models[0].Status, "普通分组状态不受影响")
	models := plazaModelsByName(plazaGroupByID(t, out, 10).Models)
	require.NotNil(t, models["gpt-5.5"].Status, "聚合分组沿用命中目标分组的线路状态")
}

func TestCanvasPlazaRetargetInvalidatesCachedPricing(t *testing.T) {
	svc := newCompositePlazaService(true)
	groups := svc.groupRepo.(*stubGroupRepoForAvailable).activeGroups
	groups[0].HiddenFromUsers = true
	first, err := svc.ListGroups(t.Context())
	require.NoError(t, err)
	require.Len(t, plazaGroupByID(t, first, 10).Models, 2)
	groups[0].UpdatedAt = time.Now()
	svc.compositeRoutes.SetTargetRepository(compositeTargetRepoStub{targets: []CompositeGroupTarget{
		{ID: 2, CompositeGroupID: 10, TargetGroupID: 30, Priority: 100, Enabled: true, TargetGroup: &groups[2]},
	}})
	second, err := svc.ListGroups(t.Context())
	require.NoError(t, err)
	g := plazaGroupByID(t, second, 10)
	require.True(t, g.HiddenFromUsers)
	require.Len(t, g.Models, 1)
	require.Equal(t, int64(30), g.Models[0].RateGroupID)
	require.Equal(t, .8, *g.Models[0].RateMultiplier)
}
