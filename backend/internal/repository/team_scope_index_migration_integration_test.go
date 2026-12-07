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
	"github.com/stretchr/testify/require"
)

func teamIndexTestDB(t *testing.T) *sql.DB {
	t.Helper()
	_, err := integrationDB.Exec(`CREATE DATABASE migration258_test`)
	require.NoError(t, err)
	t.Cleanup(func() { _, err := integrationDB.Exec(`DROP DATABASE migration258_test`); require.NoError(t, err) })
	dsn, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	dsn.Path = "/migration258_test"
	db, err := sql.Open("postgres", dsn.String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	execTeamDDL(t, db, `CREATE TABLE api_keys (id bigint, team_key_hash text, team_id bigint, deleted_at timestamptz)`)
	return db
}

func execTeamDDL(t *testing.T, db *sql.DB, ddl string) {
	t.Helper()
	_, err := db.Exec(ddl)
	require.NoError(t, err)
}

func runTeamMigration(t *testing.T, db *sql.DB, names ...string) error {
	t.Helper()
	files := fstest.MapFS{}
	for _, name := range names {
		file, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		files[name] = &fstest.MapFile{Data: file}
	}
	return applyMigrationsFS(t.Context(), db, files)
}

func TestTeamScopeIndexMigration(t *testing.T) {
	db := teamIndexTestDB(t)
	exec := func(ddl string) { t.Helper(); execTeamDDL(t, db, ddl) }
	exec(`CREATE TABLE usage_logs (id bigint, team_id bigint, created_at timestamptz) PARTITION BY RANGE (id)`)
	exec(`CREATE SCHEMA "team.""258"`)
	exec(`CREATE TABLE "team.""258"."historic. logs" PARTITION OF usage_logs FOR VALUES FROM (0) TO (100) PARTITION BY RANGE (id)`)
	exec(`CREATE TABLE "team.""258"."leaf ""0" PARTITION OF "team.""258"."historic. logs" DEFAULT`)
	exec(`CREATE TABLE logs_default PARTITION OF usage_logs DEFAULT`)
	// 模拟只挂接了一个分区时迁移中断。
	exec(`CREATE INDEX usage_logs_team_created_idx ON ONLY usage_logs (team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL`)
	exec(`CREATE INDEX "already attached" ON logs_default (team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL`)
	exec(`ALTER INDEX usage_logs_team_created_idx ATTACH PARTITION "already attached"`)
	// 阻塞式递归建索引也会得到相同的索引树，因此同时检查实际执行的 DDL。
	exec(`CREATE TABLE ddl_log (q text); CREATE FUNCTION collect_ddl() RETURNS event_trigger LANGUAGE plpgsql AS $$
		BEGIN INSERT INTO ddl_log VALUES (current_query()); END $$;
		CREATE EVENT TRIGGER team_ddl ON ddl_command_end WHEN TAG IN ('CREATE INDEX','ALTER INDEX') EXECUTE FUNCTION collect_ddl()`)
	check := func(n int) {
		t.Helper()
		require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration))
		var count int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_partition_tree('usage_logs_team_created_idx') tree JOIN pg_index i ON i.indexrelid=tree.relid WHERE i.indisvalid`).Scan(&count))
		require.Equal(t, n, count)
	}
	var leafName string
	leaf := `"team.""258"."leaf ""0"`
	require.NoError(t, db.QueryRow(`SELECT 'team_scope_258_' || $1::regclass::oid::text`, leaf).Scan(&leafName))
	leaveInvalidTeamIndex(t, db, leaf, `CREATE INDEX CONCURRENTLY `+leafName+` ON `+leaf+` (team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL`)
	check(4)
	var safe bool
	require.NoError(t, db.QueryRow(`SELECT bool_and(q LIKE 'ALTER INDEX %' OR q LIKE '%INDEX CONCURRENTLY %' OR q LIKE '% ON ONLY %')
		AND bool_or(q LIKE '%INDEX CONCURRENTLY %"leaf ""0"%') AND bool_or(q LIKE '% ON ONLY %"historic. logs"%') FROM ddl_log`).Scan(&safe))
	require.True(t, safe)
	exec(`CREATE TABLE logs_next PARTITION OF usage_logs FOR VALUES FROM (100) TO (200)`)
	exec(`DELETE FROM schema_migrations`)
	check(5)
}

func TestTeamScopeIndexMigrationEmptyPartitionParent(t *testing.T) {
	db := teamIndexTestDB(t)
	exec := func(ddl string) { t.Helper(); execTeamDDL(t, db, ddl) }
	exec(`CREATE TABLE usage_logs (id bigint, team_id bigint, created_at timestamptz) PARTITION BY RANGE (id)`)
	// 先测从未挂接分区的空表，再测重试前最后一个分区被删除的父表。
	for _, interrupted := range []bool{false, true} {
		if interrupted {
			exec(`DELETE FROM schema_migrations`)
			exec(`DROP INDEX usage_logs_team_created_idx`)
			exec(`CREATE TABLE removed_partition PARTITION OF usage_logs DEFAULT`)
			exec(`CREATE INDEX usage_logs_team_created_idx ON ONLY usage_logs (team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL`)
			exec(`DROP TABLE removed_partition`)
		}
		require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration))
		var valid bool
		require.NoError(t, db.QueryRow(`SELECT indisvalid FROM pg_index WHERE indexrelid='usage_logs_team_created_idx'::regclass`).Scan(&valid))
		require.True(t, valid)
	}
}

func TestTeamScopeIndexMigrationBailsOnLockedParent(t *testing.T) {
	db := teamIndexTestDB(t)
	execTeamDDL(t, db, `CREATE TABLE usage_logs (id bigint, team_id bigint, created_at timestamptz) PARTITION BY RANGE (id)`)
	tx, err := db.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`LOCK TABLE ONLY usage_logs IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	file, err := migrations.FS.ReadFile(teamScopeIndexMigration)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = applyMigrationsFS(ctx, db, fstest.MapFS{teamScopeIndexMigration: &fstest.MapFile{Data: file}})
	require.ErrorContains(t, err, "lock timeout")
	require.NoError(t, tx.Rollback())
	require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration))
}

