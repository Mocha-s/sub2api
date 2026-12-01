//go:build integration

package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestCanvasEnsureResolvesExistingGroupsWithoutWrites(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	login := mustCreateGroup(t, client, &service.Group{Name: t.Name() + "-login"})
	fallback := mustCreateGroup(t, client, &service.Group{Name: t.Name() + "-fallback", IsExclusive: true})
	legacy := mustCreateGroup(t, client, &service.Group{Name: t.Name() + "-legacy", IsExclusive: true})
	user := mustCreateUser(t, client, &service.User{AllowedGroups: []int64{legacy.ID, fallback.ID, login.ID}})
	other := mustCreateUser(t, client, &service.User{})

	// 旧映射行——新实现不应读取它
	_, err := integrationDB.Exec(
		`INSERT INTO canvas_group_provisionings (user_id,purpose,group_id) VALUES ($1,'canvas-login',$2)`,
		user.ID, legacy.ID,
	)
	require.NoError(t, err)

	counts := func() [4]int {
		t.Helper()
		var n [4]int
		require.NoError(t, integrationDB.QueryRow(
			`SELECT (SELECT count(*) FROM groups),(SELECT count(*) FROM user_allowed_groups),(SELECT count(*) FROM canvas_group_provisionings),(SELECT count(*) FROM api_keys)`,
		).Scan(&n[0], &n[1], &n[2], &n[3]))
		return n
	}
	before := counts()

	cfg := &config.Config{Canvas: config.CanvasConfig{LoginGroupID: login.ID, FallbackGroupID: fallback.ID}}
	svc := service.NewAPIKeyService(
		NewAPIKeyRepository(client, integrationDB),
		NewUserRepository(client, integrationDB),
		NewGroupRepository(client, integrationDB),
		NewUserSubscriptionRepository(client),
		nil, nil, cfg,
	)
	resolve := func(uid int64, purpose string) (*service.CanvasGroupProvisioningResult, error) {
		return svc.ResolveCanvasGroup(ctx, uid, purpose)
	}

	// 应返回配置组而非旧映射行的 legacy 组
	for _, want := range []struct {
		purpose string
		group   *service.Group
	}{
		{"canvas-login", login},
		{"canvas-fallback", fallback},
		{"canvas-login", login},
	} {
		got, err := resolve(user.ID, want.purpose)
		require.NoError(t, err)
		require.Equal(t, want.group.ID, got.GroupID)
		require.Equal(t, want.purpose, got.Purpose)
		require.Equal(t, user.ID, got.UserID)
	}

	// other 用户无权绑定 fallback（exclusive，未在 AllowedGroups）
	_, err = resolve(other.ID, "canvas-fallback")
	require.ErrorIs(t, err, service.ErrGroupNotAllowed)

	// 整个过程没有写入任何行
	require.Equal(t, before, counts())

	// 旧映射行仍然存在（未清除）
	var oldBinding int64
	require.NoError(t, integrationDB.QueryRow(
		`SELECT group_id FROM canvas_group_provisionings WHERE user_id=$1 AND purpose='canvas-login'`,
		user.ID,
	).Scan(&oldBinding))
	require.Equal(t, legacy.ID, oldBinding)

	// Canvas 拿到 group_id 后自己建 Key（smoke test）
	key, err := svc.Create(ctx, user.ID, service.CreateAPIKeyRequest{Name: "Canvas", GroupID: &fallback.ID})
	require.NoError(t, err)
	require.Equal(t, user.ID, key.UserID)
	require.Equal(t, &fallback.ID, key.GroupID)
}
