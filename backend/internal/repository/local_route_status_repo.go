package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type localRouteStatusRepository struct {
	db *sql.DB
}

func NewLocalRouteStatusRepository(db *sql.DB) service.LocalRouteStatusReader {
	return &localRouteStatusRepository{db: db}
}

// 视频用量（request_id 为 video:<task>:charge）在提交时就落库、失败后才退款，由 video_tasks 终态单独统计；
// 全额退款的非视频用量（如上游 200 但未出图）视为一次失败。
var localRouteUsageSQL = `
SELECT ul.group_id, ` + sprintfModel("ul") + ` AS model,
       COUNT(*) FILTER (WHERE NOT refunded),
       COUNT(*) FILTER (WHERE refunded),
       COALESCE(SUM(ul.duration_ms) FILTER (WHERE NOT refunded AND ul.duration_ms > 0), 0),
       COUNT(*) FILTER (WHERE NOT refunded AND ul.duration_ms > 0)
FROM usage_logs ul
CROSS JOIN LATERAL (SELECT COALESCE(ul.refunded_cost, 0) > 0 AND ul.actual_cost - COALESCE(ul.refunded_cost, 0) <= 0 AS refunded) r
WHERE ul.created_at >= $1 AND ul.group_id IS NOT NULL
  AND COALESCE(ul.request_type, 0) <> 4
  AND ` + sprintfModel("ul") + ` IS NOT NULL
  AND COALESCE(ul.request_id, '') NOT LIKE 'video:%'
GROUP BY 1, 2`

var localRouteErrorSQL = `
SELECT DISTINCT ON (COALESCE(NULLIF(e.request_id, ''), 'error:' || e.id::text))
       e.group_id, ` + sprintfModel("e") + `,
       COALESCE(e.error_type, ''), COALESCE(e.error_owner, ''), COALESCE(e.error_source, ''),
       COALESCE(e.status_code, 0), COALESCE(e.upstream_status_code, 0),
       left(CONCAT_WS(' ', e.error_message, e.upstream_error_message, e.upstream_error_detail, e.error_body), 4000)
FROM ops_error_logs e
WHERE e.created_at >= $1 AND e.group_id IS NOT NULL AND NOT e.is_count_tokens
  AND (COALESCE(e.status_code, 0) >= 400 OR e.error_type = 'cyber_policy')
  AND COALESCE(e.error_type, '') NOT IN ('image_output_missing', 'video_task_failed')
  AND ` + sprintfModel("e") + ` IS NOT NULL
ORDER BY COALESCE(NULLIF(e.request_id, ''), 'error:' || e.id::text), e.created_at DESC, e.id DESC`

const localRouteVideoSQL = `
SELECT group_id, lower(TRIM(requested_model)), status, COALESCE(error_message, '')
FROM video_tasks
WHERE COALESCE(completed_at, updated_at) >= $1 AND status IN ('completed', 'failed', 'expired') AND TRIM(requested_model) <> ''
ORDER BY COALESCE(completed_at, updated_at), id`

func sprintfModel(alias string) string {
	return `lower(COALESCE(NULLIF(TRIM(` + alias + `.requested_model), ''), NULLIF(TRIM(` + alias + `.model), '')))`
}

func (r *localRouteStatusRepository) ListLocalRouteActivity(ctx context.Context, since time.Time) (*service.LocalRouteActivity, error) {
	out := &service.LocalRouteActivity{}
	rows, err := r.db.QueryContext(ctx, localRouteUsageSQL, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var u service.LocalRouteUsage
		if err := rows.Scan(&u.GroupID, &u.Model, &u.Success, &u.Failure, &u.DurationSumMs, &u.DurationCount); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out.Usage = append(out.Usage, u)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = r.db.QueryContext(ctx, localRouteErrorSQL, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var e service.LocalRouteError
		if err := rows.Scan(&e.GroupID, &e.Model, &e.Input.ErrorType, &e.Input.ErrorOwner, &e.Input.ErrorSource, &e.Input.StatusCode, &e.Input.UpstreamStatusCode, &e.Input.Message); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out.Errors = append(out.Errors, e)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = r.db.QueryContext(ctx, localRouteVideoSQL, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var v service.LocalRouteVideo
		if err := rows.Scan(&v.GroupID, &v.Model, &v.Status, &v.ErrorMessage); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out.Videos = append(out.Videos, v)
	}
	return out, closeRows(rows)
}

func closeRows(rows *sql.Rows) error {
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	return rows.Close()
}
