//go:build unit

package service

import (
	"encoding/json"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestVideoFailureMessages95706(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`unsupported Seedance size "private"; use resolution and ratio`, "Unsupported video size. Use resolution and ratio instead."},
		{`model minimax-h3-f-fast does not support resolution 768p`, "This model does not support 768p. Choose another resolution."},
		{"MeGaAi: 请调整时长至 5 至 15 秒", "请调整时长至 5 至 15 秒"},
		{"duration must be numeric", "duration must be numeric"},
		{"Use a new API key", "Use a new API key"},
		{"Use a new api key", "Use a new api key"},
		{"Unsupported video size. Try 720p.", unsupportedVideoSizeMessage},
		{"Seedance-2.5: duration is invalid", "Seedance-2.5: duration is invalid"},
		{"kling-v3 视频时长只支持5到15秒", "kling-v3 视频时长只支持5到15秒"},
	} {
		wrapped := infraerrors.BadRequest("VIDEO_TASK_INVALID_REQUEST", tc.raw).WithMetadata(map[string]string{"channel": "internal"}).Error()
		for _, raw := range []string{tc.raw, "wrapped: " + wrapped, strings.Replace(wrapped, "code=400", "code=***", 1)} {
			row := TaskLog{Type: TaskLogTypeVideo, ErrorMessage: raw, ErrorCode: "invalid_request_error"}
			row.RedactForUser()
			require.Equal(t, tc.want, row.ErrorMessage)
			require.Equal(t, "invalid_request_error", row.ErrorCode)
		}
	}
}

func TestVideoFailureResponse95706(t *testing.T) {
	for _, code := range []string{"SEEDANCE_400", "New API 400", "new-api-400"} {
		require.Equal(t, "VIDEO_GENERATION_FAILED", sanitizeVideoFailureCode(code))
	}
	raw := []byte(`{"id":"task_1","model":"seedance-2.5","prompt":"MegaAi demo","status":"failed",
		"error":{"code":"MegaAi_400","detail":"MegaAi: invalid seconds"},"data":{"error_message":"Cangyuan: check duration",
		"failure_reason":"MEGAAI: retry","fail_reason":"Seedance: bad request","error":"Jimeng: invalid input"}}`)
	require.JSONEq(t, `{"id":"task_1","prompt":"MegaAi demo","status":"failed",
		"error":{"code":"VIDEO_GENERATION_FAILED","detail":"invalid seconds"},"data":{"error_message":"check duration",
		"failure_reason":"retry","fail_reason":"bad request","error":"invalid input"}}`, string(SanitizeVideoTaskPublicResponse(raw)))
	diagnostics := NewVideoTaskDiagnostics(&VideoTask{Status: VideoTaskStatusFailed, ResponseBody: raw})
	require.Equal(t, "MegaAi_400", diagnostics.UpstreamResponseBody["error"].(map[string]any)["code"])
	require.Equal(t, "MegaAi: invalid seconds", diagnostics.UpstreamResponseBody["error"].(map[string]any)["detail"])
}

func TestVideoRequestOpsHistory95706(t *testing.T) {
	wrapped := infraerrors.BadRequest("VIDEO_TASK_INVALID_REQUEST", `unsupported MegaAi size "1680x720"; use resolution and ratio`).Error()
	raw, err := json.Marshal(map[string]any{"error": map[string]string{"message": wrapped, "type": "invalid_request_error"}})
	require.NoError(t, err)
	log := OpsErrorLogDetail{OpsErrorLog: OpsErrorLog{InboundEndpoint: "/v1/videos", Type: "invalid_request_error", StatusCode: 400, Message: wrapped}, ErrorBody: string(raw)}
	user := ToUserErrorRequestDetail(&log)
	svc := &OpsService{opsRepo: &stubOpsRepoForUserErr{detailToReturn: &log}}
	admin, err := svc.GetErrorLogByID(t.Context(), 1)
	require.NoError(t, err)
	for _, msg := range []string{user.Message, admin.Message} {
		require.Equal(t, "Unsupported video size. Use resolution and ratio instead.", msg)
	}
	for _, body := range []string{user.ErrorBody, admin.ErrorBody} {
		require.JSONEq(t, `{"error":{"type":"invalid_request_error","message":"Unsupported video size. Use resolution and ratio instead."}}`, body)
	}
}

