package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/tidwall/gjson"
)

var (
	// ErrVideoTaskNotFound marks a missing video task.
	ErrVideoTaskNotFound = infraerrors.NotFound("VIDEO_TASK_NOT_FOUND", "video task not found")
	// ErrVideoGenerationPermissionDenied marks a group-level video generation denial.
	ErrVideoGenerationPermissionDenied = infraerrors.Forbidden("VIDEO_GENERATION_PERMISSION_DENIED", VideoGenerationPermissionMessage)
	// ErrVideoTaskIdempotencyConflict marks reuse of an idempotency key with a different request body.
	ErrVideoTaskIdempotencyConflict = infraerrors.Conflict("VIDEO_TASK_IDEMPOTENCY_CONFLICT", "idempotency key reused with different request body")
	// ErrVideoTaskNotCompleted marks content requests before a task is complete.
	ErrVideoTaskNotCompleted = infraerrors.Conflict("VIDEO_TASK_NOT_COMPLETED", "video task content is not available")
	// ErrVideoTaskAccountUnavailable marks missing account/provider configuration for video tasks.
	ErrVideoTaskAccountUnavailable = infraerrors.ServiceUnavailable("VIDEO_TASK_ACCOUNT_UNAVAILABLE", "video task account unavailable")
	ErrVideoTaskProviderProtocol   = infraerrors.New(http.StatusBadGateway, "VIDEO_TASK_PROVIDER_PROTOCOL_ERROR", "video provider returned an invalid accepted task")
)

const (
	videoTaskAttachReconciliationErrorCode    = "ATTACH_UPSTREAM_FAILED"
	videoTaskAttachReconciliationErrorMessage = "upstream task was created but could not be attached to the local task"
	videoTaskPersistenceTimeout               = 5 * time.Second
)

type videoTaskAccountLookup interface {
	GetByID(ctx context.Context, id int64) (*Account, error)
}

type videoTaskAccountSelector interface {
	SelectVideoTaskAccount(ctx context.Context, groupID *int64, sessionHash string, model string) (*AccountSelectionResult, error)
}

type videoTaskAccountSelectorWithExcludedIDs interface {
	SelectVideoTaskAccountWithExcludedIDs(ctx context.Context, groupID *int64, sessionHash string, model string, excludedIDs map[int64]struct{}) (*AccountSelectionResult, error)
}

type videoTaskSubmissionUsageRecorder interface {
	RecordVideoTaskSubmission(ctx context.Context, params VideoTaskCreateParams, account *Account, task *VideoTask, result *VideoProviderCreateResult, upstreamModel string)
}

type VideoTaskService struct {
	repo            VideoTaskRepository
	accountLookup   videoTaskAccountLookup
	selector        videoTaskAccountSelector
	pricingResolver videoTaskPricingResolver
	provider        VideoTaskProvider
	usageRecorder   videoTaskSubmissionUsageRecorder
	settlement      videoTaskSettlementOrchestrator
	// openReferenceVideo 下载参考视频以读取时长；为 nil 时只能读取 data URI。
	openReferenceVideo videoReferenceOpener
	topazSourceStore   TopazSourceStore
}

func NewVideoTaskService(repo VideoTaskRepository, accountRepo AccountRepository, openai *OpenAIGatewayService, settlement *VideoTaskSettlementService, storage *ImageStorageSettingService) *VideoTaskService {
	return &VideoTaskService{
		repo:               repo,
		accountLookup:      accountRepo,
		selector:           openai,
		pricingResolver:    openai,
		provider:           NewAccountVideoTaskProvider(openai, storage.Resolver()),
		usageRecorder:      openai,
		settlement:         settlement,
		openReferenceVideo: openai.openVideoReferenceURL,
	}
}

type VideoTaskCreateParams struct {
	APIKey         *APIKey
	User           *User
	Subscription   *UserSubscription
	Body           []byte
	ContentType    string
	UserAgent      string
	IPAddress      string
	IdempotencyKey string
	Endpoint       string
}

type VideoTaskCreateResult struct {
	Task         *VideoTask
	ResponseBody []byte
	Header       http.Header
}

type VideoTaskFetchParams struct {
	UserID       int64
	PublicTaskID string
}

type VideoTaskFetchResult struct {
	Task         *VideoTask
	ResponseBody []byte
}

type VideoTaskContentParams struct {
	UserID       int64
	PublicTaskID string
	Header       http.Header
	Method       string
}

func (s *OpenAIGatewayService) SelectVideoTaskAccount(ctx context.Context, groupID *int64, sessionHash string, requestedModel string) (*AccountSelectionResult, error) {
	return s.SelectVideoTaskAccountWithExcludedIDs(ctx, groupID, sessionHash, requestedModel, nil)
}

func (s *OpenAIGatewayService) SelectVideoTaskAccountWithExcludedIDs(ctx context.Context, groupID *int64, sessionHash string, requestedModel string, excludedIDs map[int64]struct{}) (*AccountSelectionResult, error) {
	if s == nil {
		return nil, errors.New("openai gateway service is nil")
	}
	selection, _, err := s.SelectAccountWithSchedulerForCapability(ctx, groupID, "", sessionHash, requestedModel, excludedIDs, OpenAIUpstreamTransportHTTPSSE, "", false, false, false)
	return selection, err
}

func (s *OpenAIGatewayService) RecordVideoTaskSubmission(ctx context.Context, params VideoTaskCreateParams, account *Account, task *VideoTask, result *VideoProviderCreateResult, upstreamModel string) {
	if s == nil || params.APIKey == nil || params.User == nil || account == nil || task == nil || result == nil {
		return
	}

	forwardResult := videoTaskSubmissionForwardResult(task, result, upstreamModel)
	if err := s.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result:             forwardResult,
		APIKey:             params.APIKey,
		User:               params.User,
		Account:            account,
		Subscription:       params.Subscription,
		InboundEndpoint:    videoTaskInboundEndpoint(params.Endpoint),
		UpstreamEndpoint:   "/v1/videos",
		UserAgent:          params.UserAgent,
		IPAddress:          params.IPAddress,
		RequestPayloadHash: task.RequestHash,
		ChannelUsageFields: ChannelUsageFields{
			ChannelID:          task.ChannelID,
			OriginalModel:      task.Model,
			ChannelMappedModel: upstreamModel,
			BillingModelSource: "requested",
		},
	}); err != nil {
		logger.LegacyPrintf("service.video_task", "video task submission usage record failed: task_id=%s err=%v", task.PublicTaskID, err)
	}
}

func videoTaskSubmissionForwardResult(task *VideoTask, result *VideoProviderCreateResult, upstreamModel string) *OpenAIForwardResult {
	requestID := videoTaskMetadataString(result.Metadata, "request_id")
	responseID := result.ProviderTaskID
	if responseID == "" {
		responseID = task.ProviderTaskID
	}
	billingModel := videoTaskMetadataString(task.Metadata, "billing_model")
	if billingModel == "" {
		billingModel = task.Model
	}
	forwardResult := &OpenAIForwardResult{
		RequestID: requestID, ResponseID: responseID, Model: task.Model,
		BillingModel: billingModel, UpstreamModel: upstreamModel,
	}
	if quote, ok := videoTaskQuoteFromMetadata(task.Metadata); ok {
		forwardResult.BillingModel = quote.BillingModel
		forwardResult.VideoCount = quote.Effective.VideoCount
		forwardResult.VideoResolution = quote.Effective.Resolution
		forwardResult.VideoDurationSeconds = quote.Effective.Seconds
		forwardResult.videoTaskQuote = &quote
	}
	return forwardResult
}

func videoTaskInboundEndpoint(endpoint string) string {
	switch endpoint {
	case VideoTaskEndpointVideoGenerations:
		return "/v1/video/generations"
	default:
		return "/v1/videos"
	}
}

