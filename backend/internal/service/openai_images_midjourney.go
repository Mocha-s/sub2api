package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// midjourneySpeedFlags 与苍元 billing_expr 一致：prompt 末尾的速度参数也决定计价档位。
var midjourneySpeedFlags = []string{"turbo", "fast", "relax"}

// midjourneyTierCandidatesFromJSON 按优先级返回 MJ 计费档位候选：动作 > 速度 > 高清。
func midjourneyTierCandidatesFromJSON(body []byte) []string {
	operation := gjson.GetBytes(body, "operation").String()
	if operation == "" {
		operation = gjson.GetBytes(body, "mj_operation").String()
	}
	hdValue := ""
	hd := gjson.GetBytes(body, "hd")
	if !hd.Exists() {
		hd = gjson.GetBytes(body, "mj.hd")
	}
	if hd.Type == gjson.True || hd.Type == gjson.False {
		hdValue = hd.String()
	}
	return midjourneyTierCandidatesFromFields(operation, gjson.GetBytes(body, "speed").String(), gjson.GetBytes(body, "prompt").String(), hdValue)
}

func midjourneyTierCandidatesFromFields(operation, speed, prompt, hd string) []string {
	var out []string
	if op := strings.ToLower(strings.TrimSpace(operation)); op != "" && op != "imagine" {
		out = append(out, op)
	}
	if sp := strings.ToLower(strings.TrimSpace(speed)); sp != "" {
		out = append(out, sp)
	} else {
		fields := strings.Fields(strings.ToLower(prompt))
		for _, flag := range midjourneySpeedFlags {
			if slices.Contains(fields, "--"+flag) {
				out = append(out, flag)
				break
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(hd)) {
	case "true":
		out = append(out, "hd")
	case "false":
		out = append(out, "sd")
	}
	return out
}

// stripMidjourneyClientAsync 删除客户端的 async：本站不代理上游任务查询，回执对客户端无用却会被计费。
// multipart 原样返回：表单里的 async 字段极少出现，日后出现由异步桥统一覆盖。
func stripMidjourneyClientAsync(body []byte, contentType string) ([]byte, error) {
	if !gjson.ValidBytes(body) || !gjson.GetBytes(body, "async").Exists() {
		return body, nil
	}
	return sjson.DeleteBytes(body, "async")
}

// resolveImageChannelTier 选第一个在渠道档位里有按次价的 MJ 候选；都没有时保持原尺寸档。
func resolveImageChannelTier(resolved *ResolvedPricing, sizeTier string, candidates []string) string {
	if resolved == nil {
		return sizeTier
	}
	for _, candidate := range candidates {
		wanted := NormalizeVideoBillingTierLabel(candidate)
		for _, tier := range resolved.RequestTiers {
			if tier.PerRequestPrice != nil && NormalizeVideoBillingTierLabel(tier.TierLabel) == wanted {
				return wanted
			}
		}
	}
	return sizeTier
}

// ImageTaskModeCredential 账号凭据键：取值 "sync" 或 "async_poll"，覆盖按上游域名的默认判定。
const ImageTaskModeCredential = "image_task_mode"

var (
	midjourneyAsyncPollInterval = 5 * time.Second
	midjourneyAsyncPollTimeout  = 30 * time.Minute
)

// midjourneyAsyncPollEnabled：苍元 MJ（尤其 mj2-*）要求 async:true + 按创建路径轮询；同步模式排队超时会 504，换号重提会重复扣费。
func midjourneyAsyncPollEnabled(account *Account, model string) bool {
	if account == nil || !isMidjourneyImageGenerationModel(model) {
		return false
	}
	switch strings.TrimSpace(account.GetCredential(ImageTaskModeCredential)) {
	case "async_poll":
		return true
	case "sync":
		return false
	}
	return upstreamStatusHost(account.GetCredential("base_url")) == "cangyuansuanli.cn"
}

func setMidjourneyAsyncFlag(body []byte, contentType string) ([]byte, string, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		return appendMultipartField(body, contentType, "async", "true")
	}
	out, err := sjson.SetBytes(body, "async", true)
	return out, contentType, err
}

// appendMultipartField 复制原有 part（同名字段丢弃）并在末尾写入 name=value。
func appendMultipartField(body []byte, contentType, name, value string) ([]byte, string, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, "", fmt.Errorf("parse multipart content-type: %w", err)
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return nil, "", fmt.Errorf("multipart boundary is required")
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("read multipart body: %w", err)
		}
		if strings.TrimSpace(part.FormName()) == name && part.FileName() == "" {
			_ = part.Close()
			continue
		}
		target, err := writer.CreatePart(cloneMultipartHeader(part.Header))
		if err == nil {
			_, err = io.Copy(target, part)
		}
		_ = part.Close()
		if err != nil {
			return nil, "", fmt.Errorf("copy multipart part: %w", err)
		}
	}
	if err := writer.WriteField(name, value); err != nil {
		return nil, "", fmt.Errorf("append multipart field: %w", err)
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("finalize multipart body: %w", err)
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

// midjourneyTaskState 解读回执或查询结果：有图或 completed 即完成；failed 返回失败原因；其余视为仍在进行。
func midjourneyTaskState(body []byte) (done bool, failed bool, message string) {
	if len(gjson.GetBytes(body, "data").Array()) > 0 {
		return true, false, ""
	}
	switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String())) {
	case "completed", "succeeded", "success":
		return true, false, ""
	case "failed", "cancelled", "canceled":
		message = gjson.GetBytes(body, "error.message").String()
		if message == "" {
			message = "midjourney task failed"
		}
		return false, true, message
	}
	return false, false, ""
}

