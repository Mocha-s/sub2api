package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *batchImageRepository) createTeamBatch(ctx context.Context, params service.CreateBatchImageJobParams) (*service.BatchImageJob, error) {
	if r.db == nil || params.TeamID == nil || params.APIKeyID == nil || params.GroupID == nil || params.AccountID == nil || params.HoldAmount == nil || params.Status != service.BatchImageJobStatusCreated {
		return nil, service.ErrBatchImageBillingHoldFailed
	}
	amount := service.QuantizeUsageBillingAmount(*params.HoldAmount)
	if amount < 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return nil, service.ErrBatchImageBillingHoldFailed
	}
	params.HoldAmount = &amount
	return canvasTx(ctx, r.db, func(tx *sql.Tx) (*service.BatchImageJob, error) {
		key := &service.APIKey{ID: *params.APIKeyID, UserID: params.UserID, TeamID: params.TeamID, GroupID: params.GroupID, TeamKeyHash: params.TeamKeyHash}
		if err := checkTeamMediaAdmission(ctx, tx, r.exposure, key, 0, amount); err != nil {
			return nil, err
		}
		// Keep the sales group for usage even when a composite key routes to Gemini.
		if group, ok := service.CompositeBillingGroupFromContext(ctx); ok {
			params.GroupID = &group.ID
		}
		job, err := createBatchImageJobWithSQL(ctx, tx, params)
		if err != nil {
			return nil, translatePersistenceError(err, nil, service.ErrBatchImageJobExists)
		}
		task := settlementTaskRow{teamID: sqlNullInt(job.TeamID), userID: job.UserID, apiKeyID: *job.APIKeyID}
		hold := canvasHold{Platform: service.PlatformGemini, VideoTaskBillingEffects: service.VideoTaskBillingEffects{BalanceCost: amount, ChargedAt: time.Now().UTC(), WindowSnapshot: map[string]string{}}}
		member, err := reserveTeamMedia(ctx, tx, *job.TeamID, job.UserID, amount, hold.WindowSnapshot)
		if err != nil {
			return nil, err
		}
		hold.TeamHold = &member
		hold.StudioChargeRef = service.StudioChargeRefFromContext(ctx)
		if err := reserveMediaKeyQuota(ctx, tx, &task, amount, &hold); err != nil {
			return nil, err
		}
		effects, err := json.Marshal(hold)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE batch_image_jobs SET team_hold=$1 WHERE id=$2`, effects, job.ID)
		return job, err
	})
}

// The caller has locked and transitioned this job in the same transaction.
func finishTeamBatch(ctx context.Context, q batchImageSQLExecutor, batchID string, capture *service.MarkBatchImageJobSettledParams) error {
	tx, ok := q.(*sql.Tx)
	if !ok {
		return service.ErrBatchImageBillingHoldFailed
	}
	job, err := scanBatchImageJob(tx.QueryRowContext(ctx, batchImageJobSelectSQL+` WHERE batch_id=$1 FOR UPDATE`, batchID))
	if err != nil {
		return err
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT team_hold FROM batch_image_jobs WHERE batch_id=$1`, batchID).Scan(&raw); err != nil {
		return err
	}
	var hold canvasHold
	if err := json.Unmarshal(raw, &hold); err != nil {
		return err
	}
	if job.TeamID == nil || job.GroupID == nil || job.APIKeyID == nil || job.AccountID == nil || job.HoldAmount == nil || hold.TeamHold == nil || hold.BalanceCost != *job.HoldAmount {
		return service.ErrVideoTaskSettlementIntegrity
	}
	var actual float64
	var requestID string
	if capture != nil {
		actual = service.QuantizeUsageBillingAmount(float64(job.SuccessCount) * job.BillableUnitPrice)
		if actual != capture.ActualCost || service.BuildBatchImageSettlementManifestHash(job) != capture.ManifestHash {
			return service.ErrBatchImageSettlementManifestConflict
		}
		requestID = service.BatchImageCaptureRequestID(batchID)
	}
	if err := settleTeamMediaHold(ctx, tx, *job.TeamID, job.UserID, *job.APIKeyID, *hold.TeamHold, hold.WindowSnapshot, *job.HoldAmount, actual, requestID); err != nil {
		return err
	}
	delta := service.QuantizeUsageBillingAmount(*job.HoldAmount - actual)
	reverse := service.VideoTaskBillingEffects{WindowSnapshot: hold.WindowSnapshot}
	if hold.APIKeyQuotaCost > 0 {
		reverse.APIKeyQuotaCost = delta
		hold.APIKeyQuotaCost = actual
	}
	if hold.APIKeyRateLimitCost > 0 {
		reverse.APIKeyRateLimitCost = delta
		hold.APIKeyRateLimitCost = actual
	}
	if err := reverseCapturedEffects(ctx, tx, &settlementTaskRow{apiKeyID: *job.APIKeyID}, &settlementRow{}, reverse, nil, ""); err != nil {
		return err
	}
	if capture == nil {
		return nil
	}
	hold.BalanceCost = actual
	usage := job.SettlementUsageLog(actual, requestID, *job.SettledAt)
	usage.StudioChargeRef = hold.StudioChargeRef
	inserted, err := (&usageLogRepository{}).createSingle(ctx, tx, usage)
	if err != nil {
		return err
	}
	if !inserted {
		return service.ErrVideoTaskSettlementIntegrity
	}
	return saveMediaHoldCharge(ctx, tx, usage, hold, 0, 0)
}
