//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVideoTaskDiagnosticsRedaction(t *testing.T) {
	task := &VideoTask{
		Status: VideoTaskStatusFailed, ProviderStatus: "failed", ErrorMessage: "success",
		RequestBody: []byte(`{"model":"seedance-2.5-c","seed":9007199254740993,"prompt":"城市夜景",
			"headers":{"X-Api-Key":"omit-1","proxyAuthorization":"Bearer omit-2","Cookie":"omit-3"},
			"nested":[{"privateKey":"omit-4","key":"omit-5","accessToken":"omit-6","auth":"omit-7"}],
			"images":["https://user:omit-8@cdn.example/test?X-Amz-Signature=omit-9#omit-10","DATA:image/png;base64,omit-11"],
			"content":[{"inline_data":{"mime_type":"image/png","data":"omit-12"}},{"b64_json":"omit-13"}],
			"note":"Bearer omit-14","source":"see https://example.test/a?sig=omit-15",
			"audio":{"data":"omit-17","format":"wav"},"result_url":"//cdn.example.test/a?sig=omit-18",
			"comment":"api_key=omit-19","image":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABomit-20",
			"authorization_note":"Authorization: Bearer omit-21",
			"referenceImages":["iVBORw0KGgoAAAANSUhEUgAAAAEAAAABomit-22","https://cdn.example/a?token=omit-23"]}`),
		ResponseBody: []byte(`{"status":"failed","fail_reason":"输入内容未通过审核，请调整提示词或参考素材。","unrelated":"safe-detail"}`),
	}
	detail := NewVideoTaskDiagnostics(task)
	require.Equal(t, "输入内容未通过审核，请调整提示词或参考素材。", detail.ErrorMessage)
	require.Equal(t, "城市夜景", detail.RequestBody["prompt"])
	require.Equal(t, json.Number("9007199254740993"), detail.RequestBody["seed"])
	require.Equal(t, []any{"[REDACTED]", "https://cdn.example/a"}, detail.RequestBody["referenceImages"])
	require.False(t, detail.RequestBodyTruncated)
	require.Equal(t, "failed", detail.UpstreamResponseBody["status"])
	require.Equal(t, "输入内容未通过审核，请调整提示词或参考素材。", detail.UpstreamResponseBody["fail_reason"])
	require.False(t, detail.UpstreamResponseBodyTruncated)
	out, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(out), "omit-")
	require.Equal(t, "success", task.ErrorMessage)
}

func TestVideoTaskDiagnosticsSanitizesUpstreamResponseBody(t *testing.T) {
	task := &VideoTask{
		Status:       VideoTaskStatusFailed,
		ResponseBody: []byte(`{"error":{"code":"invalid_request_error","message":"references must contain at most 10 images"},"request_id":"rid-1","data":"base64secret","image_url":"https://provider.example/output.png?sig=secret"}`),
	}
	detail := NewVideoTaskDiagnostics(task)
	require.Equal(t, "invalid_request_error", detail.UpstreamResponseBody["error"].(map[string]any)["code"])
	require.Equal(t, "references must contain at most 10 images", detail.UpstreamResponseBody["error"].(map[string]any)["message"])
	require.Equal(t, "rid-1", detail.UpstreamResponseBody["request_id"])
	require.Equal(t, videoRedacted, detail.UpstreamResponseBody["data"])
	require.NotContains(t, detail.UpstreamResponseBody, "image_url")
	encoded, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "secret")
	require.NotContains(t, string(encoded), "provider.example")
}

func TestVideoTaskDiagnosticsLimits(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `{"model":"ok"}{}`, "not json"} {
		detail := NewVideoTaskDiagnostics(&VideoTask{RequestBody: []byte(raw)})
		require.Nil(t, detail.RequestBody)
		require.False(t, detail.RequestBodyTruncated)
	}
	for _, raw := range []string{`{"prompt":"` + strings.Repeat("光", 30000) + `"}`, strings.Repeat(" ", (4<<20)+1)} {
		detail := NewVideoTaskDiagnostics(&VideoTask{RequestBody: []byte(raw)})
		require.Nil(t, detail.RequestBody)
		require.True(t, detail.RequestBodyTruncated)
	}
}

func TestVideoTaskDiagnosticsHistory(t *testing.T) {
	for _, tc := range []struct {
		status                      VideoTaskStatus
		provider, stored, raw, want string
	}{
		{VideoTaskStatusFailed, "failed", "", `{"status":"failed","message":"success"}`, videoFailureReasonUnavailable},
		{VideoTaskStatusFailed, "failed", "", `{"status":"processing","message":"wait a while"}`, videoFailureReasonUnavailable},
		{VideoTaskStatusFailed, "failed", "", `{"status":"failed","error":{"message":"refused Bearer omit-this https://example.test/?sig=omit-that"}}`, "refused [REDACTED] [upstream URL redacted]"},
		{VideoTaskStatusFailed, "failed", "persisted", `{"status":"failed","fail_reason":"different"}`, "persisted"},
		{VideoTaskStatusFailed, "failed", "", `{"status":"failed","error_message":"Authorization: Bearer omit-this"}`, "[REDACTED]"},
		{VideoTaskStatusFailed, "failed", "failed", `{"status":"failed","fail_reason":"denied"}`, "denied"},
		{VideoTaskStatusExpired, "local_timeout", "deadline", `{"message":"ignore"}`, "deadline"},
		{VideoTaskStatusExpired, "expired", "", `{"status":"expired","error_message":"expired remotely"}`, "expired remotely"},
		{VideoTaskStatusCompleted, "completed", "success", `{"error":"ignore"}`, ""},
	} {
		detail := NewVideoTaskDiagnostics(&VideoTask{Status: tc.status, ProviderStatus: tc.provider, ErrorMessage: tc.stored, ResponseBody: []byte(tc.raw)})
		require.Equal(t, tc.want, detail.ErrorMessage, tc.provider)
	}
}

func TestSanitizeVideoTaskPublicResponseRemovesProviderLinksKeepsFailureReason(t *testing.T) {
	raw := []byte(`{"id":"provider","status":"failed","message":"视频生成超时，请稍后重试。 https://channel.example/task/1?sig=secret","result_url":"https://channel.example/video.mp4","metadata":{"url":"https://channel.example/meta","failure_reason":"输入内容未通过审核，请调整提示词或参考素材。"}}`)
	got := string(SanitizeVideoTaskPublicResponse(raw))
	require.NotContains(t, got, "channel.example")
	require.NotContains(t, got, "result_url")
	require.NotContains(t, got, `"url"`)
	require.Contains(t, got, "视频生成超时，请稍后重试。")
	require.Contains(t, got, "输入内容未通过审核，请调整提示词或参考素材。")
}
