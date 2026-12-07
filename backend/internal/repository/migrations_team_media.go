package repository

import (
	"context"
	"fmt"
	"strings"
)

// 保留候选版的原始 SQL 与校验和，仅调整尚未执行的 260、262 的事务边界。
func prepareTeamMediaDDL(ctx context.Context, conn migrationConnection, name, content string) (string, error) {
	const lockBudget = "SET LOCAL lock_timeout = '1s';\n"
	switch name {
	case "260_teams_media_settlement.sql":
		// 260 只有三条幂等 ALTER，无过程体；等待后一张表时不应继续锁住前一张。
		steps := splitSQLStatements(content)
		if len(steps) != 3 {
			return "", fmt.Errorf("expected three ALTER statements in %s", name)
		}
		for _, step := range steps[:2] {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return "", err
			}
			if _, err := tx.ExecContext(ctx, lockBudget+step); err != nil {
				_ = tx.Rollback()
				return "", err
			}
			if err := tx.Commit(); err != nil {
				return "", err
			}
		}
		return lockBudget + steps[2], nil
	case "262_video_task_team_settlement.sql":
		// 先约束新写入；265 在另一事务校验旧行，扫描时不再持有排他锁。
		const checkEnd = ");\n    END IF;"
		if strings.Count(content, checkEnd) != 1 {
			return "", fmt.Errorf("expected one team scope constraint in %s", name)
		}
		return lockBudget + strings.Replace(content, checkEnd, ") NOT VALID;\n    END IF;", 1), nil
	default:
		return content, nil
	}
}
