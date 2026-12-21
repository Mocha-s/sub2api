package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type imageLogMemoryRepo struct {
	entry ImageTaskLogEntry
	err   error
}

func TestImageTaskLogRetainsChatImages(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			repo := &imageLogMemoryRepo{}
			logs := NewImageTaskLogService(repo, nil)
			defer logs.Stop()
			entry := &ImageTaskLogEntry{UserID: 7}
			logs.Start(t.Context(), entry)
			image := `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(b64BackfillPNGBytes) + `"}}`
			capture := NewImageTaskLogCapture()
			if stream {
				capture.Write([]byte(`data: {"choices":[{"delta":{"images":[`+image+`]}}]}`+"\n\ndata: [DONE]\n\n"), true)
			} else {
				capture.Write([]byte(`{"choices":[{"message":{"images":[`+image+`]}}]}`), false)
			}
			out, failed := capture.Result(stream)
			logs.Finish(t.Context(), entry, 200, out, failed)
			require.Equal(t, 1, repo.entry.SuccessCount)
			require.Equal(t, b64BackfillPNGBytes, repo.entry.Results[0].Data)
		})
	}
}

func TestImageTaskLogRetainsGeminiOutputs(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			r := &imageLogMemoryRepo{}
			s := NewImageTaskLogService(r, nil)
			defer s.Stop()
			e := &ImageTaskLogEntry{TaskID: "gemini", UserID: 7, Platform: PlatformGemini}
			s.Start(t.Context(), e)
			b64 := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
			body := []byte(`{"candidates":[{"content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"ignored"}},{"inlineData":{"mimeType":"image/png","data":"` + b64 + `"}}]},"finishReason":"STOP"}]}`)
			capture := NewImageTaskLogCapture()
			if stream {
				capture.Write(append(append([]byte("data: "), body...), []byte("\n\n")...), true)
			} else {
				capture.Write(body, false)
			}
			output, failed := capture.Result(stream)
			s.Finish(t.Context(), e, 200, output, failed)
			require.Equal(t, "completed", r.entry.Status)
			require.Equal(t, 1, r.entry.SuccessCount)
			require.Len(t, r.entry.Results, 1)
			require.Equal(t, b64BackfillPNGBytes, r.entry.Results[0].Data)
		})
	}
}

