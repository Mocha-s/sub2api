package service

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

func nanoBanana3OutputError(message string) error {
	return &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadGateway,
		ErrorType:  "upstream_error",
		Code:       "invalid_image_output",
		Message:    message,
	}
}

// Allow provider prefixes, routing tags and resolution suffixes without matching 3.1 or 30.
var nanoBanana3Model = regexp.MustCompile(`(?i)(^|[^a-z0-9])(?:nano[-_ ]?)?banana[-_ ]?3($|[-_ /:@])`)

var nanoBanana3AspectRatios = map[string]bool{
	"1:1": true, "1:4": true, "1:8": true, "2:3": true, "3:2": true, "3:4": true, "4:1": true,
	"4:3": true, "4:5": true, "5:4": true, "8:1": true, "9:16": true, "16:9": true, "21:9": true,
}

func nanoBanana3LayerInstruction(maxCount int) string {
	instruction := "\n\nSplit the image generated from the supplied reference images into no more than " + strconv.Itoa(maxCount) +
		" separate full-canvas raster image layers. Keep every layer at the exact original canvas dimensions, pixel coordinates, and scale without cropping, enlarging, or recentering. "
	if maxCount == 1 {
		return instruction + "Return the complete composition as one full-canvas image layer."
	}
	return instruction +
		"Layer 0 must be the clean inpainted background. Put each foreground subject or graphic on its own transparent layer. " +
		"Return the layers as separate images in bottom-to-top order."
}

func isNanoBanana3(model string) bool {
	return nanoBanana3Model.MatchString(model)
}

func IsNanoBanana3Model(model string) bool { return isNanoBanana3(model) }

// Cangyuan's Gemini images models expose Nano Banana 3 through their OpenAI
// compatible Images API. Keep this routing scoped to the documented hosts and
// API-key accounts so other Gemini models retain generateContent semantics.
func isCangyuanNanoBanana3(account *Account, model string) bool {
	if account == nil || !isNanoBanana3(model) || account.Type != AccountTypeAPIKey {
		return false
	}
	base := account.GetOpenAIBaseURL()
	if account.Platform == PlatformGemini {
		base = strings.TrimSpace(account.GetCredential("base_url"))
	}
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "ai.cangyuansuanli.cn", "direct-api.cangyuansuanli.cn", "cangyuansuanli.cn":
		return true
	default:
		return false
	}
}

func hasCangyuanInlineNanoReferences(req *OpenAIImagesRequest) bool {
	if req == nil {
		return false
	}
	for _, raw := range req.InputImageURLs {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "data:") {
			return true
		}
	}
	return len(req.Uploads) > 0
}

func cangyuanNanoBanana3TierCandidates(quality string) []string {
	switch strings.ToUpper(strings.TrimSpace(quality)) {
	case "1K":
		return []string{"1K"}
	case "2K":
		return []string{"2K"}
	case "4K":
		return []string{"4K"}
	case "8K":
		return []string{"8K"}
	default:
		return nil
	}
}

func cangyuanDirectImagesBaseURL(raw string) (string, error) {
	return normalizeCangyuanImagesBaseURL(raw, true)
}

func normalizeCangyuanImagesBaseURL(raw string, direct bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("invalid Cangyuan image base URL")
	}
	switch strings.ToLower(u.Hostname()) {
	case "ai.cangyuansuanli.cn", "cangyuansuanli.cn", "direct-api.cangyuansuanli.cn":
	default:
		return "", errors.New("Cangyuan Base64 images require the direct-api node")
	}
	if direct {
		port := u.Port()
		u.Host = "direct-api.cangyuansuanli.cn"
		if port != "" {
			u.Host += ":" + port
		}
	}
	for _, nativePath := range []string{"/v1beta/models/", "/v1beta/models"} {
		if index := strings.Index(u.Path, nativePath); index >= 0 {
			u.Path = u.Path[:index]
			break
		}
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(u.Path, "/models"), "/v1beta"), "/")
	u.RawPath = ""
	return u.String(), nil
}

