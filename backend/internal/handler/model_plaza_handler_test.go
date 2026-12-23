//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func plazaGroups() []service.PlazaGroup {
	return []service.PlazaGroup{
		{ID: 1, Name: "public-standard", Platform: "anthropic", SubscriptionType: "standard", RateMultiplier: 1},
		{ID: 2, Name: "exclusive-a", Platform: "anthropic", IsExclusive: true, RateMultiplier: 0.5},
		{ID: 3, Name: "public-subscription", Platform: "openai", SubscriptionType: "subscription", RateMultiplier: 1},
		{ID: 4, Name: "exclusive-b", Platform: "openai", IsExclusive: true, RateMultiplier: 0.8},
	}
}

func TestFilterPlazaVisibleGroups_AnonymousSeesOnlyNonExclusive(t *testing.T) {
	// 匿名(allowedExclusive == nil):仅非专属分组;订阅型公开分组照常可见(橱窗语义)。
	visible := filterPlazaVisibleGroups(plazaGroups(), nil, false)
	require.Len(t, visible, 2)
	ids := []int64{visible[0].ID, visible[1].ID}
	require.ElementsMatch(t, []int64{1, 3}, ids)
}

func TestFilterPlazaVisibleGroups_AuthedSeesGrantedExclusive(t *testing.T) {
	// 登录:非专属 + 授权的专属;未授权的专属仍不可见。
	allowed := map[int64]struct{}{2: {}}
	visible := filterPlazaVisibleGroups(plazaGroups(), allowed, false)
	require.Len(t, visible, 3)
	ids := make([]int64, 0, len(visible))
	for _, g := range visible {
		ids = append(ids, g.ID)
	}
	require.ElementsMatch(t, []int64{1, 2, 3}, ids)
}

func TestFilterPlazaVisibleGroups_AuthedEmptySetSeesNoExclusive(t *testing.T) {
	// 登录但无任何专属授权(空集合,非 nil):与匿名同样只见非专属,
	// 但语义区分要保持——空集合不能被当作 nil 匿名分支。
	visible := filterPlazaVisibleGroups(plazaGroups(), map[int64]struct{}{}, false)
	require.Len(t, visible, 2)
}

func TestFilterPlazaVisibleGroups_RestrictedUserSeesOnlyGrantedPublic(t *testing.T) {
	// 开启公开分组限制后，公开分组也必须落在授权集合内，否则用户会在广场
	// 看到自己实际绑定不了的分组。
	allowed := map[int64]struct{}{1: {}, 2: {}}
	visible := filterPlazaVisibleGroups(plazaGroups(), allowed, true)
	ids := make([]int64, 0, len(visible))
	for _, g := range visible {
		ids = append(ids, g.ID)
	}
	// 3 是未授权的公开分组，受限后不可见；4 是未授权的专属分组，一贯不可见。
	require.ElementsMatch(t, []int64{1, 2}, ids)
}

func TestFilterPlazaVisibleGroups_RestrictionDoesNotAffectAnonymous(t *testing.T) {
	// 匿名没有用户记录，限制标志无从谈起，可见性必须与未受限时一致。
	visible := filterPlazaVisibleGroups(plazaGroups(), nil, true)
	ids := make([]int64, 0, len(visible))
	for _, g := range visible {
		ids = append(ids, g.ID)
	}
	require.ElementsMatch(t, []int64{1, 3}, ids)
}

func TestFilterPlazaTeamKeyGroups_OnlyBoundStandardGroup(t *testing.T) {
	visible := filterPlazaVisibleGroups(plazaGroups(), map[int64]struct{}{2: {}, 3: {}}, false)
	id := func(v int64) *int64 { return &v }

	got := filterPlazaTeamKeyGroups(visible, id(1))
	require.Len(t, got, 1)
	require.Equal(t, int64(1), got[0].ID)
	// 订阅分组团队网关不服务；未授权、未绑定都不展示。
	require.Empty(t, filterPlazaTeamKeyGroups(visible, id(3)))
	require.Empty(t, filterPlazaTeamKeyGroups(visible, id(4)))
	require.Empty(t, filterPlazaTeamKeyGroups(visible, nil))
	require.Len(t, visible, 3, "过滤不得改写入参")
}

