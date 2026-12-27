package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type audioTaskBillingRetryRepoStub struct{ calls int }

func (*audioTaskBillingRetryRepoStub) CheckAvailability(context.Context) error { return nil }
func (s *audioTaskBillingRetryRepoStub) Create(context.Context, service.AudioTaskBilling) error {
	s.calls++
	if s.calls == 1 {
		return requireAnAudioBillingError{}
	}
	return nil
}
func (*audioTaskBillingRetryRepoStub) GetForAPIKey(context.Context, string, int64) (*service.AudioTaskBilling, error) {
	return nil, service.ErrAudioTaskBillingNotFound
}
func (*audioTaskBillingRetryRepoStub) MarkSettled(context.Context, string, int64) error { return nil }

type requireAnAudioBillingError struct{}

func (requireAnAudioBillingError) Error() string { return "temporary persistence failure" }

type audioTaskBillingContextRepo struct{}

func (audioTaskBillingContextRepo) CheckAvailability(context.Context) error { return nil }
func (audioTaskBillingContextRepo) Create(ctx context.Context, _ service.AudioTaskBilling) error {
	return ctx.Err()
}
func (audioTaskBillingContextRepo) GetForAPIKey(context.Context, string, int64) (*service.AudioTaskBilling, error) {
	return nil, service.ErrAudioTaskBillingNotFound
}
func (audioTaskBillingContextRepo) MarkSettled(context.Context, string, int64) error { return nil }

func TestWriteAudioForwardResultPreservesBinaryResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeAudioForwardResult(context, &service.OpenAIForwardResult{
		AudioStatusCode: http.StatusOK, AudioContentType: "audio/mpeg", AudioResponseBody: []byte{0, 1, 2, 255},
	})
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "audio/mpeg", recorder.Header().Get("Content-Type"))
	require.Equal(t, []byte{0, 1, 2, 255}, recorder.Body.Bytes())
}

func TestAudioPendingTaskDoesNotSettle(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	task := &service.AudioTaskBilling{Mode: "seed_audio_text"}
	for _, status := range []string{"processing", "failed", "cancelled"} {
		result := &service.OpenAIForwardResult{AudioTaskStatus: status, AudioBillingSeconds: 12}
		require.NoError(t, h.settleAudioTask(nil, nil, nil, nil, task, result))
	}
}

func TestAudioTaskUnknownStatusIsNotFailure(t *testing.T) {
	require.False(t, isAudioTaskFailure("processing-later"))
	require.False(t, isAudioTaskSuccess("processing-later"))
	require.True(t, isAudioTaskFailure("failed"))
}

func TestSeedTTSAudioModelIsRejectedUntilUsageContractExists(t *testing.T) {
	require.False(t, audioModelBillingSupported("seed-tts-3.0"))
	require.True(t, audioModelBillingSupported("seed-audio-1.5"))
	require.True(t, audioModelBillingSupported("custom-audio-model"))
}

func TestMissingSeedAudioBillingSecondsReturnsFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeAudioBillingUsageUnavailable(context, &service.OpenAIForwardResult{
		AudioStatusCode: http.StatusOK, AudioContentType: "audio/mpeg", AudioResponseBody: []byte{1, 2, 3},
	})
	require.Equal(t, http.StatusBadGateway, recorder.Code)
	require.Equal(t, "missing-reliable-usage", recorder.Header().Get("X-Sub2API-Audio-Billing-Error"))
}

func TestAudioBillingFailureResponsePreservesUpstreamAudio(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeAudioBillingRetryResult(context, &service.OpenAIForwardResult{
		AudioStatusCode: http.StatusOK, AudioContentType: "audio/mpeg", AudioResponseBody: []byte{1, 2, 3},
	})
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Equal(t, "true", recorder.Header().Get("X-Sub2API-Audio-Billing-Retry"))
	require.Equal(t, []byte{1, 2, 3}, recorder.Body.Bytes())
}

func TestWriteSettledAudioTaskResultSettlesBeforeReturningResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	result := &service.OpenAIForwardResult{
		AudioStatusCode: http.StatusOK, AudioContentType: "audio/mpeg", AudioResponseBody: []byte{1, 2, 3},
	}

	t.Run("successful settlement returns upstream response", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		settled := false
		err := writeSettledAudioTaskResult(context, result, func() error {
			settled = true
			require.Empty(t, recorder.Body.String(), "response must wait for settlement")
			return nil
		})
		require.NoError(t, err)
		require.True(t, settled)
		require.Equal(t, http.StatusOK, recorder.Code)
		require.Equal(t, []byte{1, 2, 3}, recorder.Body.Bytes())
	})

	t.Run("failed settlement returns retry status with result preserved", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		context, _ := gin.CreateTestContext(recorder)
		err := writeSettledAudioTaskResult(context, result, func() error {
			require.Empty(t, recorder.Body.String(), "response must wait for settlement")
			return requireAnAudioBillingError{}
		})
		require.Error(t, err)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
		require.Equal(t, "true", recorder.Header().Get("X-Sub2API-Audio-Billing-Retry"))
		require.Equal(t, []byte{1, 2, 3}, recorder.Body.Bytes())
	})
}

