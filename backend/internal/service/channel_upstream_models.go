package service

import (
	"context"
	"maps"
	"slices"
	"strings"
)

// GroupUpstreamModels indexes configured upstream IDs by group, platform and public model.
type GroupUpstreamModels map[int64]map[string]map[string][]string

func (s *ChannelService) AdminUpstreamModels(ctx context.Context, accounts []Account) (GroupUpstreamModels, error) {
	cache, err := s.loadCache(ctx)
	if err != nil {
		return nil, err
	}
	return cache.upstreamModels(accounts), nil
}

func (c *channelCache) upstreamModels(accounts []Account) GroupUpstreamModels {
	byGroup := make(map[channelGroupPlatformKey][]*Account)
	for i := range accounts {
		a := &accounts[i]
		for _, gid := range a.GroupIDs {
			key := channelGroupPlatformKey{groupID: gid, platform: a.Platform}
			byGroup[key] = append(byGroup[key], a)
		}
	}
	out := GroupUpstreamModels{}
	for _, ch := range c.byID {
		models := ch.SupportedModels()
		for _, gid := range ch.GroupIDs {
			for _, m := range models {
				if !isPlatformPricingMatch(c.groupPlatform[gid], m.Platform) {
					continue
				}
				input := lookupMappingAcrossPlatforms(c, gid, m.Platform, strings.ToLower(m.Name))
				if input == "" {
					input = m.Name
				}
				ids := map[string]struct{}{}
				for _, account := range byGroup[channelGroupPlatformKey{groupID: gid, platform: m.Platform}] {
					if !account.IsModelSupported(input) {
						continue
					}
					var id string
					if account.IsOpenAI() && (m.Pricing == nil || !isVideoBillingMode(m.Pricing.BillingMode)) {
						id = resolveOpenAIAccountUpstreamModelForRequest(account, input, false)
					} else {
						id = account.GetMappedModel(input)
					}
					if id != "" {
						ids[id] = struct{}{}
					}
				}
				if len(ids) == 0 {
					continue
				}
				if out[gid] == nil {
					out[gid] = map[string]map[string][]string{}
				}
				if out[gid][m.Platform] == nil {
					out[gid][m.Platform] = map[string][]string{}
				}
				out[gid][m.Platform][m.Name] = slices.Sorted(maps.Keys(ids))
			}
		}
	}
	return out
}
