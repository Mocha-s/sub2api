package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const canvasVideoTaskLogSQL = `SELECT 'video' AS type, j.id AS task_id, 'openai' AS platform, q.model,
	` + canvasJobStatus + ` AS raw_status, ` + canvasJobProgress + ` AS progress, j.created_at AS submitted_at,
	CASE WHEN j.status IN ('succeeded','failed') THEN COALESCE(a.updated_at,j.next_run_at) END AS finished_at,
	COALESCE(c.candidate#>>'{Sale,resolution}',c.candidate#>>'{Quote,effective,resolution}','') AS resolution,
	COALESCE((c.candidate#>>'{Sale,seconds}')::int,(c.candidate#>>'{Quote,effective,seconds}')::int,0) AS seconds,
	0 AS item_count, 0 AS success_count, 0 AS fail_count,
	(COALESCE(u.actual_cost,0)-COALESCE(u.refunded_cost,0))::float8 AS cost_usd,
	COALESCE(c.candidate#>>'{Payload,prompt}','') AS prompt,
	CASE WHEN j.status='failed' THEN 'generation_failed' ELSE '' END AS error_code,
	CASE WHEN j.status='failed' THEN 'Video generation did not complete' ELSE '' END AS error_message,
	(j.status='succeeded' AND a.status='succeeded' AND COALESCE(a.provider_id,'')<>'') AS has_result,
	'' AS result_url, '' AS settlement_state, COALESCE(u.actual_cost,0)::float8 AS actual_cost_usd,
	COALESCE(u.refunded_cost,0)::float8 AS refunded_cost_usd, q.user_id, NULL::timestamptz AS user_deleted_at,
	'' AS request_mode, (u.actual_cost IS NOT NULL) AS cost_known, NULL::boolean AS cost_estimated, q.team_id
	` + canvasJobFrom + `
	CROSS JOIN LATERAL (SELECT q.candidates->(j.attempt-1) AS candidate) c
	LEFT JOIN usage_logs u ON u.api_key_id=q.api_key_id AND u.request_id='video:'||j.id||':charge'
	WHERE q.team_id IS NOT NULL AND
	CASE WHEN j.status IN ('succeeded','failed') THEN COALESCE(a.updated_at,j.next_run_at) ELSE j.deadline END > NOW()-INTERVAL '72 hours'`

// The log handler supplies the authorized row's submitter, or zero for a platform administrator.
func (r *canvasVideoRepository) TaskLogScope(ctx context.Context, submitterID int64, taskID string) (service.CanvasVideoScope, error) {
	var s service.CanvasVideoScope
	err := r.db.QueryRowContext(ctx, `SELECT q.user_id,q.api_key_id,q.sales_group_id,q.channel_id,q.team_id
		FROM canvas_video_jobs j JOIN canvas_video_quotes q ON q.id=j.quote_id
		WHERE j.id=$1 AND q.team_id IS NOT NULL AND ($2::bigint=0 OR q.user_id=$2)`, taskID, submitterID).
		Scan(&s.UserID, &s.APIKeyID, &s.SalesGroupID, &s.ChannelID, &s.TeamID)
	if errors.Is(err, sql.ErrNoRows) {
		return s, service.ErrCanvasVideoNotFound
	}
	return s, err
}
