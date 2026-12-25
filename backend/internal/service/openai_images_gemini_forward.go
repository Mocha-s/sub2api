package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func geminiImageInputError(message string) error {
	return &OpenAIImagesUpstreamError{StatusCode: http.StatusBadRequest, ErrorType: "invalid_request_error", Message: message}
}

func (s *OpenAIGatewayService) buildNativeImageRequest(ctx context.Context, account *Account, model string, parsed *OpenAIImagesRequest) (*http.Request, error) {
	base, err := s.validateUpstreamBaseURL(account.GetGeminiBaseURL(geminicli.AIStudioBaseURL))
	if err != nil {
		return nil, err
	}
	target, err := buildGeminiAIStudioModelActionURL(base, model, "generateContent", false)
	if err != nil {
		return nil, err
	}
	key := strings.TrimSpace(account.GetCredential("api_key"))
	if key == "" {
		return nil, errors.New("gemini api_key not configured")
	}
	body, err := s.buildGeminiNativeImagesBody(ctx, account, parsed)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key)
	account.ApplyHeaderOverrides(req.Header)
	return req, nil
}

func (s *OpenAIGatewayService) buildGeminiNativeImagesBody(ctx context.Context, account *Account, parsed *OpenAIImagesRequest) ([]byte, error) {
	if parsed.truncatedUpload {
		return nil, geminiImageInputError("multipart field exceeds 20 MiB")
	}
	upscale := isNanoBanana3(parsed.Model) && parsed.Task == "UPSCALE"
	if parsed.Prompt == "" && !upscale {
		return nil, geminiImageInputError("prompt is required")
	}
	if parsed.HasMask || parsed.Stream || parsed.PartialImages != nil || parsed.OutputCompression != nil || parsed.OutputFormat != "" || (parsed.Background != "" && !isNanoBanana3(parsed.Model)) || parsed.Style != "" || parsed.InputFidelity != "" || parsed.Moderation != "" || parsed.ReasoningEffort != "" {
		return nil, geminiImageInputError("unsupported image option for Gemini generateContent")
	}
	if parsed.ResponseFormat != "" && parsed.ResponseFormat != "url" && parsed.ResponseFormat != "b64_json" {
		return nil, geminiImageInputError("unsupported response_format")
	}
	config := map[string]any{"responseModalities": []string{"TEXT", "IMAGE"}}
	if IsUnifiedGeminiImageModel(parsed.Model) && parsed.ThinkingLevel != "" {
		config["thinkingConfig"] = map[string]string{"thinkingLevel": strings.ToUpper(parsed.ThinkingLevel)}
	}
	if parsed.N > 1 {
		config["candidateCount"] = parsed.N
	}
	geometry, err := geminiImagesGeometry(parsed.Size, parsed.Quality)
	if err != nil {
		return nil, err
	}
	if IsUnifiedGeminiImageModel(parsed.Model) {
		if ratio := geometry["aspectRatio"]; ratio != "" {
			if !geminiImageAspectRatios(parsed.Model)[ratio] {
				if normalized := geminiImageAspectRatioForPixelSize(parsed.Size, parsed.Model); normalized != "" {
					geometry["aspectRatio"] = normalized
				} else {
					return nil, geminiImageInputError("unsupported Gemini image aspect ratio")
				}
			}
		}
	}
	if isNanoBanana3(parsed.Model) {
		if parsed.Background != "" {
			geometry["background"] = strings.ToUpper(parsed.Background)
		}
		if upscale {
			geometry["task"] = parsed.Task
		}
	}
	if len(geometry) > 0 {
		config["imageConfig"] = geometry
	}
	prompt := parsed.Prompt
	if isNanoBanana3(parsed.Model) && parsed.Layer {
		prompt += nanoBanana3LayerInstruction(parsed.LayerMaxCount)
	}
	var parts []geminiPart
	if prompt != "" {
		parts = append(parts, geminiPart{Text: prompt})
	}
	var total int64
	limit := int64(openAIImageMaxUploadPartSize * 4)
	if s.cfg != nil && s.cfg.Gateway.MaxBodySize > 0 {
		limit = s.cfg.Gateway.MaxBodySize
	}
	appendImage := func(data []byte) error {
		if !isBackfillImageContent(data) {
			return geminiImageInputError("invalid reference image format")
		}
		total += int64(len(data))
		if total > limit {
			return geminiImageInputError("reference images exceed size limit")
		}
		parts = append(parts, geminiPart{InlineData: &geminiInlineData{MimeType: detectedImageContentType(data), Data: base64.StdEncoding.EncodeToString(data)}})
		return nil
	}
	for _, upload := range parsed.Uploads {
		if err := appendImage(upload.Data); err != nil {
			return nil, err
		}
	}
	for _, raw := range parsed.InputImageURLs {
		var data []byte
		if strings.HasPrefix(raw, "data:") {
			data, _, err = (&ImageResultUploader{maxDownloadBytes: openAIImageMaxUploadPartSize}).decodeImageDataURL(raw)
			if err != nil {
				return nil, geminiImageInputError("invalid reference image data URL")
			}
		} else {
			if _, err := parseGeminiReferenceImageURL(raw); err != nil {
				return nil, geminiImageInputError("invalid reference image URL")
			}
			data, _, err = s.fetchGeminiReferenceImage(ctx, account, raw)
			if err != nil {
				return nil, errors.New("unable to retrieve reference image")
			}
		}
		if err := appendImage(data); err != nil {
			return nil, err
		}
	}
	return json.Marshal(map[string]any{"contents": []map[string]any{{"role": "user", "parts": parts}}, "generationConfig": config})
}

