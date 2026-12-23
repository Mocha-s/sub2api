package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *videoTaskSettlementRepository) checkVideoTaskTeamAdmission(ctx context.Context, tx *sql.Tx, task *settlementTaskRow, cmd *service.VideoTaskSettlementReserveCommand) error {
	a := cmd.Admission
	usageMatches, err := videoUsageMatchesForTask(ctx, tx, task, a.UsageLog, a.TeamSalesGroupID)
	if err != nil {
		return err
	}
	if a.TeamSalesGroupID <= 0 || cmd.BillingType != service.BillingTypeBalance || task.subscriptionID.Valid ||
		a.UsageLog.BillingType != cmd.BillingType || !usageMatches || cmd.Effects.PlatformQuotaCost != 0 {
		return service.ErrVideoTaskSettlementRelationInvalid
	}
	var quote service.VideoTaskQuote
	raw, err := json.Marshal(cmd.PricingSnapshot)
	if err != nil || json.Unmarshal(raw, &quote) != nil || !service.ValidVideoTaskQuote(&quote) ||
		!sameDecimal(quote.GrossCostUSD, cmd.GrossCostUSD) || !sameDecimal(quote.ActualCostUSD, cmd.ActualCostUSD) ||
		!sameDecimal(quote.AccountCostUSD, cmd.AccountCostUSD) || !sameDecimal(quote.AccountCostUSD, cmd.Effects.AccountStatsCost) {
		return service.ErrVideoTaskSettlementRelationInvalid
	}
	targetGroupID := task.groupID
	if task.routed() {
		if a.TeamSalesGroupID != task.groupID {
			return service.ErrVideoTaskSettlementRelationInvalid
		}
		targetGroupID = task.routingGroupID.Int64
	}
	// Replay may arrive with different routing context. Admission always uses the original route.
	ctx = service.WithExclusiveMediaOffer(ctx, nil)
	ctx = service.WithCompositeBillingGroup(ctx, &service.Group{ID: a.TeamSalesGroupID, Hydrated: true, Status: service.StatusActive, Platform: service.PlatformComposite})
	key := &service.APIKey{ID: task.apiKeyID, UserID: task.userID, TeamID: nullIntPtr(task.teamID), GroupID: &a.TeamSalesGroupID, TeamKeyHash: cmd.TeamKeyHash}
	return checkTeamMediaAdmission(ctx, tx, r.exposure, key, targetGroupID, cmd.ActualCostUSD)
}

func reserveVideoTaskTeamFunding(ctx context.Context, tx *sql.Tx, task *settlementTaskRow, amount float64, effects *service.VideoTaskBillingEffects) (teamMediaHold, error) {
	hold, err := reserveTeamMedia(ctx, tx, task.teamID.Int64, task.userID, amount, effects.WindowSnapshot)
	if err != nil {
		return hold, err
	}
	keyHold := canvasHold{VideoTaskBillingEffects: service.VideoTaskBillingEffects{WindowSnapshot: effects.WindowSnapshot}}
	if err := reserveMediaKeyQuota(ctx, tx, task, amount, &keyHold); err != nil {
		return hold, err
	}
	effects.APIKeyQuotaCost, effects.APIKeyRateLimitCost = keyHold.APIKeyQuotaCost, keyHold.APIKeyRateLimitCost
	return hold, nil
}

func (row *settlementRow) teamHold() teamMediaHold {
	return teamMediaHold{MemberID: row.teamMemberID.Int64, Epoch: row.teamQuotaEpoch.Int64}
}

func refundVideoTaskTeamUsage(ctx context.Context, tx *sql.Tx, row *settlementRow, effects service.VideoTaskBillingEffects) error {
	if err := refundTeamMedia(ctx, tx, row.teamID.Int64, row.userID, sql.NullInt64{}, row.teamMemberID, row.teamQuotaEpoch, effects.WindowSnapshot, row.actual, "refund:"+row.chargeID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE team_usage_daily SET total_cost=GREATEST(total_cost-$4,0),actual_cost=GREATEST(actual_cost-$5,0),updated_at=NOW()
		WHERE team_id=$1 AND user_id=$2 AND bucket_date=$3::date`, row.teamID, row.userID, timezone.StartOfDay(effects.ChargedAt).Format(time.DateOnly), row.gross, row.actual)
	if err != nil {
		return err
	}
	return requireOneRow(res, "refund team video usage")
}
