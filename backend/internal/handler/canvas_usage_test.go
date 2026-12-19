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
