package service

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const (
	cangyuanMJMaxChars   = 8 << 20
	cangyuanMJDirectHost = "direct-api.cangyuansuanli.cn"
)

func isMidjourneyImagineContract(model string) bool {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "midjourney", "mj2-midjourney":
		return true
	}
	return false
}

// Only these two first-party contracts use this conversion. In particular,
// enabling async polling on another provider does not change its wire format.
func isCangyuanMJImagine(baseURL, model string) bool {
	if !isMidjourneyImagineContract(model) {
		return false
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "ai.cangyuansuanli.cn", cangyuanMJDirectHost, "cangyuansuanli.cn":
		return true
	}
	return false
}

// cangyuanMJDirectTargetURL changes only the host of a URL that has already
// been constructed from and validated against the configured account base URL.
func cangyuanMJDirectTargetURL(target string) (string, error) {
	u, err := url.Parse(target)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("invalid Cangyuan direct image URL")
	}
	if strings.EqualFold(u.Hostname(), cangyuanMJDirectHost) {
		return target, nil
	}
	if !strings.EqualFold(u.Hostname(), "ai.cangyuansuanli.cn") && !strings.EqualFold(u.Hostname(), "cangyuansuanli.cn") {
		return "", fmt.Errorf("Cangyuan Base64 images require the direct-api node")
	}
	if port := u.Port(); port != "" {
		u.Host = cangyuanMJDirectHost + ":" + port
	} else {
		u.Host = cangyuanMJDirectHost
	}
	return u.String(), nil
}

type cangyuanMJRequest struct {
	Model          string   `json:"model"`
	Prompt         string   `json:"prompt"`
	N              int      `json:"n"`
	Images         []string `json:"images,omitempty"`
	Speed          string   `json:"speed,omitempty"`
	Size           string   `json:"size,omitempty"`
	ResponseFormat string   `json:"response_format,omitempty"`
	Async          bool     `json:"async,omitempty"`
}

// Only counts are logged. URLs may include signatures and inline data may be large.
type mjReferenceStats struct {
	objects, strings, uploads, inline int
}

func (stats mjReferenceStats) fields(sent int) []zap.Field {
	return []zap.Field{
		zap.Int("reference_input_count", stats.objects+stats.strings+stats.uploads),
		zap.Int("reference_object_count", stats.objects),
		zap.Int("reference_string_count", stats.strings),
		zap.Int("reference_upload_count", stats.uploads),
		zap.Int("reference_output_count", sent),
		zap.Int("reference_inline_count", stats.inline),
	}
}

func mjInputError(message string) *OpenAIImagesUpstreamError {
	return &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "invalid_request_error", Code: "invalid_midjourney_request", Message: message}
}

// Both the moderation payload and the upstream request must see the same order.
// The single image precedes the array, independent of JSON property order.
func mjJSONReferences(root gjson.Result) ([]string, mjReferenceStats, error) {
	var refs []string
	var stats mjReferenceStats
	add := func(item gjson.Result) bool {
		if item.IsObject() {
			stats.objects++
			item = item.Get("image_url")
			if item.IsObject() {
				item = item.Get("url")
			}
		} else {
			stats.strings++
		}
		if item.Type != gjson.String || strings.TrimSpace(item.Str) == "" {
			return false
		}
		refs = append(refs, strings.TrimSpace(item.Str))
		return true
	}
	if first := root.Get("image"); first.Exists() && !add(first) {
		return nil, stats, mjInputError("image must contain a non-empty image reference")
	}
	if images := root.Get("images"); images.Exists() {
		if !images.IsArray() {
			return nil, stats, mjInputError("images must be an array")
		}
		valid := true
		images.ForEach(func(_, item gjson.Result) bool { valid = add(item); return valid })
		if !valid {
			return nil, stats, mjInputError("each images entry must be a non-empty string or image_url object")
		}
	}
	return refs, stats, nil
}

