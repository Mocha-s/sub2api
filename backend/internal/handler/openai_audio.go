package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Audio forwards speech and voice requests and records successful audio usage.
func (h *OpenAIGatewayHandler) Audio(c *gin.Context) {
	apiKey, ok := middleware2.GetAPIKeyFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := requestLogger(c, "handler.openai_gateway.audio", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", apiKey.ID))
	if !h.ensureResponsesDependencies(c, reqLog) {
		return
	}

	body := []byte(nil)
	if c.Request.Method != http.MethodGet {
		var err error
		body, err = pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil || len(body) == 0 || !gjson.ValidBytes(body) {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body must be valid JSON")
			return
		}
	}

	endpoint := NormalizeInboundEndpoint(c.Request.URL.Path)
	model := strings.TrimSpace(c.Query("model"))
	if model == "" && len(body) > 0 {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	if c.Request.Method == http.MethodPost && model == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	if !audioModelBillingSupported(model) {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model seed-tts-3.0 is unavailable until its billing usage contract is documented")
		return
	}
	if model != "" {
		ensureCompositeTargetPlatform(c, apiKey, model)
		if !compositeTargetPlatformAllowed(c, apiKey, model, service.PlatformOpenAI) {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Model is not supported by this OpenAI-compatible endpoint for composite groups")
			return
		}
	}
	var requestAudioUsage *service.AudioUsage
	audioChannelPricingModel := model
	var channelMapping service.ChannelMappingResult
	if endpoint == EndpointAudioSpeech && c.Request.Method == http.MethodPost {
		if decision := h.checkSecurityAudit(c, reqLog, apiKey, subject, service.ContentModerationProtocolOpenAIResponses, model, body); decision != nil && !decision.AllowNextStage {
			h.openAISecurityAuditError(c, decision)
			return
		}
		if h.audioTaskBilling == nil || h.audioTaskBilling.CheckRecoveryAvailability(c.Request.Context()) != nil {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Audio task recovery storage is unavailable")
			return
		}
	}

	var task *service.AudioTaskBilling
	var account *service.Account
	var selection *service.AccountSelectionResult
	if endpoint == EndpointAudioTasks && c.Request.Method == http.MethodGet {
		if h.audioTaskBilling == nil {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Audio task billing is unavailable")
			return
		}
		var err error
		task, err = h.audioTaskBilling.GetForAPIKey(c.Request.Context(), c.Param("task_id"), apiKey.ID)
		if err != nil {
			status, code, message := audioTaskLookupFailureResponse(err)
			if status == http.StatusServiceUnavailable {
				c.Header("Retry-After", "3")
			}
			h.errorResponse(c, status, code, message)
			return
		}
		if task == nil || apiKey.GroupID == nil || task.GroupID != *apiKey.GroupID || task.UserID != subject.UserID || apiKey.User == nil || apiKey.User.ID != task.UserID {
			h.errorResponse(c, http.StatusNotFound, "invalid_request_error", "Audio task was not found for this API key")
			return
		}
		account, err = h.gatewayService.GetAudioTaskAccount(c.Request.Context(), task.AccountID)
		if err != nil || account == nil || account.Platform != service.PlatformOpenAI {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "The account for this audio task is unavailable")
			return
		}
		model = task.Model
	} else {
		channelMapping, _ = h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), apiKey.GroupID, model)
		forwardBody := body
		if channelMapping.Mapped && len(body) > 0 {
			forwardBody = h.gatewayService.ReplaceModelInBody(body, channelMapping.MappedModel)
		}
		setOpsRequestContext(c, model, false)
		setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
		var err error
		selection, _, err = h.gatewayService.SelectAccountWithSchedulerForCapability(c.Request.Context(), apiKey.GroupID, "", "", model, map[int64]struct{}{}, service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilitySpeech, false, false, true)
		if err != nil || selection == nil || selection.Account == nil {
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "No available compatible audio accounts")
			return
		}
		account = selection.Account
		body = forwardBody
	}
	if endpoint == EndpointAudioSpeech && c.Request.Method == http.MethodPost {
		audioChannelPricingModel = service.AudioChannelPricingModel(model, channelMapping)
		channelPricing := h.gatewayService.GetChannelModelPricing(c.Request.Context(), apiKey.GroupID, audioChannelPricingModel)
		var usageErr error
		requestAudioUsage, usageErr = service.AudioUsageFromRequestWithChannelPricing(audioChannelPricingModel, body, apiKey.Group, channelPricing)
		if usageErr != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Audio model requires documented usage and an explicit USD group or channel price")
			return
		}
	}

	subscription, _ := middleware2.GetSubscriptionFromContext(c)
	if task == nil {
		if err := h.billingCacheService.CheckBillingEligibility(c.Request.Context(), apiKey.User, apiKey, apiKey.Group, subscription, service.QuotaPlatform(c.Request.Context(), apiKey)); err != nil {
			status, code, message, retryAfter := billingErrorDetails(err)
			if retryAfter > 0 {
				c.Header("Retry-After", strconv.Itoa(retryAfter))
			}
			h.errorResponse(c, status, code, message)
			return
		}
	}
	userRelease, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, new(bool), reqLog)
	if !acquired {
		return
	}
	defer userRelease()
	if selection != nil {
		accountRelease, slotResult := h.acquireResponsesAccountSlot(c, apiKey.GroupID, "", selection, false, new(bool), reqLog)
		if slotResult != openAISlotAcquireOK {
			return
		}
		defer accountRelease()
	} else {
		accountRelease, acquireErr := h.concurrencyHelper.AcquireAccountSlotWithWait(c, account.ID, account.Concurrency, false, new(bool))
		if acquireErr != nil {
			status, errType, message, retryAfter := concurrencyErrorResponse(acquireErr, "account")
			if retryAfter != "" {
				c.Header("Retry-After", retryAfter)
			}
			h.errorResponse(c, status, errType, message)
			return
		}
		defer accountRelease()
	}

	result, forwardErr := h.gatewayService.ForwardAudio(c.Request.Context(), c, account, endpointWithTask(endpoint, c.Param("task_id")), body)
	if forwardErr != nil {
		if c.Writer.Written() {
			return
		}
		if result != nil {
			writeAudioForwardResult(c, result)
			return
		}
		var failoverErr *service.UpstreamFailoverError
		if errors.As(forwardErr, &failoverErr) {
			h.handleFailoverExhausted(c, failoverErr, false)
			return
		}
		h.errorResponse(c, http.StatusBadGateway, "upstream_error", "Upstream audio request failed")
		return
	}
	if result == nil {
		return
	}
	if task != nil {
		if err := writeSettledAudioTaskResult(c, result, func() error {
			return h.settleAudioTask(c, apiKey, account, subscription, task, result)
		}); err != nil {
			reqLog.Error("audio_usage.settlement_retry", zap.Error(err))
		}
		return
	}
	if endpoint != EndpointAudioSpeech {
		writeAudioForwardResult(c, result)
		return
	}

	usage := requestAudioUsage
	taskID, status := result.AudioTaskID, strings.ToLower(strings.TrimSpace(result.AudioTaskStatus))
	if taskID != "" && !isAudioTaskSuccess(status) && !isAudioTaskFailure(status) {
		if h.audioTaskBilling == nil || apiKey.GroupID == nil {
			return
		}
		billingType := int8(service.BillingTypeBalance)
		subscriptionID := int64(0)
		if subscription != nil && apiKey.Group != nil && apiKey.Group.IsSubscriptionType() {
			billingType = service.BillingTypeSubscription
			subscriptionID = subscription.ID
		}
		taskBilling := service.AudioTaskBilling{
			TaskID: taskID, APIKeyID: apiKey.ID, UserID: subject.UserID, GroupID: *apiKey.GroupID, AccountID: account.ID,
			Model: model, Mode: usage.Mode, Tier: service.AudioBillingTier(model, body),
			Units: usage.DurationOrUnits, UnitPriceUSD: *usage.UnitPriceUSD, SubscriptionID: subscriptionID,
			BillingType: billingType, QuotaPlatform: service.QuotaPlatform(c.Request.Context(), apiKey), PricingAt: time.Now(),
			RequestPayloadHash: service.HashUsageRequestPayload(body),
		}
		if err := createAudioTaskBillingWithRetry(c.Request.Context(), h.audioTaskBilling, taskBilling); err != nil {
			reqLog.Error("audio_task_billing.persist_failed", zap.String("task_id", taskID), zap.Error(err))
			writeAudioTaskRegistrationUnavailable(c)
			return
		}
		writeAudioForwardResult(c, result)
		return
	}
	if gjson.GetBytes(result.AudioResponseBody, "error").Exists() || (status != "" && !isAudioTaskSuccess(status)) {
		writeAudioForwardResult(c, result)
		return
	}
	if strings.HasPrefix(result.AudioContentType, "application/json") && status == "" {
		writeAudioForwardResult(c, result)
		return
	}
	if usage.Mode == "seed_audio_text" || usage.Mode == "seed_audio_video" {
		if result.AudioBillingSeconds <= 0 {
			writeAudioBillingUsageUnavailable(c, result)
			return
		}
		usage.DurationOrUnits = result.AudioBillingSeconds
	}
	if usage.DurationOrUnits > 0 {
		if err := h.recordAudioUsage(c.Request.Context(), c, apiKey, account, subscription, model, endpoint, body, result, usage, taskID, nil); err != nil {
			reqLog.Error("audio_usage.record_failed", zap.Error(err))
			h.errorResponse(c, http.StatusServiceUnavailable, "api_error", "Audio was generated but billing could not be recorded; retry the request")
			return
		}
	}
	writeAudioForwardResult(c, result)
}