func (s *VideoTaskService) Create(ctx context.Context, params VideoTaskCreateParams) (*VideoTaskCreateResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	if params.APIKey == nil {
		return nil, errors.New("api key is required")
	}
	if params.User == nil {
		return nil, errors.New("user is required")
	}
	group := params.APIKey.Group
	if group == nil {
		return nil, errors.New("api key group is required")
	}
	if !isOpenAIVideoTaskGroup(ctx, group) {
		return nil, fmt.Errorf("video generation requires OpenAI group, got %s", group.Platform)
	}
	if !GroupAllowsVideoGeneration(group) {
		return nil, ErrVideoGenerationPermissionDenied
	}

	endpoint := normalizeVideoTaskEndpoint(params.Endpoint)
	req, err := ParseVideoTaskCreateEnvelope(params.Body)
	if err != nil {
		return nil, err
	}
	req.RequestHash = studioRequestHash(ctx, params.APIKey.TeamID, req.RequestHash)
	requestedModel := videoTaskRequestedModel(ctx, req.Model)
	idempotencyKey := strings.TrimSpace(params.IdempotencyKey)
	if idempotencyKey != "" {
		existing, err := s.repo.GetByIdempotencyKey(ctx, params.APIKey.ID, idempotencyKey)
		if err != nil {
			if !isVideoTaskNotFound(err) {
				return nil, err
			}
		}
		if existing != nil {
			return s.videoTaskReplayResult(ctx, existing, req.RequestHash, endpoint, req.RawBody, params)
		}
	}

	if s.selector == nil {
		return nil, fmt.Errorf("%w: video task account selector is required", ErrVideoTaskAccountUnavailable)
	}
	groupID, err := videoTaskGroupID(params.APIKey)
	if err != nil {
		return nil, err
	}
	if s.provider == nil {
		return nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	offer := ExclusiveMediaFromContext(ctx)
	schedulingModel := req.Model
	if offer != nil {
		if !offer.validVideoRoute(groupID, requestedModel) {
			return nil, ErrExclusiveMediaUnavailable
		}
		schedulingModel = offer.SourceModel
	}
	providerCtx := withVideoTaskEndpoint(ctx, endpoint)
	providerCtx = withVideoTaskRequestID(providerCtx, idempotencyKey)
	var (
		selection        *AccountSelectionResult
		account          *Account
		upstreamModel    string
		forwardBody      []byte
		topazSourceRef   string
		quote            *VideoTaskQuote
		pricingSelection VideoTaskPricingSelection
		adapterName      string
	)
	excludedIDs := make(map[int64]struct{})
	for {
		selection, err = selectVideoTaskAccount(ctx, s.selector, &groupID, schedulingModel, excludedIDs)
		if err != nil {
			logger.LegacyPrintf("service.video_task", "video task account selection failed: group_id=%d model=%q err=%v", groupID, req.Model, err)
			if errors.Is(err, ErrNoAvailableAccounts) {
				return nil, errors.Join(ErrVideoTaskAccountUnavailable, err)
			}
			return nil, err
		}
		if selection == nil || selection.Account == nil {
			logger.LegacyPrintf("service.video_task", "video task account selection returned no account: group_id=%d model=%q", groupID, req.Model)
			return nil, fmt.Errorf("%w: no available video task account", ErrVideoTaskAccountUnavailable)
		}
		account = selection.Account
		upstreamModel = strings.TrimSpace(account.GetMappedModel(schedulingModel))
		if upstreamModel == "" {
			upstreamModel = schedulingModel
		}
		pricingSelection, quote, forwardBody, topazSourceRef, err = s.quoteVideoTaskForCreate(ctx, req.RawBody, VideoTaskPricingResolveInput{
			GroupID: groupID, UserID: params.User.ID, APIKey: params.APIKey, Account: account,
			RequestedModel: requestedModel, UpstreamModel: upstreamModel,
		})
		if err != nil {
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			return nil, err
		}
		if topazSourceRef != "" {
			forwardBody, err = s.topazBodyWithSignedURL(ctx, forwardBody, topazSourceRef)
			if err != nil {
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				return nil, err
			}
		}
		adapterName, err = resolveVideoAdapterName(account, nil)
		if err != nil {
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			return nil, errors.Join(ErrVideoTaskAccountUnavailable, err)
		}
		if validator, ok := s.provider.(VideoTaskCreateValidator); ok {
			if err := validator.ValidateCreate(providerCtx, account, forwardBody, params.ContentType, upstreamModel); err != nil {
				if !isVideoTaskPreSubmitAdapterMismatch(err) || !supportsVideoTaskAccountExclusion(s.selector) {
					if selection.ReleaseFunc != nil {
						selection.ReleaseFunc()
					}
					return nil, err
				}
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				excludedIDs[account.ID] = struct{}{}
				continue
			}
		}
		if selection.ReleaseFunc != nil {
			defer selection.ReleaseFunc()
		}
		break
	}

	publicTaskID, err := GenerateVideoPublicTaskID()
	if err != nil {
		return nil, err
	}
	metadata := videoTaskCreateMetadata(req, account, requestedModel, upstreamModel, idempotencyKey, adapterName, endpoint)
	metadata[VideoAdapterMetadataKey] = adapterName
	if topazSourceRef != "" {
		requestMetadata, _ := videoTaskMetadataMap(metadata["request_metadata"])
		if requestMetadata == nil {
			requestMetadata = make(map[string]any)
		}
		requestMetadata["topaz_source_ref"] = topazSourceRef
		metadata["request_metadata"] = requestMetadata
	}
	channelID := pricingSelection.ChannelID
	var routingGroupID, routingChannelID, subscriptionID *int64
	salesGroupID := groupID
	if offer != nil {
		routingGroupID, routingChannelID = &groupID, &offer.SourceChannelID
		salesGroupID = offer.SalesGroup.ID
	}
	if routingGroupID == nil {
		if usageGroupID := UsageLogGroupID(ctx, &salesGroupID); usageGroupID != nil && *usageGroupID != salesGroupID {
			metadata["usage_log_group_id"] = *usageGroupID
		}
	}
	if params.APIKey.TeamID != nil && (quote == nil || s.settlement == nil) {
		return nil, ErrVideoTaskTeamSettlementRequired
	}
	var reserveCommand *VideoTaskSettlementReserveCommand
	if quote != nil {
		if s.settlement == nil {
			return nil, errors.New("video task settlement service is required for video pricing")
		}
		reserveCommand, err = s.settlement.Prepare(ctx, VideoTaskSettlementCreateInput{PublicTaskID: publicTaskID, RequestID: VideoTaskChargeRequestID(publicTaskID), Quote: *quote, Params: params, Account: account, RequestedModel: requestedModel, UpstreamModel: upstreamModel, ChannelID: channelID})
		if err != nil {
			return nil, err
		}
		if offer != nil && reserveCommand.Admission != nil {
			subscriptionID = reserveCommand.Admission.SubscriptionID
		}
		metadata["billing_model"] = quote.BillingModel
		metadata["billing_model_source"] = pricingSelection.BillingModelSource
		requestMetadata, _ := videoTaskMetadataMap(metadata["request_metadata"])
		if requestMetadata == nil {
			requestMetadata = map[string]any{}
		}
		requestMetadata["video_pricing_snapshot"] = *quote
		requestMetadata["video_settlement_admission"] = reserveCommand
		metadata["request_metadata"] = requestMetadata
	}
	created, err := s.repo.Create(ctx, VideoTaskCreateInput{
		PublicTaskID:     publicTaskID,
		Provider:         VideoTaskProviderOpenAICompatible,
		Platform:         VideoTaskPlatformOpenAIVideo,
		UserID:           params.User.ID,
		APIKeyID:         params.APIKey.ID,
		GroupID:          salesGroupID,
		AccountID:        account.ID,
		ChannelID:        channelID,
		RoutingGroupID:   routingGroupID,
		RoutingChannelID: routingChannelID,
		SubscriptionID:   subscriptionID,
		Model:            requestedModel,
		Prompt:           req.Prompt,
		RequestHash:      req.RequestHash,
		PromptHash:       req.PromptHash,
		RequestBody:      req.RawBody,
		Metadata:         metadata,
	})
	if err != nil {
		if idempotencyKey != "" {
			if existing, idemErr := s.videoTaskIdempotencyResult(ctx, params.APIKey.ID, idempotencyKey, req.RequestHash, endpoint, req.RawBody, params); idemErr != nil {
				return nil, idemErr
			} else if existing != nil {
				return existing, nil
			}
		}
		return nil, err
	}
	if quote != nil {
		// The task is durable now; admission must survive client disconnects just like provider dispatch.
		reserveCtx, cancelReserve := videoTaskPersistenceContext(ctx)
		claim, err := s.settlement.ReservePrepared(reserveCtx, reserveCommand)
		cancelReserve()
		if err != nil {
			logger.LegacyPrintf("service.video_task", "video task admission reservation failed before provider dispatch: task_id=%s account_id=%d request_context_err=%v err=%v", publicTaskID, account.ID, ctx.Err(), err)
			// These business failures roll back reservation; don't mislabel them as interrupted submissions.
			var code string
			switch {
			case errors.Is(err, ErrVideoTaskInsufficientBalance):
				code = "VIDEO_TASK_INSUFFICIENT_BALANCE"
			case errors.Is(err, ErrVideoTaskSubscriptionIneligible):
				code = "VIDEO_TASK_SUBSCRIPTION_INELIGIBLE"
			case params.APIKey.TeamID != nil && videoTaskTeamAdmissionRejected(err):
				code = "VIDEO_TASK_TEAM_ADMISSION_REJECTED"
			case offer != nil && errors.Is(err, ErrVideoTaskSettlementRelationInvalid):
				code = "VIDEO_TASK_ROUTING_INVALID"
				err = errors.Join(ErrExclusiveMediaUnavailable, err)
			}
			if code != "" {
				failCtx, cancelFail := videoTaskPersistenceContext(ctx)
				_, persistErr := s.repo.FailAdmission(failCtx, publicTaskID, code, err.Error())
				cancelFail()
				if persistErr != nil {
					return nil, errors.Join(err, persistErr)
				}
			}
			return nil, err
		}
		if claim == nil || !claim.Claimed {
			if _, reconcileErr := s.settlement.Reconcile(ctx, created); reconcileErr != nil {
				return nil, reconcileErr
			}
			reloaded, reloadErr := s.repo.GetByPublicTaskID(ctx, publicTaskID)
			if reloadErr != nil {
				return nil, errors.Join(ErrVideoTaskSettlementRetriable, reloadErr)
			}
			body, bodyErr := rewriteVideoTaskResponseBody(reloaded)
			if bodyErr != nil {
				return nil, bodyErr
			}
			return &VideoTaskCreateResult{Task: reloaded, ResponseBody: body, Header: http.Header{}}, nil
		}
	}

	return s.submitVideoTask(ctx, providerCtx, params, created, account, forwardBody, upstreamModel, quote)
}

func selectVideoTaskAccount(ctx context.Context, selector videoTaskAccountSelector, groupID *int64, model string, excludedIDs map[int64]struct{}) (*AccountSelectionResult, error) {
	if selectorWithExcluded, ok := selector.(videoTaskAccountSelectorWithExcludedIDs); ok {
		return selectorWithExcluded.SelectVideoTaskAccountWithExcludedIDs(ctx, groupID, "", model, excludedIDs)
	}
	return selector.SelectVideoTaskAccount(ctx, groupID, "", model)
}

func supportsVideoTaskAccountExclusion(selector videoTaskAccountSelector) bool {
	_, ok := selector.(videoTaskAccountSelectorWithExcludedIDs)
	return ok
}

func isVideoTaskPreSubmitAdapterMismatch(err error) bool {
	return strings.Contains(err.Error(), "duration is not supported by /v1/videos")
}

func (s *VideoTaskService) submitVideoTask(ctx, providerCtx context.Context, params VideoTaskCreateParams, created *VideoTask, account *Account, forwardBody []byte, upstreamModel string, quote *VideoTaskQuote) (*VideoTaskCreateResult, error) {
	publicTaskID := created.PublicTaskID
	providerCtx, cancelProvider := videoTaskProviderContext(providerCtx)
	defer cancelProvider()
	providerResult, err := s.provider.Create(providerCtx, account, forwardBody, params.ContentType, upstreamModel)
	if err != nil {
		if quote != nil {
			persistCtx, cancel := videoTaskPersistenceContext(ctx)
			defer cancel()
			if releaseErr := s.settlement.FailAndRelease(persistCtx, publicTaskID, err); releaseErr != nil {
				return nil, errors.Join(err, releaseErr)
			}
			return nil, err
		}
		s.markVideoTaskSubmitFailed(ctx, publicTaskID, err)
		return nil, err
	}
	if providerResult == nil {
		err := errors.New("video task provider returned nil create result")
		if quote != nil {
			persistCtx, cancel := videoTaskPersistenceContext(ctx)
			defer cancel()
			if releaseErr := s.settlement.FailAndRelease(persistCtx, publicTaskID, err); releaseErr != nil {
				return nil, errors.Join(err, releaseErr)
			}
			return nil, err
		}
		s.markVideoTaskSubmitFailed(ctx, publicTaskID, err)
		return nil, err
	}
	if strings.TrimSpace(providerResult.ProviderTaskID) == "" {
		err := ErrVideoTaskProviderProtocol.WithCause(errors.New("accepted provider result missing upstream task id"))
		if quote != nil {
			persistCtx, cancel := videoTaskPersistenceContext(ctx)
			defer cancel()
			if releaseErr := s.settlement.FailAndRelease(persistCtx, publicTaskID, err); releaseErr != nil {
				return nil, errors.Join(err, releaseErr)
			}
		} else {
			s.markVideoTaskSubmitFailed(ctx, publicTaskID, err)
		}
		return nil, err
	}
	if providerResult.Status == "" || providerResult.Status == VideoTaskStatusUnknown {
		providerResult.Status = NormalizeOpenAIVideoStatus(providerResult.ProviderStatus)
		if providerResult.Status == VideoTaskStatusUnknown {
			providerResult.Status = VideoTaskStatusQueued
		}
	}
	completedWithoutOutput := providerResult.Status == VideoTaskStatusCompleted && !videoTaskHasOutputReference(providerResult.RawBody, providerResult.Metadata)
	if completedWithoutOutput {
		providerResult.Status = VideoTaskStatusFailed
		if strings.TrimSpace(providerResult.ProviderStatus) == "" {
			providerResult.ProviderStatus = "completed_without_output"
		}
		providerResult.Metadata = mergeVideoTaskFailureMetadata(providerResult.Metadata, "video provider completed without a usable output reference")
	}
	submittedAt := time.Now()
	expiresAt := providerResult.ExpiresAt
	if expiresAt == nil {
		fallbackExpiresAt := submittedAt.Add(videoTaskDefaultLifetime)
		expiresAt = &fallbackExpiresAt
	}
	var nextPollAt *time.Time
	clearNextPollAt := providerResult.Status.Terminal()
	if !clearNextPollAt {
		next := submittedAt.Add(nextVideoPollDelay(0))
		nextPollAt = &next
	}
	persistCtx, cancelPersist := videoTaskPersistenceContext(ctx)
	submitUpdate := VideoTaskSubmitUpdate{
		ProviderTaskID:  providerResult.ProviderTaskID,
		Status:          providerResult.Status,
		ProviderStatus:  providerResult.ProviderStatus,
		ResponseBody:    providerResult.RawBody,
		Metadata:        providerResult.Metadata,
		SubmittedAt:     &submittedAt,
		ExpiresAt:       expiresAt,
		NextPollAt:      nextPollAt,
		ClearNextPollAt: clearNextPollAt,
	}
	err = s.repo.AttachUpstream(persistCtx, publicTaskID, submitUpdate)
	cancelPersist()
	if err != nil {
		if persistErr := s.persistVideoTaskAttachFailure(ctx, publicTaskID, submitUpdate); persistErr != nil {
			logger.LegacyPrintf("service.video_task", "attach fallback persistence failed: task_id=%s upstream_task_id=%s attach_err=%v fallback_err=%v", publicTaskID, providerResult.ProviderTaskID, err, persistErr)
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, err, fmt.Errorf("persist video task attach fallback: %w", persistErr))
		}
		return nil, errors.Join(ErrVideoTaskSettlementRetriable, err)
	}
	if quote != nil {
		captureCtx, cancelCapture := videoTaskPersistenceContext(ctx)
		var captureErr error
		switch providerResult.Status {
		case VideoTaskStatusFailed:
			if completedWithoutOutput {
				_, captureErr = s.settlement.Capture(captureCtx, publicTaskID)
				if captureErr == nil {
					captureErr = s.settlement.ReconcilePersistedTask(captureCtx, publicTaskID)
				}
				break
			}
			captureErr = s.settlement.FailAndRelease(captureCtx, publicTaskID, errors.New("video task provider returned failed status"))
		case VideoTaskStatusCancelled, VideoTaskStatusExpired:
			captureErr = s.settlement.ReconcilePersistedTask(captureCtx, publicTaskID)
		default:
			_, captureErr = s.settlement.Capture(captureCtx, publicTaskID)
		}
		cancelCapture()
		if captureErr != nil {
			markerErr := s.markVideoTaskCaptureReconciliation(ctx, publicTaskID, providerResult, captureErr)
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, captureErr, markerErr)
		}
	}

	reloadCtx, cancelReload := videoTaskPersistenceContext(ctx)
	task, err := s.repo.GetByPublicTaskID(reloadCtx, publicTaskID)
	cancelReload()
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if task == nil {
		task = created
		task.ProviderTaskID = providerResult.ProviderTaskID
		task.Status = providerResult.Status
		task.ProviderStatus = providerResult.ProviderStatus
		task.ResponseBody = append([]byte(nil), providerResult.RawBody...)
		task.SubmittedAt = &submittedAt
	}
	if quote == nil && s.usageRecorder != nil &&
		providerResult.Status != VideoTaskStatusFailed &&
		providerResult.Status != VideoTaskStatusCancelled &&
		providerResult.Status != VideoTaskStatusExpired {
		usageCtx, cancelUsage := videoTaskPersistenceContext(ctx)
		s.usageRecorder.RecordVideoTaskSubmission(usageCtx, params, account, task, providerResult, upstreamModel)
		cancelUsage()
	}

	responseBody := providerResult.RawBody
	if len(responseBody) == 0 {
		responseBody = task.ResponseBody
	}
	rewritten, err := RewriteOpenAIVideoTaskID(responseBody, publicTaskID)
	if err != nil {
		return nil, err
	}
	return &VideoTaskCreateResult{Task: task, ResponseBody: rewritten, Header: http.Header{}}, nil
}

