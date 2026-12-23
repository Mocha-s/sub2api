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
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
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
	candidates := midjourneyTierCandidatesFromFields(operation, gjson.GetBytes(body, "speed").String(), gjson.GetBytes(body, "prompt").String(), hdValue)
	resolution := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "resolution").String()))
	if resolution == "4k" {
		// V9 4K is the only resolution with a distinct request price on the
		// documented third-party line. Keep regular speed/HD aliases as fallbacks.
		candidates = append([]string{"4k"}, candidates...)
	} else if resolution == "2k" && !slices.Contains(candidates, "hd") {
		candidates = append(candidates, "hd")
	}
	return candidates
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

// stripMidjourneyWatermark removes the unsupported OpenAI watermark option
// from Midjourney image requests.
func stripMidjourneyWatermark(body []byte, contentType string) ([]byte, string, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		boundary := strings.TrimSpace(params["boundary"])
		if boundary == "" {
			return nil, "", fmt.Errorf("multipart boundary is required")
		}
		probe := multipart.NewReader(bytes.NewReader(body), boundary)
		found := false
		for {
			part, readErr := probe.NextPart()
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return nil, "", fmt.Errorf("read multipart body: %w", readErr)
			}
			if strings.EqualFold(strings.TrimSpace(part.FormName()), "watermark") && part.FileName() == "" {
				found = true
				_ = part.Close()
				break
			}
			_ = part.Close()
		}
		if !found {
			return body, contentType, nil
		}
		reader := multipart.NewReader(bytes.NewReader(body), boundary)
		var buffer bytes.Buffer
		writer := multipart.NewWriter(&buffer)
		for {
			part, readErr := reader.NextPart()
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return nil, "", fmt.Errorf("read multipart body: %w", readErr)
			}
			if strings.EqualFold(strings.TrimSpace(part.FormName()), "watermark") && part.FileName() == "" {
				_ = part.Close()
				continue
			}
			target, writeErr := writer.CreatePart(cloneMultipartHeader(part.Header))
			if writeErr == nil {
				_, writeErr = io.Copy(target, part)
			}
			_ = part.Close()
			if writeErr != nil {
				return nil, "", fmt.Errorf("copy multipart part: %w", writeErr)
			}
		}
		if err := writer.Close(); err != nil {
			return nil, "", fmt.Errorf("finalize multipart body: %w", err)
		}
		return buffer.Bytes(), writer.FormDataContentType(), nil
	}
	if !gjson.ValidBytes(body) || !gjson.GetBytes(body, "watermark").Exists() {
		return body, contentType, nil
	}
	stripped, err := sjson.DeleteBytes(body, "watermark")
	return stripped, contentType, err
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
	midjourneyAsyncPollTimeout  = 2 * time.Hour // 只防卡死任务永久占住请求，不是计费判定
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

// midjourneyTaskUnresolvedError：任务已在上游创建但没拿到终态，不计费、留待人工对账。
// 刻意不 Unwrap 成 OpenAIImagesUpstreamError：否则 ≥500 会进 API key 健康熔断，把健康账号冷却掉。
type midjourneyTaskUnresolvedError struct {
	TaskID string
	Reason string
}

func (e *midjourneyTaskUnresolvedError) Error() string {
	return "midjourney task unresolved: task_id=" + e.TaskID + ": " + e.Reason
}

