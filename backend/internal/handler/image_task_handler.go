package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type AsyncImageHandler struct {
	tasks   *service.ImageTaskService
	openAI  *OpenAIGatewayHandler
	execute func(platform string, c *gin.Context)
}

const asyncImageBillingFinalizerKey = "image_task_billing_finalizer"

// Upstream generation determines billing, while this holds the reservation
// until result offload has finished.
type asyncImageBillingFinalizer struct {
	once    sync.Once
	parent  context.Context
	record  service.UsageRecordTask
	release func()
}

func (f *asyncImageBillingFinalizer) finish(ctx context.Context, persist bool) {
	if f == nil {
		return
	}
	f.once.Do(func() {
		defer func() {
			if f.release != nil {
				f.release()
			}
		}()
		if !persist || f.record == nil {
			return
		}
		if ctx == nil {
			ctx = context.Background()
		}
		billingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.L().Error("image_task.usage_record_panicked", zap.Any("panic", recovered))
			}
		}()
		parent := f.parent
		if parent == nil {
			parent = context.Background()
		}
		wrapped, _ := wrapUsageRecordTaskContext(parent, f.record)
		wrapped(billingCtx)
	})
}

func NewAsyncImageHandler(tasks *service.ImageTaskService, openAI *OpenAIGatewayHandler) *AsyncImageHandler {
	h := &AsyncImageHandler{tasks: tasks, openAI: openAI}
	h.execute = h.executeWithGateway
	return h
}

// enabled reports whether the async image task feature is available. Object
// storage is the enablement gate: without it the endpoints are fully disabled
// so that large base64 results never land in Redis.
func (h *AsyncImageHandler) enabled() bool {
	return h != nil && h.tasks != nil && h.tasks.Enabled()
}

// pollable reports whether task lookups can be served. It is deliberately weaker
// than enabled(): results already written to Redis stay readable after the
// feature is switched off, so an in-flight task is never stranded.
func (h *AsyncImageHandler) pollable() bool {
	return h != nil && h.tasks != nil && h.tasks.Pollable()
}

