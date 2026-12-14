//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestForwardOpenAIImagesAPIKey_RetriesJSONEditsAsMultipartOnConvertFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBuf.Bytes())
	body := []byte(`{"model":"gpt-image-2.6","prompt":"edit","n":1,"watermark":false,"metadata":{"ratio":"16:9"},"size":"1088x608","images":[{"image_url":"` + dataURL + `"},"` + dataURL + `"],"mask":{"image_url":"` + dataURL + `"}}`)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"convert_request_failed","message":"Reference image was not delivered correctly","type":"upstream_error"}}`)),
		},
		{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"created":1,"data":[{"b64_json":"aGVsbG8="}]}`)),
		},
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{
		ID:          601,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://image-upstream.example", "model_mapping": map[string]any{"gpt-image-2.6": "gpt-image-2.6-up"}},
	}

	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.DeliveredImageCount)
	require.Len(t, upstream.requests, 2)
	require.Equal(t, http.StatusOK, rec.Code)

	retry := upstream.requests[1]
	require.Equal(t, "https://image-upstream.example/v1/images/edits", retry.URL.String())
	mediaType, params, err := mime.ParseMediaType(retry.Header.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/form-data", mediaType)

	fields := map[string][]string{}
	files := map[string]int{}
	reader := multipart.NewReader(bytes.NewReader(upstream.bodies[1]), params["boundary"])
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		data, _ := io.ReadAll(part)
		if part.FileName() != "" {
			require.Equal(t, pngBuf.Bytes(), data)
			require.Equal(t, "image/png", part.Header.Get("Content-Type"))
			files[part.FormName()]++
			continue
		}
		fields[part.FormName()] = append(fields[part.FormName()], string(data))
	}
	require.Equal(t, map[string]int{"image[]": 2, "mask": 1}, files)
	require.Equal(t, []string{"gpt-image-2.6-up"}, fields["model"])
	require.Equal(t, []string{"edit"}, fields["prompt"])
	require.Equal(t, []string{"1"}, fields["n"])
	require.Equal(t, []string{"false"}, fields["watermark"])
	require.Equal(t, []string{"1088x608"}, fields["size"])
	require.NotContains(t, fields, "metadata")
}

func TestShouldRetryOpenAIImagesEditsAsMultipart(t *testing.T) {
	convert := []byte(`{"error":{"code":"convert_request_failed"}}`)
	edits := &OpenAIImagesRequest{Endpoint: openAIImagesEditsEndpoint, InputImageURLs: []string{"https://x/a.png"}}
	require.True(t, shouldRetryOpenAIImagesEditsAsMultipart(edits, convert))
	// 2026-12-14 苍元 switched to 400 invalid_request with the same message.
	require.True(t, shouldRetryOpenAIImagesEditsAsMultipart(edits, []byte(`{"error":{"code":"invalid_request","message":"Reference image was not delivered correctly, please re-upload and retry.","type":"invalid_request_error"}}`)))
	require.False(t, shouldRetryOpenAIImagesEditsAsMultipart(edits, []byte(`{"error":{"code":"invalid_request","message":"prompt too long"}}`)))
	require.False(t, shouldRetryOpenAIImagesEditsAsMultipart(edits, []byte(`{"error":{"code":"rate_limit"}}`)))
	require.False(t, shouldRetryOpenAIImagesEditsAsMultipart(&OpenAIImagesRequest{Endpoint: openAIImagesEditsEndpoint, Multipart: true, InputImageURLs: []string{"x"}}, convert))
	require.False(t, shouldRetryOpenAIImagesEditsAsMultipart(&OpenAIImagesRequest{Endpoint: "/v1/images/generations"}, convert))
}
