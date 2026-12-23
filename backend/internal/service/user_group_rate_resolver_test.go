package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	gocache "github.com/patrickmn/go-cache"
	"github.com/stretchr/testify/require"
)

type userGroupRateResolverRepoStub struct {
	UserGroupRateRepository

	rate                  *float64
	rates                 map[int64]*float64
	ratesByUser           map[int64]map[int64]*float64
	groupIDs              []int64
	err                   error
	calls                 int
	gotUserID, gotGroupID int64
}

func (s *userGroupRateResolverRepoStub) GetByUserAndGroup(ctx context.Context, userID, groupID int64) (*float64, error) {
	s.calls++
	s.gotUserID, s.gotGroupID = userID, groupID
	s.groupIDs = append(s.groupIDs, groupID)
	if s.err != nil {
		return nil, s.err
	}
	if s.rates != nil {
		return s.rates[groupID], nil
	}
	if s.ratesByUser != nil {
		return s.ratesByUser[userID][groupID], nil
	}
	return s.rate, nil
}

func TestDynamicCompositeTargetRateFallsBackToFrozenSourceFactor(t *testing.T) {
	target := &Group{ID: 19, Platform: PlatformOpenAI, RateMultiplier: .151}
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	key := &APIKey{UserID: 11, GroupID: &target.ID, Group: target}
	decision := CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: PlatformOpenAI}
	ctx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	ctx = context.WithValue(ctx, ctxkey.UserID, key.UserID)
	sourceFactor := .5
	repo := &userGroupRateResolverRepoStub{rates: map[int64]*float64{source.ID: &sourceFactor}}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "")
	ctx, err := WithRequestUserRate(ctx, key, resolver.Resolve)
	require.NoError(t, err)
	require.Equal(t, []int64{target.ID, source.ID}, repo.groupIDs)

	accountRate, markup := .1, 1.51
	account := &Account{RateMultiplier: &accountRate, Credentials: map[string]any{
		"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": markup,
	}}
	repo.rates[target.ID] = new(1.51)
	sourceFactor = 5
	resolver.cache.Flush()
	async := CopyRequestUserGroupRateState(ctx, context.Background())
	rates := resolveUsageRates(async, resolver.Resolve, key, key.UserID, account, 1, time.Now())
	require.InDelta(t, .0755, rates.video, 1e-12)
	require.Equal(t, int64(19), async.Value(ctxkey.CompositeTargetGroupID))
	require.Equal(t, 2, repo.calls, "snapshot target absence and the source factor before async settlement")
}

func TestNewUserGroupRateResolver_Defaults(t *testing.T) {
	resolver := newUserGroupRateResolver(nil, nil, 0, nil, "")

	require.NotNil(t, resolver)
	require.NotNil(t, resolver.cache)
	require.Equal(t, defaultUserGroupRateCacheTTL, resolver.cacheTTL)
	require.NotNil(t, resolver.sf)
	require.Equal(t, "service.gateway", resolver.logComponent)
}

func TestUserGroupRateResolverResolve_FallbackForNilResolverAndInvalidIDs(t *testing.T) {
	var nilResolver *userGroupRateResolver
	require.Equal(t, 1.4, nilResolver.Resolve(context.Background(), 101, 202, 1.4))

	resolver := newUserGroupRateResolver(nil, nil, time.Second, nil, "service.test")
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 0, 202, 1.4))
	require.Equal(t, 1.4, resolver.Resolve(context.Background(), 101, 0, 1.4))
}

func TestWithRequestUserRateFailsClosedAndRetriesNextRequest(t *testing.T) {
	repo := &userGroupRateResolverRepoStub{err: errors.New("temporary database error")}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.test")
	group := &Group{ID: 41, Platform: PlatformComposite, DynamicRateBillingEnabled: true}
	key := &APIKey{UserID: 11, TeamID: i64p(5), Team: &Team{ID: 5, OwnerUserID: 33}, Group: group, GroupID: &group.ID}
	ctx := WithCompositeBillingGroup(context.Background(), group)
	_, err := WithRequestUserRate(ctx, key, resolver.Resolve)
	require.ErrorIs(t, err, ErrBillingServiceUnavailable)
	require.Equal(t, 2, repo.calls)
	repo.err = nil
	repo.rate = testPtrFloat64(10)
	next, err := WithRequestUserRate(WithCompositeBillingGroup(context.Background(), group), key, resolver.Resolve)
	require.NoError(t, err)
	require.Equal(t, 10., resolver.Resolve(next, key.Team.OwnerUserID, group.ID, 1))
	require.Equal(t, 3, repo.calls)
}

func TestUserGroupRateResolverMissingRateUsesEachCallersDefault(t *testing.T) {
	r := newUserGroupRateResolver(&userGroupRateResolverRepoStub{}, nil, time.Minute, nil, "")
	require.Equal(t, .2, r.Resolve(context.Background(), 101, 202, .2))
	require.Equal(t, 1., r.Resolve(context.Background(), 101, 202, 1))
}

