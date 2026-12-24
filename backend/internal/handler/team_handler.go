package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

const teamSensitiveBodyMaxBytes = 16 << 10

type TeamHandler struct {
	teamService    *service.TeamService
	usageService   *service.UsageService
	userService    *service.UserService
	totpService    *service.TotpService
	passkeyService *service.PasskeyService
}

func NewTeamHandler(teams *service.TeamService, usage *service.UsageService, users *service.UserService, totp *service.TotpService, passkeys *service.PasskeyService) *TeamHandler {
	return &TeamHandler{teamService: teams, usageService: usage, userService: users, totpService: totp, passkeyService: passkeys}
}

func isTeamMachineAuth(c *gin.Context) bool {
	_, hasAPIKey := middleware2.GetAPIKeyFromContext(c)
	method := c.GetString("auth_method")
	return hasAPIKey || (method != "" && method != service.AuditAuthMethodJWT)
}

func requireInteractiveTeamCaller(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "private, no-store")
	if isTeamMachineAuth(c) {
		response.ErrorFrom(c, infraerrors.Forbidden("PERSONAL_API_KEY_FORBIDDEN", "API keys cannot access team endpoints"))
		return 0, false
	}
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return 0, false
	}
	return subject.UserID, true
}

func (h *TeamHandler) requireInteractiveUser(c *gin.Context) (int64, bool) {
	id, ok := requireInteractiveTeamCaller(c)
	if ok && (h == nil || h.teamService == nil) {
		response.ErrorFrom(c, service.ErrServiceUnavailable)
		return 0, false
	}
	return id, ok
}

func parseTeamPathID(c *gin.Context, param string) (int64, bool) {
	id, err := strconv.ParseInt(c.Param(param), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid "+param)
		return 0, false
	}
	return id, true
}

type teamVerificationRequest struct {
	Method              string          `json:"method"`
	Password            string          `json:"password"`
	TOTPCode            string          `json:"totp_code"`
	PasskeySessionToken string          `json:"passkey_session_token"`
	Credential          json.RawMessage `json:"credential"`
}

func bindTeamSensitiveBody(c *gin.Context, req any, allowEmpty bool) bool {
	reader := c.Request.Body
	if reader == nil {
		reader = http.NoBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, reader, teamSensitiveBodyMaxBytes))
	if err == nil && len(body) == 0 && allowEmpty {
		return true
	}
	body = bytes.TrimSpace(body)
	if err != nil || len(body) == 0 || body[0] != '{' || json.Unmarshal(body, req) != nil || binding.Validator.ValidateStruct(req) != nil {
		response.BadRequest(c, "Invalid request parameters")
		return false
	}
	return true
}

func (h *TeamHandler) requireSensitiveVerification(c *gin.Context, userID int64, proof *teamVerificationRequest, passwordFallback string) bool {
	return !response.ErrorFrom(c, h.verifySensitiveTeamCaller(c, userID, proof, passwordFallback))
}

