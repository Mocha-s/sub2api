//go:build unit

package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestTopazAdapterPublicVideoResponse(t *testing.T) {
	const completed = `{"id":"task_local","task_id":"task_local","status":"completed","progress":100,"metadata":{"url":"https://cdn.example/output.mp4?sig=private","measured_source_width":640,"measured_source_height":360,"measured_source_fps":29.97},"result_url":"https://cdn.example/private"}`
	for _, tc := range []struct {
		model         string
		status        service.VideoTaskStatus
		body, wantURL string
	}{
		{service.TopazVideoModel, service.VideoTaskStatusCompleted, completed, "/v1/videos/task_local/content"},
		{"sd17-seedance-2.5-3", service.VideoTaskStatusCompleted, completed, ""},
		{service.TopazVideoModel, service.VideoTaskStatusInProgress, `{"id":"task_local","status":"in_progress","metadata":{"url":"https://cdn.example/preview"}}`, ""},
		{service.TopazVideoModel, service.VideoTaskStatusFailed, `{"id":"task_local","status":"failed","metadata":{"url":"https://cdn.example/private"},"error":{"message":"请先完成实名认证"}}`, ""},
	} {
		rec, c, key, sub := newVideoTaskTestContext(http.MethodGet, "/v1/videos/task_local", "")
		c.Params = gin.Params{{Key: "task_id", Value: "task_local"}}
		setVideoTaskAuthContext(c, key, sub)
		task := &service.VideoTask{PublicTaskID: "task_local", Model: tc.model, Status: tc.status}
		h := &VideoTaskHandler{videoTaskService: &fakeVideoTaskService{fetchResult: &service.VideoTaskFetchResult{Task: task, ResponseBody: []byte(tc.body)}}}
		h.Fetch(c)
		require.Equal(t, http.StatusOK, rec.Code)
		require.NotContains(t, rec.Body.String(), "cdn.example")
		got := gjson.ParseBytes(rec.Body.Bytes())
		require.Equal(t, tc.wantURL, got.Get("metadata.url").String())
		if tc.wantURL != "" {
			require.JSONEq(t, `{"url":"/v1/videos/task_local/content","measured_source_width":640,"measured_source_height":360,"measured_source_fps":29.97}`, got.Get("metadata").Raw)
		}
		if tc.status == service.VideoTaskStatusFailed {
			require.Equal(t, "请先完成实名认证", got.Get("error.message").String())
		}
	}
}

func TestTopazAdapterListKeepsDownloadScopedToLocalModel(t *testing.T) {
	rec, c, key, sub := newVideoTaskTestContext(http.MethodGet, "/v1/videos", "")
	setVideoTaskAuthContext(c, key, sub)
	h := &VideoTaskHandler{videoTaskService: &fakeVideoTaskService{listResult: &service.VideoTaskListResult{
		Tasks: []*service.VideoTask{
			{PublicTaskID: "task_a", Model: "seedance", Status: service.VideoTaskStatusCompleted},
			{PublicTaskID: "task_b", Model: service.TopazVideoModel, Status: service.VideoTaskStatusCompleted},
		},
		ResponseBody: []byte(`{"object":"list","data":[{"id":"task_a","model":"topaz-video-upscale","metadata":{"url":"https://cdn.example/a"}},{"id":"task_b","metadata":{"url":"https://cdn.example/b"}}]}`),
	}}}
	h.List(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"object":"list","data":[{"id":"task_a","model":"topaz-video-upscale","metadata":{}},{"id":"task_b","metadata":{"url":"/v1/videos/task_b/content"}}]}`, rec.Body.String())
}