func TestFilterPlazaBoundGroup_PersonalKeyOnlyBoundGroup(t *testing.T) {
	visible := filterPlazaVisibleGroups(plazaGroups(), map[int64]struct{}{2: {}, 3: {}}, false)

	got := filterPlazaBoundGroup(visible, 3)
	require.Len(t, got, 1)
	require.Equal(t, int64(3), got[0].ID, "订阅分组也保留：个人 Key 绑定订阅分组时按它计费")
	require.Empty(t, filterPlazaBoundGroup(visible, 4), "绑定分组不可见时不借用其他分组的价格")
	require.Len(t, visible, 3, "过滤不得改写入参")
}

func TestModelPlazaHandler_NilSettingServiceFailsClosed404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &ModelPlazaHandler{} // settingService == nil → fail-closed
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza", nil)

	h.Get(c)

	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestPlazaDynamicUserRate(t *testing.T) {
	g := service.PlazaGroup{ID: 41, RateMultiplier: .8, Models: []service.PlazaModel{
		{Name: "dynamic", RateMultiplier: testPtr(.15)},
	}}
	dto := toModelPlazaGroupDTO(&g, map[int64]float64{41: .8}, false)
	require.InDelta(t, .12, *dto.Models[0].RateMultiplier, 1e-12)
	require.Equal(t, .15, *toModelPlazaGroupDTO(&g, nil, false).Models[0].RateMultiplier)
	g.Models[0].RateMultiplier = testPtr(.123456789)
	dto = toModelPlazaGroupDTO(&g, map[int64]float64{41: .8}, false)
	require.Equal(t, *g.Models[0].RateMultiplier*.8, *dto.Models[0].RateMultiplier)
}

func TestPlazaDynamicCompositeUsesEachModelTargetRate(t *testing.T) {
	g := service.PlazaGroup{ID: 41, Platform: service.PlatformComposite, RateMultiplier: 1, Models: []service.PlazaModel{
		{Name: "video-per-request", RateMultiplier: testPtr(.151), RateGroupID: 19, RateGroupDefault: .151},
		{Name: "video-per-second", RateMultiplier: testPtr(.3), RateGroupID: 20, RateGroupDefault: .5},
		{Name: "zero-base", RateMultiplier: testPtr(.2), RateGroupID: 21},
	}}
	for _, tc := range []struct {
		rates map[int64]float64
		want  map[string]float64
	}{
		{map[int64]float64{19: 1.51, 20: 5, 21: 9, 41: 2}, map[string]float64{"video-per-request": 1.51, "video-per-second": 3, "zero-base": .4}},
		{map[int64]float64{19: 0, 41: 2}, map[string]float64{"video-per-request": 0, "video-per-second": .6, "zero-base": .4}},
	} {
		dto := toModelPlazaGroupDTO(&g, tc.rates, false)
		require.Equal(t, 2., *dto.UserRateMultiplier)
		got := make(map[string]float64)
		for _, m := range dto.Models {
			got[m.Name] = *m.RateMultiplier
		}
		require.InDeltaMapValues(t, tc.want, got, 1e-12)
	}
}

