package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type teamMediaExposure interface {
	GetTeamInflightAmounts(context.Context, int64, int64, int64) (service.TeamInflightAmounts, error)
}

func checkTeamMediaAdmission(ctx context.Context, tx *sql.Tx, exposure teamMediaExposure, key *service.APIKey, targetGroupID int64, amount float64) error {
	if exposure == nil {
		return service.ErrBillingServiceUnavailable
	}
	return checkTeamBillingAdmissionTx(ctx, tx, key, targetGroupID, service.QuantizeUsageBillingAmount(amount), func() (service.TeamInflightAmounts, error) {
		return exposure.GetTeamInflightAmounts(ctx, *key.TeamID, key.UserID, key.ID)
	})
}

type teamMediaHold struct {
	MemberID int64
	Epoch    int64
}

func lockTeamMediaAdmission(ctx context.Context, tx *sql.Tx, teamID int64) error {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, teamID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamNotFound
	}
	if err == nil && status != service.TeamStatusActive {
		return service.ErrTeamDisabled
	}
	return err
}

func reserveTeamMedia(ctx context.Context, tx *sql.Tx, teamID, actorID int64, amount float64, windows map[string]string) (teamMediaHold, error) {
	var hold teamMediaHold
	var d, m time.Time
	var balanceOK, budgetOK bool
	err := tx.QueryRowContext(ctx, `WITH current AS (
		SELECT id,balance,
			CASE WHEN daily_window_start+interval '24 hours'>now() THEN daily_window_start ELSE now() END AS d,
			CASE WHEN monthly_window_start+interval '30 days'>now() THEN monthly_window_start ELSE now() END AS m,
			CASE WHEN daily_window_start+interval '24 hours'>now() THEN daily_usage_usd ELSE 0 END + $2::numeric AS du,
			CASE WHEN monthly_window_start+interval '30 days'>now() THEN monthly_usage_usd ELSE 0 END + $2::numeric AS mu
		FROM teams WHERE id=$1)
		UPDATE teams t SET balance=t.balance-$2,frozen_balance=t.frozen_balance+$2,
		daily_window_start=c.d,monthly_window_start=c.m,daily_usage_usd=c.du,monthly_usage_usd=c.mu,updated_at=now()
		FROM current c WHERE t.id=c.id RETURNING c.d,c.m,c.balance >= $2,
		(COALESCE(t.daily_limit_usd,0)<=0 OR c.du<=t.daily_limit_usd) AND (COALESCE(t.monthly_limit_usd,0)<=0 OR c.mu<=t.monthly_limit_usd)`, teamID, amount).Scan(&d, &m, &balanceOK, &budgetOK)
	if err != nil {
		return hold, err
	}
	if !balanceOK {
		return hold, service.ErrVideoTaskInsufficientBalance
	}
	if !budgetOK {
		return hold, service.ErrTeamBudgetExceeded
	}
	var quotaOK bool
	err = tx.QueryRowContext(ctx, `UPDATE team_members SET quota_used=quota_used+$3,updated_at=now()
		WHERE team_id=$1 AND user_id=$2 AND status='active' AND deleted_at IS NULL
		RETURNING id,quota_epoch,quota_limit<=0 OR quota_used<=quota_limit`, teamID, actorID, amount).Scan(&hold.MemberID, &hold.Epoch, &quotaOK)
	if errors.Is(err, sql.ErrNoRows) {
		return hold, service.ErrTeamNotMember
	}
	if err != nil {
		return hold, err
	}
	if !quotaOK {
		return hold, service.ErrTeamMemberQuotaExceeded
	}
	windows["team_daily"], windows["team_monthly"] = timeID(d), timeID(m)
	return hold, nil
}

func settleTeamMediaHold(ctx context.Context, tx *sql.Tx, teamID, actorID, keyID int64, hold teamMediaHold, windows map[string]string, reserved, actual float64, chargeID string) error {
	if hold.MemberID <= 0 || windows["team_daily"] == "" || windows["team_monthly"] == "" || actual < 0 || actual > reserved {
		return service.ErrVideoTaskSettlementIntegrity
	}
	delta := service.QuantizeUsageBillingAmount(reserved - actual)
	var balance string
	err := tx.QueryRowContext(ctx, `UPDATE teams SET balance=balance+$1,frozen_balance=frozen_balance-$2,
		daily_usage_usd=CASE WHEN daily_window_start=$4::timestamptz THEN GREATEST(daily_usage_usd-$1,0) ELSE daily_usage_usd END,
		monthly_usage_usd=CASE WHEN monthly_window_start=$5::timestamptz THEN GREATEST(monthly_usage_usd-$1,0) ELSE monthly_usage_usd END,
		updated_at=now() WHERE id=$3 AND frozen_balance >= $2 RETURNING balance::text`, delta, reserved, teamID, windows["team_daily"], windows["team_monthly"]).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrVideoTaskSettlementIntegrity
	}
	if err != nil {
		return err
	}
	if delta > 0 {
		if err := restoreTeamMediaMemberQuota(ctx, tx, teamID, actorID, hold.MemberID, hold.Epoch, delta); err != nil {
			return err
		}
	}
	if chargeID != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO team_wallet_ledger(team_id,actor_user_id,action,amount,team_balance_after,request_id,api_key_id,ref_id) VALUES($1,$2,'usage_charge',-$3::numeric,$4,$5,$6,$7)`, teamID, actorID, actual, balance, chargeID, keyID, "usage:"+chargeID)
	}
	return err
}

func sqlNullInt(value *int64) sql.NullInt64 {
	if value == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *value, Valid: true}
}
