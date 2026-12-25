package service

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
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

var geminiProImageAspectRatios = map[string]bool{
	"1:1": true, "2:3": true, "3:2": true, "3:4": true, "4:3": true,
	"4:5": true, "5:4": true, "9:16": true, "16:9": true, "21:9": true,
}

func geminiImageAspectRatios(model string) map[string]bool {
	if strings.EqualFold(NormalizeGeminiModelID(model), "gemini-3-pro-image") {
		return geminiProImageAspectRatios
	}
	return nanoBanana3AspectRatios
}

func geminiImageAspectRatioForPixelSize(size, model string) string {
	w, h, ok := parseImageBillingDimensions(size)
	if !ok {
		return ""
	}
	actual := float64(w) / float64(h)
	best := ""
	bestDistance := math.MaxFloat64
	for ratio := range geminiImageAspectRatios(model) {
		parts := strings.Split(ratio, ":")
		if len(parts) != 2 {
			continue
		}
		ratioWidth, widthErr := strconv.ParseFloat(parts[0], 64)
		ratioHeight, heightErr := strconv.ParseFloat(parts[1], 64)
		if widthErr != nil || heightErr != nil || ratioHeight == 0 {
			continue
		}
		distance := math.Abs(math.Log(actual / (ratioWidth / ratioHeight)))
		if distance < bestDistance {
			best, bestDistance = ratio, distance
		}
	}
	if bestDistance <= 0.02 {
		return best
	}
	return ""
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

// IsUnifiedGeminiImageModel includes existing Banana 3 aliases. Older preview
// and resolution-specific IDs for the other models keep their native routing.
func IsUnifiedGeminiImageModel(model string) bool {
	switch strings.ToLower(NormalizeGeminiModelID(model)) {
	case "gemini-nano-banana-2.1", "gemini-3.1-flash-image", "gemini-3-pro-image":
		return true
	default:
		return IsNanoBanana3Model(model)
	}
}

func isCangyuanGeminiImage(account *Account, model string) bool {
	if account == nil || !IsUnifiedGeminiImageModel(model) || account.Type != AccountTypeAPIKey {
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

func geminiImageTierCandidates(quality string) []string {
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

// The previous Nano Banana 3 Gemini-native path accepted OpenAI image quality
// labels. Gemini has no equivalent for them, so preserve them as ignored aliases
// and let size or the provider default determine the output resolution.
func isLegacyOpenAIQualityAlias(model, quality string) bool {
	if !isNanoBanana3(model) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(quality)) {
	case "auto", "standard", "hd", "high", "medium", "low":
		return true
	default:
		return false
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

func buildCangyuanGeminiImageJSON(req *OpenAIImagesRequest, model string) ([]byte, error) {
	if req == nil || (req.Prompt == "" && req.Task != "UPSCALE") {
		return nil, geminiImageInputError("prompt is required")
	}
	if req.Stream {
		return nil, geminiImageInputError("omit stream or use async=true for Gemini image tasks")
	}
	if req.ResponseFormat != "" && req.ResponseFormat != "url" && req.ResponseFormat != "b64_json" {
		return nil, geminiImageInputError("response_format must be url or b64_json")
	}
	size := strings.ToLower(strings.TrimSpace(req.Size))
	if size == "" {
		size = "auto"
	}
	if size != "auto" && !nanoBanana3AspectRatios[size] {
		if ratio := geminiImageAspectRatioForPixelSize(size, model); ratio != "" {
			size = ratio
		} else {
			return nil, geminiImageInputError("size must be auto or a supported Gemini image aspect ratio")
		}
	}
	if strings.EqualFold(NormalizeGeminiModelID(model), "gemini-3-pro-image") {
		switch size {
		case "1:4", "4:1", "1:8", "8:1":
			return nil, geminiImageInputError("choose a standard size such as 16:9 for gemini-3-pro-image")
		}
	}
	quality := strings.ToLower(strings.TrimSpace(req.Quality))
	if quality == "" {
		quality = "1k"
	}
	switch quality {
	case "1k", "2k", "4k":
	case "8k":
		if !isNanoBanana3(model) {
			return nil, geminiImageInputError("8k quality requires gemini-nano-banana-3")
		}
	default:
		return nil, geminiImageInputError("quality must be 1k, 2k, 4k, or 8k")
	}
	if !isNanoBanana3(model) && (req.Task != "" || req.Layer || req.Background != "") {
		return nil, geminiImageInputError("UPSCALE, layer and background require gemini-nano-banana-3")
	}
	// Cangyuan selects AIStudio or the discount pool by the upstream API key.
	// Never infer that pool from local group names or inject AIStudio-only defaults.
	payload := map[string]any{"model": model, "n": 1, "quality": quality}
	if req.Task == "UPSCALE" {
		payload["task"] = req.Task
	} else {
		payload["size"] = size
	}
	if req.Prompt != "" {
		payload["prompt"] = req.Prompt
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
	} else if req.ReasoningEffort != "" {
		payload["thinking_level"] = req.ReasoningEffort
	}
	if req.Async {
		payload["async"] = true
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

func parseGeminiImageOptions(req *OpenAIImagesRequest, fields map[string]string) error {
	if !isNanoBanana3(req.Model) {
		if IsGeminiImagesFamily(req.Model) {
			if _, layer := fields["layer"]; layer {
				return errors.New("layer is supported only with Nano Banana 3")
			}
			if _, maxLayers := fields["layer_max_count"]; maxLayers {
				return errors.New("layer_max_count is supported only with Nano Banana 3")
			}
		}
		if !IsUnifiedGeminiImageModel(req.Model) {
			return nil
		}
		if req.Task != "" || req.Background != "" {
			return errors.New("UPSCALE and background require gemini-nano-banana-3")
		}
	}
	if !req.Multipart {
		if async := gjson.GetBytes(req.Body, "async"); async.Exists() && async.Type != gjson.True && async.Type != gjson.False {
			return errors.New("async must be true or false")
		}
	}
	if req.truncatedUpload {
		return errors.New("one or more uploaded images exceed 20 MiB. Resize the images or choose smaller files and retry.")
	}
	refs := len(req.Uploads) + len(req.InputImageURLs)
	if refs > 14 {
		return errors.New("Gemini accepts at most 14 reference images")
	}
	if layer, ok := fields["layer"]; ok {
		if layer != "true" && layer != "false" {
			return errors.New("layer must be true or false")
		}
		req.Layer = layer == "true"
	}
	if limit, ok := fields["layer_max_count"]; ok {
		count, err := strconv.Atoi(limit)
		if err != nil || count < 1 || count > 6 {
			return errors.New("layer_max_count must be an integer from 1 to 6")
		}
		req.LayerMaxCount = count
	}
	if req.N != 1 || (!req.Multipart && gjson.GetBytes(req.Body, "n").Exists() && gjson.GetBytes(req.Body, "n").Float() != 1) {
		return errors.New("n must be 1 for Gemini images")
	}
	if req.Layer {
		if refs == 0 {
			return errors.New("provide a source image to use layer=true")
		}
		if req.LayerMaxCount == 0 {
			req.LayerMaxCount = 4
		}
	}
	if req.Background != "" {
		req.Background = strings.ToLower(req.Background)
		switch req.Background {
		case "auto", "opaque", "transparent":
		default:
			return errors.New("background must be auto, opaque, or transparent")
		}
	}
	if req.Layer && req.Stream {
		return errors.New("streaming is not supported when splitting an image into layers")
	}
	if req.Task != "" {
		if req.Task != "UPSCALE" {
			return errors.New("use task=UPSCALE to enlarge an image or omit task")
		}
		if !req.IsEdits() || refs != 1 {
			return errors.New("UPSCALE requires exactly one image on /v1/images/edits")
		}
		if req.Layer || req.Size != "" || req.HasMask {
			return errors.New("omit size, layer and mask when using UPSCALE")
		}
		switch strings.ToLower(req.Quality) {
		case "":
			req.Quality = "2k"
		case "2k", "4k", "8k":
		default:
			return errors.New("UPSCALE quality must be 2k, 4k or 8k")
		}
	}
	legacyQualityAlias := isLegacyOpenAIQualityAlias(req.Model, req.Quality)
	qualityDefaulted := false
	if IsUnifiedGeminiImageModel(req.Model) && !legacyQualityAlias {
		if req.Quality == "" {
			req.Quality = "1k"
			qualityDefaulted = true
			if req.Task == "UPSCALE" {
				req.Quality = "2k"
			}
		}
		switch strings.ToLower(strings.TrimSpace(req.Quality)) {
		case "1k", "2k", "4k":
		case "8k":
			if !isNanoBanana3(req.Model) {
				return errors.New("8k quality requires gemini-nano-banana-3")
			}
		default:
			if req.Task == "UPSCALE" {
				return errors.New("UPSCALE quality must be 2k, 4k or 8k")
			}
			if isNanoBanana3(req.Model) {
				return errors.New("quality must be 1k, 2k, 4k, or 8k")
			}
			return errors.New("quality must be 1k, 2k, or 4k")
		}
	}
	if req.ThinkingLevel != "" && req.ThinkingLevel != "minimal" && req.ThinkingLevel != "medium" && req.ThinkingLevel != "high" {
		return errors.New("thinking_level must be minimal, medium, or high")
	}
	if IsUnifiedGeminiImageModel(req.Model) {
		size := strings.ToLower(strings.TrimSpace(req.Size))
		if size != "" && size != "auto" && !geminiImageAspectRatios(req.Model)[size] {
			if _, _, pixelSize := parseImageBillingDimensions(size); !pixelSize {
				if strings.EqualFold(NormalizeGeminiModelID(req.Model), "gemini-3-pro-image") {
					return errors.New("size must be auto or a standard gemini-3-pro-image aspect ratio")
				}
				return errors.New("unsupported Nano Banana 3 aspect ratio")
			}
		}
	}
	geometryQuality := req.Quality
	if qualityDefaulted {
		if _, _, pixelSize := parseImageBillingDimensions(req.Size); pixelSize {
			geometryQuality = ""
		}
	}
	geometry, err := geminiImagesGeometry(req.Size, geometryQuality)
	if err != nil {
		return err
	}
	if IsUnifiedGeminiImageModel(req.Model) && geometry["aspectRatio"] != "" {
		if !geminiImageAspectRatios(req.Model)[geometry["aspectRatio"]] {
			if ratio := geminiImageAspectRatioForPixelSize(req.Size, req.Model); ratio != "" {
				geometry["aspectRatio"] = ratio
			} else if strings.EqualFold(NormalizeGeminiModelID(req.Model), "gemini-3-pro-image") {
				return errors.New("size must be auto or a standard gemini-3-pro-image aspect ratio")
			} else {
				return errors.New("unsupported Nano Banana 3 aspect ratio")
			}
		}
	}
	if qualityDefaulted {
		if _, _, pixelSize := parseImageBillingDimensions(req.Size); pixelSize && geometry["imageSize"] != "" {
			req.Quality = strings.ToLower(geometry["imageSize"])
		}
	}
	qualityTier := req.Quality
	if strings.TrimSpace(qualityTier) == "" || legacyQualityAlias {
		qualityTier = geometry["imageSize"]
		if qualityTier == "" {
			qualityTier = "1k"
		}
	}
	req.ImageBillingTierCandidates = geminiImageTierCandidates(qualityTier)
	return nil
}