func (h *TeamHandler) verifySensitiveTeamCaller(c *gin.Context, userID int64, proof *teamVerificationRequest, passwordFallback string) error {
	ctx := c.Request.Context()
	if h.userService == nil || h.totpService == nil || h.passkeyService == nil {
		return service.ErrServiceUnavailable
	}
	user, err := h.userService.GetByID(ctx, userID)
	if err != nil || user == nil {
		return service.ErrServiceUnavailable.WithCause(err)
	}
	if !user.IsActive() {
		return service.ErrUserNotActive
	}

	method := ""
	if proof != nil {
		method = strings.ToLower(strings.TrimSpace(proof.Method))
	} else if passwordFallback != "" {
		method = "password"
		proof = &teamVerificationRequest{Password: passwordFallback}
	}
	switch method {
	case "", "password":
		if method == "" && proof != nil {
			return infraerrors.BadRequest("VERIFY_INVALID_METHOD", "Invalid verification method")
		}
		if user.TotpEnabled {
			// Legacy per-user grants can span multiple JWTs.
			sid := c.GetString(middleware2.ContextKeySessionID)
			if sid == "" {
				return infraerrors.Forbidden("STEP_UP_SESSION_REQUIRED", "Sign in again or verify directly with a second factor")
			}
			granted, err := h.totpService.HasStepUpGrant(ctx, userID, sid)
			if err != nil {
				return infraerrors.ServiceUnavailable("STEP_UP_UNAVAILABLE", "Step-up verification service unavailable").WithCause(err)
			}
			if !granted {
				return infraerrors.Forbidden("STEP_UP_REQUIRED", "Recent two-factor verification is required")
			}
			if proof == nil {
				return nil
			}
		} else {
			if proof == nil {
				return infraerrors.Forbidden("VERIFY_REQUIRED", "Verify your identity to continue")
			}
			if h.passkeyService.Enabled() {
				keys, err := h.passkeyService.List(ctx, userID)
				if err != nil {
					return err
				}
				if len(keys) > 0 {
					return infraerrors.Forbidden("VERIFY_REQUIRED", "Verify with your passkey to continue")
				}
			}
		}
		if strings.TrimSpace(proof.Password) == "" {
			return service.ErrPasswordRequired
		}
		if !user.CheckPassword(proof.Password) {
			return service.ErrPasswordIncorrect
		}
		return nil
	case "totp":
		code := strings.TrimSpace(proof.TOTPCode)
		if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
			return service.ErrTotpInvalidCode
		}
		return h.totpService.VerifyCode(ctx, userID, code)
	case "passkey":
		token := strings.TrimSpace(proof.PasskeySessionToken)
		credential := bytes.TrimSpace(proof.Credential)
		if token == "" || len(credential) == 0 || credential[0] != '{' {
			return service.ErrPasskeySession
		}
		// FinishLogin consumes the challenge and requires WebAuthn user verification.
		verified, err := h.passkeyService.FinishLogin(ctx, token, cloneRequestWithJSON(c.Request, credential))
		if err != nil {
			return err
		}
		if verified == nil || verified.ID != userID {
			return service.ErrPasskeyVerify
		}
		return nil
	default:
		return infraerrors.BadRequest("VERIFY_INVALID_METHOD", "Invalid verification method")
	}
}

