//go:build integration

package repository

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
)

func TestTaskLogRepositoryLegacyVideoMetadata(t *testing.T) {
	ctx := context.Background()
	f := newVideoSettlementFixture(t, false, false)
	repo := NewTaskLogRepository(integrationDB)
	for _, tc := range []struct {
		status, metadata string
		want             int
	}{
		{"in_progress", `{"progress":42.9,"result_url":"https://cdn.example/old.mp4"}`, 42},
		{"in_progress", `{"progress":1e30}`, 100},
		{"in_progress", `{"progress":-2}`, 0},
		{"in_progress", `{"progress":"garbage"}`, 0},
		{"completed", `{"progress":0,"result_url":"https://cdn.example/old.mp4"}`, 100},
	} {
		_, err := integrationDB.ExecContext(ctx, `UPDATE video_tasks SET status=$2,progress=0,result_url=NULL,result_metadata=$3::jsonb,completed_at=NULL WHERE public_task_id=$1`, f.publicID, tc.status, tc.metadata)
		require.NoError(t, err)
		rows, _, err := repo.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 10}, service.TaskLogFilter{TaskID: f.publicID})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, tc.want, rows[0].Progress)
		if tc.status == "completed" {
			require.Equal(t, "https://cdn.example/old.mp4", rows[0].ResultURL)
			require.NotNil(t, rows[0].FinishedAt)
		}
	}
}

