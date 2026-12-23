package service

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	gocache "github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type userGroupRateResolver struct {
	repo         UserGroupRateRepository
	cache        *gocache.Cache
	cacheTTL     time.Duration
	sf           *singleflight.Group
	logComponent string
}

func newUserGroupRateResolver(repo UserGroupRateRepository, cache *gocache.Cache, cacheTTL time.Duration, sf *singleflight.Group, logComponent string) *userGroupRateResolver {
	if cacheTTL <= 0 {
		cacheTTL = defaultUserGroupRateCacheTTL
	}
	if cache == nil {
		cache = gocache.New(cacheTTL, time.Minute)
	}
	if logComponent == "" {
		logComponent = "service.gateway"
	}
	if sf == nil {
		sf = &singleflight.Group{}
	}

	return &userGroupRateResolver{
		repo:         repo,
		cache:        cache,
		cacheTTL:     cacheTTL,
		sf:           sf,
		logComponent: logComponent,
	}
}

func (r *userGroupRateResolver) Resolve(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) float64 {
	if r == nil || userID <= 0 || groupID <= 0 {
		return groupDefaultMultiplier
	}

	// 仅固定专属配置，未配置时预留上限与实际账号报价仍可不同。
	var value any
	if state, _ := ctx.Value(requestUserGroupRateStateKey{}).(*requestUserGroupRateState); state != nil {
		state.mu.Lock()
		defer state.mu.Unlock()
		key := [2]int64{userID, groupID}
		var found bool
		if value, found = state.rates[key]; !found {
			value = r.configuredRate(ctx, userID, groupID)
			state.rates[key] = value
		}
	} else {
		value = r.configuredRate(ctx, userID, groupID)
	}
	if rate, ok := value.(float64); ok {
		return rate
	}
	return groupDefaultMultiplier
}

func (r *userGroupRateResolver) configuredRate(ctx context.Context, userID, groupID int64) any {
	key := fmt.Sprintf("%d:%d", userID, groupID)
	// 缓存专属配置本身。未配置时，普通分组回退到组价，动态报价回退到乘 1。
	cachedRate := func() (any, bool) {
		v, found := r.cache.Get(key)
		_, valid := v.(float64)
		if found && (v == nil || valid) {
			userGroupRateCacheHitTotal.Add(1)
			return v, true
		}
		return nil, false
	}
	if cached, ok := cachedRate(); ok {
		return cached
	}
	if r.repo == nil {
		return nil
	}
	userGroupRateCacheMissTotal.Add(1)

	value, err, shared := r.sf.Do(key, func() (any, error) {
		if cached, ok := cachedRate(); ok {
			return cached, nil
		}
		userGroupRateCacheLoadTotal.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
		if repoErr != nil && ctx.Err() == nil && ctx.Value(requestUserGroupRateStateKey{}) != nil {
			userRate, repoErr = r.repo.GetByUserAndGroup(ctx, userID, groupID)
		}
		if repoErr != nil {
			return nil, repoErr
		}

		var multiplier any
		if userRate != nil {
			multiplier = *userRate
		}
		r.cache.Set(key, multiplier, r.cacheTTL)
		return multiplier, nil
	})
	if shared {
		userGroupRateCacheSFSharedTotal.Add(1)
	}
	if err != nil {
		userGroupRateCacheFallbackTotal.Add(1)
		logger.LegacyPrintf(r.logComponent, "get user group rate failed: user=%d group=%d err=%v", userID, groupID, err)
		return err
	}

	return value
}

type userGroupRateLookup func(context.Context, int64, int64, float64) float64

type requestUserGroupRateState struct {
	mu    sync.Mutex
	rates map[[2]int64]any
}

type requestUserGroupRateStateKey struct{}

// RateUserID 只决定查谁的专属倍率，鉴权和用量归属仍是实际调用者。
func (k *APIKey) RateUserID(userID int64) int64 {
	if k == nil || k.TeamID == nil {
		return userID
	}
	if k.Team == nil || k.Team.ID != *k.TeamID || k.Team.OwnerUserID <= 0 {
		return 0
	}
	return k.Team.OwnerUserID
}

func requestRateUserID(ctx context.Context) int64 {
	idKey := ctxkey.UserID
	if teamID, _ := ctx.Value(ctxkey.TeamID).(int64); teamID != 0 {
		idKey = ctxkey.TeamOwnerID
	}
	id, _ := ctx.Value(idKey).(int64)
	return id
}

// 动态聚合只借用目标组的专属倍率，销售归属和计费策略仍属于源组。
func dynamicRateTarget(ctx context.Context, source *Group, key *APIKey) *Group {
	if source == nil || source.Platform != PlatformComposite || !source.DynamicRateBillingEnabled {
		return nil
	}
	target, _ := ctx.Value(ctxkey.Group).(*Group)
	if key != nil && key.Group != nil && key.Group.Platform != PlatformComposite {
		target = key.Group
	}
	if target == nil || target.ID <= 0 || target.ID == source.ID || target.Platform == PlatformComposite || target.RateMultiplier <= 0 {
		return nil
	}
	if id, ok := CompositeTargetGroupIDFromContext(ctx); ok && id != target.ID {
		return nil
	}
	return target
}