// awaitMidjourneyAsyncTask 把苍元异步回执转换成最终的同步响应；任务创建后的失败一律不 failover，避免重复提交。
func (s *OpenAIGatewayService) awaitMidjourneyAsyncTask(ctx context.Context, c *gin.Context, account *Account, token, proxyURL, endpoint string, resp *http.Response) (*http.Response, error) {
	receipt, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if done, failed, msg := midjourneyTaskState(receipt); done {
		return rebuildMidjourneyResponse(resp, receipt), nil
	} else if failed {
		return nil, s.midjourneyTaskError(c, http.StatusBadGateway, sanitizeUpstreamErrorMessage(msg))
	}
	taskID := strings.TrimSpace(gjson.GetBytes(receipt, "id").String())
	if taskID == "" {
		taskID = strings.TrimSpace(resp.Header.Get("X-Cangyuan-Task-Id"))
	}
	if taskID == "" {
		return nil, s.midjourneyTaskError(c, http.StatusBadGateway, "upstream async receipt has no task id")
	}
	createURL, err := s.openAIImagesTargetURL(account, endpoint)
	if err != nil {
		return nil, err
	}
	pollURL := createURL + "/" + url.PathEscape(taskID)
	deadline := time.Now().Add(midjourneyAsyncPollTimeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(midjourneyAsyncPollInterval):
		}
		req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI), http.MethodGet, pollURL, nil)
		if err != nil {
			return nil, err
		}
		headers, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
		if err != nil {
			return nil, err
		}
		for k, vs := range headers {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		account.ApplyHeaderOverrides(req.Header)
		pollResp, err := s.doOpenAIUpstream(req, proxyURL, account)
		if err != nil {
			continue // 网络抖动：任务仍在上游，继续查
		}
		body, readErr := ReadUpstreamResponseBody(pollResp.Body, s.cfg, c, openAITooLargeError)
		_ = pollResp.Body.Close()
		if readErr != nil || pollResp.StatusCode >= 500 {
			continue
		}
		if pollResp.StatusCode >= 400 {
			return nil, s.midjourneyTaskError(c, http.StatusBadGateway, sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body)))
		}
		if done, failed, msg := midjourneyTaskState(body); done {
			return rebuildMidjourneyResponse(pollResp, body), nil
		} else if failed {
			return nil, s.midjourneyTaskError(c, http.StatusBadGateway, sanitizeUpstreamErrorMessage(msg))
		}
	}
	return nil, s.midjourneyTaskError(c, http.StatusGatewayTimeout, "midjourney task timed out: "+taskID)
}

func rebuildMidjourneyResponse(resp *http.Response, body []byte) *http.Response {
	header := resp.Header.Clone()
	header.Del("Content-Length")
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body))}
}

func (s *OpenAIGatewayService) midjourneyTaskError(c *gin.Context, status int, message string) error {
	err := &OpenAIImagesUpstreamError{StatusCode: status, ErrorType: "upstream_error", Message: message}
	writeOpenAIImagesUpstreamErrorResponse(c, err)
	return err
}