// Submit accepts the same payload as the synchronous Images endpoint and
// returns before the upstream image generation begins.
func (h *AsyncImageHandler) Submit(c *gin.Context) {
	if !h.enabled() {
		imageTaskJSONError(c, http.StatusNotFound, "not_found_error", "async image tasks are not enabled")
		return
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.UserID <= 0 || apiKey.ID <= 0 {
		imageTaskError(c, service.ErrImageTaskForbidden)
		return
	}
	defer h.openAI.rejectedAsyncImageTaskLog(c)()
	// composite 分组按解析后的目标平台判定，与同步 images 端点一致；
	// 未解析时回退到分组平台本身。
	platform := effectiveAPIKeyPlatform(c, apiKey)
	if platform != service.PlatformOpenAI && platform != service.PlatformGrok && platform != service.PlatformGemini {
		imageTaskJSONError(c, http.StatusNotFound, "not_found_error", "Images API is not supported for this platform")
		return
	}
	if !service.GroupAllowsImageGeneration(apiKey.Group) {
		imageTaskJSONError(c, http.StatusForbidden, "permission_error", service.ImageGenerationPermissionMessage())
		return
	}
	if h == nil || h.tasks == nil || h.execute == nil {
		imageTaskError(c, service.ErrImageTaskUnavailable)
		return
	}

	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if maxErr, ok := extractMaxBytesError(err); ok {
			imageTaskJSONError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", buildBodyTooLargeMessage(maxErr.Limit))
			return
		}
		imageTaskJSONError(c, http.StatusBadRequest, "invalid_request_error", "Failed to read request body")
		return
	}
	if len(body) == 0 {
		imageTaskJSONError(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}
	if platform == service.PlatformGemini {
		if !service.IsUnifiedGeminiImageModel(requestmodel.FromBody(c.GetHeader("Content-Type"), body)) {
			imageTaskJSONError(c, http.StatusNotFound, "not_found_error", "Images API is not supported for this Gemini model")
			return
		}
		c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformGemini))
	}
	if h.openAI != nil {
		info := service.ParseGrokMediaRequest(c.GetHeader("Content-Type"), body)
		h.openAI.imageTaskLogMetadata(c, info.Model, info.Prompt, info.N, body)
	}
	if asyncImageRequestStreams(c.GetHeader("Content-Type"), body) {
		imageTaskJSONError(c, http.StatusBadRequest, "invalid_request_error", "streaming image requests cannot be submitted as asynchronous tasks")
		return
	}
	if err := h.validateRequest(c, platform, body); err != nil {
		imageTaskJSONError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if !h.checkSecurityAuditBeforeSubmit(c, apiKey, platform, body) {
		return
	}

	taskCtx, recorder, cancel := newAsyncImageContext(c, body, h.tasks.ExecutionTimeout())
	pricingAt := service.OpenAIPricingAtFromContext(c.Request.Context())
	if pricingAt.IsZero() {
		pricingAt = time.Now().UTC()
	}
	owner := service.ImageTaskOwner{TeamID: apiKey.TeamID, UserID: apiKey.UserID, APIKeyID: apiKey.ID, PricingAt: pricingAt}
	if apiKey.GroupID != nil {
		owner.GroupID = *apiKey.GroupID
	}
	if sourceGroup, ok := service.CompositeBillingGroupFromContext(c.Request.Context()); ok {
		owner.SourceGroupID = sourceGroup.ID
	}
	if offer := service.ExclusiveMediaFromContext(c.Request.Context()); offer != nil {
		owner.GroupID, owner.SourceGroupID = offer.SalesGroup.ID, offer.SourceGroup.ID
	}
	task, err := h.tasks.Create(c.Request.Context(), owner)
	if err != nil {
		cancel()
		imageTaskError(c, err)
		return
	}
	taskCtx.Set(asyncImageExecutionKey, true)
	if h.openAI != nil && h.openAI.imageLogs != nil {
		info := service.ParseGrokMediaRequest(c.GetHeader("Content-Type"), body)
		requestBody, requestTruncated := service.SanitizeImageTaskLogRequestBody(body)
		entry := &service.ImageTaskLogEntry{TaskID: task.ID, TeamID: apiKey.TeamID, UserID: apiKey.UserID, APIKeyID: apiKey.ID,
			RequestMode: "async", Platform: platform, Model: info.Model, Prompt: info.Prompt, ItemCount: info.N,
			RequestBody: requestBody, RequestBodyTruncated: requestTruncated,
			RequestID:  service.ResolveUsageBillingRequestID(taskCtx.Request.Context(), ""),
			DeadlineAt: time.Now().Add(h.tasks.ExecutionTimeout())}
		h.openAI.imageLogs.Start(c.Request.Context(), entry)
		taskCtx.Set(imageTaskLogEntryKey, entry)
	}

	pollURL := imageTaskPollURL(c.Request.URL.Path, task.ID)
	c.Header("Cache-Control", "no-store")
	c.Header("Location", pollURL)
	c.Header("Retry-After", "3")
	c.JSON(http.StatusAccepted, gin.H{
		"id":         task.ID,
		"task_id":    task.TaskID,
		"object":     task.Object,
		"status":     task.Status,
		"created_at": task.CreatedAt,
		"expires_at": task.ExpiresAt,
		"poll_url":   pollURL,
	})

	go h.run(task.ID, platform, taskCtx, recorder, cancel)
}

func (h *AsyncImageHandler) checkSecurityAuditBeforeSubmit(c *gin.Context, apiKey *service.APIKey, platform string, body []byte) bool {
	if h == nil || h.openAI == nil {
		return true
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		imageTaskJSONError(c, http.StatusInternalServerError, "api_error", "User context not found")
		return false
	}
	model := ""
	moderationBody := body
	if platform == service.PlatformGrok {
		parsed := service.ParseGrokMediaRequest(c.GetHeader("Content-Type"), body)
		model, moderationBody = parsed.Model, parsed.ModerationBody()
	} else if h.openAI.gatewayService != nil {
		parsed, err := h.openAI.gatewayService.ParseOpenAIImagesRequest(c, body)
		if err != nil {
			imageTaskJSONError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return false
		}
		model, moderationBody = parsed.Model, parsed.ModerationBody()
	}
	if len(moderationBody) == 0 {
		c.Set(securityAuditCompletedContextKey, true)
		return true
	}
	reqLog := requestLogger(c, "handler.async_image.security_audit",
		zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID), zap.String("model", model))
	decision := h.openAI.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIImages, model, moderationBody)
	if decision != nil && !decision.AllowNextStage {
		h.openAI.openAISecurityAuditError(c, decision)
		return false
	}
	return true
}

