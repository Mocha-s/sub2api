package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

func (r *usageBillingRepository) GetTeamBalance(ctx context.Context, teamID int64) (float64, error) {
	var balance float64
	if r == nil || r.db == nil {
		return 0, service.ErrBillingServiceUnavailable
	}
	err := r.db.QueryRowContext(ctx, `SELECT balance FROM teams WHERE id=$1 AND deleted_at IS NULL`, teamID).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, service.ErrTeamNotFound
	}
	return balance, err
}

func (r *usageBillingRepository) CheckTeamBillingAdmission(ctx context.Context, key *service.APIKey, estimate float64, admissionID string, reserve func() (service.TeamInflightAmounts, error)) error {
	if r == nil || r.db == nil {
		return service.ErrBillingServiceUnavailable
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := checkTeamBillingAdmissionTx(ctx, tx, key, 0, estimate, reserve); err != nil || admissionID == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO team_billing_admissions(id,team_id,user_id,api_key_id,member_id,quota_epoch)
		SELECT $1,team_id,user_id,$2,id,quota_epoch FROM team_members WHERE team_id=$3 AND user_id=$4 AND status='active' AND deleted_at IS NULL`, admissionID, key.ID, *key.TeamID, key.UserID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func checkTeamBillingAdmissionTx(ctx context.Context, tx *sql.Tx, key *service.APIKey, targetOverride int64, estimate float64, reserve func() (service.TeamInflightAmounts, error)) error {
	if key == nil || key.TeamID == nil || key.GroupID == nil || key.TeamKeyHash == "" || *key.TeamID <= 0 {
		return service.ErrTeamForbidden
	}
	salesGroupID := *key.GroupID
	targetGroupID := *key.GroupID
	if group, ok := service.CompositeBillingGroupFromContext(ctx); ok {
		salesGroupID = group.ID
	}
	if offer := service.ExclusiveMediaFromContext(ctx); offer != nil {
		if offer.SalesGroup == nil || offer.SourceGroup == nil {
			return service.ErrTeamForbidden
		}
		salesGroupID, targetGroupID = offer.SalesGroup.ID, offer.SourceGroup.ID
	}
	if targetOverride > 0 {
		targetGroupID = targetOverride
	}
	var status string
	var paymentEnabled bool
	var balance, dailyLimit, dailyUsage, monthlyLimit, monthlyUsage decimal.Decimal
	err := tx.QueryRowContext(ctx, `
		SELECT status, team_payment_enabled, balance, COALESCE(daily_limit_usd, 0),
			CASE WHEN daily_window_start > clock_timestamp() - INTERVAL '24 hours' THEN daily_usage_usd ELSE 0 END,
			COALESCE(monthly_limit_usd, 0),
			CASE WHEN monthly_window_start > clock_timestamp() - INTERVAL '720 hours' THEN monthly_usage_usd ELSE 0 END
		FROM teams WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, *key.TeamID).
		Scan(&status, &paymentEnabled, &balance, &dailyLimit, &dailyUsage, &monthlyLimit, &monthlyUsage)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamNotFound
	}
	if err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}
	if status != service.TeamStatusActive {
		return service.ErrTeamDisabled
	}
	if !paymentEnabled {
		return service.ErrTeamPaymentDisabled
	}

	var memberLimit, memberUsage decimal.Decimal
	err = tx.QueryRowContext(ctx, `SELECT quota_limit, quota_used FROM team_members
		WHERE team_id=$1 AND user_id=$2 AND status='active' AND deleted_at IS NULL`, *key.TeamID, key.UserID).
		Scan(&memberLimit, &memberUsage)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamNotMember
	}
	if err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}

	var keyLimit, keyUsage, limit5h, limit1d, limit7d, used5h, used1d, used7d decimal.Decimal
	err = tx.QueryRowContext(ctx, `SELECT quota, quota_used, rate_limit_5h, rate_limit_1d, rate_limit_7d,
			CASE WHEN window_5h_start > clock_timestamp() - INTERVAL '5 hours' THEN usage_5h ELSE 0 END,
			CASE WHEN window_1d_start > clock_timestamp() - INTERVAL '24 hours' THEN usage_1d ELSE 0 END,
			CASE WHEN window_7d_start > clock_timestamp() - INTERVAL '7 days' THEN usage_7d ELSE 0 END
		FROM api_keys k WHERE k.id=$1 AND k.user_id=$2 AND k.team_id=$3 AND k.deleted_at IS NULL
			AND k.team_key_hash=$4 AND k.group_id=$5 AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at > clock_timestamp())
			AND EXISTS (SELECT 1 FROM settings WHERE key=$7 AND value='true')
			AND EXISTS (SELECT 1 FROM users u JOIN groups g ON g.id=$5 WHERE u.id=k.user_id
				AND u.status='active' AND u.deleted_at IS NULL AND g.status='active' AND g.deleted_at IS NULL AND g.subscription_type=$8
				AND ((k.source='canvas' AND (g.hidden_from_users OR g.managed_by='canvas'))
                 OR (NOT g.hidden_from_users AND ((NOT g.is_exclusive AND NOT u.restrict_public_groups)
                 OR EXISTS (SELECT 1 FROM user_allowed_groups a WHERE a.user_id=u.id AND a.group_id=g.id)))))
			AND EXISTS (SELECT 1 FROM groups WHERE id=$6 AND status='active' AND deleted_at IS NULL AND subscription_type=$8)`, key.ID, key.UserID, *key.TeamID, key.TeamKeyHash, salesGroupID, targetGroupID, service.SettingKeyTeamsEnabled, service.SubscriptionTypeStandard).
		Scan(&keyLimit, &keyUsage, &limit5h, &limit1d, &limit7d, &used5h, &used1d, &used7d)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrTeamForbidden
	}
	if err != nil {
		return service.ErrBillingServiceUnavailable.WithCause(err)
	}

	var pending service.TeamInflightAmounts
	if reserve != nil {
		pending, err = reserve()
		if err != nil {
			return err
		}
	}
	cost := decimal.NewFromFloat(estimate)
	teamPending := decimal.NewFromFloat(pending.Team)
	memberPending := decimal.NewFromFloat(pending.Member)
	keyPending := decimal.NewFromFloat(pending.Key)
	exhausted := func(limit, used, pending decimal.Decimal) bool {
		used = used.Add(pending)
		return limit.IsPositive() && (used.GreaterThanOrEqual(limit) || used.Add(cost).GreaterThan(limit))
	}
	switch {
	case !balance.Sub(teamPending).IsPositive(), balance.LessThan(teamPending.Add(cost)):
		return service.ErrTeamInsufficientBalance
	case exhausted(dailyLimit, dailyUsage, teamPending), exhausted(monthlyLimit, monthlyUsage, teamPending):
		return service.ErrTeamBudgetExceeded
	case exhausted(memberLimit, memberUsage, memberPending):
		return service.ErrTeamMemberQuotaExceeded
	case exhausted(keyLimit, keyUsage, keyPending):
		return service.ErrAPIKeyQuotaExhausted
	case exhausted(limit5h, used5h, keyPending):
		return service.ErrAPIKeyRateLimit5hExceeded
	case exhausted(limit1d, used1d, keyPending):
		return service.ErrAPIKeyRateLimit1dExceeded
	case exhausted(limit7d, used7d, keyPending):
		return service.ErrAPIKeyRateLimit7dExceeded
	}
	return nil
}

func (r *usageBillingRepository) DiscardUnbilledTeamAdmission(ctx context.Context, admissionID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM team_billing_admissions WHERE id=$1 AND billed_request_id IS NULL`, admissionID)
	return err
}

var _ service.TeamBillingAdmissionRepository = (*usageBillingRepository)(nil)