func TestTaskLogRepositoryImageUnionAndExpiry(t *testing.T) {
	ctx := context.Background()
	f := newVideoSettlementFixture(t, false, false)
	id := "img_" + uuid.NewString()
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO image_task_logs
 (task_id,user_id,api_key_id,request_mode,platform,model,prompt,status,item_count,created_at,deadline_at)
 VALUES ($1,$2,$3,'async','openai','gpt-image-1','draw cat','processing',2,NOW()+INTERVAL '1 second',NOW()+INTERVAL '30 minutes')`, id, f.userID, f.apiKeyID)
	require.NoError(t, err)
	repo := NewTaskLogRepository(integrationDB)
	params := pagination.PaginationParams{Page: 1, PageSize: 10}
	rows, page, err := repo.List(ctx, params, service.TaskLogFilter{UserID: f.userID})
	require.NoError(t, err)
	require.EqualValues(t, 2, page.Total)
	require.Equal(t, id, rows[0].TaskID)
	require.Equal(t, "image", rows[0].Type)
	require.Equal(t, "async", rows[0].RequestMode)
	require.Equal(t, "running", rows[0].Status)
	require.Equal(t, 2, rows[0].ItemCount)
	require.False(t, rows[0].HasResult)
	require.NotNil(t, rows[0].CostKnown)
	require.False(t, *rows[0].CostKnown)
	rows, _, err = repo.List(ctx, params, service.TaskLogFilter{UserID: f.userID + 999, Type: "image"})
	require.NoError(t, err)
	require.Empty(t, rows)
	_, err = integrationDB.ExecContext(ctx, `UPDATE image_task_logs SET deadline_at=NOW()-INTERVAL '1 minute' WHERE task_id=$1`, id)
	require.NoError(t, err)
	rows, _, err = repo.List(ctx, params, service.TaskLogFilter{UserID: f.userID, Type: "image", Status: "expired"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].FinishedAt)
	require.True(t, rows[0].FinishedAt.Before(time.Now()))
	require.Equal(t, "execution_expired", rows[0].ErrorCode)
}

func TestImageTaskLogRepositoryRetainsResultsOwnershipAndBilling(t *testing.T) {
	ctx := context.Background()
	f := newVideoSettlementFixture(t, false, true)
	repo := NewImageTaskLogRepository(integrationDB)
	e := &service.ImageTaskLogEntry{TaskID: "img_" + uuid.NewString(), UserID: f.userID, APIKeyID: f.apiKeyID, RequestMode: "sync",
		Platform: "openai", Model: "gpt-image-1", Prompt: "cat", Status: "processing", ItemCount: 2, CreatedAt: time.Now(), DeadlineAt: time.Now().Add(time.Minute)}
	require.NoError(t, repo.Save(ctx, e))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT request_id FROM usage_logs WHERE id=$1`, f.usageLogID).Scan(&e.RequestID))
	_, err := integrationDB.ExecContext(ctx, `UPDATE usage_logs SET actual_cost=2,refunded_cost=0.5,refunded_at=NOW() WHERE id=$1`, f.usageLogID)
	require.NoError(t, err)
	now := time.Now()
	e.FinishedAt = &now
	e.Status = "completed"
	e.SuccessCount = 1
	e.Results = []service.ImageTaskLogResult{{Data: []byte("image bytes"), ContentType: "image/png"}, {Data: []byte("second image"), ContentType: "image/png"}}
	e.SuccessCount = 2
	require.NoError(t, repo.Save(ctx, e))
	// Metadata cannot accidentally reset a terminal record when a late running write arrives.
	e.Status = "processing"
	require.NoError(t, repo.Save(ctx, e))
	saved, err := repo.Get(ctx, e.TaskID, e.UserID, 0)
	require.NoError(t, err)
	require.Equal(t, "completed", saved.Status)
	require.Equal(t, []byte("image bytes"), saved.Results[0].Data)
	require.Len(t, saved.Results, 1)
	selected, err := repo.Get(ctx, e.TaskID, e.UserID, 1)
	require.NoError(t, err)
	require.Len(t, selected.Results, 1)
	require.Equal(t, []byte("second image"), selected.Results[0].Data)
	selected, err = repo.Get(ctx, e.TaskID, e.UserID, 2)
	require.NoError(t, err)
	require.Empty(t, selected.Results)
	_, err = repo.Get(ctx, e.TaskID, e.UserID, -1)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	_, err = repo.Get(ctx, e.TaskID, e.UserID+1, 0)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	saved, err = repo.Get(ctx, e.TaskID, 0, 0)
	require.NoError(t, err)
	require.Equal(t, e.UserID, saved.UserID)
	rows, _, err := NewTaskLogRepository(integrationDB).List(ctx, pagination.PaginationParams{Page: 1, PageSize: 10}, service.TaskLogFilter{Type: "image", TaskID: e.TaskID, Status: "succeeded"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].HasResult)
	require.Equal(t, 2, rows[0].SuccessCount)
	require.Equal(t, 1.5, rows[0].CostUSD)
	require.NotNil(t, rows[0].CostKnown)
	require.True(t, *rows[0].CostKnown)
	detail, err := NewTaskLogRepository(integrationDB).Detail(ctx, f.userID, service.TaskLogTypeImage, e.TaskID)
	require.NoError(t, err)
	require.Equal(t, new(1.5), detail.Billing.FinalCostUSD)
	require.Nil(t, detail.Billing.InitialCostUSD)
	require.Nil(t, detail.Request.ImageCount)
}

