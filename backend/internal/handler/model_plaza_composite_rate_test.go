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

type plazaTargetRates struct {
	service.UserGroupRateRepository
}

type plazaTeamRepo struct {
	service.TeamRepository
	teams []service.TeamSummary
}

func (r *plazaTeamRepo) ListTeamsByUser(_ context.Context, userID int64) ([]service.TeamSummary, error) {
	if userID != 1 {
		return nil, service.ErrTeamForbidden
	}
	return r.teams, nil
}

func (plazaTargetRates) GetByUserID(_ context.Context, id int64) (map[int64]float64, error) {
	if id == 2 {
		return map[int64]float64{19: 1.51, 28: 1.51, 41: 10}, nil
	}
	return map[int64]float64{28: .302}, nil
}

func TestModelPlazaHandler_CompositeVideoPricesFollowOwnerAndTarget(t *testing.T) {
	source := service.Group{ID: 41, Platform: service.PlatformComposite, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	groups := []service.Group{source}
	var channels []service.Channel
	var targets compositeCatalogTargetRepoStub
	var routes compositeWSRouteRepo
	for id, mode := range map[int64]service.BillingMode{15: service.BillingModeImage, 19: service.BillingModePerRequest, 28: service.BillingModeVideoReference} {
		group := service.Group{ID: id, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true, AllowVideoGeneration: true, RateMultiplier: .151}
		groups = append(groups, group)
		model := string(mode)
		channels = append(channels, service.Channel{ID: id, Status: service.StatusActive, GroupIDs: []int64{id}, ModelPricing: []service.ChannelModelPricing{{
			Platform: group.Platform, Models: []string{model}, BillingMode: mode, PerRequestPrice: testPtr(4.), VideoPricePerSecond: testPtr(1.),
		}}})
		targets.targets = append(targets.targets, service.CompositeGroupTarget{CompositeGroupID: source.ID, TargetGroupID: id, TargetGroup: &group, Enabled: true})
		routes.routes = append(routes.routes, service.CompositeModelRoute{GroupID: source.ID, PublicModel: model, TargetPlatform: group.Platform, TargetGroupID: &group.ID, Enabled: true})
	}
	resolver := service.NewCompositeRouteResolver(&routes)
	resolver.SetTargetRepository(targets)
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: channels}, plazaVaryGroupRepo{groups: groups}, nil, nil, nil, nil)
	plaza.SetCompositeSupport(resolver)
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{}, nil, &canvasHandlerSubRepo{}, plazaTargetRates{}, nil, cfg)
	teams := &plazaTeamRepo{teams: []service.TeamSummary{{
		ID: 9, Name: "Studio", OwnerUserID: 2, Status: service.TeamStatusActive,
		MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true,
	}}}
	keys.SetTeamAuthDependencies(teams, service.NewSettingService(teamHandlerSettingRepo{}, cfg))
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
	key := &service.APIKey{UserID: 1, GroupID: &source.ID, TeamID: new(int64(9)), Team: &service.Team{ID: 9, OwnerUserID: 2}}
	owner := map[string]float64{"per_request": 1.51, "video_reference": 1.51, "image": 10}
	personal := map[string]float64{"per_request": .151, "video_reference": .302, "image": .151}
	check := func(query string, apiKey *service.APIKey, want map[string]float64) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza"+query, nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		if apiKey != nil {
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		}
		h.Get(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct{ Data modelPlazaResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Data.Groups, 1)
		g := resp.Data.Groups[0]
		require.Equal(t, source.ID, g.ID)
		require.Len(t, g.Models, len(want))
		for _, m := range g.Models {
			require.NotNil(t, m.RateMultiplier)
			require.InDelta(t, want[m.Name], *m.RateMultiplier, 1e-12, m.Name)
		}
		if apiKey != nil {
			require.NotContains(t, w.Body.String(), "pricing_team")
		}
	}
	check("", key, owner)
	check("", &service.APIKey{UserID: 1, GroupID: &source.ID}, personal)
	check("", nil, owner)
	check("?team_id=0", nil, personal)
	check("?team_id=9", nil, owner)
	teams.teams = nil
	check("", nil, personal)
}

type plazaTeamSubscriptionMemberRepo struct{ service.UserRepository }

func (plazaTeamSubscriptionMemberRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, RestrictPublicGroups: true, AllowedGroups: []int64{28, 29}}, nil
}

type plazaTeamSubscriptionRates struct {
	service.UserGroupRateRepository
}

func (plazaTeamSubscriptionRates) GetByUserID(_ context.Context, userID int64) (map[int64]float64, error) {
	if userID == 2 {
		return map[int64]float64{28: 10, 29: 20}, nil
	}
	if userID == 3 {
		return map[int64]float64{28: 4, 29: 30}, nil
	}
	return map[int64]float64{28: .5, 29: .7}, nil
}

func TestModelPlazaHandler_DefaultTeamAndMemberSubscriptionRates(t *testing.T) {
	cfg := &config.Config{}
	groups := []service.Group{
		{ID: 28, Name: "Standard", Platform: service.PlatformOpenAI, Status: service.StatusActive,
			SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 2},
		{ID: 29, Name: "Subscription", Platform: service.PlatformOpenAI, Status: service.StatusActive,
			SubscriptionType: service.SubscriptionTypeSubscription, RateMultiplier: 3},
	}
	channels := []service.Channel{
		{ID: 1, Status: service.StatusActive, GroupIDs: []int64{28}, ModelPricing: []service.ChannelModelPricing{{
			Platform: service.PlatformOpenAI, Models: []string{"standard-model"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: new(1.),
		}}},
		{ID: 2, Status: service.StatusActive, GroupIDs: []int64{29}, ModelPricing: []service.ChannelModelPricing{{
			Platform: service.PlatformOpenAI, Models: []string{"subscription-model"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: new(1.),
		}}},
	}
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{channels: channels}, plazaVaryGroupRepo{groups: groups}, nil, nil, nil, nil)
	keys := service.NewAPIKeyService(nil, plazaTeamSubscriptionMemberRepo{}, nil, &canvasHandlerSubRepo{}, plazaTeamSubscriptionRates{}, nil, cfg)
	teams := &plazaTeamRepo{teams: []service.TeamSummary{
		{ID: 9, Name: "First", OwnerUserID: 2, Status: service.TeamStatusActive, MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true},
		{ID: 11, Name: "Second", OwnerUserID: 3, Status: service.TeamStatusActive, MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true},
	}}
	keys.SetTeamAuthDependencies(teams, service.NewSettingService(teamHandlerSettingRepo{}, cfg))
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))

	request := func(query string) modelPlazaResponse {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza"+query, nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		h.Get(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct{ Data modelPlazaResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data
	}
	assertRates := func(data modelPlazaResponse, teamID int64, standardRate, subscriptionRate float64) {
		t.Helper()
		require.Equal(t, teamID, data.PricingTeamID)
		require.Len(t, data.Groups, 2)
		rates := make(map[int64]float64, len(data.Groups))
		for _, group := range data.Groups {
			require.NotNil(t, group.UserRateMultiplier)
			rates[group.ID] = *group.UserRateMultiplier
		}
		require.Equal(t, standardRate, rates[28])
		require.Equal(t, subscriptionRate, rates[29])
	}
	assertRates(request(""), 9, 10, .7)
	assertRates(request("?team_id=11"), 11, 4, .7)

	teams.teams = teams.teams[:1]
	single := request("")
	assertRates(single, 9, 10, .7)
}

