package repository

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const (
	imageTaskLogBinaryItemThreshold = 1 << 20
	imageTaskLogJSONMaxBytes        = 65 << 20
)

type imageTaskLogRepository struct{ db *sql.DB }

func NewImageTaskLogRepository(db *sql.DB) service.ImageTaskLogRepository {
	return &imageTaskLogRepository{db: db}
}

func imageTaskLogInlineResults(results []service.ImageTaskLogResult) []service.ImageTaskLogResult {
	inline := make([]service.ImageTaskLogResult, len(results))
	copy(inline, results)
	jsonBytes := int64(2)
	for i, result := range inline {
		if len(result.Data) > imageTaskLogBinaryItemThreshold {
			inline[i].Data = nil
		}
		// Upper bound for jsonb::text, including keys, spaces and escaped content types.
		jsonBytes += 40 + 6*int64(len(result.ContentType)) + int64(base64.StdEncoding.EncodedLen(len(inline[i].Data)))
	}
	if jsonBytes > imageTaskLogJSONMaxBytes {
		for i := range inline {
			inline[i].Data = nil
		}
	}
	return inline
}

func (r *imageTaskLogRepository) Save(ctx context.Context, e *service.ImageTaskLogEntry) error {
	inline := imageTaskLogInlineResults(e.Results)
	results, err := json.Marshal(inline)
	if err != nil {
		return err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var taskID string
	err = tx.QueryRowContext(ctx, `INSERT INTO image_task_logs
 (task_id,user_id,api_key_id,request_id,request_mode,platform,model,prompt,status,item_count,success_count,error_code,error_message,results,created_at,finished_at,deadline_at,team_id,
  request_body,request_body_truncated,upstream_response_body,upstream_response_body_truncated,upstream_status_code)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,$15,$16,$17,$18,$19,$20,$21,$22,$23
 WHERE $17::timestamptz>NOW()-INTERVAL '72 hours' AND COALESCE($16::timestamptz,$17::timestamptz)>NOW()-INTERVAL '72 hours'
 ON CONFLICT (task_id) DO UPDATE SET
 request_id=EXCLUDED.request_id,platform=EXCLUDED.platform,model=EXCLUDED.model,prompt=EXCLUDED.prompt,
 status=EXCLUDED.status,item_count=EXCLUDED.item_count,success_count=EXCLUDED.success_count,
 error_code=EXCLUDED.error_code,error_message=EXCLUDED.error_message,results=EXCLUDED.results,finished_at=EXCLUDED.finished_at,
 request_body=COALESCE(EXCLUDED.request_body,image_task_logs.request_body),request_body_truncated=EXCLUDED.request_body_truncated,
 upstream_response_body=COALESCE(EXCLUDED.upstream_response_body,image_task_logs.upstream_response_body),
	upstream_response_body_truncated=EXCLUDED.upstream_response_body_truncated,
	upstream_status_code=CASE WHEN EXCLUDED.upstream_status_code>0 THEN EXCLUDED.upstream_status_code ELSE image_task_logs.upstream_status_code END
 WHERE image_task_logs.status='processing' AND image_task_logs.deadline_at>NOW()-INTERVAL '72 hours'
 RETURNING task_id`,
		e.TaskID, e.UserID, e.APIKeyID, e.RequestID, e.RequestMode, e.Platform, e.Model, e.Prompt, e.Status, e.ItemCount, e.SuccessCount,
		e.ErrorCode, e.ErrorMessage, results, e.CreatedAt, e.FinishedAt, e.DeadlineAt, e.TeamID,
		nullableImageTaskLogBody(e.RequestBody), e.RequestBodyTruncated,
		nullableImageTaskLogBody(e.UpstreamResponseBody), e.UpstreamResponseBodyTruncated, e.UpstreamStatusCode).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM image_task_log_results WHERE task_id=$1`, taskID); err != nil {
		return err
	}
	for i, result := range e.Results {
		if len(result.Data) == 0 || inline[i].Data != nil {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO image_task_log_results(task_id,result_index,data) VALUES($1,$2,$3)`, taskID, i, result.Data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func nullableImageTaskLogBody(body []byte) []byte {
	if len(body) == 0 {
		return nil
	}
	return body
}

func (r *imageTaskLogRepository) Get(ctx context.Context, id string, userID int64, index int) (*service.ImageTaskLogEntry, error) {
	if index < 0 {
		return nil, service.ErrImageTaskNotFound
	}
	var e service.ImageTaskLogEntry
	var results []byte
	var binaryData []byte
	err := r.db.QueryRowContext(ctx, `SELECT x.task_id,x.user_id,
	 CASE WHEN x.status='processing' AND x.deadline_at<=NOW() THEN 'expired' ELSE x.status END,
	 COALESCE(x.results->$3::int,'null'::jsonb),b.data
	 FROM image_task_logs x
	 LEFT JOIN image_task_log_results b ON b.task_id=x.task_id AND b.result_index=$3
	 WHERE x.task_id=$1 AND ($2::bigint=0 OR `+fmt.Sprintf(taskLogViewerScopeSQL, 2)+`)
	 AND COALESCE(x.finished_at,x.deadline_at) > NOW()-INTERVAL '72 hours'`, id, userID, index).Scan(&e.TaskID, &e.UserID, &e.Status, &results, &binaryData)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrImageTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	var image *service.ImageTaskLogResult
	if err = json.Unmarshal(results, &image); err != nil {
		return nil, err
	}
	if image != nil {
		if binaryData != nil {
			image.Data = binaryData
		}
		e.Results = []service.ImageTaskLogResult{*image}
	}
	return &e, nil
}

func (r *imageTaskLogRepository) AdminDiagnostics(ctx context.Context, id string) (*service.ImageTaskLogEntry, error) {
	if strings.TrimSpace(id) == "" {
		return nil, service.ErrImageTaskNotFound
	}
	var e service.ImageTaskLogEntry
	err := r.db.QueryRowContext(ctx, `SELECT task_id,request_body,request_body_truncated,
		upstream_response_body,upstream_response_body_truncated,upstream_status_code
		FROM image_task_logs WHERE task_id=$1 AND COALESCE(finished_at,deadline_at)>NOW()-INTERVAL '72 hours'`, id).
		Scan(&e.TaskID, &e.RequestBody, &e.RequestBodyTruncated, &e.UpstreamResponseBody, &e.UpstreamResponseBodyTruncated, &e.UpstreamStatusCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrImageTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}
