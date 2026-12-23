package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type taskLogRepository struct{ db *sql.DB }

func NewTaskLogRepository(db *sql.DB) service.TaskLogRepository {
	return &taskLogRepository{db: db}
}

// shortcut: UNION 后再排序 + OFFSET 分页，深分页会变慢；数据量明显增长后改游标分页。
const taskLogUnionSQL = `(
	SELECT 'video' AS type, t.public_task_id AS task_id, t.platform AS platform, t.requested_model AS model,
		t.status AS raw_status,
  CASE WHEN t.status='completed' THEN 100
   WHEN t.progress<>0 THEN GREATEST(0,LEAST(100,t.progress))
   WHEN jsonb_typeof(t.result_metadata->'progress')='number'
    THEN TRUNC(GREATEST(0::numeric,LEAST(100::numeric,(t.result_metadata->>'progress')::numeric)))::int
   ELSE 0 END AS progress,
  t.created_at AS submitted_at,
  COALESCE(t.completed_at,CASE WHEN t.status IN ('completed','failed','cancelled','expired') THEN t.updated_at END) AS finished_at,
		COALESCE(s.pricing_snapshot->'effective'->>'resolution','') AS resolution,
		COALESCE((s.pricing_snapshot->'effective'->>'seconds')::int,0) AS seconds,
		0 AS item_count, 0 AS success_count, 0 AS fail_count,
		(CASE WHEN s.state='released' THEN 0
			ELSE COALESCE(s.actual_cost_usd - s.refunded_cost_usd, t.billed_usd) END)::float8 AS cost_usd,
		t.prompt AS prompt, COALESCE(t.error_code,'') AS error_code,
		CASE WHEN t.status IN ('failed','expired','cancelled') THEN COALESCE(t.error_message,'') ELSE '' END AS error_message,
		(t.status='completed') AS has_result, COALESCE(NULLIF(BTRIM(t.result_url),''),t.result_metadata->>'result_url','') AS result_url,
		COALESCE(s.state,'') AS settlement_state,
		COALESCE(s.actual_cost_usd,0)::float8 AS actual_cost_usd, COALESCE(s.refunded_cost_usd,0)::float8 AS refunded_cost_usd,
		t.user_id AS user_id, t.user_deleted_at AS user_deleted_at, ''::text AS request_mode,
		CASE WHEN s.id IS NULL THEN t.billed_usd > 0 ELSE s.state IN ('charged','refunded','released') END AS cost_known, NULL::boolean AS cost_estimated,
		COALESCE(s.team_id,(SELECT k.team_id FROM api_keys k WHERE k.id=t.api_key_id)) AS team_id
	FROM video_tasks t LEFT JOIN video_task_settlements s ON s.video_task_id=t.id
 WHERE t.retention_scrubbed_at IS NULL AND
 CASE WHEN t.status IN ('completed','failed','cancelled','expired') THEN COALESCE(t.completed_at,t.updated_at)
 ELSE COALESCE(t.submitted_at,t.created_at)+INTERVAL '24 hours' END > NOW()-INTERVAL '72 hours'
	UNION ALL
	SELECT 'batch_image', j.batch_id, j.provider, j.model,
		j.status,
		CASE WHEN j.item_count>0 THEN LEAST(100,(j.success_count+j.fail_count+j.cancelled_count)*100/j.item_count) ELSE 0 END,
		j.created_at, j.finished_at,
		'', 0,
		j.item_count, j.success_count, j.fail_count,
		COALESCE(j.actual_cost, j.estimated_cost)::float8,
		j.task_name, COALESCE(j.last_error_code,''),
		COALESCE(j.last_error_message,''),
		(j.status='completed' AND j.api_key_id IS NOT NULL), '',
		'',
		0::float8, 0::float8,
		j.user_id, j.user_deleted_at, '',(j.actual_cost IS NOT NULL OR j.estimated_cost > 0), (j.actual_cost IS NULL), j.team_id
	FROM batch_image_jobs j
 WHERE j.retention_scrubbed_at IS NULL AND (j.status NOT IN ('completed','failed','cancelled','output_deleted')
 OR COALESCE(j.finished_at,j.updated_at) > NOW()-INTERVAL '72 hours')
 UNION ALL
 SELECT 'image',i.task_id,i.platform,i.model,
  CASE WHEN i.status='processing' AND i.deadline_at<=NOW() THEN 'expired' ELSE i.status END,
  CASE WHEN i.status='completed' THEN 100 ELSE 0 END,
  i.created_at,COALESCE(i.finished_at,CASE WHEN i.status='processing' AND i.deadline_at<=NOW() THEN i.deadline_at END),
  '',0,i.item_count,i.success_count,CASE WHEN i.status='failed' THEN i.item_count ELSE 0 END,
  COALESCE(b.cost_usd,0)::float8,
  i.prompt,
  CASE WHEN i.status='processing' AND i.deadline_at<=NOW() THEN 'execution_expired' ELSE i.error_code END,
  CASE WHEN i.status='processing' AND i.deadline_at<=NOW() THEN 'Image execution deadline elapsed; execution may have been interrupted.' ELSE i.error_message END,
  (i.success_count>0),'','',0::float8,0::float8,i.user_id,NULL::timestamptz,i.request_mode,(b.cost_usd IS NOT NULL),NULL::boolean,i.team_id
 FROM image_task_logs i
 LEFT JOIN LATERAL (
  SELECT u.actual_cost-COALESCE(u.refunded_cost,0) AS cost_usd
  FROM usage_logs u WHERE i.request_id<>'' AND u.request_id=i.request_id AND u.api_key_id=i.api_key_id
  ORDER BY u.id DESC LIMIT 1
 ) b ON TRUE
 WHERE COALESCE(i.finished_at,i.deadline_at) > NOW()-INTERVAL '72 hours'
	 UNION ALL
	` + canvasVideoTaskLogSQL + `
) x`