// awaitMidjourneyAsyncTask 把苍元异步回执转换成最终的同步响应；任务创建后的失败一律不 failover，避免重复提交。
// 计费只看上游终态（与视频任务结算一致）：completed 走正常计费，failed/cancelled 返回 422 不计费，
// 其余（超出安全上限、非瞬时 4xx 等）返回 midjourneyTaskUnresolvedError 并记录待对账。
func (s *OpenAIGatewayService) awaitMidjourneyAsyncTask(ctx context.Context, c *gin.Context, account *Account, token, proxyURL, endpoint string, useDirectNode bool, resp *http.Response) (*http.Response, error) {
	receipt, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if done, failed, msg := midjourneyTaskState(receipt); done {
		return rebuildMidjourneyResponse(resp, receipt), nil
	} else if failed {
		RecordImageTaskLogUpstreamResponse(c, resp.StatusCode, receipt)
		return nil, s.midjourneyTaskFailed(c, msg)
	}
	taskID := strings.TrimSpace(gjson.GetBytes(receipt, "id").String())
	if taskID == "" {
		taskID = strings.TrimSpace(resp.Header.Get("X-Cangyuan-Task-Id"))
	}
	lastStatus := strings.TrimSpace(gjson.GetBytes(receipt, "status").String())
	pollURL := ""
	unresolved := func(clientStatus int, reason string) error {
		logger.L().Warn("openai.images.midjourney_task_unresolved",
			zap.Int64("account_id", account.ID),
			zap.String("upstream_task_id", taskID),
			zap.String("endpoint", endpoint),
			zap.String("last_status", lastStatus),
			zap.String("reason", reason),
		)
		idText := taskID
		if idText == "" {
			idText = "unknown"
		}
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:     opsUpstreamProxyID(account),
			ProxyName:   opsUpstreamProxyName(account),
			Platform:    account.Platform,
			AccountID:   account.ID,
			AccountName: account.Name,
			UpstreamURL: safeUpstreamURL(pollURL),
			Kind:        "midjourney_task_unresolved",
			Message:     "midjourney task " + idText + " unresolved (last status " + lastStatus + "): " + reason,
		})
		// 返回值不是 OpenAIImagesUpstreamError，handler 会走通用兜底分支；标记已写出，避免再追加 502。
		// 对客户端不暴露上游任务号，只写日志与 ops 事件。
		if writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{StatusCode: clientStatus, ErrorType: "upstream_error", Message: "midjourney task result unavailable; it will be reconciled"}) {
			MarkResponseCommitted(c)
		}
		return &midjourneyTaskUnresolvedError{TaskID: taskID, Reason: reason}
	}
	if taskID == "" {
		return nil, unresolved(http.StatusBadGateway, "upstream async receipt has no task id")
	}
	createdFields := []zap.Field{
		zap.Int64("account_id", account.ID),
		zap.String("upstream_task_id", taskID),
		zap.String("endpoint", endpoint),
	}
	if rid, _ := ctx.Value(ctxkey.ClientRequestID).(string); strings.TrimSpace(rid) != "" {
		createdFields = append(createdFields, zap.String("client_request_id", rid))
	}
	logger.L().Info("openai.images.midjourney_task_created", createdFields...)
	createURL, err := s.openAIImagesTargetURL(account, endpoint)
	if err == nil && useDirectNode {
		createURL, err = cangyuanMJDirectTargetURL(createURL)
		if err == nil {
			createURL, err = s.validateUpstreamBaseURL(createURL)
		}
	}
	if err != nil {
		return nil, unresolved(http.StatusBadGateway, "invalid poll url")
	}
	pollURL = createURL + "/" + url.PathEscape(taskID)
	// upstreamCtx 是 WithoutCancel 的，安全上限必须自己设，否则卡住的任务会一直占着请求。
	pollCtx, cancel := context.WithDeadline(ctx, time.Now().Add(midjourneyAsyncPollTimeout))
	defer cancel()
	for {
		timer := time.NewTimer(midjourneyAsyncPollInterval)
		select {
		case <-pollCtx.Done():
			timer.Stop()
			return nil, unresolved(http.StatusGatewayTimeout, "poll safety cap reached")
		case <-timer.C:
		}
		req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(pollCtx, HTTPUpstreamProfileOpenAI), http.MethodGet, pollURL, nil)
		if err != nil {
			return nil, unresolved(http.StatusBadGateway, "build poll request: "+err.Error())
		}
		headers, err := s.buildOpenAIAuthenticationHeaders(pollCtx, account, token)
		if err != nil {
			return nil, unresolved(http.StatusBadGateway, "build poll auth headers: "+err.Error())
		}
		for k, vs := range headers {
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		if customUA := account.GetOpenAIUserAgent(); customUA != "" {
			req.Header.Set("User-Agent", customUA)
		}
		account.ApplyHeaderOverrides(req.Header)
		pollResp, err := s.doOpenAIUpstream(req, proxyURL, account)
		if err != nil {
			continue // 网络抖动：任务仍在上游，继续查
		}
		body, readErr := ReadUpstreamResponseBody(pollResp.Body, s.cfg, c, nil)
		_ = pollResp.Body.Close()
		if readErr != nil {
			continue
		}
		switch code := pollResp.StatusCode; {
		case code >= 500, code == http.StatusNotFound, code == http.StatusRequestTimeout, code == http.StatusTooManyRequests:
			lastStatus = "http " + strconv.Itoa(code)
			continue // 404 可能是任务尚未可见
		case code >= 400:
			lastStatus = "http " + strconv.Itoa(code)
			RecordImageTaskLogUpstreamResponse(c, code, body)
			return nil, unresolved(http.StatusBadGateway, "poll returned http "+strconv.Itoa(code)+": "+sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body)))
		}
		if status := strings.TrimSpace(gjson.GetBytes(body, "status").String()); status != "" {
			lastStatus = status
		}
		if done, failed, msg := midjourneyTaskState(body); done {
			return rebuildMidjourneyResponse(pollResp, body), nil
		} else if failed {
			RecordImageTaskLogUpstreamResponse(c, pollResp.StatusCode, body)
			return nil, s.midjourneyTaskFailed(c, msg)
		}
	}
}

func rebuildMidjourneyResponse(resp *http.Response, body []byte) *http.Response {
	header := resp.Header.Clone()
	header.Del("Content-Length")
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body))}
}

// midjourneyTaskFailed：上游明确判任务失败多为内容拒绝，用 4xx 免得触发账号健康熔断。
func (s *OpenAIGatewayService) midjourneyTaskFailed(c *gin.Context, message string) error {
	err := &OpenAIImagesUpstreamError{StatusCode: http.StatusUnprocessableEntity, ErrorType: "invalid_request_error", Code: "midjourney_task_failed", Message: sanitizeUpstreamErrorMessage(message)}
	writeOpenAIImagesUpstreamErrorResponse(c, err)
	return err
}