func createAudioTaskBillingWithRetry(ctx context.Context, billing *service.AudioTaskBillingService, task service.AudioTaskBilling) error {
	persistCtx, cancel := audioBillingPersistenceContextFromContext(ctx)
	defer cancel()
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		if err = billing.Create(persistCtx, task); err == nil {
			return nil
		}
	}
	return err
}

func audioBillingPersistenceContext(c *gin.Context) (context.Context, context.CancelFunc) {
	if c != nil && c.Request != nil {
		return audioBillingPersistenceContextFromContext(c.Request.Context())
	}
	return audioBillingPersistenceContextFromContext(nil)
}

func audioBillingPersistenceContextFromContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, 5*time.Second)
}

func audioTaskLookupFailureResponse(err error) (int, string, string) {
	if errors.Is(err, service.ErrAudioTaskBillingNotFound) {
		return http.StatusNotFound, "invalid_request_error", "Audio task was not found for this API key"
	}
	return http.StatusServiceUnavailable, "api_error", "Audio task billing storage is temporarily unavailable"
}

func audioModelBillingSupported(model string) bool {
	return !strings.EqualFold(strings.TrimSpace(model), "seed-tts-3.0")
}

func isAudioTaskSuccess(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "success", "succeeded":
		return true
	default:
		return false
	}
}