func TestImageTaskLogRepositoryLargeResult(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 96 MiB PNG to PostgreSQL")
	}
	ctx := t.Context()
	f := newVideoSettlementFixture(t, false, false)
	repo := NewImageTaskLogRepository(integrationDB)
	logs := service.NewImageTaskLogService(repo, nil)
	t.Cleanup(logs.Stop)
	now := time.Now()
	e := &service.ImageTaskLogEntry{TaskID: "img_" + uuid.NewString(), UserID: f.userID, APIKeyID: f.apiKeyID, RequestMode: "sync",
		Status: "processing", ItemCount: 2, CreatedAt: now, DeadlineAt: now.Add(time.Hour)}
	require.NoError(t, repo.Save(ctx, e))
	// 复用一行像素构造真实 8K PNG，使测试的输入内存与图像高度无关。
	row := make([]byte, 8192*4)
	for i := 3; i < len(row); i += 4 {
		row[i] = 255
	}
	var buf bytes.Buffer
	buf.Grow(97 << 20)
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(&buf, &image.RGBA{Pix: row, Rect: image.Rect(0, 0, 8192, 4096)}))
	data := buf.Bytes()
	require.Greater(t, base64.StdEncoding.EncodedLen(len(data)), 128<<20)
	e.Status, e.SuccessCount, e.FinishedAt = "completed", 2, &now
	e.Results = []service.ImageTaskLogResult{{Data: data, ContentType: "image/png"}, {Data: []byte("GIF89asmall"), ContentType: "image/gif"}}
	require.NoError(t, repo.Save(ctx, e))

	// Reapplying the migration on populated tables must preserve the saved bytes.
	ddl, err := migrations.FS.ReadFile("266_image_task_log_results.sql")
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, string(ddl))
	require.NoError(t, err)
	e.Status, e.Results = "failed", nil
	require.NoError(t, repo.Save(ctx, e))
	var metadata string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT results::text FROM image_task_logs WHERE task_id=$1`, e.TaskID).Scan(&metadata))
	require.JSONEq(t, `[{"content_type":"image/png"},{"data":"R0lGODlhc21hbGw=","content_type":"image/gif"}]`, metadata)
	body, contentType, err := logs.Content(ctx, e.UserID, e.TaskID, 0)
	require.NoError(t, err)
	require.Equal(t, "image/png", contentType)
	require.True(t, bytes.Equal(body, data), "downloaded bytes differ")
	body, _, err = logs.Content(ctx, e.UserID, e.TaskID, 1)
	require.NoError(t, err)
	require.Equal(t, []byte("GIF89asmall"), body)
	_, _, err = logs.Content(ctx, f.userID+1, e.TaskID, 0)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)

	old := now.Add(-73 * time.Hour)
	_, err = integrationDB.ExecContext(ctx, `UPDATE image_task_logs SET finished_at=$2,deadline_at=$2 WHERE task_id=$1`, e.TaskID, old)
	require.NoError(t, err)
	_, _, err = logs.Content(ctx, e.UserID, e.TaskID, 0)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	require.NoError(t, repo.(*imageTaskLogRepository).CleanupExpired(ctx, now, 100))
	e.FinishedAt, e.DeadlineAt, e.Results = &now, old, []service.ImageTaskLogResult{{Data: data}}
	require.NoError(t, repo.Save(ctx, e))
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM image_task_log_results WHERE task_id=$1`, e.TaskID).Scan(&count))
	require.Zero(t, count)
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM image_task_logs WHERE task_id=$1`, e.TaskID).Scan(&count))
	require.Zero(t, count)
}

func TestTaskLogDetailVideoSettlement(t *testing.T) {
	ctx := t.Context()
	settlements := NewVideoTaskSettlementRepository(testEntClient(t), integrationDB)
	logs := NewTaskLogRepository(integrationDB)
	reserve := func() videoSettlementFixture {
		t.Helper()
		f := newVideoSettlementFixture(t, false, false)
		_, err := settlements.Reserve(ctx, &service.VideoTaskSettlementReserveCommand{
			PublicTaskID: f.publicID, BillingType: service.BillingTypeBalance,
			GrossCostUSD: 4, ActualCostUSD: 2, AccountCostUSD: 1,
			Effects: service.VideoTaskBillingEffects{BalanceCost: 2},
		})
		require.NoError(t, err)
		return f
	}
	check := func(f videoSettlementFixture, final *float64) {
		t.Helper()
		detail, err := logs.Detail(ctx, f.userID, service.TaskLogTypeVideo, f.publicID)
		require.NoError(t, err)
		require.Equal(t, service.TaskLogBilling{
			BillingSource: "balance", GrossCostUSD: new(4.0), InitialCostUSD: new(2.0), FinalCostUSD: final,
		}, detail.Billing)
		rows, _, err := logs.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 1}, service.TaskLogFilter{ViewerID: f.userID, TaskID: f.publicID})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, new(final != nil), rows[0].CostKnown)
		if final != nil {
			require.Equal(t, *final, rows[0].CostUSD)
		}
	}
	f := reserve()
	check(f, nil)
	markVideoTaskProviderAccepted(t, f.publicID)
	_, err := settlements.Capture(ctx, &service.VideoTaskSettlementCaptureCommand{PublicTaskID: f.publicID})
	require.NoError(t, err)
	check(f, new(2.0))
	_, err = integrationDB.ExecContext(ctx, `UPDATE video_tasks SET status='failed' WHERE public_task_id=$1`, f.publicID)
	require.NoError(t, err)
	_, err = settlements.RefundFailed(ctx, &service.VideoTaskSettlementRefundCommand{PublicTaskID: f.publicID, Reason: "failed"})
	require.NoError(t, err)
	check(f, new(0.0))

	released := reserve()
	_, err = settlements.Release(ctx, &service.VideoTaskSettlementReleaseCommand{PublicTaskID: released.publicID})
	require.NoError(t, err)
	check(released, new(0.0))
}

func TestTaskLogTeamVisibilityAndResults(t *testing.T) {
	ctx := t.Context()
	owner := newVideoSettlementFixture(t, false, false)
	member := newVideoSettlementFixture(t, false, false)
	other := newVideoSettlementFixture(t, false, false)
	team, _, err := NewTeamRepository(integrationDB).CreateTeamAtomic(ctx, service.TeamCreateInput{
		OwnerUserID: owner.userID, Name: "Task logs", MaxMembers: 3, MaxAPIKeys: 3, MaxOwnedTeams: 1,
	})
	require.NoError(t, err)
	settings := NewSettingRepository(integrationEntClient)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "true"))
	t.Cleanup(func() { _ = settings.Delete(context.Background(), service.SettingKeyTeamsEnabled) })
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO team_members (team_id,user_id,role) VALUES ($1,$2,'member'),($1,$3,'admin')`, team.ID, member.userID, other.userID)
	exec(`UPDATE groups SET hidden_from_users=true,status='inactive' WHERE id=$1`, member.groupID)
	exec(`UPDATE api_keys SET source='canvas' WHERE id=$1`, member.apiKeyID)
	exec(`UPDATE api_keys SET team_id=$1 WHERE id IN ($2,$3)`, team.ID, owner.apiKeyID, member.apiKeyID)
	exec(`UPDATE video_tasks SET status='in_progress',progress=47 WHERE public_task_id=$1`, member.publicID)
	batchID, imageID := "batch_"+uuid.NewString(), "img_"+uuid.NewString()
	exec(`INSERT INTO batch_image_jobs(batch_id,user_id,api_key_id,team_id,provider,model,status,item_count,success_count,estimated_cost)
		VALUES ($1,$2,$3,$4,'vertex','imagen','running',1,0,1.25)`, batchID, member.userID, member.apiKeyID, team.ID)
	images := NewImageTaskLogRepository(integrationDB)
	now := time.Now()
	png := make([]byte, (1<<20)+1)
	copy(png, "\x89PNG\r\n\x1a\n")
	require.NoError(t, images.Save(ctx, &service.ImageTaskLogEntry{TaskID: imageID, UserID: member.userID, APIKeyID: member.apiKeyID,
		TeamID: &team.ID, RequestMode: "async", Platform: "openai", Model: "image", Status: "completed", ItemCount: 1, SuccessCount: 1,
		CreatedAt: now, FinishedAt: &now, DeadlineAt: now.Add(time.Hour), Results: []service.ImageTaskLogResult{{Data: png}}}))
	logs := NewTaskLogRepository(integrationDB)
	check := func(viewer int64, want ...string) {
		t.Helper()
		rows, page, err := logs.List(ctx, pagination.PaginationParams{Page: 1, PageSize: 20}, service.TaskLogFilter{ViewerID: viewer, ExcludeUserDeleted: true})
		require.NoError(t, err)
		require.EqualValues(t, len(want), page.Total)
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.TaskID)
			if row.TaskID == member.publicID {
				require.Equal(t, 47, row.Progress)
			}
			if row.TaskID == batchID {
				require.NotNil(t, row.CostKnown)
				require.True(t, *row.CostKnown)
				require.Equal(t, 1.25, row.CostUSD)
				require.Equal(t, new(true), row.CostEstimated)
			}
		}
		require.ElementsMatch(t, want, ids)
		for kind, id := range map[string]string{"video": member.publicID, "image": imageID, "batch_image": batchID} {
			submitter, err := logs.VisibleSubmitter(ctx, viewer, kind, id)
			require.NoError(t, err)
			if slices.Contains(want, id) {
				require.Equal(t, member.userID, submitter)
			} else {
				require.Zero(t, submitter)
			}
			if kind != service.TaskLogTypeBatchImage {
				detail, err := logs.Detail(ctx, viewer, kind, id)
				if slices.Contains(want, id) {
					require.NoError(t, err)
					require.Equal(t, id, detail.TaskID)
				} else if kind == service.TaskLogTypeImage {
					require.ErrorIs(t, err, service.ErrImageTaskNotFound)
				} else {
					require.ErrorIs(t, err, service.ErrVideoTaskNotFound)
				}
			}
		}
		img, err := images.Get(ctx, imageID, viewer, 0)
		if slices.Contains(want, imageID) {
			require.NoError(t, err)
			require.Equal(t, png, img.Results[0].Data)
		} else {
			require.ErrorIs(t, err, service.ErrImageTaskNotFound)
		}
	}
	check(owner.userID, owner.publicID, member.publicID, imageID, batchID)
	check(member.userID, member.publicID, imageID, batchID)
	check(other.userID, other.publicID) // 团队 admin 的个人任务只有本人可见。
	exec(`UPDATE team_members SET status='removed',deleted_at=now() WHERE team_id=$1 AND user_id=$2`, team.ID, member.userID)
	check(member.userID)
	check(owner.userID, owner.publicID, member.publicID, imageID, batchID)
	exec(`UPDATE teams SET status='disabled' WHERE id=$1`, team.ID)
	check(owner.userID)
}

