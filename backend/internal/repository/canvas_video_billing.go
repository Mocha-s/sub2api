package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type canvasHold struct {
	service.VideoTaskBillingEffects
	Platform        string
	PlatformQuotaID *int64
	TeamHold        *teamMediaHold
	StudioChargeRef string `json:"studio_charge_ref,omitempty"`
}

// A failed invalidation stays due after the retry delay. Compare the claim timestamp so
// an earlier reserve invalidation cannot acknowledge a newer capture or release.
func (r *canvasVideoRepository) refreshCache(ctx context.Context, jobID string) {
	if r.invalidate == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var claim service.VideoTaskCacheInvalidationClaim
	var raw []byte
	var due time.Time
	var sub bool
	err := r.db.QueryRowContext(ctx, `WITH due AS (SELECT id FROM canvas_video_jobs WHERE cache_due_at<=clock_timestamp() AND ($1='' OR id=$1) ORDER BY cache_due_at LIMIT 1 FOR UPDATE SKIP LOCKED)
	 UPDATE canvas_video_jobs j SET cache_due_at=clock_timestamp()+interval '5 seconds' FROM due,canvas_video_quotes q WHERE j.id=due.id AND q.id=j.quote_id
	 RETURNING j.id,j.cache_due_at,q.user_id,q.api_key_id,q.sales_group_id,j.subscription_id IS NOT NULL,j.hold_effects`, jobID).Scan(&jobID, &due, &claim.UserID, &claim.APIKeyID, &claim.GroupID, &sub, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return
	}
	if err == nil {
		var hold canvasHold
		err = json.Unmarshal(raw, &hold)
		if err == nil {
			if sub {
				claim.BillingType = service.BillingTypeSubscription
			}
			claim.Effects, claim.Platform = hold.VideoTaskBillingEffects, hold.Platform
			claim.TeamFunded = hold.TeamHold != nil
			err = r.invalidate(ctx, claim)
		}
	}
	if err == nil {
		_, err = r.db.ExecContext(ctx, `UPDATE canvas_video_jobs SET cache_due_at=NULL WHERE id=$1 AND cache_due_at=$2`, jobID, due)
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("canvas video billing cache refresh will retry", "job_id", jobID)
	}
}

func canvasBillingType(task *settlementTaskRow) int8 {
	if task.subscriptionID.Valid {
		return service.BillingTypeSubscription
	}
	return service.BillingTypeBalance
}

func (r *canvasVideoRepository) reserve(ctx context.Context, tx *sql.Tx, task *settlementTaskRow, amount float64) ([]byte, error) {
	bt := canvasBillingType(task)
	amount = canvasFundingAmount(task, amount)
	hold := canvasHold{VideoTaskBillingEffects: service.VideoTaskBillingEffects{ChargedAt: time.Now().UTC(), WindowSnapshot: map[string]string{}}}
	var fundingErr error
	if task.teamID.Valid {
		hold.StudioChargeRef = service.StudioChargeRefFromContext(ctx)
		teamHold, err := reserveTeamMedia(ctx, tx, task.teamID.Int64, task.userID, amount, hold.WindowSnapshot)
		hold.TeamHold, fundingErr = &teamHold, err
	} else {
		fundingErr = reserveFunding(ctx, tx, task, bt, amount, &hold.VideoTaskBillingEffects)
	}
	if err := fundingErr; err != nil {
		if errors.Is(err, service.ErrVideoTaskInsufficientBalance) {
			return nil, service.ErrInsufficientBalance
		}
		if errors.Is(err, service.ErrVideoTaskSubscriptionIneligible) {
			return nil, service.ErrCanvasVideoFunding
		}
		return nil, err
	}
	if bt == service.BillingTypeBalance {
		hold.BalanceCost = amount
	} else {
		hold.SubscriptionCost = amount
	}
	if err := reserveMediaKeyQuota(ctx, tx, task, amount, &hold); err != nil {
		return nil, err
	}
	if bt == service.BillingTypeBalance && !task.teamID.Valid {
		if err := r.reservePlatform(ctx, tx, task, amount, &hold); err != nil {
			return nil, err
		}
	}
	return json.Marshal(hold)
}

