//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTeamImageChannelHoldAndSettlement(t *testing.T) {
	const model = "gpt-image-2"
	team := &Team{ID: 7, OwnerUserID: 31}
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	target := &Group{ID: 16, Platform: PlatformOpenAI, RateMultiplier: .101}
	decision := CompositeRouteDecision{Matched: true, TargetGroup: target, TargetGroupID: &target.ID, TargetPlatform: target.Platform}
	ctx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	managed := Account{ID: 1, Platform: PlatformOpenAI, RateMultiplier: new(.067), Type: AccountTypeAPIKey, Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51}}
	high := managed
	high.ID, high.RateMultiplier = 2, new(.1)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	snap.set(target.ID, target.Platform, []Account{managed, high})
	gw := newInflightEstimateGateway(t, nil)
	attachInflightSnapshot(gw, snap)
	repo := &openAIRecordUsageBillingRepoStub{}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(&openAIRecordUsageLogRepoStub{}, repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.schedulerSnapshot = gw.schedulerSnapshot
	svc.billingCacheService.cfg = svc.cfg
	rates := &userGroupRateResolverRepoStub{rates: map[int64]*float64{target.ID: new(1.01)}}
	svc.userGroupRateResolver = newUserGroupRateResolver(rates, nil, time.Minute, nil, "")
	svc.resolver = newOpenAIImageChannelPricingResolverForTest(t, target.ID, model, 1.5)
	cache := svc.resolver.channelService.cache.Load().(*channelCache)
	price := cache.pricingByGroupModel[channelModelKey{groupID: target.ID, model: model}]
	price.Intervals = []PricingInterval{{TierLabel: "1k", PerRequestPrice: new(.75)}, {TierLabel: "2k", PerRequestPrice: new(1.5)}, {TierLabel: "4k", PerRequestPrice: new(11.5)}}
	price.ReasoningEffortMultipliers = map[string]float64{"high": 2}
	for _, id := range []int64{team.OwnerUserID, 12} {
		k, ok := EffectiveCompositeAPIKey(&APIKey{ID: id, TeamID: &team.ID, Team: team, UserID: id, User: &User{ID: id}, GroupID: &source.ID, Group: source}, decision)
		require.True(t, ok)
		c := WithInflightReservation(ctx, &InflightReservation{teamCache: teamLeaseTestCache{}, teamKeyID: k.ID, teamID: team.ID, userID: id, requestID: "server-issued"})
		c, err := WithRequestUserRate(c, k, svc.ResolveUserGroupRateMultiplier)
		require.NoError(t, err)
		for _, tc := range []struct {
			request       string
			output        string
			gross, charge float64
			hold          float64
		}{
			{"", "1152x2048", 1.5, 1.51755, 17.365},
			{"2K", "1152x2048", 1.5, 1.51755, 2.265},
			{"2K", "2160x3840", 11.5, 11.63455, 2.265},
			{"1K", "1024x1024", .75, .758775, 1.1325},
			{"4K", "2160x3840", 11.5, 11.63455, 17.365},
		} {
			req := InflightEstimateRequest{Kind: InflightEstimateImage, Model: model, Units: 1, ImageSizeTier: tc.request}
			estimate, ok := svc.EstimateInflightReservation(c, k, req)
			require.True(t, ok)
			input := &OpenAIRecordUsageInput{APIKey: k, User: k.User, Account: &managed, Result: &OpenAIForwardResult{RequestID: "team-image", Model: model, BillingModel: model, ImageCount: 1, ImageInputSize: "1152x2048", ImageOutputSize: tc.output}}
			require.NoError(t, svc.RecordUsage(c, input))
			cmd := repo.lastCmd
			require.NotNil(t, cmd)
			require.NotNil(t, cmd.TeamUsageLog)
			t.Logf("owner=%t output=%s estimate=%f total=%f charge=%f", id == team.OwnerUserID, tc.output, estimate, cmd.TeamUsageTotalCost, cmd.BalanceCost)
			require.Equal(t, team.OwnerUserID, rates.gotUserID)
			require.Equal(t, id, cmd.UserID)
			require.InDelta(t, tc.gross, cmd.TeamUsageTotalCost, 1e-9)
			require.InDelta(t, tc.charge, cmd.BalanceCost, 1e-9)
			require.InDelta(t, tc.charge, cmd.TeamUsageLog.ActualCost, 1e-9)
			require.InDelta(t, tc.hold, estimate, 1e-9)
		}
	}
}
