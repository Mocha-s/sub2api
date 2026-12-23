//go:build unit

package service

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestEstimateInflightReservationCost(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	pricing, err := billing.GetModelPricing("claude-sonnet-4-5")
	require.NoError(t, err)

	cfg := config.InflightReservationConfig{DefaultMaxTokens: 8192, MaxOutputTokens: 64000, MaxInputTokens: 1000}

	// explicit max_tokens; body 400 bytes → 100 input tokens
	cost, ok := EstimateInflightReservationCost(billing, cfg, "claude-sonnet-4-5", 400, 1000, 1)
	require.True(t, ok)
	require.InDelta(t, 100*pricing.InputPricePerToken+1000*pricing.OutputPricePerToken, cost, 1e-12)

	// missing max_tokens → default; rate multiplier applied
	cost, ok = EstimateInflightReservationCost(billing, cfg, "claude-sonnet-4-5", 0, 0, 2)
	require.True(t, ok)
	require.InDelta(t, 2*8192*pricing.OutputPricePerToken, cost, 1e-12)

	// caps: input and output clamped
	cost, ok = EstimateInflightReservationCost(billing, cfg, "claude-sonnet-4-5", 1_000_000, 1_000_000, 1)
	require.True(t, ok)
	require.InDelta(t, 1000*pricing.InputPricePerToken+64000*pricing.OutputPricePerToken, cost, 1e-12)

	// free group / missing billing → fail open
	_, ok = EstimateInflightReservationCost(billing, cfg, "claude-sonnet-4-5", 10, 10, 0)
	require.False(t, ok)
	_, ok = EstimateInflightReservationCost(nil, cfg, "claude-sonnet-4-5", 10, 10, 1)
	require.False(t, ok)
	_, ok = EstimateInflightReservationCost(billing, cfg, "", 10, 10, 1)
	require.False(t, ok)
}

func TestInflightRatesReserveForHighestManagedTargetAccount(t *testing.T) {
	groupID, targetID := int64(101), int64(202)
	group := &Group{ID: groupID, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 0.1, DynamicRateBillingEnabled: true}
	apiKey := &APIKey{GroupID: &targetID, Group: &Group{ID: targetID, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true}}
	ctx := WithCompositeBillingGroup(context.Background(), group)
	deps := inflightEstimateDeps{managedAccountRate: func(context.Context, *APIKey, string) float64 { return 1.45 }}

	text, image, video := deps.rates(ctx, apiKey, InflightEstimateRequest{Model: "model"})
	require.InDelta(t, 1.45, text, 1e-12)
	require.InDelta(t, 1.45, image, 1e-12)
	require.InDelta(t, 1.45, video, 1e-12)

	apiKey.User = &User{ID: 12}
	personal := 2.
	deps.userGroupRate = newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: &personal}, nil, time.Minute, nil, "").Resolve
	group.ImageRateIndependent, group.ImageRateMultiplier = true, .25
	text, image, video = deps.rates(ctx, apiKey, InflightEstimateRequest{Model: "model"})
	require.InDelta(t, 2.9, text, 1e-12)
	require.Equal(t, .5, image)
	require.Equal(t, 2.9, video)
	apiKey.TeamID = i64p(7)
	text, image, video = deps.rates(ctx, apiKey, InflightEstimateRequest{Model: "model"})
	require.Equal(t, 1.45, text)
	require.Equal(t, .25, image)
	require.Equal(t, 1.45, video)
}

func TestReserveInflightBalance_NoReservationCacheFailsOpen(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.InflightReservation.Enabled = true
	svc := NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	release, err := svc.ReserveInflightBalance(context.Background(), &User{ID: 1}, nil, nil, 100)
	require.NoError(t, err)
	release()
}

func TestReserveInflightBalance_SimpleModeDisabled(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Billing.InflightReservation.Enabled = true
	svc := NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	require.False(t, svc.InflightReservationEnabled())
}

// ---------------------------------------------------------------------------
// estimate: same model / resolver as billing
// ---------------------------------------------------------------------------

func newInflightEstimateGateway(t *testing.T, channelService *ChannelService) *GatewayService {
	t.Helper()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, DefaultMaxTokens: 1000, MaxInputTokens: 200000, MaxOutputTokens: 128000}
	billing := NewBillingService(cfg, nil)
	return &GatewayService{
		cfg:            cfg,
		billingService: billing,
		resolver:       NewModelPricingResolver(channelService, billing),
		channelService: channelService,
	}
}

func TestInflightEstimate_ChannelAliasUsesMappedModel(t *testing.T) {
	groupID := int64(10)
	ch := Channel{
		ID:       1,
		Status:   StatusActive,
		GroupIDs: []int64{groupID},
		ModelMapping: map[string]map[string]string{
			"anthropic": {"my-alias": "claude-sonnet-4-5"},
		},
	}
	cs := newTestChannelService(makeStandardRepo(ch, map[int64]string{groupID: "anthropic"}))
	svc := newInflightEstimateGateway(t, cs)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 1}}

	// Old estimate (client model, base pricing only) → 0 → reservation bypassed.
	_, ok := EstimateInflightReservationCost(svc.billingService, svc.cfg.Billing.InflightReservation, "my-alias", 4000, 1000, 1)
	require.False(t, ok, "precondition: alias has no base pricing")

	est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "my-alias", BodyBytes: 4000, MaxTokens: 1000})
	require.True(t, priced)
	require.Greater(t, est, 0.0)

	direct, _ := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "claude-sonnet-4-5", BodyBytes: 4000, MaxTokens: 1000})
	require.InDelta(t, direct, est, 1e-12, "alias must be estimated as the channel-mapped billing model")
}