func TestAudioTaskRegistrationFailureDoesNotReturnUnqueryableTaskReceipt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	writeAudioTaskRegistrationUnavailable(context)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Equal(t, "do-not-recreate", recorder.Header().Get("X-Sub2API-Audio-Billing-Recovery"))
	require.NotContains(t, recorder.Body.String(), "task_id")
}

func TestAudioTaskRegistrationRetriesPersistenceBeforeReturningPending(t *testing.T) {
	repo := &audioTaskBillingRetryRepoStub{}
	billing := service.NewAudioTaskBillingService(repo)
	err := createAudioTaskBillingWithRetry(context.Background(), billing, service.AudioTaskBilling{
		TaskID: "task-1", APIKeyID: 1, UserID: 2, GroupID: 3, AccountID: 4, Units: 1, UnitPriceUSD: 1, PricingAt: time.Now(),
	})
	require.NoError(t, err)
	require.Equal(t, 2, repo.calls)
}

func TestAudioTaskRegistrationSurvivesCancelledRequestContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	billing := service.NewAudioTaskBillingService(audioTaskBillingContextRepo{})
	err := createAudioTaskBillingWithRetry(ctx, billing, service.AudioTaskBilling{
		TaskID: "task-1", APIKeyID: 1, UserID: 2, GroupID: 3, AccountID: 4,
		Units: 1, UnitPriceUSD: 1, PricingAt: time.Now(),
	})
	require.NoError(t, err)
}

func TestAudioTaskLookupFailureMapsStorageErrorsToRetryableStatus(t *testing.T) {
	status, code, message := audioTaskLookupFailureResponse(service.ErrAudioTaskBillingStorage)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "api_error", code)
	require.Contains(t, message, "temporarily unavailable")

	status, code, _ = audioTaskLookupFailureResponse(service.ErrAudioTaskBillingNotFound)
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, "invalid_request_error", code)
}

func TestSettleAudioTaskPropagatesBillingFailureForRetry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	groupID := int64(3)
	h := &OpenAIGatewayHandler{}
	err := h.settleAudioTask(context, &service.APIKey{ID: 1, User: &service.User{ID: 7}, GroupID: &groupID}, &service.Account{ID: 9}, nil,
		&service.AudioTaskBilling{TaskID: "task-1", APIKeyID: 1, UserID: 7, GroupID: 3, AccountID: 9, Model: "voice-clone-tts", Mode: "voice_clone", Units: 0.001, UnitPriceUSD: 1},
		&service.OpenAIForwardResult{AudioTaskStatus: "completed", AudioResponseBody: []byte(`{"data":{"status":"completed"}}`), AudioContentType: "audio/mpeg"})
	require.Error(t, err)
}

func TestSettleCompletedSeedTaskWithoutBillingSecondsFailsClosed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	groupID := int64(3)
	h := &OpenAIGatewayHandler{}
	err := h.settleAudioTask(context, &service.APIKey{ID: 1, User: &service.User{ID: 7}, GroupID: &groupID}, &service.Account{ID: 9}, nil,
		&service.AudioTaskBilling{TaskID: "task-1", APIKeyID: 1, UserID: 7, GroupID: 3, AccountID: 9, Model: "seed-audio-1.5", Mode: "seed_audio_text", Units: 0, UnitPriceUSD: 0.02},
		&service.OpenAIForwardResult{AudioTaskStatus: "completed", AudioResponseBody: []byte(`{"data":{"status":"completed","usage":{}}}`)})
	require.ErrorContains(t, err, "no reliable billing_seconds")
}

func TestAudioPollSettlesNormalizedUpstreamFields(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	h := &OpenAIGatewayHandler{}
	task := &service.AudioTaskBilling{Mode: "seed_audio_text", UnitPriceUSD: 0.02}
	result := &service.OpenAIForwardResult{
		AudioTaskStatus: "completed", AudioBillingSeconds: 12,
		AudioResponseBody: []byte(`{"data":{"task":{"status":"completed"}},"usage":{"billing_seconds":12}}`),
	}
	// With no gateway configured, reaching the billing call must return an error.
	require.ErrorContains(t, h.settleAudioTask(c, nil, nil, nil, task, result), "record audio task usage")
}
