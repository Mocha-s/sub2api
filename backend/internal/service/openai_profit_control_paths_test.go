package service

// 利润控制请求路径矩阵测试：证明所有文本调度路径都经过利润准入过滤，
// 且任何 fallback 都不能把已排除账号重新放回候选。
// 覆盖：高级调度器候选池（openai_profit_control_test.go）、legacy 引擎、
// previous_response WSv2 粘连（跳过复用但保留绑定 + 倍率恢复重粘连）、
// failover 排除不回收、抢槽后终检、倍率恢复重新准入、
// 用户覆盖倍率 D、composite 计费分组与调度分组分离。

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func profitControlWSAccount(id int64, rate float64, now time.Time) Account {
	account := upstreamCostTestAccount(id, UpstreamBillingProbeStatusOK, rate, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(account, rate)
	account.Status = StatusActive
	account.Schedulable = true
	account.Concurrency = 2
	account.Extra["openai_apikey_responses_websockets_v2_enabled"] = true
	return *account
}

// previous_response_id 粘连：利润不合格 → 跳过复用但不删绑定；倍率恢复 → 重新粘连。
func TestProfitControl_PreviousResponseStickyVetoKeepsBinding(t *testing.T) {
	ctx := profitControlTestCtx(profitControlTestGroup(23, 0.5, 0))
	groupID := int64(23)
	now := time.Now()
	expensive := profitControlWSAccount(31, 0.8, now)

	cache := &stubGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	svc := &OpenAIGatewayService{
		accountRepo:        stubOpenAIAccountRepo{accounts: []Account{expensive}},
		cache:              cache,
		cfg:                newOpenAIWSV2TestConfig(),
		concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
		openaiWSStateStore: store,
	}
	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_profit", expensive.ID, time.Hour))

	selection, err := svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_profit", "gpt-5.1", nil, false)
	require.NoError(t, err)
	require.Nil(t, selection, "上游倍率 0.8 超过阈值 0.5 的账号不应继续命中 previous_response_id 粘连")

	// 利润不合格与 quota auto-pause 同为暂时状态：绑定必须保留。
	boundAccountID, getErr := store.GetResponseAccount(ctx, groupID, "resp_profit")
	require.NoError(t, getErr)
	require.Equal(t, expensive.ID, boundAccountID)

	// 上游倍率回落（探测刷新）后同一绑定重新可用。
	recovered := profitControlWSAccount(31, 0.3, time.Now())
	svc.accountRepo = stubOpenAIAccountRepo{accounts: []Account{recovered}}
	selection, err = svc.SelectAccountByPreviousResponseID(ctx, &groupID, "resp_profit", "gpt-5.1", nil, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, recovered.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

// legacy 引擎（高级调度器关闭）：候选过滤、全排除错误语义与既有语义一致。
func TestProfitControl_LegacyEngineFiltersCandidates(t *testing.T) {
	now := time.Now()
	cheap := upstreamCostTestAccount(41, UpstreamBillingProbeStatusOK, 0.3, now.Add(-time.Minute), 30*time.Minute)
	expensive := upstreamCostTestAccount(42, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(cheap, 0.3)
	profitControlTestAccountWithRate(expensive, 0.8)
	for _, account := range []*Account{cheap, expensive} {
		account.Status = StatusActive
		account.Schedulable = true
		account.Concurrency = 2
	}
	svc := &OpenAIGatewayService{
		accountRepo:        stubOpenAIAccountRepo{accounts: []Account{*cheap, *expensive}},
		cfg:                &config.Config{},
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("false"),
		concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
	}
	groupID := int64(7)

	t.Run("legacy path only admits profitable accounts", func(t *testing.T) {
		ctx := profitControlTestCtx(profitControlTestGroup(groupID, 0.5, 0))
		for i := 0; i < 5; i++ {
			selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			require.Equal(t, cheap.ID, selection.Account.ID)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		}
	})

	t.Run("legacy path all excluded returns standard error", func(t *testing.T) {
		ctx := profitControlTestCtx(profitControlTestGroup(groupID, 0.7, 0.1))
		selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, false)
		require.Nil(t, selection)
		require.Error(t, err)
		require.True(t, errors.Is(err, ErrNoAvailableAccounts))
	})

	t.Run("legacy path keeps official behavior when gate disabled", func(t *testing.T) {
		group := profitControlTestGroup(groupID, 0.7, 0.1)
		group.ProfitControlEnabled = false
		selection, _, err := svc.SelectAccountWithScheduler(profitControlTestCtx(group), &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	})
}

// failover：可盈利账号因失败被排除后，剩余不合格账号不得被"放回"候选。
func TestProfitControl_FailoverDoesNotReadmitExcluded(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

	now := time.Now()
	cheap := upstreamCostTestAccount(51, UpstreamBillingProbeStatusOK, 0.3, now.Add(-time.Minute), 30*time.Minute)
	expensive := upstreamCostTestAccount(52, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(cheap, 0.3)
	profitControlTestAccountWithRate(expensive, 0.8)
	for _, account := range []*Account{cheap, expensive} {
		account.Status = StatusActive
		account.Schedulable = true
		account.Concurrency = 2
	}
	cache := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{
		cheap.ID:     {AccountID: cheap.ID},
		expensive.ID: {AccountID: expensive.ID},
	}}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{*cheap, *expensive}},
		cfg:                &config.Config{},
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		concurrencyService: NewConcurrencyService(cache),
	}
	groupID := int64(7)
	ctx := profitControlTestCtx(profitControlTestGroup(groupID, 0.5, 0))

	// 模拟 failover：上一轮失败的 cheap 已进入 excludedIDs，仅剩 expensive 不合格。
	excluded := map[int64]struct{}{cheap.ID: {}}
	selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", excluded, OpenAIUpstreamTransportAny, false)
	require.Nil(t, selection, "failover 后不得回收利润不合格账号")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrNoAvailableAccounts))
	require.Contains(t, err.Error(), openAIProfitFilterReasonThreshold+"=1")
}

