package repository

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

func applyTeamUsageBilling(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand, result *service.UsageBillingApplyResult) error {
	teamID := *cmd.TeamID
	var ownerID int64
	var teamBalance decimal.Decimal
	var dissolved bool
	err := tx.QueryRowContext(ctx, `SELECT owner_user_id,balance,deleted_at IS NOT NULL FROM teams WHERE id=$1 FOR UPDATE`, teamID).
		Scan(&ownerID, &teamBalance, &dissolved)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamNotFound
	}
	if err != nil {
		return err
	}

	var memberID, epoch int64
	err = tx.QueryRowContext(ctx, `UPDATE team_billing_admissions SET billed_request_id=$1
		WHERE id=$2 AND team_id=$3 AND user_id=$4 AND api_key_id=$5 AND billed_request_id IS NULL RETURNING member_id, quota_epoch`,
		cmd.RequestID, cmd.TeamAdmissionID, teamID, cmd.UserID, cmd.APIKeyID).Scan(&memberID, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamUsageBillingUnavailable
	}
	if err != nil {
		return err
	}

	if cmd.BalanceCost > 0 {
		amount := decimal.NewFromFloat(cmd.BalanceCost)
		var payerBalance *float64
		if dissolved {
			// The retained team row preserves the owner at dissolution.
			balance, sufficient, err := deductUsageBillingBalance(ctx, tx, ownerID, cmd.BalanceCost)
			if err != nil {
				return err
			}
			payerBalance = &balance
			result.PayerUserID = &ownerID
			result.NewBalance = &balance
			result.BalanceOverdrafted = !sufficient
		} else {
			result.BalanceOverdrafted = teamBalance.LessThan(amount)
			if err := tx.QueryRowContext(ctx, `
				UPDATE teams SET balance = balance - $1,
					daily_usage_usd = CASE WHEN daily_window_start > statement_timestamp() - INTERVAL '24 hours' THEN daily_usage_usd + $1 ELSE $1 END,
					daily_window_start = CASE WHEN daily_window_start > statement_timestamp() - INTERVAL '24 hours' THEN daily_window_start ELSE statement_timestamp() END,
					monthly_usage_usd = CASE WHEN monthly_window_start > statement_timestamp() - INTERVAL '720 hours' THEN monthly_usage_usd + $1 ELSE $1 END,
					monthly_window_start = CASE WHEN monthly_window_start > statement_timestamp() - INTERVAL '720 hours' THEN monthly_window_start ELSE statement_timestamp() END,
					updated_at=NOW()
				WHERE id=$2 RETURNING balance`, amount, teamID).Scan(&teamBalance); err != nil {
				return err
			}
			balance, _ := teamBalance.Float64()
			result.NewBalance = &balance
			res, err := tx.ExecContext(ctx, `UPDATE team_members SET quota_used=quota_used+$1,updated_at=NOW()
				WHERE id=$2 AND quota_epoch=$3`, amount, memberID, epoch)
			if err != nil {
				return err
			}
			if cmd.MediaRefundSnapshot != nil {
				rows, err := res.RowsAffected()
				if err != nil {
					return err
				}
				if rows == 1 {
					cmd.MediaRefundSnapshot.TeamMemberID = &memberID
					cmd.MediaRefundSnapshot.TeamMemberQuotaEpoch = &epoch
				}
			}
		}
		if cmd.MediaRefundSnapshot != nil {
			cmd.MediaRefundSnapshot.PayerUserID = result.PayerUserID
		}
		ref := "usage:" + service.HashUsageRequestPayload([]byte(strconv.FormatInt(cmd.APIKeyID, 10)+":"+cmd.RequestID))
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO team_wallet_ledger (team_id,actor_user_id,action,amount,team_balance_after,user_balance_after,payer_user_id,request_id,api_key_id,ref_id,admission_id)
			VALUES ($1,$2,'usage_charge',$3,$4,$5,$6,$7,$8,$9,$10)`, teamID, cmd.UserID, amount.Neg(), teamBalance,
			payerBalance, result.PayerUserID, cmd.RequestID, cmd.APIKeyID, ref, cmd.TeamAdmissionID); err != nil {
			return err
		}
	}

	at := cmd.TeamUsageAt
	if at.IsZero() {
		at = time.Now()
	}
	date := at.In(timezone.Location()).Format(time.DateOnly)
	if cmd.MediaRefundSnapshot != nil {
		cmd.MediaRefundSnapshot.WindowSnapshot = map[string]string{"team_usage_date": date}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO team_usage_daily (team_id,user_id,bucket_date,requests,input_tokens,output_tokens,cache_tokens,total_cost,actual_cost)
		VALUES ($1,$2,$3::date,1,$4,$5,$6,$7,$8)
		ON CONFLICT (team_id,user_id,bucket_date) DO UPDATE SET
			requests=team_usage_daily.requests+1,
			input_tokens=team_usage_daily.input_tokens+EXCLUDED.input_tokens,
			output_tokens=team_usage_daily.output_tokens+EXCLUDED.output_tokens,
			cache_tokens=team_usage_daily.cache_tokens+EXCLUDED.cache_tokens,
			total_cost=team_usage_daily.total_cost+EXCLUDED.total_cost,
			actual_cost=team_usage_daily.actual_cost+EXCLUDED.actual_cost, updated_at=NOW()`, teamID, cmd.UserID,
		date, cmd.InputTokens, cmd.OutputTokens,
		int64(cmd.CacheCreationTokens)+int64(cmd.CacheReadTokens), cmd.TeamUsageTotalCost, cmd.BalanceCost)
	return err
}
