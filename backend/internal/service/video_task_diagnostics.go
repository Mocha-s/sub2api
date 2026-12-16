package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
)

const (
	VideoDiagnosticsReadLimit    = 4 << 20
	videoDiagnosticsRequestLimit = 64 << 10
	videoRedacted                = "[REDACTED]"
)

// VideoTaskDiagnostics is only returned by the admin task detail route.
type VideoTaskDiagnostics struct {
	TaskID                        string         `json:"task_id"`
	Status                        string         `json:"status"`
	ProviderStatus                string         `json:"provider_status"`
	ErrorMessage                  string         `json:"error_message"`
	RequestBody                   map[string]any `json:"request_body"`
	RequestBodyTruncated          bool           `json:"request_body_truncated"`
	UpstreamResponseBody          map[string]any `json:"upstream_response_body"`
	UpstreamResponseBodyTruncated bool           `json:"upstream_response_body_truncated"`
}

// SanitizeVideoTaskPublicResponse removes provider-owned links from JSON sent to API clients.
// The gateway's authenticated content endpoint remains the only media delivery path.
func SanitizeVideoTaskPublicResponse(body []byte) []byte {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return body
	}
	sanitizeVideoPublicResponseValue(&value)
	encoded, err := json.Marshal(value)
	if err != nil {
		return body
	}
	return encoded
}

func sanitizeVideoPublicResponseValue(value *any) {
	switch v := (*value).(type) {
	case map[string]any:
		for key, child := range v {
			normalized := auditNormalizeBodyKey(key)
			if normalized == "url" || normalized == "resulturl" || normalized == "videourl" ||
				normalized == "downloadurl" || normalized == "outputurl" || normalized == "mediaurl" ||
				normalized == "upstreambaseurl" || strings.Contains(normalized, "signedurl") {
				delete(v, key)
				continue
			}
			if message, ok := child.(string); ok && normalized == "message" {
				v[key] = sanitizeVideoFailureText(message)
				continue
			}
			sanitizeVideoPublicResponseValue(&child)
			v[key] = child
		}
	case []any:
		for i := range v {
			sanitizeVideoPublicResponseValue(&v[i])
		}
	}
}

func NewVideoTaskDiagnostics(task *VideoTask) *VideoTaskDiagnostics {
	detail := &VideoTaskDiagnostics{
		TaskID:         task.PublicTaskID,
		Status:         TaskLogStatus(TaskLogTypeVideo, string(task.Status)),
		ProviderStatus: sanitizeVideoFailureText(task.ProviderStatus),
		ErrorMessage:   videoTaskFailureReason(task.Status, sanitizeVideoFailureText(task.ErrorMessage)),
	}
	if detail.ErrorMessage == videoFailureReasonUnavailable && task.ProviderStatus != "local_timeout" {
		var response map[string]any
		if json.Unmarshal(task.ResponseBody, &response) == nil && videoResponseMatchesStatus(response, task.Status) {
			detail.ErrorMessage = videoTaskFailureReason(task.Status, openAIVideoFailureMessage(response))
		}
	}
	detail.RequestBody, detail.RequestBodyTruncated = videoDiagnosticsRequest(task.RequestBody)
	detail.UpstreamResponseBody, detail.UpstreamResponseBodyTruncated = videoDiagnosticsResponse(task.ResponseBody)
	return detail
}

func videoResponseMatchesStatus(response map[string]any, status VideoTaskStatus) bool {
	raw := openAIVideoString(response, "status")
	if raw == "" {
		data, _ := response["data"].(map[string]any)
		raw = openAIVideoString(data, "status")
	}
	return raw == "" || NormalizeOpenAIVideoStatus(raw) == status
}

func videoDiagnosticsRequest(raw []byte) (map[string]any, bool) {
	if len(raw) > VideoDiagnosticsReadLimit {
		return nil, true
	}
	if !json.Valid(raw) {
		return nil, false
	}
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil || body == nil {
		return nil, false
	}
	redactVideoRequestValue(body, "")
	encoded, err := json.Marshal(body)
	if err != nil || len(encoded) > videoDiagnosticsRequestLimit {
		return nil, true
	}
	return body, false
}

