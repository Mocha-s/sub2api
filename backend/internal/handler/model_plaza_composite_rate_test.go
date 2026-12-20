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
	owner := map[string]float64{"per_request": 1.51, "video_reference": 1.51, "image": 1.51}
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
	require.Zero(t, multi.PricingTeamID)
	require.Len(t, multi.PricingTeams, 2)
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

func TestPlazaTeamFixedGroupUsesOwnerFactorOnce(t *testing.T) {
	group := service.PlazaGroup{ID: 1, RateMultiplier: 2, ImageRateIndependent: true, ImageRateMultiplier: .8,
		VideoRateIndependent: true, VideoRateMultiplier: .6}
	rates := map[int64]float64{1: .5}
	team := toModelPlazaGroupDTO(&group, rates, true)
	require.Equal(t, 1., *team.UserRateMultiplier)
	require.Equal(t, .4, team.ImageRateMultiplier)
	require.Equal(t, .3, team.VideoRateMultiplier)
	personal := toModelPlazaGroupDTO(&group, rates, false)
	require.Equal(t, .5, *personal.UserRateMultiplier)
	require.Equal(t, .8, personal.ImageRateMultiplier)
	require.Equal(t, .6, personal.VideoRateMultiplier)
	group.FixedMediaPrice = true
	require.Nil(t, toModelPlazaGroupDTO(&group, rates, true).UserRateMultiplier)
}