func TestToModelPlazaGroupDTO_UserRateAndFieldWhitelist(t *testing.T) {
	g := service.PlazaGroup{
		ID: 2, Name: "vip", Description: "d", Platform: "anthropic",
		SubscriptionType: "standard", RateMultiplier: 1, IsExclusive: true,
		VideoRateIndependent: true, VideoRateMultiplier: 0.7,
		Models: []service.PlazaModel{{
			Name:     "claude-sonnet",
			Platform: "anthropic",
			Pricing: &service.ChannelModelPricing{
				BillingMode: service.BillingModeToken,
				InputPrice:  testPtr(3e-6),
			},
			OfficialPricing: &service.PlazaOfficialPricing{
				InputPrice:     testPtr(3e-6),
				CacheReadPrice: testPtr(3e-7),
			},
		}},
	}

	// 有专属倍率:user_rate_multiplier 序列化输出
	dto := toModelPlazaGroupDTO(&g, map[int64]float64{2: 0.5}, false)
	raw, err := json.Marshal(dto)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))

	for _, key := range []string{
		"id", "name", "description", "platform", "subscription_type",
		"rate_multiplier", "user_rate_multiplier", "is_exclusive", "models",
		"peak_rate_enabled", "peak_start", "peak_end", "peak_rate_multiplier",
		"image_rate_independent", "image_rate_multiplier", "long_context_pricing_enabled",
		"video_rate_independent", "video_rate_multiplier",
	} {
		_, exists := decoded[key]
		require.Truef(t, exists, "plaza group DTO must expose %q", key)
	}
	require.InDelta(t, 0.5, decoded["user_rate_multiplier"].(float64), 1e-9)
	require.Equal(t, true, decoded["video_rate_independent"])
	require.Equal(t, 0.7, decoded["video_rate_multiplier"])

	// 模型条目:pricing + official_pricing 并存;official 缺失字段输出 null 而非省略
	models := decoded["models"].([]any)
	require.Len(t, models, 1)
	model := models[0].(map[string]any)
	require.Contains(t, model, "pricing")
	require.Contains(t, model, "official_pricing")
	official := model["official_pricing"].(map[string]any)
	require.Contains(t, official, "input_price")
	require.Contains(t, official, "cache_read_price")
	_, has1h := official["cache_write_1h_price"]
	require.False(t, has1h, "1h 缓存写价为 nil 时应 omitempty")
	_, hasOfficialIntervals := official["intervals"]
	require.False(t, hasOfficialIntervals, "官方无阶梯时 intervals 应 omitempty")
	_, hasBasis := model["long_context_basis"]
	require.False(t, hasBasis, "单档模型不输出 long_context_basis")
	_, hasTimePricing := model["time_pricing"]
	require.False(t, hasTimePricing, "无分时时不输出 time_pricing")

	// 无专属倍率:user_rate_multiplier 整个字段省略
	dtoNoRate := toModelPlazaGroupDTO(&g, nil, false)
	rawNoRate, err := json.Marshal(dtoNoRate)
	require.NoError(t, err)
	var decodedNoRate map[string]any
	require.NoError(t, json.Unmarshal(rawNoRate, &decodedNoRate))
	_, hasRate := decodedNoRate["user_rate_multiplier"]
	require.False(t, hasRate, "无专属倍率时 user_rate_multiplier 应 omitempty")
}

func TestToModelPlazaOfficialPricing_NilPassthrough(t *testing.T) {
	require.Nil(t, toModelPlazaOfficialPricing(nil))
}

