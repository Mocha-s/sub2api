package service

import (
	"context"
	"math"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

var (
	ErrTeamMemberQuotaExceeded = infraerrors.TooManyRequests("TEAM_MEMBER_QUOTA_EXCEEDED", "team member quota exhausted")
	ErrTeamBudgetExceeded      = infraerrors.TooManyRequests("TEAM_BUDGET_EXCEEDED", "team budget exhausted")
)

// TeamBillingAdmissionRepository validates the current payer under the same team
// row lock as wallet mutations, then invokes reserve before releasing the lock.
type TeamBillingAdmissionRepository interface {
	CheckTeamBillingAdmission(ctx context.Context, key *APIKey, cost float64, admissionID string, reserve func() (TeamInflightAmounts, error)) error
	GetTeamBalance(ctx context.Context, teamID int64) (float64, error)
	DiscardUnbilledTeamAdmission(ctx context.Context, admissionID string) error
}

type TeamInflightAmounts struct {
	Team   float64
	Member float64
	Key    float64
}

type TeamInflightCache interface {
	GetTeamInflightAmounts(ctx context.Context, teamID, userID, keyID int64) (TeamInflightAmounts, error)
	ReserveTeamInflight(ctx context.Context, teamID, userID, keyID int64, requestID string, amount float64, ttl time.Duration) (TeamInflightAmounts, error)
	ReleaseTeamInflight(ctx context.Context, teamID int64, requestID string) error
	RenewTeamInflight(ctx context.Context, teamID int64, requestID string, ttl time.Duration) (bool, error)
	HasActiveTeamInflightBalance(ctx context.Context, teamID int64) (bool, error)
}

func (s *BillingCacheService) SetTeamBillingAdmission(repo TeamBillingAdmissionRepository) {
	s.teamBillingAdmission = repo
}

// GetTeamBalance reads the authoritative wallet. Callers authorize disclosure.
func (s *BillingCacheService) GetTeamBalance(ctx context.Context, teamID int64) (float64, error) {
	if s == nil || s.teamBillingAdmission == nil {
		return 0, ErrBillingServiceUnavailable
	}
	return s.teamBillingAdmission.GetTeamBalance(ctx, teamID)
}

func (s *BillingCacheService) HasActiveTeamInflightBalance(ctx context.Context, teamID int64) (bool, error) {
	if s != nil {
		if cache, ok := s.cache.(TeamInflightCache); ok {
			return cache.HasActiveTeamInflightBalance(ctx, teamID)
		}
	}
	return false, ErrBillingServiceUnavailable
}

func (s *BillingCacheService) GetTeamInflightAmounts(ctx context.Context, teamID, userID, keyID int64) (TeamInflightAmounts, error) {
	if s != nil {
		if cache, ok := s.cache.(TeamInflightCache); ok {
			return cache.GetTeamInflightAmounts(ctx, teamID, userID, keyID)
		}
	}
	return TeamInflightAmounts{}, ErrBillingServiceUnavailable
}

// IsTeamRequest identifies a reservation that must survive usage worker overflow.
func (r *InflightReservation) IsTeamRequest() bool {
	return r != nil && r.teamCache != nil
}

// ReserveTeamRequest records every admitted team request, including unpriced
// requests. Callers hand the lease to usage workers with WithInflightReservation.
func (s *BillingCacheService) ReserveTeamRequest(ctx context.Context, apiKey *APIKey, estimate float64) (*InflightReservation, error) {
	if s == nil || s.teamBillingAdmission == nil {
		return nil, ErrBillingServiceUnavailable
	}
	if apiKey == nil || valueOrZero(apiKey.TeamID) <= 0 || apiKey.UserID <= 0 || apiKey.ID <= 0 || estimate < 0 || math.IsNaN(estimate) || math.IsInf(estimate, 0) {
		return nil, ErrTeamForbidden
	}
	if s.cfg != nil && s.cfg.RunMode == config.RunModeSimple {
		return nil, ErrTeamsDisabled
	}
	cache, ok := s.cache.(TeamInflightCache)
	if !ok {
		return nil, ErrBillingServiceUnavailable
	}
	teamID := *apiKey.TeamID
	ttl := defaultInflightReservationTTL
	if s.cfg != nil && s.cfg.Billing.InflightReservation.TTLSeconds > 0 {
		ttl = time.Duration(s.cfg.Billing.InflightReservation.TTLSeconds) * time.Second
	}
	estimate = QuantizeUsageBillingAmount(estimate)
	r := &InflightReservation{teamCache: cache, teamRepo: s.teamBillingAdmission, teamID: teamID, teamKeyID: apiKey.ID, userID: apiKey.UserID, requestID: uuid.NewString(), amount: estimate, ttl: ttl}
	attempted := false
	reserveCtx, cancel := context.WithTimeout(ctx, inflightReservationReserveTimeout)
	defer cancel()
	err := s.teamBillingAdmission.CheckTeamBillingAdmission(reserveCtx, apiKey, estimate, r.requestID, func() (TeamInflightAmounts, error) {
		attempted = true
		pending, err := cache.ReserveTeamInflight(reserveCtx, teamID, apiKey.UserID, apiKey.ID, r.requestID, estimate, ttl)
		if err != nil {
			return TeamInflightAmounts{}, ErrBillingServiceUnavailable.WithCause(err)
		}
		return pending, nil
	})
	if err != nil {
		if attempted {
			r.Release()
		}
		return nil, err
	}
	r.refs.Store(1)
	r.startRenewal(nil)
	return r, nil
}
