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
