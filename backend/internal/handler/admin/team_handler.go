package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// TeamHandler serves Super-Admin team management (`/api/v1/admin/teams*` and `/api/v1/admin/users/:id/teams`).
type TeamHandler struct {
	teamService  *service.TeamService
	usageService *service.UsageService
	userService  *service.UserService
	totpService  *service.TotpService
}

func NewTeamHandler(teams *service.TeamService, usage *service.UsageService, users *service.UserService, totp *service.TotpService) *TeamHandler {
	return &TeamHandler{teamService: teams, usageService: usage, userService: users, totpService: totp}
}

func (h *TeamHandler) requireAdmin(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "private, no-store")
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return 0, false
	}
	if role, _ := middleware.GetUserRoleFromContext(c); role != service.RoleAdmin {
		response.Forbidden(c, "Admin access required")
		return 0, false
	}
	if h == nil || h.teamService == nil {
		response.ErrorFrom(c, service.ErrServiceUnavailable)
		return 0, false
	}
	return subject.UserID, true
}

func (h *TeamHandler) requireAdminWrite(c *gin.Context) (int64, bool) {
	actor, ok := h.requireAdmin(c)
	if !ok {
		return 0, false
	}
	if c.GetString("auth_method") != service.AuditAuthMethodJWT {
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_ADMIN_API_KEY_FORBIDDEN", "A verified admin session is required")
		return 0, false
	}
	// The legacy per-user grant can span multiple JWTs.
	if c.GetString(middleware.ContextKeySessionID) == "" {
		middleware.AbortWithError(c, http.StatusForbidden, "STEP_UP_SESSION_REQUIRED", "Sign in again to verify this session")
		return 0, false
	}
	if h.totpService == nil || h.userService == nil {
		response.ErrorFrom(c, service.ErrServiceUnavailable)
		return 0, false
	}
	if !middleware.EnforceStepUpAlways(c, h.totpService, h.userService) {
		return 0, false
	}
	return actor, true
}

func parseAdminTeamPathID(c *gin.Context, param string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(c.Param(param)), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid "+param)
		return 0, false
	}
	return id, true
}

func parseAdminTeamUsageDates(c *gin.Context) (time.Time, time.Time, bool) {
	var startDate, endDate time.Time
	if raw := strings.TrimSpace(c.Query("start_date")); raw != "" {
		parsed, err := time.Parse("2006-01-02", raw)
		if err != nil {
			response.BadRequest(c, "Invalid start_date, expected YYYY-MM-DD")
			return time.Time{}, time.Time{}, false
		}
		startDate = parsed
	}
	if raw := strings.TrimSpace(c.Query("end_date")); raw != "" {
		parsed, err := time.Parse("2006-01-02", raw)
		if err != nil {
			response.BadRequest(c, "Invalid end_date, expected YYYY-MM-DD")
			return time.Time{}, time.Time{}, false
		}
		endDate = parsed
	}
	return startDate, endDate, true
}

// List handles GET /api/v1/admin/teams
func (h *TeamHandler) List(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}

	page, pageSize := response.ParsePagination(c)
	filters := service.TeamAdminListFilters{
		Pagination: pagination.PaginationParams{
			Page:     page,
			PageSize: pageSize,
		},
		Search: strings.TrimSpace(c.Query("search")),
		Status: strings.TrimSpace(c.Query("status")),
	}
	if c.Query("subsite_id") != "" {
		response.BadRequest(c, "subsite_id is not supported")
		return
	}
	if raw := strings.TrimSpace(c.Query("owner_user_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			response.BadRequest(c, "Invalid owner_user_id")
			return
		}
		filters.OwnerUserID = &v
	}
	if raw := strings.TrimSpace(c.Query("include_deleted")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			response.BadRequest(c, "Invalid include_deleted")
			return
		}
		filters.IncludeDeleted = v
	}

	items, res, err := h.teamService.AdminListTeams(c.Request.Context(), filters)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, res.Total, page, pageSize)
}

