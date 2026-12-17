package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

var (
	ErrMidjourneyNativeTaskBindingNotFound = errors.New("Midjourney task binding not found")
	ErrMidjourneyNativeTaskBindingConflict = errors.New("Midjourney task binding conflicts with an existing owner")
)

type MidjourneyNativeTaskBindingRepository interface {
	SaveMidjourneyNativeTaskBinding(ctx context.Context, taskID string, groupID, userID, apiKeyID, accountID int64, expiresAt time.Time) error
	GetMidjourneyNativeTaskAccountID(ctx context.Context, taskID string, groupID, userID, apiKeyID int64) (int64, error)
}

func (s *OpenAIGatewayService) SetMidjourneyNativeTaskBindingRepository(repo MidjourneyNativeTaskBindingRepository) {
	if s != nil {
		s.midjourneyNativeTaskBindingRepo = repo
	}
}

func (s *OpenAIGatewayService) midjourneyNativeTaskBindingTTL() time.Duration {
	ttl := MediaRetention
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds > 0 {
		if sticky := time.Duration(s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds) * time.Second; sticky > ttl {
			ttl = sticky
		}
	}
	return ttl
}

func (s *OpenAIGatewayService) BindMidjourneyNativeTaskAccount(
	ctx context.Context,
	groupID *int64,
	taskID string,
	userID, apiKeyID, accountID int64,
) error {
	if s == nil {
		return errors.New("Midjourney task binding service is unavailable")
	}
	cacheKey := s.openAISessionCacheKey(MidjourneyNativeTaskSessionHash(taskID, userID, apiKeyID))
	if cacheKey == "" || accountID <= 0 {
		return fmt.Errorf("Midjourney task binding is invalid")
	}
	ttl := s.midjourneyNativeTaskBindingTTL()
	group := derefGroupID(groupID)
	persistErr := errors.New("durable Midjourney task binding repository is unavailable")
	if s.midjourneyNativeTaskBindingRepo != nil {
		persistErr = s.midjourneyNativeTaskBindingRepo.SaveMidjourneyNativeTaskBinding(ctx, taskID, group, userID, apiKeyID, accountID, time.Now().Add(ttl))
		if errors.Is(persistErr, ErrMidjourneyNativeTaskBindingConflict) {
			return persistErr
		}
		if persistErr == nil {
			if s.cache != nil {
				if err := s.cache.SetSessionAccountID(ctx, group, cacheKey, accountID, ttl); err != nil {
					logger.L().Warn("midjourney_native.binding_cache_warm_failed", zap.String("task_id", taskID), zap.Error(err))
				}
			}
			return nil
		}
	}
	if s.cache != nil {
		if err := s.cache.SetSessionAccountID(ctx, group, cacheKey, accountID, ttl); err != nil {
			return errors.Join(fmt.Errorf("persist Midjourney task binding: %w", persistErr), fmt.Errorf("cache Midjourney task binding: %w", err))
		}
		logger.L().Warn("midjourney_native.binding_cache_only_after_persist_failure", zap.String("task_id", taskID), zap.Error(persistErr))
	}
	return fmt.Errorf("persist Midjourney task binding: %w", persistErr)
}

func (s *OpenAIGatewayService) ResolveMidjourneyNativeTaskAccount(
	ctx context.Context,
	groupID *int64,
	taskID string,
	userID, apiKeyID int64,
) (int64, error) {
	if s == nil {
		return 0, errors.New("Midjourney task binding service is unavailable")
	}
	cacheKey := s.openAISessionCacheKey(MidjourneyNativeTaskSessionHash(taskID, userID, apiKeyID))
	if cacheKey == "" {
		return 0, fmt.Errorf("Midjourney task binding is invalid")
	}
	group := derefGroupID(groupID)
	if s.cache != nil {
		if accountID, err := s.cache.GetSessionAccountID(ctx, group, cacheKey); err == nil && accountID > 0 {
			return accountID, nil
		}
	}
	if s.midjourneyNativeTaskBindingRepo == nil {
		if s.cache == nil {
			return 0, errors.New("Midjourney task binding storage is unavailable")
		}
		return s.cache.GetSessionAccountID(ctx, group, cacheKey)
	}
	accountID, err := s.midjourneyNativeTaskBindingRepo.GetMidjourneyNativeTaskAccountID(ctx, taskID, group, userID, apiKeyID)
	if err != nil {
		return 0, err
	}
	if accountID <= 0 {
		return 0, ErrMidjourneyNativeTaskBindingNotFound
	}
	if s.cache != nil {
		_ = s.cache.SetSessionAccountID(ctx, group, cacheKey, accountID, s.midjourneyNativeTaskBindingTTL())
	}
	return accountID, nil
}
