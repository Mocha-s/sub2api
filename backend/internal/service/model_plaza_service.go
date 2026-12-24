package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	gocache "github.com/patrickmn/go-cache"
)

// PlazaOfficialPricing 模型广场展示用的官方参考价（USD per token），与计费同源：
// LiteLLM → 内置兜底价卡 → 模型策略。字段为 nil 表示该项缺失（0 视为未配置）。
type PlazaOfficialPricing struct {
	InputPrice        *float64
	OutputPrice       *float64
	CacheWritePrice   *float64 // 5m 缓存写入（= LiteLLM cache_creation）
	CacheWrite1hPrice *float64 // 1h 缓存写入，仅计费会区分 5m/1h 时给出
	CacheReadPrice    *float64
	// Intervals 官方长上下文阶梯（多档时给出），不受分组开关影响。
	Intervals []PricingInterval
}

// PlazaModel 模型广场中单个模型条目：按实收口径合成的展示定价 + 官方参考价。
type PlazaModel struct {
	Name            string
	Description     string
	Platform        string
	Pricing         *ChannelModelPricing
	OfficialPricing *PlazaOfficialPricing
	// LongContextBasis 多档时的计价基准（整单 / 仅超出部分），单档为空。
	LongContextBasis ContextPricingBasis
	// TimePricing 计费会生效的分时倍率时段；无分时为 nil。
	TimePricing *TimePricingSchedule
	// Status 上游可用状态；无数据为 nil。
	Status *UpstreamModelStatus
	// RateMultiplier 为动态聚合目标倍率或直连团队可确定的账号售价倍率。
	RateMultiplier *float64
	// 动态聚合按目标组默认倍率换算专属因子，保留独立媒体报价。
	RateGroupID      int64
	RateGroupDefault float64
}

func (g PlazaGroup) IsCanvasManaged() bool {
	return g.HiddenFromUsers || g.ManagedBy == GroupManagedByCanvas
}

// PlazaGroup 模型广场中以分组为顶层的条目。
//
// 与 AvailableGroupRef 相比多了 Description 与 Models；Models 来自该分组关联渠道的
// 支持模型（普通分组按分组平台隔离，Composite 分组展开关联渠道已配置的
// 具体平台），与「可用渠道」页口径一致。
type PlazaGroup struct {
	HiddenFromUsers        bool
	ManagedBy              string
	FixedMediaPrice        bool
	ProjectedTargetGroupID int64
	ID                     int64
	Name                   string
	Description            string
	I18n                   GroupI18n
	Platform               string
	SubscriptionType       string
	RateMultiplier         float64
	PeakRateEnabled        bool
	PeakStart              string
	PeakEnd                string
	PeakRateMultiplier     float64
	IsExclusive            bool
	// 图片按次实付倍率：ImageRateIndependent 为 true 时，图片计费模型的实付
	// = 档位价 × ImageRateMultiplier，不乘分组/用户专属倍率（与计费口径一致）。
	ImageRateIndependent bool
	ImageRateMultiplier  float64
	// 视频独立倍率与图片独立倍率分别配置，开启时覆盖分组/用户专属倍率。
	VideoRateIndependent bool
	VideoRateMultiplier  float64
	// LongContextPricingEnabled 分组是否按上下文长度应用阶梯价；关闭时模型展示的是最低档。
	LongContextPricingEnabled bool
	DynamicRateBillingEnabled bool
	Models                    []PlazaModel
}

func pricingDescription(pricing *ChannelModelPricing) string {
	if pricing == nil {
		return ""
	}
	return strings.TrimSpace(pricing.Description)
}

// ModelPlazaService 聚合模型广场数据。
//
// 模型枚举来自渠道配置；token 模型的展示单价与阶梯由 BillingService 的阶梯表
// 查询给出（与扣费走同一条解析链与计费函数），图片/按次模型沿用渠道/分组档位价。
type ModelPlazaService struct {
	channelRepo    ChannelRepository
	accountRepo    AccountRepository
	groupRepo      GroupRepository
	pricingService *PricingService
	billingService *BillingService
	resolver       *ModelPricingResolver
	statusService  *UpstreamModelStatusService

	compositeRoutes *CompositeRouteResolver
	compositeCache  *gocache.Cache
}