func TestTeamScopeIndexMigrationRejectsWrongIndex(t *testing.T) {
	db := teamIndexTestDB(t)
	execTeamDDL(t, db, `CREATE INDEX api_keys_team_key_hash_unique ON api_keys(team_key_hash) WHERE team_key_hash IS NOT NULL`)
	require.ErrorContains(t, runTeamMigration(t, db, teamScopeIndexMigration), "does not match migration 258")
	var unchanged bool
	require.NoError(t, db.QueryRow(`SELECT indisvalid AND NOT indisunique FROM pg_index WHERE indexrelid='api_keys_team_key_hash_unique'::regclass`).Scan(&unchanged))
	require.True(t, unchanged)
}

// 在并发建索引已提交无效目录记录后中断操作。
func leaveInvalidTeamIndex(t *testing.T, db *sql.DB, table, ddl string) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(`LOCK TABLE ` + table + ` IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(ctx, `SET lock_timeout='250ms'`)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, ddl)
	require.ErrorContains(t, err, "lock timeout")
	_, err = conn.ExecContext(ctx, `RESET lock_timeout`)
	require.NoError(t, err)
}

func TestTeamScopeIndexMigrationRecoversInvalidIndexes(t *testing.T) {
	db := teamIndexTestDB(t)
	exec := func(q string) { t.Helper(); execTeamDDL(t, db, q) }
	exec(`CREATE TABLE usage_logs (id bigint, team_id bigint, created_at timestamptz)`)
	file, err := migrations.FS.ReadFile(teamScopeIndexMigration)
	require.NoError(t, err)
	stmts := splitSQLStatements(string(file))
	for i, table := range []string{"api_keys", "api_keys", "usage_logs"} {
		leaveInvalidTeamIndex(t, db, table, stmts[i])
	}
	var valid int
	countValid := func(want int) {
		t.Helper()
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_index WHERE indisvalid AND indrelid IN ('api_keys'::regclass, 'usage_logs'::regclass)`).Scan(&valid))
		require.Equal(t, want, valid)
	}
	countValid(0)
	require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration))
	countValid(3)
	exec(`DELETE FROM schema_migrations`)
	require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration))
	countValid(3)
	// 旧版本可能已记录 258 成功，但三个索引仍然无效。
	for i, name := range []string{"api_keys_team_key_hash_unique", "api_keys_team_id_idx", "usage_logs_team_created_idx"} {
		exec(`DROP INDEX ` + name)
		leaveInvalidTeamIndex(t, db, []string{"api_keys", "api_keys", "usage_logs"}[i], stmts[i])
	}
	countValid(0)
	exec(`INSERT INTO api_keys (id,team_key_hash) VALUES (1,'duplicate'),(2,'duplicate')`)
	require.ErrorContains(t, runTeamMigration(t, db, teamScopeIndexMigration, teamScopeIndexRepairMigration), "could not create unique index")
	var recorded bool
	require.NoError(t, db.QueryRow(`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename=$1)`, teamScopeIndexRepairMigration).Scan(&recorded))
	require.False(t, recorded)
	exec(`DELETE FROM api_keys WHERE id=2`)
	require.NoError(t, runTeamMigration(t, db, teamScopeIndexMigration, teamScopeIndexRepairMigration))
	countValid(3)
	_, err = db.Exec(`INSERT INTO api_keys(team_key_hash) VALUES ('duplicate')`)
	require.ErrorContains(t, err, "api_keys_team_key_hash_unique")
	var invalid int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_index WHERE NOT indisvalid AND indrelid='api_keys'::regclass`).Scan(&invalid))
	require.Zero(t, invalid)
}