func TestToModelPlazaGroupDTO_LongContextTiersAndBasis(t *testing.T) {
	maxTokens := 272000
	g := service.PlazaGroup{
		ID: 3, Name: "ladder", Platform: "openai", SubscriptionType: "standard", RateMultiplier: 1,
		LongContextPricingEnabled: true,
		Models: []service.PlazaModel{{
			Name:     "gpt-5.4",
			Platform: "openai",
			Pricing: &service.ChannelModelPricing{
				BillingMode: service.BillingModeToken,
				InputPrice:  testPtr(2.5e-6),
				Intervals: []service.PricingInterval{
					{MinTokens: 0, MaxTokens: &maxTokens, TierLabel: "≤272K", InputPrice: testPtr(2.5e-6)},
					{MinTokens: 272000, TierLabel: ">272K", InputPrice: testPtr(5e-6)},
				},
			},
			OfficialPricing: &service.PlazaOfficialPricing{
				InputPrice: testPtr(2.5e-6),
				Intervals: []service.PricingInterval{
					{MinTokens: 0, MaxTokens: &maxTokens, TierLabel: "≤272K", InputPrice: testPtr(2.5e-6)},
					{MinTokens: 272000, TierLabel: ">272K", InputPrice: testPtr(5e-6)},
				},
			},
			LongContextBasis: service.ContextPricingBasisWholeRequest,
		}},
	}

	raw, err := json.Marshal(toModelPlazaGroupDTO(&g, nil, false))
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, true, decoded["long_context_pricing_enabled"])

	model := decoded["models"].([]any)[0].(map[string]any)
	require.Equal(t, "whole_request", model["long_context_basis"])

	pricing := model["pricing"].(map[string]any)
	paidTiers := pricing["intervals"].([]any)
	require.Len(t, paidTiers, 2)
	require.Equal(t, ">272K", paidTiers[1].(map[string]any)["tier_label"])

	official := model["official_pricing"].(map[string]any)
	officialTiers := official["intervals"].([]any)
	require.Len(t, officialTiers, 2)
	first := officialTiers[0].(map[string]any)
	require.Equal(t, "≤272K", first["tier_label"])
	require.InDelta(t, 272000, first["max_tokens"].(float64), 0)
	require.Contains(t, first, "cache_write_price", "区间 DTO 字段齐全（nil 输出 null）")
}

func TestToModelPlazaGroupDTO_TimePricing(t *testing.T) {
	g := service.PlazaGroup{
		ID: 4, Name: "cn", Platform: "deepseek", SubscriptionType: "standard", RateMultiplier: 1,
		Models: []service.PlazaModel{{
			Name:     "deepseek-chat",
			Platform: "deepseek",
			Pricing:  &service.ChannelModelPricing{BillingMode: service.BillingModeToken, InputPrice: testPtr(0.28e-6)},
			TimePricing: &service.TimePricingSchedule{Timezone: "Asia/Shanghai", Periods: []service.TimePricingPeriod{
				{StartTime: "00:30", EndTime: "08:30", Multiplier: 0.5},
			}},
		}, {
			Name:     "deepseek-reasoner",
			Platform: "deepseek",
			Pricing:  &service.ChannelModelPricing{BillingMode: service.BillingModeToken, InputPrice: testPtr(0.56e-6)},
			TimePricing: &service.TimePricingSchedule{Timezone: "Asia/Shanghai", WeekdaysOnly: true, Periods: []service.TimePricingPeriod{
				{StartTime: "00:30", EndTime: "08:30", Multiplier: 0.5},
			}},
		}},
	}
	raw, err := json.Marshal(toModelPlazaGroupDTO(&g, nil, false))
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	byName := map[string]map[string]any{}
	for _, row := range decoded["models"].([]any) {
		m := row.(map[string]any)
		byName[m["name"].(string)] = m
	}
	tp := byName["deepseek-chat"]["time_pricing"].(map[string]any)
	require.Equal(t, "Asia/Shanghai", tp["timezone"])
	_, hasWeekdaysOnly := tp["weekdays_only"]
	require.False(t, hasWeekdaysOnly, "未开启仅工作日时字段省略")
	periods := tp["periods"].([]any)
	require.Len(t, periods, 1)
	first := periods[0].(map[string]any)
	require.Equal(t, "00:30", first["start_time"])
	require.Equal(t, "08:30", first["end_time"])
	require.InDelta(t, 0.5, first["multiplier"].(float64), 1e-12)

	weekdaysTP := byName["deepseek-reasoner"]["time_pricing"].(map[string]any)
	require.Equal(t, true, weekdaysTP["weekdays_only"])
}