func mergeVideoTaskFailureMetadata(metadata map[string]any, reason string) map[string]any {
	out := make(map[string]any, len(metadata)+1)
	for key, value := range metadata {
		out[key] = value
	}
	out["local_failure_reason"] = reason
	return out
}

func (s *VideoTaskService) markVideoTaskCaptureReconciliation(ctx context.Context, publicTaskID string, result *VideoProviderCreateResult, cause error) error {
	if s == nil || s.repo == nil {
		return errors.New("video task repository is required for reconciliation marker")
	}
	metadata := map[string]any{"reconciliation_error_code": "CAPTURE_FAILED", "reconciliation_error_message": cause.Error()}
	status, providerStatus := VideoTaskStatusQueued, "queued"
	if result != nil {
		status = result.Status
		providerStatus = result.ProviderStatus
	}
	persistCtx, cancel := videoTaskPersistenceContext(ctx)
	defer cancel()
	applied, err := s.repo.UpdateFromProvider(persistCtx, publicTaskID, VideoTaskProviderUpdate{Status: status, ProviderStatus: providerStatus, Metadata: metadata})
	if err != nil {
		return err
	}
	if !applied {
		return errors.New("video task capture reconciliation marker was not persisted")
	}
	return nil
}

func optionalVideoTaskSubscriptionID(subscription *UserSubscription) *int64 {
	if subscription == nil || subscription.ID <= 0 {
		return nil
	}
	id := subscription.ID
	return &id
}