// Get handles GET /api/v1/admin/teams/:id
func (h *TeamHandler) Get(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	detail, err := h.teamService.AdminGetTeamDetail(c.Request.Context(), teamID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, detail)
}

// Update handles PUT /api/v1/admin/teams/:id
func (h *TeamHandler) Update(c *gin.Context) {
	if _, ok := h.requireAdminWrite(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	var req service.UpdateTeamRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	updated, err := h.teamService.AdminUpdateTeam(c.Request.Context(), teamID, req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

type adminSetTeamStatusRequest struct {
	Status string `json:"status" binding:"required"`
}

// SetStatus handles POST /api/v1/admin/teams/:id/status
func (h *TeamHandler) SetStatus(c *gin.Context) {
	if _, ok := h.requireAdminWrite(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	var req adminSetTeamStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	updated, err := h.teamService.AdminSetTeamStatus(c.Request.Context(), teamID, req.Status)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}

type adminAdjustTeamBalanceRequest struct {
	Amount float64 `json:"amount" binding:"required"`
	RefID  string  `json:"ref_id"`
	Note   string  `json:"note"`
}

// AdjustBalance handles POST /api/v1/admin/teams/:id/balance
func (h *TeamHandler) AdjustBalance(c *gin.Context) {
	actor, ok := h.requireAdminWrite(c)
	if !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	var req adminAdjustTeamBalanceRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request parameters")
		return
	}
	res, err := h.teamService.AdminAdjustTeamBalance(c.Request.Context(), teamID, actor, req.Amount, req.RefID, req.Note)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ListMembers handles GET /api/v1/admin/teams/:id/members
func (h *TeamHandler) ListMembers(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	members, err := h.teamService.AdminListMembers(c.Request.Context(), teamID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": members})
}

// RemoveMember handles DELETE /api/v1/admin/teams/:id/members/:user_id
func (h *TeamHandler) RemoveMember(c *gin.Context) {
	if _, ok := h.requireAdminWrite(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	targetUserID, ok := parseAdminTeamPathID(c, "user_id")
	if !ok {
		return
	}
	if err := h.teamService.AdminRemoveMember(c.Request.Context(), teamID, targetUserID); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"removed": true})
}

// ListUsage handles GET /api/v1/admin/teams/:id/usage
func (h *TeamHandler) ListUsage(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}

	if strings.EqualFold(strings.TrimSpace(c.Query("view")), "summary") {
		h.writeUsageSummary(c, teamID)
		return
	}

	if h.usageService == nil {
		response.InternalError(c, "Usage service not available")
		return
	}
	if _, err := h.teamService.AdminEnsureTeamExists(c.Request.Context(), teamID); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	var filterUserID, apiKeyID, groupID int64
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			response.BadRequest(c, "Invalid user_id")
			return
		}
		filterUserID = v
	}
	if raw := strings.TrimSpace(c.Query("api_key_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			response.BadRequest(c, "Invalid api_key_id")
			return
		}
		apiKeyID = v
	}
	if raw := strings.TrimSpace(c.Query("group_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		groupID = v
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
	if endPtr == nil && startPtr == nil {
		end := timezone.StartOfDayInUserLocation(time.Now(), userTZ).AddDate(0, 0, 1)
		start := end.AddDate(0, 0, -30)
		startPtr = &start
		endPtr = &end
	}

	page, pageSize := response.ParsePagination(c)
	params := pagination.PaginationParams{
		Page:      page,
		PageSize:  pageSize,
		SortBy:    c.DefaultQuery("sort_by", "created_at"),
		SortOrder: c.DefaultQuery("sort_order", "desc"),
	}
	filters := usagestats.UsageLogFilters{
		TeamID:            &teamID,
		UserID:            filterUserID,
		APIKeyID:          apiKeyID,
		GroupID:           groupID,
		Model:             strings.TrimSpace(c.Query("model")),
		ModelFilterSource: usagestats.ModelSourceRequested,
		StartTime:         startPtr,
		EndTime:           endPtr,
	}

	records, result, err := h.usageService.ListWithFilters(c.Request.Context(), params, filters)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out := make([]adminTeamUsageLog, 0, len(records))
	for i := range records {
		record := &records[i]
		if record.TeamID == nil || *record.TeamID != teamID || (filterUserID != 0 && record.UserID != filterUserID) {
			response.InternalError(c, "Invalid team usage scope")
			return
		}
		out = append(out, adminTeamUsageLogFromService(record, teamID))
	}
	response.Paginated(c, out, result.Total, page, pageSize)
}

// Keep administrative billing/upstream fields but keep usage associations secret-free.
type adminTeamUsageLog struct {
	dto.AdminUsageLog
	TeamID       int64                       `json:"team_id"`
	User         *adminTeamUsageUser         `json:"user,omitempty"`
	APIKey       *adminTeamUsageNamedID      `json:"api_key,omitempty"`
	Group        *adminTeamUsageNamedID      `json:"group,omitempty"`
	Subscription *adminTeamUsageSubscription `json:"subscription,omitempty"`
}

type adminTeamUsageUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

type adminTeamUsageNamedID struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type adminTeamUsageSubscription struct {
	ID      int64  `json:"id"`
	UserID  int64  `json:"user_id"`
	GroupID int64  `json:"group_id"`
	Status  string `json:"status"`
}

func adminTeamUsageLogFromService(record *service.UsageLog, teamID int64) adminTeamUsageLog {
	row := *record
	row.User, row.APIKey, row.Group, row.Subscription = nil, nil, nil, nil
	// Upstream account identifiers are useful in platform-admin usage.
	out := adminTeamUsageLog{AdminUsageLog: *dto.UsageLogFromServiceAdmin(&row), TeamID: teamID}
	if record.User != nil {
		out.User = &adminTeamUsageUser{ID: record.User.ID, Username: record.User.Username, Email: record.User.Email}
	}
	if record.APIKey != nil {
		out.APIKey = &adminTeamUsageNamedID{ID: record.APIKey.ID, Name: record.APIKey.Name}
	}
	if record.Group != nil {
		out.Group = &adminTeamUsageNamedID{ID: record.Group.ID, Name: record.Group.Name}
	}
	if record.Subscription != nil {
		sub := record.Subscription
		out.Subscription = &adminTeamUsageSubscription{ID: sub.ID, UserID: sub.UserID, GroupID: sub.GroupID, Status: sub.Status}
	}
	return out
}

// GetUsageSummary handles GET /api/v1/admin/teams/:id/usage/summary
func (h *TeamHandler) GetUsageSummary(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	h.writeUsageSummary(c, teamID)
}

func (h *TeamHandler) writeUsageSummary(c *gin.Context, teamID int64) {
	startDate, endDate, ok := parseAdminTeamUsageDates(c)
	if !ok {
		return
	}
	summary, err := h.teamService.AdminGetTeamUsageSummary(c.Request.Context(), teamID, startDate, endDate)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, summary)
}

// ListLedger handles GET /api/v1/admin/teams/:id/ledger
func (h *TeamHandler) ListLedger(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}

	page, pageSize := response.ParsePagination(c)
	params := pagination.PaginationParams{
		Page:     page,
		PageSize: pageSize,
	}
	items, res, err := h.teamService.AdminListWalletLedger(c.Request.Context(), teamID, params)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Paginated(c, items, res.Total, page, pageSize)
}

// Dissolve handles DELETE /api/v1/admin/teams/:id
func (h *TeamHandler) Dissolve(c *gin.Context) {
	if _, ok := h.requireAdminWrite(c); !ok {
		return
	}
	teamID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	res, err := h.teamService.AdminDissolveTeam(c.Request.Context(), teamID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, res)
}

// ListUserTeams handles GET /api/v1/admin/users/:id/teams
func (h *TeamHandler) ListUserTeams(c *gin.Context) {
	if _, ok := h.requireAdmin(c); !ok {
		return
	}
	userID, ok := parseAdminTeamPathID(c, "id")
	if !ok {
		return
	}
	items, err := h.teamService.ListUserTeamMemberships(c.Request.Context(), userID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"items": items})
}