func geminiImagesGeometry(size, quality string) (map[string]string, error) {
	fields := map[string]string{}
	size = strings.ToLower(strings.TrimSpace(size))
	quality = strings.ToUpper(strings.TrimSpace(quality))
	switch {
	case size == "" || size == "auto":
	case size == "1k" || size == "2k" || size == "4k" || size == "8k":
		fields["imageSize"] = strings.ToUpper(size)
	default:
		w, h, ok := parseImageBillingDimensions(size)
		if ok {
			edge := max(w, h)
			switch {
			case edge <= 1024:
				fields["imageSize"] = "1K"
			case edge <= 2048:
				fields["imageSize"] = "2K"
			case edge <= 4096:
				fields["imageSize"] = "4K"
			case edge <= 8192:
				fields["imageSize"] = "8K"
			default:
				return nil, geminiImageInputError("unsupported Gemini pixel dimensions")
			}
			fields["aspectRatio"] = videoAspectRatioFromSize(fmt.Sprintf("%dx%d", w, h))
		} else if w, h, ok := parseImageBillingDimensions(strings.Replace(size, ":", "x", 1)); ok && strings.Contains(size, ":") {
			fields["aspectRatio"] = fmt.Sprintf("%d:%d", w, h)
		} else {
			return nil, geminiImageInputError("unsupported Gemini image size")
		}
	}
	switch quality {
	case "", "AUTO":
	case "1K", "2K", "4K", "8K":
		if tier := fields["imageSize"]; tier != "" && tier != quality {
			return nil, geminiImageInputError("conflicting image resolution in size and quality")
		}
		fields["imageSize"] = quality
	default:
		// OpenAI quality values (standard, hd, high, medium, low) are ignored;
		// Gemini does not have an equivalent and will use its default quality.
	}
	return fields, nil
}

// At most two requests at a time may retain a maximum-size response and decoded image set.
var nativeImageResponseSlots = make(chan struct{}, 2)

func readNativeImageResponseBody(resp *http.Response, cfg *config.Config, c *gin.Context) ([]byte, error) {
	maxBytes := config.DefaultImageResponseReadMaxBytes
	if cfg != nil && cfg.Gateway.ImageResponseReadMaxBytes > 0 {
		maxBytes = cfg.Gateway.ImageResponseReadMaxBytes
	}
	body, err := readUpstreamResponseBodyLimited(resp.Body, maxBytes)
	if err != nil {
		if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
			setOpsUpstreamError(c, http.StatusBadGateway, "upstream response too large", "")
			openAITooLargeError(c)
		}
		return nil, err
	}
	return body, nil
}

// Avoid allocating a gjson.Result slice proportional to the number of candidates or parts.
func nativeImageArray(array gjson.Result) iter.Seq[gjson.Result] {
	return func(yield func(gjson.Result) bool) {
		if array.IsArray() {
			array.ForEach(func(_, value gjson.Result) bool { return yield(value) })
		}
	}
}

// The signal detector normally extracts the primary candidate as a JSON string. On
// a successful image response that candidate alone can span hundreds of MiB.
func nativeImageSignal(body []byte, root gjson.Result) (geminiResponseSignal, bool) {
	if !root.IsObject() {
		return detectGeminiResponseSignalInBody(body)
	}
	if inner := root.Get("response"); inner.IsObject() {
		root = inner
	}
	if root.Get("error").IsObject() || root.Get("promptFeedback.blockReason").String() != "" {
		return detectGeminiResponseSignalInBody(body)
	}
	for candidate := range nativeImageArray(root.Get("candidates")) {
		if candidate.Get("index").Int() == 0 {
			if isGeminiContentFilterFinishReason(strings.ToUpper(strings.TrimSpace(candidate.Get("finishReason").String()))) {
				return detectGeminiResponseSignalInBody(body)
			}
			break
		}
	}
	return geminiResponseSignal{}, false
}