// ListMyTeams handles GET /api/v1/teams
func (h *TeamHandler) ListMyTeams(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teams, err := h.teamService.ListMyTeams(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": teams})
}

// CreateTeam handles POST /api/v1/teams
func (h *TeamHandler) CreateTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	var req service.CreateTeamRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	detail, err := h.teamService.CreateTeam(c.Request.Context(), userID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

// GetTeamDetail handles GET /api/v1/teams/:id
func (h *TeamHandler) GetTeamDetail(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	detail, err := h.teamService.GetTeamDetail(c.Request.Context(), teamID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

// UpdateTeam handles PATCH /api/v1/teams/:id
func (h *TeamHandler) UpdateTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req service.UpdateTeamRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	updated, err := h.teamService.UpdateTeam(c.Request.Context(), teamID, userID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

type dissolveTeamRequest struct {
	Password     string                   `json:"password"`
	Verification *teamVerificationRequest `json:"verification"`
}

// DissolveTeam handles DELETE /api/v1/teams/:id
func (h *TeamHandler) DissolveTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req dissolveTeamRequest
	if !bindTeamSensitiveBody(c, &req, true) {
		return
	}
	if !h.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
		return
	}
	res, err := h.teamService.DissolveTeam(c.Request.Context(), teamID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

type teamWalletTransferRequest struct {
	Amount       float64                  `json:"amount" binding:"required"`
	RefID        string                   `json:"ref_id"`
	Note         string                   `json:"note"`
	Password     string                   `json:"password"`
	Verification *teamVerificationRequest `json:"verification"`
}

// DepositToTeam handles POST /api/v1/teams/:id/wallet/deposit
func (h *TeamHandler) DepositToTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req teamWalletTransferRequest
	if !bindTeamSensitiveBody(c, &req, false) {
		return
	}
	if !h.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
		return
	}
	res, err := h.teamService.DepositToTeam(c.Request.Context(), teamID, userID, req.Amount, req.RefID, req.Note)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// WithdrawFromTeam handles POST /api/v1/teams/:id/wallet/withdraw
func (h *TeamHandler) WithdrawFromTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req teamWalletTransferRequest
	if !bindTeamSensitiveBody(c, &req, false) {
		return
	}
	if !h.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
		return
	}
	res, err := h.teamService.WithdrawFromTeam(c.Request.Context(), teamID, userID, req.Amount, req.RefID, req.Note)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ListWalletLedger handles GET /api/v1/teams/:id/wallet/ledger
func (h *TeamHandler) ListWalletLedger(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	page, pageSize := response.ParsePagination(c)
	items, pageRes, err := h.teamService.ListWalletLedger(c.Request.Context(), teamID, userID, pagination.PaginationParams{
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, pageRes.Total, pageRes.Page, pageRes.PageSize)
}

// ListMembers handles GET /api/v1/teams/:id/members
func (h *TeamHandler) ListMembers(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	members, err := h.teamService.ListMembers(c.Request.Context(), teamID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": members})
}

// UpdateMember handles PATCH /api/v1/teams/:id/members/:user_id
func (h *TeamHandler) UpdateMember(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	targetUserID, ok := parseTeamPathID(c, "user_id")
	if !ok {
		return
	}
	var req service.UpdateTeamMemberRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	updated, err := h.teamService.UpdateMember(c.Request.Context(), teamID, userID, targetUserID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

// ResetMemberQuota handles POST /api/v1/teams/:id/members/:user_id/reset-quota
func (h *TeamHandler) ResetMemberQuota(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	targetUserID, ok := parseTeamPathID(c, "user_id")
	if !ok {
		return
	}
	updated, err := h.teamService.ResetMemberQuota(c.Request.Context(), teamID, userID, targetUserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

// RemoveMember handles DELETE /api/v1/teams/:id/members/:user_id
func (h *TeamHandler) RemoveMember(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	targetUserID, ok := parseTeamPathID(c, "user_id")
	if !ok {
		return
	}
	if err := h.teamService.RemoveMember(c.Request.Context(), teamID, userID, targetUserID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"message": "Member removed"})
}

// LeaveTeam handles POST /api/v1/teams/:id/leave
func (h *TeamHandler) LeaveTeam(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	if err := h.teamService.LeaveTeam(c.Request.Context(), teamID, userID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"message": "Left team successfully"})
}

type transferOwnershipRequest struct {
	TargetUserID int64                    `json:"target_user_id" binding:"gt=0"`
	Password     string                   `json:"password"`
	Verification *teamVerificationRequest `json:"verification"`
}

// TransferOwnership handles POST /api/v1/teams/:id/transfer-ownership
func (h *TeamHandler) TransferOwnership(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req transferOwnershipRequest
	if !bindTeamSensitiveBody(c, &req, false) {
		return
	}
	if !h.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
		return
	}
	updated, err := h.teamService.TransferOwnership(c.Request.Context(), teamID, userID, req.TargetUserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

// ListTeamInvitations handles GET /api/v1/teams/:id/invitations
func (h *TeamHandler) ListTeamInvitations(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	page, pageSize := response.ParsePagination(c)
	items, pageRes, err := h.teamService.ListTeamInvitations(c.Request.Context(), teamID, userID, pagination.PaginationParams{
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, pageRes.Total, pageRes.Page, pageRes.PageSize)
}

// CreateInvitation handles POST /api/v1/teams/:id/invitations
func (h *TeamHandler) CreateInvitation(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	var req service.CreateTeamInvitationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	created, err := h.teamService.CreateInvitation(c.Request.Context(), teamID, userID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, created)
}

// RevokeInvitation handles DELETE /api/v1/teams/:id/invitations/:invite_id
func (h *TeamHandler) RevokeInvitation(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	inviteID, ok := parseTeamPathID(c, "invite_id")
	if !ok {
		return
	}
	if err := h.teamService.RevokeInvitation(c.Request.Context(), teamID, userID, inviteID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"message": "Invitation revoked"})
}

// ListMyInvitations handles GET /api/v1/teams/invitations/mine
func (h *TeamHandler) ListMyInvitations(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	items, err := h.teamService.ListMyInvitations(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": items})
}

// GetInvitationPreview handles GET /api/v1/teams/invitations/preview?token=...
func (h *TeamHandler) GetInvitationPreview(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	c.Header("Referrer-Policy", "no-referrer")
	if isTeamMachineAuth(c) {
		response.ErrorFrom(c, infraerrors.Forbidden(
			"PERSONAL_API_KEY_FORBIDDEN",
			"API keys cannot access team endpoints",
		))
		return
	}
	if h == nil || h.teamService == nil {
		response.ErrorFrom(c, service.ErrServiceUnavailable)
		return
	}
	var viewerUserID int64
	if subject, ok := middleware2.GetAuthSubjectFromContext(c); ok && subject.UserID > 0 {
		viewerUserID = subject.UserID
	}
	token := strings.TrimSpace(c.Query("token"))
	if token == "" {
		response.BadRequest(c, "Invitation token is required")
		return
	}
	preview, err := h.teamService.GetInvitationPreview(c.Request.Context(), token, viewerUserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, preview)
}

type acceptInvitationRequest struct {
	Token string `json:"token" binding:"required"`
}

// AcceptInvitation handles POST /api/v1/teams/invitations/accept
func (h *TeamHandler) AcceptInvitation(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	var req acceptInvitationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invitation token is required")
		return
	}
	member, err := h.teamService.AcceptInvitationByToken(c.Request.Context(), req.Token, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, member)
}

// AcceptInvitationByID handles POST /api/v1/teams/invitations/:invite_id/accept
func (h *TeamHandler) AcceptInvitationByID(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	inviteID, ok := parseTeamPathID(c, "invite_id")
	if !ok {
		return
	}
	member, err := h.teamService.AcceptInvitationByID(c.Request.Context(), inviteID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, member)
}

// DeclineInvitation handles POST /api/v1/teams/invitations/:invite_id/decline
func (h *TeamHandler) DeclineInvitation(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	inviteID, ok := parseTeamPathID(c, "invite_id")
	if !ok {
		return
	}
	if err := h.teamService.DeclineInvitation(c.Request.Context(), inviteID, userID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"message": "Invitation declined"})
}

func parseTeamUsageDates(c *gin.Context) (time.Time, time.Time, bool) {
	var startDate, endDate time.Time
	if raw := strings.TrimSpace(c.Query("start_date")); raw != "" {
		parsed, err := time.Parse("2006-01-02", raw)
		if err != nil {
			response.BadRequest(c, "Invalid start_date; expected YYYY-MM-DD")
			return time.Time{}, time.Time{}, false
		}
		startDate = parsed
	}
	if raw := strings.TrimSpace(c.Query("end_date")); raw != "" {
		parsed, err := time.Parse("2006-01-02", raw)
		if err != nil {
			response.BadRequest(c, "Invalid end_date; expected YYYY-MM-DD")
			return time.Time{}, time.Time{}, false
		}
		endDate = parsed
	}
	return startDate, endDate, true
}

// GetTeamUsageSummary handles GET /api/v1/teams/:id/usage/summary
func (h *TeamHandler) GetTeamUsageSummary(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	startDate, endDate, ok := parseTeamUsageDates(c)
	if !ok {
		return
	}
	summary, err := h.teamService.GetTeamUsageSummary(c.Request.Context(), teamID, userID, startDate, endDate)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, summary)
}

// GetTeamMemberUsageBreakdown handles GET /api/v1/teams/:id/usage/members
func (h *TeamHandler) GetTeamMemberUsageBreakdown(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	startDate, endDate, ok := parseTeamUsageDates(c)
	if !ok {
		return
	}
	items, err := h.teamService.GetTeamMemberUsageBreakdown(c.Request.Context(), teamID, userID, startDate, endDate)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": items})
}

// GetTeamUsage handles GET /api/v1/teams/:id/usage
func (h *TeamHandler) GetTeamUsage(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	if h.usageService == nil {
		response.InternalError(c, "Usage service unavailable")
		return
	}

	onlyUserID, err := h.teamService.ResolveTeamUsageScope(c.Request.Context(), teamID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	query, queryErr := url.ParseQuery(c.Request.URL.RawQuery)
	ref, valid := service.ParseStudioChargeRef(query["studio_charge_ref"])
	if queryErr != nil || !valid {
		response.BadRequest(c, "Check the query encoding and send studio_charge_ref at most once, using 1–128 ASCII letters, digits, dots, underscores or hyphens.")
		return
	}
	var filterUserID int64
	if rawUID := strings.TrimSpace(c.Query("user_id")); rawUID != "" {
		uid, err := strconv.ParseInt(rawUID, 10, 64)
		if err != nil || uid <= 0 {
			response.BadRequest(c, "Invalid user_id")
			return
		}
		if onlyUserID != nil && uid != *onlyUserID {
			response.Forbidden(c, "Members can only view their own team usage")
			return
		}
		// The team predicate already scopes history, including users who have left.
		filterUserID = uid
	}
	if onlyUserID != nil {
		filterUserID = *onlyUserID
	}

	var apiKeyID int64
	if rawKeyID := strings.TrimSpace(c.Query("api_key_id")); rawKeyID != "" {
		kid, err := strconv.ParseInt(rawKeyID, 10, 64)
		if err != nil || kid <= 0 {
			response.BadRequest(c, "Invalid api_key_id")
			return
		}
		apiKeyID = kid
	}

	var groupID int64
	if rawGroupID := strings.TrimSpace(c.Query("group_id")); rawGroupID != "" {
		gid, err := strconv.ParseInt(rawGroupID, 10, 64)
		if err != nil || gid <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		groupID = gid
	}
	if response.ErrorFrom(c, h.usageService.ValidateUserFilters(c.Request.Context(), groupID, apiKeyID)) {
		return
	}

	var requestType *int16
	var stream *bool
	if rtStr := strings.TrimSpace(c.Query("request_type")); rtStr != "" {
		parsed, err := service.ParseUsageRequestType(rtStr)
		if err != nil {
			response.BadRequest(c, err.Error())
			return
		}
		val := int16(parsed)
		requestType = &val
	} else if streamStr := strings.TrimSpace(c.Query("stream")); streamStr != "" {
		val, err := strconv.ParseBool(streamStr)
		if err != nil {
			response.BadRequest(c, "Invalid stream value, use true or false")
			return
		}
		stream = &val
	}

	userTZ := strings.TrimSpace(c.Query("timezone"))
	var startPtr, endPtr *time.Time
	if s := strings.TrimSpace(c.Query("start_date")); s != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", s, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid start_date format, use YYYY-MM-DD")
			return
		}
		startPtr = &t
	}
	if e := strings.TrimSpace(c.Query("end_date")); e != "" {
		t, err := timezone.ParseInUserLocation("2006-01-02", e, userTZ)
		if err != nil {
			response.BadRequest(c, "Invalid end_date format, use YYYY-MM-DD")
			return
		}
		end := t.AddDate(0, 0, 1)
		endPtr = &end
	}

	if startPtr != nil && endPtr != nil && !startPtr.Before(*endPtr) {
		response.BadRequest(c, "start_date must not be after end_date")
		return
	}

	page, pageSize := response.ParsePagination(c)
	sortBy := strings.ToLower(strings.TrimSpace(c.DefaultQuery("sort_by", "created_at")))
	if sortBy != "created_at" && sortBy != "model" {
		sortBy = "created_at"
	}
	params := pagination.PaginationParams{
		Page:      page,
		PageSize:  pageSize,
		SortBy:    sortBy,
		SortOrder: c.DefaultQuery("sort_order", "desc"),
	}

	filters := usagestats.UsageLogFilters{
		TeamID:            &teamID,
		UserID:            filterUserID,
		APIKeyID:          apiKeyID,
		GroupID:           groupID,
		ExcludeCanvasKeys: groupID > 0,
		RequestID:         strings.TrimSpace(c.Query("request_id")),
		StudioChargeRef:   ref,
		Model:             strings.TrimSpace(c.Query("model")),
		ModelFilterSource: usagestats.ModelSourceRequested,
		RequestType:       requestType,
		Stream:            stream,
		StartTime:         startPtr,
		EndTime:           endPtr,
	}

	records, result, err := h.usageService.ListWithFilters(c.Request.Context(), params, filters)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]teamUsageLog, 0, len(records))
	for i := range records {
		record := &records[i]
		if record.TeamID == nil || *record.TeamID != teamID || (filterUserID != 0 && record.UserID != filterUserID) {
			response.InternalError(c, "Invalid team usage scope")
			return
		}
		if ref != "" && record.StudioChargeRef != ref {
			response.InternalError(c, "Invalid team usage scope")
			return
		}
		item := teamUsageLogFromService(record, teamID, c.GetHeader("Accept-Language"))
		item.StudioChargeRef = ref
		if ref != "" {
			// Remove binary subtraction noise from the wallet's eight-place net.
			item.NetActualCost = service.QuantizeUsageBillingAmount(item.NetActualCost)
		}
		out = append(out, item)
	}
	response.Paginated(c, out, result.Total, page, pageSize)
}

const (
	maxTeamUsageChargeRefs = 256
	teamUsageBatchBodyMax  = 40 << 10
)

type teamUsageBatchRequest struct {
	StudioChargeRefs []string `json:"studio_charge_refs"`
}

// GetTeamUsageBatch handles POST /api/v1/teams/:id/usage/batch.
// It uses the same interactive-user and team membership scope as GetTeamUsage.
func (h *TeamHandler) GetTeamUsageBatch(c *gin.Context) {
	userID, ok := h.requireInteractiveUser(c)
	if !ok {
		return
	}
	teamID, ok := parseTeamPathID(c, "id")
	if !ok {
		return
	}
	if h.usageService == nil {
		response.InternalError(c, "Usage service unavailable")
		return
	}

	var req teamUsageBatchRequest
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, teamUsageBatchBodyMax))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		response.BadRequest(c, "Invalid batch usage request")
		return
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		response.BadRequest(c, "Invalid batch usage request")
		return
	}
	if len(req.StudioChargeRefs) == 0 || len(req.StudioChargeRefs) > maxTeamUsageChargeRefs {
		response.BadRequest(c, "studio_charge_refs must contain between 1 and 256 references")
		return
	}

	refs := make([]string, 0, len(req.StudioChargeRefs))
	refSet := make(map[string]struct{}, len(req.StudioChargeRefs))
	for _, value := range req.StudioChargeRefs {
		ref, valid := service.ParseStudioChargeRef([]string{value})
		if !valid {
			response.BadRequest(c, "Each studio charge reference must contain 1–128 ASCII letters, digits, dots, underscores or hyphens")
			return
		}
		if _, exists := refSet[ref]; exists {
			continue
		}
		refSet[ref] = struct{}{}
		refs = append(refs, ref)
	}

	onlyUserID, err := h.teamService.ResolveTeamUsageScope(c.Request.Context(), teamID, userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	filterUserID := int64(0)
	if onlyUserID != nil {
		filterUserID = *onlyUserID
	}

	page, pageSize := response.ParsePagination(c)
	sortBy := strings.ToLower(strings.TrimSpace(c.DefaultQuery("sort_by", "created_at")))
	if sortBy != "created_at" && sortBy != "model" {
		sortBy = "created_at"
	}
	params := pagination.PaginationParams{
		Page:      page,
		PageSize:  pageSize,
		SortBy:    sortBy,
		SortOrder: c.DefaultQuery("sort_order", "desc"),
	}
	filters := usagestats.UsageLogFilters{
		TeamID:           &teamID,
		UserID:           filterUserID,
		StudioChargeRefs: refs,
	}
	records, result, err := h.usageService.ListWithFilters(c.Request.Context(), params, filters)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]teamUsageLog, 0, len(records))
	for i := range records {
		record := &records[i]
		if record.TeamID == nil || *record.TeamID != teamID || (filterUserID != 0 && record.UserID != filterUserID) {
			response.InternalError(c, "Invalid team usage scope")
			return
		}
		if _, requested := refSet[record.StudioChargeRef]; !requested {
			response.InternalError(c, "Invalid team usage scope")
			return
		}
		item := teamUsageLogFromService(record, teamID, c.GetHeader("Accept-Language"))
		item.StudioChargeRef = record.StudioChargeRef
		item.NetActualCost = service.QuantizeUsageBillingAmount(item.NetActualCost)
		out = append(out, item)
	}
	response.Paginated(c, out, result.Total, page, pageSize)
}

