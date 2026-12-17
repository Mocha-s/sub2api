package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type cangyuanNanoTaskUnresolvedError struct{ reason string }

func (e *cangyuanNanoTaskUnresolvedError) Error() string {
	return "Cangyuan Nano Banana task result unavailable: " + e.reason
}

func cangyuanNanoTaskState(body []byte) (done, failed bool, message string) {
	switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String())) {
	case "completed", "succeeded", "success":
		return true, false, ""
	case "failed", "cancelled", "canceled":
		message = strings.TrimSpace(gjson.GetBytes(body, "error.message").String())
		if message == "" {
			message = "image task failed"
		}
		return false, true, message
	}
	if len(gjson.GetBytes(body, "data").Array()) > 0 {
		return true, false, ""
	}
	return false, false, ""
}

// awaitCangyuanNanoBanana3Task polls the existing task after an async receipt
// or a 504 carrying X-Cangyuan-Task-Id. It never re-submits image creation.
func (s *OpenAIGatewayService) awaitCangyuanNanoBanana3Task(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	token string,
	proxyURL string,
	createURL string,
	resp *http.Response,
) (*http.Response, error) {
	initial, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, nil)
	_ = resp.Body.Close()
	taskID := strings.TrimSpace(resp.Header.Get("X-Cangyuan-Task-Id"))
	if err == nil {
		if done, failed, message := cangyuanNanoTaskState(initial); done {
			return rebuildMidjourneyResponse(resp, initial), nil
		} else if failed {
			return nil, s.cangyuanNanoTaskFailed(c, message)
		}
	}
	if err == nil {
		if bodyTaskID := strings.TrimSpace(gjson.GetBytes(initial, "id").String()); bodyTaskID != "" {
			taskID = bodyTaskID
		} else if bodyTaskID := strings.TrimSpace(gjson.GetBytes(initial, "task_id").String()); bodyTaskID != "" {
			taskID = bodyTaskID
		}
	}
	if taskID == "" {
		reason := "upstream response did not include a task id"
		if err != nil {
			reason = "could not read task receipt and response did not include a task id"
		}
		return nil, s.cangyuanNanoTaskUnresolved(c, "", reason)
	}

	pollURL := strings.TrimRight(createURL, "/") + "/" + url.PathEscape(taskID)
	pollCtx, cancel := context.WithDeadline(ctx, time.Now().Add(midjourneyAsyncPollTimeout))
	defer cancel()
	for {
		timer := time.NewTimer(midjourneyAsyncPollInterval)
		select {
		case <-pollCtx.Done():
			timer.Stop()
			return nil, s.cangyuanNanoTaskUnresolved(c, taskID, "poll safety limit reached")
		case <-timer.C:
		}
		req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(pollCtx, HTTPUpstreamProfileOpenAI), http.MethodGet, pollURL, nil)
		if err != nil {
			return nil, s.cangyuanNanoTaskUnresolved(c, taskID, "could not build task query")
		}
		headers, err := s.buildOpenAIAuthenticationHeaders(pollCtx, account, token)
		if err != nil {
			return nil, s.cangyuanNanoTaskUnresolved(c, taskID, "could not authenticate task query")
		}
		for key, values := range headers {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
		if userAgent := account.GetOpenAIUserAgent(); userAgent != "" {
			req.Header.Set("User-Agent", userAgent)
		}
		account.ApplyHeaderOverrides(req.Header)
		pollResp, err := s.doOpenAIUpstream(req, proxyURL, account)
		if err != nil {
			continue
		}
		body, readErr := ReadUpstreamResponseBody(pollResp.Body, s.cfg, c, nil)
		_ = pollResp.Body.Close()
		if readErr != nil {
			continue
		}
		if pollResp.StatusCode >= 500 || pollResp.StatusCode == http.StatusNotFound ||
			pollResp.StatusCode == http.StatusRequestTimeout || pollResp.StatusCode == http.StatusTooManyRequests {
			continue
		}
		if pollResp.StatusCode >= 400 {
			return nil, s.cangyuanNanoTaskUnresolved(c, taskID, fmt.Sprintf("task query returned http %d", pollResp.StatusCode))
		}
		if done, failed, message := cangyuanNanoTaskState(body); done {
			return rebuildMidjourneyResponse(pollResp, body), nil
		} else if failed {
			return nil, s.cangyuanNanoTaskFailed(c, message)
		}
	}
}

