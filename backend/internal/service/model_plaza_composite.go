package service

import (
	"context"
	"sort"
	"strconv"
	"time"

	gocache "github.com/patrickmn/go-cache"
)

// 广场缓存路由归属；展示倍率使用本次读取的分组配置。
const plazaCompositeTTL = time.Minute

type plazaCompositeRoute struct {
	targetID int64
	upstream string
}

type plazaCompositeResolution struct {
	routes map[string]plazaCompositeRoute
}

// SetCompositeSupport 注入与网关共用的聚合路由解析器。
func (s *ModelPlazaService) SetCompositeSupport(routes *CompositeRouteResolver) {
	s.compositeRoutes = routes
	s.compositeCache = gocache.New(plazaCompositeTTL, 2*plazaCompositeTTL)
}

// compositePlazaModels 按网关路由展开模型并复用目标组的基础价和档位。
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
			if g.DynamicRateBillingEnabled {
				// The composite source owns independent media pricing at runtime.
				// Preserve that rate in the plaza even when the routed target has a
				// different standard multiplier.
				var sourceRate *float64
				switch plazaRouteEndpoint(m.Pricing) {
				case CompositeRouteEndpointImages:
					if g.ImageRateIndependent {
						sourceRate = &g.ImageRateMultiplier
					}
				case CompositeRouteEndpointVideo:
					if g.VideoRateIndependent {
						sourceRate = &g.VideoRateMultiplier
					}
				}
				if sourceRate != nil {
					m.RateMultiplier = sourceRate
				} else {
					m.RateMultiplier = target.modelRate(m.Pricing)
				}
				m.RateGroupID = route.targetID
				m.RateGroupDefault = target.RateMultiplier
			}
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

func (g *PlazaGroup) modelRate(pricing *ChannelModelPricing) *float64 {
	if rate := g.independentMediaRate(pricing); rate != nil {
		return rate
	}
	return &g.RateMultiplier
}

func (g *PlazaGroup) independentMediaRate(pricing *ChannelModelPricing) *float64 {
	switch plazaRouteEndpoint(pricing) {
	case CompositeRouteEndpointImages:
		if g.ImageRateIndependent {
			return &g.ImageRateMultiplier
		}
	case CompositeRouteEndpointVideo:
		if g.VideoRateIndependent {
			return &g.VideoRateMultiplier
		}
	}
	return nil
}

func (s *ModelPlazaService) compositeResolution(ctx context.Context, g *Group, byGroup map[int64]*PlazaGroup) (*plazaCompositeResolution, error) {
	// A managed upsert also updates the group timestamp, invalidating routes on every replica.
	key := strconv.FormatInt(g.ID, 10) + ":" + strconv.FormatInt(g.UpdatedAt.UnixNano(), 10)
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
	hasActiveTarget := false
	for _, t := range targets {
		if t.DeletedAt != nil || !t.Enabled || t.TargetGroup == nil || !t.TargetGroup.IsActive() || !isConcreteRequestPlatform(t.TargetGroup.Platform) {
			continue
		}
		hasActiveTarget = true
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
	if !hasActiveTarget {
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
