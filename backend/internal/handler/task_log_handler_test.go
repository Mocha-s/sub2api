//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type taskLogRepoFake struct {
	service.TaskLogRepository
	submitter int64
	filter    service.TaskLogFilter
	params    pagination.PaginationParams
	rows      []service.TaskLog
}

func (f *taskLogRepoFake) List(_ context.Context, params pagination.PaginationParams, filter service.TaskLogFilter) ([]service.TaskLog, *pagination.PaginationResult, error) {
	f.filter, f.params = filter, params
	return f.rows, &pagination.PaginationResult{Total: int64(len(f.rows))}, nil
}

func (f *taskLogRepoFake) VisibleSubmitter(_ context.Context, viewerID int64, taskType, taskID string) (int64, error) {
	f.filter = service.TaskLogFilter{ViewerID: viewerID, Type: taskType, TaskID: taskID}
	return f.submitter, nil
}

type taskLogVideoFake struct {
	params service.VideoTaskContentParams
}

func (f *taskLogVideoFake) Content(_ context.Context, p service.VideoTaskContentParams) (*service.VideoContentStream, error) {
	f.params = p
	return nil, service.ErrVideoTaskNotFound
}
func (f *taskLogVideoFake) AdminContent(_ context.Context, p service.VideoTaskContentParams) (*service.VideoContentStream, error) {
	f.params = p
	return nil, service.ErrVideoTaskNotFound
}

type taskLogBatchRepoFake struct {
	service.BatchImageRepository
	job *service.BatchImageJob
}

func (f *taskLogBatchRepoFake) GetBatchImageJobByBatchID(context.Context, string) (*service.BatchImageJob, error) {
	return f.job, nil
}

func taskLogRequest(h *TaskLogHandler, userID int64, target string, headers map[string]string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
	})
	r.GET("/task-logs", h.List)
	r.GET("/admin/task-logs", h.AdminList)
	r.GET("/task-logs/video/:task_id/content", h.VideoContent)
	r.GET("/admin/task-logs/video/:task_id/content", h.AdminVideoContent)
	r.GET("/admin/task-logs/image/:task_id/diagnostics", h.AdminImageDiagnostics)
	r.GET("/task-logs/image/:task_id/content", h.ImageContent)
	r.GET("/admin/task-logs/image/:task_id/content", h.AdminImageContent)
	r.GET("/task-logs/batch-image/:batch_id/download", h.BatchImageDownload)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	r.ServeHTTP(w, req)
	return w
}

func taskLogFirstItem(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
}

func adminOnlyRow() service.TaskLog {
	return service.TaskLog{Type: service.TaskLogTypeVideo, TaskID: "task_1", ResultURL: "https://upstream/x.mp4", SettlementState: "charged", ActualCostUSD: 1, UserID: 9, UserEmail: "a@b.c"}
}

func TestTaskLogHandlerListIsScopedAndRedacted(t *testing.T) {
	repo := &taskLogRepoFake{rows: []service.TaskLog{adminOnlyRow()}}
	h := &TaskLogHandler{repo: repo}

	item := taskLogFirstItem(t, taskLogRequest(h, 7, "/task-logs?user_id=9&page_size=500&status=running", nil))

	require.Equal(t, int64(7), repo.filter.ViewerID) // user_id 参数对用户端无效
	require.True(t, repo.filter.ExcludeUserDeleted)
	require.Equal(t, "running", repo.filter.Status)
	require.Equal(t, 100, repo.params.PageSize)
	require.Equal(t, "task_1", item["task_id"])
	for _, key := range []string{"result_url", "settlement_state", "actual_cost_usd", "user_id", "user_email", "request_body"} {
		require.NotContains(t, item, key)
	}
}

func TestTaskLogHandlerAdminListKeepsAdminFields(t *testing.T) {
	repo := &taskLogRepoFake{rows: []service.TaskLog{adminOnlyRow()}}
	h := &TaskLogHandler{repo: repo}

	item := taskLogFirstItem(t, taskLogRequest(h, 1, "/admin/task-logs?user_id=9", nil))

	require.Equal(t, int64(9), repo.filter.UserID)
	require.False(t, repo.filter.ExcludeUserDeleted)
	require.NotContains(t, item, "result_url")
	require.Equal(t, "charged", item["settlement_state"])
	require.NotContains(t, item, "request_body")
}