func TestInflightEstimate_GroupPerRequestPricing(t *testing.T) {
	groupID := int64(20)
	price := 0.5
	group := &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 2, ModelPricing: []ChannelModelPricing{
		{Models: []string{"custom-per-request"}, BillingMode: BillingModePerRequest, PerRequestPrice: &price},
	}}
	svc := newInflightEstimateGateway(t, nil)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: group}

	est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "custom-per-request", BodyBytes: 100})
	require.True(t, priced)
	require.InDelta(t, 1.0, est, 1e-12, "per_request 0.5 × group rate 2")

	// Wildcard group token pricing is honored as well.
	in, out := 1e-6, 2e-6
	group.ModelPricing = []ChannelModelPricing{{Models: []string{"wild-*"}, BillingMode: BillingModeToken, InputPrice: &in, OutputPrice: &out}}
	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "wild-x", BodyBytes: 4000, MaxTokens: 500})
	require.True(t, priced)
	require.InDelta(t, (1000*in+500*out)*2, est, 1e-12)
}

func TestInflightEstimate_UnpricedIsReportedAndNonMeteredIsNot(t *testing.T) {
	svc := newInflightEstimateGateway(t, nil)
	apiKey := &APIKey{User: &User{ID: 1}}
	est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "totally-unknown-model-xyz"})
	require.False(t, priced)
	require.Zero(t, est)

	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{})
	require.True(t, priced, "non-metered requests (e.g. media status lookups) are not 'unpriced'")
	require.Zero(t, est)
}

func TestInflightEstimate_MediaKinds(t *testing.T) {
	groupID := int64(30)
	p4k := 0.3
	search := 1000.0
	group := &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1, ImagePrice4K: &p4k, SearchPricePer1k: &search}
	svc := newInflightEstimateGateway(t, nil)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: group}

	est, priced := svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "gpt-image-1", Kind: InflightEstimateImage, Units: 2})
	require.True(t, priced)
	require.GreaterOrEqual(t, est, 0.6, "image estimate uses the highest size tier × n")

	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "grok-web-search", Kind: InflightEstimatePerRequest, SearchCalls: 1})
	require.True(t, priced)
	require.InDelta(t, 1.0, est, 1e-12)

	est, priced = svc.EstimateInflightReservation(context.Background(), apiKey, InflightEstimateRequest{Model: "realtime", Kind: InflightEstimateAudio, AudioMode: "realtime", AudioUnits: 1})
	require.True(t, priced)
	require.Greater(t, est, 0.0)
}

// ---------------------------------------------------------------------------
// reservation handle: hand-off to billing task, renewal
// ---------------------------------------------------------------------------

type memInflightCache struct {
	BillingCache
	mu        sync.Mutex
	balance   float64
	res       map[string]float64
	exp       map[string]time.Time
	renews    atomic.Int32
	deducts   atomic.Int32
	releaseCt atomic.Int32
}

func newMemInflightCache(balance float64) *memInflightCache {
	return &memInflightCache{balance: balance, res: map[string]float64{}, exp: map[string]time.Time{}}
}

func (m *memInflightCache) GetUserBalance(context.Context, int64) (float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.balance, nil
}

func (m *memInflightCache) DeductUserBalance(_ context.Context, _ int64, amount float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.balance -= amount
	m.deducts.Add(1)
	return nil
}

func (m *memInflightCache) gc() {
	now := time.Now()
	for id, e := range m.exp {
		if !e.After(now) {
			delete(m.exp, id)
			delete(m.res, id)
		}
	}
}

func (m *memInflightCache) ReserveInflightBalance(_ context.Context, _ int64, id string, amount, balance float64, ttl time.Duration) (bool, float64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gc()
	sum := 0.0
	for _, v := range m.res {
		sum += v
	}
	if len(m.res) > 0 && balance-sum < amount {
		return false, sum, nil
	}
	m.res[id] = amount
	m.exp[id] = time.Now().Add(ttl)
	return true, sum, nil
}

func (m *memInflightCache) ReleaseInflightBalance(_ context.Context, _ int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.res, id)
	delete(m.exp, id)
	m.releaseCt.Add(1)
	return nil
}

func (m *memInflightCache) RenewInflightBalance(_ context.Context, _ int64, id string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renews.Add(1)
	if _, ok := m.res[id]; !ok {
		return false, nil
	}
	m.exp[id] = time.Now().Add(ttl)
	return true, nil
}

func (m *memInflightCache) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gc()
	return len(m.res)
}

func newInflightSvc(t *testing.T, cache BillingCache, ttlSeconds int) *BillingCacheService {
	t.Helper()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: ttlSeconds}
	svc := NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	return svc
}

