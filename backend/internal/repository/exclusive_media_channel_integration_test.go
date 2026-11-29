//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestExclusiveMediaChannelPersistenceAndGrant(t *testing.T) {
	ctx := context.Background()
	r := &channelRepository{db: integrationDB}
	group := func(label string, exclusive bool) int64 {
		var id int64
		require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform,status,is_exclusive) VALUES($1,'openai','active',$2) RETURNING id`, t.Name()+label, exclusive).Scan(&id))
		t.Cleanup(func() { _, err := integrationDB.Exec(`DELETE FROM groups WHERE id=$1`, id); require.NoError(t, err) })
		return id
	}
	src, sales := group("src", false), group("sales", true)
	ch := &service.Channel{Name: t.Name(), Status: service.StatusActive, SourceGroupID: &src, GroupIDs: []int64{sales}}
	require.NoError(t, r.Create(ctx, ch))
	t.Cleanup(func() {
		_, err := integrationDB.Exec(`UPDATE channels SET source_group_id=NULL WHERE id=$1`, ch.ID)
		require.NoError(t, err)
		require.NoError(t, r.Delete(ctx, ch.ID))
	})
	got, err := r.GetByID(ctx, ch.ID)
	require.NoError(t, err)
	require.Equal(t, &src, got.SourceGroupID)
	require.Equal(t, []int64{sales}, got.GroupIDs)
	id, err := r.ExclusiveMediaChannelID(ctx, src)
	require.NoError(t, err)
	require.Zero(t, id)
	all, err := r.ListAll(ctx)
	require.NoError(t, err)
	var found bool
	for _, c := range all {
		if c.ID == ch.ID {
			require.Equal(t, &src, c.SourceGroupID)
			found = true
		}
	}
	require.True(t, found)
	_, err = integrationDB.ExecContext(ctx, `UPDATE groups SET is_exclusive=true WHERE id=$1`, src)
	require.Error(t, err)
	other := group("other", false)
	_, err = integrationDB.ExecContext(ctx, `UPDATE groups SET platform='composite' WHERE id=$1`, other)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO composite_group_targets(composite_group_id,target_group_id) VALUES($1,$2)`, other, sales)
	require.Error(t, err, "普通聚合组不能把销售组作为目标")
	require.Error(t, r.Delete(ctx, ch.ID))
	ch.Status = service.StatusDisabled
	require.NoError(t, r.Update(ctx, ch))
	id, err = r.ExclusiveMediaChannelID(ctx, sales)
	require.NoError(t, err)
	require.Equal(t, ch.ID, id, "停用不能被误判成未启用")
	var user, key int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES($1,'test') RETURNING id`, t.Name()+"@example.test").Scan(&user))
	t.Cleanup(func() { _, e := integrationDB.Exec(`DELETE FROM users WHERE id=$1`, user); require.NoError(t, e) })
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO api_keys(user_id,key,name,group_id) VALUES($1,$2,'test',$3) RETURNING id`, user, t.Name(), sales).Scan(&key))
	ok, err := r.ExclusiveMediaKeyAllowed(ctx, key, user, sales, false)
	require.NoError(t, err)
	require.False(t, ok)
	_, err = integrationDB.Exec(`INSERT INTO user_allowed_groups(user_id,group_id) VALUES($1,$2)`, user, sales)
	require.NoError(t, err)
	ok, err = r.ExclusiveMediaKeyAllowed(ctx, key, user, sales, false)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = integrationDB.Exec(`UPDATE api_keys SET status='quota_exhausted' WHERE id=$1`, key)
	require.NoError(t, err)
	ok, err = r.ExclusiveMediaKeyAllowed(ctx, key, user, sales, false)
	require.NoError(t, err)
	require.False(t, ok)
	ok, err = r.ExclusiveMediaKeyAllowed(ctx, key, user, sales, true)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = integrationDB.Exec(`DELETE FROM user_allowed_groups WHERE user_id=$1`, user)
	require.NoError(t, err)
	ok, err = r.ExclusiveMediaKeyAllowed(ctx, key, user, sales, false)
	require.NoError(t, err)
	require.False(t, ok)
}