// NewModelPlazaService 创建模型广场服务。
func NewModelPlazaService(
	channelRepo ChannelRepository,
	groupRepo GroupRepository,
	pricingService *PricingService,
	billingService *BillingService,
	resolver *ModelPricingResolver,
	statusService *UpstreamModelStatusService,
) *ModelPlazaService {
	return &ModelPlazaService{
		channelRepo:    channelRepo,
		groupRepo:      groupRepo,
		pricingService: pricingService,
		billingService: billingService,
		resolver:       resolver,
		statusService:  statusService,
	}
}

// ApplyAccountRates 按可用账号的实际售价倍率更新模型报价。独立媒体价和固定价不随账号变化。
func (s *ModelPlazaService) ApplyAccountRates(ctx context.Context, groups []PlazaGroup) error {
	if s.accountRepo == nil {
		return nil
	}
	accountsMemo := make(map[string][]Account)
	listAccounts := func(groupID int64, platform string) ([]Account, error) {
		key := fmt.Sprintf("%d:%s", groupID, platform)
		if accounts, ok := accountsMemo[key]; ok {
			return accounts, nil
		}
		platforms := modelPlazaAccountPlatforms(platform)
		accounts, err := s.accountRepo.ListModelAvailabilityCandidates(ctx, &groupID, platforms, false)
		if err != nil {
			return nil, fmt.Errorf("list model plaza accounts for group %d: %w", groupID, err)
		}
		accountsMemo[key] = accounts
		return accounts, nil
	}
	apply := func(groupID int64, platform, model string, fallback float64) (*float64, error) {
		accounts, err := listAccounts(groupID, platform)
		if err != nil {
			return nil, err
		}
		if s.resolver != nil && s.resolver.channelService != nil {
			model = s.resolver.channelService.ResolveChannelMapping(ctx, groupID, model).MappedModel
		}
		return accountRate(accounts, platform, model, fallback), nil
	}
	for i := range groups {
		g := &groups[i]
		if g.FixedMediaPrice {
			continue
		}
		if g.Platform == PlatformComposite {
			if !g.DynamicRateBillingEnabled {
				continue
			}
			for j := range g.Models {
				m := &g.Models[j]
				if m.RateGroupID <= 0 || g.independentMediaRate(m.Pricing) != nil {
					continue
				}
				rate, err := apply(m.RateGroupID, m.Platform, m.Name, m.RateGroupDefault)
				if err != nil {
					return err
				}
				if rate != nil {
					m.RateMultiplier = rate
				}
			}
			continue
		}
		if g.SubscriptionType != SubscriptionTypeStandard {
			continue
		}
		for j := range g.Models {
			m := &g.Models[j]
			if g.independentMediaRate(m.Pricing) != nil {
				continue
			}
			rate, err := apply(g.ID, g.Platform, m.Name, g.RateMultiplier)
			if err != nil {
				return err
			}
			m.RateMultiplier = rate
		}
	}
	return nil
}

func modelPlazaAccountPlatforms(platform string) []string {
	platforms := []string{platform}
	if platform == PlatformGemini || platform == PlatformAnthropic {
		platforms = append(platforms, PlatformAntigravity)
	}
	return platforms
}

func accountRate(accounts []Account, groupPlatform, model string, fallback float64) *float64 {
	var rate *float64
	for i := range accounts {
		a := &accounts[i]
		if a.Platform == PlatformAntigravity && groupPlatform != PlatformAntigravity && !a.IsMixedSchedulingEnabled() {
			continue
		}
		if !a.IsModelSupported(model) {
			continue
		}
		base := effectiveRequestRateMultiplier(a, fallback)
		if base == fallback || (rate != nil && *rate != base) {
			return nil
		}
		rate = &base
	}
	return rate
}