// WithRequestUserRate 在预留或利润门关闭时也固定专属倍率，避免异步结算时重新取价。
func WithRequestUserRate(ctx context.Context, key *APIKey, lookup userGroupRateLookup) (context.Context, error) {
	group, groupID, _ := customerBillingGroup(ctx, key)
	userID := requestRateUserID(ctx)
	if key != nil {
		userID = key.UserID
		if key.User != nil {
			userID = key.User.ID
		}
		userID = key.RateUserID(userID)
	} else if group == nil {
		group, _ = ctx.Value(ctxkey.Group).(*Group)
		if group != nil {
			groupID = &group.ID
		}
	}
	if userID <= 0 || group == nil || groupID == nil || lookup == nil {
		return ctx, nil
	}
	ctx = withRequestUserGroupRateState(ctx)
	state, _ := ctx.Value(requestUserGroupRateStateKey{}).(*requestUserGroupRateState)
	freeze := func(id int64) (float64, error) {
		rate := lookup(ctx, userID, id, -1)
		state.mu.Lock()
		defer state.mu.Unlock()
		if err, ok := state.rates[[2]int64{userID, id}].(error); ok {
			return 0, ErrBillingServiceUnavailable.WithCause(err)
		}
		return rate, nil
	}
	if target := dynamicRateTarget(ctx, group, key); target != nil {
		if rate, err := freeze(target.ID); err != nil || rate >= 0 {
			return ctx, err
		}
	}
	_, err := freeze(*groupID)
	return ctx, err
}

func withRequestUserGroupRateState(ctx context.Context) context.Context {
	if ctx.Value(requestUserGroupRateStateKey{}) != nil {
		return ctx
	}
	return NewTurnUserGroupRateState(ctx)
}

// NewTurnUserGroupRateState isolates the turn from the connection's pricing snapshot.
func NewTurnUserGroupRateState(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestUserGroupRateStateKey{}, &requestUserGroupRateState{rates: make(map[[2]int64]any)})
}

// CopyRequestUserGroupRateState carries the request-local rate snapshot into async billing work.
func CopyRequestUserGroupRateState(parent, base context.Context) context.Context {
	if source, ok := CompositeBillingGroupFromContext(parent); ok {
		base = WithCompositeBillingGroup(base, source)
	}
	if targetID, ok := CompositeTargetGroupIDFromContext(parent); ok {
		base = context.WithValue(base, ctxkey.CompositeTargetGroupID, targetID)
	}
	if state, ok := parent.Value(requestUserGroupRateStateKey{}).(*requestUserGroupRateState); ok {
		return context.WithValue(base, requestUserGroupRateStateKey{}, state)
	}
	return base
}

func (lookup userGroupRateLookup) teamDynamicRateOverride(ctx context.Context, userID int64, group, target *Group) (float64, bool) {
	if group == nil || group.Platform != PlatformComposite || !group.DynamicRateBillingEnabled || lookup == nil || userID <= 0 {
		return 0, false
	}
	if target != nil {
		if rate := lookup(ctx, userID, target.ID, -1); rate >= 0 {
			return rate, true
		}
	}
	if rate := lookup(ctx, userID, group.ID, -1); rate >= 0 {
		return rate, true
	}
	return 0, false
}

// 动态聚合组将目标组绝对专属倍率换算为相对因子；非动态团队 Key 保留因子语义。
func (lookup userGroupRateLookup) billingRates(ctx context.Context, userID int64, group, target *Group, groupID *int64, fallback float64, teamKey bool) (base, factor float64) {
	if group == nil || groupID == nil || lookup == nil || userID <= 0 {
		return fallback, 1
	}
	if teamKey {
		if group.Platform == PlatformComposite && group.DynamicRateBillingEnabled {
			if rate, ok := lookup.teamDynamicRateOverride(ctx, userID, group, target); ok {
				return rate, 1
			}
			return fallback, 1
		}
		rate := lookup(ctx, userID, *groupID, -1)
		if rate >= 0 {
			return rate, 1
		}
		return fallback, 1
	}
	if group.Platform == PlatformComposite && group.DynamicRateBillingEnabled {
		if target != nil {
			targetRate := lookup(ctx, userID, target.ID, -1)
			if targetRate >= 0 {
				return fallback, targetRate / target.RateMultiplier
			}
		}
		return fallback, lookup(ctx, userID, group.ID, 1)
	}
	return lookup(ctx, userID, *groupID, fallback), 1
}

type usageRates struct {
	base, text, image, video float64
}

func resolveUsageRates(ctx context.Context, lookup userGroupRateLookup, key *APIKey, userID int64, account *Account, fallback float64, at time.Time) usageRates {
	group, groupID, dynamic := customerBillingGroup(ctx, key)
	target := dynamicRateTarget(ctx, group, key)
	policyGroup, policyGroupID := group, groupID
	if group != nil && group.IsCanvasManaged() && dynamic && target != nil {
		policyGroup = target
		id := target.ID
		policyGroupID = &id
	}
	if policyGroup != nil && policyGroupID != nil {
		fallback = policyGroup.RateMultiplier
	}
	if dynamic {
		fallback = effectiveRequestRateMultiplier(account, fallback)
	}
	teamKey := key != nil && key.TeamID != nil
	base, factor := lookup.billingRates(ctx, key.RateUserID(userID), group, target, groupID, fallback, teamKey)
	billingKey := apiKeyWithBillingGroup(key, policyGroup, policyGroupID)
	text, image := computePeakAwareMultipliers(billingKey, base, at)
	video := resolveVideoRateMultiplier(billingKey, base)
	return usageRates{base: base * factor, text: text * factor, image: image * factor, video: video * factor}
}
