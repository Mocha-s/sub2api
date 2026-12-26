package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

var (
	ErrAudioTaskBillingNotFound = errors.New("audio task billing record not found")
	ErrAudioTaskBillingConflict = errors.New("audio task billing id conflicts with another request")
	ErrAudioTaskBillingStorage  = errors.New("audio task billing storage unavailable")
)

type AudioTaskBilling struct {
	TaskID, Model, Mode, Tier, RequestPayloadHash, QuotaPlatform string
	APIKeyID, UserID, GroupID, AccountID, SubscriptionID         int64
	BillingType                                                  int8
	Units, UnitPriceUSD, RateMultiplier                          float64
	PricingAt                                                    time.Time
	Settled                                                      bool
}

type AudioTaskBillingRepository interface {
	CheckAvailability(context.Context) error
	Create(context.Context, AudioTaskBilling) error
	GetForAPIKey(context.Context, string, int64) (*AudioTaskBilling, error)
	MarkSettled(context.Context, string, int64) error
}

type AudioTaskBillingService struct {
	repo  AudioTaskBillingRepository
	cache GatewayCache
}

func NewAudioTaskBillingService(repo AudioTaskBillingRepository, caches ...GatewayCache) *AudioTaskBillingService {
	s := &AudioTaskBillingService{repo: repo}
	if len(caches) > 0 {
		s.cache = caches[0]
	}
	return s
}

func (s *AudioTaskBillingService) Create(ctx context.Context, task AudioTaskBilling) error {
	if s == nil || s.repo == nil || strings.TrimSpace(task.TaskID) == "" || task.APIKeyID <= 0 || task.UserID <= 0 || task.GroupID <= 0 || task.AccountID <= 0 || task.UnitPriceUSD < 0 || task.Units < 0 || math.IsNaN(task.UnitPriceUSD) || math.IsInf(task.UnitPriceUSD, 0) || math.IsNaN(task.Units) || math.IsInf(task.Units, 0) || task.PricingAt.IsZero() {
		return errors.New("audio task billing metadata is incomplete")
	}
	if err := s.repo.Create(ctx, task); err == nil {
		return nil
	} else if errors.Is(err, ErrAudioTaskBillingConflict) {
		return err
	} else if cacheErr := s.saveFallback(ctx, task); cacheErr != nil {
		return errors.Join(err, cacheErr)
	}
	return nil
}

// CheckRecoveryAvailability is called before an upstream task is created. A
// single durable or shared recovery store is enough to bind and later query it.
func (s *AudioTaskBillingService) CheckRecoveryAvailability(ctx context.Context) error {
	if s == nil {
		return errors.New("audio task billing service is unavailable")
	}
	var dbErr, cacheErr error
	if s.repo == nil {
		dbErr = errors.New("audio task billing repository is unavailable")
	} else {
		dbErr = s.repo.CheckAvailability(ctx)
	}
	if dbErr == nil {
		return nil
	}
	if s.cache != nil {
		_, cacheErr = s.cache.GetGrokVideoPendingBilling(ctx, "audio_task_recovery_probe")
	}
	if cacheErr == nil && s.cache != nil {
		return nil
	}
	return errors.Join(dbErr, cacheErr)
}

func (s *AudioTaskBillingService) GetForAPIKey(ctx context.Context, taskID string, apiKeyID int64) (*AudioTaskBilling, error) {
	if s == nil || s.repo == nil {
		return nil, ErrAudioTaskBillingStorage
	}
	task, dbErr := s.repo.GetForAPIKey(ctx, strings.TrimSpace(taskID), apiKeyID)
	if dbErr == nil {
		return task, nil
	}
	fallback, fallbackErr := s.getFallback(ctx, strings.TrimSpace(taskID), apiKeyID)
	if fallbackErr == nil {
		return fallback, nil
	}
	if errors.Is(dbErr, ErrAudioTaskBillingNotFound) {
		if !errors.Is(fallbackErr, ErrAudioTaskBillingNotFound) {
			return nil, errors.Join(ErrAudioTaskBillingStorage, fallbackErr)
		}
		return nil, ErrAudioTaskBillingNotFound
	}
	if errors.Is(fallbackErr, ErrAudioTaskBillingNotFound) {
		return nil, errors.Join(ErrAudioTaskBillingStorage, dbErr)
	}
	return nil, errors.Join(ErrAudioTaskBillingStorage, dbErr, fallbackErr)
}

func (s *AudioTaskBillingService) MarkSettled(ctx context.Context, taskID string, apiKeyID int64) error {
	if s == nil || s.repo == nil {
		return errors.New("audio task billing repository is unavailable")
	}
	err := s.repo.MarkSettled(ctx, strings.TrimSpace(taskID), apiKeyID)
	if err == nil || s.cache == nil {
		return err
	}
	task, fallbackErr := s.getFallback(ctx, strings.TrimSpace(taskID), apiKeyID)
	if fallbackErr != nil {
		return errors.Join(err, fallbackErr)
	}
	task.Settled = true
	return s.saveFallback(ctx, *task)
}

func (s *AudioTaskBillingService) saveFallback(ctx context.Context, task AudioTaskBilling) error {
	if s == nil || s.cache == nil {
		return errors.New("audio task recovery cache is unavailable")
	}
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	return s.cache.SetGrokVideoPendingBilling(ctx, audioTaskFallbackKey(task.TaskID, task.APIKeyID), payload, MediaRetention)
}

func (s *AudioTaskBillingService) getFallback(ctx context.Context, taskID string, apiKeyID int64) (*AudioTaskBilling, error) {
	if s == nil || s.cache == nil {
		return nil, ErrAudioTaskBillingNotFound
	}
	payload, err := s.cache.GetGrokVideoPendingBilling(ctx, audioTaskFallbackKey(taskID, apiKeyID))
	if err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, ErrAudioTaskBillingNotFound
	}
	var task AudioTaskBilling
	if err := json.Unmarshal(payload, &task); err != nil {
		return nil, err
	}
	if task.TaskID != taskID || task.APIKeyID != apiKeyID {
		return nil, ErrAudioTaskBillingNotFound
	}
	return &task, nil
}

func audioTaskFallbackKey(taskID string, apiKeyID int64) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(taskID)))
	return "audio-task:" + hex.EncodeToString(digest[:]) + ":" + strconv.FormatInt(apiKeyID, 10)
}
