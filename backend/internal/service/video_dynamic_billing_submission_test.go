package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestVideoDynamicRateFlowsIntoSubmissionReservation(t *testing.T) {
	for _, mode := range []BillingMode{BillingModePerRequest, BillingModeVideo, BillingModeVideoReference} {
		for _, route := range []string{"direct", "composite dynamic", "composite personal", "team owner", "team member", "team direct", "composite fixed"} {
			t.Run(string(mode)+"/"+route, func(t *testing.T) {
				const model = "video-billing-regression"
				targetID := int64(19)
				seconds, perRequest, perSecond, accountRate := 4, 8.0, 1.0, 0.1
				cache := newEmptyChannelCache()
				cache.loadedAt = time.Now()
				cache.channelByGroupID[targetID] = &Channel{ID: 6, Status: StatusActive, BillingModelSource: BillingModelSourceRequested}
				cache.groupPlatform[targetID] = PlatformOpenAI
				cache.pricingByGroupModel[channelModelKey{groupID: targetID, platform: PlatformOpenAI, model: model}] = &ChannelModelPricing{
					BillingMode: mode, PerRequestPrice: &perRequest, VideoPricePerSecond: &perSecond, VideoDefaultSeconds: &seconds,
				}
				channels := &ChannelService{}
				channels.cache.Store(cache)
				pricing := &OpenAIGatewayService{channelService: channels}
				account := &Account{ID: 736, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, RateMultiplier: &accountRate,
					Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51}}
				ctx := context.Background()
				if route != "direct" && route != "team direct" {
					ctx = WithCompositeBillingGroup(ctx, &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, SubscriptionType: SubscriptionTypeStandard,
						RateMultiplier: 1, DynamicRateBillingEnabled: route != "composite fixed"})
				}
				if route == "composite personal" {
					pricing.userGroupRateResolver = newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: testPtrFloat64(.8)}, nil, time.Minute, nil, "")
				}
				key := &APIKey{ID: 215, UserID: 1, GroupID: &targetID, Group: &Group{
					ID: targetID, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 0.151, SubscriptionType: SubscriptionTypeStandard, AllowVideoGeneration: true}}
				var repo *userGroupRateResolverRepoStub
				if route == "team owner" || route == "team member" || route == "team direct" {
					key.TeamID = i64p(5)
					key.Team = &Team{ID: 5, OwnerUserID: 1, Status: TeamStatusActive}
					if route != "team owner" {
						key.UserID = 2
					}
					repo = &userGroupRateResolverRepoStub{rate: testPtrFloat64(10)}
					if route == "team direct" {
						repo.rate = testPtrFloat64(1.51)
					}
					pricing.userGroupRateResolver = newUserGroupRateResolver(repo, nil, time.Minute, nil, "")
				}
				tasks := newFakeVideoTaskRepository(nil)
				provider := &fakeVideoTaskProvider{createResult: &VideoProviderCreateResult{
					ProviderTaskID: "upstream", Status: VideoTaskStatusQueued, RawBody: []byte(`{"id":"upstream","status":"queued"}`)}}
				ledger := &videoTaskSettlementRepoStub{
					reserveResult: &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementReserved}},
					captureResult: &VideoTaskSettlementResult{Applied: true, Settlement: &VideoTaskSettlementSnapshot{State: VideoTaskSettlementCharged}},
				}
				svc := newVideoTaskServiceForTest(tasks, nil, &fakeVideoTaskSelector{selection: &AccountSelectionResult{Account: account}}, provider, nil)
				svc.pricingResolver = pricing
				svc.settlement = &VideoTaskSettlementService{repo: ledger, tasks: tasks}
				result, err := svc.Create(ctx, VideoTaskCreateParams{APIKey: key, User: &User{ID: key.UserID},
					Body: []byte(`{"model":"video-billing-regression","prompt":"test","seconds":4,"resolution":"720p"}`), ContentType: "application/json"})
				require.NoError(t, err)
				require.NotNil(t, result)
				gross, rate := 4.0, 0.151
				if mode == BillingModePerRequest {
					gross = 8
				}
				if route == "composite fixed" {
					rate = 1
				} else if route == "composite personal" {
					rate = .1208
				} else if key.TeamID != nil {
					rate = 1.51
					wantGroup := int64(41)
					if route == "team direct" {
						wantGroup = targetID
					}
					require.Equal(t, int64(1), repo.gotUserID)
					require.Equal(t, wantGroup, repo.gotGroupID)
					require.Equal(t, wantGroup, ledger.reserveCommand.Admission.TeamSalesGroupID)
					require.Equal(t, key.UserID, ledger.reserveCommand.Admission.UsageLog.UserID)
					require.Equal(t, key.TeamID, ledger.reserveCommand.Admission.UsageLog.TeamID)
				}
				require.InDelta(t, gross*rate, ledger.reserveCommand.ActualCostUSD, 1e-9)
				require.InDelta(t, gross*rate, ledger.reserveCommand.Effects.BalanceCost, 1e-9)
				require.InDelta(t, rate, ledger.reserveCommand.Admission.UsageLog.RateMultiplier, 1e-9)
				quote, ok := videoTaskQuoteFromMetadata(tasks.lastCreate.Metadata)
				require.True(t, ok)
				require.InDelta(t, gross*rate, quote.ActualCostUSD, 1e-9)
				require.InDelta(t, gross*accountRate, quote.AccountCostUSD, 1e-9)
				require.Equal(t, 1, ledger.captureCalls)
				require.Equal(t, 1, provider.createCalls)
			})
		}
	}
}

func TestTeamVideoPricingUsesOwnerRate(t *testing.T) {
	target := &Group{ID: 19, Platform: PlatformOpenAI, RateMultiplier: 1}
	channel := Channel{ID: 6, Status: StatusActive, GroupIDs: []int64{target.ID}, ModelPricing: []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{"sora-2"}, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(2),
	}}}
	svc := &OpenAIGatewayService{
		channelService:        newTestChannelService(makeStandardRepo(channel, map[int64]string{target.ID: target.Platform})),
		userGroupRateResolver: newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: testPtrFloat64(.5)}, nil, time.Minute, nil, ""),
	}
	key := &APIKey{TeamID: i64p(3), Team: &Team{ID: 3, OwnerUserID: 9}, UserID: 1, GroupID: &target.ID, Group: target}
	for _, route := range []string{"direct", "composite fixed", "composite dynamic"} {
		t.Run(route, func(t *testing.T) {
			ctx := context.Background()
			if route != "direct" {
				ctx = WithCompositeBillingGroup(ctx, &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive,
					RateMultiplier: 1, DynamicRateBillingEnabled: route == "composite dynamic"})
			}
			selection := svc.ResolveVideoTaskPricing(ctx, VideoTaskPricingResolveInput{
				GroupID: target.ID, UserID: key.UserID, APIKey: key, Account: &Account{}, RequestedModel: "sora-2",
			})
			require.NotNil(t, selection.Pricing)
			require.Equal(t, .5, selection.RateMultiplier)
			require.Equal(t, int64(3), *key.TeamID)
		})
	}
}