func reserveMediaKeyQuota(ctx context.Context, tx *sql.Tx, task *settlementTaskRow, amount float64, hold *canvasHold) error {
	var quota, rate bool
	if err := tx.QueryRowContext(ctx, `SELECT quota>0,rate_limit_5h>0 OR rate_limit_1d>0 OR rate_limit_7d>0 FROM api_keys WHERE id=$1 FOR UPDATE`, task.apiKeyID).Scan(&quota, &rate); err != nil {
		return err
	}
	if quota {
		hold.APIKeyQuotaCost = amount
	}
	if rate {
		hold.APIKeyRateLimitCost = amount
	}
	// Apply ordinary quota counters up front, so other admissions see the hold. A failed limit check rolls them all back.
	if err := applyCaptureEffects(ctx, tx, task, &settlementRow{}, &hold.VideoTaskBillingEffects, &captureAppliedDimensions{}, 0); err != nil {
		return err
	}
	var quotaOK, hOK, dOK, wOK bool
	if err := tx.QueryRowContext(ctx, `SELECT quota<=0 OR quota_used<=quota,rate_limit_5h<=0 OR usage_5h<=rate_limit_5h,rate_limit_1d<=0 OR usage_1d<=rate_limit_1d,rate_limit_7d<=0 OR usage_7d<=rate_limit_7d FROM api_keys WHERE id=$1`, task.apiKeyID).Scan(&quotaOK, &hOK, &dOK, &wOK); err != nil {
		return err
	}
	switch {
	case !quotaOK:
		return service.ErrAPIKeyQuotaExhausted
	case !hOK:
		return service.ErrAPIKeyRateLimit5hExceeded
	case !dOK:
		return service.ErrAPIKeyRateLimit1dExceeded
	case !wOK:
		return service.ErrAPIKeyRateLimit7dExceeded
	}
	return nil
}

func (r *canvasVideoRepository) reservePlatform(ctx context.Context, tx *sql.Tx, task *settlementTaskRow, amount float64, hold *canvasHold) error {
	now := hold.ChargedAt
	daily, weekly := timezone.StartOfDay(now), timezone.StartOfWeek(now)
	var monthly time.Time
	var id int64
	var dOK, wOK, mOK bool
	err := tx.QueryRowContext(ctx, `UPDATE user_platform_quotas p SET
	 daily_usage_usd=(CASE WHEN daily_window_start=$4 THEN daily_usage_usd ELSE 0 END)+$1,daily_window_start=$4,
	 weekly_usage_usd=(CASE WHEN weekly_window_start=$5 THEN weekly_usage_usd ELSE 0 END)+$1,weekly_window_start=$5,
	 monthly_usage_usd=(CASE WHEN monthly_window_start+interval '30 days'>$6 THEN monthly_usage_usd ELSE 0 END)+$1,
	 monthly_window_start=CASE WHEN monthly_window_start+interval '30 days'>$6 THEN monthly_window_start ELSE $6 END,
	 revision=p.revision+1,updated_at=now() WHERE p.user_id=$2 AND p.platform=$3 AND p.deleted_at IS NULL
	 AND (p.daily_limit_usd IS NOT NULL OR p.weekly_limit_usd IS NOT NULL OR p.monthly_limit_usd IS NOT NULL)
	 RETURNING p.id,p.platform,p.monthly_window_start,p.daily_limit_usd IS NULL OR p.daily_usage_usd<=p.daily_limit_usd,
	 p.weekly_limit_usd IS NULL OR p.weekly_usage_usd<=p.weekly_limit_usd,p.monthly_limit_usd IS NULL OR p.monthly_usage_usd<=p.monthly_limit_usd`, amount, task.userID, task.platform, daily, weekly, now).Scan(&id, &hold.Platform, &monthly, &dOK, &wOK, &mOK)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case r.platformWriteBehind:
		// Redis may contain unflushed ordinary gateway usage. Roll back this reservation.
		return service.ErrBillingServiceUnavailable
	case !dOK:
		return service.ErrUserPlatformDailyQuotaExhausted
	case !wOK:
		return service.ErrUserPlatformWeeklyQuotaExhausted
	case !mOK:
		return service.ErrUserPlatformMonthlyQuotaExhausted
	}
	hold.PlatformQuotaID, hold.PlatformQuotaCost = &id, amount
	hold.WindowSnapshot["platform_daily"], hold.WindowSnapshot["platform_weekly"], hold.WindowSnapshot["platform_monthly"] = timeID(daily), timeID(weekly), timeID(monthly)
	return nil
}