func TestUserGroupRateResolverResolve_InvalidCacheEntryLoadsRepoAndCaches(t *testing.T) {
	resetGatewayHotpathStatsForTest()

	rate := 1.7
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	cache := gocache.New(time.Minute, time.Minute)
	cache.Set("101:202", "bad-cache", time.Minute)
	resolver := newUserGroupRateResolver(repo, cache, time.Minute, nil, "service.test")

	got := resolver.Resolve(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)

	cached, ok := cache.Get("101:202")
	require.True(t, ok)
	require.Equal(t, rate, cached)

	hit, miss, load, _, fallback := GatewayUserGroupRateCacheStats()
	require.Equal(t, int64(0), hit)
	require.Equal(t, int64(1), miss)
	require.Equal(t, int64(1), load)
	require.Equal(t, int64(0), fallback)
}

func TestGatewayServiceGetUserGroupRateMultiplier_FallbacksAndUsesExistingResolver(t *testing.T) {
	var nilSvc *GatewayService
	require.Equal(t, 1.3, nilSvc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.3))

	rate := 1.9
	repo := &userGroupRateResolverRepoStub{rate: &rate}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "service.gateway")
	svc := &GatewayService{userGroupRateResolver: resolver}

	got := svc.getUserGroupRateMultiplier(context.Background(), 101, 202, 1.2)
	require.Equal(t, rate, got)
	require.Equal(t, 1, repo.calls)
}

func TestResolveUsageRates_CanvasHiddenCompositeInheritsTargetRatePolicy(t *testing.T) {
	target := &Group{
		ID:                   19,
		Platform:             PlatformOpenAI,
		SubscriptionType:     SubscriptionTypeSubscription,
		Status:               StatusActive,
		Hydrated:             true,
		RateMultiplier:       0.25,
		ImageRateIndependent: true,
		ImageRateMultiplier:  0.4,
		VideoRateIndependent: true,
		VideoRateMultiplier:  0.5,
		PeakRateEnabled:      true,
		PeakStart:            "00:00",
		PeakEnd:              "23:59",
		PeakRateMultiplier:   1.5,
	}
	source := &Group{
		ID:                        41,
		Platform:                  PlatformComposite,
		Hydrated:                  true,
		Status:                    StatusActive,
		HiddenFromUsers:           true,
		ManagedBy:                 GroupManagedByCanvas,
		DynamicRateBillingEnabled: true,
		RateMultiplier:            1.0,
	}
	key := &APIKey{UserID: 11, Source: APIKeySourceCanvas, GroupID: &target.ID, Group: target}
	decision := CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: PlatformOpenAI}
	ctx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Non-managed account: inherits target.RateMultiplier (0.25), peak (1.5x -> 0.375),
	// and target's independent image (0.4) & video (0.5) rates.
	nonManaged := &Account{ID: 1, Platform: PlatformOpenAI}
	rates := resolveUsageRates(ctx, nil, key, key.UserID, nonManaged, 1.0, at)
	require.InDelta(t, 0.25, rates.base, 1e-12)
	require.InDelta(t, 0.375, rates.text, 1e-12)
	require.InDelta(t, 0.4, rates.image, 1e-12)
	require.InDelta(t, 0.5, rates.video, 1e-12)

	// Managed account: uses managed billing rate (0.1 * 1.51 = 0.151) for base/text,
	// while still honoring target's peak & independent image/video rates.
	accountRate, markup := 0.1, 1.51
	managed := &Account{
		ID:             2,
		Platform:       PlatformOpenAI,
		RateMultiplier: &accountRate,
		Credentials: map[string]any{
			"pricing_managed_by":    "api-pricing-sync",
			"pricing_markup_factor": markup,
		},
	}
	managedRates := resolveUsageRates(ctx, nil, key, key.UserID, managed, 1.0, at)
	require.InDelta(t, 0.151, managedRates.base, 1e-12)
	require.InDelta(t, 0.151*1.5, managedRates.text, 1e-12)
	require.InDelta(t, 0.4, managedRates.image, 1e-12)
	require.InDelta(t, 0.5, managedRates.video, 1e-12)

	// User-group-rate override on target (0.5 vs target default 0.25 -> 2x factor).
	override := 0.5
	repo := &userGroupRateResolverRepoStub{rates: map[int64]*float64{target.ID: &override}}
	resolver := newUserGroupRateResolver(repo, nil, time.Minute, nil, "")
	target.PeakRateEnabled = false
	overridden := resolveUsageRates(ctx, resolver.Resolve, key, key.UserID, nonManaged, 1.0, at)
	require.InDelta(t, 0.5, overridden.text, 1e-12)
	require.InDelta(t, 0.8, overridden.image, 1e-12)
	require.InDelta(t, 1.0, overridden.video, 1e-12)
	overriddenManaged := resolveUsageRates(ctx, resolver.Resolve, key, key.UserID, managed, 1.0, at)
	require.InDelta(t, 0.302, overriddenManaged.text, 1e-12)
}