func TestTaskLogRepository_ListMergesVideoAndBatchImage(t *testing.T) {
	ctx := context.Background()
	f := newVideoSettlementFixture(t, false, false) // 一个 status='submitting' 的视频任务
	batchID := "batch_" + uuid.NewString()
	_, err := integrationDB.ExecContext(ctx, `
		INSERT INTO batch_image_jobs (batch_id,user_id,api_key_id,provider,model,status,item_count,success_count,fail_count,created_at)
		VALUES ($1,$2,$3,'vertex','imagen','running',4,1,1,NOW()+INTERVAL '1 second')`, batchID, f.userID, f.apiKeyID)
	require.NoError(t, err)
	repo := NewTaskLogRepository(integrationDB)
	firstPage := pagination.PaginationParams{Page: 1, PageSize: 20}
	mine := service.TaskLogFilter{UserID: f.userID}

	rows, page, err := repo.List(ctx, firstPage, mine)
	require.NoError(t, err)
	require.EqualValues(t, 2, page.Total)
	require.Len(t, rows, 2)

	require.Equal(t, batchID, rows[0].TaskID) // 提交时间倒序
	require.Equal(t, service.TaskLogTypeBatchImage, rows[0].Type)
	require.Equal(t, "vertex", rows[0].Platform)
	require.Equal(t, service.TaskLogStatusRunning, rows[0].Status)
	require.Equal(t, "running", rows[0].RawStatus)
	require.Equal(t, 50, rows[0].Progress)
	require.Equal(t, 4, rows[0].ItemCount)
	require.Equal(t, new(false), rows[0].CostKnown)
	_, err = integrationDB.ExecContext(ctx, `UPDATE batch_image_jobs SET actual_cost=0,estimated_cost=1.25,status='completed' WHERE batch_id=$1`, batchID)
	require.NoError(t, err)
	settled, _, err := repo.List(ctx, firstPage, service.TaskLogFilter{TaskID: batchID})
	require.NoError(t, err)
	require.Len(t, settled, 1)
	require.Equal(t, new(true), settled[0].CostKnown)
	require.Equal(t, new(false), settled[0].CostEstimated)
	require.Zero(t, settled[0].CostUSD)

	require.Equal(t, f.publicID, rows[1].TaskID)
	require.Equal(t, service.TaskLogTypeVideo, rows[1].Type)
	require.Equal(t, service.TaskLogStatusQueued, rows[1].Status)
	require.Equal(t, "prompt", rows[1].Prompt)
	require.Equal(t, f.userID, rows[1].UserID)
	require.NotEmpty(t, rows[1].UserEmail)
	require.False(t, rows[1].HasResult)

	queued := mine
	queued.Status = service.TaskLogStatusQueued
	rows, _, err = repo.List(ctx, firstPage, queued)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, f.publicID, rows[0].TaskID)

	batches := mine
	batches.Type = service.TaskLogTypeBatchImage
	rows, _, err = repo.List(ctx, firstPage, batches)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, batchID, rows[0].TaskID)

	byID := mine
	byID.TaskID = f.publicID
	rows, _, err = repo.List(ctx, firstPage, byID)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	rows, page, err = repo.List(ctx, pagination.PaginationParams{Page: 2, PageSize: 1}, mine)
	require.NoError(t, err)
	require.EqualValues(t, 2, page.Total)
	require.Len(t, rows, 1)
	require.Equal(t, f.publicID, rows[0].TaskID)

	_, err = integrationDB.ExecContext(ctx, `UPDATE video_tasks SET user_deleted_at=NOW() WHERE public_task_id=$1`, f.publicID)
	require.NoError(t, err)
	visible := mine
	visible.ExcludeUserDeleted = true
	rows, _, err = repo.List(ctx, firstPage, visible)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, batchID, rows[0].TaskID)

	none := service.TaskLogFilter{UserID: f.userID, TaskID: "missing"}
	rows, _, err = repo.List(ctx, firstPage, none)
	require.NoError(t, err)
	require.NotNil(t, rows)
	require.Empty(t, rows)
}

