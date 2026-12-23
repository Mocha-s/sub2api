package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
)

const (
	teamCredentialPrefix        = "sk-team."
	teamPaymentCredentialPrefix = "sk-team-pay."
	// 个人 Key 的签发前缀可配置，但随机尾部总为十六进制。
	teamCredentialSuffix = "-t"
)

var ErrTeamAPIKeyLimitReached = infraerrors.Forbidden("TEAM_API_KEY_LIMIT_REACHED", "team API key limit reached")

func validTeamCredential(raw string) bool {
	for _, prefix := range []string{teamCredentialPrefix, teamPaymentCredentialPrefix} {
		if secret, ok := strings.CutPrefix(raw, prefix); ok && validKeyEntropy(strings.TrimSuffix(secret, teamCredentialSuffix)) {
			return true
		}
	}
	return false
}

func teamCredentialPurpose(raw string) string {
	if strings.HasPrefix(raw, teamPaymentCredentialPrefix) {
		return TeamKeyPurposePayment
	}
	return ""
}

func validKeyEntropy(secret string) bool {
	if len(secret) != 64 {
		return false
	}
	for _, c := range secret {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func teamCredentialHash(raw string) string {
	h := sha256.Sum256([]byte("sub2api:team-api-key:v1\x00" + raw))
	return hex.EncodeToString(h[:])
}

func issueTeamCredential(k *APIKey) string {
	var entropy [32]byte
	rand.Read(entropy[:])
	prefix := teamCredentialPrefix
	if k.TeamKeyPurpose == TeamKeyPurposePayment {
		prefix = teamPaymentCredentialPrefix
	}
	raw := prefix + hex.EncodeToString(entropy[:]) + teamCredentialSuffix
	k.TeamKeyHash, k.TeamKeyPrefix = teamCredentialHash(raw), raw[:len(prefix)+8]
	return raw
}

func (s *APIKeyService) SetTeamAuthDependencies(repo TeamRepository, settings *SettingService) {
	s.teamRepo, s.teamSettings = repo, settings
}

// ListPlazaPricingTeams 仅列出当前成员可查看团队付款报价的团队。
func (s *APIKeyService) ListPlazaPricingTeams(ctx context.Context, userID int64) ([]TeamSummary, error) {
	if userID <= 0 || s.teamRepo == nil || s.teamSettings == nil || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) {
		return nil, nil
	}
	enabled, err := s.teamSettings.IsTeamsEnabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	teams, err := s.teamRepo.ListTeamsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var eligible []TeamSummary
	for _, team := range teams {
		if team.ID > 0 && team.OwnerUserID > 0 && team.TeamPaymentEnabled &&
			team.Status == TeamStatusActive && team.MyStatus == TeamMemberStatusActive {
			eligible = append(eligible, team)
		}
	}
	return eligible, nil
}

func (s *APIKeyService) authenticateTeamCredential(ctx context.Context, raw string) (*APIKey, error) {
	repo, ok := s.apiKeyRepo.(interface {
		GetByTeamHashForAuth(context.Context, string) (*APIKey, error)
		GetLegacyPersonalKeyForAuth(context.Context, string, string) (*APIKey, error)
	})
	if !ok {
		return nil, ErrAPIKeyNotFound
	}
	hash := teamCredentialHash(raw)
	k, err := repo.GetByTeamHashForAuth(ctx, hash)
	// 团队格式与个人签发格式可能重叠。团队摘要未命中时回落个人行，且不能读写个人缓存。
	if errors.Is(err, ErrAPIKeyNotFound) {
		k, err = repo.GetLegacyPersonalKeyForAuth(ctx, raw, hash)
		if err != nil {
			return nil, err
		}
		if k == nil || k.TeamID != nil || k.User == nil {
			return nil, ErrAPIKeyNotFound
		}
		return s.snapshotToAPIKey(raw, s.snapshotFromAPIKey(ctx, k)), nil
	}
	if err != nil {
		return nil, err
	}
	if k == nil || k.TeamID == nil || *k.TeamID <= 0 || k.UserID <= 0 {
		return nil, ErrAPIKeyNotFound
	}
	if s.teamRepo == nil || s.teamSettings == nil || (s.cfg != nil && s.cfg.RunMode == config.RunModeSimple) {
		return nil, ErrAPIKeyNotFound
	}
	enabled, err := s.teamSettings.IsTeamsEnabled(ctx)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, ErrAPIKeyNotFound
	}
	team, err := s.teamRepo.GetTeamByID(ctx, *k.TeamID)
	if errors.Is(err, ErrTeamNotFound) {
		return nil, ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	if team == nil || team.ID != *k.TeamID || team.OwnerUserID <= 0 || team.Status != TeamStatusActive {
		return nil, ErrAPIKeyNotFound
	}
	if !team.TeamPaymentEnabled {
		return nil, ErrTeamPaymentDisabled
	}
	member, err := s.teamRepo.GetMember(ctx, team.ID, k.UserID)
	if errors.Is(err, ErrTeamNotMember) {
		return nil, ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	if member == nil || member.TeamID != team.ID || member.UserID != k.UserID || member.Status != TeamMemberStatusActive {
		return nil, ErrAPIKeyNotFound
	}
	k.Team, k.TeamMember, k.Key = team, member, raw
	k.TeamKeyHash = hash
	k.TeamKeyPurpose = teamCredentialPurpose(raw)
	s.compileAPIKeyIPRules(k)
	return k, nil
}

type TeamAPIKeyService struct {
	keys  *APIKeyService
	teams *TeamService
}

func (s *TeamAPIKeyService) IsPaymentKey(ctx context.Context, teamID, keyID, callerID int64) bool {
	if s == nil || s.keys == nil || s.keys.apiKeyRepo == nil {
		return false
	}
	k, err := s.keys.apiKeyRepo.GetByID(ctx, keyID)
	return err == nil && k != nil && k.TeamID != nil && *k.TeamID == teamID && k.UserID == callerID && IsTeamPaymentKeyPrefix(k.TeamKeyPrefix)
}

func NewTeamAPIKeyService(keys *APIKeyService, teams *TeamService) *TeamAPIKeyService {
	return &TeamAPIKeyService{keys: keys, teams: teams}
}

type TeamAPIKeyRepository interface {
	ListByTeamID(context.Context, int64, *int64, pagination.PaginationParams, APIKeyListFilters) ([]APIKey, *pagination.PaginationResult, error)
	CreateTeamKey(context.Context, *APIKey) error
	MutateTeamKey(ctx context.Context, teamID, keyID, callerID int64, remove bool, edit func(*APIKey) (APIKeyUpdateFields, error)) error
}

func (s *TeamAPIKeyService) repository() (TeamAPIKeyRepository, error) {
	if s == nil || s.keys == nil || s.teams == nil {
		return nil, ErrServiceUnavailable
	}
	r, ok := s.keys.apiKeyRepo.(TeamAPIKeyRepository)
	if !ok {
		return nil, ErrServiceUnavailable
	}
	return r, nil
}

func (s *TeamAPIKeyService) List(ctx context.Context, teamID, callerID int64, params pagination.PaginationParams, filters APIKeyListFilters) ([]APIKey, *pagination.PaginationResult, error) {
	r, err := s.repository()
	if err != nil {
		return nil, nil, err
	}
	userID, err := s.teams.ResolveTeamUsageScope(ctx, teamID, callerID)
	if err != nil {
		return nil, nil, err
	}
	filters.ExcludeCanvas = true
	keys, page, err := r.ListByTeamID(ctx, teamID, userID, params, filters)
	if err != nil {
		return nil, nil, err
	}
	s.keys.fillCurrentConcurrency(ctx, keys)
	return keys, page, nil
}

func (s *TeamAPIKeyService) Create(ctx context.Context, teamID, callerID int64, req CreateAPIKeyRequest) (*APIKey, error) {
	r, err := s.repository()
	if err != nil {
		return nil, err
	}
	if err := s.teams.ensureEnabled(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Name) == "" || req.CustomKey != nil {
		return nil, ErrTeamInvalidInput
	}
	if req.GroupID == nil || *req.GroupID <= 0 {
		return nil, ErrGroupNotAllowed
	}
	if req.Purpose != "" && req.Purpose != TeamKeyPurposePayment {
		return nil, ErrTeamInvalidInput
	}
	if err := validateCreateAPIKeyRequest(req); err != nil {
		return nil, err
	}
	if err := validateAPIKeyIPRules(req.IPWhitelist, req.IPBlacklist); err != nil {
		return nil, err
	}
	k := newAPIKey(callerID, req)
	k.TeamID = &teamID
	k.TeamKeyPurpose = req.Purpose
	raw := issueTeamCredential(k)
	if err := r.CreateTeamKey(ctx, k); err != nil {
		return nil, err
	}
	k.Key = raw
	return k, nil
}

// Check ownership before consuming a verification challenge. MutateTeamKey checks it again under lock.
func (s *TeamAPIKeyService) AuthorizeRotation(ctx context.Context, teamID, keyID, callerID int64) error {
	if _, err := s.repository(); err != nil {
		return err
	}
	if _, err := s.teams.ResolveTeamUsageScope(ctx, teamID, callerID); err != nil {
		return err
	}
	k, err := s.keys.apiKeyRepo.GetByID(ctx, keyID)
	if err != nil {
		return err
	}
	if k == nil || k.Source == APIKeySourceCanvas || k.TeamID == nil || *k.TeamID != teamID {
		return ErrAPIKeyNotFound
	}
	if k.UserID != callerID || k.Status == StatusAPIKeyDisabled {
		return ErrTeamForbidden
	}
	return nil
}

func (s *TeamAPIKeyService) Update(ctx context.Context, teamID, keyID, callerID int64, req UpdateAPIKeyRequest, rotate bool) (*APIKey, error) {
	r, err := s.repository()
	if err != nil {
		return nil, err
	}
	if err := s.teams.ensureEnabled(ctx); err != nil {
		return nil, err
	}
	if err := validateUpdateAPIKeyRequest(req); err != nil {
		return nil, err
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) == "" || req.Status != nil && *req.Status != StatusActive && *req.Status != "inactive" {
		return nil, ErrTeamInvalidInput
	}
	var key *APIKey
	var raw string
	err = r.MutateTeamKey(ctx, teamID, keyID, callerID, false, func(k *APIKey) (APIKeyUpdateFields, error) {
		if rotate && k.UserID != callerID || k.Status == StatusAPIKeyDisabled && (rotate || req.Status != nil) {
			return APIKeyUpdateFields{}, ErrTeamForbidden
		}
		fields, err := applyAPIKeyUpdate(k, req)
		if err != nil {
			return fields, err
		}
		if rotate {
			raw = issueTeamCredential(k)
			fields.TeamCredential = true
		}
		key = k
		return fields, nil
	})
	if err != nil {
		return nil, err
	}
	if req.ResetRateLimitUsage != nil && *req.ResetRateLimitUsage && s.keys.rateLimitCacheInvalid != nil {
		_ = s.keys.rateLimitCacheInvalid.InvalidateAPIKeyRateLimit(ctx, keyID)
	}
	key.Key = raw
	return key, nil
}

func (s *TeamAPIKeyService) Delete(ctx context.Context, teamID, keyID, callerID int64) error {
	r, err := s.repository()
	if err != nil {
		return err
	}
	if err := s.teams.ensureEnabled(ctx); err != nil {
		return err
	}
	if err := r.MutateTeamKey(ctx, teamID, keyID, callerID, true, nil); err != nil {
		return fmt.Errorf("delete team api key: %w", err)
	}
	s.keys.lastUsedTouchL1.Delete(keyID)
	return nil
}