// 抢槽后终检：候选构建后才变得不合格的账号（状态竞态）在取得槽位前被拦截。
func TestProfitControl_PostSlotRecheckVetoes(t *testing.T) {
	now := time.Now()
	expensive := upstreamCostTestAccount(61, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(expensive, 0.8)
	expensive.Status = StatusActive
	expensive.Schedulable = true
	expensive.Concurrency = 2

	cache := &upstreamCostTrackingConcurrencyCache{}
	scheduler := &defaultOpenAIAccountScheduler{service: &OpenAIGatewayService{
		concurrencyService: NewConcurrencyService(cache),
	}}
	ctx := context.WithValue(context.Background(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{
		threshold: 0.5,
		pricingAt: now,
	})
	selectionOrder := []openAIAccountCandidateScore{{
		account:  expensive,
		loadInfo: &AccountLoadInfo{AccountID: expensive.ID},
	}}

	selection, _, err := scheduler.tryAcquireOpenAISelectionOrder(ctx, OpenAIAccountScheduleRequest{Platform: PlatformOpenAI}, selectionOrder)
	require.NoError(t, err)
	require.Nil(t, selection, "抢槽终检必须拦截候选构建后才不合格的账号")
	require.Equal(t, cache.totalAcquires(), cache.releaseCount(expensive.ID), "被拦截账号不得泄漏并发槽位")
}

// 倍率恢复：探测刷新回落到阈值内后，此前被排除的账号重新参与调度。
func TestProfitControl_RateRecoveryReadmitsAccount(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()

	now := time.Now()
	expensive := upstreamCostTestAccount(71, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(expensive, 0.8)
	expensive.Status = StatusActive
	expensive.Schedulable = true
	expensive.Concurrency = 2
	cache := &upstreamCostTrackingConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{
		expensive.ID: {AccountID: expensive.ID},
	}}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{*expensive}},
		cfg:                &config.Config{},
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		concurrencyService: NewConcurrencyService(cache),
	}
	groupID := int64(7)
	ctx := profitControlTestCtx(profitControlTestGroup(groupID, 0.5, 0))

	selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, false)
	require.Nil(t, selection)
	require.Error(t, err)

	// 同步/手工写回：账号倍率回落到 0.3（阈值 0.5 内）后自动恢复参与。
	recovered := upstreamCostTestAccount(71, UpstreamBillingProbeStatusOK, 0.3, time.Now().Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(recovered, 0.3)
	recovered.Status = StatusActive
	recovered.Schedulable = true
	recovered.Concurrency = 2
	svc.accountRepo = schedulerTestOpenAIAccountRepo{accounts: []Account{*recovered}}

	selection, _, err = svc.SelectAccountWithScheduler(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, recovered.ID, selection.Account.ID)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

type profitControlUserRateRepo struct {
	UserGroupRateRepository
	rate *float64
}

func (r profitControlUserRateRepo) GetByUserAndGroup(context.Context, int64, int64) (*float64, error) {
	return r.rate, nil
}

// D 必须取请求用户的真实倍率：有用户覆盖时用覆盖值，绝不退回分组默认。
func TestProfitControl_GateUsesUserOverrideRate(t *testing.T) {
	override := 0.5
	svc := &OpenAIGatewayService{
		userGroupRateResolver: newUserGroupRateResolver(
			profitControlUserRateRepo{rate: &override}, nil, time.Minute, nil, "test.profit",
		),
	}
	groupID := int64(7)
	group := profitControlTestGroup(groupID, 0, 0)
	group.RateMultiplier = 2.0

	ctx := context.WithValue(profitControlTestCtx(group), ctxkey.UserID, int64(42))
	gate := svc.resolveOpenAIProfitControlGate(ctx, &groupID)
	require.NotNil(t, gate)
	require.InDelta(t, 0.5, gate.threshold, 1e-12, "阈值必须基于用户覆盖倍率 0.5，而不是分组默认 2.0")

	// 无用户身份（内部调用）时按分组默认倍率计算。
	gate = svc.resolveOpenAIProfitControlGate(profitControlTestCtx(group), &groupID)
	require.NotNil(t, gate)
	require.InDelta(t, 2.0, gate.threshold, 1e-12)
}

type profitControlGroupRepo struct {
	GroupRepository
	group *Group
}

func (r profitControlGroupRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	return r.group, nil
}

// GetByID 故意 panic：利润门只需要分组配置，不需要 GetByID 附带的账号计数
// 聚合查询。装门走 GetByID 会在 composite/模型路由/fallback 的每次装门（WS
// 每 turn 一次）上多打一条聚合，且发生在「是否启用利润控制」判定之前。
func (r profitControlGroupRepo) GetByID(context.Context, int64) (*Group, error) {
	panic("profit control gate must read groups via GetByIDLite (no account-count aggregation)")
}

// composite 路由：门配置取被调度成员分组，D 取请求真实计费分组（ctx 认证分组）。
func TestProfitControl_CompositeUsesBillingGroupRate(t *testing.T) {
	memberGroupID := int64(7)
	memberGroup := profitControlTestGroup(memberGroupID, 0.5, 0)
	memberGroup.RateMultiplier = 99 // 若 D 误取成员分组倍率，阈值会是 49.5

	billingGroup := &Group{
		ID:             1001,
		Platform:       PlatformComposite,
		Status:         StatusActive,
		Hydrated:       true,
		RateMultiplier: 1.0,
	}
	svc := &OpenAIGatewayService{
		schedulerSnapshot: &SchedulerSnapshotService{groupRepo: profitControlGroupRepo{group: memberGroup}},
	}

	ctx := profitControlTestCtx(billingGroup)
	gate := svc.resolveOpenAIProfitControlGate(ctx, &memberGroupID)
	require.NotNil(t, gate)
	require.InDelta(t, 0.5, gate.threshold, 1e-12, "D 必须来自计费分组（composite 父分组）倍率 1.0")
}

func TestProfitControl_ClaudeCodeFallbackKeepsOriginalRateTarget(t *testing.T) {
	fallback := profitControlTestGroup(8, .2, 0)
	fallback.Platform = PlatformAnthropic
	target := profitControlTestGroup(7, 0, 0)
	target.Platform, target.ClaudeCodeOnly, target.FallbackGroupID = PlatformAnthropic, true, &fallback.ID
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	source.ClaudeCodeOnly, source.FallbackGroupID = true, &fallback.ID
	for _, tc := range []struct {
		name      string
		original  *Group
		composite bool
		want      float64
	}{
		{"dynamic target", target, true, .4},
		{"no target", source, true, .8},
		{"direct", target, false, .4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &userGroupRateResolverRepoStub{rates: map[int64]*float64{target.ID: new(.5), fallback.ID: new(2.)}}
			svc := &GatewayService{groupRepo: profitControlGroupRepo{group: fallback}, userGroupRateResolver: newUserGroupRateResolver(repo, nil, time.Minute, nil, "")}
			ctx := context.WithValue(profitControlTestCtx(tc.original), ctxkey.UserID, int64(42))
			if tc.composite {
				ctx = WithCompositeBillingGroup(ctx, source)
				if tc.original == target {
					ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID})
				}
			}
			ctx, _ = WithGatewayTokenRequestPricing(ctx)
			group, id, err := svc.checkClaudeCodeRestriction(ctx, &tc.original.ID)
			require.NoError(t, err)
			require.Equal(t, fallback.ID, *id)
			ctx = svc.withGatewayProfitControlGate(svc.withGroupContext(ctx, group), id)
			gate, _ := ctx.Value(openAIProfitControlGateCtxKey{}).(*openAIProfitControlGate)
			require.NotNil(t, gate)
			require.Equal(t, fallback.ID, gate.groupID)
			require.Equal(t, tc.original.ID, repo.gotGroupID)
			require.InDelta(t, tc.want, gate.threshold, 1e-12)
			veto, _ := OpenAIProfitControlVeto(ctx, &Account{RateMultiplier: new(.6)})
			require.Equal(t, tc.want < .6, veto)
		})
	}
}

