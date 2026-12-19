//go:build integration

package repository

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTeamRoutedReservationAdmission(t *testing.T) {
	ctx := context.Background()
	client, rdb := testEntClient(t), testRedis(t)
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	billingCache := service.NewBillingCacheService(NewBillingCache(rdb), nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	billingCache.SetTeamBillingAdmission(NewUsageBillingRepository(client, integrationDB))
	scheduler := NewSchedulerCache(rdb)
	snapshot := service.NewSchedulerSnapshotService(scheduler, nil, nil, nil, cfg)
	rates := NewUserGroupRateRepository(integrationDB)
	billing := service.NewBillingService(cfg, nil)
	gateway := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, rates, nil, cfg, snapshot, nil, billing, nil, billingCache, nil, nil, nil, nil, service.NewModelPricingResolver(nil, billing), nil, nil, nil, nil)

	owner := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	member := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	source := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformComposite, Hydrated: true, DynamicRateBillingEnabled: true, RateMultiplier: 1})
	target := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI, Hydrated: true, RateMultiplier: .101, ModelPricing: []service.ChannelModelPricing{{Models: []string{"gpt-image-2-2k"}, BillingMode: service.BillingModeImage, PerRequestPrice: new(1.1)}}})
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES($1,'true') ON CONFLICT(key) DO UPDATE SET value='true'`, service.SettingKeyTeamsEnabled)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = integrationDB.ExecContext(ctx, `DELETE FROM settings WHERE key=$1`, service.SettingKeyTeamsEnabled)
	})

	var teamID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO teams(owner_user_id,name,balance,team_payment_enabled) VALUES ($1,'test',5,TRUE) RETURNING id`, owner.ID).Scan(&teamID))
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO team_members(team_id,user_id) VALUES($1,$2),($1,$3)`, teamID, owner.ID, member.ID)
	require.NoError(t, err)
	require.NoError(t, rates.SyncUserGroupRates(ctx, owner.ID, map[int64]*float64{target.ID: new(1.01)}))
	team := &service.Team{ID: teamID, OwnerUserID: owner.ID}
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: member.ID, Key: uuid.NewString(), GroupID: &source.ID, Group: source, User: member, Team: team, TeamID: &teamID, TeamKeyHash: uuid.NewString()})
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_id=$1,team_key_hash=$2 WHERE id=$3`, teamID, key.TeamKeyHash, key.ID)
	require.NoError(t, err)

	bucket := service.SchedulerBucket{GroupID: target.ID, Platform: target.Platform, Mode: service.SchedulerModeSingle}
	token, err := scheduler.CaptureBucketWriteToken(ctx, bucket)
	require.NoError(t, err)
	accountRate := .1
	accounts := []service.Account{{ID: 100 * target.ID, Platform: target.Platform, Status: service.StatusActive, Schedulable: true, RateMultiplier: &accountRate, Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51}}}
	require.NoError(t, scheduler.SetSnapshot(ctx, bucket, token, accounts))
	target.ModelPricing = append(target.ModelPricing,
		service.ChannelModelPricing{Models: []string{"gpt-image-2"}, BillingMode: service.BillingModeImage, PerRequestPrice: new(1.5), Intervals: []service.PricingInterval{{TierLabel: "1k", PerRequestPrice: new(1.5)}, {TierLabel: "2k", PerRequestPrice: new(1.5)}, {TierLabel: "4k", PerRequestPrice: new(11.5)}}},
		service.ChannelModelPricing{Models: []string{"gpt-image-2.6-sunburst-2k"}, BillingMode: service.BillingModeImage, PerRequestPrice: new(3.), Intervals: []service.PricingInterval{{TierLabel: "std", PerRequestPrice: new(3.)}, {TierLabel: "xhigh", PerRequestPrice: new(6.)}}},
	)
	ctx = service.WithCompositeBillingGroup(ctx, source)
	decision := service.CompositeRouteDecision{Matched: true, TargetGroup: target, TargetGroupID: &target.ID, TargetPlatform: target.Platform}
	ctx = service.WithCompositeRouteDecision(ctx, decision)
	key, ok := service.EffectiveCompositeAPIKey(key, decision)
	require.True(t, ok)
	ctx, err = service.WithRequestUserRate(ctx, key, gateway.ResolveUserGroupRateMultiplier)
	require.NoError(t, err)

	for _, tc := range []struct {
		model string
		want  float64
	}{
		{model: "gpt-image-2", want: 2.265},
		{model: "gpt-image-2.6-sunburst-2k", want: 4.53},
	} {
		t.Run(tc.model, func(t *testing.T) {
			gc, _ := gin.CreateTestContext(httptest.NewRecorder())
			gc.Request = httptest.NewRequest("POST", "/v1/images/generations", nil)
			gc.Request.Header.Set("Content-Type", "application/json")
			body := []byte(fmt.Sprintf(`{"model":%q,"size":"1152x2048","tier":"2k","n":1,"prompt":"test"}`, tc.model))
			parsed, err := gateway.ParseOpenAIImagesRequest(gc, body)
			require.NoError(t, err)
			require.Equal(t, service.ImageBillingSize2K, parsed.SizeTier)

			req := service.InflightEstimateRequest{Kind: service.InflightEstimateImage, Model: parsed.Model, Units: parsed.InflightReservationUnits(), BodyBytes: len(body), ReasoningEffort: parsed.ReasoningEffort, ImageSizeTier: parsed.SizeTier}
			amount, priced := gateway.EstimateInflightReservation(ctx, key, req)
			require.True(t, priced)
			require.InDelta(t, tc.want, amount, 1e-9)

			reservation, err := billingCache.ReserveTeamRequest(ctx, key, amount)
			require.NoError(t, err)
			reservation.HandlerDone()
			pending, err := billingCache.GetTeamInflightAmounts(ctx, teamID, member.ID, key.ID)
			require.NoError(t, err)
			require.Zero(t, pending)
		})
	}

	for _, tier := range []string{"", "4K"} {
		req := service.InflightEstimateRequest{Kind: service.InflightEstimateImage, Model: "gpt-image-2", Units: 1, ImageSizeTier: tier}
		amount, priced := gateway.EstimateInflightReservation(ctx, key, req)
		require.True(t, priced)
		require.InDelta(t, 17.365, amount, 1e-9)
		_, err := billingCache.ReserveTeamRequest(ctx, key, amount)
		require.ErrorIs(t, err, service.ErrTeamInsufficientBalance)
		pending, err := billingCache.GetTeamInflightAmounts(ctx, teamID, member.ID, key.ID)
		require.NoError(t, err)
		require.Zero(t, pending)
	}
}