func videoDiagnosticsResponse(raw []byte) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	if len(raw) > VideoDiagnosticsReadLimit {
		return nil, true
	}
	if !json.Valid(raw) {
		return nil, false
	}
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&body) != nil || body == nil {
		return nil, false
	}
	var safe any = body
	sanitizeVideoPublicResponseValue(&safe)
	body = sanitizeMediaDiagnosticResponseValue(safe).(map[string]any)
	encoded, err := json.Marshal(body)
	if err != nil || len(encoded) > videoDiagnosticsRequestLimit {
		return nil, true
	}
	return body, false
}

// sanitizeVideoUpstreamDiagnosticBody is for newly persisted HTTP error bodies.
// It leaves provider control flow and client-facing errors untouched.
func sanitizeVideoUpstreamDiagnosticBody(raw []byte) []byte {
	body, truncated := videoDiagnosticsResponse(raw)
	if body == nil || truncated {
		return nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil
	}
	return encoded
}

func videoTaskUpstreamErrorResponse(err error) []byte {
	var upstreamErr *OpenAIVideoUpstreamError
	if !errors.As(err, &upstreamErr) || upstreamErr == nil {
		return nil
	}
	return sanitizeVideoUpstreamDiagnosticBody(upstreamErr.RawBody)
}

var (
	videoCredentialPattern = regexp.MustCompile(`(?i)\b(?:(?:bearer|basic)\s+[^,\s"']+|sk-[a-z0-9_-]{12,}|(?:api[_-]?key|authorization|password|token|secret|cookie|signature)\s*["']?\s*[:=]\s*["']?(?:(?:bearer|basic)\s+)?[^,\s"']+)`)
	videoURLPattern        = regexp.MustCompile(`(?i)(?:https?:)?//[^\s"'<>]+`)
	// Stop at Chinese punctuation so that an adjacent failure reason survives.
	videoFailureLinkPattern = regexp.MustCompile(`(?i)(?:(?:https?:)?//|\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b|\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b)[^\s"'<>，。；！？、）】]*`)
	videoJSONPattern        = regexp.MustCompile(`\{\s*"|\[\s*["{]`)
)

func sanitizeVideoFailureText(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	// A provider may echo a JSON payload or inline media in a message.
	if videoJSONPattern.MatchString(message) || strings.Contains(strings.ToLower(message), ";base64,") {
		return videoRedacted
	}
	message = videoFailureLinkPattern.ReplaceAllString(message, "[upstream URL redacted]")
	message = sanitizeUpstreamErrorMessage(message)
	message = videoCredentialPattern.ReplaceAllString(message, videoRedacted)
	message = logredact.RedactText(message, "api_key", "apikey", "authorization", "token", "secret", "cookie", "signature")
	return truncateString(message, openAIVideoMaxErrorBodySize)
}

// SanitizeVideoFailureMessage is the public-safe provider failure reason.
func SanitizeVideoFailureMessage(message string) string {
	return sanitizeVideoFailureText(message)
}

// The generic ops sanitizer does not strip signed URLs or inline media.
func redactVideoRequestValue(value any, fieldName string) any {
	switch v := value.(type) {
	case map[string]any:
		for k, field := range v {
			key := auditNormalizeBodyKey(k)
			if isSensitiveKey(k) || isAuditSensitiveBodyKey(k) || strings.HasSuffix(key, "authorization") ||
				key == "auth" || key == "inlinedata" || key == "data" ||
				strings.Contains(key, "base64") || strings.Contains(key, "b64") {
				v[k] = videoRedacted
			} else {
				v[k] = redactVideoRequestValue(field, key)
			}
		}
	case []any:
		for i, child := range v {
			v[i] = redactVideoRequestValue(child, fieldName)
		}
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		if strings.HasPrefix(lower, "data:") || strings.Contains(lower, ";base64,") {
			return videoRedacted
		}
		switch fieldName {
		case "image", "video", "audio", "images", "videos", "audios", "inputreference",
			"referenceimages", "referencevideos", "referenceaudios", "imageurl", "videourl", "audiourl":
			if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "//") {
				return videoRedacted
			}
		}
		v = videoURLPattern.ReplaceAllStringFunc(v, func(link string) string {
			if i := strings.IndexAny(link, "?#"); i >= 0 {
				link = link[:i]
			}
			if strings.Contains(link, "@") {
				return videoRedacted
			}
			return link
		})
		return videoCredentialPattern.ReplaceAllString(v, videoRedacted)
	}
	return value
}
