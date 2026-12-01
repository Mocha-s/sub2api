//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// canvasGroupRepo reuses visibilityGroupRepo stub but needs GetByIDLite.
type canvasGroupRepo struct {
	GroupRepository
	group *Group
	err   error
}

func (r *canvasGroupRepo) GetByIDLite(_ context.Context, _ int64) (*Group, error) {
	return r.group, r.err
}

func (r *canvasGroupRepo) ListActive(context.Context) ([]Group, error) { return nil, nil }

func newCanvasSvc(loginID, fallbackID int64, user *User, userErr error, group *Group, groupErr error) *APIKeyService {
	return &APIKeyService{
		cfg:         &config.Config{Canvas: config.CanvasConfig{LoginGroupID: loginID, FallbackGroupID: fallbackID}},
		userRepo:    &visibilityUserRepo{user: user, err: userErr},
		groupRepo:   &canvasGroupRepo{group: group, err: groupErr},
		userSubRepo: &visibilitySubRepo{},
	}
}

func activeUser(id int64) *User  { return &User{ID: id, Status: "active"} }
func activeGroup(id int64) *Group { return &Group{ID: id, Name: "g", Status: "active"} }

func TestResolveCanvasGroup(t *testing.T) {
	t.Run("returns configured login group", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, activeUser(7), nil, activeGroup(10), nil)
		got, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.NoError(t, err)
		require.Equal(t, int64(10), got.GroupID)
		require.Equal(t, CanvasGroupPurposeLogin, got.Purpose)
	})
	t.Run("returns configured fallback group", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, activeUser(7), nil, activeGroup(20), nil)
		got, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeFallback)
		require.NoError(t, err)
		require.Equal(t, int64(20), got.GroupID)
	})
	t.Run("rejects zero user ID", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, nil, nil, nil, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 0, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrCanvasGroupProvisioningUser)
	})
	t.Run("rejects negative user ID", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, nil, nil, nil, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), -1, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrCanvasGroupProvisioningUser)
	})
	t.Run("rejects unknown purpose", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, activeUser(7), nil, activeGroup(10), nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, "admin")
		require.ErrorIs(t, err, ErrCanvasGroupProvisioningPurpose)
	})
	t.Run("login group not configured", func(t *testing.T) {
		svc := newCanvasSvc(0, 20, activeUser(7), nil, nil, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrCanvasGroupNotConfigured)
	})
	t.Run("fallback group not configured", func(t *testing.T) {
		svc := newCanvasSvc(10, 0, activeUser(7), nil, nil, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeFallback)
		require.ErrorIs(t, err, ErrCanvasGroupNotConfigured)
	})
	t.Run("inactive user rejected", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, &User{ID: 7, Status: "banned"}, nil, activeGroup(10), nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrUserNotActive)
	})
	t.Run("group not found propagated", func(t *testing.T) {
		svc := newCanvasSvc(10, 20, activeUser(7), nil, nil, ErrGroupNotFound)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrGroupNotFound)
	})
	t.Run("inactive group rejected", func(t *testing.T) {
		g := activeGroup(10)
		g.Status = "disabled"
		svc := newCanvasSvc(10, 20, activeUser(7), nil, g, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrGroupNotAllowed)
	})
	t.Run("exclusive group without user allowed rejected", func(t *testing.T) {
		g := activeGroup(10)
		g.IsExclusive = true
		// user has no AllowedGroups → CanBindGroup returns false
		svc := newCanvasSvc(10, 20, &User{ID: 7, Status: "active"}, nil, g, nil)
		_, err := svc.ResolveCanvasGroup(context.Background(), 7, CanvasGroupPurposeLogin)
		require.ErrorIs(t, err, ErrGroupNotAllowed)
	})
}