func TestFilterPlazaVisibleGroups_SubscribedExclusiveGroup(t *testing.T) {
	groups := []service.PlazaGroup{
		{ID: 42, IsExclusive: true, SubscriptionType: "subscription"},
		{ID: 43, IsExclusive: true, SubscriptionType: "subscription"},
		{ID: 44, IsExclusive: true, SubscriptionType: "standard"},
	}
	require.Empty(t, filterPlazaVisibleGroups(groups, nil, false))
	for _, restricted := range []bool{false, true} {
		visible := filterPlazaVisibleGroups(groups, map[int64]struct{}{42: {}}, restricted)
		require.Len(t, visible, 1)
		require.Equal(t, int64(42), visible[0].ID)
	}
}

type plazaVarySettingRepo struct{ service.SettingRepository }

func (plazaVarySettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{service.SettingKeyModelPlazaEnabled: "true"}, nil
}

type plazaVaryChannelRepo struct {
	service.ChannelRepository
	channels []service.Channel
}

func (r plazaVaryChannelRepo) ListAll(context.Context) ([]service.Channel, error) {
	return r.channels, nil
}

type plazaVaryGroupRepo struct {
	service.GroupRepository
	groups []service.Group
}

func (r plazaVaryGroupRepo) ListActive(context.Context) ([]service.Group, error) {
	return r.groups, nil
}

type plazaRatesRepo struct {
	service.UserGroupRateRepository
}

func (plazaRatesRepo) GetByUserID(_ context.Context, userID int64) (map[int64]float64, error) {
	if userID == 2 {
		return map[int64]float64{41: .5}, nil
	}
	return map[int64]float64{41: .8}, nil
}

type plazaMemberRepo struct {
	service.UserRepository
	extraAllowedGroups []int64
}

func (r plazaMemberRepo) GetByID(_ context.Context, userID int64) (*service.User, error) {
	user := &service.User{ID: userID, RestrictPublicGroups: true}
	if userID == 1 {
		user.AllowedGroups = append([]int64{41}, r.extraAllowedGroups...)
	}
	return user, nil
}

func TestModelPlazaHandler_DynamicPersonalAndTeamKey(t *testing.T) {
	group := service.Group{ID: 41, Platform: service.PlatformComposite, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, DynamicRateBillingEnabled: true, RateMultiplier: .4}
	channel := service.Channel{ID: 1, Status: service.StatusActive, GroupIDs: []int64{41}, ModelPricing: []service.ChannelModelPricing{{
		Platform: service.PlatformOpenAI, Models: []string{"gpt-5.5"}, BillingMode: service.BillingModeToken, InputPrice: testPtr(3e-6),
	}}}
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{channel}}, plazaVaryGroupRepo{groups: []service.Group{group}}, nil, nil, nil, nil)
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{}, nil, &canvasHandlerSubRepo{}, plazaRatesRepo{}, nil, cfg)
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
	key := &service.APIKey{UserID: 1, GroupID: &group.ID}
	request := func() modelPlazaGroup {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza", nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		c.Set(string(middleware.ContextKeyAPIKey), key)
		h.Get(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct{ Data modelPlazaResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Data.Groups, 1)
		require.Len(t, resp.Data.Groups[0].Models, 1)
		return resp.Data.Groups[0]
	}
	personal := request()
	require.Equal(t, .8, *personal.UserRateMultiplier)
	require.InDelta(t, .32, *personal.Models[0].RateMultiplier, 1e-12)
	key.TeamID = new(int64(9))
	key.Team = &service.Team{ID: 9, OwnerUserID: 2}
	team := request()
	require.NotNil(t, team.UserRateMultiplier)
	require.Equal(t, .5, *team.UserRateMultiplier)
	require.InDelta(t, .5, *team.Models[0].RateMultiplier, 1e-12)
	key.Team = nil
	missingOwner := request()
	require.Nil(t, missingOwner.UserRateMultiplier)
	require.Equal(t, .4, *missingOwner.Models[0].RateMultiplier)
}