func (s *VideoTaskService) Fetch(ctx context.Context, params VideoTaskFetchParams) (*VideoTaskFetchResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskIDForUser(ctx, params.PublicTaskID, params.UserID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if task == nil || VideoTaskLogExpired(task, time.Now()) {
		return nil, ErrVideoTaskNotFound
	}
	if task.Status.Terminal() {
		responseBody, err := rewriteVideoTaskResponseBody(task)
		if err != nil {
			return nil, err
		}
		return &VideoTaskFetchResult{Task: task, ResponseBody: responseBody}, nil
	}

	account, err := s.videoTaskAccount(ctx, task.AccountID)
	if err != nil {
		return nil, err
	}
	if s.provider == nil {
		return nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	providerResult, err := s.provider.Fetch(ctx, account, task)
	if err != nil {
		logger.LegacyPrintf("service.video_task", "video task status fetch failed: task_id=%s account_id=%d err_type=%T err=%v", task.PublicTaskID, account.ID, err, err)
		return nil, err
	}
	if providerResult == nil {
		return nil, errors.New("video task provider returned nil fetch result")
	}
	persistCtx, cancelPersist := videoTaskPersistenceContext(ctx)
	defer cancelPersist()
	return s.updateVideoTaskFromProviderResult(persistCtx, task, providerResult)
}

func (s *VideoTaskService) Content(ctx context.Context, params VideoTaskContentParams) (*VideoContentStream, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskIDForUser(ctx, params.PublicTaskID, params.UserID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	return s.contentFromTask(ctx, task, params)
}

// AdminContent is only exposed through admin-authenticated routes. User Content
// keeps the owner/deletion-scoped lookup above.
func (s *VideoTaskService) AdminContent(ctx context.Context, params VideoTaskContentParams) (*VideoContentStream, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskID(ctx, params.PublicTaskID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	return s.contentFromTask(ctx, task, params)
}

func (s *VideoTaskService) contentFromTask(ctx context.Context, task *VideoTask, params VideoTaskContentParams) (*VideoContentStream, error) {
	if task == nil || VideoTaskLogExpired(task, time.Now()) {
		return nil, ErrVideoTaskNotFound
	}
	if task.Status != VideoTaskStatusCompleted {
		return nil, fmt.Errorf("%w; current status: %s", ErrVideoTaskNotCompleted, task.Status)
	}
	account, err := s.videoTaskAccount(ctx, task.AccountID)
	if err != nil {
		return nil, err
	}
	if s.provider == nil {
		return nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	return s.provider.Content(withVideoTaskContentMethod(ctx, params.Method), account, task, params.Header)
}

func (s *VideoTaskService) Refresh(ctx context.Context, params VideoTaskActionParams) (*VideoTaskFetchResult, error) {
	return s.refreshViaProvider(ctx, params, false)
}

func (s *VideoTaskService) Cancel(ctx context.Context, params VideoTaskActionParams) (*VideoTaskFetchResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskIDForUser(ctx, params.PublicTaskID, params.UserID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if task == nil {
		return nil, ErrVideoTaskNotFound
	}
	if task.Status.Terminal() || task.Status == VideoTaskStatusCancelled {
		body, err := rewriteVideoTaskResponseBody(task)
		if err != nil {
			return nil, err
		}
		return &VideoTaskFetchResult{Task: task, ResponseBody: body}, nil
	}
	account, err := s.videoTaskAccount(ctx, task.AccountID)
	if err != nil {
		return nil, err
	}
	if s.provider == nil {
		return nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	canceller, ok := s.provider.(VideoTaskCanceller)
	if !ok {
		return nil, unsupportedVideoTaskAction("cancel")
	}
	providerResult, err := canceller.Cancel(ctx, account, task)
	if err != nil {
		return nil, err
	}
	persistCtx, cancelPersist := videoTaskPersistenceContext(ctx)
	defer cancelPersist()
	return s.updateVideoTaskFromProviderResult(persistCtx, task, providerResult)
}

func (s *VideoTaskService) Delete(ctx context.Context, params VideoTaskActionParams) (*VideoTaskFetchResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskIDForUser(ctx, params.PublicTaskID, params.UserID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if task == nil {
		return nil, ErrVideoTaskNotFound
	}
	if !task.Status.Terminal() {
		return nil, ErrVideoTaskDeleteNotReady
	}
	deletedAt := time.Now()
	if err := s.repo.MarkUserDeleted(ctx, task.PublicTaskID, params.UserID, deletedAt); err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	task.UserDeletedAt = &deletedAt
	body, err := rewriteVideoTaskResponseBody(task)
	if err != nil {
		return nil, err
	}
	return &VideoTaskFetchResult{Task: task, ResponseBody: body}, nil
}

func (s *VideoTaskService) List(ctx context.Context, params VideoTaskListParams) (*VideoTaskListResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	items, hasMore, err := s.repo.ListForUser(ctx, params)
	if err != nil {
		return nil, err
	}
	data := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		body, err := rewriteVideoTaskResponseBody(item)
		if err != nil {
			return nil, err
		}
		data = append(data, json.RawMessage(body))
	}
	body, err := json.Marshal(map[string]any{"object": "list", "data": data, "has_more": hasMore})
	if err != nil {
		return nil, err
	}
	return &VideoTaskListResult{Tasks: items, ResponseBody: body, HasMore: hasMore}, nil
}

func (s *VideoTaskService) Estimate(ctx context.Context, params VideoTaskEstimateParams) (*VideoTaskEstimateResult, error) {
	endpoint := normalizeVideoTaskEndpoint(params.Endpoint)
	req, err := ParseVideoTaskCreateEnvelope(params.Body)
	if err != nil {
		return nil, err
	}
	requestedModel := videoTaskRequestedModel(ctx, req.Model)
	account, upstreamModel, release, err := s.selectVideoTaskActionAccount(ctx, params.APIKey, params.User, params.Body)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
	}
	estimator, ok := s.provider.(VideoTaskEstimator)
	if !ok {
		return nil, unsupportedVideoTaskAction("estimate")
	}
	groupID, err := videoTaskGroupID(params.APIKey)
	if err != nil {
		return nil, err
	}
	_, quote, forwardBody, err := s.quoteVideoTask(ctx, params.Body, VideoTaskPricingResolveInput{
		GroupID: groupID, UserID: params.User.ID, APIKey: params.APIKey, Account: account,
		RequestedModel: requestedModel, UpstreamModel: upstreamModel,
	})
	if err != nil {
		return nil, err
	}
	result, err := estimator.Estimate(withVideoTaskEndpoint(ctx, endpoint), account, forwardBody, params.ContentType, upstreamModel)
	if err != nil || quote == nil {
		return result, err
	}
	return applyVideoTaskEstimateQuote(result, *quote)
}

func (s *VideoTaskService) quoteVideoTask(ctx context.Context, body []byte, input VideoTaskPricingResolveInput) (VideoTaskPricingSelection, *VideoTaskQuote, []byte, error) {
	selection, quote, forwardBody, _, err := s.quoteVideoTaskInternal(ctx, body, input, false)
	return selection, quote, forwardBody, err
}

func (s *VideoTaskService) quoteVideoTaskForCreate(ctx context.Context, body []byte, input VideoTaskPricingResolveInput) (VideoTaskPricingSelection, *VideoTaskQuote, []byte, string, error) {
	return s.quoteVideoTaskInternal(ctx, body, input, true)
}

func (s *VideoTaskService) quoteVideoTaskInternal(ctx context.Context, body []byte, input VideoTaskPricingResolveInput, saveTopazSource bool) (VideoTaskPricingSelection, *VideoTaskQuote, []byte, string, error) {
	var selection VideoTaskPricingSelection
	if rates, ok := s.pricingResolver.(interface {
		ResolveUserGroupRateMultiplier(context.Context, int64, int64, float64) float64
	}); ok && ExclusiveMediaFromContext(ctx) == nil {
		var err error
		ctx, err = WithRequestUserRate(ctx, input.APIKey, rates.ResolveUserGroupRateMultiplier)
		if err != nil {
			return selection, nil, body, "", err
		}
	}
	if s.pricingResolver != nil {
		selection = s.pricingResolver.ResolveVideoTaskPricing(ctx, input)
	}
	if strings.EqualFold(input.RequestedModel, TopazVideoModel) || strings.EqualFold(input.UpstreamModel, TopazVideoModel) ||
		strings.EqualFold(selection.BillingModel, TopazVideoModel) || gjson.GetBytes(body, "model").String() == TopazVideoModel {
		quote, sourceRef, err := s.quoteTopazVideo(ctx, body, input, selection, saveTopazSource)
		return selection, quote, body, sourceRef, err
	}
	referenceSeconds, err := s.referenceVideoSeconds(ctx, body, selection, input.Account)
	if err != nil {
		return selection, nil, body, "", err
	}
	quote, err := resolveSelectedVideoTaskQuote(ctx, body, selection, referenceSeconds)
	if err == nil && quote != nil && isVideoBillingMode(quote.BillingMode) {
		body, err = applyEffectiveVideoDuration(body, quote.Effective.Seconds)
	}
	return selection, quote, body, "", err
}

// referenceVideoSeconds 仅在用户侧或账户侧按「参考视频独立单价」计费且带参考视频时读取参考视频总时长。
// shortcut: 选号重试时会重复下载 URL 参考视频，重试频繁时再按请求缓存。
func (s *VideoTaskService) referenceVideoSeconds(ctx context.Context, body []byte, selection VideoTaskPricingSelection, account *Account) (int, error) {
	usesReference := func(p *ChannelModelPricing) bool { return p != nil && p.BillingMode == BillingModeVideoReference }
	if !usesReference(selection.Pricing) && !usesReference(selection.AccountStatsPricing) {
		return 0, nil
	}
	payload, err := decodeVideoPricingPayload(body)
	if err != nil || !hasReferenceVideos(payload) {
		return 0, nil // 请求体错误交给报价校验返回
	}
	return probeReferenceVideoSeconds(ctx, account, payload, s.openReferenceVideo)
}

func applyVideoTaskEstimateQuote(result *VideoTaskEstimateResult, quote VideoTaskQuote) (*VideoTaskEstimateResult, error) {
	if result == nil {
		return nil, errors.New("video task estimator returned nil result")
	}
	var response map[string]any
	if err := json.Unmarshal(result.ResponseBody, &response); err != nil {
		return nil, err
	}
	response["billing_mode"] = quote.BillingMode
	response["billing_model"] = quote.BillingModel
	response["effective"] = quote.Effective
	switch quote.BillingMode {
	case BillingModeVideo, BillingModeVideoReference:
		delete(response, "per_request_price_usd")
		response["unit_price_usd"] = quote.UnitPriceUSD
	case BillingModePerRequest:
		delete(response, "unit_price_usd")
		response["per_request_price_usd"] = quote.UnitPriceUSD
	}
	response["gross_cost_usd"] = quote.GrossCostUSD
	response["rate_multiplier"] = quote.RateMultiplier
	response["actual_cost_usd"] = quote.ActualCostUSD
	encoded, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}
	result.ResponseBody = encoded
	result.Metadata = response
	return result, nil
}

func (s *VideoTaskService) References(ctx context.Context, params VideoTaskAssetParams) (*VideoTaskAssetResult, error) {
	endpoint := normalizeVideoTaskEndpoint(params.Endpoint)
	account, upstreamModel, release, err := s.selectVideoTaskAssetActionAccount(ctx, params.APIKey, params.User, params.Body)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
	}
	provider, ok := s.provider.(VideoReferenceProvider)
	if !ok {
		return nil, unsupportedVideoTaskAction("references")
	}
	return provider.References(withVideoTaskEndpoint(ctx, endpoint), account, params.Body, params.ContentType, upstreamModel)
}

func (s *VideoTaskService) MaterialAssets(ctx context.Context, params VideoTaskAssetParams) (*VideoTaskAssetResult, error) {
	endpoint := normalizeVideoTaskEndpoint(params.Endpoint)
	account, upstreamModel, release, err := s.selectVideoTaskAssetActionAccount(ctx, params.APIKey, params.User, params.Body)
	if err != nil {
		return nil, err
	}
	if release != nil {
		defer release()
	}
	provider, ok := s.provider.(VideoMaterialAssetProvider)
	if !ok {
		return nil, unsupportedVideoTaskAction("material-assets")
	}
	return provider.MaterialAssets(withVideoTaskEndpoint(ctx, endpoint), account, params.Body, params.ContentType, upstreamModel)
}

func (s *VideoTaskService) refreshViaProvider(ctx context.Context, params VideoTaskActionParams, force bool) (*VideoTaskFetchResult, error) {
	if s == nil {
		return nil, errors.New("video task service is nil")
	}
	if s.repo == nil {
		return nil, errors.New("video task repository is required")
	}
	task, err := s.repo.GetByPublicTaskIDForUser(ctx, params.PublicTaskID, params.UserID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if task == nil {
		return nil, ErrVideoTaskNotFound
	}
	if task.Status.Terminal() && !force {
		body, err := rewriteVideoTaskResponseBody(task)
		if err != nil {
			return nil, err
		}
		return &VideoTaskFetchResult{Task: task, ResponseBody: body}, nil
	}
	account, err := s.videoTaskAccount(ctx, task.AccountID)
	if err != nil {
		return nil, err
	}
	if s.provider == nil {
		return nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	refresher, ok := s.provider.(VideoTaskRefresher)
	if !ok {
		return nil, unsupportedVideoTaskAction("refresh")
	}
	providerResult, err := refresher.Refresh(ctx, account, task)
	if err != nil {
		return nil, err
	}
	persistCtx, cancelPersist := videoTaskPersistenceContext(ctx)
	defer cancelPersist()
	return s.updateVideoTaskFromProviderResult(persistCtx, task, providerResult)
}

func (s *VideoTaskService) updateVideoTaskFromProviderResult(ctx context.Context, task *VideoTask, providerResult *VideoProviderFetchResult) (*VideoTaskFetchResult, error) {
	if providerResult == nil {
		return nil, errors.New("video task provider returned nil fetch result")
	}
	status := providerResult.Status
	errorMessage := videoTaskFailureReason(status, providerResult.ErrorMessage)
	if status == VideoTaskStatusCompleted && !videoTaskHasOutputReference(providerResult.RawBody, providerResult.Metadata) {
		status = VideoTaskStatusFailed
		errorMessage = "video provider completed without a usable output reference"
	}
	completedAt := providerResult.CompletedAt
	if completedAt == nil && status.Terminal() {
		now := time.Now()
		completedAt = &now
	}
	_, err := s.repo.UpdateFromProvider(ctx, task.PublicTaskID, VideoTaskProviderUpdate{
		Status:         status,
		ProviderStatus: providerResult.ProviderStatus,
		ResponseBody:   providerResult.RawBody,
		Metadata:       providerResult.Metadata,
		ErrorMessage:   errorMessage,
		CompletedAt:    completedAt,
		ExpiresAt:      providerResult.ExpiresAt,
	})
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	reloaded, err := s.repo.GetByPublicTaskID(ctx, task.PublicTaskID)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, ErrVideoTaskNotFound.WithCause(err)
		}
		return nil, err
	}
	if reloaded == nil {
		reloaded = task
		reloaded.Status = status
		reloaded.ProviderStatus = providerResult.ProviderStatus
		reloaded.ResponseBody = append([]byte(nil), providerResult.RawBody...)
		reloaded.CompletedAt = completedAt
	}
	if reloaded.Status == VideoTaskStatusFailed && s.settlement != nil {
		if err := s.settlement.ReconcilePersistedTask(ctx, reloaded.PublicTaskID); err != nil {
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, err)
		}
	}
	rewritten, err := rewriteVideoTaskResponseBody(reloaded)
	if err != nil {
		return nil, err
	}
	return &VideoTaskFetchResult{Task: reloaded, ResponseBody: rewritten}, nil
}

func videoTaskHasOutputReference(raw []byte, metadata map[string]any) bool {
	for _, path := range []string{
		"result_url", "video_url", "videoUrl", "url", "output_url", "outputUrl", "download_url", "downloadUrl",
		"result.video_url", "result.videoUrl", "result.url", "result.output_url", "result.outputUrl",
		"data.video_url", "data.videoUrl", "data.url", "data.output_url", "data.outputUrl",
		"content.video_url", "content.videoUrl", "content.url",
	} {
		if strings.TrimSpace(gjson.GetBytes(raw, path).String()) != "" {
			return true
		}
	}
	if len(metadata) == 0 {
		return false
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return false
	}
	for _, path := range []string{
		"result_url", "video_url", "videoUrl", "url", "output_url", "outputUrl", "download_url", "downloadUrl",
		"result.video_url", "result.videoUrl", "result.url", "data.video_url", "data.videoUrl", "data.url",
	} {
		if strings.TrimSpace(gjson.GetBytes(encoded, path).String()) != "" {
			return true
		}
	}
	return false
}

func (s *VideoTaskService) selectVideoTaskActionAccount(ctx context.Context, apiKey *APIKey, user *User, body []byte) (*Account, string, func(), error) {
	return s.selectVideoTaskAccountForAction(ctx, apiKey, user, func() (string, error) {
		req, err := ParseVideoTaskCreateEnvelope(body)
		if err != nil {
			return "", err
		}
		return req.Model, nil
	})
}

func (s *VideoTaskService) selectVideoTaskAssetActionAccount(ctx context.Context, apiKey *APIKey, user *User, body []byte) (*Account, string, func(), error) {
	return s.selectVideoTaskAccountForAction(ctx, apiKey, user, func() (string, error) {
		return parseVideoTaskModelOnly(body)
	})
}

func (s *VideoTaskService) selectVideoTaskAccountForAction(ctx context.Context, apiKey *APIKey, user *User, modelFromBody func() (string, error)) (*Account, string, func(), error) {
	if s == nil {
		return nil, "", nil, errors.New("video task service is nil")
	}
	if apiKey == nil {
		return nil, "", nil, errors.New("api key is required")
	}
	if user == nil {
		return nil, "", nil, errors.New("user is required")
	}
	group := apiKey.Group
	if group == nil {
		return nil, "", nil, errors.New("api key group is required")
	}
	if !isOpenAIVideoTaskGroup(ctx, group) {
		return nil, "", nil, fmt.Errorf("video generation requires OpenAI group, got %s", group.Platform)
	}
	if !GroupAllowsVideoGeneration(group) {
		return nil, "", nil, ErrVideoGenerationPermissionDenied
	}
	if s.selector == nil {
		return nil, "", nil, fmt.Errorf("%w: video task account selector is required", ErrVideoTaskAccountUnavailable)
	}
	if s.provider == nil {
		return nil, "", nil, fmt.Errorf("%w: video task provider is required", ErrVideoTaskAccountUnavailable)
	}
	if modelFromBody == nil {
		return nil, "", nil, errors.New("video task model parser is required")
	}
	model, err := modelFromBody()
	if err != nil {
		return nil, "", nil, err
	}
	groupID, err := videoTaskGroupID(apiKey)
	if err != nil {
		return nil, "", nil, err
	}
	if offer := ExclusiveMediaFromContext(ctx); offer != nil {
		if !offer.validVideoRoute(groupID, videoTaskRequestedModel(ctx, model)) {
			return nil, "", nil, ErrExclusiveMediaUnavailable
		}
		model = offer.SourceModel
	}
	selection, err := s.selector.SelectVideoTaskAccount(ctx, &groupID, "", model)
	if err != nil {
		if errors.Is(err, ErrNoAvailableAccounts) {
			return nil, "", nil, fmt.Errorf("%w: %w", ErrVideoTaskAccountUnavailable, err)
		}
		return nil, "", nil, err
	}
	if selection == nil || selection.Account == nil {
		return nil, "", nil, fmt.Errorf("%w: no available video task account", ErrVideoTaskAccountUnavailable)
	}
	account := selection.Account
	upstreamModel := strings.TrimSpace(account.GetMappedModel(model))
	if upstreamModel == "" {
		upstreamModel = model
	}
	return account, upstreamModel, selection.ReleaseFunc, nil
}

func isOpenAIVideoTaskGroup(ctx context.Context, group *Group) bool {
	if group == nil {
		return false
	}
	if group.Platform == PlatformOpenAI {
		return true
	}
	if group.Platform != PlatformComposite {
		return false
	}
	platform, ok := ResolvedTargetPlatformFromContext(ctx)
	return ok && platform == PlatformOpenAI
}

// ReplayAcceptedExclusive is read-only and accepts the authenticated sales key, not its effective routing copy.
func (s *VideoTaskService) ReplayAcceptedExclusive(ctx context.Context, params VideoTaskCreateParams) (*VideoTaskCreateResult, error) {
	key := params.APIKey
	idempotencyKey := strings.TrimSpace(params.IdempotencyKey)
	if s == nil || s.repo == nil || key == nil || key.ID <= 0 || params.User == nil || params.User.ID <= 0 || params.User.ID != key.UserID ||
		key.Group == nil || !key.Group.IsExclusive || key.GroupID == nil || *key.GroupID != key.Group.ID || idempotencyKey == "" {
		return nil, nil
	}
	task, err := s.repo.GetByIdempotencyKey(ctx, key.ID, idempotencyKey)
	if isVideoTaskNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if task == nil || task.UserID != params.User.ID || task.APIKeyID != key.ID || task.GroupID != key.Group.ID ||
		task.RoutingGroupID == nil || task.RoutingChannelID == nil || task.UserDeletedAt != nil || VideoTaskLogExpired(task, time.Now()) {
		return nil, nil
	}
	if task.ProviderTaskID == "" || task.SubmittedAt == nil {
		if task.Status != VideoTaskStatusSubmitting {
			return nil, nil
		}
		snapshot, err := videoTaskAcceptedSnapshotFromMetadata(task.Metadata)
		if err != nil {
			return nil, nil
		}
		update, err := snapshot.SubmitUpdate()
		if err != nil {
			return nil, nil
		}
		projected := *task
		projected.ProviderTaskID, projected.SubmittedAt = update.ProviderTaskID, update.SubmittedAt
		projected.Status, projected.ProviderStatus, projected.ResponseBody = update.Status, update.ProviderStatus, update.ResponseBody
		task = &projected
	}
	if task.RequestHash != studioRequestHash(ctx, key.TeamID, HashUsageRequestPayload(params.Body)) || videoTaskMetadataString(task.Metadata, VideoTaskEndpointMetadataKey) != normalizeVideoTaskEndpoint(params.Endpoint) {
		return nil, ErrVideoTaskIdempotencyConflict
	}
	body, err := rewriteVideoTaskResponseBody(task)
	if err != nil {
		return nil, err
	}
	return &VideoTaskCreateResult{Task: task, ResponseBody: body, Header: http.Header{}}, nil
}

func (s *VideoTaskService) videoTaskIdempotencyResult(ctx context.Context, apiKeyID int64, idempotencyKey string, requestHash string, endpoint string, body []byte, params VideoTaskCreateParams) (*VideoTaskCreateResult, error) {
	existing, err := s.repo.GetByIdempotencyKey(ctx, apiKeyID, idempotencyKey)
	if err != nil {
		if isVideoTaskNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if existing == nil {
		return nil, nil
	}
	return s.videoTaskReplayResult(ctx, existing, requestHash, endpoint, body, params)
}

func (s *VideoTaskService) videoTaskReplayResult(ctx context.Context, existing *VideoTask, requestHash string, endpoint string, body []byte, params VideoTaskCreateParams) (*VideoTaskCreateResult, error) {
	if VideoTaskLogExpired(existing, time.Now()) {
		return nil, ErrVideoTaskNotFound
	}
	if offer := ExclusiveMediaFromContext(ctx); offer != nil && existing.RoutingGroupID != nil &&
		(offer.SalesGroup == nil || existing.GroupID != offer.SalesGroup.ID || params.User == nil || existing.UserID != params.User.ID || existing.UserDeletedAt != nil) {
		return nil, ErrVideoTaskNotFound
	}
	if err := validateVideoTaskIdempotencyReplay(existing, requestHash, endpoint, body, params.APIKey.TeamID == nil || StudioChargeRefFromContext(ctx) == ""); err != nil {
		return nil, err
	}
	_, priced := videoTaskQuoteFromMetadata(existing.Metadata)
	if existing.RoutingGroupID != nil && !priced {
		return nil, errors.Join(ErrVideoTaskSettlementRetriable, ErrVideoTaskSettlementIntegrity)
	}
	if videoTaskIsInterruptedAdmissionOrphan(existing) {
		if !priced {
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, ErrVideoTaskSettlementIntegrity)
		}
		lookup, ok := s.settlement.(interface {
			GetPersistedSettlement(context.Context, string) (*VideoTaskSettlementSnapshot, error)
		})
		if !ok {
			return nil, ErrVideoTaskSettlementRetriable
		}
		settlement, err := lookup.GetPersistedSettlement(ctx, existing.PublicTaskID)
		if errors.Is(err, ErrVideoTaskSettlementNotFound) {
			responseBody, responseErr := rewriteVideoTaskResponseBody(existing)
			if responseErr != nil {
				return nil, responseErr
			}
			return &VideoTaskCreateResult{Task: existing, ResponseBody: responseBody, Header: http.Header{}}, nil
		}
		if err != nil {
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, err)
		}
		if settlement != nil {
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, ErrVideoTaskSettlementIntegrity)
		}
		return nil, errors.Join(ErrVideoTaskSettlementRetriable, ErrVideoTaskSettlementIntegrity)
	}
	if priced {
		if s.settlement == nil {
			return nil, ErrVideoTaskSettlementRetriable
		}
		ctx = context.WithValue(ctx, videoTaskReplayKeyContextKey{}, params.APIKey)
		if _, err := s.settlement.Reconcile(ctx, existing); err != nil {
			if errors.Is(err, ErrVideoTaskAdmissionRecovered) {
				return s.resumePristineVideoTask(ctx, existing, params)
			}
			return nil, err
		}
	}
	responseBody, err := rewriteVideoTaskResponseBody(existing)
	if err != nil {
		return nil, err
	}
	return &VideoTaskCreateResult{Task: existing, ResponseBody: responseBody, Header: http.Header{}}, nil
}

func videoTaskTeamAdmissionRejected(err error) bool {
	for _, rejected := range []error{ErrTeamForbidden, ErrTeamsDisabled, ErrTeamNotFound, ErrTeamDisabled, ErrTeamNotMember,
		ErrTeamInsufficientBalance, ErrTeamBudgetExceeded, ErrTeamMemberQuotaExceeded, ErrAPIKeyQuotaExhausted,
		ErrAPIKeyRateLimit5hExceeded, ErrAPIKeyRateLimit1dExceeded, ErrAPIKeyRateLimit7dExceeded, ErrVideoTaskSettlementRelationInvalid} {
		if errors.Is(err, rejected) {
			return true
		}
	}
	return false
}

func videoTaskIsInterruptedAdmissionOrphan(task *VideoTask) bool {
	if task == nil || task.Status != VideoTaskStatusFailed || strings.TrimSpace(task.ProviderTaskID) != "" || task.SubmittedAt != nil {
		return false
	}
	switch videoTaskMetadataString(task.Metadata, "reconciliation_error_code") {
	case VideoTaskAdmissionInterruptedCode, "VIDEO_TASK_INSUFFICIENT_BALANCE", "VIDEO_TASK_SUBSCRIPTION_INELIGIBLE", "VIDEO_TASK_ROUTING_INVALID", "VIDEO_TASK_TEAM_ADMISSION_REJECTED":
	default:
		return false
	}
	providerCalled, ok := task.Metadata["provider_called"].(bool)
	if !ok || providerCalled {
		return false
	}
	if _, accepted := task.Metadata["reconciliation_accepted_snapshot"]; accepted || videoTaskMetadataString(task.Metadata, "reconciliation_upstream_task_id") != "" {
		return false
	}
	return true
}

func (s *VideoTaskService) resumePristineVideoTask(ctx context.Context, task *VideoTask, params VideoTaskCreateParams) (*VideoTaskCreateResult, error) {
	if !videoTaskCanRetryAdmission(task) || len(task.RequestBody) == 0 {
		return nil, ErrVideoTaskSettlementRetriable
	}
	account, err := s.videoTaskAccount(ctx, task.AccountID)
	if err != nil {
		return nil, errors.Join(ErrVideoTaskSettlementRetriable, err)
	}
	quote, ok := videoTaskQuoteFromMetadata(task.Metadata)
	if !ok {
		return nil, errors.Join(ErrVideoTaskSettlementRetriable, errors.New("video task pricing snapshot is missing"))
	}
	forwardBody := task.RequestBody
	if task.Model == TopazVideoModel {
		// Recovery reloads the account, whose adapter may have changed since admission.
		if !isTopazVideoAccount(account) {
			persistCtx, cancel := videoTaskPersistenceContext(ctx)
			defer cancel()
			return nil, errors.Join(ErrVideoTaskAccountUnavailable, s.settlement.FailAndRelease(persistCtx, task.PublicTaskID, ErrVideoTaskAccountUnavailable))
		}
		requestMetadata, _ := videoTaskMetadataMap(task.Metadata["request_metadata"])
		sourceRef := videoTaskMetadataString(requestMetadata, "topaz_source_ref")
		forwardBody, err = s.topazBodyWithSignedURL(ctx, forwardBody, sourceRef)
		if err != nil {
			persistCtx, cancel := videoTaskPersistenceContext(ctx)
			defer cancel()
			return nil, errors.Join(err, s.settlement.FailAndRelease(persistCtx, task.PublicTaskID, err))
		}
	} else if quote.BillingMode == BillingModeVideo {
		// Legacy reference quotes may include the former +5s surcharge; do not forward that duration on replay.
		forwardBody, err = applyEffectiveVideoDuration(task.RequestBody, quote.Effective.Seconds)
		if err != nil {
			return nil, errors.Join(ErrVideoTaskSettlementRetriable, err)
		}
	}
	upstreamModel := videoTaskMetadataString(task.Metadata, "upstream_model")
	if upstreamModel == "" {
		upstreamModel = task.Model
	}
	providerCtx := withVideoTaskEndpoint(ctx, normalizeVideoTaskEndpoint(params.Endpoint))
	providerCtx = withVideoTaskRequestID(providerCtx, params.IdempotencyKey)
	return s.submitVideoTask(ctx, providerCtx, params, task, account, forwardBody, upstreamModel, &quote)
}

func (s *VideoTaskService) markVideoTaskSubmitFailed(ctx context.Context, publicTaskID string, cause error) {
	if s == nil || s.repo == nil || publicTaskID == "" {
		return
	}
	message := "video task submit failed"
	if cause != nil {
		message = cause.Error()
	}
	completedAt := time.Now()
	persistCtx, cancel := videoTaskPersistenceContext(ctx)
	defer cancel()
	if _, err := s.repo.UpdateFromProvider(persistCtx, publicTaskID, VideoTaskProviderUpdate{
		Status:          VideoTaskStatusFailed,
		ProviderStatus:  string(VideoTaskStatusFailed),
		ResponseBody:    videoTaskUpstreamErrorResponse(cause),
		ErrorMessage:    message,
		Metadata:        videoTaskMetadataFromError(cause),
		CompletedAt:     &completedAt,
		ClearNextPollAt: true,
	}); err != nil {
		logger.LegacyPrintf("service.video_task", "mark video task submit failed failed: task_id=%s err=%v", publicTaskID, err)
	}
}

func (s *VideoTaskService) persistVideoTaskAttachFailure(ctx context.Context, publicTaskID string, update VideoTaskSubmitUpdate) error {
	if strings.TrimSpace(update.ProviderTaskID) == "" {
		return errors.New("accepted provider result is missing upstream task id")
	}
	persistCtx, cancel := videoTaskPersistenceContext(ctx)
	defer cancel()
	return s.repo.PersistUpstreamFallback(persistCtx, publicTaskID, VideoTaskUpstreamFallback{Snapshot: VideoTaskAcceptedSnapshotFromSubmit(update)})
}

type videoTaskMetadataCarrier interface {
	VideoTaskMetadata() map[string]any
}

type videoTaskMetadataError struct {
	err      error
	metadata map[string]any
}

func withVideoTaskErrorMetadata(err error, metadata map[string]any) error {
	if err == nil || len(metadata) == 0 {
		return err
	}
	return videoTaskMetadataError{err: err, metadata: metadata}
}

func (e videoTaskMetadataError) Error() string {
	if e.err == nil {
		return "video task provider error"
	}
	return e.err.Error()
}

func (e videoTaskMetadataError) Unwrap() error {
	return e.err
}

func (e videoTaskMetadataError) VideoTaskMetadata() map[string]any {
	return copyVideoTaskMetadata(e.metadata)
}

func videoTaskMetadataFromError(err error) map[string]any {
	if err == nil {
		return nil
	}
	var carrier videoTaskMetadataCarrier
	if !errors.As(err, &carrier) {
		return nil
	}
	return copyVideoTaskMetadata(carrier.VideoTaskMetadata())
}

func copyVideoTaskMetadata(metadata map[string]any) map[string]any {
	if len(metadata) == 0 {
		return nil
	}
	out := make(map[string]any, len(metadata))
	for key, value := range metadata {
		out[key] = value
	}
	return out
}

func videoTaskPersistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), videoTaskPersistenceTimeout)
}

func videoTaskProviderContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), videoTaskDefaultLifetime)
}

func (s *VideoTaskService) videoTaskAccount(ctx context.Context, accountID int64) (*Account, error) {
	if accountID <= 0 {
		return nil, fmt.Errorf("%w: video task missing account id", ErrVideoTaskAccountUnavailable)
	}
	if s.accountLookup == nil {
		return nil, fmt.Errorf("%w: video task account lookup is required", ErrVideoTaskAccountUnavailable)
	}
	account, err := s.accountLookup.GetByID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("%w: account %d: %v", ErrVideoTaskAccountUnavailable, accountID, err)
	}
	if account == nil {
		return nil, fmt.Errorf("%w: account %d not found", ErrVideoTaskAccountUnavailable, accountID)
	}
	return account, nil
}

func videoTaskGroupID(apiKey *APIKey) (int64, error) {
	if apiKey == nil {
		return 0, errors.New("api key is required")
	}
	if apiKey.Group != nil && apiKey.Group.ID > 0 {
		return apiKey.Group.ID, nil
	}
	if apiKey.GroupID != nil && *apiKey.GroupID > 0 {
		return *apiKey.GroupID, nil
	}
	return 0, errors.New("api key group id is required")
}

func videoTaskRequestedModel(ctx context.Context, fallback string) string {
	if model, ok := RequestedPublicModelFromContext(ctx); ok {
		return model
	}
	return strings.TrimSpace(fallback)
}