func TestModelPlazaHandler_TeamPricingScope(t *testing.T) {
	cfg := &config.Config{}
	keys := service.NewAPIKeyService(nil, plazaMemberRepo{}, nil, &canvasHandlerSubRepo{}, plazaRatesRepo{}, nil, cfg)
	team := service.TeamSummary{ID: 9, Name: "Studio", OwnerUserID: 2, Status: service.TeamStatusActive,
		MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true}
	second := team
	second.ID, second.OwnerUserID = 11, 3
	repo := &plazaTeamRepo{teams: []service.TeamSummary{team, second}}
	keys.SetTeamAuthDependencies(repo, service.NewSettingService(teamHandlerSettingRepo{}, cfg))
	plaza := service.NewModelPlazaService(plazaVaryChannelRepo{}, plazaVaryGroupRepo{}, nil, nil, nil, nil)
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
	request := func(query string, authed bool, key *service.APIKey, status int) modelPlazaResponse {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza"+query, nil)
		if authed {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		}
		if key != nil {
			c.Set(string(middleware.ContextKeyAPIKey), key)
		}
		h.Get(c)
		require.Equal(t, status, w.Code, query)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.NotContains(t, w.Body.String(), "owner_user_id")
		var resp struct{ Data modelPlazaResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp.Data
	}
	multi := request("", true, nil, 200)
	require.Equal(t, team.ID, multi.PricingTeamID)
	require.Len(t, multi.PricingTeams, 2)
	require.Equal(t, team.ID, request("", true, nil, 200).PricingTeamID)
	require.Equal(t, second.ID, request("?team_id=11", true, nil, 200).PricingTeamID)
	require.Empty(t, request("", false, nil, 200).PricingTeams)
	request("?team_id=9", false, nil, 403)
	request("?team_id=9", true, &service.APIKey{UserID: 1}, 403)
	request("?team_id=9", true, &service.APIKey{UserID: 1, TeamID: &second.ID}, 403)
	request("?team_id=77", true, nil, 403)
	for _, invalid := range []string{"", "-1", "bad", "9&team_id=11"} {
		request("?team_id="+invalid, true, nil, 400)
	}
	for _, disable := range []func(*service.TeamSummary){
		func(t *service.TeamSummary) { t.TeamPaymentEnabled = false },
		func(t *service.TeamSummary) { t.Status = service.TeamStatusDisabled },
		func(t *service.TeamSummary) { t.MyStatus = service.TeamMemberStatusSuspended },
		func(t *service.TeamSummary) { t.OwnerUserID = 0 },
	} {
		repo.teams[1] = second
		disable(&repo.teams[1])
		only := request("", true, nil, 200)
		require.Equal(t, team.ID, only.PricingTeamID)
		require.Equal(t, []modelPlazaPricingTeam{{ID: team.ID, Name: team.Name}}, only.PricingTeams)
		request("?team_id=11", true, nil, 403)
	}
	cfg.RunMode = config.RunModeSimple
	require.Empty(t, request("", true, nil, 200).PricingTeams)
	request("?team_id=9", true, nil, 403)
}

func TestModelPlazaHandler_TeamDirectManagedPrice(t *testing.T) {
	group := service.Group{ID: 28, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .151}
	ch := service.Channel{ID: 1, Status: service.StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []service.ChannelModelPricing{{
		Platform: group.Platform, Models: []string{"video"}, BillingMode: service.BillingModeVideo, VideoPricePerSecond: new(4.),
	}}}
	managed := service.Account{Platform: group.Platform, RateMultiplier: new(.4), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync"}}
	accounts := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{group.ID: {managed}}}
	groups := plazaVaryGroupRepo{groups: []service.Group{group}}
	plaza := service.ProvideModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{ch}}, groups, nil, nil, nil, nil, nil, accounts)
	cfg := &config.Config{}
	key := &service.APIKey{UserID: 1, GroupID: &group.ID, TeamID: new(int64(9)), Team: &service.Team{ID: 9, OwnerUserID: 2}}
	request := func(query string, apiKey *service.APIKey, rates service.UserGroupRateRepository) modelPlazaGroup {
		t.Helper()
		keys := service.NewAPIKeyService(nil, teamHandlerUserRepo{user: service.User{ID: 1}}, nil, &canvasHandlerSubRepo{}, rates, nil, cfg)
		keys.SetTeamAuthDependencies(&plazaTeamRepo{teams: []service.TeamSummary{{
			ID: 9, OwnerUserID: 2, Status: service.TeamStatusActive, MyStatus: service.TeamMemberStatusActive, TeamPaymentEnabled: true,
		}}}, service.NewSettingService(teamHandlerSettingRepo{}, cfg))
		h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza"+query, nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		if apiKey != nil {
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		}
		h.Get(c)
		require.Equal(t, http.StatusOK, w.Code)
		var resp struct{ Data modelPlazaResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Len(t, resp.Data.Groups, 1)
		require.Len(t, resp.Data.Groups[0].Models, 1)
		return resp.Data.Groups[0]
	}
	rates := plazaTargetRates{}
	for _, apiKey := range []*service.APIKey{key, nil} {
		m := request("", apiKey, rates).Models[0]
		require.NotNil(t, m.RateMultiplier)
		require.InDelta(t, 6.04, *m.Pricing.VideoPricePerSecond**m.RateMultiplier, 1e-12)
	}
	require.Equal(t, new(.4), request("", key, nil).Models[0].RateMultiplier)
	personal := request("?team_id=0", nil, rates)
	require.Nil(t, personal.Models[0].RateMultiplier)
	require.Equal(t, new(.302), personal.UserRateMultiplier)

	groups.groups[0].VideoRateIndependent, groups.groups[0].VideoRateMultiplier = true, .6
	video := request("", key, rates)
	require.Nil(t, video.Models[0].RateMultiplier)
	require.InDelta(t, .6, video.VideoRateMultiplier, 1e-12)
	groups.groups[0].VideoRateIndependent = false

	other := service.Account{Platform: group.Platform, RateMultiplier: new(.2), Credentials: map[string]any{
		"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 2., "model_mapping": map[string]any{"video": "video"},
	}}
	accounts.byGroup[group.ID] = []service.Account{managed, other}
	require.InDelta(t, 1.51, *request("", key, rates).Models[0].RateMultiplier, 1e-12)
	other.Credentials["pricing_markup_factor"] = 3.
	for _, pool := range [][]service.Account{{managed, other}, {other, managed}, {managed, {Platform: group.Platform}}} {
		accounts.byGroup[group.ID] = pool
		mixed := request("", key, rates)
		require.Nil(t, mixed.Models[0].RateMultiplier)
		require.InDelta(t, 1.51, *mixed.UserRateMultiplier, 1e-12)
	}
	other.Credentials["model_mapping"] = map[string]any{"other": "other"}
	accounts.byGroup[group.ID] = []service.Account{other, managed}
	require.InDelta(t, 1.51, *request("", key, rates).Models[0].RateMultiplier, 1e-12)
}