func TestModelPlazaHandler_VaryKeepsCORSOrigin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewModelPlazaHandler(
		service.NewModelPlazaService(plazaVaryChannelRepo{}, plazaVaryGroupRepo{}, nil, nil, nil, nil),
		nil,
		service.NewSettingService(plazaVarySettingRepo{}, &config.Config{}),
	)
	r := gin.New()
	r.Use(middleware.CORS(config.CORSConfig{AllowedOrigins: []string{"https://a.example", "https://b.example"}}))
	r.GET("/api/v1/model-plaza", h.Get)

	for _, origin := range []string{"https://a.example", "https://b.example"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Accept-Language", "en")
		w := httptest.NewRecorder()

		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, origin, w.Header().Get("Access-Control-Allow-Origin"))
		// 共享缓存需同时按来源与语言区分，否则 A 来源的响应可能被复用给 B。
		require.Equal(t, []string{"Origin", "Accept-Language"}, w.Header().Values("Vary"))
	}
}

func TestToModelPlazaModelStatus(t *testing.T) {
	require.Nil(t, toModelPlazaModelStatus(nil))
	rate, sec := 91.6, 763.4
	got := toModelPlazaModelStatus(&service.UpstreamModelStatus{Level: service.UpstreamStatusOK, SuccessRate: &rate, CompletionSeconds: &sec, WindowMinutes: 1440})
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.JSONEq(t, `{"level":"ok","success_rate":92,"completion_seconds":763,"window_minutes":1440,"updated_at":"0001-01-01T00:00:00Z"}`, string(raw))
	raw, _ = json.Marshal(toModelPlazaModelStatus(&service.UpstreamModelStatus{Level: service.UpstreamStatusDown}))
	require.NotContains(t, string(raw), "success_rate")

	zero := 0.0
	raw, err = json.Marshal(toModelPlazaModelStatus(&service.UpstreamModelStatus{
		Level: service.UpstreamStatusDown, SuccessRate: &zero, CompletionSeconds: &sec, CompletionStatistic: "p50",
		History: &service.UpstreamStatusHistory{Kind: "health", States: []string{"unknown", "down"}}, WindowMinutes: 1440,
	}))
	require.NoError(t, err)
	require.JSONEq(t, `{"level":"down","success_rate":0,"completion_seconds":763,"completion_statistic":"p50","history":{"kind":"health","states":["unknown","down"]},"window_minutes":1440,"updated_at":"0001-01-01T00:00:00Z"}`, string(raw))
}

func TestCanvasPlazaBoundGroupOnly(t *testing.T) {
	groups := plazaVaryGroupRepo{groups: []service.Group{
		{ID: 41, Platform: service.PlatformComposite, SubscriptionType: "standard", HiddenFromUsers: true, IsExclusive: true},
		{ID: 42, Platform: service.PlatformComposite, SubscriptionType: "standard", HiddenFromUsers: true},
		{ID: 43, Platform: service.PlatformOpenAI, SubscriptionType: "standard"},
	}}
	ch := service.Channel{ID: 1, Status: "active", GroupIDs: []int64{41, 42, 43}, ModelPricing: []service.ChannelModelPricing{{
		Platform: service.PlatformOpenAI, Models: []string{"gpt-5.5"}, BillingMode: service.BillingModeToken, InputPrice: testPtr(3e-6),
	}}}
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{ch}}, groups, nil, nil, nil, nil)
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{}, groups, &canvasHandlerSubRepo{}, plazaRatesRepo{}, nil, cfg)
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
	id := int64(41)
	for _, tc := range []struct {
		name string
		key  *service.APIKey
		want int64
	}{
		{"anonymous", nil, 43}, {"jwt", nil, 0}, {"ordinary", &service.APIKey{GroupID: &id}, 0},
		{"unbound", &service.APIKey{Source: "canvas"}, 0},
		{"personal", &service.APIKey{GroupID: &id, Source: "canvas"}, 41},
		{"team", &service.APIKey{GroupID: &id, Source: "canvas", TeamID: new(int64(2)), Team: &service.Team{OwnerUserID: 2}}, 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/api/v1/model-plaza", nil)
			if tc.name != "anonymous" {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
			}
			if tc.key != nil {
				c.Set(string(middleware.ContextKeyAPIKey), tc.key)
			}
			h.Get(c)
			require.Equal(t, 200, w.Code)
			var resp struct{ Data modelPlazaResponse }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			if tc.want == 0 {
				require.Empty(t, resp.Data.Groups)
				return
			}
			require.Len(t, resp.Data.Groups, 1)
			require.Equal(t, tc.want, resp.Data.Groups[0].ID)
			require.Len(t, resp.Data.Groups[0].Models, 1)
			require.NotNil(t, resp.Data.Groups[0].Models[0].Pricing)
		})
	}
}