func TestInflightReservation_HeldUntilBillingTaskDone(t *testing.T) {
	cache := newMemInflightCache(1)
	svc := newInflightSvc(t, cache, 60)
	user := &User{ID: 1}

	res, err := svc.ReserveInflight(context.Background(), user, nil, nil, 0.9)
	require.NoError(t, err)
	require.NotNil(t, res)
	taskDone := res.Acquire() // billing task submitted
	res.HandlerDone()         // handler returned
	require.Equal(t, 1, cache.count(), "reservation must survive handler return while billing is pending")

	_, err = svc.ReserveInflight(context.Background(), user, nil, nil, 0.9)
	require.ErrorIs(t, err, ErrInsufficientBalance)

	taskDone()
	taskDone() // idempotent
	require.Equal(t, 0, cache.count())
	require.Equal(t, int32(1), cache.releaseCt.Load(), "released exactly once")

	// No billing task → HandlerDone releases immediately; Acquire after release is a no-op.
	res2, err := svc.ReserveInflight(context.Background(), user, nil, nil, 0.1)
	require.NoError(t, err)
	res2.HandlerDone()
	res2.HandlerDone()
	require.Equal(t, 0, cache.count())
	res2.Acquire()()
	require.Equal(t, int32(2), cache.releaseCt.Load())

	// Nil handle is safe.
	var nilRes *InflightReservation
	nilRes.Acquire()()
	nilRes.HandlerDone()
	nilRes.Release()
}

func TestInflightReservation_RenewedWhileHandlerActive(t *testing.T) {
	cache := newMemInflightCache(1)
	svc := newInflightSvc(t, cache, 1)
	user := &User{ID: 2}

	res, err := svc.ReserveInflight(context.Background(), user, nil, nil, 0.9)
	require.NoError(t, err)
	time.Sleep(2500 * time.Millisecond) // > 2 × TTL
	require.Equal(t, 1, cache.count(), "renewal keeps the reservation alive past its TTL")
	require.Greater(t, cache.renews.Load(), int32(3))
	_, err = svc.ReserveInflight(context.Background(), user, nil, nil, 0.9)
	require.ErrorIs(t, err, ErrInsufficientBalance)

	done := res.Acquire()
	res.HandlerDone()
	renewsAtStop := cache.renews.Load()
	time.Sleep(1200 * time.Millisecond)
	require.Equal(t, renewsAtStop, cache.renews.Load(), "no renewal after handler end")
	require.Equal(t, 0, cache.count(), "post-handler hold is bounded by TTL")
	done()
}

func TestSyncBalanceCacheAfterDeduction_SynchronousWhenInflightEnabled(t *testing.T) {
	cache := newMemInflightCache(1)
	svc := newInflightSvc(t, cache, 60)
	p := &postUsageBillingParams{Cost: &CostBreakdown{ActualCost: 0.25}, User: &User{ID: 3}}
	syncBalanceCacheAfterDeduction(context.Background(), p, &billingDeps{billingCacheService: svc}, nil)
	require.Equal(t, int32(1), cache.deducts.Load(), "cache deduction must land before the billing task returns")
	bal, _ := cache.GetUserBalance(context.Background(), 3)
	require.InDelta(t, 0.75, bal, 1e-12)
}

// 计费侧：requested 来源下别名本身无价 → billableModelWithFallback 回退到映射模型。
// 准入估算必须同口径地 > 0，且等于按回退模型的估算。
func TestInflightEstimate_RequestedSourceUnpricedAliasFallsBackLikeBilling(t *testing.T) {
	groupID := int64(30)
	ch := Channel{
		ID:                 3,
		Status:             StatusActive,
		GroupIDs:           []int64{groupID},
		BillingModelSource: BillingModelSourceRequested,
		ModelMapping: map[string]map[string]string{
			"anthropic": {"req-alias": "claude-sonnet-4-5"},
		},
	}
	cs := newTestChannelService(makeStandardRepo(ch, map[int64]string{groupID: "anthropic"}))
	svc := newInflightEstimateGateway(t, cs)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 1}}
	ctx := context.Background()

	billed := svc.billableModelWithFallback(ctx, apiKey, "req-alias", "claude-sonnet-4-5", "req-alias")
	require.Equal(t, "claude-sonnet-4-5", billed, "precondition: billing falls back to the mapped model")

	est, priced := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: "req-alias", BodyBytes: 4000, MaxTokens: 1000})
	require.True(t, priced)
	require.Greater(t, est, 0.0)
	direct, _ := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: billed, BodyBytes: 4000, MaxTokens: 1000})
	require.InDelta(t, direct, est, 1e-12)
}

// 计费侧：别名仅在账号级映射（无渠道映射）→ UpstreamModel 为账号映射模型，计费回退到它。
// 准入时账号未选定：按分组内候选账号映射模型的最高估算。
func TestInflightEstimate_AccountLevelMappingFallsBackLikeBilling(t *testing.T) {
	groupID := int64(31)
	svc := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(groupID, PlatformAnthropic): {
		{ID: 1, Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"acct-alias-31": "claude-sonnet-4-5"}}},
		{ID: 2, Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"acct-alias-31": "claude-opus-4-1"}}},
	}}}
	attachInflightSnapshot(svc, snap)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 1}}
	ctx := context.Background()

	_, ok := EstimateInflightReservationCost(svc.billingService, svc.cfg.Billing.InflightReservation, "acct-alias-31", 4000, 1000, 1)
	require.False(t, ok, "precondition: alias has no pricing")

	est, priced := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: "acct-alias-31", BodyBytes: 4000, MaxTokens: 1000})
	require.True(t, priced)
	req := InflightEstimateRequest{BodyBytes: 4000, MaxTokens: 1000}
	best := 0.0
	for _, upstream := range []string{"claude-sonnet-4-5", "claude-opus-4-1"} {
		billed := svc.billableModelWithFallback(ctx, apiKey, "acct-alias-31", upstream, "acct-alias-31")
		require.Equal(t, upstream, billed, "precondition: billing charges the account-mapped model")
		req.Model = billed
		c, _ := svc.EstimateInflightReservation(ctx, apiKey, req)
		require.Greater(t, c, 0.0)
		best = math.Max(best, c)
	}
	require.InDelta(t, best, est, 1e-12, "estimate = max over candidate account-mapped billing models")
}