// Shared usage DTO associations may contain account credentials and personal billing data.
type teamUsageLog struct {
	dto.UsageLog
	StudioChargeRef string            `json:"studio_charge_ref,omitempty"`
	TeamID          int64             `json:"team_id"`
	AccountID       *int64            `json:"account_id,omitempty"`
	SubscriptionID  *int64            `json:"subscription_id,omitempty"`
	User            *teamUsageUser    `json:"user,omitempty"`
	APIKey          *teamUsageNamedID `json:"api_key,omitempty"`
	Group           *teamUsageNamedID `json:"group,omitempty"`
}

type teamUsageUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type teamUsageNamedID struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func teamUsageLogFromService(record *service.UsageLog, teamID int64, language string) teamUsageLog {
	row := *record
	row.User, row.APIKey, row.Group, row.Subscription = nil, nil, nil, nil
	row.IPAddress, row.UserAgent, row.SessionID, row.RefundReason = nil, nil, nil, nil
	out := teamUsageLog{UsageLog: *dto.UsageLogFromService(&row).Localized(language), TeamID: teamID}
	if record.User != nil {
		out.User = &teamUsageUser{ID: record.User.ID, Username: record.User.Username}
	}
	canvasManaged := record.APIKey != nil && record.APIKey.Source == service.APIKeySourceCanvas
	if canvasManaged {
		out.APIKeyID = 0
	} else if record.APIKey != nil {
		out.APIKey = &teamUsageNamedID{ID: record.APIKey.ID, Name: record.APIKey.Name}
	}
	if canvasManaged || (record.Group != nil && record.Group.HiddenFromUsers) {
		out.GroupID = nil
		out.Group = &teamUsageNamedID{Name: "Studio"}
	} else if record.Group != nil {
		out.Group = &teamUsageNamedID{ID: record.Group.ID, Name: record.Group.I18n.LocalizeName(language, record.Group.Name)}
	}
	return out
}