func (r *imageLogMemoryRepo) Save(_ context.Context, e *ImageTaskLogEntry) error {
	r.entry = *e
	return r.err
}
func (r *imageLogMemoryRepo) Get(_ context.Context, id string, owner int64, index int) (*ImageTaskLogEntry, error) {
	if id != r.entry.TaskID || (owner > 0 && owner != r.entry.UserID) {
		return nil, ErrImageTaskNotFound
	}
	e := r.entry
	e.Results = nil
	if index >= 0 && index < len(r.entry.Results) {
		e.Results = []ImageTaskLogResult{r.entry.Results[index]}
	}
	return &e, nil
}
func (r *imageLogMemoryRepo) AdminDiagnostics(_ context.Context, id string) (*ImageTaskLogEntry, error) {
	if id != r.entry.TaskID {
		return nil, ErrImageTaskNotFound
	}
	e := r.entry
	return &e, nil
}
func TestImageTaskLogPersistsOriginalResultsAndScopesContent(t *testing.T) {
	r := &imageLogMemoryRepo{}
	s := NewImageTaskLogService(r, nil)
	e := &ImageTaskLogEntry{TaskID: "img_one", UserID: 7, APIKeyID: 9, RequestMode: "sync", Model: "gpt-image-1", Prompt: "cat", ItemCount: 2}
	s.Start(context.Background(), e)
	require.Equal(t, "processing", r.entry.Status)
	require.Nil(t, r.entry.FinishedAt)
	b64 := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	s.Finish(context.Background(), e, 200, []byte(`{"data":[{"b64_json":"`+b64+`"},{"b64_json":"`+b64+`"}],"authorization":"secret"}`), false)
	require.Equal(t, "completed", r.entry.Status)
	require.Equal(t, 2, r.entry.ItemCount)
	require.Equal(t, 2, r.entry.SuccessCount)
	require.NotNil(t, r.entry.FinishedAt)
	data, ct, err := s.Content(context.Background(), 7, "img_one", 1)
	require.NoError(t, err)
	require.Equal(t, b64BackfillPNGBytes, data)
	require.Equal(t, "image/png", ct)
	_, _, err = s.Content(context.Background(), 8, "img_one", 0)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
	_, _, err = s.Content(context.Background(), 7, "img_one", 2)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
	_, _, err = s.Content(context.Background(), 7, "img_one", -1)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
	encoded, err := json.Marshal(r.entry.Results)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "secret")
}
func TestImageTaskLogUnavailableOutputsDoNotFailGeneration(t *testing.T) {
	r := &imageLogMemoryRepo{}
	upstream := &httpUpstreamRecorder{}
	gateway := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	s := NewImageTaskLogService(r, gateway)
	e := &ImageTaskLogEntry{TaskID: "img_unsafe", UserID: 7, ItemCount: 1}
	s.Start(context.Background(), e)
	s.Finish(context.Background(), e, 200, []byte(`{"data":[{"url":"http://127.0.0.1/secret"},{"b64_json":"PGh0bWw+"}]}`), false)
	require.Equal(t, "completed", r.entry.Status)
	require.Equal(t, 2, r.entry.ItemCount)
	require.Zero(t, r.entry.SuccessCount)
	require.Empty(t, upstream.requests)
	require.Equal(t, "result_unavailable", r.entry.ErrorCode)
	_, _, err := s.Content(context.Background(), 7, e.TaskID, 0)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
	r.err = errors.New("database down")
	require.NotPanics(t, func() { s.Finish(context.Background(), e, 200, []byte(`{"data":[]}`), false) })
}
func TestImageTaskLogCapturePreservesSSEAndBoundsMemory(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(b64BackfillPNGBytes)
	capture := NewImageTaskLogCapture()
	stream := "data: {\"type\":\"image_generation.partial_image\",\"b64_json\":\"ignored\"}\n\n" +
		"data: {\"type\":\"image_generation.completed\",\n" +
		"data: \"b64_json\":\"" + b64 + "\"}\n\ndata: [DONE]\n\n"
	for i := 0; i < len(stream); i += 3 {
		capture.Write([]byte(stream[i:min(i+3, len(stream))]), true)
	}
	body, failed := capture.Result(true)
	require.False(t, failed)
	require.Contains(t, string(body), b64)
	require.NotContains(t, string(body), "ignored")
	var result struct {
		Data []any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &result))
	require.Len(t, result.Data, 1)
	capture = NewImageTaskLogCapture()
	capture.limit = 128
	capture.Write([]byte(strings.Repeat("x", 1024)), true)
	require.LessOrEqual(t, len(capture.pending), 128)
	require.LessOrEqual(t, len(capture.body), 128)
}
func TestImageTaskLogCaptureDetectsStreamingErrors(t *testing.T) {
	c := NewImageTaskLogCapture()
	c.Write([]byte("data: {\"type\":\"error\",\"error\":{\"code\":\"upstream_error\",\"message\":\"failed\"}}\n\n"), true)
	body, failed := c.Result(true)
	require.True(t, failed)
	require.Contains(t, string(body), "upstream_error")
}

func TestImageTaskLogErrorDoesNotRetainCredentials(t *testing.T) {
	r := &imageLogMemoryRepo{}
	s := NewImageTaskLogService(r, nil)
	e := &ImageTaskLogEntry{TaskID: "failed", UserID: 7}
	s.Start(context.Background(), e)
	s.Finish(context.Background(), e, 502, []byte(`{"error":{"code":"upstream_error","message":"Rejected Bearer verySecretToken123456 and https://host.example/?key=secret"}}`), false)
	require.Equal(t, "failed", r.entry.Status)
	require.NotContains(t, r.entry.ErrorMessage, "verySecretToken123456")
	require.NotContains(t, r.entry.ErrorMessage, "key=secret")
}

