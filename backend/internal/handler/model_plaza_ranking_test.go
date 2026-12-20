//go:build unit

package handler

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// 从公开 JSON 读取，确保网页和普通 API Key 都能消费相同的结果。
type plazaRankRow struct {
	Name        string
	Recommended bool
	BestValue   bool `json:"best_value"`
}

func plazaRankRows(t *testing.T, g service.PlazaGroup, rates map[int64]float64) []plazaRankRow {
	t.Helper()
	data, err := json.Marshal(toModelPlazaGroupDTO(&g, rates, false))
	require.NoError(t, err)
	var payload struct{ Models []plazaRankRow }
	require.NoError(t, json.Unmarshal(data, &payload))
	return payload.Models
}
func rankedVideo(name, level string, rate *float64, price float64, tier string) service.PlazaModel {
	return service.PlazaModel{Name: name, Platform: service.PlatformOpenAI, Status: &service.UpstreamModelStatus{Level: level, SuccessRate: rate}, Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeVideo, Intervals: []service.PricingInterval{{TierLabel: tier, VideoPricePerSecond: testPtr(price)}}}}
}
func TestPlazaRanking_PublicSortAndBadges(t *testing.T) {
	g := service.PlazaGroup{ID: 5, RateMultiplier: 1, Models: []service.PlazaModel{
		rankedVideo("unknown", "ok", nil, .01, "480p"), rankedVideo("zero", "down", testPtr(0), .02, "480p"), rankedVideo("cheap", "ok", testPtr(96), .08, "720p"), rankedVideo("premium", "ok", testPtr(99), .16, "HD"), rankedVideo("almost", "ok", testPtr(89.6), .12, "720p"), rankedVideo("unstable", "degraded", testPtr(98), .01, "1080p"), rankedVideo("border", "ok", testPtr(90), .12, "720p"),
	}}
	want := []plazaRankRow{{"premium", true, false}, {"unstable", false, false}, {"cheap", true, true}, {"border", true, false}, {"almost", false, false}, {"zero", false, false}, {"unknown", false, false}}
	require.Equal(t, want, plazaRankRows(t, g, nil))
	require.Equal(t, "unknown", g.Models[0].Name)
	// 用户倍率为零时所有实付价相同；独立视频倍率开启后则恢复视频比价。
	want[2].BestValue = false
	require.Equal(t, want, plazaRankRows(t, g, map[int64]float64{5: 0}))
	g.VideoRateIndependent = true
	g.VideoRateMultiplier = .5
	want[2].BestValue = true
	require.Equal(t, want, plazaRankRows(t, g, map[int64]float64{5: 0}))
}
func TestPlazaRanking_DynamicTargetRatesOverrideCompositeVideoRate(t *testing.T) {
	cheap := rankedVideo("cheap", "ok", testPtr(95), 1, "720p")
	premium := rankedVideo("premium", "ok", testPtr(96), 1, "720p")
	cheap.RateMultiplier, premium.RateMultiplier = testPtr(0.2), testPtr(0.8)
	g := service.PlazaGroup{RateMultiplier: 1, VideoRateIndependent: true, VideoRateMultiplier: 0.5, Models: []service.PlazaModel{cheap, premium}}
	require.Equal(t, []plazaRankRow{{"premium", true, false}, {"cheap", true, true}}, plazaRankRows(t, g, nil))
}

