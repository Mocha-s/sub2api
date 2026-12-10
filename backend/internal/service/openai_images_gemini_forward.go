package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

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
	if parsed.Prompt == "" {
		return nil, geminiImageInputError("prompt is required")
	}
	if parsed.HasMask || parsed.Stream || parsed.PartialImages != nil || parsed.OutputCompression != nil || parsed.OutputFormat != "" || parsed.Background != "" || parsed.Style != "" || parsed.InputFidelity != "" || parsed.Moderation != "" || parsed.ReasoningEffort != "" {
		return nil, geminiImageInputError("unsupported image option for Gemini generateContent")
	}
	if parsed.ResponseFormat != "" && parsed.ResponseFormat != "url" && parsed.ResponseFormat != "b64_json" {
		return nil, geminiImageInputError("unsupported response_format")
	}
	config := map[string]any{"responseModalities": []string{"TEXT", "IMAGE"}}
	if parsed.N > 1 {
		config["candidateCount"] = parsed.N
	}
	geometry, err := geminiImagesGeometry(parsed.Size, parsed.Quality)
	if err != nil {
		return nil, err
	}
	if len(geometry) > 0 {
		config["imageConfig"] = geometry
	}
	parts := []geminiPart{{Text: parsed.Prompt}}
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

func (s *OpenAIGatewayService) writeNativeImagesResponse(c *gin.Context, resp *http.Response, parsed *OpenAIImagesRequest, model string) (OpenAIUsage, int, []string, error) {
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	if sig, ok := detectGeminiResponseSignalInBody(body); ok {
		return OpenAIUsage{}, 0, nil, &OpenAIImagesUpstreamError{StatusCode: sig.Status, ErrorType: "upstream_error", Code: sig.Reason, Message: sanitizeUpstreamErrorMessage(sig.Message)}
	}
	var images []openAIResponsesImageResult
	for _, img := range extractBatchImageInlineImages(gjson.GetBytes(body, "candidates").Value()) {
		data, err := base64.StdEncoding.DecodeString(img.Base64Data)
		if err != nil || !isBackfillImageContent(data) {
			return OpenAIUsage{}, 0, nil, errors.New("invalid Gemini image output")
		}
		images = append(images, openAIResponsesImageResult{Result: img.Base64Data, OutputFormat: strings.TrimPrefix(detectedImageContentType(data), "image/")})
	}
	if len(images) == 0 {
		return OpenAIUsage{}, 0, nil, errors.New("Gemini returned no image output")
	}
	meta := openAIResponsesImageResult{Model: model}
	reconcileOpenAIResponsesImageResultSizes(images, &meta)
	u := extractGeminiUsage(body)
	usage := claudeUsageToOpenAIUsage(u)
	var usageRaw []byte
	if u != nil {
		usage.ImageOutputTokens = u.ImageOutputTokens
		usageRaw, err = json.Marshal(usage)
		if err != nil {
			return OpenAIUsage{}, 0, nil, err
		}
	}
	result, err := buildOpenAIImagesAPIResponse(images, 0, usageRaw, meta, parsed.ResponseFormat)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	if rid := resp.Header.Get("x-request-id"); rid != "" {
		c.Header("x-request-id", rid)
	}
	c.Data(http.StatusOK, "application/json", result)
	return usage, len(images), openAIResponsesImageResultSizes(images), nil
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
