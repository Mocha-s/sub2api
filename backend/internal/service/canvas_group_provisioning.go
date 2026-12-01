package service

import (
	"context"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	CanvasGroupPurposeLogin    = "canvas-login"
	CanvasGroupPurposeFallback = "canvas-fallback"
)

var (
	ErrCanvasGroupProvisioningPurpose = infraerrors.BadRequest(
		"CANVAS_GROUP_PROVISIONING_PURPOSE_INVALID",
		"canvas group provisioning purpose is invalid",
	)
	ErrCanvasGroupProvisioningUser = infraerrors.BadRequest(
		"CANVAS_GROUP_PROVISIONING_USER_INVALID",
		"canvas group provisioning user ID must be positive",
	)
	ErrCanvasGroupProvisioningResult = infraerrors.InternalServer(
		"CANVAS_GROUP_PROVISIONING_RESULT_INVALID",
		"canvas group provisioning repository returned an invalid result",
	)
)

type CanvasGroupProvisioningResult struct {
	UserID  int64  `json:"user_id"`
	Purpose string `json:"purpose"`
	GroupID int64  `json:"group_id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
}

type CanvasGroupProvisioningRepository interface {
	Ensure(ctx context.Context, userID int64, purpose string) (*CanvasGroupProvisioningResult, error)
}

type CanvasGroupProvisioningService struct {
	repo CanvasGroupProvisioningRepository
}

func NewCanvasGroupProvisioningService(repo CanvasGroupProvisioningRepository) *CanvasGroupProvisioningService {
	return &CanvasGroupProvisioningService{repo: repo}
}

func (s *CanvasGroupProvisioningService) Ensure(ctx context.Context, userID int64, purpose string) (*CanvasGroupProvisioningResult, error) {
	if userID <= 0 {
		return nil, ErrCanvasGroupProvisioningUser
	}
	if purpose != CanvasGroupPurposeLogin && purpose != CanvasGroupPurposeFallback {
		return nil, ErrCanvasGroupProvisioningPurpose
	}

	result, err := s.repo.Ensure(ctx, userID, purpose)
	if err != nil {
		return nil, err
	}
	if result == nil || result.UserID != userID || result.Purpose != purpose || result.GroupID <= 0 || result.Status != "active" {
		return nil, ErrCanvasGroupProvisioningResult
	}
	return result, nil
}