func TestVideoTaskDiagnosticsRedaction(t *testing.T) {
	task := &VideoTask{
		Status: VideoTaskStatusFailed, ProviderStatus: "failed", ErrorMessage: "success",
		RequestBody: []byte(`{"model":"seedance-2.5-c","seed":9007199254740993,"prompt":"城市夜景",
			"headers":{"X-Api-Key":"omit-1","proxyAuthorization":"Bearer omit-2","Cookie":"omit-3"},
			"nested":[{"privateKey":"omit-4","key":"omit-5","accessToken":"omit-6","auth":"omit-7"}],
			"images":["https://user:omit-8@cdn.example/test?X-Amz-Signature=omit-9#omit-10","DATA:image/png;base64,omit-11"],
			"content":[{"inline_data":{"mime_type":"image/png","data":"omit-12"}},{"images":[{"b64_json":"omit-13"}]}],
			"b64_json":"omit-top-level",
			"note":"Bearer omit-14","source":"see https://example.test/a?sig=omit-15",
			"audio":{"data":"omit-17","format":"wav"},"result_url":"//cdn.example.test/a?sig=omit-18",
			"comment":"api_key=omit-19","image":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABomit-20",
			"authorization_note":"Authorization: Bearer omit-21",
		"referenceImages":["iVBORw0KGgoAAAANSUhEUgAAAAEAAAABinline-22","https://cdn.example/a?token=omit-23"]}`),
		ResponseBody: []byte(`{"status":"failed","fail_reason":"输入内容未通过审核，请调整提示词或参考素材。","unrelated":"safe-detail"}`),
	}
	detail := NewVideoTaskDiagnostics(task)
	require.Equal(t, "输入内容未通过审核，请调整提示词或参考素材。", detail.ErrorMessage)
	require.Equal(t, "城市夜景", detail.RequestBody["prompt"])
	require.Equal(t, json.Number("9007199254740993"), detail.RequestBody["seed"])
	require.Equal(t, []any{"[REDACTED]", "DATA:image/png;base64,omit-11"}, detail.RequestBody["images"])
	require.Equal(t, []any{"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABinline-22", "https://cdn.example/a"}, detail.RequestBody["referenceImages"])
	require.Equal(t, "omit-12", detail.RequestBody["content"].([]any)[0].(map[string]any)["inline_data"].(map[string]any)["data"])
	require.Equal(t, "omit-13", detail.RequestBody["content"].([]any)[1].(map[string]any)["images"].([]any)[0].(map[string]any)["b64_json"])
	require.Equal(t, videoRedacted, detail.RequestBody["b64_json"])
	require.Contains(t, string(mustJSONMarshal(t, detail.RequestBody)), `"headers"`)
	require.False(t, detail.RequestBodyTruncated)
	require.Equal(t, "failed", detail.UpstreamResponseBody["status"])
	require.Equal(t, "输入内容未通过审核，请调整提示词或参考素材。", detail.UpstreamResponseBody["fail_reason"])
	require.False(t, detail.UpstreamResponseBodyTruncated)
	out, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(out), "omit-1\"")
	require.NotContains(t, string(out), "omit-2\"")
	require.NotContains(t, string(out), "omit-3\"")
	require.NotContains(t, string(out), "omit-4\"")
	require.NotContains(t, string(out), "omit-5\"")
	require.NotContains(t, string(out), "omit-6\"")
	require.NotContains(t, string(out), "omit-7\"")
	require.NotContains(t, string(out), "omit-8\"")
	require.NotContains(t, string(out), "omit-9\"")
	require.NotContains(t, string(out), "omit-10\"")
	require.NotContains(t, string(out), "omit-14\"")
	require.NotContains(t, string(out), "omit-15\"")
	require.NotContains(t, string(out), "omit-18\"")
	require.NotContains(t, string(out), "omit-19\"")
	require.NotContains(t, string(out), "omit-21\"")
	require.Equal(t, "success", task.ErrorMessage)
}

func TestVideoTaskDiagnosticsKeepsLargeInlineAssetEnvelope(t *testing.T) {
	// A few reference images can make the retained request exceed the old 4 MiB
	// read limit. Inline media remains available for administrator diagnostics.
	raw := []byte(`{"model":"seedance-2.5","images":["data:image/png;base64,` + strings.Repeat("a", 8<<20) + `"],"prompt":"keep this"}`)
	detail := NewVideoTaskDiagnostics(&VideoTask{RequestBody: raw})
	require.False(t, detail.RequestBodyTruncated)
	require.Equal(t, "keep this", detail.RequestBody["prompt"])
	images := detail.RequestBody["images"].([]any)
	require.Len(t, images, 1)
	require.Len(t, images[0].(string), len("data:image/png;base64,")+8<<20)
}