func buildCangyuanNanoBanana3JSON(req *OpenAIImagesRequest, model string) ([]byte, error) {
	if req == nil || req.Prompt == "" {
		return nil, geminiImageInputError("prompt is required")
	}
	size := strings.ToLower(strings.TrimSpace(req.Size))
	if size == "" {
		size = "auto"
	}
	if size != "auto" && !nanoBanana3AspectRatios[size] {
		return nil, geminiImageInputError("size must be auto or a supported Nano Banana 3 aspect ratio")
	}
	quality := strings.ToLower(strings.TrimSpace(req.Quality))
	if quality == "" {
		quality = "1k"
	}
	switch quality {
	case "1k", "2k", "4k", "8k":
	default:
		return nil, geminiImageInputError("quality must be 1k, 2k, 4k, or 8k")
	}
	if req.ThinkingLevel != "" && req.ThinkingLevel != "minimal" && req.ThinkingLevel != "medium" && req.ThinkingLevel != "high" {
		return nil, geminiImageInputError("thinking_level must be minimal, medium, or high")
	}
	payload := map[string]any{
		"model": model, "prompt": req.Prompt, "n": 1,
		"quality": quality, "size": size,
	}
	if req.ResponseFormat != "" {
		payload["response_format"] = req.ResponseFormat
	}
	if req.Layer {
		payload["layer"] = true
		payload["layer_max_count"] = req.LayerMaxCount
	}
	if req.Background != "" {
		payload["background"] = req.Background
	}
	if req.ThinkingLevel != "" {
		payload["thinking_level"] = req.ThinkingLevel
	}
	if req.Async {
		payload["async"] = true
	}
	if req.ReasoningEffort != "" {
		payload["thinking_level"] = req.ReasoningEffort
	}
	images := append([]string(nil), req.InputImageURLs...)
	for _, upload := range req.Uploads {
		contentType := detectedImageContentType(upload.Data)
		if contentType == "" || !isBackfillImageContent(upload.Data) {
			return nil, geminiImageInputError("invalid reference image format")
		}
		images = append(images, "data:"+contentType+";base64,"+base64.StdEncoding.EncodeToString(upload.Data))
	}
	if len(images) > 0 {
		payload["images"] = images
	}
	return json.Marshal(payload)
}

// InflightReservationUnits returns a conservative image count for balance holds.
// Layer requests may deliver any count up to LayerMaxCount, so reserving only N
// could allow a successful response to exceed the available balance.
func (req *OpenAIImagesRequest) InflightReservationUnits() int {
	if req == nil {
		return 1
	}
	units := req.N
	if units < 1 {
		units = 1
	}
	if req.Layer && req.LayerMaxCount > units {
		units = req.LayerMaxCount
	}
	return units
}

func parseNanoBanana3Options(req *OpenAIImagesRequest, fields map[string]string) error {
	if !isNanoBanana3(req.Model) {
		if IsGeminiImagesFamily(req.Model) {
			if _, layer := fields["layer"]; layer {
				return errors.New("layer is supported only with Nano Banana 3")
			}
			if _, maxLayers := fields["layer_max_count"]; maxLayers {
				return errors.New("layer_max_count is supported only with Nano Banana 3")
			}
		}
		return nil
	}
	if req.truncatedUpload {
		return errors.New("one or more uploaded images exceed 20 MiB. Resize the images or choose smaller files and retry.")
	}
	refs := len(req.Uploads) + len(req.InputImageURLs)
	if refs > 14 {
		return errors.New("Nano Banana 3 accepts at most 14 reference images")
	}
	if layer, ok := fields["layer"]; ok {
		value := gjson.Parse(layer)
		if value.Type != gjson.True && value.Type != gjson.False {
			return errors.New("layer must be true or false")
		}
		req.Layer = value.Bool()
	}
	if limit, ok := fields["layer_max_count"]; ok {
		value := gjson.Parse(limit)
		count, err := strconv.Atoi(limit)
		if req.Multipart && value.Type == gjson.String {
			err = nil
		} else if value.Type != gjson.Number {
			err = errors.New("invalid integer type")
		}
		if strings.ContainsAny(limit, ".eE") {
			err = errors.New("invalid integer")
		}
		if err != nil || count < 1 || count > 6 {
			return errors.New("layer_max_count must be an integer from 1 to 6")
		}
		req.LayerMaxCount = count
	}
	if req.N != 1 || (!req.Multipart && gjson.GetBytes(req.Body, "n").Exists() && gjson.GetBytes(req.Body, "n").Float() != 1) {
		return errors.New("n must be 1 for Nano Banana 3")
	}
	if req.Layer {
		if refs == 0 {
			return errors.New("provide a source image to use layer=true")
		}
		if req.LayerMaxCount == 0 {
			req.LayerMaxCount = 4
		}
	}
	if strings.EqualFold(req.Background, "transparent") {
		req.Background = "transparent"
	}
	if req.Background != "" {
		req.Background = strings.ToLower(req.Background)
		switch req.Background {
		case "auto", "opaque", "transparent":
		default:
			req.Background = ""
		}
	}
	if req.Layer && req.Stream {
		return errors.New("streaming is not supported when splitting an image into layers")
	}
	if req.ThinkingLevel != "" && req.ThinkingLevel != "minimal" && req.ThinkingLevel != "medium" && req.ThinkingLevel != "high" {
		return errors.New("thinking_level must be minimal, medium, or high")
	}
	geometry, err := geminiImagesGeometry(req.Size, req.Quality)
	if err != nil {
		return err
	}
	qualityTier := req.Quality
	if strings.TrimSpace(qualityTier) == "" {
		qualityTier = geometry["imageSize"]
		if qualityTier == "" {
			qualityTier = "1k"
		}
	}
	req.ImageBillingTierCandidates = append(req.ImageBillingTierCandidates, cangyuanNanoBanana3TierCandidates(qualityTier)...)
	return nil
}
