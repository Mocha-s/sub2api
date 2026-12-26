//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestForwardAudioSpeechForwardsJSONAndBinaryResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte(`{"model":"seed-audio-1.5","input":"hello","voice_id":"voice-1"}`)
	for _, tc := range []struct {
		name, contentType string
		response          []byte
	}{
		{name: "json", contentType: "application/json", response: []byte(`{"data":{"task_id":"task-a","task":{"status":"completed"}},"usage":{"billing_seconds":12}}`)},
		{name: "binary", contentType: "audio/mpeg", response: []byte("audio-bytes")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{tc.contentType}},
				Body:       io.NopCloser(bytes.NewReader(tc.response)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: recorder}
			account := &Account{ID: 7, Concurrency: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "upstream-key", "base_url": "https://audio.example"}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/audio/speech?model=seed-audio-1.5", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			result, err := svc.ForwardAudio(context.Background(), c, account, "/v1/audio/speech", body)

			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "https://audio.example/v1/audio/speech?model=seed-audio-1.5", recorder.lastReq.URL.String())
			require.Equal(t, "Bearer upstream-key", recorder.lastReq.Header.Get("Authorization"))
			require.Equal(t, body, recorder.lastBody)
			require.Equal(t, tc.contentType, result.AudioContentType)
			require.Equal(t, tc.response, result.AudioResponseBody)
			require.Equal(t, http.StatusOK, result.AudioStatusCode)
			if tc.name == "json" {
				require.Equal(t, "task-a", result.AudioTaskID)
				require.Equal(t, "completed", result.AudioTaskStatus)
				require.Equal(t, 12.0, result.AudioBillingSeconds)
			}
		})
	}
}

func TestForwardAudioVoiceListPreservesQueryAndJSONResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const responseBody = `{"voices":[{"voice_id":"voice-1","status":"active"}]}`
	recorder := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewBufferString(responseBody)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: recorder}
	account := &Account{ID: 8, Concurrency: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "upstream-key", "base_url": "https://audio.example/v1"}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/audio/voices?model=voice-clone-tts", nil)

	result, err := svc.ForwardAudio(context.Background(), c, account, "/v1/audio/voices", nil)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "https://audio.example/v1/audio/voices?model=voice-clone-tts", recorder.lastReq.URL.String())
	require.Equal(t, http.MethodGet, recorder.lastReq.Method)
	require.Equal(t, []byte(responseBody), result.AudioResponseBody)
	require.Equal(t, "application/json", result.AudioContentType)
}

func TestNormalizeAudioEndpointOnlyAllowsDocumentedRoutes(t *testing.T) {
	for _, endpoint := range []string{
		"/v1/audio/speech",
		"/v1/audio/voices",
		"/v1/audio/tasks/task_123",
	} {
		got, err := normalizeAudioEndpoint(endpoint)
		require.NoError(t, err)
		require.Equal(t, endpoint, got)
	}
	for _, endpoint := range []string{"/v1/audio/tasks/", "/v1/audio/tasks/task_123/content", "/v1/audio/transcriptions"} {
		_, err := normalizeAudioEndpoint(endpoint)
		require.Error(t, err)
	}
}

func TestAudioResponseBillingSecondsRequiresReliableUnits(t *testing.T) {
	for _, seconds := range []string{"0", "-1", "true", "1e999", "null", `"12"`} {
		require.Zero(t, audioResponseNumber([]byte(`{"usage":{"billing_seconds":`+seconds+`}}`), "usage.billing_seconds"))
	}
	require.Equal(t, 12.0, audioResponseNumber([]byte(`{"data":{"usage":{"billing_seconds":12}}}`), "data.usage.billing_seconds"))
}
