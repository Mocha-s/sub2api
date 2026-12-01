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
	ErrCanvasGroupProvisioningPurpose = infraerrors.BadRequest("CANVAS_GROUP_PROVISIONING_PURPOSE_INVALID", "canvas group provisioning purpose is invalid")
	ErrCanvasGroupProvisioningUser    = infraerrors.BadRequest("CANVAS_GROUP_PROVISIONING_USER_INVALID", "canvas group provisioning user ID must be positive")
	ErrCanvasGroupNotConfigured       = infraerrors.ServiceUnavailable("CANVAS_GROUP_NOT_CONFIGURED", "no Canvas group configured for this purpose")
)

type CanvasGroupProvisioningResult struct {
	UserID  int64  `json:"user_id"`
	Purpose string `json:"purpose"`
	GroupID int64  `json:"group_id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
}

// ResolveCanvasGroup 与创建 Key 共用绑定权限校验，目标组由服务端配置决定。
func (s *APIKeyService) ResolveCanvasGroup(ctx context.Context, userID int64, purpose string) (*CanvasGroupProvisioningResult, error) {
	if userID <= 0 {
		return nil, ErrCanvasGroupProvisioningUser
	}
	var groupID int64
	switch purpose {
	case CanvasGroupPurposeLogin:
		groupID = s.cfg.Canvas.LoginGroupID
	case CanvasGroupPurposeFallback:
		groupID = s.cfg.Canvas.FallbackGroupID
	default:
		return nil, ErrCanvasGroupProvisioningPurpose
	}
	if groupID <= 0 {
		return nil, ErrCanvasGroupNotConfigured
	}
	user, err := s.userRepo.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !user.IsActive() {
		return nil, ErrUserNotActive
	}
	group, err := s.groupRepo.GetByIDLite(ctx, groupID)
	if err != nil {
		return nil, err
	}
	if !group.IsActive() || !s.canUserBindGroup(ctx, user, group) {
		return nil, ErrGroupNotAllowed
	}
	return &CanvasGroupProvisioningResult{UserID: userID, Purpose: purpose, GroupID: group.ID, Name: group.Name, Status: group.Status}, nil
}
