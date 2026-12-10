package service

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 用真正的原生响应转换器验证：即使客户端写入失败，生成张数仍可计费，原图仍可下载。
func TestNativeImageOutputSurvivesCancelledClientAndCaptureLimit(t *testing.T) {
	repo := &imageLogMemoryRepo{}
	logs := NewImageTaskLogService(repo, nil)
	defer logs.Stop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/images/generations", nil)
	capture := NewImageTaskLogCapture()
	defer capture.ReleaseNativeResults()
	capture.limit = 8
	SetImageTaskLogCapture(c, capture)
	c.Writer = &closedNativeImageClient{ResponseWriter: c.Writer, capture: capture}
	entry := ImageTaskLogEntry{UserID: 1}
	logs.Start(ctx, &entry)
	cancel()
	payload := `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"` + base64.StdEncoding.EncodeToString(b64BackfillPNGBytes) + `"}}]}}]}`
	upstream := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}
	_, generated, _, err := (&OpenAIGatewayService{}).writeNativeImagesResponse(c, upstream, &OpenAIImagesRequest{}, "test-image")
	require.NoError(t, err)
	require.Equal(t, 1, generated)
	body, failed := capture.Result(false)
	if !logs.FinishNativeCapture(entry, capture) {
		logs.FinishAsync(entry, http.StatusGatewayTimeout, body, failed)
	}
	logs.Stop()
	require.Equal(t, "completed", repo.entry.Status)
	require.Equal(t, 1, repo.entry.SuccessCount)
	data, mime, err := logs.Content(t.Context(), 1, entry.TaskID, 0)
	require.NoError(t, err)
	require.Equal(t, "image/png", mime)
	require.Equal(t, b64BackfillPNGBytes, data)
}

type closedNativeImageClient struct {
	gin.ResponseWriter
	capture *ImageTaskLogCapture
}

func (w *closedNativeImageClient) Write(b []byte) (int, error) {
	w.capture.Write(b, false)
	return 0, io.ErrClosedPipe
}
func (w *closedNativeImageClient) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