func canvasSettle(ctx context.Context, tx *sql.Tx, c *service.CanvasVideoClaim, success bool, cost *float64) error {
	s := c.Scope
	t := settlementTaskRow{teamID: sqlNullInt(s.TeamID), userID: s.UserID, apiKeyID: s.APIKeyID, groupID: s.SalesGroupID, accountID: c.Candidate.AccountID}
	var amount float64
	var model string
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT j.subscription_id,j.hold_effects,q.price,q.model FROM canvas_video_jobs j JOIN canvas_video_quotes q ON q.id=j.quote_id WHERE j.id=$1`, c.JobID).Scan(&t.subscriptionID, &raw, &amount, &model); err != nil {
		return err
	}
	var hold canvasHold
	if err := json.Unmarshal(raw, &hold); err != nil {
		return err
	}
	amount = canvasFundingAmount(&t, amount)
	bt := canvasBillingType(&t)
	if t.teamID.Valid != (hold.TeamHold != nil) || t.teamID.Valid && bt != service.BillingTypeBalance {
		return service.ErrVideoTaskSettlementIntegrity
	}
	if t.teamID.Valid {
		var actual float64
		var chargeID string
		if success {
			actual = amount
			chargeID = service.VideoTaskChargeRequestID(c.JobID)
		}
		if err := settleTeamMediaHold(ctx, tx, t.teamID.Int64, t.userID, t.apiKeyID, *hold.TeamHold, hold.WindowSnapshot, amount, actual, chargeID); err != nil {
			return err
		}
	}
	if !success {
		if !t.teamID.Valid {
			if err := reverseReservation(ctx, tx, &t, &settlementRow{billingType: bt}, amount, hold.VideoTaskBillingEffects); err != nil {
				return err
			}
		}
		// Funding has already been returned above; reverse only the quota dimensions, against their original windows.
		return reverseCapturedEffects(ctx, tx, &t, &settlementRow{}, hold.VideoTaskBillingEffects, &authoritativeCaptureSnapshot{Identity: captureSettlementIdentity{PlatformQuotaID: hold.PlatformQuotaID}}, "")
	}
	if bt == service.BillingTypeBalance && !t.teamID.Valid {
		res, err := tx.ExecContext(ctx, `UPDATE users SET frozen_balance=frozen_balance-$1,updated_at=now() WHERE id=$2 AND frozen_balance >= $1`, amount, t.userID)
		if err != nil {
			return err
		}
		if err = requireOneRow(res, "capture canvas hold"); err != nil {
			return err
		}
	}
	source := c.Candidate.Quote
	stats := source.AccountCostUSD
	if cost != nil {
		stats = *cost
	}
	var quotaEnabled bool
	if err := tx.QueryRowContext(ctx, `SELECT type IN ('apikey','bedrock') AND (COALESCE((extra->>'quota_limit')::numeric,0)>0 OR COALESCE((extra->>'quota_daily_limit')::numeric,0)>0 OR COALESCE((extra->>'quota_weekly_limit')::numeric,0)>0) FROM accounts WHERE id=$1`, t.accountID).Scan(&quotaEnabled); err != nil {
		return err
	}
	var accountQuota float64
	if quotaEnabled {
		accountQuota = stats
		if _, err := incrementUsageBillingAccountQuota(ctx, tx, t.accountID, stats); err != nil {
			return err
		}
	}
	mode := string(source.BillingMode)
	url := "/v1/videos"
	upstream := c.Candidate.UpstreamModel
	usage := &service.UsageLog{UserID: s.UserID, TeamID: s.TeamID, APIKeyID: s.APIKeyID, GroupID: &s.SalesGroupID, ChannelID: &s.ChannelID, AccountID: t.accountID, SubscriptionID: nullIntPtr(t.subscriptionID), RequestID: service.VideoTaskChargeRequestID(c.JobID), Model: model, RequestedModel: model, UpstreamModel: &upstream, InboundEndpoint: &url, UpstreamEndpoint: &url, BillingMode: &mode, BillingType: bt, RateMultiplier: 1, AccountRateMultiplier: float64Ptr(1), TotalCost: amount, ActualCost: amount, AccountStatsCost: &stats, VideoCount: source.Effective.VideoCount, RequestType: service.RequestTypeSync, CreatedAt: time.Now().UTC()}
	usage.StudioChargeRef = hold.StudioChargeRef
	if source.Effective.Seconds > 0 {
		usage.VideoDurationSeconds = &source.Effective.Seconds
	}
	if source.Effective.Resolution != "" {
		usage.VideoResolution = &source.Effective.Resolution
	}
	ok, err := (&usageLogRepository{}).createSingle(ctx, tx, usage)
	if err != nil {
		return err
	}
	if !ok {
		return service.ErrVideoTaskSettlementIntegrity
	}
	return saveMediaHoldCharge(ctx, tx, usage, hold, accountQuota, stats)
}

// Refunds use the windows debited at reservation, even when capture happens much later.
func saveMediaHoldCharge(ctx context.Context, tx *sql.Tx, usage *service.UsageLog, hold canvasHold, accountQuota, stats float64) error {
	var memberID, quotaEpoch *int64
	if hold.TeamHold != nil {
		memberID, quotaEpoch = &hold.TeamHold.MemberID, &hold.TeamHold.Epoch
		hold.WindowSnapshot["team_usage_date"] = usage.CreatedAt.In(timezone.Location()).Format(time.DateOnly)
		if err := recordTeamMediaUsage(ctx, tx, *usage.TeamID, usage.UserID, usage.CreatedAt, usage.TotalCost, usage.ActualCost); err != nil {
			return err
		}
	}
	windows, err := json.Marshal(hold.WindowSnapshot)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO media_usage_refund_snapshots(request_id,api_key_id,user_id,account_id,group_id,subscription_id,platform,billing_type,total_cost,actual_cost,balance_cost,subscription_cost,api_key_quota_cost,api_key_rate_limit_cost,account_quota_cost,platform_quota_cost,account_stats_cost,window_snapshot,team_id,team_member_id,team_member_quota_epoch) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)`, usage.RequestID, usage.APIKeyID, usage.UserID, usage.AccountID, usage.GroupID, usage.SubscriptionID, hold.Platform, usage.BillingType, usage.TotalCost, usage.ActualCost, hold.BalanceCost, hold.SubscriptionCost, hold.APIKeyQuotaCost, hold.APIKeyRateLimitCost, accountQuota, hold.PlatformQuotaCost, stats, windows, usage.TeamID, memberID, quotaEpoch)
	return err
}

func canvasFundingAmount(task *settlementTaskRow, amount float64) float64 {
	if task.teamID.Valid {
		return service.QuantizeUsageBillingAmount(amount)
	}
	return amount
}
