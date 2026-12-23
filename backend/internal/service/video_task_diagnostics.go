package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
)

const (
	// Video requests may contain several inline reference images. Read enough
	// of the retained request to parse those envelopes before redaction. The
	// response is still bounded by videoDiagnosticsRequestLimit after
	// credentials are removed.
	VideoDiagnosticsReadLimit    = 64 << 20
	videoDiagnosticsRequestLimit = VideoDiagnosticsReadLimit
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
	removeFailedVideoModelFields(value, false)
	sanitizeVideoResponse(value, true)
	encoded, err := json.Marshal(value)
	if err != nil {
		return body
	}
	return encoded
}

// Admin diagnostic payloads keep provider error codes and messages after
// credential and URL redaction. Client responses also hide channel names.
func sanitizeVideoResponse(value any, public bool) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			normalized := auditNormalizeBodyKey(key)
			if normalized == "url" || normalized == "resulturl" || normalized == "videourl" ||
				normalized == "downloadurl" || normalized == "outputurl" || normalized == "mediaurl" ||
				normalized == "upstreambaseurl" || strings.Contains(normalized, "signedurl") {
				delete(v, key)
				continue
			}
			if text, ok := child.(string); ok {
				if public {
					switch normalized {
					case "message", "error", "errormessage", "failreason", "failurereason", "reason", "detail":
						v[key] = SanitizeVideoFailureMessage(text)
					case "code", "errorcode":
						v[key] = sanitizeVideoFailureCode(text)
					case "type":
						if videoChannelCode.MatchString(text) {
							v[key] = "invalid_request_error"
						}
					}
				} else if normalized == "message" || normalized == "error" || normalized == "errormessage" ||
					normalized == "failreason" || normalized == "failurereason" || normalized == "reason" || normalized == "detail" {
					v[key] = sanitizeVideoFailureText(text)
				}
			} else {
				sanitizeVideoResponse(child, public)
			}
		}
	case []any:
		for _, item := range v {
			sanitizeVideoResponse(item, public)
		}
	}
}

// removeFailedVideoModelFields prevents provider-owned model IDs from being
// exposed in failed raw responses when no trustworthy client mapping is
// available at the serialization boundary.
func removeFailedVideoModelFields(value any, failedAncestor bool) {
	switch v := value.(type) {
	case map[string]any:
		failed := failedAncestor
		if status := openAIVideoString(v, "status"); status != "" {
			normalized := NormalizeOpenAIVideoStatus(status)
			failed = failed || normalized == VideoTaskStatusFailed || normalized == VideoTaskStatusExpired
		}
		for key, child := range v {
			if failed && auditNormalizeBodyKey(key) == "model" {
				delete(v, key)
				continue
			}
			removeFailedVideoModelFields(child, failed)
		}
	case []any:
		for _, child := range v {
			removeFailedVideoModelFields(child, failedAncestor)
		}
	}
}

// VideoTaskFailureMessage only reads a matching terminal response when the
// stored reason is missing. Never replace a local timeout with a poll result.
func VideoTaskFailureMessage(status VideoTaskStatus, providerStatus, stored string, raw []byte) string {
	reason := videoTaskFailureReason(status, videoFailureText(stored))
	if reason != videoFailureReasonUnavailable || providerStatus == "local_timeout" || len(raw) == 0 || len(raw) > VideoDiagnosticsReadLimit {
		return reason
	}
	var response map[string]any
	if json.Unmarshal(raw, &response) != nil || !videoResponseMatchesStatus(response, status) {
		return reason
	}
	return videoTaskFailureReason(status, videoFailureText(openAIVideoFailureField(response)))
}

