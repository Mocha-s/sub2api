//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestLocalRouteStatusRepository_ListLocalRouteActivity(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	user := mustCreateUser(t, client, &service.User{Email: "local-route-" + uuid.NewString() + "@example.com", PasswordHash: "hash"})
	group := mustCreateGroup(t, client, &service.Group{Name: "local-route-" + uuid.NewString(), Platform: service.PlatformOpenAI})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-local-route-" + uuid.NewString(), Name: "k"})
	account := mustCreateAccount(t, client, &service.Account{Name: "local-route-" + uuid.NewString(), Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey})
	now := time.Now()

	usage := func(requestID string, requestType int, cost, refunded float64, at time.Time) {
		_, err := integrationDB.ExecContext(ctx, `
			INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, request_id, model, requested_model, request_type,
			  total_cost, actual_cost, account_stats_cost, refunded_cost, refunded_total_cost, refunded_at, duration_ms, created_at)
			VALUES ($1,$2,$3,$4,$5,'upstream-x','Route-X',$6,$7,$7,0,$8::numeric,$8::numeric,CASE WHEN $8::numeric > 0 THEN NOW() END,2000,$9)`,
			user.ID, key.ID, account.ID, group.ID, requestID, requestType, cost, refunded, at)
		require.NoError(t, err)
	}
	usage("ok-1", 1, 1, 0, now)
	usage("ok-free", 2, 0, 0, now)               // 零倍率分组也算成功
	usage("refunded", 1, 2, 2, now)              // 全额退款视为失败
	usage("cyber", 4, 1, 0, now)                 // cyber_policy 拦截不计
	usage("video:task_x:charge", 1, 3, 0, now)   // 视频提交用量交给 video_tasks
	usage("old", 1, 1, 0, now.Add(-2*time.Hour)) // 超出窗口

	opsErr := func(requestID, errorType string, status int, countTokens bool) {
		_, err := integrationDB.ExecContext(ctx, `
			INSERT INTO ops_error_logs (request_id, group_id, model, requested_model, error_phase, error_type, severity,
			  status_code, upstream_status_code, error_owner, error_message, is_count_tokens, created_at)
			VALUES ($1,$2,'upstream-x','route-x','upstream',$3,'error',$4,$4,'provider','bad gateway',$5,NOW())`,
			requestID, group.ID, errorType, status, countTokens)
		require.NoError(t, err)
	}
	opsErr("err-1", "upstream_error", 502, false)
	opsErr("err-1", "upstream_error", 502, false) // 同一请求只计一次
	opsErr("err-2", "upstream_error", 502, true)  // count_tokens 不计
	opsErr("err-3", "image_output_missing", 502, false)

	video := func(status string, completed time.Time, msg string) {
		_, err := integrationDB.ExecContext(ctx, `
			INSERT INTO video_tasks (public_task_id, provider, platform, user_id, api_key_id, group_id, account_id,
			  requested_model, upstream_model, billing_model, status, prompt, request_hash, completed_at, error_message)
			VALUES ($1,'test','openai',$2,$3,$4,$5,'Vid-X','vid','vid',$6,'p',$7,$8,$9)`,
			"task_"+uuid.NewString(), user.ID, key.ID, group.ID, account.ID, status, uuid.NewString(), completed, msg)
		require.NoError(t, err)
	}
	video("completed", now, "")
	video("failed", now, "generation failed")
	video("completed", now.Add(-2*time.Hour), "")

	act, err := NewLocalRouteStatusRepository(integrationDB).ListLocalRouteActivity(ctx, now.Add(-time.Hour))
	require.NoError(t, err)

	var usageRows []service.LocalRouteUsage
	for _, u := range act.Usage {
		if u.GroupID == group.ID {
			usageRows = append(usageRows, u)
		}
	}
	require.Equal(t, []service.LocalRouteUsage{{GroupID: group.ID, Model: "route-x", Success: 2, Failure: 1, DurationSumMs: 4000, DurationCount: 2}}, usageRows)

	var errs []service.LocalRouteError
	for _, e := range act.Errors {
		if e.GroupID == group.ID {
			errs = append(errs, e)
		}
	}
	require.Len(t, errs, 1)
	require.Equal(t, "route-x", errs[0].Model)
	require.Equal(t, 502, errs[0].Input.UpstreamStatusCode)
	require.Equal(t, "upstream_5xx", service.ClassifyChannelMonitorV2Error(errs[0].Input))

	var videos []service.LocalRouteVideo
	for _, v := range act.Videos {
		if v.GroupID == group.ID {
			videos = append(videos, v)
		}
	}
	require.ElementsMatch(t, []service.LocalRouteVideo{
		{GroupID: group.ID, Model: "vid-x", Status: "completed"},
		{GroupID: group.ID, Model: "vid-x", Status: "failed", ErrorMessage: "generation failed"},
	}, videos)
}
