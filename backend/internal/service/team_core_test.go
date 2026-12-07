//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type teamCoreSettingRepo struct {
	SettingRepository
	value string
}

func (r teamCoreSettingRepo) GetValue(context.Context, string) (string, error) { return r.value, nil }

type teamCoreRepo struct{ TeamRepository }

func (teamCoreRepo) GetTeamByID(context.Context, int64) (*Team, error) {
	return &Team{ID: 1, OwnerUserID: 2}, nil
}

func (teamCoreRepo) ListTeamAPIKeyIDs(context.Context, int64) ([]int64, error) {
	return []int64{7}, nil
}

type teamCoreConcurrency struct {
	ConcurrencyCache
	APIKeyConcurrencyCache
	counts map[int64]int
	err    error
}

func (c teamCoreConcurrency) GetAPIKeyConcurrencyBatch(context.Context, []int64) (map[int64]int, error) {
	return c.counts, c.err
}

func TestTeamCoreOwnerCheckPrecedesActivityDiagnostics(t *testing.T) {
	settings := NewSettingService(teamCoreSettingRepo{value: "true"}, &config.Config{})
	s := NewTeamService(teamCoreRepo{}, nil, nil, settings)
	s.SetConcurrencyCache(teamCoreConcurrency{counts: map[int64]int{7: 1}})
	_, err := s.DissolveTeam(context.Background(), 1, 5)
	require.ErrorIs(t, err, ErrTeamForbidden)
	_, err = s.DissolveTeam(context.Background(), 1, 2)
	require.ErrorIs(t, err, ErrTeamInflightRequestsActive)
	s.SetConcurrencyCache(teamCoreConcurrency{err: errors.New("redis down")})
	_, err = s.DissolveTeam(context.Background(), 1, 2)
	require.ErrorIs(t, err, ErrServiceUnavailable)
}

func TestTeamCoreFeatureGateFailsClosed(t *testing.T) {
	ctx := context.Background()
	s := NewTeamService(teamCoreRepo{}, nil, nil, nil)
	_, err := s.GetTeamDetail(ctx, 1, 2)
	require.ErrorIs(t, err, ErrTeamsDisabled)
	s.settingService = NewSettingService(teamCoreSettingRepo{}, &config.Config{})
	_, err = s.GetTeamDetail(ctx, 1, 2)
	require.ErrorIs(t, err, ErrTeamsDisabled)
}