func NewVideoTaskDiagnostics(task *VideoTask) *VideoTaskDiagnostics {
	detail := &VideoTaskDiagnostics{
		TaskID:         task.PublicTaskID,
		Status:         TaskLogStatus(TaskLogTypeVideo, string(task.Status)),
		ProviderStatus: sanitizeVideoFailureText(task.ProviderStatus),
		ErrorMessage:   VideoTaskFailureMessage(task.Status, task.ProviderStatus, task.ErrorMessage, task.ResponseBody),
	}
	detail.RequestBody, detail.RequestBodyTruncated = videoDiagnosticsRequest(task.RequestBody)
	detail.UpstreamResponseBody, detail.UpstreamResponseBodyTruncated = videoDiagnosticsResponse(task.ResponseBody)
	if task.Status == VideoTaskStatusFailed || task.Status == VideoTaskStatusExpired {
		removeFailedVideoModelFields(detail.UpstreamResponseBody, true)
	}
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
	removeFailedVideoModelFields(body, false)
	sanitizeVideoResponse(body, false)
	body = sanitizeMediaDiagnosticResponseValue(body).(map[string]any)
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
	removeFailedVideoModelFields(body, true)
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

// Some providers put an entire HTTP error after a prefix in error.message.
// Read only the failure text, never the surrounding request or metadata.
func videoFailureText(message string) string {
	for depth := 0; depth < 2 && videoJSONPattern.MatchString(message); depth++ {
		start := strings.IndexByte(message, '{')
		var body map[string]any
		if start < 0 || len(message) > videoDiagnosticsRequestLimit || json.Unmarshal([]byte(message[start:]), &body) != nil {
			return videoFailureReasonUnavailable
		}
		if body["prompt"] != nil || body["input"] != nil {
			return videoFailureReasonUnavailable
		}
		message = videoTaskFailureReason(VideoTaskStatusFailed, openAIVideoFailureField(body))
	}
	text := sanitizeVideoFailureText(message)
	if strings.EqualFold(text, videoRedacted) || text == "[upstream URL redacted]" {
		return videoFailureReasonUnavailable
	}
	return text
}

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

const videoChannelPattern = `mega[-_ ]?ai|cangyuan|沧元|seedance|jimeng|new[-_ ]?api`
const videoChannelNamePattern = `mega[-_ ]?ai|cangyuan|沧元|jimeng|new[-_]?api|minimax-h3-f-fast`

var (
	videoWrappedError  = regexp.MustCompile(`(?i)error:\s*code=\S+\s+reason="[^"]*"\s+message=`)
	videoSizeError     = regexp.MustCompile(`(?i)unsupported (?:(?:mega[-_ ]?ai|seedance) size\b|video size\b)`)
	videoChannelCode   = regexp.MustCompile(`(?i)` + videoChannelPattern + `|minimax-h3-f-fast`)
	videoChannelName   = regexp.MustCompile(`(?i)` + videoChannelNamePattern)
	videoSeedanceName  = regexp.MustCompile(`(?i)\bseedance\b`)
	videoChannelPrefix = regexp.MustCompile(`(?i)^(?:invalid jimeng OpenAI video create JSON|` + videoChannelPattern + `)\s*[:：]\s*`)
)

// SanitizeVideoFailureMessage is for errors only. A public model name or a
// prompt can legitimately contain a word also used by a video adapter.
func SanitizeVideoFailureMessage(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return ""
	}
	// Historical ApplicationError.Error() uses %q. Decode only its quoted
	// message and discard the outer context, metadata and optional cause.
	if loc := videoWrappedError.FindStringIndex(message); loc != nil {
		quoted, err := strconv.QuotedPrefix(message[loc[1]:])
		if err != nil {
			return "Video request failed. Check the request and try again."
		}
		message, _ = strconv.Unquote(quoted)
	}
	if videoSizeError.MatchString(message) {
		return unsupportedVideoSizeMessage
	}
	lower := strings.ToLower(message)
	if strings.Contains(lower, "model minimax-h3-f-fast does not support resolution 768p") {
		return unsupportedVideo768pMessage
	}
	if strings.Contains(lower, "error: code=") || strings.Contains(lower, "metadata=map[") {
		return "Video request failed. Check the request and try again."
	}
	message = videoFailureText(message)
	message = videoChannelPrefix.ReplaceAllString(message, "")
	if message == "" {
		return "Video request failed. Check the request and try again."
	}
	message = videoChannelName.ReplaceAllString(message, "Video service")
	matches := videoSeedanceName.FindAllStringIndex(message, -1)
	if len(matches) == 0 {
		return message
	}
	var safe strings.Builder
	offset := 0
	for _, match := range matches {
		end := match[1]
		if end+1 < len(message) && message[end] == '-' && message[end+1] >= '0' && message[end+1] <= '9' {
			continue
		}
		safe.WriteString(message[offset:match[0]])
		safe.WriteString("Video service")
		offset = end
	}
	safe.WriteString(message[offset:])
	return safe.String()
}

func sanitizeVideoFailureCode(code string) string {
	if videoChannelCode.MatchString(code) || strings.Contains(strings.ToLower(code), "error: code=") {
		return "VIDEO_GENERATION_FAILED"
	}
	return sanitizeVideoFailureText(code)
}

// The generic ops sanitizer does not strip signed URLs or inline media.
func redactVideoRequestValue(value any, fieldName string) any {
	return redactVideoRequestValueWithContext(value, fieldName, isVideoDiagnosticMediaField(fieldName))
}

func redactVideoRequestValueWithContext(value any, fieldName string, mediaContext bool) any {
	switch v := value.(type) {
	case map[string]any:
		for k, field := range v {
			key := auditNormalizeBodyKey(k)
			childMediaContext := mediaContext || isVideoDiagnosticMediaField(key)
			preserveInlineData := mediaContext && isVideoDiagnosticInlineDataField(key)
			if !preserveInlineData && (isSensitiveKey(k) || isAuditSensitiveBodyKey(k) || strings.HasSuffix(key, "authorization") ||
				key == "auth" || key == "data" ||
				strings.Contains(key, "base64") || strings.Contains(key, "b64")) {
				v[k] = videoRedacted
			} else {
				v[k] = redactVideoRequestValueWithContext(field, key, childMediaContext)
			}
		}
	case []any:
		for i, child := range v {
			v[i] = redactVideoRequestValueWithContext(child, fieldName, mediaContext)
		}
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		if !mediaContext && (strings.HasPrefix(lower, "data:") || strings.Contains(lower, ";base64,")) {
			return videoRedacted
		}
		if !mediaContext {
			switch fieldName {
			case "image", "video", "audio", "images", "videos", "audios", "inputreference",
				"referenceimages", "referencevideos", "referenceaudios", "imageurl", "videourl", "audiourl":
				if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "//") {
					return videoRedacted
				}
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

// Media field names establish a context in which inline image, video, and
// audio payloads are retained for administrator diagnostics. Credentials still
// go through the redaction path above.
func isVideoDiagnosticMediaField(key string) bool {
	switch key {
	case "image", "images", "referenceimage", "referenceimages", "inputimage", "inputimages",
		"imageurl", "imageurls", "referenceimageurl", "referenceimageurls", "firstframe", "lastframe",
		"video", "videos", "referencevideo", "referencevideos", "videourl", "videourls",
		"referencevideourl", "referencevideourls", "audio", "audios", "referenceaudio", "referenceaudios",
		"audiourl", "audiourls", "referenceaudiourl", "referenceaudiourls", "inlinedata":
		return true
	default:
		return false
	}
}

func isVideoDiagnosticInlineDataField(key string) bool {
	switch key {
	case "data", "b64json":
		return true
	default:
		return false
	}
}
