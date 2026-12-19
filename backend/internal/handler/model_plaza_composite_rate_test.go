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
	for id, mode := range map[int64]service.BillingMode{19: service.BillingModePerRequest, 28: service.BillingModeVideoReference} {
		group := service.Group{ID: id, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowVideoGeneration: true, RateMultiplier: .151}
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
	h := NewModelPlazaHandler(plaza, keys, service.NewSettingService(plazaVarySettingRepo{}, cfg))
	key := &service.APIKey{UserID: 1, GroupID: &source.ID, TeamID: new(int64(9)), Team: &service.Team{ID: 9, OwnerUserID: 2}}
	for _, want := range []map[string]float64{
		{"per_request": 1.51, "video_reference": 1.51},
		{"per_request": .151, "video_reference": .302},
	} {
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
		g := resp.Data.Groups[0]
		require.Equal(t, source.ID, g.ID)
		require.Len(t, g.Models, 2)
		for _, m := range g.Models {
			require.NotNil(t, m.RateMultiplier)
			require.InDelta(t, want[m.Name], *m.RateMultiplier, 1e-12, m.Name)
		}
		key.TeamID, key.Team = nil, nil
	}
}
