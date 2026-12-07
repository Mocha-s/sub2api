package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// A refund uses the captured wallet even if the team or key was later disabled or soft-deleted.
func refundTeamMedia(ctx context.Context, tx *sql.Tx, teamID, actorID int64, payerID, memberID, epoch sql.NullInt64, windows map[string]string, amount float64, ref string) error {
	if amount == 0 {
		return nil
	}
	var balance string
	if payerID.Valid {
		if memberID.Valid || epoch.Valid {
			return service.ErrVideoTaskSettlementIntegrity
		}
		if err := tx.QueryRowContext(ctx, `SELECT balance::text FROM teams WHERE id=$1 FOR UPDATE`, teamID).Scan(&balance); err != nil {
			return err
		}
		var payerBalance string
		if err := tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+$1,updated_at=now() WHERE id=$2 RETURNING balance::text`, amount, payerID.Int64).Scan(&payerBalance); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,payer_user_id,user_balance_after,ref_id) VALUES($1,$2,'usage_refund',$3,$4,$5,$6,$7)`, teamID, actorID, amount, balance, payerID.Int64, payerBalance, ref)
		return err
	}
	if memberID.Valid != epoch.Valid || windows["team_daily"] == "" || windows["team_monthly"] == "" {
		return service.ErrVideoTaskSettlementIntegrity
	}
	if err := tx.QueryRowContext(ctx, `UPDATE teams SET balance=balance+$1,
		daily_usage_usd=CASE WHEN daily_window_start=$3::timestamptz THEN GREATEST(daily_usage_usd-$1,0) ELSE daily_usage_usd END,
		monthly_usage_usd=CASE WHEN monthly_window_start=$4::timestamptz THEN GREATEST(monthly_usage_usd-$1,0) ELSE monthly_usage_usd END,
		updated_at=now() WHERE id=$2 RETURNING balance::text`, amount, teamID, windows["team_daily"], windows["team_monthly"]).Scan(&balance); err != nil {
		return err
	}
	if memberID.Valid {
		if err := restoreTeamMediaMemberQuota(ctx, tx, teamID, actorID, memberID.Int64, epoch.Int64, amount); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,ref_id) VALUES($1,$2,'usage_refund',$3,$4,$5)`, teamID, actorID, amount, balance, ref)
	return err
}

func restoreTeamMediaMemberQuota(ctx context.Context, tx *sql.Tx, teamID, actorID, memberID, epoch int64, amount float64) error {
	_, err := tx.ExecContext(ctx, `UPDATE team_members SET quota_used=GREATEST(quota_used-$1,0),updated_at=now() WHERE id=$2 AND quota_epoch=$3 AND team_id=$4 AND user_id=$5`, amount, memberID, epoch, teamID, actorID)
	return err
}

func recordTeamMediaUsage(ctx context.Context, tx *sql.Tx, teamID, actorID int64, chargedAt time.Time, total, actual float64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO team_usage_daily(team_id,user_id,bucket_date,requests,total_cost,actual_cost) VALUES($1,$2,$3,1,$4,$5)
		ON CONFLICT(team_id,user_id,bucket_date) DO UPDATE SET requests=team_usage_daily.requests+1,total_cost=team_usage_daily.total_cost+EXCLUDED.total_cost,actual_cost=team_usage_daily.actual_cost+EXCLUDED.actual_cost,updated_at=now()`, teamID, actorID, timezone.StartOfDay(chargedAt).Format(time.DateOnly), total, actual)
	return err
}