const taskLogViewerScopeSQL = `((x.team_id IS NULL AND x.user_id = $%[1]d) OR EXISTS (
			SELECT 1 FROM team_members tm JOIN teams t ON t.id = tm.team_id
			WHERE tm.team_id = x.team_id AND tm.user_id = $%[1]d
			  AND tm.status = 'active' AND tm.deleted_at IS NULL AND t.status = 'active' AND t.deleted_at IS NULL
			  AND (t.owner_user_id = tm.user_id OR x.user_id = tm.user_id)
			  AND EXISTS (SELECT 1 FROM settings WHERE key = 'teams_enabled' AND value = 'true')
		))`

func taskLogWhere(f service.TaskLogFilter) (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, arg any) {
		args = append(args, arg)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if f.ViewerID > 0 {
		add(taskLogViewerScopeSQL, f.ViewerID)
	} else if f.UserID > 0 {
		add("x.user_id = $%d", f.UserID)
	}
	if f.ExcludeUserDeleted {
		conds = append(conds, "x.user_deleted_at IS NULL")
	}
	if f.Type != "" {
		add("x.type = $%d", f.Type)
	}
	if f.Platform != "" {
		add("x.platform = $%d", f.Platform)
	}
	if f.TaskID != "" {
		add("x.task_id = $%d", f.TaskID)
	}
	if f.Start != nil {
		add("x.submitted_at >= $%d", *f.Start)
	}
	if f.End != nil {
		add("x.submitted_at < $%d", *f.End)
	}
	if f.Status != "" {
		args = append(args,
			pq.Array(service.TaskLogRawStatuses(service.TaskLogTypeVideo, f.Status)),
			pq.Array(service.TaskLogRawStatuses(service.TaskLogTypeBatchImage, f.Status)),
			pq.Array(service.TaskLogRawStatuses(service.TaskLogTypeImage, f.Status)))
		conds = append(conds, fmt.Sprintf(
			"((x.type='video' AND x.raw_status = ANY($%d)) OR (x.type='batch_image' AND x.raw_status = ANY($%d)) OR (x.type='image' AND x.raw_status = ANY($%d)))",
			len(args)-2, len(args)-1, len(args)))
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (r *taskLogRepository) AdminVideoDiagnostics(ctx context.Context, taskID string) (*service.VideoTaskDiagnostics, error) {
	if !strings.HasPrefix(taskID, "task_") || strings.HasPrefix(taskID, "task_canvas_") {
		return nil, service.ErrVideoTaskNotFound
	}
	// Same retention window as the video branch of taskLogUnionSQL. Bound both
	// bytea columns before reading them, including tasks with inline media.
	cutoff := time.Now().UTC().Add(-service.MediaRetention)
	var task service.VideoTask
	err := r.db.QueryRowContext(ctx, `SELECT public_task_id,status,COALESCE(provider_status,''),COALESCE(error_message,''),
		substr(request_body,1,$1),
		CASE WHEN status IN ('failed','expired') AND COALESCE(provider_status,'') <> 'local_timeout'
			AND length(upstream_response_body) < $1 THEN upstream_response_body END
		FROM video_tasks WHERE public_task_id=$2 AND retention_scrubbed_at IS NULL AND
		CASE WHEN status IN ('completed','failed','cancelled','expired') THEN COALESCE(completed_at,updated_at) > $3
		ELSE COALESCE(submitted_at,created_at) > $4 END`,
		service.VideoDiagnosticsReadLimit+1, taskID, cutoff, cutoff.Add(-24*time.Hour)).
		Scan(&task.PublicTaskID, &task.Status, &task.ProviderStatus, &task.ErrorMessage, &task.RequestBody, &task.ResponseBody)
	if err == sql.ErrNoRows {
		return nil, service.ErrVideoTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	return service.NewVideoTaskDiagnostics(&task), nil
}

func (r *taskLogRepository) VisibleSubmitter(ctx context.Context, viewerID int64, taskType, taskID string) (int64, error) {
	if viewerID <= 0 || taskType == "" || taskID == "" {
		return 0, nil
	}
	where, args := taskLogWhere(service.TaskLogFilter{ViewerID: viewerID, Type: taskType, TaskID: taskID, ExcludeUserDeleted: true})
	var submitter int64
	err := r.db.QueryRowContext(ctx, `SELECT x.user_id FROM `+taskLogUnionSQL+where, args...).Scan(&submitter)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return submitter, err
}

func (r *taskLogRepository) List(ctx context.Context, params pagination.PaginationParams, filter service.TaskLogFilter) ([]service.TaskLog, *pagination.PaginationResult, error) {
	where, args := taskLogWhere(filter)

	var total int64
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+taskLogUnionSQL+where, args...).Scan(&total); err != nil {
		return nil, nil, err
	}

	// Only failed or expired tasks on the current page need a response lookup. The
	// private bytes never become fields of the list response.
	query := `SELECT x.type,x.task_id,x.platform,x.model,x.raw_status,x.progress,x.submitted_at,x.finished_at,
		x.resolution,x.seconds,x.item_count,x.success_count,x.fail_count,x.cost_usd,x.prompt,x.error_code,x.error_message,
		x.has_result,x.result_url,x.settlement_state,x.actual_cost_usd,x.refunded_cost_usd,x.user_id,COALESCE(u.email,''),x.request_mode,x.cost_known,x.cost_estimated,
		CASE WHEN x.type='video' AND x.raw_status IN ('failed','expired') AND lower(btrim(x.error_message))='[redacted]'
			THEN (SELECT v.upstream_response_body FROM video_tasks v
				WHERE v.public_task_id=x.task_id AND v.user_id=x.user_id AND v.retention_scrubbed_at IS NULL
				AND v.provider_status IS DISTINCT FROM 'local_timeout' AND length(v.upstream_response_body) <= $` + fmt.Sprint(len(args)+3) + `)
		WHEN x.type='image' AND x.raw_status='failed' THEN
			(SELECT i.upstream_response_body FROM image_task_logs i WHERE i.task_id=x.task_id AND i.user_id=x.user_id
			 AND NOT i.upstream_response_body_truncated AND length(i.upstream_response_body) <= 65536
			 -- Older rows may hold a previous account's response. Only recover
			 -- errors whose final gateway summary matches the HTTP failure.
			 AND CASE lower(btrim(i.error_message))
				WHEN 'upstream rate limit exceeded, please retry later' THEN i.upstream_status_code=429
				WHEN 'upstream service temporarily unavailable' THEN i.upstream_status_code IN (500,502,503,504)
				WHEN 'upstream service overloaded, please retry later' THEN i.upstream_status_code=529
				ELSE false END) END,
		CASE WHEN x.type='batch_image' AND (x.raw_status='failed' OR (x.raw_status IN ('completed','output_deleted') AND x.fail_count>0))
			THEN ARRAY(SELECT i.error_message FROM batch_image_items i
				WHERE i.job_id=x.task_id AND i.status='failed' AND NULLIF(btrim(i.error_message),'') IS NOT NULL
				ORDER BY i.id) END
		FROM ` + taskLogUnionSQL + ` LEFT JOIN users u ON u.id=x.user_id` + where +
		fmt.Sprintf(" ORDER BY x.submitted_at DESC, x.task_id DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	rows, err := r.db.QueryContext(ctx, query, append(args, params.Limit(), params.Offset(), service.VideoDiagnosticsReadLimit)...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	items := make([]service.TaskLog, 0, params.Limit())
	for rows.Next() {
		var item service.TaskLog
		var finishedAt sql.NullTime
		var failureResponse []byte
		var failedItems pq.StringArray
		if err := rows.Scan(&item.Type, &item.TaskID, &item.Platform, &item.Model, &item.RawStatus, &item.Progress, &item.SubmittedAt, &finishedAt,
			&item.Resolution, &item.Seconds, &item.ItemCount, &item.SuccessCount, &item.FailCount, &item.CostUSD, &item.Prompt, &item.ErrorCode, &item.ErrorMessage,
			&item.HasResult, &item.ResultURL, &item.SettlementState, &item.ActualCostUSD, &item.RefundedCostUSD, &item.UserID, &item.UserEmail, &item.RequestMode, &item.CostKnown, &item.CostEstimated, &failureResponse, &failedItems); err != nil {
			return nil, nil, err
		}
		if item.Type == service.TaskLogTypeBatchImage && len(failedItems) > 0 {
			item.ErrorMessage = service.BatchImageFailureMessage(item.RawStatus, item.ErrorMessage, failedItems)
		} else if item.Type == service.TaskLogTypeImage && len(failureResponse) > 0 {
			item.ErrorMessage = service.ImageTaskFailureMessage(item.ErrorMessage, failureResponse)
		} else if len(failureResponse) > 0 {
			item.ErrorMessage = service.VideoTaskFailureMessage(service.VideoTaskStatus(item.RawStatus), "", item.ErrorMessage, failureResponse)
		}
		if finishedAt.Valid {
			item.FinishedAt = &finishedAt.Time
		}
		item.Status = service.TaskLogStatus(item.Type, item.RawStatus)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return items, paginationResultFromTotal(total, params), nil
}