func TestModelPlazaHandler_AnonymousDirectManagedPrice(t *testing.T) {
	group := service.Group{ID: 28, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: .151}
	channel := service.Channel{ID: 1, Status: service.StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []service.ChannelModelPricing{{
		Platform: group.Platform, Models: []string{"model-a", "model-b", "model-c", "model-d"}, BillingMode: service.BillingModeVideo, VideoPricePerSecond: new(4.),
	}}}
	accounts := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		group.ID: {
			{Platform: group.Platform, RateMultiplier: new(.4), Credentials: map[string]any{
				"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.25, "model_mapping": map[string]any{"model-a": "model-a"},
			}},
			{Platform: group.Platform, RateMultiplier: new(.7), Credentials: map[string]any{
				"pricing_managed_by": "api-pricing-sync", "model_mapping": map[string]any{"model-b": "model-b"},
			}},
			{Platform: group.Platform, RateMultiplier: new(12.5), Credentials: map[string]any{
				"pricing_managed_by": "api-pricing-sync", "model_mapping": map[string]any{"model-d": "model-d"},
			}},
			{Platform: group.Platform, RateMultiplier: new(.3), Credentials: map[string]any{
				"pricing_managed_by": "api-pricing-sync", "model_mapping": map[string]any{"model-c": "model-c"},
			}},
			{Platform: group.Platform, RateMultiplier: new(.5), Credentials: map[string]any{
				"pricing_managed_by": "api-pricing-sync", "model_mapping": map[string]any{"model-c": "model-c"},
			}},
		},
	}}
	plaza := service.ProvideModelPlazaService(plazaVaryChannelRepo{channels: []service.Channel{channel}}, plazaVaryGroupRepo{groups: []service.Group{group}}, nil, nil, nil, nil, nil, accounts)
	h := NewModelPlazaHandler(plaza, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, &config.Config{}), service.NewSettingService(plazaVarySettingRepo{}, &config.Config{}))
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/model-plaza", nil)
	h.Get(c)

	require.Equal(t, http.StatusOK, w.Code)
	var resp struct{ Data modelPlazaResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.Len(t, resp.Data.Groups, 1)
	require.Len(t, resp.Data.Groups[0].Models, 4)
	rates := make(map[string]*float64, len(resp.Data.Groups[0].Models))
	for _, model := range resp.Data.Groups[0].Models {
		rates[model.Name] = model.RateMultiplier
	}
	require.NotNil(t, rates["model-a"])
	require.NotNil(t, rates["model-b"])
	require.NotNil(t, rates["model-d"])
	require.InDelta(t, .5, *rates["model-a"], 1e-12, "account multiplier includes managed pricing markup")
	require.InDelta(t, .7, *rates["model-b"], 1e-12)
	require.InDelta(t, 12.5, *rates["model-d"], 1e-12, "account multiplier has no display range cap")
	require.Nil(t, rates["model-c"], "duplicate model IDs with different account rates use the group rate")
}

