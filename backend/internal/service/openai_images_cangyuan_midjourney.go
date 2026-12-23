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
	case "midjourney", "mj2-midjourney", "midjourney-niji8":
		return true
	}
	return isMidjourneyDocumentModel(model)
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
	Model          string          `json:"model"`
	Prompt         string          `json:"prompt"`
	N              int             `json:"n"`
	Images         []string        `json:"images,omitempty"`
	Speed          string          `json:"speed,omitempty"`
	Size           string          `json:"size,omitempty"`
	AspectRatio    string          `json:"aspect_ratio,omitempty"`
	ResponseFormat string          `json:"response_format,omitempty"`
	OutputFormat   string          `json:"output_format,omitempty"`
	Quality        string          `json:"quality,omitempty"`
	Async          bool            `json:"async,omitempty"`
	Operation      string          `json:"operation,omitempty"`
	Action         string          `json:"action,omitempty"`
	TaskID         string          `json:"task_id,omitempty"`
	CustomID       string          `json:"custom_id,omitempty"`
	Content        string          `json:"content,omitempty"`
	Params         json.RawMessage `json:"params,omitempty"`
	Index          json.RawMessage `json:"index,omitempty"`
	ZoomRatio      json.RawMessage `json:"zoom_ratio,omitempty"`
	EnableRemix    json.RawMessage `json:"enable_remix,omitempty"`
	Mask           json.RawMessage `json:"mask,omitempty"`
	Version        json.RawMessage `json:"version,omitempty"`
	NijiVersion    json.RawMessage `json:"niji_version,omitempty"`
	Resolution     json.RawMessage `json:"resolution,omitempty"`
	HD             json.RawMessage `json:"hd,omitempty"`
	Stylize        json.RawMessage `json:"stylize,omitempty"`
	Chaos          json.RawMessage `json:"chaos,omitempty"`
	Weird          json.RawMessage `json:"weird,omitempty"`
	Seed           json.RawMessage `json:"seed,omitempty"`
	No             json.RawMessage `json:"no,omitempty"`
	Raw            json.RawMessage `json:"raw,omitempty"`
	Tile           json.RawMessage `json:"tile,omitempty"`
	Stop           json.RawMessage `json:"stop,omitempty"`
	IW             json.RawMessage `json:"iw,omitempty"`
	Sref           json.RawMessage `json:"sref,omitempty"`
	SW             json.RawMessage `json:"sw,omitempty"`
	Cref           json.RawMessage `json:"cref,omitempty"`
	CW             json.RawMessage `json:"cw,omitempty"`
	Oref           json.RawMessage `json:"oref,omitempty"`
	OW             json.RawMessage `json:"ow,omitempty"`
	Dref           json.RawMessage `json:"dref,omitempty"`
	DW             json.RawMessage `json:"dw,omitempty"`
	Personalize    json.RawMessage `json:"personalize,omitempty"`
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
	if parsed.Multipart && len(parsed.MidjourneyOptionsBody) > 0 {
		root = parseRawJSONView(parsed.MidjourneyOptionsBody)
	}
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
	isNiji8 := strings.EqualFold(strings.TrimSpace(model), "midjourney-niji8")
	limit := 4
	if isMJ2 {
		limit = 5
	} else if isNiji8 {
		limit = 20
	}
	if len(refs) > limit {
		return nil, "", "", false, stats, mjInputError(fmt.Sprintf("%s accepts at most %d reference images", model, limit))
	}
	if isNiji8 && parsed.Endpoint == openAIImagesEditsEndpoint && len(refs) == 0 {
		return nil, "", "", false, stats, mjInputError("该模型需要参考素材，请补充后重试。")
	}
	if !isNiji8 && parsed.N != 1 {
		return nil, "", "", false, stats, mjInputError("Midjourney accepts n=1 and returns one group of images")
	}
	operation := strings.ToLower(strings.TrimSpace(root.Get("operation").String()))
	if parsed.HasMask || parsed.MaskImageURL != "" || parsed.MaskUpload != nil || root.Get("mask").Exists() {
		maskAllowed := operation == "modal" || (!root.Get("operation").Exists() && isMidjourneyDocumentModel(model) && midjourneyDocumentModelVersion(model) == "9")
		if !maskAllowed || isMJ2 || isNiji8 {
			return nil, "", "", false, stats, mjInputError("mask is supported only for the Midjourney modal operation")
		}
	}
	prompt := strings.TrimSpace(parsed.Prompt)
	if prompt == "" {
		return nil, "", "", false, stats, mjInputError("prompt is required")
	}
	if isNiji8 {
		for _, field := range strings.Fields(strings.ToLower(prompt)) {
			switch field {
			case "--ar", "--aspect", "--niji", "--hd":
				return nil, "", "", false, stats, mjInputError("midjourney-niji8 uses size and quality fields, not Midjourney prompt suffixes")
			}
			if strings.HasPrefix(field, "--ar=") || strings.HasPrefix(field, "--aspect=") || strings.HasPrefix(field, "--niji=") || strings.HasPrefix(field, "--hd=") {
				return nil, "", "", false, stats, mjInputError("midjourney-niji8 uses size and quality fields, not Midjourney prompt suffixes")
			}
		}
		for _, field := range []string{"version", "niji_version", "resolution", "hd", "stylize", "chaos", "weird", "seed", "no", "raw", "tile", "stop", "iw", "sref", "sw", "cref", "cw", "oref", "ow", "speed"} {
			if root.Get(field).Exists() {
				return nil, "", "", false, stats, mjInputError(field + " is not supported by midjourney-niji8; use its documented size and quality fields")
			}
		}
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
		httpsOnly := isMJ2 || isNiji8
		if strings.HasPrefix(ref, "data:") || !validMJReferenceURL(ref, httpsOnly) {
			if !validMJInline(ref) {
				return nil, "", "", false, stats, mjInputError(fmt.Sprintf("reference image %d must be a valid PNG, JPEG, or WebP image", i+1))
			}
			stats.inline++
		} else if !validMJReferenceURL(ref, httpsOnly) {
			return nil, "", "", false, stats, mjInputError(fmt.Sprintf("reference image %d must be an %s image URL", i+1, map[bool]string{true: "HTTPS", false: "public HTTP or HTTPS"}[httpsOnly]))
		}
	}
	if !isMJ2 && !isNiji8 {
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
	if !isMJ2 && !isNiji8 && refsLength > cangyuanMJMaxChars {
		return nil, "", "", false, stats, mjInputError("reference images exceed the 8388608-character limit")
	}
	endpoint := openAIImagesGenerationsEndpoint
	isV9MaskEdit := !isMJ2 && !isNiji8 && isMidjourneyDocumentModel(model) &&
		midjourneyDocumentModelVersion(model) == "9" && parsed.Endpoint == openAIImagesEditsEndpoint
	if (isMJ2 || isNiji8 || isV9MaskEdit) && len(refs) > 0 {
		endpoint = openAIImagesEditsEndpoint
	}
	request := cangyuanMJRequest{Model: model, Prompt: prompt, N: 1, Speed: parsed.Speed, Size: strings.TrimSpace(root.Get("size").String()), ResponseFormat: parsed.ResponseFormat, Async: false, Images: refs}
	if parsed.MaskUpload != nil {
		mimeType := mjImageMIME(parsed.MaskUpload.Data)
		if mimeType == "" {
			return nil, "", "", false, stats, mjInputError("mask must be a PNG, JPEG, or WebP image")
		}
		request.Mask = json.RawMessage(strconv.Quote("data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(parsed.MaskUpload.Data)))
	}
	if isMJ2 {
		request.Speed = ""
		request.Size = normalizedMJ2Size(parsed.Size)
		copyCangyuanMJOptions(root, &request)
	} else if isNiji8 {
		request.N = 4
		request.Speed = ""
		request.Size = normalizedNiji8Size(parsed.Size)
		if request.Size == "" {
			if strings.TrimSpace(parsed.Size) != "" {
				return nil, "", "", false, stats, mjInputError("size must be one of the supported Midjourney Niji 8 aspect ratios")
			}
			request.Size = "1:1"
		}
		request.Quality = strings.ToLower(strings.TrimSpace(parsed.Quality))
		if request.Quality == "" {
			request.Quality = "auto"
		}
		if request.Quality != "auto" && request.Quality != "hd" {
			return nil, "", "", false, stats, mjInputError("quality must be auto or hd")
		}
		if request.Quality == "hd" && (request.Size == "7:1" || request.Size == "1:7" || request.Size == "14:1" || request.Size == "1:14") {
			return nil, "", "", false, stats, mjInputError("HD quality does not support 7:1, 1:7, 14:1, or 1:14")
		}
		if request.ResponseFormat == "" {
			request.ResponseFormat = "url"
		}
		if request.ResponseFormat != "url" && request.ResponseFormat != "b64_json" {
			return nil, "", "", false, stats, mjInputError("response_format must be url or b64_json")
		}
	} else {
		copyCangyuanMJOptions(root, &request)
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, "", "", false, stats, err
	}
	return encoded, "application/json", endpoint, stats.inline > 0, stats, nil
}

// copyCangyuanMJOptions preserves validated structured parameters on the
// upstream OpenAI-compatible request. Prompt commands remain in prompt when
// they were supplied without an equal JSON field.
func copyCangyuanMJOptions(root gjson.Result, request *cangyuanMJRequest) {
	request.AspectRatio = strings.TrimSpace(root.Get("aspect_ratio").String())
	request.OutputFormat = strings.TrimSpace(root.Get("output_format").String())
	request.Quality = strings.TrimSpace(root.Get("quality").String())
	request.Operation = strings.TrimSpace(root.Get("operation").String())
	request.Action = strings.TrimSpace(root.Get("action").String())
	request.TaskID = strings.TrimSpace(root.Get("task_id").String())
	request.CustomID = strings.TrimSpace(root.Get("custom_id").String())
	request.Content = strings.TrimSpace(root.Get("content").String())
	options := []struct {
		name string
		dest *json.RawMessage
	}{
		{"version", &request.Version}, {"niji_version", &request.NijiVersion}, {"resolution", &request.Resolution}, {"hd", &request.HD},
		{"stylize", &request.Stylize}, {"chaos", &request.Chaos}, {"weird", &request.Weird}, {"seed", &request.Seed},
		{"no", &request.No}, {"raw", &request.Raw}, {"tile", &request.Tile}, {"stop", &request.Stop}, {"iw", &request.IW},
		{"sref", &request.Sref}, {"sw", &request.SW}, {"cref", &request.Cref}, {"cw", &request.CW}, {"oref", &request.Oref}, {"ow", &request.OW},
		{"dref", &request.Dref}, {"dw", &request.DW}, {"personalize", &request.Personalize}, {"index", &request.Index}, {"zoom_ratio", &request.ZoomRatio},
		{"enable_remix", &request.EnableRemix}, {"mask", &request.Mask},
		{"params", &request.Params},
	}
	for _, option := range options {
		value := root.Get(option.name)
		if value.Exists() {
			*option.dest = json.RawMessage(value.Raw)
		}
	}
}

func normalizedNiji8Size(size string) string {
	size = strings.ToLower(strings.TrimSpace(size))
	switch size {
	case "1:1", "9:16", "16:9", "3:4", "4:3", "3:2", "2:3", "4:1", "1:4", "7:1", "1:7", "14:1", "1:14":
		return size
	default:
		return ""
	}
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