func nativeGeminiImageResults(root gjson.Result, parsed *OpenAIImagesRequest) (results []ImageTaskLogResult, sizes []string, firstSize string, err error) {
	for candidate := range nativeImageArray(root.Get("candidates")) {
		for part := range nativeImageArray(candidate.Get("content.parts")) {
			if part.Get("thought").Bool() {
				continue
			}
			if parsed != nil && parsed.Layer && len(results) >= parsed.LayerMaxCount {
				continue
			}
			inline := part.Get("inlineData")
			if !inline.IsObject() {
				inline = part.Get("inline_data")
			}
			mimeType := strings.TrimSpace(inline.Get("mimeType").Str)
			if mimeType == "" {
				mimeType = strings.TrimSpace(inline.Get("mime_type").Str)
			}
			if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
				continue
			}
			encoded := strings.TrimSpace(inline.Get("data").Str)
			if encoded == "" {
				continue
			}
			data, err := base64.StdEncoding.DecodeString(encoded)
			contentType := detectedImageContentType(data)
			if _, allowed := openAIImageBackfillContentTypes[contentType]; err != nil || !allowed {
				return nil, nil, "", errors.New("invalid Gemini image output")
			}
			size := nativeImageDimensions(data)
			if size != "" {
				sizes = append(sizes, size)
			}
			if len(results) == 0 {
				firstSize = size
			}
			results = append(results, ImageTaskLogResult{Data: data, ContentType: contentType})
		}
	}
	if len(results) == 0 {
		if parsed != nil && (parsed.Layer || parsed.Background == "transparent") {
			return nil, nil, "", nanoBanana3OutputError("Nano Banana 3 did not return a verified image")
		}
		return nil, nil, "", errors.New("Gemini returned no image output")
	}
	if parsed != nil && parsed.Layer {
		canvas := ""
		for index, result := range results {
			dimensions := nativeImageDimensions(result.Data)
			if index == 0 {
				if dimensions == "" {
					return nil, nil, "", nanoBanana3OutputError("Nano Banana 3 returned an invalid image layer. Please retry.")
				}
				canvas = dimensions
			} else if dimensions == "" || dimensions != canvas {
				return nil, nil, "", nanoBanana3OutputError("Nano Banana 3 layers do not share one canvas. Please retry.")
			}
			mustBeTransparent := parsed.Background == "transparent" || index > 0
			if mustBeTransparent {
				transparent, visible, checkErr := nativePNGAlpha(result.Data)
				if checkErr != nil || !transparent || !visible {
					return nil, nil, "", nanoBanana3OutputError("Nano Banana 3 did not return a verified transparent PNG layer.")
				}
			}
		}
	} else if parsed != nil && parsed.Background == "transparent" {
		for _, result := range results {
			transparent, visible, checkErr := nativePNGAlpha(result.Data)
			if checkErr != nil || !transparent || !visible {
				return nil, nil, "", nanoBanana3OutputError("Nano Banana 3 did not return a verified transparent PNG. Please retry or remove the transparent background option.")
			}
		}
	}
	return results, sizes, firstSize, nil
}

const maxNanoBanana3AlphaDecodePixels = 70_000_000

func nativePNGAlpha(data []byte) (transparent, visible bool, err error) {
	if detectedImageContentType(data) != "image/png" {
		return false, false, errors.New("image is not PNG")
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return false, false, err
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxNanoBanana3AlphaDecodePixels {
		return false, false, errors.New("PNG dimensions exceed alpha validation limit")
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return false, false, err
	}
	bounds := decoded.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			_, _, _, alpha := decoded.At(x, y).RGBA()
			if alpha > 0 {
				visible = true
			}
			if alpha < 0xffff {
				transparent = true
			}
			if transparent && visible {
				return true, true, nil
			}
		}
	}
	return transparent, visible, nil
}

func nativeImageDimensions(data []byte) string {
	if width, height, ok := detectOpenAIWebPDimensions(data); ok {
		return fmt.Sprintf("%dx%d", width, height)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data[:min(int64(len(data)), maxOpenAIImageDimensionProbeBytes)]))
	if err == nil && cfg.Width > 0 && cfg.Height > 0 {
		return fmt.Sprintf("%dx%d", cfg.Width, cfg.Height)
	}
	return ""
}