func TestTaskLogHandlerListRejectsBadTime(t *testing.T) {
	w := taskLogRequest(&TaskLogHandler{repo: &taskLogRepoFake{}}, 7, "/task-logs?start=yesterday", nil)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestTaskLogHandlerVideoContentUsesCallerAndForwardsOnlyRange(t *testing.T) {
	videos := &taskLogVideoFake{}
	repo := &taskLogRepoFake{submitter: 12}
	h := &TaskLogHandler{videos: videos, repo: repo}

	w := taskLogRequest(h, 7, "/task-logs/video/task_1/content", map[string]string{"Authorization": "Bearer jwt", "Range": "bytes=0-1"})

	require.Equal(t, http.StatusNotFound, w.Code)
	require.Equal(t, service.TaskLogFilter{ViewerID: 7, Type: "video", TaskID: "task_1"}, repo.filter)
	require.Equal(t, int64(12), videos.params.UserID)
	require.Equal(t, "task_1", videos.params.PublicTaskID)
	require.Equal(t, "bytes=0-1", videos.params.Header.Get("Range"))
	require.Empty(t, videos.params.Header.Get("Authorization"))
}

func TestTaskLogHandlerBatchImageDownloadRejectsOtherUsersJob(t *testing.T) {
	keyID := int64(3)
	h := &TaskLogHandler{repo: &taskLogRepoFake{}, batches: &taskLogBatchRepoFake{job: &service.BatchImageJob{BatchID: "batch_1", UserID: 8, APIKeyID: &keyID}}}

	w := taskLogRequest(h, 7, "/task-logs/batch-image/batch_1/download", nil)

	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestTaskLogAdminVideoContentOnlyForwardsRange(t *testing.T) {
	videos := &taskLogVideoFake{}
	w := taskLogRequest(&TaskLogHandler{videos: videos}, 1, "/admin/task-logs/video/task_1/content", map[string]string{"Authorization": "Bearer jwt", "Cookie": "secret", "Range": "bytes=0-5"})
	require.Equal(t, 404, w.Code)
	require.Equal(t, "task_1", videos.params.PublicTaskID)
	require.Equal(t, http.Header{"Range": []string{"bytes=0-5"}}, videos.params.Header)
}
func TestTaskLogImageContentOwnerIndexAndBinary(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	repo := &handlerImageLogRepo{rows: map[string]service.ImageTaskLogEntry{"image1": {TaskID: "image1", UserID: 7, Status: "completed", Results: []service.ImageTaskLogResult{{Data: png}}}}}
	h := &TaskLogHandler{images: service.NewImageTaskLogService(repo, nil)}
	w := taskLogRequest(h, 8, "/task-logs/image/image1/content", nil)
	require.Equal(t, 404, w.Code)
	w = taskLogRequest(h, 7, "/task-logs/image/image1/content?index=0", nil)
	require.Equal(t, 200, w.Code)
	require.Equal(t, png, w.Body.Bytes())
	require.Equal(t, "8", w.Header().Get("Content-Length"))
	require.Equal(t, "image/png", w.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	w = taskLogRequest(h, 7, "/task-logs/image/image1/content", map[string]string{"Range": "bytes=2-5"})
	require.Equal(t, http.StatusPartialContent, w.Code)
	require.Equal(t, "bytes 2-5/8", w.Header().Get("Content-Range"))
	require.Equal(t, png[2:6], w.Body.Bytes())
	w = taskLogRequest(h, 1, "/admin/task-logs/image/image1/content?index=0", nil)
	require.Equal(t, 200, w.Code)
	w = taskLogRequest(h, 7, "/task-logs/image/image1/content?index=-1", nil)
	require.Equal(t, 400, w.Code)
	w = taskLogRequest(h, 7, "/task-logs/image/image1/content?index=no", nil)
	require.Equal(t, 400, w.Code)
	w = taskLogRequest(h, 7, "/task-logs/image/image1/content?index=1", nil)
	require.Equal(t, 404, w.Code)
}

func TestTaskLogAdminImageDiagnosticsReturnsSanitizedJSON(t *testing.T) {
	repo := &handlerImageLogRepo{rows: map[string]service.ImageTaskLogEntry{
		"img_1": {TaskID: "img_1", RequestBody: []byte(`{"model":"mj2-midjourney","prompt":"keep bowl"}`),
			UpstreamResponseBody: []byte(`{"error":{"code":"invalid_request_error","message":"references must contain at most 10 images"}}`), UpstreamStatusCode: 400},
	}}
	h := &TaskLogHandler{images: service.NewImageTaskLogService(repo, nil)}
	w := taskLogRequest(h, 1, "/admin/task-logs/image/img_1/diagnostics", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	detail := body["data"].(map[string]any)
	require.Equal(t, "mj2-midjourney", detail["request_body"].(map[string]any)["model"])
	require.Equal(t, float64(400), detail["upstream_status_code"])
	require.Equal(t, "references must contain at most 10 images", detail["upstream_response_body"].(map[string]any)["error"].(map[string]any)["message"])
}