func isAudioTaskFailure(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failed", "failure", "error", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func writeAudioForwardResult(c *gin.Context, result *service.OpenAIForwardResult) {
	for key, values := range result.ResponseHeaders {
		if strings.EqualFold(key, "Content-Type") || strings.EqualFold(key, "Content-Length") || strings.EqualFold(key, "Transfer-Encoding") {
			continue
		}
		for _, value := range values {
			c.Writer.Header().Add(key, value)
		}
	}
	contentType := result.AudioContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	status := result.AudioStatusCode
	if status == 0 {
		status = http.StatusOK
	}
	c.Data(status, contentType, result.AudioResponseBody)
}

func writeAudioBillingRetryResult(c *gin.Context, result *service.OpenAIForwardResult) {
	c.Header("Retry-After", "3")
	c.Header("X-Sub2API-Audio-Billing-Retry", "true")
	retryResult := *result
	retryResult.AudioStatusCode = http.StatusServiceUnavailable
	writeAudioForwardResult(c, &retryResult)
}

func writeSettledAudioTaskResult(c *gin.Context, result *service.OpenAIForwardResult, settle func() error) error {
	if err := settle(); err != nil {
		writeAudioBillingRetryResult(c, result)
		return err
	}
	writeAudioForwardResult(c, result)
	return nil
}

func writeAudioBillingUsageUnavailable(c *gin.Context, result *service.OpenAIForwardResult) {
	c.Header("X-Sub2API-Audio-Billing-Error", "missing-reliable-usage")
	retryResult := *result
	retryResult.AudioStatusCode = http.StatusBadGateway
	writeAudioForwardResult(c, &retryResult)
}