func videoTaskCreateMetadata(req *VideoTaskCreateEnvelope, account *Account, requestedModel string, upstreamModel string, idempotencyKey string, adapterName string, endpoint string) map[string]any {
	metadata := map[string]any{}
	if req != nil {
		model := strings.TrimSpace(requestedModel)
		if model == "" {
			model = req.Model
		}
		requestMetadata := make(map[string]any, len(req.Metadata))
		if existing, ok := videoTaskMetadataMap(req.Metadata["request_metadata"]); ok {
			for key, value := range existing {
				requestMetadata[key] = value
			}
		}
		for key, value := range req.Metadata {
			metadata[key] = value
			if key == "request_metadata" {
				continue
			}
			requestMetadata[key] = value
		}
		metadata["request_metadata"] = requestMetadata
		metadata["requested_model"] = model
		metadata["billing_model"] = model
	}
	metadata["upstream_model"] = upstreamModel
	metadata["upstream_base_url"] = videoTaskUpstreamBaseURL(account, adapterName)
	metadata["idempotency_key"] = idempotencyKey
	metadata[VideoTaskEndpointMetadataKey] = normalizeVideoTaskEndpoint(endpoint)
	return metadata
}

func validateVideoTaskIdempotencyReplay(existing *VideoTask, requestHash string, endpoint string, body []byte, allowLegacy bool) error {
	endpoint = normalizeVideoTaskEndpoint(endpoint)
	existingEndpoint := videoTaskMetadataString(existing.Metadata, VideoTaskEndpointMetadataKey)
	if existingEndpoint == "" {
		if allowLegacy && legacyVideoGenerationsRequestHashMatches(existing, endpoint, body) {
			return nil
		}
		existingEndpoint = VideoTaskEndpointVideos
	}
	if normalizeVideoTaskEndpoint(existingEndpoint) != endpoint {
		return fmt.Errorf("%w: idempotency key reused with different endpoint", ErrVideoTaskIdempotencyConflict)
	}
	if existing.RequestHash == requestHash {
		return nil
	}
	return fmt.Errorf("%w: idempotency key reused with different request body", ErrVideoTaskIdempotencyConflict)
}

