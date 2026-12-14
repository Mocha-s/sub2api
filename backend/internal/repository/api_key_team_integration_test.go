//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestGeneratedPersonalKeyWithTeamPrefix(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	actor := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	cfg := &config.Config{}
	group := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString()})
	rates := NewUserGroupRateRepository(integrationDB)
	rpm := 17
	require.NoError(t, rates.SyncGroupRPMOverrides(ctx, group.ID, []service.GroupRPMOverrideInput{{UserID: actor.ID, RPMOverride: &rpm}}))
	settings := NewSettingRepository(client)
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, integrationDB), NewUserRepository(client, integrationDB), NewGroupRepository(client, integrationDB), nil, rates, nil, cfg)
	keys.SetTeamAuthDependencies(NewTeamRepository(integrationDB), service.NewSettingService(settings, cfg))
	t.Cleanup(func() { _ = settings.Delete(ctx, service.SettingKeyTeamsEnabled) })
	for _, prefix := range []string{"sk-team.", "sk-team.legacy-", "sk-team-pay."} {
		cfg.Default.APIKeyPrefix = prefix
		issued, err := keys.Create(ctx, actor.ID, service.CreateAPIKeyRequest{Name: "personal", GroupID: &group.ID, IPWhitelist: []string{"192.0.2.1"}})
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(issued.Key, prefix))
		cfg.Default.APIKeyPrefix = "sk-"
		for _, enabled := range []string{"false", "true"} {
			t.Run(prefix+"/teams="+enabled, func(t *testing.T) {
				require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, enabled))
				got, user, err := keys.ValidateKey(ctx, issued.Key)
				require.NoError(t, err)
				require.Equal(t, issued.ID, got.ID)
				require.Equal(t, actor.ID, user.ID)
				require.Nil(t, got.TeamID)
				require.Empty(t, got.TeamKeyHash)
				require.Equal(t, issued.Key, got.Key)
				require.NotEmpty(t, got.CompiledIPWhitelist)
				require.Equal(t, &rpm, got.User.UserGroupRPMOverride)
			})
		}
		require.NoError(t, keys.Delete(ctx, issued.ID, actor.ID))
		_, err = keys.GetByKey(ctx, issued.Key)
		require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	}
}

func TestTeamAPIKeyLifecycleUsesSeparateCredentialAndScope(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	actor := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	group := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
	config := &config.Config{}
	config.APIKeyAuth.L2TTLSeconds = 60
	settings := NewSettingRepository(client)
	settingService := service.NewSettingService(settings, config)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "true"))
	t.Cleanup(func() { _ = settings.Delete(ctx, service.SettingKeyTeamsEnabled) })
	teamRepo := NewTeamRepository(integrationDB)
	team, _, err := teamRepo.CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: actor.ID, Name: "Team credentials", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2, TeamPaymentEnabled: true,
	})
	require.NoError(t, err)
	keyRepo := NewAPIKeyRepository(client, integrationDB)
	keys := service.NewAPIKeyService(keyRepo, NewUserRepository(client, integrationDB), NewGroupRepository(client, integrationDB), nil, nil, NewAPIKeyCache(testRedis(t)), config)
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
	require.Equal(t, digest, authenticated.TeamKeyHash)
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

	// 还原升级前签发的团队摘要，并构造同串个人行验证优先级。
	const legacy = "sk-team.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	legacyDigest := sha256.Sum256([]byte("sub2api:team-api-key:v1\x00" + legacy))
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET team_key_hash=$1 WHERE id=$2`, hex.EncodeToString(legacyDigest[:]), key.ID)
	require.NoError(t, err)
	personal := &service.APIKey{UserID: actor.ID, Key: legacy, Name: "legacy personal", Status: service.StatusActive}
	require.NoError(t, keyRepo.Create(ctx, personal))
	authenticated, err = keys.GetByKey(ctx, legacy)
	require.NoError(t, err)
	require.Equal(t, &team.ID, authenticated.TeamID)
	// 模型广场经 ValidateKey 识别团队 Key：返回团队作用域与成员身份。
	validated, member, err := keys.ValidateKey(ctx, legacy)
	require.NoError(t, err)
	require.Equal(t, &team.ID, validated.TeamID)
	require.Equal(t, actor.ID, member.ID)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "false"))
	_, err = keys.GetByKey(ctx, legacy)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "true"))
	// 批量撤权的软删除保留摘要，同串个人行仍不得接管凭据。
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET deleted_at=now() WHERE id=$1`, key.ID)
	require.NoError(t, err)
	_, err = keys.GetByKey(ctx, legacy)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	_, err = integrationDB.ExecContext(ctx, `UPDATE api_keys SET deleted_at=NULL WHERE id=$1`, key.ID)
	require.NoError(t, err)
	require.NoError(t, keys.Delete(ctx, personal.ID, actor.ID))

	rotated, err := teamKeys.Update(ctx, team.ID, key.ID, actor.ID, service.UpdateAPIKeyRequest{}, true)
	require.NoError(t, err)
	require.NotEqual(t, rotated.Key, key.Key)
	_, err = keys.GetByKey(ctx, legacy)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	_, err = keys.GetByKey(ctx, key.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	_, err = keys.GetByKey(ctx, rotated.Key)
	require.NoError(t, err)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "false"))
	_, err = keys.GetByKey(ctx, rotated.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
}