func mustJSONMarshal(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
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

func TestVideoTaskDiagnosticsRedactsMappedModelInFailureReasonAndModelField(t *testing.T) {
	task := &VideoTask{
		Model:  "ag-Seedance2.6-m-720p",
		Status: VideoTaskStatusFailed,
		ResponseBody: []byte(`{"model":"Seedance2.6-mm-720p",` +
			`"fail_reason":"mapped model \"Seedance2.6-mm-720p\" is not in HUSS unified capabilities"}`),
	}
	detail := NewVideoTaskDiagnostics(task)
	require.Equal(t, "mapped model is not available for this channel", detail.ErrorMessage)
	require.NotContains(t, detail.UpstreamResponseBody, "model")
	require.Equal(t, "mapped model is not available for this channel", detail.UpstreamResponseBody["fail_reason"])
	require.NotContains(t, detail.UpstreamResponseBody, "Seedance2.6-mm-720p")
	require.NotContains(t, detail.UpstreamResponseBody, "HUSS")
}

func TestVideoTaskDiagnosticsLimits(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", `{"model":"ok"}{}`, "not json"} {
		detail := NewVideoTaskDiagnostics(&VideoTask{RequestBody: []byte(raw)})
		require.Nil(t, detail.RequestBody)
		require.False(t, detail.RequestBodyTruncated)
	}
	for _, raw := range []string{strings.Repeat(" ", VideoDiagnosticsReadLimit+1)} {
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
		{VideoTaskStatusFailed, "failed", "", `{"status":"failed","error_message":"Authorization: Bearer omit-this"}`, videoFailureReasonUnavailable},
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

func TestSanitizeVideoTaskPublicResponseRemovesFailedProviderModelField(t *testing.T) {
	raw := []byte(`{"status":"failed","model":"Seedance2.6-mm-720p",` +
		`"fail_reason":"mapped model \"Seedance2.6-mm-720p\" is not in HUSS unified capabilities"}`)
	var response map[string]any
	require.NoError(t, json.Unmarshal(SanitizeVideoTaskPublicResponse(raw), &response))
	require.NotContains(t, response, "model")
	require.Equal(t, "mapped model is not available for this channel", response["fail_reason"])
}

func TestSanitizeVideoTaskPublicResponsePreservesSuccessfulModelInMixedList(t *testing.T) {
	raw := []byte(`{"object":"list","data":[` +
		`{"status":"failed","model":"Seedance2.6-mm-720p"},` +
		`{"status":"completed","model":"ag-Seedance2.6-m-720p"}]}`)
	var response map[string]any
	require.NoError(t, json.Unmarshal(SanitizeVideoTaskPublicResponse(raw), &response))
	items := response["data"].([]any)
	failed := items[0].(map[string]any)
	succeeded := items[1].(map[string]any)
	require.NotContains(t, failed, "model")
	require.Equal(t, "ag-Seedance2.6-m-720p", succeeded["model"])
}

func TestVideoNestedFailureReason(t *testing.T) {
	const reason = "输入内容未通过审核，请调整提示词或参考素材。"
	const nested = `provider error: {"error":{"message":"输入内容未通过审核，请调整提示词或参考素材。","details":[{"field":"omit-detail"}]},"token":"omit-token"}`
	raw, err := json.Marshal(map[string]any{"status": "failed", "error": map[string]string{"message": nested}})
	require.NoError(t, err)
	parsed, err := parseOpenAIVideoResponse(raw, "")
	require.NoError(t, err)
	message, retry := videoFetchFailure(parsed.failureField, "")
	require.False(t, retry)
	require.Equal(t, reason, message)
	detail := NewVideoTaskDiagnostics(&VideoTask{Status: VideoTaskStatusFailed, ErrorMessage: videoRedacted, ResponseBody: raw})
	require.Equal(t, reason, detail.ErrorMessage)
	for _, msg := range []string{nested, `openai video upstream returned status 400: {"message":"输入内容未通过审核，请调整提示词或参考素材。"}`} {
		row := TaskLog{Type: TaskLogTypeVideo, ErrorMessage: msg}
		row.RedactForUser()
		require.Equal(t, reason, row.ErrorMessage)
	}
	require.Equal(t, "视频生成超时，请稍后重试。 [upstream URL redacted] [REDACTED]", SanitizeVideoFailureMessage(`error: {"error":{"message":"视频生成超时，请稍后重试。 https://channel.example/task Bearer omit-credential"}}`))
	for _, msg := range []string{videoRedacted, `{"object":"video","status":"processing","id":"omit-id"}`, `error: {"message":"omit-secret"`, `input: {"prompt":"omit-prompt","message":"omit-message"}`} {
		require.Equal(t, videoFailureReasonUnavailable, SanitizeVideoFailureMessage(msg))
	}
}

func TestVideoNestedSuccessEnvelope(t *testing.T) {
	for _, tc := range []struct{ message, want string }{
		{`{"message":"success","data":{"fail_reason":"输入内容未通过审核"}}`, "输入内容未通过审核"},
		{`{"message":"success","data":{"error":{"message":"视频生成超时"}}}`, "视频生成超时"},
		{`{"message":"success"}`, videoFailureReasonUnavailable},
	} {
		raw, err := json.Marshal(map[string]any{"status": "failed", "error": map[string]string{"message": tc.message}})
		require.NoError(t, err)
		var response struct{ Error struct{ Message string } }
		require.NoError(t, json.Unmarshal(SanitizeVideoTaskPublicResponse(raw), &response))
		require.Equal(t, tc.want, response.Error.Message)
	}
}