func TestCanvasPlazaLegacyGroupAuthorizationAndTeamStandardEnforcement(t *testing.T) {
	groups := plazaVaryGroupRepo{groups: []service.Group{
		{ID: 41, Platform: service.PlatformOpenAI, SubscriptionType: service.SubscriptionTypeStandard, IsExclusive: true},
		{ID: 42, Platform: service.PlatformOpenAI, SubscriptionType: service.SubscriptionTypeStandard, IsExclusive: false},
		{ID: 43, Platform: service.PlatformComposite, SubscriptionType: service.SubscriptionTypeSubscription, HiddenFromUsers: true, ManagedBy: service.GroupManagedByCanvas},
		{ID: 44, Platform: service.PlatformComposite, SubscriptionType: service.SubscriptionTypeStandard, HiddenFromUsers: true, ManagedBy: service.GroupManagedByCanvas, IsExclusive: true},
	}}
	ch := service.Channel{ID: 1, Status: "active", GroupIDs: []int64{41, 42, 43, 44}, ModelPricing: []service.ChannelModelPricing{{
		Platform: service.PlatformOpenAI, Models: []string{"gpt-5.5"}, BillingMode: service.BillingModeToken, InputPrice: testPtr(3e-6),
	}}}
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{ch}}, groups, nil, nil, nil, nil)
	cfg := &config.Config{}
	// plazaMemberRepo gives user 1 RestrictPublicGroups=true with AllowedGroups=[41], and user 2 AllowedGroups=[].
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{}, groups, &canvasHandlerSubRepo{}, plazaRatesRepo{}, nil, cfg)
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))

	for _, tc := range []struct {
		name   string
		userID int64
		key    *service.APIKey
		want   int64
	}{
		{"legacy exclusive allowed", 1, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(41))}, 41},
		{"legacy exclusive denied", 2, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(41))}, 0},
		{"legacy public restricted denied", 1, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(42))}, 0},
		{"team canvas subscription group denied", 1, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(43)), TeamID: new(int64(9)), Team: &service.Team{ID: 9, OwnerUserID: 2}}, 0},
		{"managed hidden exclusive exempt", 2, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(44))}, 44},
		{"team managed hidden standard allowed", 2, &service.APIKey{Source: service.APIKeySourceCanvas, GroupID: new(int64(44)), TeamID: new(int64(9)), Team: &service.Team{ID: 9, OwnerUserID: 2}}, 44},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/api/v1/model-plaza", nil)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: tc.userID})
			c.Set(string(middleware.ContextKeyAPIKey), tc.key)
			h.Get(c)
			require.Equal(t, http.StatusOK, w.Code)
			var resp struct{ Data modelPlazaResponse }
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			if tc.want == 0 {
				require.Empty(t, resp.Data.Groups)
				return
			}
			require.Len(t, resp.Data.Groups, 1)
			require.Equal(t, tc.want, resp.Data.Groups[0].ID)
		})
	}
}