func TestCreateTeamKeyUsesCurrentMembershipRole(t *testing.T) {
	ctx := context.Background()
	owner := mustCreateUser(t, integrationEntClient, &service.User{Email: uuid.NewString() + "@example.test"})
	member := mustCreateUser(t, integrationEntClient, &service.User{Email: uuid.NewString() + "@example.test"})
	group := mustCreateGroup(t, integrationEntClient, &service.Group{Name: uuid.NewString()})
	teamRepo := NewTeamRepository(integrationDB)
	team, _, err := teamRepo.CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: owner.ID, Name: uuid.NewString(), MaxMembers: 3, MaxAPIKeys: 2, MaxOwnedTeams: 2,
	})
	require.NoError(t, err)

	expires := time.Now().Add(time.Hour)
	adminToken := uuid.NewString()
	_, err = teamRepo.CreateInvitationAtomic(ctx, service.TeamCreateInvitationInput{
		TeamID: team.ID, InviterUserID: owner.ID, InviteType: service.TeamInviteTypeLink,
		Role: service.TeamRoleAdmin, TokenHash: adminToken, TokenPrefix: "admin", MaxUses: 1, ExpiresAt: &expires,
	})
	require.NoError(t, err)
	_, err = teamRepo.AcceptInvitationByTokenHashAtomic(ctx, adminToken, member.ID)
	require.NoError(t, err)
	require.NoError(t, teamRepo.RemoveMemberAtomic(ctx, team.ID, owner.ID, member.ID, nil))

	memberToken := uuid.NewString()
	_, err = teamRepo.CreateInvitationAtomic(ctx, service.TeamCreateInvitationInput{
		TeamID: team.ID, InviterUserID: owner.ID, InviteType: service.TeamInviteTypeLink,
		Role: service.TeamRoleMember, TokenHash: memberToken, TokenPrefix: "member", MaxUses: 1, ExpiresAt: &expires,
	})
	require.NoError(t, err)
	_, err = teamRepo.AcceptInvitationByTokenHashAtomic(ctx, memberToken, member.ID)
	require.NoError(t, err)
	allowMemberKeyCreation := false
	_, _, err = teamRepo.UpdateTeamAtomic(ctx, team.ID, owner.ID, service.TeamUpdateInput{AllowMemberKeyCreation: &allowMemberKeyCreation})
	require.NoError(t, err)

	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT id FROM teams WHERE id=$1 AND allow_member_key_creation=false`, team.ID).Scan(new(int64)))
	keyRepo := NewAPIKeyRepository(integrationEntClient, integrationDB)
	teamKeyRepo, ok := keyRepo.(service.TeamAPIKeyRepository)
	require.True(t, ok)
	teamID := team.ID
	groupID := group.ID
	err = teamKeyRepo.CreateTeamKey(ctx, &service.APIKey{
		UserID: member.ID, TeamID: &teamID, GroupID: &groupID, Status: service.StatusActive,
		TeamKeyHash: strings.Repeat("a", 64), TeamKeyPrefix: "sk-team.aaaaaaaa",
	})
	require.ErrorIs(t, err, service.ErrTeamForbidden)
}