func TestImageTaskLogDiagnosticsRedactRequestAndUpstreamJSON(t *testing.T) {
	r := &imageLogMemoryRepo{}
	s := NewImageTaskLogService(r, nil)
	defer s.Stop()
	e := &ImageTaskLogEntry{
		TaskID: "diagnostic-image", UserID: 7, RequestMode: "sync",
		RequestBody:          []byte(`{"model":"mj2-midjourney","prompt":"keep the bowl","images":["https://cdn.example/bowl.webp?token=private"],"image":"data:image/png;base64,SECRET","authorization":"Bearer verySecretToken123456"}`),
		UpstreamResponseBody: []byte(`{"error":{"code":"invalid_request_error","message":"references must contain at most 10 images"},"request_id":"rid-1","debug":"https://provider.example/result?sig=private","data":"base64secret"}`),
		UpstreamStatusCode:   400,
	}
	s.Start(context.Background(), e)
	detail, err := s.Diagnostics(context.Background(), e.TaskID)
	require.NoError(t, err)
	require.Equal(t, 400, detail.UpstreamStatusCode)
	require.Equal(t, "mj2-midjourney", detail.RequestBody["model"])
	require.Equal(t, "https://cdn.example/bowl.webp", detail.RequestBody["images"].([]any)[0])
	require.Equal(t, imageTaskLogRedacted, detail.RequestBody["image"])
	require.Equal(t, imageTaskLogRedacted, detail.RequestBody["authorization"])
	upstreamError := detail.UpstreamResponseBody["error"].(map[string]any)
	require.Equal(t, "references must contain at most 10 images", upstreamError["message"])
	require.Equal(t, "rid-1", detail.UpstreamResponseBody["request_id"])
	require.Equal(t, "[upstream URL redacted]", detail.UpstreamResponseBody["debug"])
	require.Equal(t, imageTaskLogRedacted, detail.UpstreamResponseBody["data"])
	encoded, err := json.Marshal(detail)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "private")
	require.NotContains(t, string(encoded), "verySecretToken")
	require.NotContains(t, string(encoded), "base64secret")
}

func TestSanitizeImageTaskLogDiagnosticJSONBoundsOutput(t *testing.T) {
	body := []byte(`{"prompt":"` + strings.Repeat("x", imageTaskLogDiagnosticsJSONLimit+1) + `"}`)
	clean, truncated := sanitizeImageTaskLogDiagnosticJSON(body, false)
	require.Nil(t, clean)
	require.True(t, truncated)
	clean, truncated = sanitizeImageTaskLogDiagnosticJSON([]byte(`not json`), false)
	require.Nil(t, clean)
	require.False(t, truncated)
	clean, truncated = sanitizeImageTaskLogDiagnosticJSON([]byte(`upstream temporarily unavailable`), true)
	require.JSONEq(t, `{"message":"upstream temporarily unavailable"}`, string(clean))
	require.False(t, truncated)
}

func TestImageTaskLogCaptureOverflowDoesNotTurnSuccessfulStreamIntoFailure(t *testing.T) {
	c := NewImageTaskLogCapture()
	c.limit = 128
	c.Write([]byte("data: {\"type\":\"image_generation.completed\",\"b64_json\":\""+strings.Repeat("A", 512)+"\"}\n\n"), true)
	_, failed := c.Result(true)
	require.False(t, failed, "capture size limit is not a generation failure")
}

func TestImageTaskLogDownloadsUseExistingPublicHostPolicyAndCompactAvailableResults(t *testing.T) {
	r := &imageLogMemoryRepo{}
	upstream := &httpUpstreamRecorder{resp: b64BackfillImageResponse(200, "image/png", b64BackfillPNGBytes)}
	s := NewImageTaskLogService(r, &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream})
	e := &ImageTaskLogEntry{TaskID: "urls", UserID: 7}
	s.Start(context.Background(), e)
	s.Finish(context.Background(), e, 200, []byte(`{"data":[{"url":"https://127.0.0.1/private"},{"url":"https://cdn.example.org/cat.png"}]}`), false)
	require.Equal(t, 2, r.entry.ItemCount)
	require.Equal(t, 1, r.entry.SuccessCount)
	data, _, err := s.Content(context.Background(), 7, e.TaskID, 0)
	require.NoError(t, err)
	require.Equal(t, b64BackfillPNGBytes, data)
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.True(t, HTTPUpstreamPublicHostsOnly(req.Context()))
	require.Empty(t, req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("Cookie"))
}