func (h *AsyncImageHandler) Get(c *gin.Context) {
	// Polling deliberately does not require the feature to be enabled, only that
	// the task store is reachable. Turning the switch off in the admin UI must not
	// strand tasks that were already accepted — their results are still in Redis
	// and their submitters are still polling.
	if !h.pollable() {
		imageTaskJSONError(c, http.StatusNotFound, "not_found_error", "async image tasks are not enabled")
		return
	}
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.UserID <= 0 || apiKey.ID <= 0 {
		imageTaskError(c, service.ErrImageTaskForbidden)
		return
	}
	task, err := h.tasks.Get(c.Request.Context(), service.ImageTaskOwner{TeamID: apiKey.TeamID, UserID: apiKey.UserID, APIKeyID: apiKey.ID}, c.Param("task_id"))
	if err != nil {
		imageTaskError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if task.Status == service.ImageTaskStatusProcessing {
		c.Header("Retry-After", "3")
	}
	// Keep the original result envelope and expose completed images at the
	// top level for clients polling the Images API.
	var response struct {
		*service.ImageTask
		Data json.RawMessage `json:"data,omitempty"`
	}
	response.ImageTask = task
	if task.Status == service.ImageTaskStatusCompleted {
		var result struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(task.Result, &result) == nil {
			response.Data = result.Data
		}
	}
	c.JSON(http.StatusOK, response)
}

func (h *AsyncImageHandler) validateRequest(c *gin.Context, platform string, body []byte) error {
	if h.openAI == nil || h.openAI.gatewayService == nil {
		return nil
	}
	if platform == service.PlatformGrok {
		parsed := service.ParseGrokMediaRequest(c.GetHeader("Content-Type"), body)
		if strings.TrimSpace(parsed.Model) == "" {
			return errors.New("model is required")
		}
		return nil
	}
	parsed, err := h.openAI.gatewayService.ParseOpenAIImagesRequest(c, body)
	if err != nil {
		return err
	}
	if parsed.Stream {
		return errors.New("streaming image requests cannot be submitted as asynchronous tasks")
	}
	return nil
}

func (h *AsyncImageHandler) executeWithGateway(platform string, c *gin.Context) {
	if h.openAI == nil {
		imageTaskJSONError(c, http.StatusServiceUnavailable, "api_error", "image gateway is unavailable")
		return
	}
	if platform == service.PlatformGrok {
		h.openAI.GrokImages(c)
		return
	}
	h.openAI.Images(c)
}

func (h *AsyncImageHandler) run(taskID, platform string, taskCtx *gin.Context, recorder *httptest.ResponseRecorder, cancel context.CancelFunc) {
	defer cancel()
	defer func() {
		if value, ok := taskCtx.Get(asyncImageBillingFinalizerKey); ok {
			if finalizer, ok := value.(*asyncImageBillingFinalizer); ok {
				finalizer.finish(context.Background(), false)
			}
		}
	}()
	logFailed := false
	capture := service.NewImageTaskLogCapture()
	defer capture.ReleaseNativeResults()
	service.SetImageTaskLogCapture(taskCtx, capture)
	defer func() {
		if h.openAI == nil || h.openAI.imageLogs == nil {
			return
		}
		if raw, ok := taskCtx.Get(imageTaskLogEntryKey); ok {
			entry := raw.(*service.ImageTaskLogEntry)
			// 异步结果转存失败仍可从任务日志取回上游已经生成的原图。
			if _, ok := capture.NativeResultCount(); ok {
				return
			}
			body := recorder.Body.Bytes()
			failed := logFailed || !json.Valid(body)
			status := recorder.Code
			// Preserve existing async task failures (including mandatory object-storage offload failure).
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			task, err := h.tasks.Get(ctx, service.ImageTaskOwner{TeamID: entry.TeamID, UserID: entry.UserID, APIKeyID: entry.APIKeyID}, taskID)
			cancel()
			if err == nil && task.Status == service.ImageTaskStatusFailed {
				status = task.HTTPStatus
				failed = true
				body, _ = json.Marshal(map[string]json.RawMessage{"error": task.Error})
			}
			if len(body) > service.ImageTaskLogMaxResultBytes {
				body = nil
			}
			capture.ApplyDiagnostics(entry)
			h.openAI.imageLogs.Finish(taskCtx.Request.Context(), entry, status, body, failed)
		}
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			logFailed = true
			logger.L().Error("image_task.execution_panicked", zap.String("task_id", taskID), zap.Any("panic", recovered))
			h.failTask(taskID, http.StatusInternalServerError, imageTaskErrorPayload("api_error", "image generation task panicked"))
		}
	}()

	taskCtx.Request = taskCtx.Request.WithContext(h.tasks.WithPricingContext(taskCtx.Request.Context(), taskID))
	h.execute(platform, taskCtx)
	body := bytes.TrimSpace(recorder.Body.Bytes())
	if err := taskCtx.Request.Context().Err(); err != nil && len(body) == 0 {
		h.failTask(taskID, http.StatusGatewayTimeout, imageTaskErrorPayload("timeout_error", "image generation task timed out"))
		return
	}
	statusCode := recorder.Code
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	if statusCode >= http.StatusOK && statusCode < http.StatusMultipleChoices {
		if len(body) == 0 || !json.Valid(body) {
			h.failTask(taskID, http.StatusBadGateway, imageTaskErrorPayload("api_error", "upstream returned an invalid image response"))
			return
		}
		completeErr := h.tasks.CompleteWithCapture(context.Background(), taskID, statusCode, json.RawMessage(body), capture)
		if value, ok := taskCtx.Get(asyncImageBillingFinalizerKey); ok {
			if finalizer, ok := value.(*asyncImageBillingFinalizer); ok {
				finalizer.finish(context.Background(), true)
			}
		}
		if completeErr != nil {
			logger.L().Error("image_task.complete_store_failed", zap.String("task_id", taskID), zap.Error(completeErr))
			return
		}
		if raw, ok := taskCtx.Get(imageTaskLogEntryKey); ok {
			h.openAI.imageLogs.FinishNativeCapture(*raw.(*service.ImageTaskLogEntry), capture)
		}
		return
	}
	h.failTask(taskID, statusCode, extractImageTaskError(body))
}