// ListGroups 返回模型广场数据：每个活跃分组附带其可用模型与定价。
//
// 模型枚举口径与 ListAvailable 一致（Active 渠道、SupportedModels ∪ 全局定价回落、
// 平台隔离），仅把顶层从渠道换成分组：
//   - 渠道按 lower(name) 排序后遍历，保证同名模型去重结果确定；
//   - 同分组同名模型「先见者胜」，仅当已存条目无定价而新条目有定价时升级替换；
//   - token 模型的单价与阶梯按实收口径合成（见 ResolveContextPricingSchedule），
//     图片/视频计费模型的档位价按实收口径合成（见 plazaImageDisplayPricing / plazaVideoDisplayPricing）；
//   - 每个模型附带官方参考价（查不到为 nil）；
//   - 只返回 Models 非空的分组；分组按 RateMultiplier 升序（同倍率按名称），
//     组内模型按名称排序。
//
// 可见性过滤（专属分组）不在此层做，由 handler 按登录态裁剪。
func (s *ModelPlazaService) ListGroups(ctx context.Context) ([]PlazaGroup, error) {
	channels, err := s.channelRepo.ListAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	groups, err := s.groupRepo.ListActive(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active groups: %w", err)
	}

	sort.SliceStable(channels, func(i, j int) bool {
		return strings.ToLower(channels[i].Name) < strings.ToLower(channels[j].Name)
	})

	byGroup := make(map[int64]*PlazaGroup, len(groups))
	groupEnt := make(map[int64]*Group, len(groups))
	order := make([]int64, 0, len(groups))
	for i := range groups {
		g := &groups[i]
		byGroup[g.ID] = &PlazaGroup{
			DynamicRateBillingEnabled: g.Platform == PlatformComposite && g.DynamicRateBillingEnabled,
			ID:                        g.ID,
			HiddenFromUsers:           g.HiddenFromUsers,
			ManagedBy:                 g.ManagedBy,
			Name:                      g.Name,
			Description:               g.Description,
			I18n:                      g.I18n,
			Platform:                  g.Platform,
			SubscriptionType:          g.SubscriptionType,
			RateMultiplier:            g.RateMultiplier,
			PeakRateEnabled:           g.PeakRateEnabled,
			PeakStart:                 g.PeakStart,
			PeakEnd:                   g.PeakEnd,
			PeakRateMultiplier:        g.PeakRateMultiplier,
			IsExclusive:               g.IsExclusive,
			ImageRateIndependent:      g.ImageRateIndependent,
			ImageRateMultiplier:       g.ImageRateMultiplier,
			VideoRateIndependent:      g.VideoRateIndependent,
			VideoRateMultiplier:       g.VideoRateMultiplier,
			LongContextPricingEnabled: g.LongContextPricingEnabled,
		}
		groupEnt[g.ID] = g
		order = append(order, g.ID)
	}

	type modelKey struct {
		platform string
		name     string
	}
	// modelIdx[groupID][platform+modelName] = index into byGroup[groupID].Models
	modelIdx := make(map[int64]map[modelKey]int, len(groups))
	for i := range channels {
		ch := &channels[i]
		if ch.Status != StatusActive {
			continue
		}
		ch.normalizeBillingModelSource()
		supported := ch.SupportedModels()
		fillGlobalPricingFallback(s.pricingService, supported)

		for _, gid := range ch.GroupIDs {
			pg, ok := byGroup[gid]
			if !ok {
				continue
			}
			models := supported
			if CanvasVideoEnabled(ch) {
				if !pg.IsExclusive || !groupEnt[gid].AllowVideoGeneration {
					continue
				}
				models = canvasCatalogEntries(ch, groupEnt[gid])
				pg.FixedMediaPrice = true
				pg.RateMultiplier = 1
				pg.PeakRateEnabled = false
			} else if ch.SourceGroupID != nil {
				if s.resolver == nil || s.resolver.channelService == nil {
					continue
				}
				cat, e := s.resolver.channelService.ExclusiveMedia(ctx, groupEnt[gid])
				if e != nil || cat == nil {
					continue
				}
				models = cat.supported()
				pg.FixedMediaPrice = true
				pg.RateMultiplier = 1
				pg.ImageRateIndependent = false
				pg.VideoRateIndependent = false
				pg.PeakRateEnabled = false
			}
			idx := modelIdx[gid]
			if idx == nil {
				idx = make(map[modelKey]int, len(supported))
				modelIdx[gid] = idx
			}
			for j := range models {
				m := models[j]
				if pg.Platform == PlatformComposite {
					if !isConcreteRequestPlatform(m.Platform) {
						continue
					}
				} else if m.Platform != pg.Platform {
					continue
				}
				key := modelKey{platform: m.Platform, name: m.Name}
				if at, seen := idx[key]; seen {
					// 先见者胜；仅当已存条目无定价而新条目有定价时升级。
					if pg.Models[at].Pricing == nil && m.Pricing != nil {
						pg.Models[at].Pricing = m.Pricing
					}
					continue
				}
				idx[key] = len(pg.Models)
				pg.Models = append(pg.Models, PlazaModel{
					Name:        m.Name,
					Description: pricingDescription(m.Pricing),
					Platform:    m.Platform,
					Pricing:     m.Pricing,
				})
			}
		}
	}

	officialMemo := make(map[string]*PlazaOfficialPricing)
	for _, gid := range order {
		pg := byGroup[gid]
		sort.SliceStable(pg.Models, func(i, j int) bool {
			if pg.Models[i].Name != pg.Models[j].Name {
				return pg.Models[i].Name < pg.Models[j].Name
			}
			return pg.Models[i].Platform < pg.Models[j].Platform
		})
		g := groupEnt[gid]
		for j := range pg.Models {
			m := &pg.Models[j]
			if IsCanvasVideoStrategyID(m.Name) {
				continue
			}
			if !pg.FixedMediaPrice {
				s.fillDisplayPricing(ctx, m, g)
			}
			// 官方参考价是每 token 价，对按张/按秒/按次计费的模型没有意义。
			if m.Pricing == nil || m.Pricing.BillingMode == "" || m.Pricing.BillingMode == BillingModeToken {
				m.OfficialPricing = s.lookupOfficialPricing(ctx, m.Name, officialMemo)
			}
			m.Status = s.statusService.StatusFor(gid, m.Platform, m.Name)
		}
	}

	// 聚合分组要用目标分组已合成好的展示价，所以在所有分组填充完后再展开。
	// 逐模型解析共用一份 memo，目标分组/路由/候选账号每次构建只加载一次。
	compositeCtx := withCompositeResolveMemo(ctx)
	out := make([]PlazaGroup, 0, len(order))
	for _, gid := range order {
		pg := byGroup[gid]
		if models, ok := s.compositePlazaModels(compositeCtx, groupEnt[gid], byGroup); ok {
			pg.Models = models
			if g := groupEnt[gid]; g != nil && g.IsCanvasManaged() && g.DynamicRateBillingEnabled && len(models) > 0 {
				targetID := models[0].RateGroupID
				singleTarget := targetID > 0
				for _, m := range models[1:] {
					if m.RateGroupID != targetID {
						singleTarget = false
						break
					}
				}
				if singleTarget {
					if target := byGroup[targetID]; target != nil {
						pg.ProjectedTargetGroupID = targetID
						pg.FixedMediaPrice = target.FixedMediaPrice
						pg.RateMultiplier = target.RateMultiplier
						pg.PeakRateEnabled = target.PeakRateEnabled
						pg.PeakStart = target.PeakStart
						pg.PeakEnd = target.PeakEnd
						pg.PeakRateMultiplier = target.PeakRateMultiplier
						pg.ImageRateIndependent = target.ImageRateIndependent
						pg.ImageRateMultiplier = target.ImageRateMultiplier
						pg.VideoRateIndependent = target.VideoRateIndependent
						pg.VideoRateMultiplier = target.VideoRateMultiplier
						pg.LongContextPricingEnabled = target.LongContextPricingEnabled
					}
				}
			}
		} else if pg.Platform == PlatformComposite && groupEnt[gid].DynamicRateBillingEnabled && !pg.FixedMediaPrice {
			for i := range pg.Models {
				pg.Models[i].RateMultiplier = pg.modelRate(pg.Models[i].Pricing)
			}
		}
		if len(pg.Models) == 0 {
			continue
		}
		out = append(out, *pg)
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].RateMultiplier != out[j].RateMultiplier {
			return out[i].RateMultiplier < out[j].RateMultiplier
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// fillDisplayPricing 把模型的展示定价换成实收口径：
// token 模型取计费阶梯表（单价与档位均由真实计费函数得出），
// 图片/视频计费模型合成分组档位价（见 plazaImageDisplayPricing / plazaVideoDisplayPricing），
// 其余（或阶梯表不可用时）沿用渠道定价。
func (s *ModelPlazaService) fillDisplayPricing(ctx context.Context, m *PlazaModel, g *Group) {
	if groupPricing := matchGroupModelPricing(g, m.Name); groupPricing != nil {
		m.Pricing = groupPricing
	}
	if s.billingService != nil && s.resolver != nil {
		sched, err := s.billingService.ResolveContextPricingSchedule(ctx, s.resolver, ContextPricingScheduleInput{
			Model:    m.Name,
			Group:    g,
			Platform: m.Platform,
		})
		if err == nil && sched != nil && len(sched.Tiers) > 0 {
			m.Pricing = plazaPricingFromSchedule(m.Pricing, sched)
			if len(sched.Tiers) > 1 {
				m.LongContextBasis = sched.Basis
			}
			m.TimePricing = sched.TimePricing
			return
		}
	}
	m.Pricing = plazaVideoDisplayPricing(m.Pricing, g, m.Name)
	m.Pricing = plazaImageDisplayPricing(m.Pricing, g)
}

// plazaPricingFromSchedule 把阶梯表压成展示用的 ChannelModelPricing：
// 平价取首档单价，多档时 Intervals 逐档给出绝对单价；图片/按次字段沿用原始定价。
func plazaPricingFromSchedule(raw *ChannelModelPricing, sched *ContextPricingSchedule) *ChannelModelPricing {
	out := &ChannelModelPricing{BillingMode: BillingModeToken}
	if raw != nil {
		out.ImageInputPrice = raw.ImageInputPrice
		out.ImageOutputPrice = raw.ImageOutputPrice
		out.PerRequestPrice = raw.PerRequestPrice
		out.ReasoningEffortMultipliers = reasoningEffortMultipliersFromPricing(raw)
	}
	first := sched.Tiers[0]
	out.InputPrice = first.Input
	out.OutputPrice = first.Output
	out.CacheWritePrice = first.CacheWrite
	out.CacheWrite1hPrice = first.CacheWrite1h
	out.CacheReadPrice = first.CacheRead
	if len(sched.Tiers) > 1 {
		out.Intervals = plazaIntervalsFromTiers(sched.Tiers)
	}
	return out
}

func plazaIntervalsFromTiers(tiers []ContextPricingTier) []PricingInterval {
	intervals := make([]PricingInterval, 0, len(tiers))
	for i, t := range tiers {
		intervals = append(intervals, PricingInterval{
			MinTokens:         t.MinTokens,
			MaxTokens:         t.MaxTokens,
			TierLabel:         t.Label,
			InputPrice:        t.Input,
			OutputPrice:       t.Output,
			CacheWritePrice:   t.CacheWrite,
			CacheWrite1hPrice: t.CacheWrite1h,
			CacheReadPrice:    t.CacheRead,
			SortOrder:         i,
		})
	}
	return intervals
}

// plazaImageDisplayPricing 为图片计费模型合成展示定价，使档位价与实收口径一致：
// 每档（1K/2K/4K）单价 = 分组图片价 > 渠道同档位价 > 渠道默认按次价，无价的档不展示。
// 分组未配任何图片价、或定价非图片模式时原样返回。返回克隆，不修改入参
// （渠道定价指针指向缓存共享数据）。
func plazaImageDisplayPricing(p *ChannelModelPricing, g *Group) *ChannelModelPricing {
	if p == nil || g == nil || p.BillingMode != BillingModeImage {
		return p
	}
	if g.ImagePrice1K == nil && g.ImagePrice2K == nil && g.ImagePrice4K == nil {
		return p
	}
	channelTierPrice := func(label string) *float64 {
		for i := range p.Intervals {
			if p.Intervals[i].TierLabel == label && p.Intervals[i].PerRequestPrice != nil {
				return p.Intervals[i].PerRequestPrice
			}
		}
		return p.PerRequestPrice
	}
	tiers := []struct {
		label      string
		groupPrice *float64
	}{
		{"1K", g.ImagePrice1K},
		{"2K", g.ImagePrice2K},
		{"4K", g.ImagePrice4K},
	}
	clone := *p
	clone.Intervals = make([]PricingInterval, 0, len(tiers))
	for i, t := range tiers {
		price := t.groupPrice
		if price == nil {
			price = channelTierPrice(t.label)
		}
		if price == nil {
			continue
		}
		v := *price
		clone.Intervals = append(clone.Intervals, PricingInterval{
			TierLabel:       t.label,
			PerRequestPrice: &v,
			SortOrder:       i,
		})
	}
	return &clone
}

// plazaVideoDisplayPricing 为视频计费模型合成展示定价，使档位价与实收口径一致：
// 每档（480p/720p/1080p）每秒单价 = 渠道同档位价 > 渠道默认每秒价 > 分组每秒价
// （分组 VideoModelPrices 按模型优先于分档配置），渠道未配的档回落到分组价，无价的档不展示。
// 分组未配任何视频价、渠道定价缺失或定价非视频模式时原样返回。返回克隆，不修改入参
// （渠道定价指针指向缓存共享数据）。
func plazaVideoDisplayPricing(p *ChannelModelPricing, g *Group, modelName string) *ChannelModelPricing {
	if p == nil || g == nil || !isVideoBillingMode(p.BillingMode) {
		return p
	}
	tiers := []string{VideoBillingResolution480P, VideoBillingResolution720P, VideoBillingResolution1080P}
	groupPrice := func(label string) *float64 { return g.GetVideoPriceForModel(modelName, label) }
	hasGroupPrice := false
	for _, label := range tiers {
		if groupPrice(label) != nil {
			hasGroupPrice = true
			break
		}
	}
	if !hasGroupPrice {
		return p
	}
	// 渠道同档位价（tier_label 归一化后匹配）> 渠道默认每秒价。
	channelTierPrice := func(label string) *float64 {
		for i := range p.Intervals {
			if NormalizeVideoBillingTierLabel(p.Intervals[i].TierLabel) == label && p.Intervals[i].VideoPricePerSecond != nil {
				return p.Intervals[i].VideoPricePerSecond
			}
		}
		return p.VideoPricePerSecond
	}
	clone := *p
	clone.Intervals = make([]PricingInterval, 0, len(tiers))
	for i, label := range tiers {
		price := channelTierPrice(label)
		if price == nil {
			price = groupPrice(label)
		}
		if price == nil {
			continue
		}
		v := *price
		var referencePrice *float64
		if p.BillingMode == BillingModeVideoReference {
			if resolved, err := resolveVideoTaskUnitPrice(p, label, true); err == nil {
				referencePrice = &resolved
			}
		}
		clone.Intervals = append(clone.Intervals, PricingInterval{
			TierLabel:                    label,
			VideoPricePerSecond:          &v,
			VideoReferencePricePerSecond: referencePrice,
			SortOrder:                    i,
		})
	}
	return &clone
}

// lookupOfficialPricing 查询模型的官方参考价（与计费同源：LiteLLM → 内置兜底 → 模型策略），
// 带 memo 避免同名模型重复解析。官方阶梯按无分组、无渠道的口径查阶梯表。
// billingService 为 nil（测试场景）或查不到时返回 nil。
func (s *ModelPlazaService) lookupOfficialPricing(ctx context.Context, modelName string, memo map[string]*PlazaOfficialPricing) *PlazaOfficialPricing {
	if s.billingService == nil {
		return nil
	}
	if cached, ok := memo[modelName]; ok {
		return cached
	}
	var result *PlazaOfficialPricing
	if mp, err := s.billingService.GetModelPricing(modelName); err == nil && mp != nil {
		result = &PlazaOfficialPricing{
			InputPrice:      nonZeroPtr(mp.InputPricePerToken),
			OutputPrice:     nonZeroPtr(mp.OutputPricePerToken),
			CacheWritePrice: nonZeroPtr(mp.CacheCreationPricePerToken),
			CacheReadPrice:  nonZeroPtr(mp.CacheReadPricePerToken),
		}
		// 计费只在支持 5m/1h 分档时使用 1h 价，其余情况 1h 价对用户无意义。
		if mp.SupportsCacheBreakdown {
			result.CacheWrite1hPrice = nonZeroPtr(mp.CacheCreation1hPrice)
		}
		if s.resolver != nil {
			sched, schedErr := s.billingService.ResolveContextPricingSchedule(ctx, s.resolver, ContextPricingScheduleInput{Model: modelName})
			if schedErr == nil && sched != nil && len(sched.Tiers) > 1 {
				result.Intervals = plazaIntervalsFromTiers(sched.Tiers)
			}
		}
		if result.InputPrice == nil && result.OutputPrice == nil && result.CacheWritePrice == nil &&
			result.CacheWrite1hPrice == nil && result.CacheReadPrice == nil && len(result.Intervals) == 0 {
			result = nil
		}
	}
	memo[modelName] = result
	return result
}
