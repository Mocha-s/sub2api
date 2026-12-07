//go:build integration

package repository

import (
	"context"
	"database/sql"
	"net/url"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestTeamMediaMigrationsAllowLiveSettlementWrites(t *testing.T) {
	ctx := t.Context()
	schema := pq.QuoteIdentifier("media_" + uuid.NewString())
	_, err := integrationDB.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DROP SCHEMA " + schema + " CASCADE")
		require.NoError(t, err)
	})
	u, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.ExecContext(ctx, atlasSchemaRevisionsTableDDL+`
		CREATE TABLE teams(id bigint PRIMARY KEY); CREATE TABLE users(id bigint PRIMARY KEY);
		CREATE TABLE media_usage_refund_snapshots(id bigint PRIMARY KEY);
		CREATE TABLE canvas_video_quotes(id bigint PRIMARY KEY);
		CREATE TABLE batch_image_jobs(id bigint PRIMARY KEY);
		CREATE TABLE video_task_settlements(id bigint PRIMARY KEY, billing_type int, subscription_id bigint);
		INSERT INTO canvas_video_quotes VALUES (1); INSERT INTO video_task_settlements VALUES (1, 0, NULL)`)
	require.NoError(t, err)
	apply := func(ctx context.Context, name string) error {
		body, err := migrations.FS.ReadFile(name)
		if err != nil {
			return err
		}
		return applyMigrationsFS(ctx, db, fstest.MapFS{name: {Data: body}})
	}
	writer := func(t *testing.T, query string) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback() })
		_, err = tx.ExecContext(ctx, query)
		require.NoError(t, err)
		return tx
	}
	t.Run("退款表不随被占用的报价表一起回滚", func(t *testing.T) {
		const name = "260_teams_media_settlement.sql"
		tx := writer(t, "UPDATE canvas_video_quotes SET id=id WHERE id=1")
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		err := apply(deadline, name)
		var pgErr *pq.Error
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, pq.ErrorCode("55P03"), pgErr.Code)
		_, err = db.ExecContext(ctx, "SELECT team_id FROM media_usage_refund_snapshots")
		require.NoError(t, err)
		var recorded bool
		require.NoError(t, db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename=$1)", name).Scan(&recorded))
		require.False(t, recorded)
		require.NoError(t, tx.Commit())
		require.NoError(t, apply(ctx, name))
		_, err = db.ExecContext(ctx, "SELECT c.team_id, b.team_hold FROM canvas_video_quotes c, batch_image_jobs b")
		require.NoError(t, err)
	})
	t.Run("校验历史行不阻塞旧版写事务", func(t *testing.T) {
		// 旧版已有的个人结算没有团队字段，升级和校验都不能改写它。
		const install = "262_video_task_team_settlement.sql"
		const validate = "265_validate_video_team_settlement_scope.sql"
		busy := writer(t, "UPDATE video_task_settlements SET billing_type=0 WHERE id=1")
		deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		var pgErr *pq.Error
		require.ErrorAs(t, apply(deadline, install), &pgErr)
		require.Equal(t, pq.ErrorCode("55P03"), pgErr.Code)
		require.NoError(t, busy.Commit())
		require.NoError(t, apply(ctx, install))
		validated := func() bool {
			var ok bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT convalidated FROM pg_constraint WHERE conrelid='video_task_settlements'::regclass AND conname='video_task_settlements_team_scope_check'`).Scan(&ok))
			return ok
		}
		require.False(t, validated())
		_, err := db.ExecContext(ctx, `INSERT INTO video_task_settlements(id,billing_type,team_member_id) VALUES(2,0,1)`)
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, pq.ErrorCode("23514"), pgErr.Code)
		tx := writer(t, "UPDATE video_task_settlements SET billing_type=0 WHERE id=1")
		checkCtx, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		require.NoError(t, apply(checkCtx, validate))
		require.True(t, validated())
		require.NoError(t, tx.Commit())
		var rows int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM video_task_settlements WHERE id=1 AND team_id IS NULL AND team_member_id IS NULL AND team_member_quota_epoch IS NULL").Scan(&rows))
		require.Equal(t, 1, rows)
	})
}