func TestModelPlazaApplyAccountRates_DynamicCompositeUsesTargetAccount(t *testing.T) {
	targetID := int64(19)
	accounts := &gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		targetID: {{Platform: service.PlatformOpenAI, RateMultiplier: new(.4), Credentials: map[string]any{
			"pricing_managed_by": "api-pricing-sync", "model_mapping": map[string]any{"model": "model"},
		}}},
	}}
	plaza := service.ProvideModelPlazaService(plazaVaryChannelRepo{}, plazaVaryGroupRepo{}, nil, nil, nil, nil, nil, accounts)
	groups := []service.PlazaGroup{{
		ID:                        41,
		Platform:                  service.PlatformComposite,
		DynamicRateBillingEnabled: true,
		RateMultiplier:            1,
		Models: []service.PlazaModel{{
			Name:             "model",
			Platform:         service.PlatformOpenAI,
			RateMultiplier:   testPtr(.151),
			RateGroupID:      targetID,
			RateGroupDefault: .151,
		}},
	}}

	require.NoError(t, plaza.ApplyAccountRates(context.Background(), groups))
	require.NotNil(t, groups[0].Models[0].RateMultiplier)
	require.InDelta(t, .4, *groups[0].Models[0].RateMultiplier, 1e-12)
}

func TestPlazaTeamFixedGroupUsesOwnerOverride(t *testing.T) {
	group := service.PlazaGroup{ID: 1, RateMultiplier: 2, ImageRateIndependent: true, ImageRateMultiplier: .8,
		VideoRateIndependent: true, VideoRateMultiplier: .6}
	rates := map[int64]float64{1: .5}
	team := toModelPlazaGroupDTO(&group, rates, true)
	require.Equal(t, .5, *team.UserRateMultiplier)
	require.Equal(t, .8, team.ImageRateMultiplier)
	require.Equal(t, .6, team.VideoRateMultiplier)
	personal := toModelPlazaGroupDTO(&group, rates, false)
	require.Equal(t, .5, *personal.UserRateMultiplier)
	require.Equal(t, .8, personal.ImageRateMultiplier)
	require.Equal(t, .6, personal.VideoRateMultiplier)
	group.FixedMediaPrice = true
	require.Nil(t, toModelPlazaGroupDTO(&group, rates, true).UserRateMultiplier)
}

func TestPlazaIndependentMediaKeepsConfiguredRateForTeamAndPersonalQuotes(t *testing.T) {
	group := service.PlazaGroup{
		ID: 1, RateMultiplier: 2,
		ImageRateIndependent: true, ImageRateMultiplier: .4,
		VideoRateIndependent: true, VideoRateMultiplier: .6,
		Models: []service.PlazaModel{
			{Name: "image", Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeImage}, RateMultiplier: new(.4), RateGroupID: 7, RateGroupDefault: 3},
			{Name: "video", Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeVideo}, RateMultiplier: new(.6), RateGroupID: 8, RateGroupDefault: 4},
			{Name: "token", Pricing: &service.ChannelModelPricing{BillingMode: service.BillingModeToken}, RateMultiplier: new(2.), RateGroupID: 9, RateGroupDefault: 2},
		},
	}
	rates := map[int64]float64{1: 5, 7: 10, 8: 12, 9: 6}

	for _, teamPricing := range []bool{false, true} {
		got := toModelPlazaGroupDTO(&group, rates, teamPricing)
		modelsByName := make(map[string]modelPlazaModel, len(got.Models))
		for _, model := range got.Models {
			modelsByName[model.Name] = model
		}
		require.Equal(t, .4, *modelsByName["image"].RateMultiplier)
		require.Equal(t, .6, *modelsByName["video"].RateMultiplier)
		require.Equal(t, 6., *modelsByName["token"].RateMultiplier)
	}
}
