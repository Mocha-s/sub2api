//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelUpstreamModels(t *testing.T) {
	const public = "agmg-seedance-2.0-mini-agy"
	const intermediate = "internal-seedance"
	ch := Channel{ID: 1, GroupIDs: []int64{1, 2}, ModelMapping: map[string]map[string]string{
		PlatformOpenAI: {public: intermediate},
	}, ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"pricing-only"}, BillingMode: BillingModeVideo}}}
	cache := populateChannelCache([]Channel{ch}, map[int64]string{1: PlatformOpenAI, 2: PlatformOpenAI})
	account := func(gid int64, platform, pattern, id string) Account {
		return Account{Platform: platform, Type: AccountTypeAPIKey, GroupIDs: []int64{gid},
			Credentials: map[string]any{"model_mapping": map[string]any{pattern: id}}}
	}
	got := cache.upstreamModels([]Account{
		account(1, PlatformOpenAI, intermediate, "T1-seedance-2.0-mini"),
		account(1, PlatformOpenAI, "internal-*", "T1-seedance-2.0-mini"),
		account(1, PlatformOpenAI, intermediate, "T2"),
		account(2, PlatformOpenAI, intermediate, "different-group"),
		account(1, PlatformGemini, intermediate, "different-platform"),
		account(1, PlatformOpenAI, public, "wrong-order"),
		account(1, PlatformOpenAI, "pricing-only", "upstream-video"),
	})
	require.Equal(t, []string{"T1-seedance-2.0-mini", "T2"}, got[1][PlatformOpenAI][public])
	require.Equal(t, []string{"different-group"}, got[2][PlatformOpenAI][public])
	require.Equal(t, []string{"upstream-video"}, got[1][PlatformOpenAI]["pricing-only"])
}

func TestChannelUpstreamRefs(t *testing.T) {
	ch := Channel{ID: 1, GroupIDs: []int64{1}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{"vid"}, BillingMode: BillingModeVideo},
	}}
	cache := populateChannelCache([]Channel{ch}, map[int64]string{1: PlatformOpenAI})
	acct := func(base, id string) Account {
		return Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, GroupIDs: []int64{1},
			Credentials: map[string]any{"base_url": base, "model_mapping": map[string]any{"vid": id}}}
	}
	refs := cache.upstreamRefs([]Account{
		acct("https://www.aicost.me/v1", "seedance2.0-900-3"),
		acct("https://newapi.megaviews.top", "T5-seedance-2.5"),
		acct("https://www.aicost.me", "seedance2.0-900-3"),
	}, nil, nil)[1][PlatformOpenAI]["vid"]
	require.ElementsMatch(t, []upstreamModelRef{
		{Host: "aicost.me", Model: "seedance2.0-900-3", Mode: BillingModeVideo},
		{Host: "megaviews.top", Model: "T5-seedance-2.5", Mode: BillingModeVideo},
	}, refs, "同主域名同模型去重")
	require.Equal(t, "", upstreamStatusHost("not a url"))
	require.Equal(t, "cangyuansuanli.cn", upstreamStatusHost("https://AI.cangyuansuanli.cn/v1"))
}
