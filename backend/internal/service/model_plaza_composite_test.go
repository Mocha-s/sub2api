//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type plazaAccountsStub map[int64][]Account

func (s plazaAccountsStub) ListModelAvailabilityCandidates(_ context.Context, groupID *int64, _ []string, _ bool) ([]Account, error) {
	return s[*groupID], nil
}

func plazaManagedAccount(id int64, rate float64) Account {
	return Account{ID: id, RateMultiplier: &rate, Credentials: map[string]any{pricingManagedByCredentialKey: pricingManagedByAPIPricingSync}}
}

// newCompositePlazaService 组装：聚合分组 10 → 目标 20(openai, 优先) / 30(anthropic)；
// 聚合分组另直挂一个渠道模型，用来证明配置了目标分组后不再按直挂口径展示。
func newCompositePlazaService(dynamic bool, accounts plazaAccountsStub) *ModelPlazaService {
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
	svc.SetCompositeSupport(resolver, accounts)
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

func TestListPlazaGroups_CompositeExpandsTargetsWithManagedRate(t *testing.T) {
	svc := newCompositePlazaService(true, plazaAccountsStub{
		20: {plazaManagedAccount(1, 0.3), plazaManagedAccount(2, 0.3)},
		30: {{ID: 3}}, // 非托管账号：按聚合分组倍率计费
	})

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	composite := plazaGroupByID(t, out, 10)
	target := plazaGroupByID(t, out, 20)

	require.Len(t, composite.Models, 2)
	claude, gpt := composite.Models[0], composite.Models[1]
	require.Equal(t, "claude-sonnet-4-5", claude.Name)
	require.Equal(t, PlatformAnthropic, claude.Platform)
	require.Nil(t, claude.RateMultiplier, "非托管目标回落到聚合分组倍率")
	require.Equal(t, "gpt-5.5", gpt.Name)
	require.Equal(t, PlatformOpenAI, gpt.Platform)
	require.NotNil(t, gpt.RateMultiplier)
	require.InDelta(t, 0.3, *gpt.RateMultiplier, 1e-12)
	require.Equal(t, target.Models[0].Pricing, gpt.Pricing, "价格取命中目标分组的展示价")
	require.Nil(t, target.Models[0].RateMultiplier, "目标分组自身条目不受聚合展开影响")
}

func TestListPlazaGroups_CompositeManagedRateFallsBack(t *testing.T) {
	cases := map[string]struct {
		dynamic  bool
		accounts plazaAccountsStub
	}{
		"动态倍率关闭":   {false, plazaAccountsStub{20: {plazaManagedAccount(1, 0.3)}}},
		"托管倍率不一致":  {true, plazaAccountsStub{20: {plazaManagedAccount(1, 0.3), plazaManagedAccount(2, 0.4)}}},
		"托管与非托管混合": {true, plazaAccountsStub{20: {plazaManagedAccount(1, 0.3), {ID: 2}}}},
		"没有账号":     {true, plazaAccountsStub{}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := newCompositePlazaService(tc.dynamic, tc.accounts).ListGroups(context.Background())
			require.NoError(t, err)
			for _, m := range plazaGroupByID(t, out, 10).Models {
				require.Nil(t, m.RateMultiplier, m.Name)
			}
		})
	}
}

// 生产组 28：账号倍率各异，但每个模型只由映射认领它的账号服务，计费按该账号倍率。
func TestListPlazaGroups_CompositeManagedRateUsesAccountsServingTheModel(t *testing.T) {
	serving := plazaManagedAccount(1, 0.3)
	serving.Credentials["model_mapping"] = map[string]any{"gpt-5.5": "gpt-5.5"}
	other := plazaManagedAccount(2, 0.4)
	other.Credentials["model_mapping"] = map[string]any{"seedance-x": "seedance-x"}
	svc := newCompositePlazaService(true, plazaAccountsStub{20: {serving, other}})

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	for _, m := range plazaGroupByID(t, out, 10).Models {
		if m.Name == "gpt-5.5" {
			require.NotNil(t, m.RateMultiplier)
			require.InDelta(t, 0.3, *m.RateMultiplier, 1e-12)
			return
		}
	}
	t.Fatal("gpt-5.5 not listed")
}

func TestListPlazaGroups_CompositeWithoutTargetsKeepsDirectChannels(t *testing.T) {
	groups := []Group{{ID: 10, Name: "composite", Platform: PlatformComposite, RateMultiplier: 1, Status: StatusActive}}
	svc := newPlazaService([]Channel{plazaPricedChannel(1, "direct", []int64{10}, PlatformOpenAI, "gpt-5.5")}, groups, nil)
	resolver := NewCompositeRouteResolver(compositeRouteRepoStub{})
	resolver.SetTargetRepository(compositeTargetRepoStub{})
	svc.SetCompositeSupport(resolver, plazaAccountsStub{})

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, []string{"gpt-5.5"}, []string{out[0].Models[0].Name})
}

func TestPlazaManagedTargetRate_RoundsFloatNoise(t *testing.T) {
	a := plazaManagedAccount(1, 0.151)
	a.Credentials[pricingMarkupFactorCredentialKey] = 3.0
	b := plazaManagedAccount(2, 0.453)
	got := plazaManagedTargetRate([]Account{a, b})
	require.NotNil(t, got, "噪声不应让同一倍率被判为不一致")
	require.Equal(t, 0.453, *got)
}

func TestListPlazaGroups_CompositeKeepsUpstreamStatus(t *testing.T) {
	svc := newCompositePlazaService(false, plazaAccountsStub{})
	status := &UpstreamModelStatusService{}
	status.view.Store(&upstreamStatusView{byModel: map[upstreamStatusKey][]UpstreamModelStatus{
		{20, PlatformOpenAI, "gpt-5.5"}: {{Level: UpstreamStatusOK, UpdatedAt: time.Now()}},
	}})
	svc.statusService = status

	out, err := svc.ListGroups(context.Background())
	require.NoError(t, err)
	require.NotNil(t, plazaGroupByID(t, out, 20).Models[0].Status, "普通分组状态不受影响")
	var gpt *PlazaModel
	for i, m := range plazaGroupByID(t, out, 10).Models {
		if m.Name == "gpt-5.5" {
			gpt = &plazaGroupByID(t, out, 10).Models[i]
		}
	}
	require.NotNil(t, gpt)
	require.NotNil(t, gpt.Status, "聚合分组沿用命中目标分组的线路状态")
}