func legacyVideoGenerationsRequestHashMatches(existing *VideoTask, endpoint string, body []byte) bool {
	if existing == nil || normalizeVideoTaskEndpoint(endpoint) != VideoTaskEndpointVideoGenerations || videoTaskMetadataString(existing.Metadata, VideoTaskEndpointMetadataKey) != "" {
		return false
	}
	adapted, err := adaptLegacyVideoGenerationsCompatBody(body)
	if err != nil {
		return false
	}
	hash := sha256.Sum256(adapted)
	return existing.RequestHash == fmt.Sprintf("%x", hash[:])
}

func normalizeVideoTaskEndpoint(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return VideoTaskEndpointVideos
	}
	return endpoint
}

func videoTaskUpstreamBaseURL(account *Account, adapterName string) string {
	baseURL := openAIVideoDefaultBaseURL
	if account != nil {
		if value := strings.TrimSpace(account.GetCredential("base_url")); value != "" {
			baseURL = value
		}
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if adapterName != VideoAdapterSeedanceAPIV1 {
		baseURL = strings.TrimSuffix(baseURL, "/v1")
	}
	return baseURL
}

func rewriteVideoTaskResponseBody(task *VideoTask) ([]byte, error) {
	if task == nil {
		return nil, ErrVideoTaskNotFound
	}
	// Before upstream acceptance a stored HTTP failure body is exclusively
	// for admin diagnostics. Never replay it as a user's task status payload.
	if len(task.ResponseBody) == 0 || (task.Status == VideoTaskStatusFailed && task.ProviderTaskID == "" && task.SubmittedAt == nil) {
		return videoTaskLocalResponseBody(task)
	}
	return RewriteOpenAIVideoTaskID(task.ResponseBody, task.PublicTaskID)
}

func videoTaskLocalResponseBody(task *VideoTask) ([]byte, error) {
	if task == nil {
		return nil, ErrVideoTaskNotFound
	}
	status := string(task.Status)
	if status == "" {
		status = string(VideoTaskStatusUnknown)
	}
	return json.Marshal(map[string]any{
		"id":     task.PublicTaskID,
		"object": "video",
		"status": status,
	})
}

func isVideoTaskNotFound(err error) bool {
	return err != nil && (errors.Is(err, ErrVideoTaskNotFound) || infraerrors.IsNotFound(err))
}

func videoTaskMetadataString(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	value, _ := metadata[key].(string)
	return strings.TrimSpace(value)
}

// 固定间隔、不退避：任务日志要求近实时地跟上游同步。
const videoTaskPollDelay = 10 * time.Second

func nextVideoPollDelay(int) time.Duration { return videoTaskPollDelay }
