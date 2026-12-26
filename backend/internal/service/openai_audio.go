package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// ForwardAudio forwards the documented audio endpoints without decoding the
// model-specific request or response. Speech providers return either JSON task
// records or raw audio bytes, so both are passed through unchanged.
func (s *OpenAIGatewayService) ForwardAudio(ctx context.Context, c *gin.Context, account *Account, endpoint string, body []byte) (*OpenAIForwardResult, error) {
	if s == nil || c == nil || c.Request == nil || account == nil {
		return nil, fmt.Errorf("audio service, request, and account are required")
	}
	path, err := normalizeAudioEndpoint(endpoint)
	if err != nil {
		return nil, err
	}

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	baseURL := account.GetOpenAIFormatBaseURL()
	if baseURL == "" {
		baseURL = "https://api.openai.com"
	}
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	targetURL := buildOpenAIEndpointURL(validatedURL, path)
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("invalid audio endpoint: %w", err)
	}
	parsedURL.RawQuery = c.Request.URL.RawQuery

	upstreamCtx, release := detachUpstreamContext(ctx)
	defer release()
	req, err := http.NewRequestWithContext(upstreamCtx, c.Request.Method, parsedURL.String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build audio upstream request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType := strings.TrimSpace(c.GetHeader("Content-Type")); contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if accept := strings.TrimSpace(c.GetHeader("Accept")); accept != "" {
		req.Header.Set("Accept", accept)
	} else {
		req.Header.Set("Accept", "application/json, audio/*")
	}
	for key, values := range c.Request.Header {
		if openaiCCRawAllowedHeaders[strings.ToLower(key)] {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
	}
	account.ApplyHeaderOverrides(req.Header)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	started := time.Now()
	resp, err := s.doOpenAIUpstream(req, proxyURL, account)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer resp.Body.Close()
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("read audio upstream response: %w", err)
	}
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	responseHeaders := make(http.Header)
	writeOpenAIPassthroughResponseHeaders(responseHeaders, resp.Header, s.responseHeaderFilter)
	result := &OpenAIForwardResult{
		RequestID:           firstNonEmptyString(resp.Header.Get("x-request-id"), resp.Header.Get("request-id")),
		UpstreamHeaders:     resp.Header,
		ResponseHeaders:     responseHeaders,
		Model:               strings.TrimSpace(c.Query("model")),
		UpstreamEndpoint:    path,
		Duration:            time.Since(started),
		AudioResponseBody:   responseBody,
		AudioContentType:    contentType,
		AudioStatusCode:     resp.StatusCode,
		AudioTaskID:         audioResponseString(responseBody, "data.task_id", "task_id", "data.id", "id"),
		AudioTaskStatus:     audioResponseString(responseBody, "data.status", "status", "data.task.status"),
		AudioBillingSeconds: audioResponseNumber(responseBody, "data.usage.billing_seconds", "usage.billing_seconds"),
	}
	if result.AudioTaskID == "" {
		result.AudioTaskID = strings.TrimSpace(resp.Header.Get("X-Cangyuan-Task-Id"))
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return result, fmt.Errorf("audio upstream returned status %d", resp.StatusCode)
	}
	return result, nil
}

func audioResponseString(body []byte, paths ...string) string {
	if !json.Valid(body) {
		return ""
	}
	for _, path := range paths {
		if value := strings.TrimSpace(gjson.GetBytes(body, path).String()); value != "" {
			return value
		}
	}
	return ""
}

func audioResponseNumber(body []byte, paths ...string) float64 {
	if !json.Valid(body) {
		return 0
	}
	for _, path := range paths {
		if value := gjson.GetBytes(body, path); value.Type == gjson.Number && value.Float() > 0 && !math.IsInf(value.Float(), 0) {
			return value.Float()
		}
	}
	return 0
}

func normalizeAudioEndpoint(endpoint string) (string, error) {
	path := strings.TrimSpace(endpoint)
	if parsed, err := url.Parse(path); err == nil {
		path = parsed.Path
	}
	path = "/" + strings.Trim(path, "/")
	if path == "/v1/audio/speech" || path == "/v1/audio/voices" {
		return path, nil
	}
	if strings.HasPrefix(path, "/v1/audio/tasks/") {
		taskID := strings.TrimPrefix(path, "/v1/audio/tasks/")
		if taskID != "" && !strings.ContainsAny(taskID, "/?#\\") {
			return path, nil
		}
	}
	return "", fmt.Errorf("unsupported audio endpoint: %s", endpoint)
}