type inflightSnapshotCacheStub struct {
	SchedulerCache
	mu       sync.Mutex
	byBucket map[string][]Account
	reads    atomic.Int64
}

func inflightBucketKey(groupID int64, platform string) string {
	return fmt.Sprintf("%d|%s", groupID, platform)
}

func (c *inflightSnapshotCacheStub) set(groupID int64, platform string, accounts []Account) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byBucket[inflightBucketKey(groupID, platform)] = accounts
}

func (c *inflightSnapshotCacheStub) GetSnapshot(ctx context.Context, bucket SchedulerBucket) ([]*Account, bool, error) {
	c.reads.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	src := c.byBucket[inflightBucketKey(bucket.GroupID, bucket.Platform)]
	out := make([]*Account, 0, len(src))
	for i := range src {
		a := src[i]
		out = append(out, &a)
	}
	return out, true, nil
}

// inflightCountingAccountRepo 统计请求路径上的任何直接查库。
type inflightCountingAccountRepo struct {
	AccountRepository
	dbCalls atomic.Int64
}

func (r *inflightCountingAccountRepo) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]Account, error) {
	r.dbCalls.Add(1)
	return nil, nil
}

func attachInflightSnapshot(svc *GatewayService, snap *inflightSnapshotCacheStub) *inflightCountingAccountRepo {
	repo := &inflightCountingAccountRepo{}
	svc.accountRepo = repo
	svc.schedulerSnapshot = NewSchedulerSnapshotService(snap, nil, repo, nil, svc.cfg)
	return repo
}

// 已定价模型只读动态倍率快照；未定价模型额外查账号映射，不直接查库或缓存随机模型名。
func TestInflightEstimate_AccountMappingNoDBAndBoundedMemory(t *testing.T) {
	groupID := int64(40)
	svc := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(groupID, PlatformAnthropic): {
		{ID: 1, Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"acct-alias-40": "claude-sonnet-4-5"}}},
	}}}
	repo := attachInflightSnapshot(svc, snap)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 1}}
	ctx := context.Background()

	for i := 0; i < 100; i++ {
		_, priced := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: "claude-sonnet-4-5", BodyBytes: 4000, MaxTokens: 1000})
		require.True(t, priced)
	}
	require.Equal(t, int64(100), snap.reads.Load(), "priced models read the dynamic-rate snapshot once, without account-mapping lookup")
	snap.reads.Store(0)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const n = 20000
	for i := 0; i < n; i++ {
		_, priced := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: fmt.Sprintf("rand-%d-%d", i, time.Now().UnixNano()), BodyBytes: 4000, MaxTokens: 1000})
		require.False(t, priced)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	require.Zero(t, repo.dbCalls.Load(), "no direct DB query on the request path")
	require.Equal(t, int64(2*n), snap.reads.Load(), "unpriced lookups read snapshots for dynamic rates and account mappings only")
	require.Less(t, int64(after.HeapAlloc)-int64(before.HeapAlloc), int64(8<<20), "no per-model cache growth")
}

// 无分组 API Key：使用调度器的未分组账号池，估算与计费回退的账号映射模型同口径。
func TestInflightEstimate_NoGroupKeyUsesUngroupedAccountMapping(t *testing.T) {
	svc := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(0, PlatformAnthropic): {
		{ID: 1, Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"acct-alias-nog": "claude-opus-4-1"}}},
	}}}
	attachInflightSnapshot(svc, snap)
	apiKey := &APIKey{User: &User{ID: 1}}
	ctx := context.Background()

	est, priced := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: "acct-alias-nog", BodyBytes: 4000, MaxTokens: 1000})
	require.True(t, priced)
	direct, ok := svc.EstimateInflightReservation(ctx, apiKey, InflightEstimateRequest{Model: "claude-opus-4-1", BodyBytes: 4000, MaxTokens: 1000})
	require.True(t, ok)
	require.InDelta(t, direct, est, 1e-12)
}

// 管理员新增账号映射后立即生效（不缓存负结果）。
func TestInflightEstimate_AccountMappingNoNegativeCaching(t *testing.T) {
	groupID := int64(41)
	svc := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	attachInflightSnapshot(svc, snap)
	apiKey := &APIKey{User: &User{ID: 1}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformAnthropic, RateMultiplier: 1}}
	ctx := context.Background()
	req := InflightEstimateRequest{Model: "acct-alias-41", BodyBytes: 4000, MaxTokens: 1000}

	_, priced := svc.EstimateInflightReservation(ctx, apiKey, req)
	require.False(t, priced)
	snap.set(groupID, PlatformAnthropic, []Account{{ID: 9, Platform: PlatformAnthropic, Credentials: map[string]any{"model_mapping": map[string]any{"acct-*": "claude-sonnet-4-5"}}}})
	est, priced := svc.EstimateInflightReservation(ctx, apiKey, req)
	require.True(t, priced, "new mapping (incl. wildcard) visible on next request")
	require.Greater(t, est, 0.0)
}