func TestProfitControl_CompositeDynamicPersonalRate(t *testing.T) {
	target := profitControlTestGroup(7, .2, 0)
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: .1, DynamicRateBillingEnabled: true}
	ctx := WithCompositeBillingGroup(profitControlTestCtx(target), source)
	ctx = context.WithValue(ctx, ctxkey.UserID, int64(42))
	rates := newUserGroupRateResolver(profitControlUserRateRepo{rate: testPtrFloat64(.8)}, nil, time.Minute, nil, "")
	openAI := &OpenAIGatewayService{userGroupRateResolver: rates}
	gateway := &GatewayService{userGroupRateResolver: rates}
	openAICtx, _ := openAI.WithOpenAIRequestPricingContext(ctx, &target.ID)
	gatewayCtx, _ := WithGatewayTokenRequestPricing(ctx)
	gatewayCtx = gateway.withGatewayProfitControlGate(gatewayCtx, &target.ID)
	for _, request := range []context.Context{openAICtx, gatewayCtx} {
		account := &Account{RateMultiplier: testPtrFloat64(.1), Credentials: map[string]any{
			"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5,
		}}
		veto, _ := OpenAIProfitControlVeto(request, account)
		require.True(t, veto, "0.1 × 1.5 × 0.8 × 0.8 = 0.096, below account cost")
		account.Credentials["pricing_markup_factor"] = 2.
		veto, _ = OpenAIProfitControlVeto(request, account)
		require.False(t, veto)
	}
}