func TestToModelPlazaGroupDTO_ProjectedTargetUserRateMultiplierParity(t *testing.T) {
	rate := 2.0
	group := service.PlazaGroup{
		ID:                     901,
		Name:                   "Canvas Hidden",
		Platform:               service.PlatformComposite,
		RateMultiplier:         2.0,
		ProjectedTargetGroupID: 12,
		Models: []service.PlazaModel{
			{
				Name:             "gpt-image-2",
				RateMultiplier:   &rate,
				RateGroupID:      12,
				RateGroupDefault: 2.0,
			},
		},
	}

	// Target override (userRates[12] = 1.5) must populate dto.UserRateMultiplier = 1.5 and model rate = 1.5.
	dtoTarget := toModelPlazaGroupDTO(&group, map[int64]float64{12: 1.5}, false)
	require.NotNil(t, dtoTarget.UserRateMultiplier)
	require.InDelta(t, 1.5, *dtoTarget.UserRateMultiplier, 1e-9)
	require.NotNil(t, dtoTarget.Models[0].RateMultiplier)
	require.InDelta(t, 1.5, *dtoTarget.Models[0].RateMultiplier, 1e-9)

	// Hidden-group factor override (userRates[901] = 0.8) must scale both dto.UserRateMultiplier and model rate to 1.6 (2.0 * 0.8), never 0.8.
	dtoHidden := toModelPlazaGroupDTO(&group, map[int64]float64{901: 0.8}, false)
	require.NotNil(t, dtoHidden.UserRateMultiplier)
	require.InDelta(t, 1.6, *dtoHidden.UserRateMultiplier, 1e-9)
	require.NotNil(t, dtoHidden.Models[0].RateMultiplier)
	require.InDelta(t, 1.6, *dtoHidden.Models[0].RateMultiplier, 1e-9)
}

func TestModelPlazaHandler_PersonalKeyDoesNotInheritTeamQuote(t *testing.T) {
	group := service.Group{ID: 41, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 2}
	unboundVisibleGroup := service.Group{ID: 42, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 3}
	channel := service.Channel{ID: 1, Status: service.StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []service.ChannelModelPricing{{
		Platform: group.Platform, Models: []string{"model"}, BillingMode: service.BillingModeToken, InputPrice: testPtr(3e-6),
	}}}
	unboundChannel := service.Channel{ID: 2, Status: service.StatusActive, GroupIDs: []int64{unboundVisibleGroup.ID}, ModelPricing: []service.ChannelModelPricing{{
		Platform: unboundVisibleGroup.Platform, Models: []string{"unbound-model"}, BillingMode: service.BillingModeToken, InputPrice: testPtr(2e-6),
	}}}
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{channel, unboundChannel}},
		plazaVaryGroupRepo{groups: []service.Group{group, unboundVisibleGroup}}, nil, nil, nil, nil)
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{extraAllowedGroups: []int64{unboundVisibleGroup.ID}}, nil, &canvasHandlerSubRepo{}, plazaRatesRepo{}, nil, cfg)
	keys.SetTeamAuthDependencies(&plazaTeamRepo{teams: []service.TeamSummary{{
		ID: 9, Name: "Studio", OwnerUserID: 2, Status: service.TeamStatusActive,
		MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true,
	}}}, service.NewSettingService(teamHandlerSettingRepo{}, cfg))
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza", nil)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{UserID: 1, GroupID: &group.ID})
	h.Get(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct{ Data modelPlazaResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Zero(t, resp.Data.PricingTeamID)
	require.Empty(t, resp.Data.PricingTeams)
	require.Len(t, resp.Data.Groups, 1)
	require.Equal(t, group.ID, resp.Data.Groups[0].ID)
	require.NotNil(t, resp.Data.Groups[0].UserRateMultiplier)
	require.Equal(t, .8, *resp.Data.Groups[0].UserRateMultiplier)
}