func TestTaskLogRepositoryRecoverRedactedVideoFailure(t *testing.T) {
	f := newVideoSettlementFixture(t, false, false)
	repo := NewTaskLogRepository(integrationDB)
	for _, tc := range []struct{ payload, want string }{
		{`{"status":"failed","error":{"message":"provider error: {\"error\":{\"message\":\"视频生成超时，请稍后重试。\"},\"token\":\"omit-token\"}"}}`, "视频生成超时，请稍后重试。"},
		{`{"status":"FAILED","fail_reason":"审核失败"}`, "审核失败"},
		{`{"message":"success","data":{"status":"FAILED","fail_reason":"请调整提示词"}}`, "请调整提示词"},
		{`{"data":{"status":"running","message":"not final"}}`, "Video provider did not return a failure reason."},
	} {
		_, err := integrationDB.ExecContext(t.Context(), `UPDATE video_tasks SET status='failed',provider_status='failed',
			error_message='[REDACTED]', upstream_response=$2::jsonb, upstream_response_body=$3 WHERE public_task_id=$1`, f.publicID, tc.payload, []byte(tc.payload))
		require.NoError(t, err)
		rows, _, err := repo.List(t.Context(), pagination.PaginationParams{Page: 1, PageSize: 10}, service.TaskLogFilter{TaskID: f.publicID, ViewerID: f.userID})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		rows[0].RedactForUser()
		require.Equal(t, tc.want, rows[0].ErrorMessage)
		detail, err := repo.AdminVideoDiagnostics(t.Context(), f.publicID)
		require.NoError(t, err)
		require.Equal(t, rows[0].ErrorMessage, detail.ErrorMessage)
	}
}

