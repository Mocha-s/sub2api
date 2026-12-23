package service

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrCanvasInvalidInput   = infraerrors.BadRequest("INVALID_REQUEST", "invalid Canvas request")
	ErrCanvasInvalidTarget  = infraerrors.BadRequest("INVALID_TARGET_GROUP", "target must be an active concrete standard group")
	ErrCanvasTargetNotFound = infraerrors.NotFound("TARGET_GROUP_NOT_FOUND", "target group not found")
	ErrCanvasNameConflict   = infraerrors.Conflict("GROUP_NAME_CONFLICT", "group name already exists")
	ErrCanvasUserInactive   = infraerrors.Forbidden("USER_INACTIVE", "user is inactive")
	ErrCanvasGroupDisabled  = infraerrors.Forbidden("GROUP_DISABLED", "group is disabled")
	canvasExternalKey       = regexp.MustCompile("^[A-Za-z0-9:._-]{1,128}$")
	canvasCustomKey         = regexp.MustCompile("^sk-[a-fA-F0-9]{64}$")
)

type CanvasGroupInput struct {
	ExternalKey   string `json:"external_key"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	TargetGroupID int64  `json:"target_group_id"`
	Enabled       *bool  `json:"enabled"`
}

type CanvasTargetGroup struct {
	CompositeTargetGroupInfo
	SubscriptionType string `json:"subscription_type"`
	IsExclusive      bool   `json:"is_exclusive"`
	HiddenFromUsers  bool   `json:"hidden_from_users"`
}

type ManagedGroup struct {
	CompositeTargetGroupInfo
	Description               string                     `json:"description"`
	SubscriptionType          string                     `json:"subscription_type"`
	HiddenFromUsers           bool                       `json:"hidden_from_users"`
	ManagedBy                 string                     `json:"managed_by"`
	ExternalKey               *string                    `json:"external_key"`
	DynamicRateBillingEnabled bool                       `json:"dynamic_rate_billing_enabled"`
	TargetGroupIDs            []int64                    `json:"target_group_ids"`
	ActiveTargetCount         int                        `json:"active_target_count"`
	Targets                   []CompositeTargetGroupInfo `json:"targets"`
}

type CanvasGroups struct {
	ManagedGroups []ManagedGroup      `json:"managed_groups"`
	TargetGroups  []CanvasTargetGroup `json:"target_groups"`
}

type CanvasKeyInput struct {
	UserID     int64  `json:"user_id"`
	TeamID     int64  `json:"team_id"`
	GroupID    int64  `json:"group_id"`
	Name       string `json:"name"`
	CustomKey  string `json:"custom_key"`
	Regenerate bool   `json:"regenerate"`
}

type CanvasKey struct {
	ID        int64      `json:"id"`
	UserID    int64      `json:"user_id"`
	TeamID    *int64     `json:"team_id,omitempty"`
	GroupID   *int64     `json:"group_id"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	Source    string     `json:"source"`
	Key       string     `json:"key,omitempty"`
	KeyPrefix string     `json:"key_prefix,omitempty"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type CanvasKeyStatus struct {
	CanvasKey
	UserActive         *bool  `json:"user_active,omitempty"`
	GroupStatus        string `json:"group_status"`
	GroupEligible      bool   `json:"group_eligible"`
	TeamActive         *bool  `json:"team_active,omitempty"`
	TeamPaymentEnabled *bool  `json:"team_payment_enabled,omitempty"`
	MemberActive       *bool  `json:"member_active,omitempty"`
}

type CanvasRepository interface {
	CanvasGroups(ctx context.Context, id int64) (*CanvasGroups, error)
	UpsertCanvasGroup(context.Context, CanvasGroupInput) (*ManagedGroup, error)
	EnsureCanvasKey(ctx context.Context, key *APIKey, regenerate bool, cfg config.CanvasConfig) (*APIKey, error)
}

type CanvasService struct {
	repo CanvasRepository
	keys *APIKeyService
}

func NewCanvasService(repo CanvasRepository, keys *APIKeyService) *CanvasService {
	return &CanvasService{repo: repo, keys: keys}
}

func (s *CanvasService) Groups(ctx context.Context) (*CanvasGroups, error) {
	return s.repo.CanvasGroups(ctx, 0)
}

func (s *CanvasService) Group(ctx context.Context, id int64) (*ManagedGroup, error) {
	if id <= 0 {
		return nil, ErrGroupNotFound
	}
	groups, err := s.repo.CanvasGroups(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(groups.ManagedGroups) == 0 {
		return nil, ErrGroupNotFound
	}
	return &groups.ManagedGroups[0], nil
}

func (s *CanvasService) UpsertGroup(ctx context.Context, in CanvasGroupInput) (*ManagedGroup, error) {
	if !canvasExternalKey.MatchString(in.ExternalKey) || !validCanvasName(in.Name) {
		return nil, ErrCanvasInvalidInput
	}
	if in.TargetGroupID <= 0 {
		return nil, ErrCanvasInvalidTarget
	}
	g, err := s.repo.UpsertCanvasGroup(ctx, in)
	if err != nil {
		return nil, err
	}
	s.keys.InvalidateAuthCacheByGroupID(ctx, g.ID)
	return g, nil
}

func validCanvasName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.RuneCountInString(name) <= 100
}

func (g *Group) CanvasEligible(cfg config.CanvasConfig) bool {
	return g != nil && g.ID > 0 && (g.IsCanvasManaged() || g.ID == cfg.LoginGroupID || g.ID == cfg.FallbackGroupID)
}

func canvasKey(k *APIKey) CanvasKey {
	return CanvasKey{
		ID: k.ID, UserID: k.UserID, TeamID: k.TeamID, GroupID: k.GroupID,
		Name: k.Name, Status: k.Status, Source: k.Source,
		Key: k.Key, KeyPrefix: k.TeamKeyPrefix, ExpiresAt: k.ExpiresAt,
	}
}

func (s *CanvasService) EnsureKey(ctx context.Context, in CanvasKeyInput, team bool) (*CanvasKey, error) {
	if in.UserID <= 0 || in.GroupID <= 0 || !validCanvasName(in.Name) {
		return nil, ErrCanvasInvalidInput
	}
	k := &APIKey{UserID: in.UserID, GroupID: &in.GroupID, Name: in.Name, Status: StatusActive, Source: APIKeySourceCanvas}
	if team {
		if in.TeamID <= 0 || in.CustomKey != "" {
			return nil, ErrCanvasInvalidInput
		}
		k.TeamID = &in.TeamID
		k.TeamKeyPurpose = TeamKeyPurposePayment
		k.Key = issueTeamCredential(k)
	} else {
		if in.TeamID != 0 || in.Regenerate || !canvasCustomKey.MatchString(in.CustomKey) {
			return nil, ErrCanvasInvalidInput
		}
		k.Key = in.CustomKey
	}
	saved, err := s.repo.EnsureCanvasKey(ctx, k, in.Regenerate, s.keys.cfg.Canvas)
	if err != nil {
		return nil, err
	}
	if !team {
		s.keys.InvalidateAuthCacheByKey(ctx, saved.Key)
	}
	out := canvasKey(saved)
	return &out, nil
}

func (s *CanvasService) KeyStatus(ctx context.Context, id, userID, teamID int64) (*CanvasKeyStatus, error) {
	k, err := s.keys.apiKeyRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if k == nil || k.Source != APIKeySourceCanvas || k.UserID != userID || (k.TeamID == nil) != (teamID == 0) ||
		k.TeamID != nil && (*k.TeamID != teamID || !IsTeamPaymentKeyPrefix(k.TeamKeyPrefix)) {
		return nil, ErrAPIKeyNotFound
	}
	eligible := k.Group.CanvasEligible(s.keys.cfg.Canvas)
	if eligible && k.Group != nil && !k.Group.IsCanvasManaged() {
		if k.Group.IsSubscriptionType() {
			if k.TeamID != nil {
				eligible = false
			} else if s.keys.userSubRepo != nil {
				_, subErr := s.keys.userSubRepo.GetActiveByUserIDAndGroupID(ctx, userID, k.Group.ID)
				eligible = subErr == nil
			}
		} else {
			eligible = k.User != nil && k.User.CanBindGroup(k.Group.ID, k.Group.IsExclusive)
		}
	}
	out := &CanvasKeyStatus{CanvasKey: canvasKey(k), GroupStatus: "deleted", GroupEligible: eligible}
	if k.Group != nil {
		out.GroupStatus = k.Group.Status
	}
	active := k.User != nil && k.User.IsActive()
	if k.TeamID == nil {
		out.UserActive = &active
		return out, nil
	}
	out.Key = ""
	out.GroupEligible = out.GroupEligible && k.Group.SubscriptionType == SubscriptionTypeStandard
	team, err := s.keys.teamRepo.GetTeamByID(ctx, teamID)
	if err != nil && !errors.Is(err, ErrTeamNotFound) {
		return nil, err
	}
	member, err := s.keys.teamRepo.GetMember(ctx, teamID, userID)
	if err != nil && !errors.Is(err, ErrTeamNotMember) {
		return nil, err
	}
	teamActive := team != nil && team.Status == TeamStatusActive
	payment := team != nil && team.TeamPaymentEnabled
	memberActive := active && member != nil && member.Status == TeamMemberStatusActive
	out.TeamActive, out.TeamPaymentEnabled, out.MemberActive = &teamActive, &payment, &memberActive
	return out, nil
}
