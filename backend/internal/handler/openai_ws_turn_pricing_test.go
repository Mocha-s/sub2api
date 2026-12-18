package handler

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSTurnPricingFreezePerTurn(t *testing.T) {
	var turns openAIWSTurnPricing
	start := time.Now()
	cache := newHandlerInflightCache(100)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	billing := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	group := &service.Group{ID: 41, Platform: service.PlatformComposite, RateMultiplier: 1, DynamicRateBillingEnabled: true,
		ModelPricing: []service.ChannelModelPricing{{Models: []string{"test"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: testPtr(1)}}}
	key := &service.APIKey{UserID: 11, User: &service.User{ID: 11}, GroupID: &group.ID, Group: group}
	req := tokenInflightEstimate("test", nil)
	gateway := func(rate float64) *service.OpenAIGatewayService {
		repo := &keyBillingUserGroupRateRepo{rate: &rate}
		prices := service.NewBillingService(cfg, nil)
		return service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, repo, nil, cfg, nil, nil, prices, nil, nil, nil, nil, nil, nil, service.NewModelPricingResolver(nil, prices), nil, nil, nil, nil)
	}
	// 用独立缓存模拟预留后调价，避免测试等待 30 秒。
	before, after := gateway(2), gateway(.5)
	base := context.WithValue(context.Background(), ctxkey.UserID, key.UserID)
	base = context.WithValue(base, ctxkey.Group, group)
	ctx, done, err := reserveInflightBalanceCtx(base, billing, before, key, nil, req)
	require.NoError(t, err)
	defer done()
	require.Equal(t, 1, cache.count())
	conn, _ := after.WithOpenAIRequestPricingContext(ctx, key.GroupID)
	fallback, at := turns.take(1, conn, start)
	require.Equal(t, start, at)
	first, firstAt := after.WithOpenAIReservedTurnPricingContext(conn, key.GroupID)
	turns.freeze(1, first)
	second, secondAt := after.WithOpenAITurnPricingContext(conn, key.GroupID)
	turns.freeze(2, second)
	one, at := turns.take(1, conn, start)
	require.Equal(t, firstAt, at)
	two, at := turns.take(2, conn, start)
	require.Equal(t, secondAt, at)
	worker := gateway(3)
	for _, tc := range []struct {
		parent context.Context
		want   float64
	}{{fallback, 2}, {one, 2}, {two, .5}} {
		task, _ := wrapUsageRecordTaskContext(tc.parent, func(async context.Context) {
			cost, priced := worker.EstimateInflightReservation(async, key, req)
			require.True(t, priced)
			require.Equal(t, tc.want, cost)
		})
		task(context.Background())
	}
}