func (h *AsyncImageHandler) failTask(taskID string, statusCode int, taskErr json.RawMessage) {
	if err := h.tasks.Fail(context.Background(), taskID, statusCode, taskErr); err != nil {
		logger.L().Error("image_task.failure_store_failed", zap.String("task_id", taskID), zap.Error(err))
	}
}

func newAsyncImageContext(c *gin.Context, body []byte, timeoutDuration time.Duration) (*gin.Context, *httptest.ResponseRecorder, context.CancelFunc) {
	base := context.WithoutCancel(c.Request.Context())
	executionCtx, cancel := context.WithTimeout(base, timeoutDuration)
	request := c.Request.Clone(executionCtx)
	request.Body = io.NopCloser(bytes.NewReader(body))
	request.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	request.ContentLength = int64(len(body))
	request.URL.Path = strings.TrimSuffix(request.URL.Path, "/async")

	taskCtx := c.Copy()
	recorder := httptest.NewRecorder()
	recorderCtx, _ := gin.CreateTestContext(recorder)
	taskCtx.Writer = recorderCtx.Writer
	taskCtx.Request = request
	return taskCtx, recorder, cancel
}

func asyncImageRequestStreams(contentType string, body []byte) bool {
	if isMultipartImagesContentType(contentType) {
		return false
	}
	var envelope struct {
		Stream bool `json:"stream"`
	}
	return json.Unmarshal(body, &envelope) == nil && envelope.Stream
}

func imageTaskPollURL(submitPath, taskID string) string {
	if strings.HasPrefix(submitPath, "/v1/") {
		return "/v1/images/tasks/" + taskID
	}
	return "/images/tasks/" + taskID
}

func extractImageTaskError(body []byte) json.RawMessage {
	if json.Valid(body) {
		var envelope struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(body, &envelope) == nil && len(envelope.Error) > 0 && json.Valid(envelope.Error) {
			return envelope.Error
		}
		return json.RawMessage(body)
	}
	return imageTaskErrorPayload("api_error", "image generation failed")
}

func imageTaskErrorPayload(errorType, message string) json.RawMessage {
	data, _ := json.Marshal(gin.H{"type": errorType, "message": message})
	return data
}

func imageTaskError(c *gin.Context, err error) {
	status := infraerrors.Code(err)
	code := infraerrors.Reason(err)
	message := infraerrors.Message(err)
	if status <= 0 {
		status = http.StatusInternalServerError
	}
	if strings.TrimSpace(code) == "" {
		code = "IMAGE_TASK_ERROR"
	}
	imageTaskJSONError(c, status, code, message)
}

func imageTaskJSONError(c *gin.Context, status int, code, message string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"error": gin.H{"type": code, "code": code, "message": message}})
}
