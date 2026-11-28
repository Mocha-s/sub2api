package service

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// GroupUpstreamModels indexes configured upstream IDs by group, platform and public model.
type GroupUpstreamModels map[int64]map[string]map[string][]string

// upstreamModelRef 是广场模型在某个账号上的落点：账号上游主域名 + 上游模型名 + 计费模式。
type upstreamModelRef struct {
	Host  string
	Model string
	Mode  BillingMode
}

func (s *ChannelService) AdminUpstreamModels(ctx context.Context, accounts []Account) (GroupUpstreamModels, error) {
	cache, err := s.loadCache(ctx)
	if err != nil {
		return nil, err
	}
	return cache.upstreamModels(accounts), nil
}

// upstreamStatusHost 仅用于关联快照，不改变账号转发或状态抓取的目的地址。
func upstreamStatusHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "newapi.megabyai.cc" {
		return "megaviews.top"
	}
	if registrable, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return registrable
	}
	return host
}

// groups 非 nil 表示广场视图，按活跃分组的实收定价解析媒体模型；管理员目录保留配置原貌。
func (c *channelCache) upstreamRefs(accounts []Account, groups map[int64]*Group, pricing *PricingService) map[int64]map[string]map[string][]upstreamModelRef {
	byGroup := make(map[channelGroupPlatformKey][]*Account)
	for i := range accounts {
		a := &accounts[i]
		for _, gid := range a.GroupIDs {
			key := channelGroupPlatformKey{groupID: gid, platform: a.Platform}
			byGroup[key] = append(byGroup[key], a)
		}
	}
	out := map[int64]map[string]map[string][]upstreamModelRef{}
	for _, ch := range c.byID {
		if groups != nil && !ch.IsActive() {
			continue
		}
		models := ch.SupportedModels()
		fillGlobalPricingFallback(pricing, models)
		for _, gid := range ch.GroupIDs {
			if groups != nil && groups[gid] == nil {
				continue
			}
			for _, m := range models {
				if !isPlatformPricingMatch(c.groupPlatform[gid], m.Platform) {
					continue
				}
				input := lookupMappingAcrossPlatforms(c, gid, m.Platform, strings.ToLower(m.Name))
				if input == "" {
					input = m.Name
				}
				if override := matchGroupModelPricing(groups[gid], m.Name); override != nil {
					m.Pricing = override
				}
				mode := BillingModeToken
				if m.Pricing != nil && m.Pricing.BillingMode != "" {
					mode = m.Pricing.BillingMode
				}
				refs := map[upstreamModelRef]struct{}{}
				for _, account := range byGroup[channelGroupPlatformKey{groupID: gid, platform: m.Platform}] {
					if !account.IsModelSupported(input) {
						continue
					}
					var id string
					if groups != nil && mode == BillingModeImage && (account.IsOpenAI() || account.Platform == PlatformGemini) {
						_, id = resolveOpenAIImageModels(openAIImagesOutboundAccount(account), input)
					} else if groups != nil && mode == BillingModePerRequest {
						id = account.GetMappedModel(input)
					} else if account.IsOpenAI() && !isVideoBillingMode(mode) {
						id = resolveOpenAIAccountUpstreamModelForRequest(account, input, false)
					} else {
						id = account.GetMappedModel(input)
					}
					if id != "" {
						refs[upstreamModelRef{Host: upstreamStatusHost(account.GetCredential("base_url")), Model: id, Mode: mode}] = struct{}{}
					}
				}
				if len(refs) == 0 {
					continue
				}
				if out[gid] == nil {
					out[gid] = map[string]map[string][]upstreamModelRef{}
				}
				if out[gid][m.Platform] == nil {
					out[gid][m.Platform] = map[string][]upstreamModelRef{}
				}
				out[gid][m.Platform][m.Name] = slices.Collect(maps.Keys(refs))
			}
		}
	}
	return out
}

func (c *channelCache) upstreamModels(accounts []Account) GroupUpstreamModels {
	out := GroupUpstreamModels{}
	for gid, byPlatform := range c.upstreamRefs(accounts, nil, nil) {
		out[gid] = map[string]map[string][]string{}
		for platform, byModel := range byPlatform {
			out[gid][platform] = map[string][]string{}
			for model, refs := range byModel {
				ids := map[string]struct{}{}
				for _, ref := range refs {
					ids[ref.Model] = struct{}{}
				}
				out[gid][platform][model] = slices.Sorted(maps.Keys(ids))
			}
		}
	}
	return out
}
