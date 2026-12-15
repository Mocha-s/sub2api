package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Some new-api upstreams (e.g. 苍元) reject JSON images[].image_url edits with
// convert_request_failed (500) or, since 2026-12-14, 400 invalid_request with
// "Reference image was not delivered correctly" — but accept the same
// references as multipart uploads.
func shouldRetryOpenAIImagesEditsAsMultipart(parsed *OpenAIImagesRequest, respBody []byte) bool {
	if parsed == nil || !parsed.IsEdits() || parsed.Multipart || len(parsed.InputImageURLs) == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(respBody, "error.code").String()), "convert_request_failed") {
		return true
	}
	return strings.Contains(strings.ToLower(gjson.GetBytes(respBody, "error.message").String()), "reference image was not delivered")
}

// retryOpenAIImagesEditsAsMultipart resends a rejected JSON edits request once
// as multipart on the same account. Any failure keeps the original response so
// normal failover handling still applies.
func (s *OpenAIGatewayService) retryOpenAIImagesEditsAsMultipart(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *OpenAIImagesRequest,
	model string,
	token string,
	proxyURL string,
	resp *http.Response,
	req *http.Request,
	midjourneyAsync bool,
) (*http.Response, *http.Request, error) {
	respBody := s.readUpstreamErrorBody(resp)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(respBody))
	if !shouldRetryOpenAIImagesEditsAsMultipart(parsed, respBody) {
		return resp, req, nil
	}
	if isMidjourneyImageGenerationModel(model) {
		// 与 JSON 首发一致：客户端 async 不转发，桥开启时再补 async=true。
		if stripped, stripErr := stripMidjourneyClientAsync(body, "application/json"); stripErr == nil {
			body = stripped
		}
	}
	mpBody, mpType, err := s.buildOpenAIImagesEditsMultipartBody(ctx, account, body, parsed, model)
	if err == nil && midjourneyAsync {
		mpBody, mpType, err = setMidjourneyAsyncFlag(mpBody, mpType)
	}
	if err != nil {
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images edits multipart retry skipped account_id=%d err=%s", account.ID, sanitizeUpstreamErrorMessage(err.Error()))
		return resp, req, nil
	}
	retryReq, err := s.buildOpenAIImagesRequest(ctx, c, account, mpBody, mpType, token, parsed.Endpoint)
	if err != nil {
		return resp, req, nil
	}
	retryResp, err := s.doOpenAIUpstream(retryReq, proxyURL, account)
	if err != nil {
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images edits multipart retry failed account_id=%d err=%s", account.ID, sanitizeUpstreamErrorMessage(err.Error()))
		return resp, req, nil
	}
	logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Images edits retried as multipart account_id=%d images=%d status=%d", account.ID, len(parsed.InputImageURLs), retryResp.StatusCode)
	return retryResp, retryReq, nil
}

func (s *OpenAIGatewayService) buildOpenAIImagesEditsMultipartBody(ctx context.Context, account *Account, body []byte, parsed *OpenAIImagesRequest, model string) ([]byte, string, error) {
	limit := int64(openAIImageMaxUploadPartSize * 4)
	if s.cfg != nil && s.cfg.Gateway.MaxBodySize > 0 {
		limit = s.cfg.Gateway.MaxBodySize
	}
	var total int64
	load := func(raw string) ([]byte, string, error) {
		var data []byte
		var mimeType string
		var err error
		if strings.HasPrefix(raw, "data:") {
			data, mimeType, err = (&ImageResultUploader{maxDownloadBytes: openAIImageMaxUploadPartSize}).decodeImageDataURL(raw)
		} else {
			data, mimeType, err = s.fetchGeminiReferenceImage(ctx, account, raw)
		}
		if err != nil {
			return nil, "", err
		}
		if !isBackfillImageContent(data) {
			return nil, "", errors.New("invalid reference image format")
		}
		if total += int64(len(data)); total > limit {
			return nil, "", errors.New("reference images exceed size limit")
		}
		if !strings.HasPrefix(strings.ToLower(mimeType), "image/") {
			mimeType = detectImageContentType(data)
		}
		return data, mimeType, nil
	}

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	var writeErr error
	writeField := func(name, value string) {
		if writeErr == nil {
			writeErr = writer.WriteField(name, value)
		}
	}
	writeFile := func(field, fileName, mimeType string, data []byte) {
		if writeErr != nil {
			return
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, field, fileName))
		header.Set("Content-Type", mimeType)
		part, err := writer.CreatePart(header)
		if err == nil {
			_, err = part.Write(data)
		}
		writeErr = err
	}

	writeField("model", model)
	gjson.ParseBytes(body).ForEach(func(key, value gjson.Result) bool {
		switch name := key.String(); {
		case name == "model" || name == "images" || name == "mask":
		case value.Type == gjson.String:
			writeField(name, value.String())
		case value.Type == gjson.Number || value.Type == gjson.True || value.Type == gjson.False:
			writeField(name, value.Raw)
			// shortcut: nested objects/arrays (e.g. metadata) have no multipart form; dropped until an upstream needs them.
		}
		return writeErr == nil
	})

	imageField := "image"
	if len(parsed.InputImageURLs) > 1 {
		imageField = "image[]"
	}
	for i, raw := range parsed.InputImageURLs {
		data, mimeType, err := load(raw)
		if err != nil {
			return nil, "", fmt.Errorf("load reference image %d: %w", i+1, err)
		}
		writeFile(imageField, fmt.Sprintf("image_%d%s", i+1, extensionForContentType(mimeType)), mimeType, data)
	}
	if raw := strings.TrimSpace(parsed.MaskImageURL); raw != "" {
		data, mimeType, err := load(raw)
		if err != nil {
			return nil, "", fmt.Errorf("load mask image: %w", err)
		}
		writeFile("mask", "mask"+extensionForContentType(mimeType), mimeType, data)
	}
	if writeErr != nil {
		return nil, "", writeErr
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}