func validMJReferenceURL(raw string, httpsOnly bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || (strings.ToLower(u.Scheme) != "https" && (httpsOnly || strings.ToLower(u.Scheme) != "http")) || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if isBlockedHostname(host) || strings.HasSuffix(host, ".localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsGlobalUnicast() && !isPrivateIP(ip)
	}
	return strings.Contains(host, ".")
}

func mjImageMIME(data []byte) string {
	switch typ := http.DetectContentType(data); typ {
	case "image/png", "image/jpeg", "image/webp":
		return typ
	}
	return ""
}

func validMJInline(raw string) bool {
	payload := raw
	var declared string
	if strings.HasPrefix(raw, "data:") {
		prefix, b64, ok := strings.Cut(raw, ",")
		if !ok || !strings.HasSuffix(prefix, ";base64") {
			return false
		}
		declared = strings.TrimSuffix(strings.TrimPrefix(prefix, "data:"), ";base64")
		if declared == "" {
			return false
		}
		payload = b64
	}
	if strings.ContainsAny(payload, "\r\n") {
		return false
	}
	data, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil {
		return false
	}
	actual := mjImageMIME(data)
	return actual != "" && (declared == "" || actual == declared)
}

func mjPromptWithSize(prompt, size string) string {
	if hasMidjourneyAspectPromptOption(prompt) {
		return prompt
	}
	w, h, ok := parseImageBillingDimensions(size)
	if !ok {
		return prompt
	}
	a, b := w, h
	for b != 0 {
		a, b = b, a%b
	}
	return prompt + " --ar " + strconv.Itoa(w/a) + ":" + strconv.Itoa(h/a)
}

func normalizedMJ2Size(size string) string {
	size = strings.ToLower(strings.TrimSpace(size))
	switch size {
	case "1:1", "3:2", "2:3", "4:3", "3:4", "5:4", "4:5", "16:9", "9:16", "21:9":
		return size
	case "auto", "":
		return ""
	}
	w, h, ok := parseImageBillingDimensions(size)
	if !ok {
		return ""
	}
	a, b := w, h
	for b != 0 {
		a, b = b, a%b
	}
	return strconv.Itoa(w/a) + ":" + strconv.Itoa(h/a)
}