// A write failure ends delivery immediately. The upstream already produced these billable images.
func writeNativeImageJSON(w io.Writer, metadata []byte, results []ImageTaskLogResult, format string) {
	out := bufio.NewWriterSize(w, 32<<10)
	_, _ = out.Write(metadata[:len(metadata)-1]) // append data to the JSON metadata object
	_, _ = out.WriteString(`,"data":[`)
	for i, img := range results {
		if i > 0 {
			_ = out.WriteByte(',')
		}
		if format == "url" {
			_, _ = out.WriteString(`{"url":"data:` + img.ContentType + `;base64,`)
		} else {
			_, _ = out.WriteString(`{"b64_json":"`)
		}
		enc := base64.NewEncoder(base64.StdEncoding, out)
		if _, err := enc.Write(img.Data); err != nil {
			return
		}
		if err := enc.Close(); err != nil {
			return
		}
		_, _ = out.WriteString(`"}`)
	}
	_, _ = out.WriteString(`]}`)
	_ = out.Flush()
}

func (s *OpenAIGatewayService) writeNativeImagesResponse(c *gin.Context, resp *http.Response, parsed *OpenAIImagesRequest, model string) (OpenAIUsage, int, []string, error) {
	nativeImageResponseSlots <- struct{}{}
	defer func() { <-nativeImageResponseSlots }()
	body, err := readNativeImageResponseBody(resp, s.cfg, c)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	if !json.Valid(body) {
		return OpenAIUsage{}, 0, nil, errors.New("invalid Gemini image response")
	}
	root := parseRawJSONView(body)
	if sig, ok := nativeImageSignal(body, root); ok {
		return OpenAIUsage{}, 0, nil, &OpenAIImagesUpstreamError{StatusCode: sig.Status, ErrorType: "upstream_error", Code: sig.Reason, Message: sanitizeUpstreamErrorMessage(sig.Message)}
	}
	results, sizes, firstSize, err := nativeGeminiImageResults(root, parsed)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	u := extractGeminiUsage(body)
	usage := claudeUsageToOpenAIUsage(u)
	meta := struct {
		Created int64        `json:"created"`
		Size    string       `json:"size,omitempty"`
		Model   string       `json:"model,omitempty"`
		Usage   *OpenAIUsage `json:"usage,omitempty"`
	}{Created: time.Now().Unix(), Size: firstSize, Model: model}
	if u != nil {
		usage.ImageOutputTokens = u.ImageOutputTokens
		meta.Usage = &usage
	}
	metadata, err := json.Marshal(meta)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	captureNativeImageTaskResults(c, results)
	if rid := resp.Header.Get("x-request-id"); rid != "" {
		c.Header("x-request-id", rid)
	}
	c.Header("Content-Type", "application/json")
	c.Status(http.StatusOK)
	writeNativeImageJSON(c.Writer, metadata, results, parsed.ResponseFormat)
	return usage, len(results), sizes, nil
}

func (s *OpenAIGatewayService) fetchGeminiReferenceImage(ctx context.Context, account *Account, imageURL string) ([]byte, string, error) {
	u, err := parseGeminiReferenceImageURL(imageURL)
	if err != nil {
		return nil, "", err
	}
	if err := rejectPrivateImageHost(u.String()); err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(WithHTTPUpstreamPublicHostsOnly(ctx), openAIImageURLDownloadTimeout)
	defer cancel()
	ctx = WithHTTPRedirectValidator(ctx, func(target *url.URL) error {
		_, err := parseGeminiReferenceImageURL(target.String())
		return err
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "image/*")
	proxyURL := ""
	accountID := int64(0)
	concurrency := 0
	if account != nil {
		accountID = account.ID
		concurrency = account.Concurrency
		if account.ProxyID != nil && account.Proxy != nil {
			proxyURL = account.Proxy.URL()
		}
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, accountID, concurrency)
	if err != nil {
		return nil, "", err
	}
	return readGeminiReferenceImage(resp)
}

func parseGeminiReferenceImageURL(raw string) (*url.URL, error) {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("invalid image URL")
	}
	return u, nil
}

func readGeminiReferenceImage(resp *http.Response) ([]byte, string, error) {
	if resp == nil || resp.Body == nil {
		return nil, "", fmt.Errorf("empty image response")
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, "", fmt.Errorf("status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (20<<20)+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > 20<<20 {
		return nil, "", fmt.Errorf("response exceeds 20 MiB")
	}
	if len(data) == 0 || !isBackfillImageContent(data) {
		return nil, "", fmt.Errorf("downloaded response is not an allowed image format")
	}
	mimeType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if strings.Contains(mimeType, ";") {
		mimeType = strings.TrimSpace(strings.SplitN(mimeType, ";", 2)[0])
	}
	if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
		mimeType = http.DetectContentType(data)
	}
	return data, mimeType, nil
}
