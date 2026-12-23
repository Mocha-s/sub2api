package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

const (
	studioChargeIndexMigration    = "271_studio_charge_ref_indexes_notx.sql"
	teamScopeIndexMigration       = "258_team_scope_indexes_notx.sql"
	teamScopeIndexRepairMigration = "264_repair_team_scope_indexes_notx.sql"
)

type teamScopeIndex struct {
	name, table, definition string
	unique                  bool
}

var teamScopeIndexes = []teamScopeIndex{
	{"api_keys_team_key_hash_unique", "api_keys", "(team_key_hash) WHERE team_key_hash IS NOT NULL", true},
	{"api_keys_team_id_idx", "api_keys", "(team_id, id) WHERE team_id IS NOT NULL AND deleted_at IS NULL", false},
	{"usage_logs_team_created_idx", "usage_logs", "(team_id, created_at DESC, id DESC) WHERE team_id IS NOT NULL", false},
}

var studioChargeIndexes = []teamScopeIndex{
	{"idx_usage_logs_team_studio_charge_ref", "usage_logs", "(team_id, studio_charge_ref) WHERE studio_charge_ref IS NOT NULL", false},
	{"idx_team_wallet_usage_charge", "team_wallet_ledger", "(team_id, api_key_id, request_id) WHERE action::text = 'usage_charge'::text AND payer_user_id IS NULL", false},
}

func applyTeamScopeIndexes(ctx context.Context, db *sql.Conn, migration string) (err error) {
	indexes, version := teamScopeIndexes, "258"
	if migration == studioChargeIndexMigration {
		indexes, version = studioChargeIndexes, "271"
	}
	// 并发建索引需要自动提交。只给迁移持有的连接设置锁等待上限，用完恢复原值。
	var previous string
	if err := db.QueryRowContext(ctx, `SHOW lock_timeout`).Scan(&previous); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, `SELECT set_config('lock_timeout', '1s', false) FROM pg_settings WHERE name='lock_timeout' AND (setting::bigint=0 OR setting::bigint>1000)`); err != nil {
		return err
	}
	defer func() {
		restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, restoreErr := db.ExecContext(restoreCtx, `SELECT set_config('lock_timeout', $1, false)`, previous)
		err = errors.Join(err, restoreErr)
	}()
	for _, idx := range indexes {
		if err := idx.ensure(ctx, db, idx.table, "", version); err != nil {
			return fmt.Errorf("index %s: %w", idx.name, err)
		}
	}
	return nil
}

// table 和 parent 使用 regclass，目录中取得的标识符由 PostgreSQL 转义。
func (idx teamScopeIndex) ensure(ctx context.Context, db *sql.Conn, table, parent, version string) error {
	var qualifiedTable, qualifiedIndex, kind string
	err := db.QueryRowContext(ctx, `SELECT format('%I.%I', n.nspname, c.relname), format('%I.%I', n.nspname, $2::text), c.relkind
		FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.oid=$1::regclass`, table, idx.name).Scan(&qualifiedTable, &qualifiedIndex, &kind)
	if err != nil {
		return err
	}
	if kind != "p" && kind != "r" {
		return fmt.Errorf("unsupported relation %s (relkind %s)", qualifiedTable, kind)
	}
	prefix := "CREATE INDEX "
	if idx.unique {
		prefix = "CREATE UNIQUE INDEX "
	}
	build, only := "CONCURRENTLY ", ""
	if kind == "p" {
		build, only = "", "ONLY "
	}

	var valid, matches bool
	// 复用或重建前核对所属表、唯一性、列顺序、排序方向和部分索引条件。
	err = db.QueryRowContext(ctx, `SELECT i.indisvalid AND i.indisready AND i.indislive,
		format('%s%I ON %s%s USING btree %s', $3::text, c.relname, $4::text, $1::regclass, $5::text) = pg_get_indexdef(i.indexrelid, 0, true)
		FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid WHERE i.indexrelid=to_regclass($2)`, qualifiedTable, qualifiedIndex, prefix, only, idx.definition).Scan(&valid, &matches)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return err
	}
	if !missing {
		if !matches {
			return fmt.Errorf("existing index %s does not match migration %s on %s", qualifiedIndex, version, qualifiedTable)
		}
		if valid {
			return attachTeamScopeIndex(ctx, db, parent, qualifiedIndex)
		}
		if kind == "r" {
			// 反复尝试 REINDEX CONCURRENTLY 会在失败时留下额外的无效 _ccnew 索引。
			if _, err := db.ExecContext(ctx, "DROP INDEX CONCURRENTLY "+qualifiedIndex); err != nil {
				return err
			}
		}
	}
	create := prefix + build + pq.QuoteIdentifier(idx.name) + " ON " + only + qualifiedTable + " USING btree " + idx.definition
	if missing || kind == "r" {
		if _, err := db.ExecContext(ctx, create); err != nil {
			return err
		}
	}

	if kind == "p" {
		rows, err := db.QueryContext(ctx, `SELECT format('%I.%I', n.nspname, c.relname),
			COALESCE(attached.relname::text, 'team_scope_' || $3::text || '_' || c.oid::text)
			FROM pg_inherits h JOIN pg_class c ON c.oid=h.inhrelid JOIN pg_namespace n ON n.oid=c.relnamespace
			LEFT JOIN (SELECT i.indrelid, idx.relname FROM pg_inherits ih JOIN pg_index i ON i.indexrelid=ih.inhrelid
				JOIN pg_class idx ON idx.oid=i.indexrelid WHERE ih.inhparent=$2::regclass) attached ON attached.indrelid=c.oid
			WHERE h.inhparent=$1::regclass ORDER BY c.oid`, qualifiedTable, qualifiedIndex, version)
		if err != nil {
			return err
		}
		var children []struct{ table, index string }
		for rows.Next() {
			var child struct{ table, index string }
			if err := rows.Scan(&child.table, &child.index); err != nil {
				_ = rows.Close()
				return err
			}
			children = append(children, child)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, child := range children {
			childIndex := idx
			childIndex.name = child.index
			if err := childIndex.ensure(ctx, db, child.table, qualifiedIndex, version); err != nil {
				return err
			}
		}
		if err := db.QueryRowContext(ctx, `SELECT indisvalid FROM pg_index WHERE indexrelid=$1::regclass`, qualifiedIndex).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			if len(children) != 0 {
				return fmt.Errorf("partitioned index %s is still invalid; retry after partition maintenance", qualifiedIndex)
			}
			if err := rebuildEmptyTeamScopeIndex(ctx, db, qualifiedTable, qualifiedIndex, create); err != nil {
				return err
			}
		}
	}
	return attachTeamScopeIndex(ctx, db, parent, qualifiedIndex)
}

// 前一次尝试后最后一个分区被移除。取得锁并确认仍为空，才重建父索引定义。
func rebuildEmptyTeamScopeIndex(ctx context.Context, db *sql.Conn, table, index, create string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE ONLY "+table+" IN ACCESS EXCLUSIVE MODE NOWAIT"); err != nil {
		return err
	}
	var empty bool
	if err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1 FROM pg_inherits WHERE inhparent=$1::regclass)`, table).Scan(&empty); err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("%s gained a partition; retry migration", table)
	}
	if _, err := tx.ExecContext(ctx, "DROP INDEX "+index); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, create); err != nil {
		return err
	}
	return tx.Commit()
}

func attachTeamScopeIndex(ctx context.Context, db *sql.Conn, parent, child string) error {
	if parent != "" {
		_, err := db.ExecContext(ctx, "ALTER INDEX "+parent+" ATTACH PARTITION "+child)
		return err
	}
	return nil
}