// legacy 引擎与 DB recheck 共用的资格判定直接覆盖利润门。
func TestProfitControl_EligibilityFunctionVetoes(t *testing.T) {
	now := time.Now()
	gateCtx := context.WithValue(context.Background(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{
		threshold: 0.5,
		pricingAt: now,
	})
	cheap := upstreamCostTestAccount(81, UpstreamBillingProbeStatusOK, 0.3, now.Add(-time.Minute), 30*time.Minute)
	expensive := upstreamCostTestAccount(82, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(cheap, 0.3)
	profitControlTestAccountWithRate(expensive, 0.8)
	for _, account := range []*Account{cheap, expensive} {
		account.Status = StatusActive
		account.Schedulable = true
	}

	require.True(t, isOpenAICompatibleAccountEligibleForRequest(gateCtx, cheap, PlatformOpenAI, "", false, ""))
	require.False(t, isOpenAICompatibleAccountEligibleForRequest(gateCtx, expensive, PlatformOpenAI, "", false, ""))
	// 无门时保持既有行为。
	require.True(t, isOpenAICompatibleAccountEligibleForRequest(context.Background(), expensive, PlatformOpenAI, "", false, ""))
}

// legacy 引擎粘性写回（评审 M-Legacy 回归）：门下选号阶段不得直写粘性——
// 终检否决的账号不能成为新绑定；无门保持官方 eager 绑定与原 TTL 语义。
func TestProfitControl_LegacyEngineDefersStickyBindingUnderGate(t *testing.T) {
	now := time.Now()
	cheap := upstreamCostTestAccount(45, UpstreamBillingProbeStatusOK, 0.3, now.Add(-time.Minute), 30*time.Minute)
	expensive := upstreamCostTestAccount(46, UpstreamBillingProbeStatusOK, 0.8, now.Add(-time.Minute), 30*time.Minute)
	profitControlTestAccountWithRate(cheap, 0.3)
	profitControlTestAccountWithRate(expensive, 0.8)
	for _, account := range []*Account{cheap, expensive} {
		account.Status = StatusActive
		account.Schedulable = true
		account.Concurrency = 2
	}
	groupID := int64(9)
	const sessionHash = "legacy-sticky"
	newSvc := func(bindings map[string]int64) (*OpenAIGatewayService, *schedulerTestGatewayCache) {
		cache := &schedulerTestGatewayCache{sessionBindings: bindings}
		return &OpenAIGatewayService{
			accountRepo:        stubOpenAIAccountRepo{accounts: []Account{*cheap, *expensive}},
			cfg:                &config.Config{},
			rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("false"),
			concurrencyService: NewConcurrencyService(stubConcurrencyCache{}),
			cache:              cache,
		}, cache
	}

	t.Run("gated selection defers binding to terminal admission", func(t *testing.T) {
		svc, cache := newSvc(map[string]int64{})
		ctx := profitControlTestCtx(profitControlTestGroup(groupID, 0.5, 0))
		selection, _, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-test", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.Equal(t, cheap.ID, selection.Account.ID)
		require.Empty(t, cache.sessionBindings, "门下 legacy 选号阶段不得直写粘性绑定")
		require.True(t, selection.ProfitGateActive(), "legacy 选号结果同样携带门")
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	})

	t.Run("ungated selection keeps official eager binding", func(t *testing.T) {
		svc, cache := newSvc(map[string]int64{})
		group := profitControlTestGroup(groupID, 0.5, 0)
		group.ProfitControlEnabled = false
		selection, _, err := svc.SelectAccountWithScheduler(profitControlTestCtx(group), &groupID, "", sessionHash, "gpt-test", nil, OpenAIUpstreamTransportAny, false)
		require.NoError(t, err)
		require.NotNil(t, selection)
		require.NotEmpty(t, cache.sessionBindings, "无门时 legacy 选号保持官方 eager 绑定")
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
	})
}

func TestGatewayProfitControl_GeminiDynamicPersonalRate(t *testing.T) {
	group := profitControlTestGroup(7, .2, 0)
	group.Platform = PlatformGemini
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	ctx := WithCompositeBillingGroup(profitControlTestCtx(group), source)
	ctx = context.WithValue(ctx, ctxkey.UserID, int64(42))
	ctx, _ = WithGatewayTokenRequestPricing(ctx)
	gw := &GatewayService{userGroupRateResolver: newUserGroupRateResolver(profitControlUserRateRepo{rate: testPtrFloat64(.5)}, nil, time.Minute, nil, "")}
	account := &Account{RateMultiplier: testPtrFloat64(.6), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5}}
	veto, _ := OpenAIProfitControlVeto(gw.withGatewayProfitControlGate(ctx, &group.ID), account)
	require.True(t, veto)
}

func TestDynamicRequestPersonalRateSurvivesCacheExpiry(t *testing.T) {
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1.2, DynamicRateBillingEnabled: true}
	target := profitControlTestGroup(7, .2, 0)
	target.ModelPricing = []ChannelModelPricing{{Models: []string{"custom"}, BillingMode: BillingModePerRequest, PerRequestPrice: testPtrFloat64(1)}}
	key := &APIKey{ID: 22, UserID: 42, User: &User{ID: 42}, Group: target, GroupID: &target.ID}
	account := &Account{ID: 33, RateMultiplier: testPtrFloat64(.6), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.5}}
	base := WithCompositeBillingGroup(profitControlTestCtx(target), source)
	base = context.WithValue(base, ctxkey.UserID, key.UserID)
	for _, tc := range []struct {
		name            string
		initial         *float64
		reserve, charge float64
	}{
		{"missing", nil, 1.2, .9}, {"equal to group", testPtrFloat64(1.2), 1.44, 1.08},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &userGroupRateResolverRepoStub{rate: tc.initial}
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			billing := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, repo)
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			ctx := withRequestUserGroupRateState(base)
			reserved, priced := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: "custom"})
			require.True(t, priced)
			require.InDelta(t, tc.reserve, reserved, 1e-12)
			repo.rate = testPtrFloat64(.5)
			svc.userGroupRateResolver.cache.Flush()
			ctx, at := svc.WithOpenAIRequestPricingContext(ctx, &target.ID)
			veto, _ := OpenAIProfitControlVeto(ctx, account)
			require.False(t, veto)
			next, _ := svc.WithOpenAITurnPricingContext(ctx, &target.ID)
			veto, _ = OpenAIProfitControlVeto(next, account)
			require.True(t, veto)
			async := CopyRequestUserGroupRateState(ctx, WithCompositeBillingGroup(context.Background(), source))
			err := svc.RecordUsage(async, &OpenAIRecordUsageInput{Result: &OpenAIForwardResult{RequestID: "long", Model: "gpt-5.1", Usage: OpenAIUsage{InputTokens: 1000}}, APIKey: key, User: key.User, Account: account, PricingAt: at})
			require.NoError(t, err)
			require.InDelta(t, tc.charge, logs.lastLog.RateMultiplier, 1e-12)
			require.InDelta(t, tc.charge*logs.lastLog.TotalCost, billing.lastCmd.BalanceCost, 1e-12)
			newRequest, _ := svc.WithOpenAIRequestPricingContext(base, &target.ID)
			for _, updated := range []context.Context{next, newRequest} {
				require.InDelta(t, .45, resolveUsageRates(updated, svc.ResolveUserGroupRateMultiplier, key, key.UserID, account, 1, at).text, 1e-12)
			}
		})
	}
}

