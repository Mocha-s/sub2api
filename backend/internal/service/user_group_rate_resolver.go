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
		if cached == nil {
			return groupDefaultMultiplier
		}
		return cached.(float64)
	}
	if r.repo == nil {
		return groupDefaultMultiplier
	}
	userGroupRateCacheMissTotal.Add(1)

	value, err, shared := r.sf.Do(key, func() (any, error) {
		if cached, ok := cachedRate(); ok {
			return cached, nil
		}
		userGroupRateCacheLoadTotal.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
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
		logger.LegacyPrintf(r.logComponent, "get user group rate failed, fallback to group default: user=%d group=%d err=%v", userID, groupID, err)
		return groupDefaultMultiplier
	}

	if value == nil {
		return groupDefaultMultiplier
	}
	return value.(float64)
}

type userGroupRateLookup func(context.Context, int64, int64, float64) float64

type requestUserGroupRateState struct {
	mu    sync.Mutex
	rates map[[2]int64]float64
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

// WithDynamicUserRate 在预留或利润门关闭时也固定动态倍率，避免异步结算时重新取价。
func WithDynamicUserRate(ctx context.Context, key *APIKey, lookup userGroupRateLookup) context.Context {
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
	if userID <= 0 || group == nil || groupID == nil || group.Platform != PlatformComposite || !group.DynamicRateBillingEnabled {
		return ctx
	}
	ctx = withRequestUserGroupRateState(ctx)
	lookup.dynamicFactor(ctx, userID, *groupID)
	return ctx
}

func withRequestUserGroupRateState(ctx context.Context) context.Context {
	if ctx.Value(requestUserGroupRateStateKey{}) != nil {
		return ctx
	}
	return NewTurnUserGroupRateState(ctx)
}

// NewTurnUserGroupRateState isolates the turn from the connection's pricing snapshot.
func NewTurnUserGroupRateState(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestUserGroupRateStateKey{}, &requestUserGroupRateState{})
}

// CopyRequestUserGroupRateState carries the request-local rate snapshot into async billing work.
func CopyRequestUserGroupRateState(parent, base context.Context) context.Context {
	if state, ok := parent.Value(requestUserGroupRateStateKey{}).(*requestUserGroupRateState); ok {
		return context.WithValue(base, requestUserGroupRateStateKey{}, state)
	}
	return base
}

func (lookup userGroupRateLookup) dynamicFactor(ctx context.Context, userID, groupID int64) float64 {
	state, _ := ctx.Value(requestUserGroupRateStateKey{}).(*requestUserGroupRateState)
	if state == nil {
		return lookup(ctx, userID, groupID, 1)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	key := [2]int64{userID, groupID}
	if rate, ok := state.rates[key]; ok {
		return rate
	}
	if state.rates == nil {
		state.rates = make(map[[2]int64]float64)
	}
	rate := lookup(ctx, userID, groupID, 1)
	state.rates[key] = rate
	return rate
}

// 动态聚合组保留原报价，专属倍率在独立媒体价和托管加价确定后再乘。
// 其他分组继续用专属倍率替换分组默认值。
func (lookup userGroupRateLookup) billingRates(ctx context.Context, userID int64, group *Group, groupID *int64, fallback float64) (base, factor float64) {
	if group == nil || groupID == nil || lookup == nil || userID <= 0 {
		return fallback, 1
	}
	if group.Platform == PlatformComposite && group.DynamicRateBillingEnabled {
		return fallback, lookup.dynamicFactor(ctx, userID, *groupID)
	}
	return lookup(ctx, userID, *groupID, fallback), 1
}

type usageRates struct {
	base, text, image, video float64
}

func resolveUsageRates(ctx context.Context, lookup userGroupRateLookup, key *APIKey, userID int64, account *Account, fallback float64, at time.Time) usageRates {
	group, groupID, dynamic := customerBillingGroup(ctx, key)
	if group != nil && groupID != nil {
		fallback = group.RateMultiplier
	}
	if dynamic {
		fallback = effectiveRequestRateMultiplier(account, fallback)
	}
	base, factor := lookup.billingRates(ctx, key.RateUserID(userID), group, groupID, fallback)
	billingKey := apiKeyWithBillingGroup(key, group, groupID)
	text, image := computePeakAwareMultipliers(billingKey, base, at)
	video := resolveVideoRateMultiplier(billingKey, base)
	return usageRates{base: base * factor, text: text * factor, image: image * factor, video: video * factor}
}
