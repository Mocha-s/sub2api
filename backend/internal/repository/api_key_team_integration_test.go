//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTeamAPIKeyLifecycleUsesSeparateCredentialAndScope(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	actor := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	group := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
	config := &config.Config{}
	settings := NewSettingRepository(client)
	settingService := service.NewSettingService(settings, config)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "true"))
	t.Cleanup(func() { _ = settings.Delete(ctx, service.SettingKeyTeamsEnabled) })
	teamRepo := NewTeamRepository(integrationDB)
	team, _, err := teamRepo.CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: actor.ID, Name: "Team credentials", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2,
	})
	require.NoError(t, err)
	keyRepo := NewAPIKeyRepository(client, integrationDB)
	keys := service.NewAPIKeyService(keyRepo, NewUserRepository(client, integrationDB), NewGroupRepository(client, integrationDB), nil, nil, nil, config)
	keys.SetTeamAuthDependencies(teamRepo, settingService)
	teamKeys := service.NewTeamAPIKeyService(keys, service.NewTeamService(teamRepo, nil, nil, settingService))
	key, err := teamKeys.Create(ctx, team.ID, actor.ID, service.CreateAPIKeyRequest{Name: "workspace", GroupID: &group.ID})
	require.NoError(t, err)
	require.NotEmpty(t, key.Key)
	authenticated, err := keys.GetByKey(ctx, key.Key)
	require.NoError(t, err)
	require.Equal(t, &team.ID, authenticated.TeamID)
	require.Equal(t, actor.ID, authenticated.TeamMember.UserID)

	var stored, digest string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT key,team_key_hash FROM api_keys WHERE id=$1`, key.ID).Scan(&stored, &digest))
	require.NotEqual(t, key.Key, stored)
	for _, secret := range []string{stored, digest} {
		_, err = keys.GetByKey(ctx, secret)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
	page := pagination.PaginationParams{Page: 1, PageSize: 20}
	list, _, err := keys.List(ctx, actor.ID, page, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.Empty(t, list)
	list, _, err = teamKeys.List(ctx, team.ID, actor.ID, page, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Empty(t, list[0].Key)

	rotated, err := teamKeys.Update(ctx, team.ID, key.ID, actor.ID, service.UpdateAPIKeyRequest{}, true)
	require.NoError(t, err)
	require.NotEqual(t, rotated.Key, key.Key)
	_, err = keys.GetByKey(ctx, key.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	_, err = keys.GetByKey(ctx, rotated.Key)
	require.NoError(t, err)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "false"))
	_, err = keys.GetByKey(ctx, rotated.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
}