func (s *OpenAIGatewayService) cangyuanNanoTaskUnresolved(c *gin.Context, taskID, reason string) error {
	taskID = strings.TrimSpace(taskID)
	if taskID != "" {
		reason = "task_id=" + taskID + ": " + reason
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Kind: "cangyuan_image_task_unresolved", Message: "Cangyuan Nano Banana task unresolved: " + reason,
	})
	if writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadGateway, ErrorType: "upstream_error",
		Code: "image_task_unresolved", Message: "Image task status is unavailable. The upstream task may still be running.",
	}) {
		MarkResponseCommitted(c)
	}
	return &cangyuanNanoTaskUnresolvedError{reason: reason}
}

func (s *OpenAIGatewayService) cangyuanNanoTaskFailed(c *gin.Context, message string) error {
	err := &OpenAIImagesUpstreamError{
		StatusCode: http.StatusUnprocessableEntity, ErrorType: "upstream_error",
		Code: "image_task_failed", Message: sanitizeUpstreamErrorMessage(message),
	}
	writeOpenAIImagesUpstreamErrorResponse(c, err)
	return err
}

func (s *OpenAIGatewayService) handleCangyuanNanoBanana3Response(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	parsed *OpenAIImagesRequest,
) (OpenAIUsage, int, []string, error) {
	body, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	body, count, sizes, err := s.validateCangyuanNanoBanana3Outputs(ctx, account, parsed, body)
	if err != nil {
		return OpenAIUsage{}, 0, nil, err
	}
	// Cangyuan returns a small JSON receipt even when the actual 8K PNG is
	// larger than the generic URL limit. Carry the image budget to async storage.
	if parsed != nil && strings.EqualFold(parsed.Quality, "8k") {
		if value, ok := c.Get(imageTaskLogCaptureKey); ok {
			if capture, ok := value.(*ImageTaskLogCapture); ok && capture != nil {
				capture.offloadImageLimit = s.cangyuanNanoImageLimit()
			}
		}
	}
	body = s.backfillOpenAIImagesB64JSON(ctx, account, parsed, body)
	responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	contentType := "application/json"
	if s.cfg != nil && !s.cfg.Security.ResponseHeaders.Enabled {
		if upstreamType := resp.Header.Get("Content-Type"); upstreamType != "" {
			contentType = upstreamType
		}
	}
	c.Data(http.StatusOK, contentType, body)
	usage, _ := extractOpenAIImagesUsageFromJSONBytes(body)
	return usage, count, sizes, nil
}

func (s *OpenAIGatewayService) validateCangyuanNanoBanana3Outputs(
	ctx context.Context,
	account *Account,
	parsed *OpenAIImagesRequest,
	body []byte,
) ([]byte, int, []string, error) {
	if !gjson.ValidBytes(body) {
		return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned an invalid image response.")
	}
	maxCount := 1
	if parsed != nil && parsed.Layer {
		maxCount = parsed.LayerMaxCount
		if maxCount < 1 {
			maxCount = 4
		}
	}
	items := gjson.GetBytes(body, "data")
	if !items.IsArray() {
		return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned no image output.")
	}
	for index := len(items.Array()) - 1; index >= maxCount; index-- {
		var err error
		body, err = sjson.DeleteBytes(body, fmt.Sprintf("data.%d", index))
		if err != nil {
			return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned an invalid image response.")
		}
	}
	items = gjson.GetBytes(body, "data")
	if !items.IsArray() || len(items.Array()) == 0 {
		return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned no image output.")
	}
	for _, item := range items.Array() {
		if strings.TrimSpace(item.Get("url").String()) == "" && strings.TrimSpace(item.Get("b64_json").String()) == "" {
			return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned an invalid image output.")
		}
	}

	validatePixels := parsed != nil && (parsed.Layer || parsed.Background == "transparent")
	if !validatePixels {
		return body, len(items.Array()), collectOpenAIResponseImageOutputSizesFromJSONBytes(body), nil
	}
	canvas := ""
	for index, item := range items.Array() {
		data, err := s.cangyuanNanoOutputBytes(ctx, account, item)
		if err != nil {
			return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned an invalid image layer.")
		}
		dimensions := nativeImageDimensions(data)
		if dimensions == "" {
			return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 returned an undecodable image layer.")
		}
		if index == 0 {
			canvas = dimensions
		} else if dimensions != canvas {
			return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 layers do not share one canvas.")
		}
		requireAlpha := parsed.Background == "transparent" || index > 0
		if requireAlpha {
			transparent, visible, err := nativePNGAlpha(data)
			if err != nil || !transparent || !visible {
				return nil, 0, nil, nanoBanana3OutputError("Nano Banana 3 did not return a verified transparent PNG layer.")
			}
		}
	}
	return body, len(items.Array()), collectOpenAIResponseImageOutputSizesFromJSONBytes(body), nil
}