func TestTeamOwnerRateSharedByGateReservationAndUsage(t *testing.T) {
	target := profitControlTestGroup(7, .151, 0)
	target.RateMultiplier = .151
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	key := &APIKey{TeamID: i64p(5), Team: &Team{ID: 5, OwnerUserID: 220}, UserID: 42, User: &User{ID: 42}, GroupID: &target.ID, Group: target}
	ctx := WithCompositeBillingGroup(profitControlTestCtx(target), source)
	ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: PlatformOpenAI})
	ctx = context.WithValue(ctx, ctxkey.UserID, key.UserID)
	ctx = context.WithValue(ctx, ctxkey.TeamID, *key.TeamID)
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, key.Team.OwnerUserID)
	account := &Account{RateMultiplier: testPtrFloat64(.1), Credentials: map[string]any{"pricing_managed_by": "api-pricing-sync", "pricing_markup_factor": 1.51}}
	repo := &userGroupRateResolverRepoStub{rate: testPtrFloat64(.0755)}
	svc := &OpenAIGatewayService{userGroupRateResolver: newUserGroupRateResolver(repo, nil, time.Minute, nil, "")}
	ctx, err := WithRequestUserRate(ctx, key, svc.ResolveUserGroupRateMultiplier)
	require.NoError(t, err)
	require.Equal(t, key.Team.OwnerUserID, repo.gotUserID)
	require.Equal(t, target.ID, repo.gotGroupID)
	repo.rate = testPtrFloat64(1.51)
	svc.userGroupRateResolver.cache.Flush()
	ctx, at := svc.WithOpenAIRequestPricingContext(ctx, &target.ID)
	veto, _ := OpenAIProfitControlVeto(ctx, account)
	require.True(t, veto)
	_, _, video := svc.inflightEstimateDeps(InflightEstimateVideo).rates(ctx, key, InflightEstimateRequest{Model: "model", Kind: InflightEstimateVideo})
	require.Equal(t, .0755, video)
	async := CopyRequestUserGroupRateState(ctx, WithCompositeBillingGroup(context.Background(), source))
	require.InDelta(t, .0755, resolveUsageRates(async, svc.ResolveUserGroupRateMultiplier, key, key.UserID, account, 1, at).text, 1e-12)
	require.Equal(t, 1, repo.calls)
	next, _ := svc.WithOpenAITurnPricingContext(ctx, &target.ID)
	require.InDelta(t, 1.51, resolveUsageRates(next, svc.ResolveUserGroupRateMultiplier, key, key.UserID, account, 1, at).text, 1e-12)
	require.Equal(t, key.UserID, ctx.Value(ctxkey.UserID))
}