func TestTaskLogImageFailureReasons(t *testing.T) {
	f := newVideoSettlementFixture(t, false, false)
	repo := NewTaskLogRepository(integrationDB)
	image, batch := "img_"+uuid.NewString(), "batch_"+uuid.NewString()
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO image_task_logs
	(task_id,user_id,api_key_id,request_mode,status,created_at,finished_at,deadline_at,error_message,upstream_response_body,upstream_status_code)
	VALUES($1,$2,$3,'sync','failed',now(),now(),now(),'Upstream rate limit exceeded, please retry later',$4,429)`, image, f.userID, f.apiKeyID, []byte(`{"error":{"message":"请求过于频繁，请在一分钟后重试。"},"token":"omit-token"}`))
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), `INSERT INTO batch_image_jobs
	(batch_id,user_id,api_key_id,provider,model,status,item_count,success_count,fail_count,finished_at)
	VALUES($1,$2,$3,'vertex','imagen','completed',4,1,3,now())`, batch, f.userID, f.apiKeyID)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(t.Context(), `INSERT INTO batch_image_items(job_id,custom_id,status,error_message) VALUES
	($1,'a','success','ignore'),($1,'generic','failed','upstream provider operation failed'),
	($1,'invalid','failed','provider: {"message":"success"}'),($1,'b','failed','provider: {"error":{"message":"参考图审核失败"},"token":"omit-key"}')`, batch)
	require.NoError(t, err)
	for _, tc := range []struct {
		id, want string
		result   bool
	}{{image, "请求过于频繁，请在一分钟后重试。", false}, {batch, "参考图审核失败", true}} {
		rows, _, err := repo.List(t.Context(), pagination.PaginationParams{Page: 1, PageSize: 10}, service.TaskLogFilter{ViewerID: f.userID, TaskID: tc.id})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		rows[0].RedactForUser()
		require.Equal(t, tc.want, rows[0].ErrorMessage)
		require.Equal(t, tc.result, rows[0].HasResult)
	}

	_, err = integrationDB.ExecContext(t.Context(), `UPDATE batch_image_jobs SET status='failed', last_error_message='{"error":{"message":"整批素材格式不支持"}}' WHERE batch_id=$1`, batch)
	require.NoError(t, err)
	rows, _, err := repo.List(t.Context(), pagination.PaginationParams{Page: 1, PageSize: 10}, service.TaskLogFilter{TaskID: batch})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	rows[0].RedactForList()
	require.Equal(t, "整批素材格式不支持", rows[0].ErrorMessage)
	require.False(t, rows[0].HasResult)
}

func TestTaskLogImageHistoricalMismatchedAttempt(t *testing.T) {
	f := newVideoSettlementFixture(t, false, false)
	id := "img_" + uuid.NewString()
	_, err := integrationDB.ExecContext(t.Context(), `INSERT INTO image_task_logs
	(task_id,user_id,api_key_id,request_mode,status,created_at,finished_at,deadline_at,error_message,upstream_response_body,upstream_status_code)
	VALUES($1,$2,$3,'sync','failed',now(),now(),now(),'Upstream request failed',$4,429)`, id, f.userID, f.apiKeyID, []byte(`{"error":{"message":"first account limited"}}`))
	require.NoError(t, err)
	rows, _, err := NewTaskLogRepository(integrationDB).List(t.Context(), pagination.PaginationParams{Page: 1, PageSize: 5}, service.TaskLogFilter{TaskID: id, ViewerID: f.userID})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "Upstream request failed", rows[0].ErrorMessage)
}

func TestTaskLogImageFinalSaveClearsEarlierAttempt(t *testing.T) {
	f := newVideoSettlementFixture(t, false, false)
	repo := NewImageTaskLogRepository(integrationDB)
	now := time.Now()
	entry := &service.ImageTaskLogEntry{TaskID: "img_" + uuid.NewString(), UserID: f.userID, APIKeyID: f.apiKeyID, RequestMode: "sync", Status: "processing", ItemCount: 1, CreatedAt: now, DeadlineAt: now.Add(time.Minute), UpstreamStatusCode: 429, UpstreamResponseBody: []byte(`{"error":{"message":"limited"}}`)}
	require.NoError(t, repo.Save(t.Context(), entry))
	entry.UpstreamStatusCode, entry.UpstreamResponseBody = 0, nil
	entry.Status, entry.FinishedAt, entry.ErrorMessage = "failed", &now, "Upstream request failed"
	require.NoError(t, repo.Save(t.Context(), entry))
	detail, err := repo.AdminDiagnostics(t.Context(), entry.TaskID)
	require.NoError(t, err)
	require.Zero(t, detail.UpstreamStatusCode)
	require.Empty(t, detail.UpstreamResponseBody)
}