func (s *OpenAIGatewayService) cangyuanNanoOutputBytes(ctx context.Context, account *Account, item gjson.Result) ([]byte, error) {
	encoded := strings.TrimSpace(item.Get("b64_json").String())
	if encoded != "" {
		if strings.HasPrefix(strings.ToLower(encoded), "data:") {
			data, _, err := (&ImageResultUploader{maxDownloadBytes: config.DefaultImageResponseReadMaxBytes}).decodeImageDataURL(encoded)
			return data, err
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			data, err = base64.RawStdEncoding.DecodeString(encoded)
		}
		return data, err
	}
	imageURL := strings.TrimSpace(item.Get("url").String())
	if strings.HasPrefix(strings.ToLower(imageURL), "data:") {
		data, _, err := (&ImageResultUploader{maxDownloadBytes: config.DefaultImageResponseReadMaxBytes}).decodeImageDataURL(imageURL)
		return data, err
	}
	u, err := parseGeminiReferenceImageURL(imageURL)
	if err != nil {
		return nil, err
	}
	if err := rejectPrivateImageHost(u.String()); err != nil {
		return nil, err
	}
	if err := s.validateOutboundImageURL(u.String()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(WithHTTPUpstreamPublicHostsOnly(ctx), openAIImageURLDownloadTimeout)
	defer cancel()
	ctx = WithHTTPRedirectValidator(ctx, func(target *url.URL) error {
		parsedTarget, err := parseGeminiReferenceImageURL(target.String())
		if err != nil {
			return err
		}
		return rejectPrivateImageHost(parsedTarget.String())
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "image/png,image/*;q=0.9")
	proxyURL := ""
	accountID, concurrency := int64(0), 0
	if account != nil {
		accountID, concurrency = account.ID, account.Concurrency
		if account.ProxyID != nil && account.Proxy != nil {
			proxyURL = account.Proxy.URL()
		}
	}
	response, err := s.httpUpstream.Do(request, proxyURL, accountID, concurrency)
	if err != nil {
		return nil, err
	}
	if response == nil || response.Body == nil {
		return nil, errors.New("empty image response")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("image download returned http %d", response.StatusCode)
	}
	limit := s.cangyuanNanoImageLimit()
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || !isBackfillImageContent(data) {
		return nil, errors.New("downloaded output is too large or not an image")
	}
	return data, nil
}

func (s *OpenAIGatewayService) cangyuanNanoImageLimit() int64 {
	if s.cfg != nil && s.cfg.Gateway.ImageResponseReadMaxBytes > 0 {
		return s.cfg.Gateway.ImageResponseReadMaxBytes
	}
	return config.DefaultImageResponseReadMaxBytes
}

func (s *OpenAIGatewayService) validateOutboundImageURL(raw string) error {
	validated, err := s.validateOutboundURL(raw)
	if err != nil {
		return err
	}
	parsed, err := url.Parse(validated)
	if err != nil {
		return err
	}
	return rejectPrivateImageHost(parsed.String())
}