func TestInflightEstimate_DynamicDirectChannelUsesScheduledPool(t *testing.T) {
	group := &Group{ID: 41, Platform: PlatformComposite, RateMultiplier: .2, DynamicRateBillingEnabled: true,
		ModelPricing: []ChannelModelPricing{{Models: []string{"alias"}, BillingMode: BillingModePerRequest, PerRequestPrice: testPtrFloat64(1)}}}
	key := &APIKey{User: &User{ID: 12}, Group: group, GroupID: &group.ID}
	gw := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	attachInflightSnapshot(gw, snap)
	gw.userGroupRateResolver = newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: testPtrFloat64(2)}, nil, time.Minute, nil, "")
	openAI := &OpenAIGatewayService{schedulerSnapshot: gw.schedulerSnapshot, userGroupRateResolver: gw.userGroupRateResolver, cfg: gw.cfg, resolver: gw.resolver, billingService: gw.billingService}
	for _, tc := range []struct {
		platform string
		estimate func(context.Context, *APIKey, InflightEstimateRequest) (float64, bool)
	}{{PlatformGemini, gw.EstimateInflightReservation}, {PlatformGrok, openAI.EstimateInflightReservation}} {
		snap.set(group.ID, tc.platform, []Account{{Platform: tc.platform, RateMultiplier: testPtrFloat64(.6),
			Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5}}})
		ctx := WithResolvedTargetPlatform(context.Background(), tc.platform)
		cost, priced := tc.estimate(ctx, key, InflightEstimateRequest{Model: "alias"})
		require.True(t, priced)
		require.InDelta(t, 1.8, cost, 1e-12, tc.platform)
	}
}

func TestInflightEstimate_PerRequestVideoUsesTextRateWhenIndependentVideoRateIsLower(t *testing.T) {
	const model = "per-request-video"
	group := &Group{ID: 43, Platform: PlatformOpenAI, RateMultiplier: .5, VideoRateIndependent: true, VideoRateMultiplier: .1}
	channel := Channel{ID: 7, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []ChannelModelPricing{{
		Platform: group.Platform, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: testPtrFloat64(2),
	}}}
	channels := newTestChannelService(makeStandardRepo(channel, map[int64]string{group.ID: group.Platform}))
	gw := newInflightEstimateGateway(t, channels)
	key := &APIKey{User: &User{ID: 1}, GroupID: &group.ID, Group: group}
	ctx := context.Background()
	req := InflightEstimateRequest{Model: model, Kind: InflightEstimateVideo, VideoResolution: "480p", VideoDurationSeconds: 10}
	cost, priced := gw.EstimateInflightReservation(ctx, key, req)
	require.True(t, priced)
	svc := &OpenAIGatewayService{channelService: channels}
	selection := svc.ResolveVideoTaskPricing(ctx, VideoTaskPricingResolveInput{
		GroupID: group.ID, UserID: key.User.ID, APIKey: key, Account: &Account{}, RequestedModel: model,
	})
	quote, err := ResolveVideoTaskQuote([]byte(`{"seconds":10,"resolution":"480p"}`), model, selection.Pricing, selection.RateMultiplier, selection.AccountRateMultiplier)
	require.NoError(t, err)
	require.InDelta(t, 1., quote.ActualCostUSD, 1e-12)
	require.InDelta(t, quote.ActualCostUSD, cost, 1e-12)

	// Grok 的渠道按次价走 RecordUsage，独立视频倍率较高时也要预留充足。
	group.VideoRateMultiplier = .8
	req.VideoDurationSeconds = 1
	cost, priced = gw.EstimateInflightReservation(WithResolvedTargetPlatform(ctx, PlatformGrok), key, req)
	require.True(t, priced)
	require.InDelta(t, 1.6, cost, 1e-12)
}

func TestInflightEstimate_CompositeGeminiImageUsesGeminiPool(t *testing.T) {
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, DynamicRateBillingEnabled: true, RateMultiplier: .2}
	target := &Group{ID: 42, Platform: PlatformGemini, ModelPricing: []ChannelModelPricing{{
		Models: []string{"gemini-image"}, BillingMode: BillingModeImage, PerRequestPrice: testPtrFloat64(1),
	}}}
	key := &APIKey{User: &User{ID: 12}, GroupID: &target.ID, Group: target}
	ctx := WithResolvedTargetPlatform(WithCompositeBillingGroup(context.Background(), source), PlatformGemini)
	gw := newInflightEstimateGateway(t, nil)
	attachInflightSnapshot(gw, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(target.ID, PlatformGemini): {
		{ID: 1, Platform: PlatformGemini, Type: AccountTypeAPIKey, RateMultiplier: testPtrFloat64(.6), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5}},
	}}})
	svc := &OpenAIGatewayService{schedulerSnapshot: gw.schedulerSnapshot, cfg: gw.cfg, resolver: gw.resolver, billingService: gw.billingService,
		userGroupRateResolver: newUserGroupRateResolver(&userGroupRateResolverRepoStub{rate: testPtrFloat64(2)}, nil, time.Minute, nil, "")}
	cost, priced := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: "gemini-image", Kind: InflightEstimateImage})
	require.True(t, priced)
	require.InDelta(t, 1.8, cost, 1e-12)
}

