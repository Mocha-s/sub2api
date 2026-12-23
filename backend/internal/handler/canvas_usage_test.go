package handler

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCanvasUsageRedaction(t *testing.T) {
	g := &service.Group{ID: 8765, Name: "private pool", HiddenFromUsers: true, ManagedBy: "canvas", ExternalKey: new("studio:private")}
	key := &service.APIKey{ID: 7654, Key: "sk-secret", Name: "managed credentials", Source: "canvas", GroupID: &g.ID, Group: g}
	log := &service.UsageLog{GroupID: &g.ID, Group: g, APIKeyID: key.ID, APIKey: key, ActualCost: 3.25, TotalCost: 4.75}
	for _, item := range []any{dto.UsageLogFromService(log).Localized("en"), teamUsageLogFromService(log, 42, "en")} {
		raw, err := json.Marshal(item)
		require.NoError(t, err)
		for _, private := range []string{"8765", "7654", g.Name, *g.ExternalKey, key.Key, key.Name} {
			require.NotContains(t, string(raw), private)
		}
		require.Contains(t, string(raw), "Studio")
		require.Contains(t, string(raw), "3.25")
		require.Contains(t, string(raw), "4.75")
	}
	stats := userGroupStatsFromUsageStats([]usagestats.GroupStat{{GroupID: g.ID, GroupName: g.Name, HiddenFromUsers: true, ActualCost: 3.25, Requests: 3}})
	require.Equal(t, "Studio", stats[0].GroupName)
	require.Zero(t, stats[0].GroupID)
	require.Equal(t, 3.25, stats[0].ActualCost)
	require.EqualValues(t, 3, stats[0].Requests)
	admin := dto.UsageLogFromServiceAdmin(log)
	require.Equal(t, g.Name, admin.Group.Name)
	require.Equal(t, key.Source, admin.APIKey.Source)
	require.Equal(t, g.ExternalKey, dto.GroupFromServiceAdmin(g).ExternalKey)
	e := service.ToUserErrorRequest(&service.OpsErrorLog{HiddenGroup: true, GroupName: g.Name, APIKeySource: "canvas", APIKeyName: key.Name})
	require.Equal(t, "Studio", e.GroupName)
	require.Empty(t, e.KeyName)
}

func TestCanvasUsageRedactionByAPIKeySourceOnNonHiddenGroup(t *testing.T) {
	target := &service.Group{ID: 4321, Name: "internal-concrete-pool", HiddenFromUsers: false}
	key := &service.APIKey{ID: 7654, Key: "sk-secret", Name: "managed credentials", Source: service.APIKeySourceCanvas, GroupID: &target.ID, Group: target}
	log := &service.UsageLog{GroupID: &target.ID, Group: target, APIKeyID: key.ID, APIKey: key, ActualCost: 2.5, TotalCost: 10.0}

	for _, item := range []any{dto.UsageLogFromService(log).Localized("en"), teamUsageLogFromService(log, 42, "en")} {
		raw, err := json.Marshal(item)
		require.NoError(t, err)
		for _, private := range []string{"4321", "7654", target.Name, key.Key, key.Name} {
			require.NotContains(t, string(raw), private)
		}
		require.Contains(t, string(raw), "Studio")
	}

	e := service.ToUserErrorRequest(&service.OpsErrorLog{
		HiddenGroup:  false,
		GroupName:    target.Name,
		APIKeySource: service.APIKeySourceCanvas,
		APIKeyName:   key.Name,
	})
	require.Equal(t, "Studio", e.GroupName)
	require.Empty(t, e.KeyName)
}

func TestUserGroupStatsMergesHiddenAndCanvasRowsAndSorts(t *testing.T) {
	stats := userGroupStatsFromUsageStats([]usagestats.GroupStat{
		{GroupID: 1, GroupName: "alpha", HiddenFromUsers: false, Requests: 10, TotalTokens: 500, Cost: 5.0, ActualCost: 4.0},
		{GroupID: 91, GroupName: "hidden-a", HiddenFromUsers: true, Requests: 2, TotalTokens: 350, Cost: 1.5, ActualCost: 0.75},
		{GroupID: 2, GroupName: "beta", HiddenFromUsers: false, Requests: 4, TotalTokens: 300, Cost: 3.0, ActualCost: 2.5},
		{GroupID: 92, GroupName: "hidden-b", HiddenFromUsers: true, Requests: 3, TotalTokens: 150, Cost: 2.5, ActualCost: 1.25},
	})
	require.Len(t, stats, 3)
	// Tie at 500 tokens: "alpha" appeared first so SliceStable preserves alpha before merged Studio.
	require.Equal(t, int64(1), stats[0].GroupID)
	require.Equal(t, "alpha", stats[0].GroupName)
	require.Equal(t, int64(0), stats[1].GroupID)
	require.Equal(t, "Studio", stats[1].GroupName)
	require.EqualValues(t, 5, stats[1].Requests)
	require.EqualValues(t, 500, stats[1].TotalTokens)
	require.InDelta(t, 4.0, stats[1].Cost, 1e-12)
	require.InDelta(t, 2.0, stats[1].ActualCost, 1e-12)
	require.Equal(t, int64(2), stats[2].GroupID)
	require.Equal(t, "beta", stats[2].GroupName)
}