func writeAudioTaskRegistrationUnavailable(c *gin.Context) {
	c.Header("Retry-After", "3")
	c.Header("X-Sub2API-Audio-Billing-Recovery", "do-not-recreate")
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{
		"type": "api_error", "message": "Audio task registration failed. Do not recreate this task. Contact support for recovery.",
	}})
}

func endpointWithTask(endpoint, taskID string) string {
	if endpoint == EndpointAudioTasks {
		return endpoint + "/" + taskID
	}
	return endpoint
}

func (h *OpenAIGatewayHandler) settleAudioTask(c *gin.Context, apiKey *service.APIKey, account *service.Account, subscription *service.UserSubscription, task *service.AudioTaskBilling, result *service.OpenAIForwardResult) error {
	if task.Settled {
		return nil
	}
	if !isAudioTaskSuccess(result.AudioTaskStatus) {
		return nil
	}
	units := task.Units
	if strings.HasPrefix(task.Mode, "seed_audio_") {
		units = result.AudioBillingSeconds
		if units <= 0 {
			return errors.New("completed Seed Audio task has no reliable billing_seconds")
		}
	}
	if units <= 0 || task.UnitPriceUSD < 0 {
		return errors.New("invalid audio task billing metadata")
	}
	price := task.UnitPriceUSD
	usage := &service.AudioUsage{Mode: task.Mode, DurationOrUnits: units, UnitPriceUSD: &price}
	if task.SubscriptionID > 0 {
		subscription = &service.UserSubscription{ID: task.SubscriptionID, UserID: task.UserID, GroupID: task.GroupID}
	} else {
		subscription = nil
	}
	persistCtx, cancel := audioBillingPersistenceContext(c)
	defer cancel()
	if err := h.recordAudioUsage(persistCtx, c, apiKey, account, subscription, task.Model, EndpointAudioTasks, nil, result, usage, task.TaskID, task); err != nil {
		return fmt.Errorf("record audio task usage: %w", err)
	}
	if err := h.audioTaskBilling.MarkSettled(persistCtx, task.TaskID, apiKey.ID); err != nil {
		return fmt.Errorf("mark audio task settled: %w", err)
	}
	return nil
}

func (h *OpenAIGatewayHandler) recordAudioUsage(ctx context.Context, c *gin.Context, apiKey *service.APIKey, account *service.Account, subscription *service.UserSubscription, model, endpoint string, body []byte, forward *service.OpenAIForwardResult, usage *service.AudioUsage, taskID string, task *service.AudioTaskBilling) error {
	if h == nil || h.gatewayService == nil || apiKey == nil || apiKey.User == nil || apiKey.GroupID == nil || usage == nil {
		return errors.New("audio usage context is incomplete")
	}
	requestID := strings.TrimSpace(taskID)
	if requestID == "" {
		requestID = strings.TrimSpace(forward.RequestID)
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}
	forward.RequestID = service.StableAudioTaskBillingRequestID(requestID)
	forward.Model = model
	forward.AudioUsage = usage
	input := &service.OpenAIRecordUsageInput{
		Result: forward, APIKey: apiKey, User: apiKey.User, Account: account, Subscription: subscription,
		InboundEndpoint: GetInboundEndpoint(c), UpstreamEndpoint: endpoint,
		UserAgent: c.GetHeader("User-Agent"), IPAddress: ip.GetClientIP(c),
		RequestPayloadHash: audioRequestPayloadHash(body, task), APIKeyService: h.apiKeyService,
		QuotaPlatform: service.QuotaPlatform(ctx, apiKey), SessionID: service.ExtractClientSessionID(c),
		ChannelUsageFields: clientRequestedUsageFields(c, service.ChannelMappingResult{}, model, forward.UpstreamModel),
	}
	if task != nil {
		input.PricingAt = task.PricingAt
		input.QuotaPlatform = task.QuotaPlatform
		billingType := task.BillingType
		input.BillingTypeOverride = &billingType
	}
	return h.gatewayService.RecordUsage(ctx, input)
}

func audioRequestPayloadHash(body []byte, task *service.AudioTaskBilling) string {
	if task != nil && strings.TrimSpace(task.RequestPayloadHash) != "" {
		return task.RequestPayloadHash
	}
	return service.HashUsageRequestPayload(body)
}