func adaptCangyuanMJImagine(body []byte, model string, parsed *OpenAIImagesRequest) ([]byte, string, string, bool, mjReferenceStats, error) {
	root := parseRawJSONView(body)
	stats := mjReferenceStats{}
	var refs []string
	var err error
	if parsed.Multipart {
		if parsed.truncatedUpload {
			return nil, "", "", false, stats, mjInputError("reference image exceeds the upload size limit")
		}
		stats.uploads = len(parsed.Uploads)
		refs = make([]string, 0, len(parsed.Uploads))
		for i, upload := range parsed.Uploads {
			mimeType := mjImageMIME(upload.Data)
			if mimeType == "" || (upload.ContentType != "" && !strings.EqualFold(strings.TrimSpace(strings.Split(upload.ContentType, ";")[0]), mimeType)) {
				return nil, "", "", false, stats, mjInputError(fmt.Sprintf("reference image %d must be PNG, JPEG, or WebP", i+1))
			}
			refs = append(refs, "data:"+mimeType+";base64,"+base64.StdEncoding.EncodeToString(upload.Data))
			stats.inline++
		}
	} else {
		refs, stats, err = mjJSONReferences(root)
		if err != nil {
			return nil, "", "", false, stats, err
		}
	}
	isMJ2 := strings.EqualFold(strings.TrimSpace(model), "mj2-midjourney")
	limit := 4
	if isMJ2 {
		limit = 5
	}
	if len(refs) > limit {
		return nil, "", "", false, stats, mjInputError(fmt.Sprintf("%s accepts at most %d reference images", model, limit))
	}
	if parsed.N != 1 {
		return nil, "", "", false, stats, mjInputError("Midjourney accepts n=1 and returns one group of images")
	}
	if parsed.HasMask || parsed.MaskImageURL != "" || parsed.MaskUpload != nil || root.Get("mask").Exists() {
		return nil, "", "", false, stats, mjInputError("Midjourney does not support masks")
	}
	prompt := strings.TrimSpace(parsed.Prompt)
	if prompt == "" {
		return nil, "", "", false, stats, mjInputError("prompt is required")
	}
	if !isMJ2 {
		speed := strings.ToLower(strings.TrimSpace(parsed.Speed))
		if speed != "" && speed != "relax" && speed != "fast" {
			return nil, "", "", false, stats, mjInputError("speed must be relax or fast")
		}
		for _, field := range strings.Fields(prompt) {
			switch strings.ToLower(field) {
			case "--fast", "--turbo", "--relax":
				return nil, "", "", false, stats, mjInputError("set Midjourney speed using the speed field")
			case "--repeat", "--r", "--video":
				return nil, "", "", false, stats, mjInputError("prompt contains a parameter unsupported by Midjourney imagine")
			}
		}
	}
	for i, ref := range refs {
		if strings.HasPrefix(ref, "data:") || !isMJ2 && !validMJReferenceURL(ref, false) {
			if isMJ2 || !validMJInline(ref) {
				return nil, "", "", false, stats, mjInputError(fmt.Sprintf("reference image %d must be a valid PNG, JPEG, or WebP image", i+1))
			}
			stats.inline++
		} else if !validMJReferenceURL(ref, isMJ2) {
			return nil, "", "", false, stats, mjInputError(fmt.Sprintf("reference image %d must be an %s image URL", i+1, map[bool]string{true: "HTTPS", false: "public HTTP or HTTPS"}[isMJ2]))
		}
	}
	if !isMJ2 && parsed.Size != "" {
		prompt = mjPromptWithSize(prompt, parsed.Size)
	}
	if !isMJ2 {
		promptLimit := 10000
		if midjourneyMainVersion(prompt) == "9" {
			promptLimit = 6000
		}
		if utf8RuneCount(prompt) > promptLimit {
			return nil, "", "", false, stats, mjInputError(fmt.Sprintf("prompt exceeds the %d-character Midjourney limit", promptLimit))
		}
	}
	refsLength := 0
	for _, ref := range refs {
		refsLength += len(ref)
	}
	if !isMJ2 && refsLength > cangyuanMJMaxChars {
		return nil, "", "", false, stats, mjInputError("reference images exceed the 8388608-character limit")
	}
	endpoint := openAIImagesGenerationsEndpoint
	if isMJ2 && len(refs) > 0 {
		endpoint = openAIImagesEditsEndpoint
	}
	request := cangyuanMJRequest{Model: model, Prompt: prompt, N: 1, Speed: parsed.Speed, Size: parsed.Size, ResponseFormat: parsed.ResponseFormat, Async: false, Images: refs}
	if isMJ2 {
		request.Speed = ""
		request.Size = normalizedMJ2Size(parsed.Size)
		if hasMJ2PromptAspectOption(prompt) {
			request.Size = ""
		}
	} else {
		request.Size = ""
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, "", "", false, stats, err
	}
	return encoded, "application/json", endpoint, stats.inline > 0, stats, nil
}

func midjourneyMainVersion(prompt string) string {
	fields := strings.Fields(prompt)
	for i := 0; i+1 < len(fields); i++ {
		if fields[i] == "--v" || fields[i] == "--version" {
			return strings.TrimPrefix(strings.ToLower(fields[i+1]), "v")
		}
	}
	return ""
}

func hasMidjourneyAspectPromptOption(prompt string) bool {
	fields := strings.Fields(prompt)
	for i := 0; i < len(fields); i++ {
		field := strings.ToLower(fields[i])
		if field == "--ar" || field == "--aspect" || strings.HasPrefix(field, "--ar=") || strings.HasPrefix(field, "--aspect=") {
			return true
		}
	}
	return false
}

func hasMJ2PromptAspectOption(prompt string) bool {
	for _, field := range strings.Fields(prompt) {
		field = strings.ToLower(field)
		if field == "--ar" || strings.HasPrefix(field, "--ar=") {
			return true
		}
	}
	return false
}

func utf8RuneCount(value string) int { return utf8.RuneCountInString(value) }