func TestTeamFixedGroupRateSnapshot(t *testing.T) {
	target := profitControlTestGroup(7, .2, 0)
	target.RateMultiplier = 1
	key := &APIKey{TeamID: i64p(5), Team: &Team{ID: 5, OwnerUserID: 22}, UserID: 11, GroupID: &target.ID, Group: target}
	for _, composite := range []bool{false, true} {
		ctx := context.WithValue(profitControlTestCtx(target), ctxkey.TeamID, *key.TeamID)
		ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, key.Team.OwnerUserID)
		billingID := target.ID
		if composite {
			billingID = 41
			ctx = WithCompositeBillingGroup(ctx, &Group{ID: billingID, Platform: PlatformComposite, Hydrated: true, Status: StatusActive, RateMultiplier: 1})
		}
		repo := &userGroupRateResolverRepoStub{rate: testPtrFloat64(.5)}
		svc := &OpenAIGatewayService{userGroupRateResolver: newUserGroupRateResolver(repo, nil, time.Minute, nil, "")}
		ctx, at := svc.WithOpenAIRequestPricingContext(ctx, &target.ID)
		require.Equal(t, billingID, repo.gotGroupID)
		require.Equal(t, key.Team.OwnerUserID, repo.gotUserID)
		account := &Account{RateMultiplier: testPtrFloat64(.6)}
		veto, _ := OpenAIProfitControlVeto(ctx, account)
		require.True(t, veto)
		repo.rate = testPtrFloat64(1)
		svc.userGroupRateResolver.cache.Flush()
		base := context.Background()
		if source, ok := CompositeBillingGroupFromContext(ctx); ok {
			base = WithCompositeBillingGroup(base, source)
		}
		async := CopyRequestUserGroupRateState(ctx, base)
		require.Equal(t, .5, resolveUsageRates(async, svc.ResolveUserGroupRateMultiplier, key, key.UserID, account, 1, at).text)
		require.Equal(t, 1, repo.calls)
		next, _ := svc.WithOpenAITurnPricingContext(ctx, &target.ID)
		veto, _ = OpenAIProfitControlVeto(next, account)
		require.False(t, veto)
		require.Equal(t, 1., resolveUsageRates(next, svc.ResolveUserGroupRateMultiplier, key, key.UserID, account, 1, at).text)
	}
}