func TestPlazaRanking_TiesUsePreviousDisplayOrder(t *testing.T) {
	token := func(name string, official *float64) service.PlazaModel {
		return service.PlazaModel{Name: name, OfficialPricing: &service.PlazaOfficialPricing{OutputPrice: official}}
	}
	g := service.PlazaGroup{Models: []service.PlazaModel{rankedVideo("zzz", "ok", nil, 2, "720p"), token("a", nil), token("a-priced", testPtr(1)), token("z-priced", testPtr(1)), token("premium", testPtr(2))}}
	rows := plazaRankRows(t, g, nil)
	names := []string{}
	for _, r := range rows {
		names = append(names, r.Name)
	}
	require.Equal(t, []string{"premium", "z-priced", "a-priced", "a", "zzz"}, names)
}
func TestPlazaRanking_MultidimensionalPrice(t *testing.T) {
	tier := func(label string, v float64) service.PricingInterval {
		return service.PricingInterval{TierLabel: label, VideoPricePerSecond: testPtr(v)}
	}
	makeModel := func(name string, tiers ...service.PricingInterval) service.PlazaModel {
		m := rankedVideo(name, "ok", testPtr(97), 0, "unused")
		m.Pricing.Intervals = tiers
		return m
	}
	base := []service.PlazaModel{makeModel("crossed", tier("480p", 1), tier("720p", 8)), makeModel("low", tier("720p", 3), tier("480p", 2)), makeModel("expensive", tier("480p", 6), tier("720p", 5)), makeModel("different", tier("1080p", .001))}
	rows := plazaRankRows(t, service.PlazaGroup{Models: base, RateMultiplier: 1}, nil)
	for _, r := range rows {
		require.True(t, r.Recommended)
		require.Equal(t, r.Name == "low", r.BestValue, r.Name)
	}
}
func TestPlazaRanking_DisplayedTierPrices(t *testing.T) {
	value := func(name string, p service.ChannelModelPricing) service.PlazaModel {
		return service.PlazaModel{Name: name, Pricing: &p, Status: &service.UpstreamModelStatus{Level: "ok", SuccessRate: testPtr(95)}}
	}
	check := func(a, b service.PlazaModel, expected bool) {
		t.Helper()
		rows := plazaRankRows(t, service.PlazaGroup{RateMultiplier: 1, Models: []service.PlazaModel{a, b}}, nil)
		for _, r := range rows {
			require.Equal(t, r.Name == a.Name && expected, r.BestValue, r.Name)
		}
	}
	p := service.ChannelModelPricing{BillingMode: service.BillingModeImage, PerRequestPrice: testPtr(1)}
	q := p.Clone()
	q.PerRequestPrice = testPtr(2)
	check(value("alpha-2k", p), value("beta-2k", q), true)
	check(value("alpha-2k", p), value("beta-4k", q), false)
	check(value("alpha", p), value("beta", q), false)
	// 有档位时表格只显示档位价。相同展示价不能靠隐藏的基础价获标。
	tiered := p.Clone()
	tiered.Intervals = []service.PricingInterval{{TierLabel: "2K", PerRequestPrice: testPtr(3)}}
	other := tiered.Clone()
	other.PerRequestPrice = testPtr(4)
	check(value("alpha", tiered), value("beta", other), false)
	p.BillingMode, q.BillingMode = service.BillingModePerRequest, service.BillingModePerRequest
	check(value("alpha-2.5s-720p", p), value("beta-5s-720p", q), false)
	p = service.ChannelModelPricing{BillingMode: service.BillingModeToken, InputPrice: testPtr(2), OutputPrice: testPtr(1), Intervals: []service.PricingInterval{{InputMultiplier: testPtr(.5)}}}
	q = p.Clone()
	q.Intervals[0].InputPrice = testPtr(2)
	check(value("alpha", p), value("beta", q), true)
	q.OutputPrice = testPtr(.5)
	check(value("alpha", p), value("beta", q), false)
	p = service.ChannelModelPricing{BillingMode: service.BillingModeVideoReference, VideoPricePerSecond: testPtr(1), VideoReferencePricePerSecond: testPtr(5)}
	q = p.Clone()
	q.VideoPricePerSecond = testPtr(2)
	q.VideoReferencePricePerSecond = testPtr(4)
	check(value("alpha-720p", p), value("beta-720p", q), false)
}

func TestPlazaRanking_IncomparablePrices(t *testing.T) {
	cheap := rankedVideo("cheap", "ok", testPtr(98), 1, "720p")
	expensive := rankedVideo("expensive", "ok", testPtr(96), 2, "720p")
	for _, tc := range []struct {
		name   string
		change func(*service.PlazaModel)
	}{
		{"不同单位", func(m *service.PlazaModel) {
			m.Pricing.BillingMode = service.BillingModePerRequest
			m.Pricing.Intervals[0].PerRequestPrice = testPtr(2)
		}},
		{"参考视频", func(m *service.PlazaModel) { m.Pricing.BillingMode = service.BillingModeVideoReference }},
		{"缺少价格", func(m *service.PlazaModel) { m.Pricing.Intervals[0].VideoPricePerSecond = nil }},
		{"条件不同", func(m *service.PlazaModel) { m.Pricing.VideoExtraSeconds = 5 }},
		{"相同价格", func(m *service.PlazaModel) { m.Pricing.Intervals[0].VideoPricePerSecond = testPtr(1) }},
		{"不同时段", func(m *service.PlazaModel) {
			m.TimePricing = &service.TimePricingSchedule{Timezone: "UTC", Periods: []service.TimePricingPeriod{{StartTime: "01:00", EndTime: "02:00", Multiplier: .5}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := expensive
			p := m.Pricing.Clone()
			m.Pricing = &p
			tc.change(&m)
			got := plazaRankRows(t, service.PlazaGroup{RateMultiplier: 1, Models: []service.PlazaModel{cheap, m}}, nil)
			require.False(t, got[0].BestValue)
		})
	}
}