func TestInflightEstimate_TeamRoutedGeminiImage(t *testing.T) {
	const model = "gemini-nano-banana-3"
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	target := &Group{ID: 15, Platform: PlatformGemini, RateMultiplier: .151, ModelPricing: []ChannelModelPricing{{
		Models: []string{model}, BillingMode: BillingModeImage, PerRequestPrice: new(1.5),
		ReasoningEffortMultipliers: map[string]float64{"high": 2, "low": .5},
		Intervals:                  []PricingInterval{{TierLabel: "8K", PerRequestPrice: new(2.8)}},
	}}}
	decision := CompositeRouteDecision{Matched: true, TargetGroup: target, TargetGroupID: &target.ID, TargetPlatform: target.Platform}
	ctx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	team := &Team{ID: 7, OwnerUserID: 31}
	managed := Account{ID: 1, Platform: PlatformGemini, RateMultiplier: new(.1),
		Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51}}
	cheaper := managed
	cheaper.ID, cheaper.RateMultiplier = 2, new(.08)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	snap.set(target.ID, target.Platform, []Account{managed, cheaper})
	gw := newInflightEstimateGateway(t, nil)
	attachInflightSnapshot(gw, snap)
	repo := &userGroupRateResolverRepoStub{rates: map[int64]*float64{target.ID: new(1.51)}}
	gw.userGroupRateResolver = newUserGroupRateResolver(repo, nil, time.Minute, nil, "")
	openAI := &OpenAIGatewayService{schedulerSnapshot: gw.schedulerSnapshot, userGroupRateResolver: gw.userGroupRateResolver,
		cfg: gw.cfg, resolver: gw.resolver, billingService: gw.billingService}
	req := InflightEstimateRequest{Model: model, Kind: InflightEstimateImage, Units: 1}
	for _, gateway := range []struct {
		name     string
		estimate func(context.Context, *APIKey, InflightEstimateRequest) (float64, bool)
	}{{"gateway", gw.EstimateInflightReservation}, {"openai", openAI.EstimateInflightReservation}} {
		for _, id := range []int64{team.OwnerUserID, 12} {
			t.Run(fmt.Sprintf("%s/user-%d", gateway.name, id), func(t *testing.T) {
				key, ok := EffectiveCompositeAPIKey(&APIKey{Group: source, GroupID: &source.ID, UserID: id, User: &User{ID: id}, Team: team, TeamID: &team.ID}, decision)
				require.True(t, ok)
				cost, priced := gateway.estimate(ctx, key, req)
				require.True(t, priced)
				require.Equal(t, team.OwnerUserID, repo.gotUserID)
				require.Equal(t, target.ID, repo.gotGroupID)
				require.InDelta(t, 4.228, cost, 1e-12)
				require.Less(t, cost, 18.277)
				rates := resolveUsageRates(ctx, gw.userGroupRateResolver.Resolve, key, id, &managed, 1, time.Now())
				require.InDelta(t, 2.8*rates.image, cost, 1e-12)
				for _, tc := range []struct {
					body string
					want float64
				}{
					{`{"generationConfig":{"candidateCount":2}}`, 8.456},
					{`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, 8.456},
					{`{"generation_config":{"candidate_count":2,"thinking_config":{"thinking_level":"high"}}}`, 16.912},
					{`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`, 4.228},
				} {
					estimate, ok := gateway.estimate(ctx, key, GeminiImageInflightEstimate(model, []byte(tc.body)))
					require.True(t, ok)
					require.InDelta(t, tc.want, estimate, 1e-12, tc.body)
				}
				token, ok := gateway.estimate(ctx, key, InflightEstimateRequest{Model: model, Kind: InflightEstimateToken})
				require.True(t, ok)
				require.InDelta(t, 4.228, token, 1e-12, "non-image requests use the absolute team override")
			})
		}
	}
}

func TestInflightRates_RoutedPoolBounds(t *testing.T) {
	source := &Group{ID: 41, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, DynamicRateBillingEnabled: true, RateMultiplier: 1}
	target := &Group{ID: 15, Platform: PlatformGemini, RateMultiplier: .151}
	key := &APIKey{GroupID: &target.ID, Group: target}
	ctx := WithCompositeBillingGroup(context.Background(), source)
	gw := newInflightEstimateGateway(t, nil)
	req := InflightEstimateRequest{Model: "model", Kind: InflightEstimateImage}
	text, _, _ := gw.inflightEstimateDeps().rates(ctx, key, req)
	require.Equal(t, 1., text, "no snapshot service")

	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	attachInflightSnapshot(gw, snap)
	deps := gw.inflightEstimateDeps()
	managed := Account{RateMultiplier: new(.1), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync"}}
	invalid, higher := managed, managed
	invalid.RateMultiplier, higher.RateMultiplier = new(math.NaN()), new(1.3)
	for _, tc := range []struct {
		name string
		pool []Account
		want float64
	}{
		{"empty", nil, 1},
		{"mixed", []Account{managed, {RateMultiplier: new(.05)}}, 1},
		{"invalid", []Account{managed, invalid}, 1},
		{"higher managed in mixed pool", []Account{higher, {}, managed}, 1.3},
	} {
		snap.set(target.ID, target.Platform, tc.pool)
		text, _, _ := deps.rates(ctx, key, req)
		require.Equal(t, tc.want, text, tc.name)
	}
	snap.set(target.ID, target.Platform, []Account{managed})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	text, _, _ = deps.rates(canceled, key, req)
	require.Equal(t, 1., text, "snapshot read error")
	text, _, _ = deps.rates(context.Background(), key, req)
	require.Equal(t, .151, text, "direct")
	target.ClaudeCodeOnly, target.FallbackGroupID = true, i64p(28)
	text, _, _ = deps.rates(ctx, key, req)
	require.Equal(t, 1., text, "client fallback can leave the target pool")
	target.ClaudeCodeOnly, target.FallbackGroupID = false, nil
	target.FallbackGroupIDOnInvalidRequest = i64p(29)
	text, _, _ = deps.rates(ctx, key, req)
	require.Equal(t, 1., text, "invalid request fallback can leave the target pool")
	target.FallbackGroupIDOnInvalidRequest = nil
	source.ImageRateIndependent, source.ImageRateMultiplier = true, .4
	source.VideoRateIndependent, source.VideoRateMultiplier = true, .5
	text, image, video := deps.rates(ctx, key, req)
	require.Equal(t, .1, text)
	require.Equal(t, .4, image)
	require.Equal(t, .5, video)
	source.DynamicRateBillingEnabled = false
	text, _, _ = deps.rates(ctx, key, req)
	require.Equal(t, 1., text, "fixed composite")
}

func TestInflightEstimate_DynamicGrokVideoMatchesCharge(t *testing.T) {
	const model = "grok-imagine-video"
	for _, tc := range []struct {
		name      string
		pricing   []ChannelModelPricing
		videoRate float64
	}{
		{"default", nil, 1},
		{"custom", []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(.10)}}, .5},
		{"480p tier", []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeVideo, VideoPricePerSecond: testPtrFloat64(.05),
			Intervals: []PricingInterval{{TierLabel: "480p", VideoPricePerSecond: testPtrFloat64(.10)}}}}, .5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &Group{ID: 41, Platform: PlatformComposite, RateMultiplier: .1, DynamicRateBillingEnabled: true,
				VideoRateIndependent: true, VideoRateMultiplier: tc.videoRate, ModelPricing: tc.pricing}
			key := &APIKey{ID: 215, User: &User{ID: 12}, Group: group, GroupID: &group.ID}
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			billing := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, &openAIUserGroupRateRepoStub{rate: testPtrFloat64(2)})
			svc.billingCacheService.cfg = svc.cfg
			ctx := WithResolvedTargetPlatform(context.Background(), PlatformGrok)
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			cost, priced := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: model, Kind: InflightEstimateVideo, VideoResolution: "480p", VideoDurationSeconds: 10})
			require.True(t, priced)
			err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{APIKey: key, User: key.User, Account: &Account{ID: 33, Platform: PlatformGrok},
				Result: &OpenAIForwardResult{RequestID: "video-rate", Model: model, BillingModel: model, VideoCount: 1, VideoResolution: "480p", VideoDurationSeconds: 10}})
			require.NoError(t, err)
			require.InDelta(t, 1., billing.lastCmd.BalanceCost, 1e-12)
			require.InDelta(t, 1., cost, 1e-12)
			require.GreaterOrEqual(t, cost, billing.lastCmd.BalanceCost)
			require.Equal(t, 2*tc.videoRate, logs.lastLog.RateMultiplier)
		})
	}
}

func TestTeamOwnerRateOverridesManagedFallback(t *testing.T) {
	group := &Group{ID: 28, Platform: PlatformOpenAI, RateMultiplier: .151}
	key := &APIKey{UserID: 12, TeamID: i64p(7), Team: &Team{ID: 7, OwnerUserID: 31}, Group: group, GroupID: &group.ID}
	account := &Account{RateMultiplier: testPtrFloat64(.4), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync"}}
	for _, tc := range []struct {
		rate *float64
		want float64
	}{{nil, .4}, {testPtrFloat64(.151), .151}, {testPtrFloat64(1.51), 1.51}} {
		repo := &userGroupRateResolverRepoStub{rate: tc.rate}
		deps := inflightEstimateDeps{
			userGroupRate:      newUserGroupRateResolver(repo, nil, time.Minute, nil, "").Resolve,
			managedAccountRate: func(context.Context, *APIKey, string) float64 { return .4 },
		}
		ctx, err := WithRequestUserRate(context.Background(), key, deps.userGroupRate)
		require.NoError(t, err)
		_, _, video := deps.rates(ctx, key, InflightEstimateRequest{Model: "video", Kind: InflightEstimateVideo})
		require.InDelta(t, tc.want, video, 1e-12)
		require.InDelta(t, tc.want, resolveUsageRates(ctx, deps.userGroupRate, key, key.UserID, account, 1, time.Now()).video, 1e-12)
		require.Equal(t, key.Team.OwnerUserID, repo.gotUserID)
	}
}

func TestTeamFixedRateOverridesCurrentBillingBase(t *testing.T) {
	group := &Group{ID: 28, Platform: PlatformOpenAI, RateMultiplier: 2}
	key := &APIKey{UserID: 12, TeamID: i64p(7), Team: &Team{ID: 7, OwnerUserID: 31}, Group: group, GroupID: &group.ID}
	repo := &userGroupRateResolverRepoStub{rate: testPtrFloat64(10)}
	lookup := newUserGroupRateResolver(repo, nil, time.Minute, nil, "").Resolve
	ctx, err := WithRequestUserRate(context.Background(), key, lookup)
	require.NoError(t, err)
	ctx = context.WithValue(ctx, ctxkey.TeamID, *key.TeamID)
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, key.Team.OwnerUserID)

	deps := inflightEstimateDeps{userGroupRate: lookup}
	text, image, video := deps.rates(ctx, key, InflightEstimateRequest{Model: "model"})
	require.Equal(t, 10., text)
	require.Equal(t, 10., image)
	require.Equal(t, 10., video)
	require.Equal(t, int64(31), repo.gotUserID)
	key.User = nil
	text, image, video = deps.rates(ctx, key, InflightEstimateRequest{Model: "model"})
	require.Equal(t, 10., text)
	require.Equal(t, 10., image)
	require.Equal(t, 10., video)
	require.Equal(t, int64(31), repo.gotUserID)
	gate := newProfitControlGate(ctx, group, group, time.Now(), lookup)
	require.Equal(t, clampProfitControlThreshold(10), gate.threshold)

	settled := resolveUsageRates(ctx, lookup, key, key.UserID, nil, 1, time.Now())
	require.Equal(t, 10., settled.text)
	require.Equal(t, 10., settled.image)
	require.Equal(t, 10., settled.video)

	personal := &APIKey{UserID: 12, User: &User{ID: 12}, GroupID: &group.ID, Group: group}
	personalRepo := &userGroupRateResolverRepoStub{rate: testPtrFloat64(.5)}
	personalLookup := newUserGroupRateResolver(personalRepo, nil, time.Minute, nil, "").Resolve
	personalRates := resolveUsageRates(context.Background(), personalLookup, personal, personal.UserID, nil, 1, time.Now())
	require.Equal(t, .5, personalRates.text)
	require.Equal(t, .5, personalRates.image)
	require.Equal(t, .5, personalRates.video)
}

func TestInflightRates_CanvasHiddenCompositeMatchesTargetPoolAndSettlement(t *testing.T) {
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
	target := &Group{
		ID:             15,
		Platform:       PlatformOpenAI,
		Hydrated:       true,
		Status:         StatusActive,
		RateMultiplier: 0.25,
	}
	decision := CompositeRouteDecision{Matched: true, TargetGroup: target, TargetGroupID: &target.ID, TargetPlatform: target.Platform}
	ctx := WithCompositeRouteDecision(WithCompositeBillingGroup(context.Background(), source), decision)
	key, ok := EffectiveCompositeAPIKey(&APIKey{
		ID:      7,
		UserID:  12,
		Source:  APIKeySourceCanvas,
		User:    &User{ID: 12},
		GroupID: &source.ID,
		Group:   source,
	}, decision)
	require.True(t, ok)

	// Without snapshot service, seeds from target.RateMultiplier (0.25), not source's 1.0.
	gw := newInflightEstimateGateway(t, nil)
	text, image, video := gw.inflightEstimateDeps().rates(ctx, key, InflightEstimateRequest{Model: "gpt-5", Kind: InflightEstimateToken})
	require.InDelta(t, 0.25, text, 1e-12)
	require.InDelta(t, 0.25, image, 1e-12)
	require.InDelta(t, 0.25, video, 1e-12)

	// With non-managed account pool, inflightPoolRate uses target.RateMultiplier (0.25) fallback.
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	attachInflightSnapshot(gw, snap)
	openAI := &OpenAIGatewayService{schedulerSnapshot: gw.schedulerSnapshot, cfg: gw.cfg, resolver: gw.resolver, billingService: gw.billingService}
	snap.set(target.ID, target.Platform, []Account{{ID: 1, Platform: PlatformOpenAI}})
	for _, kind := range []InflightEstimateKind{InflightEstimateToken, InflightEstimateImage, InflightEstimateVideo} {
		tRate, iRate, vRate := openAI.inflightEstimateDeps(kind).rates(ctx, key, InflightEstimateRequest{Model: "gpt-5", Kind: kind})
		require.InDelta(t, 0.25, tRate, 1e-12)
		require.InDelta(t, 0.25, iRate, 1e-12)
		require.InDelta(t, 0.25, vRate, 1e-12)
	}

	// Single-pool managed account at 0.151 relaxes across token, image, and video requests.
	managed := Account{
		ID:             2,
		Platform:       PlatformOpenAI,
		RateMultiplier: new(0.1),
		Credentials:    map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51},
	}
	snap.set(target.ID, target.Platform, []Account{managed})
	for _, kind := range []InflightEstimateKind{InflightEstimateToken, InflightEstimateImage, InflightEstimateVideo} {
		tRate, iRate, vRate := openAI.inflightEstimateDeps(kind).rates(ctx, key, InflightEstimateRequest{Model: "gpt-5", Kind: kind})
		require.InDelta(t, 0.151, tRate, 1e-12)
		require.InDelta(t, 0.151, iRate, 1e-12)
		require.InDelta(t, 0.151, vRate, 1e-12)
	}

	// Independent image/video multipliers on target are honored during reservation.
	target.ImageRateIndependent, target.ImageRateMultiplier = true, 0.4
	target.VideoRateIndependent, target.VideoRateMultiplier = true, 0.5
	key, _ = EffectiveCompositeAPIKey(&APIKey{ID: 7, UserID: 12, Source: APIKeySourceCanvas, User: &User{ID: 12}, GroupID: &source.ID, Group: source}, decision)
	tRate, iRate, vRate := openAI.inflightEstimateDeps(InflightEstimateVideo).rates(ctx, key, InflightEstimateRequest{Model: "sora-2", Kind: InflightEstimateVideo})
	require.InDelta(t, 0.151, tRate, 1e-12)
	require.InDelta(t, 0.4, iRate, 1e-12)
	require.InDelta(t, 0.5, vRate, 1e-12)

	// When target has a fallback group, singlePool is false so reservation keeps target.RateMultiplier floor (0.25).
	target.ImageRateIndependent, target.VideoRateIndependent = false, false
	target.FallbackGroupID = i64p(99)
	key, _ = EffectiveCompositeAPIKey(&APIKey{ID: 7, UserID: 12, Source: APIKeySourceCanvas, User: &User{ID: 12}, GroupID: &source.ID, Group: source}, decision)
	tRate, _, _ = openAI.inflightEstimateDeps(InflightEstimateToken).rates(ctx, key, InflightEstimateRequest{Model: "gpt-5", Kind: InflightEstimateToken})
	require.InDelta(t, 0.25, tRate, 1e-12)
}
