package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	gocache "github.com/patrickmn/go-cache"
)

// plazaCompositeTTL 聚合分组路由解析结果的缓存时长：逐模型解析要查目标分组与账号，
// 广场按页访问时不能每次都跑一遍；路由/账号配置变更最多延迟这么久体现在广场。
const plazaCompositeTTL = time.Minute

// plazaAccountLister 广场只需要列出目标分组的候选账号来判定托管倍率。
type plazaAccountLister interface {
	ListModelAvailabilityCandidates(ctx context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]Account, error)
}

// rate 是该模型的固定实付倍率（nil 表示回落到聚合分组/用户专属倍率）。
type plazaCompositeRoute struct {
	targetID int64
	upstream string
	rate     *float64
}

// plazaCompositeResolution 一个聚合分组的展示路由：公开模型 → 命中的目标分组。
type plazaCompositeResolution struct {
	routes map[string]plazaCompositeRoute
}

// SetCompositeSupport 注入聚合分组展开所需的路由解析器与账号仓储；未注入时
// 聚合分组仍只展示直挂渠道的模型（旧行为）。
func (s *ModelPlazaService) SetCompositeSupport(routes *CompositeRouteResolver, accounts plazaAccountLister) {
	s.compositeRoutes = routes
	s.compositeAccounts = accounts
	s.compositeCache = gocache.New(plazaCompositeTTL, 2*plazaCompositeTTL)
}

// compositePlazaModels 按网关同一套路由规则把聚合分组的模型展开到目标分组：
// 价格取命中目标分组的展示价（计费时有效 Key 切到目标分组，渠道价随之取自目标分组），
// 倍率见 plazaManagedTargetRate。ok=false 表示不适用或解析失败，调用方沿用直挂渠道的模型。
func (s *ModelPlazaService) compositePlazaModels(ctx context.Context, g *Group, byGroup map[int64]*PlazaGroup) ([]PlazaModel, bool) {
	if s.compositeRoutes == nil || g == nil || g.Platform != PlatformComposite {
		return nil, false
	}
	res, err := s.compositeResolution(ctx, g, byGroup)
	if err != nil || res == nil {
		return nil, false
	}
	models := make([]PlazaModel, 0, len(res.routes))
	for name, route := range res.routes {
		target := byGroup[route.targetID]
		if target == nil {
			continue
		}
		for _, m := range target.Models {
			if m.Name != route.upstream {
				continue
			}
			m.Name = name
			m.RateMultiplier = route.rate
			models = append(models, m)
			break
		}
	}
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].Name != models[j].Name {
			return models[i].Name < models[j].Name
		}
		return models[i].Platform < models[j].Platform
	})
	return models, true
}

func (s *ModelPlazaService) compositeResolution(ctx context.Context, g *Group, byGroup map[int64]*PlazaGroup) (*plazaCompositeResolution, error) {
	key := fmt.Sprintf("%d:%t", g.ID, g.DynamicRateBillingEnabled)
	if s.compositeCache != nil {
		if cached, ok := s.compositeCache.Get(key); ok {
			res, _ := cached.(*plazaCompositeResolution)
			return res, nil
		}
	}
	targets, err := s.compositeRoutes.ListCompositeTargets(ctx, g.ID)
	if err != nil {
		return nil, err
	}
	// 候选模型 = 各可用目标分组的广场模型；端点按计费模式取，与生图/生视频请求的目标选择一致。
	candidates := map[string]string{}
	targetPlatforms := map[int64]string{}
	for _, t := range targets {
		if t.DeletedAt != nil || !t.Enabled || t.TargetGroup == nil || !t.TargetGroup.IsActive() || !isConcreteRequestPlatform(t.TargetGroup.Platform) {
			continue
		}
		targetPlatforms[t.TargetGroupID] = t.TargetGroup.Platform
		pg := byGroup[t.TargetGroupID]
		if pg == nil {
			continue
		}
		for _, m := range pg.Models {
			if _, seen := candidates[m.Name]; !seen {
				candidates[m.Name] = plazaRouteEndpoint(m.Pricing)
			}
		}
	}
	if len(targetPlatforms) == 0 {
		return nil, nil // 没配目标分组：沿用直挂渠道口径。
	}
	res := &plazaCompositeResolution{routes: map[string]plazaCompositeRoute{}}
	for name, endpoint := range candidates {
		d, err := s.compositeRoutes.Resolve(ctx, g.ID, name, endpoint)
		if err != nil {
			return nil, err
		}
		if !d.Matched || d.TargetGroupID == nil {
			continue // 网关同样不会把它路由到目标分组（歧义/无匹配）。
		}
		upstream := d.UpstreamModel
		if upstream == "" {
			upstream = name
		}
		res.routes[name] = plazaCompositeRoute{targetID: *d.TargetGroupID, upstream: upstream}
	}
	if g.DynamicRateBillingEnabled && s.compositeAccounts != nil {
		byTarget := map[int64][]Account{}
		for name, route := range res.routes {
			targetID := route.targetID
			accounts, listed := byTarget[targetID]
			if !listed {
				var err error
				accounts, err = s.compositeAccounts.ListModelAvailabilityCandidates(ctx, &targetID, []string{targetPlatforms[targetID]}, false)
				if err != nil {
					return nil, err
				}
				byTarget[targetID] = accounts
			}
			// 只看能服务该模型的账号：同一目标分组里各账号倍率可以不同，
			// 但调度只会把这个模型派给映射认领它的账号。
			serving := make([]Account, 0, len(accounts))
			for i := range accounts {
				if accounts[i].IsModelSupported(route.upstream) {
					serving = append(serving, accounts[i])
				}
			}
			route.rate = plazaManagedTargetRate(serving)
			res.routes[name] = route
		}
	}
	if s.compositeCache != nil {
		s.compositeCache.SetDefault(key, res)
	}
	return res, nil
}

// plazaRouteEndpoint 图片/视频模型按对应端点解析，其余按通用端点。
func plazaRouteEndpoint(p *ChannelModelPricing) string {
	if p == nil {
		return ""
	}
	switch {
	case p.BillingMode == BillingModeImage:
		return CompositeRouteEndpointImages
	case isVideoBillingMode(p.BillingMode):
		return CompositeRouteEndpointVideo
	}
	return ""
}

// plazaManagedTargetRate 聚合分组开启动态倍率时，命中 API 定价同步托管账号的请求按
// 账号倍率×加价系数计费（effectiveRequestRateMultiplier），否则按聚合分组倍率。
// 广场无法预知选中哪个账号：仅当服务该模型的候选账号全部托管且倍率一致时给出该倍率，
// 否则返回 nil 让展示回落到聚合分组倍率。
func plazaManagedTargetRate(accounts []Account) *float64 {
	var rate *float64
	for i := range accounts {
		a := &accounts[i]
		if !a.UsesManagedBillingRate() {
			return nil
		}
		// 倍率×加价系数有浮点噪声（0.151×3 = 0.45299999999999996），展示前取 6 位。
		r := math.Round(effectiveRequestRateMultiplier(a, 0)*1e6) / 1e6
		if rate != nil && *rate != r {
			return nil
		}
		rate = &r
	}
	return rate
}