func TestTeamDynamicProfitGateWithoutOverrideKeepsManagedCandidateFactor(t *testing.T) {
	target := profitControlTestGroup(7, .151, 0)
	target.RateMultiplier = .151
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	team := &Team{ID: 5, OwnerUserID: 31}
	ctx := WithCompositeBillingGroup(profitControlTestCtx(target), source)
	ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: target.Platform})
	ctx = context.WithValue(ctx, ctxkey.TeamID, team.ID)
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, team.OwnerUserID)
	lookup := newUserGroupRateResolver(&userGroupRateResolverRepoStub{}, nil, time.Minute, nil, "").Resolve

	gate := newProfitControlGate(ctx, target, source, time.Now(), lookup)
	wantFactor := 1 - target.ProfitMinMargin - target.ProfitSafetyBuffer
	require.InDelta(t, source.RateMultiplier*wantFactor, gate.threshold, 1e-12)
	require.NotNil(t, gate.managedFactor)
	require.InDelta(t, wantFactor, *gate.managedFactor, 1e-12)
}

func TestTeamDynamicProfitGateWithOverrideUsesSettlementThreshold(t *testing.T) {
	target := profitControlTestGroup(7, .1, 0)
	target.RateMultiplier = 3
	source := &Group{ID: 41, Platform: PlatformComposite, Status: StatusActive, Hydrated: true, RateMultiplier: 1, DynamicRateBillingEnabled: true}
	team := &Team{ID: 5, OwnerUserID: 31}
	ctx := WithCompositeBillingGroup(profitControlTestCtx(target), source)
	ctx = WithCompositeRouteDecision(ctx, CompositeRouteDecision{Matched: true, TargetGroupID: &target.ID, TargetPlatform: target.Platform})
	ctx = context.WithValue(ctx, ctxkey.TeamID, team.ID)
	ctx = context.WithValue(ctx, ctxkey.TeamOwnerID, team.OwnerUserID)
	repo := &userGroupRateResolverRepoStub{rate: testPtrFloat64(1)}
	lookup := newUserGroupRateResolver(repo, nil, time.Minute, nil, "").Resolve

	gate := newProfitControlGate(ctx, target, source, time.Now(), lookup)
	require.InDelta(t, .9, gate.threshold, 1e-12)
	require.Nil(t, gate.managedFactor, "an explicit team rate must use the same threshold as settlement")
	account := &Account{
		RateMultiplier: testPtrFloat64(2),
		Credentials: map[string]any{
			"pricing_managed_by":    "api-pricing-sync",
			"pricing_markup_factor": 1.5,
		},
	}
	veto, _ := openAIProfitControlVetoReason(context.WithValue(ctx, openAIProfitControlGateCtxKey{}, gate), account)
	require.True(t, veto, "upstream cost 2 exceeds the explicit-rate threshold 0.9")
}