func TestTeamDynamicRateOverrideUsesFirstConfiguredAbsoluteRate(t *testing.T) {
	target := &Group{ID: 19, Platform: PlatformOpenAI, RateMultiplier: .151}
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	key := &APIKey{UserID: 12, TeamID: i64p(7), Team: &Team{ID: 7, OwnerUserID: 31}, GroupID: &target.ID, Group: target}
	ctx := WithCompositeBillingGroup(context.Background(), source)
	ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: target.Platform})
	ctx = context.WithValue(ctx, ctxkey.TeamID, *key.TeamID)
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, key.Team.OwnerUserID)

	for _, tc := range []struct {
		name  string
		rates map[int64]*float64
		want  float64
	}{
		{name: "target only", rates: map[int64]*float64{target.ID: testPtrFloat64(10)}, want: 10},
		{name: "explicit one", rates: map[int64]*float64{target.ID: testPtrFloat64(1)}, want: 1},
		{name: "source only", rates: map[int64]*float64{source.ID: testPtrFloat64(10)}, want: 10},
		{name: "target before source", rates: map[int64]*float64{target.ID: testPtrFloat64(10), source.ID: testPtrFloat64(5)}, want: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := newUserGroupRateResolver(&userGroupRateResolverRepoStub{rates: tc.rates}, nil, time.Minute, nil, "").Resolve
			request, err := WithRequestUserRate(ctx, key, lookup)
			require.NoError(t, err)
			for _, managedRate := range []float64{.151, .4} {
				account := &Account{RateMultiplier: &managedRate, Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync"}}
				resolved := resolveUsageRates(request, lookup, key, key.UserID, account, 1, time.Now())
				require.Equal(t, tc.want, resolved.text)
				require.Equal(t, tc.want, resolved.image)
				require.Equal(t, tc.want, resolved.video)
			}
		})
	}
}

func TestTeamDynamicRateWithoutOverrideKeepsManagedAccountRate(t *testing.T) {
	target := &Group{ID: 19, Platform: PlatformOpenAI, RateMultiplier: .151}
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	key := &APIKey{UserID: 12, TeamID: i64p(7), Team: &Team{ID: 7, OwnerUserID: 31}, GroupID: &target.ID, Group: target}
	ctx := WithCompositeBillingGroup(context.Background(), source)
	ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: target.Platform})
	lookup := newUserGroupRateResolver(&userGroupRateResolverRepoStub{}, nil, time.Minute, nil, "").Resolve
	request, err := WithRequestUserRate(ctx, key, lookup)
	require.NoError(t, err)
	account := &Account{RateMultiplier: testPtrFloat64(.4), Credentials: map[string]any{
		"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5,
	}}
	rates := resolveUsageRates(request, lookup, key, key.UserID, account, 1, time.Now())
	require.InDelta(t, .6, rates.text, 1e-12)
	require.InDelta(t, .6, rates.image, 1e-12)
	require.InDelta(t, .6, rates.video, 1e-12)
}

func TestPersonalKeyUsesPersonalDynamicRateAlongsideTeamOverride(t *testing.T) {
	target := &Group{ID: 19, Platform: PlatformOpenAI, RateMultiplier: 3}
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	repo := &userGroupRateResolverRepoStub{ratesByUser: map[int64]map[int64]*float64{
		12: {target.ID: testPtrFloat64(2)},
		31: {target.ID: testPtrFloat64(10)},
	}}
	lookup := newUserGroupRateResolver(repo, nil, time.Minute, nil, "").Resolve
	decision := CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: target.Platform}

	teamKey := &APIKey{UserID: 12, TeamID: i64p(5), Team: &Team{ID: 5, OwnerUserID: 31}, GroupID: &target.ID, Group: target}
	teamCtx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	teamCtx = context.WithValue(teamCtx, ctxkey.TeamID, *teamKey.TeamID)
	teamCtx = context.WithValue(teamCtx, ctxkey.TeamOwnerID, teamKey.Team.OwnerUserID)
	teamCtx, err := WithRequestUserRate(teamCtx, teamKey, lookup)
	require.NoError(t, err)
	teamRates := resolveUsageRates(teamCtx, lookup, teamKey, teamKey.UserID, nil, 1, time.Now())
	require.Equal(t, 10., teamRates.text)

	personalKey := &APIKey{UserID: 12, GroupID: &target.ID, Group: target}
	personalCtx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	personalCtx, err = WithRequestUserRate(personalCtx, personalKey, lookup)
	require.NoError(t, err)
	personalRates := resolveUsageRates(personalCtx, lookup, personalKey, personalKey.UserID, nil, 1, time.Now())
	require.InDelta(t, 2.0/3.0, personalRates.text, 1e-12)
}
