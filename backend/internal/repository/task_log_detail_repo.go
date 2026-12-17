package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *taskLogRepository) Detail(ctx context.Context, viewerID int64, taskType, taskID string) (*service.TaskLogDetail, error) {
	if taskType == service.TaskLogTypeImage {
		return r.imageDetail(ctx, viewerID, taskID)
	}
	if taskType != service.TaskLogTypeVideo || taskID == "" || strings.HasPrefix(taskID, "task_canvas_") {
		return nil, service.ErrVideoTaskNotFound
	}
	cutoff := time.Now().UTC().Add(-service.MediaRetention)
	var detail service.TaskLogDetail
	var model string
	var body, snapshot []byte
	var billingType *int8
	var team bool
	// A release leaves actual_cost_usd unchanged. Only a capture or refund
	// makes that column authoritative for the net customer charge.
	err := r.db.QueryRowContext(ctx, `SELECT x.public_task_id,x.requested_model,substr(x.request_body,1,$1),
		substr(CAST(x.pricing_snapshot AS TEXT),1,65536),x.billing_type,x.team_billed,
		x.gross_cost_usd,e.amount_usd,
		CASE WHEN x.state IN ('charged','refunded') THEN x.actual_cost_usd-x.refunded_cost_usd
			WHEN x.state='released' THEN 0 END
	FROM (
		SELECT t.public_task_id,t.requested_model,t.request_body,t.user_id,t.user_deleted_at,COALESCE(s.team_id,k.team_id) AS team_id,
			s.id AS settlement_id,s.pricing_snapshot,s.billing_type,s.team_id IS NOT NULL AS team_billed,
			s.state,s.gross_cost_usd,s.actual_cost_usd,s.refunded_cost_usd
		FROM video_tasks t
		LEFT JOIN video_task_settlements s ON s.video_task_id=t.id
		LEFT JOIN api_keys k ON k.id=t.api_key_id
		WHERE t.public_task_id=$2 AND t.retention_scrubbed_at IS NULL AND
			CASE WHEN t.status IN ('completed','failed','cancelled','expired') THEN COALESCE(t.completed_at,t.updated_at)>$3
			ELSE COALESCE(t.submitted_at,t.created_at)>$4 END
	) x LEFT JOIN video_task_settlement_events e ON e.settlement_id=x.settlement_id AND e.event_type='reserve'
	WHERE CAST($5 AS BIGINT)=0 OR (x.user_deleted_at IS NULL AND `+fmt.Sprintf(taskLogViewerScopeSQL, 5)+`)`,
		service.VideoDiagnosticsReadLimit+1, taskID, cutoff, cutoff.Add(-24*time.Hour), viewerID).
		Scan(&detail.TaskID, &model, &body, &snapshot, &billingType, &team,
			&detail.Billing.GrossCostUSD, &detail.Billing.InitialCostUSD, &detail.Billing.FinalCostUSD)
	if err == sql.ErrNoRows {
		return nil, service.ErrVideoTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	detail.Billing.BillingSource = service.TaskLogBillingSource(team, billingType)
	detail.SetVideoParameters(model, body, snapshot)
	return &detail, nil
}

func (r *taskLogRepository) imageDetail(ctx context.Context, viewerID int64, taskID string) (*service.TaskLogDetail, error) {
	if taskID == "" {
		return nil, service.ErrImageTaskNotFound
	}
	var detail service.TaskLogDetail
	var body []byte
	var inputSize string
	var billingType *int8
	var team bool
	err := r.db.QueryRowContext(ctx, `SELECT x.task_id,
		CASE WHEN NOT x.request_body_truncated THEN substr(x.request_body,1,$1) END,
		COALESCE(u.image_input_size,''),COALESCE(u.billing_mode,''),u.billing_type,u.team_id IS NOT NULL,
		u.rate_multiplier,u.total_cost,
		CASE WHEN x.status IN ('completed','failed') AND u.refund_status IN ('none','refunded')
			THEN u.actual_cost-COALESCE(u.refunded_cost,0) END
	FROM image_task_logs x
	LEFT JOIN usage_logs u ON x.request_id<>'' AND u.request_id=x.request_id AND u.api_key_id=x.api_key_id
		AND u.user_id=x.user_id AND u.team_id IS NOT DISTINCT FROM x.team_id AND u.video_count=0
		AND COALESCE(u.billing_mode,'') NOT IN ('video','video_reference')
	WHERE x.task_id=$2 AND COALESCE(x.finished_at,x.deadline_at)>$3
		AND (CAST($4 AS BIGINT)=0 OR `+fmt.Sprintf(taskLogViewerScopeSQL, 4)+`)
	ORDER BY u.id DESC LIMIT 1`,
		service.ImageTaskLogDiagnosticsReadLimit+1, taskID, time.Now().UTC().Add(-service.MediaRetention), viewerID).
		Scan(&detail.TaskID, &body, &inputSize, &detail.Billing.BillingMode, &billingType, &team,
			&detail.Billing.RateMultiplier, &detail.Billing.GrossCostUSD, &detail.Billing.FinalCostUSD)
	if err == sql.ErrNoRows {
		return nil, service.ErrImageTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	detail.Billing.BillingSource = service.TaskLogBillingSource(team, billingType)
	detail.SetImageParameters(inputSize, body)
	return &detail, nil
}