func TestImageTaskLogFailureReason(t *testing.T) {
	const reason = "参考图数量超过上限"
	r := &imageLogMemoryRepo{}
	s := NewImageTaskLogService(r, nil)
	defer s.Stop()
	entry := &ImageTaskLogEntry{TaskID: "img_failed", UserID: 7}
	s.Start(t.Context(), entry)
	entry.UpstreamStatusCode = 502
	entry.UpstreamResponseBody = []byte(`{"error":{"message":"参考图数量超过上限"},"token":"omit-secret"}`)
	s.Finish(t.Context(), entry, 502, []byte(`{"error":{"message":"Upstream service temporarily unavailable"}}`), false)
	require.Equal(t, reason, r.entry.ErrorMessage)
	require.Equal(t, ImageTaskStatusFailed, r.entry.Status)
}

func TestImageTaskLogSafeFailuresForBothRoles(t *testing.T) {
	for _, kind := range []string{TaskLogTypeImage, TaskLogTypeBatchImage} {
		for _, admin := range []bool{false, true} {
			row := TaskLog{Type: kind, Status: TaskLogStatusFailed, ErrorMessage: `provider: {"message":"success","data":{"fail_reason":"输入内容未通过审核 https://channel.example/secret Bearer omit-key"},"token":"omit-token"}`}
			if admin {
				row.RedactForList()
			} else {
				row.RedactForUser()
			}
			require.Contains(t, row.ErrorMessage, "输入内容未通过审核")
			require.NotContains(t, row.ErrorMessage, "channel.example")
			require.NotContains(t, row.ErrorMessage, "omit-")
			require.NotContains(t, row.ErrorMessage, "success")
		}
	}
}

func TestImageTaskLogFailureSourceAndBatchOutput(t *testing.T) {
	const nested = `{"error":{"message":"provider: {\"message\":\"success\",\"data\":{\"fail_reason\":\"分辨率不支持\"}}"}}`
	safe, truncated := sanitizeImageTaskLogDiagnosticJSON([]byte(nested), true)
	require.False(t, truncated)
	require.Equal(t, "分辨率不支持", ImageTaskFailureMessage("[REDACTED]", safe))
	require.Equal(t, "Storage failed", ImageTaskFailureMessage("Storage failed", safe))
	require.NotContains(t, ImageTaskFailureMessage("[REDACTED]", []byte(`{"message":"success"}`)), "success")
	message := `provider: {"error":{"message":"不支持该尺寸 https://channel.example/secret Bearer omit-key"}}`
	code := "https://channel.example/code"
	item := &BatchImageItem{Status: BatchImageItemStatusFailed, ErrorMessage: &message, ErrorCode: &code}
	require.NotContains(t, BatchImageItemToPublic(item).Error.Code, "channel.example")
	require.NotContains(t, batchImageZipErrorsFromItems([]*BatchImageItem{item})[0].Code, "channel.example")
	for _, msg := range []string{BatchImageItemToPublic(item).Error.Message, batchImageZipErrorsFromItems([]*BatchImageItem{item})[0].Message} {
		require.Contains(t, msg, "不支持该尺寸")
		require.NotContains(t, msg, "channel.example")
		require.NotContains(t, msg, "omit-key")
	}
}

func TestImageTaskLogDataFailureBeforeRedaction(t *testing.T) {
	raw, truncated := sanitizeImageTaskLogDiagnosticJSON([]byte(`{"message":"success","data":{"fail_reason":"素材不符合要求","private":"omit-secret"}}`), true)
	require.False(t, truncated)
	require.NotContains(t, string(raw), "omit-secret")
	require.Equal(t, "素材不符合要求", ImageTaskFailureMessage("Upstream request failed", raw))
}

func TestBatchImageFailureMessageFallback(t *testing.T) {
	items := []string{"[REDACTED]", "upstream provider operation failed", `provider: {"error":`, "参考图审核失败"}
	require.Equal(t, "参考图审核失败", BatchImageFailureMessage(BatchImageJobStatusCompleted, "", items))
	require.Equal(t, "整批格式错误", BatchImageFailureMessage(BatchImageJobStatusFailed, "整批格式错误", items))
	require.Equal(t, imageFailureUnavailable, BatchImageFailureMessage(BatchImageJobStatusCompleted, "", items[:1]))
}
