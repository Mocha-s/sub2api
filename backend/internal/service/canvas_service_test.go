package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestCanvasProvisioningValidation(t *testing.T) {
	svc := NewCanvasService(nil, nil)
	for _, invalid := range []string{"", "studio/card", "studio:bad key", "中文", strings.Repeat("a", 129)} {
		_, err := svc.UpsertGroup(t.Context(), CanvasGroupInput{ExternalKey: invalid, Name: "Studio", TargetGroupID: 1})
		require.ErrorIs(t, err, ErrCanvasInvalidInput)
	}
	for _, invalid := range []string{"", "   ", strings.Repeat("名", 101)} {
		_, err := svc.UpsertGroup(t.Context(), CanvasGroupInput{ExternalKey: "studio:default:card", Name: invalid, TargetGroupID: 1})
		require.ErrorIs(t, err, ErrCanvasInvalidInput)
	}
	require.True(t, validCanvasName(strings.Repeat("名", 100)))
	_, err := svc.UpsertGroup(t.Context(), CanvasGroupInput{ExternalKey: "studio:abc-_.", Name: "Name"})
	require.ErrorIs(t, err, ErrCanvasInvalidTarget)
	in := CanvasKeyInput{UserID: 10, GroupID: 20, Name: "Studio"}
	for _, invalid := range []string{"", "sk-short", "sk-" + strings.Repeat("g", 64), "sk-team-pay." + strings.Repeat("a", 64) + "-t"} {
		in.CustomKey = invalid
		_, err = svc.EnsureKey(t.Context(), in, false)
		require.ErrorIs(t, err, ErrCanvasInvalidInput)
	}
	in.CustomKey = ""
	_, err = svc.EnsureKey(t.Context(), in, true)
	require.ErrorIs(t, err, ErrCanvasInvalidInput)
	in.TeamID = 1
	in.CustomKey = "sk-" + strings.Repeat("a", 64)
	for _, team := range []bool{true, false} {
		_, err = svc.EnsureKey(t.Context(), in, team)
		require.ErrorIs(t, err, ErrCanvasInvalidInput)
	}
}

type canvasStatusRepo struct {
	APIKeyRepository
	key *APIKey
}

func (r canvasStatusRepo) GetByID(context.Context, int64) (*APIKey, error) { return r.key, nil }

func TestCanvasKeyStatusUsesLiveEligibility(t *testing.T) {
	cfg := &config.Config{Canvas: config.CanvasConfig{LoginGroupID: 10, FallbackGroupID: 11}}
	g := &Group{ID: 20, Status: "inactive"}
	k := &APIKey{Source: APIKeySourceCanvas, ID: 1, Group: g, GroupID: &g.ID, UserID: 42, User: &User{Status: "disabled"}}
	svc := NewCanvasService(nil, &APIKeyService{apiKeyRepo: canvasStatusRepo{key: k}, cfg: cfg})
	for _, tc := range []struct {
		id      int64
		hidden  bool
		managed string
		want    bool
	}{
		{10, false, "", true}, {11, false, "", true}, {20, true, "", true}, {20, false, "canvas", true}, {20, false, "", false},
	} {
		g.ID, g.HiddenFromUsers, g.ManagedBy = tc.id, tc.hidden, tc.managed
		out, err := svc.KeyStatus(t.Context(), 1, 42, 0)
		require.NoError(t, err)
		require.False(t, *out.UserActive)
		require.Equal(t, "inactive", out.GroupStatus)
		require.Equal(t, tc.want, out.GroupEligible)
	}
	k.Group = nil
	out, err := svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.False(t, out.GroupEligible)
	require.Equal(t, "deleted", out.GroupStatus)
	k.Source = APIKeySourceUser
	_, err = svc.KeyStatus(t.Context(), 1, 42, 0)
	require.ErrorIs(t, err, ErrAPIKeyNotFound)
}

func TestCanvasKeyStatusEnforcesCanBindGroupForLegacyGroups(t *testing.T) {
	cfg := &config.Config{Canvas: config.CanvasConfig{LoginGroupID: 10, FallbackGroupID: 11}}
	g := &Group{ID: 10, Status: StatusActive, SubscriptionType: SubscriptionTypeStandard, IsExclusive: true}
	u := &User{ID: 42, Status: StatusActive}
	k := &APIKey{Source: APIKeySourceCanvas, ID: 1, Group: g, GroupID: &g.ID, UserID: 42, User: u}
	svc := NewCanvasService(nil, &APIKeyService{apiKeyRepo: canvasStatusRepo{key: k}, cfg: cfg})

	// Legacy exclusive LoginGroupID without user allowlist -> ineligible.
	out, err := svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.False(t, out.GroupEligible)

	// Grant user allowlist -> eligible.
	u.AllowedGroups = []int64{10}
	out, err = svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.True(t, out.GroupEligible)

	// Legacy public FallbackGroupID with RestrictPublicGroups=true -> ineligible unless in AllowedGroups.
	g.ID, g.IsExclusive = 11, false
	u.RestrictPublicGroups = true
	u.AllowedGroups = nil
	out, err = svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.False(t, out.GroupEligible)

	u.AllowedGroups = []int64{11}
	out, err = svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.True(t, out.GroupEligible)

	// Canvas-managed hidden group is exempt from CanBindGroup even when exclusive & restricted.
	g.ID, g.IsExclusive, g.HiddenFromUsers, g.ManagedBy = 20, true, true, GroupManagedByCanvas
	u.AllowedGroups = nil
	out, err = svc.KeyStatus(t.Context(), 1, 42, 0)
	require.NoError(t, err)
	require.True(t, out.GroupEligible)
}
