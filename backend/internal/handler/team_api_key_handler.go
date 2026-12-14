package handler

import (
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type TeamAPIKeyHandler struct {
	keys  *service.TeamAPIKeyService
	teams *TeamHandler
}

func NewTeamAPIKeyHandler(keys *service.TeamAPIKeyService, teams *TeamHandler) *TeamAPIKeyHandler {
	return &TeamAPIKeyHandler{keys: keys, teams: teams}
}

func (h *TeamAPIKeyHandler) caller(c *gin.Context) (teamID, userID int64, ok bool) {
	userID, ok = requireInteractiveTeamCaller(c)
	if !ok {
		return
	}
	if h == nil || h.keys == nil || h.teams == nil {
		response.ErrorFrom(c, service.ErrServiceUnavailable)
		return 0, 0, false
	}
	teamID, ok = parseTeamPathID(c, "id")
	return
}

type teamKeyResponse struct {
	*dto.APIKey
	TeamID    *int64 `json:"team_id"`
	KeyPrefix string `json:"key_prefix"`
	Key       string `json:"key,omitempty"`
}

func teamKeyDTO(k *service.APIKey, reveal bool, lang string) teamKeyResponse {
	row := *k
	row.User, row.LastUsedIP, row.Key = nil, nil, ""
	out := teamKeyResponse{APIKey: dto.APIKeyFromService(&row).Localized(lang), TeamID: k.TeamID, KeyPrefix: k.TeamKeyPrefix}
	if reveal {
		out.Key = k.Key
	}
	return out
}

func (h *TeamAPIKeyHandler) List(c *gin.Context) {
	teamID, userID, ok := h.caller(c)
	if !ok {
		return
	}
	page, size := response.ParsePagination(c)
	params := pagination.PaginationParams{Page: page, PageSize: size, SortBy: c.DefaultQuery("sort_by", "created_at"), SortOrder: c.DefaultQuery("sort_order", "desc")}
	filters := service.APIKeyListFilters{Status: c.Query("status"), Search: strings.TrimSpace(c.Query("search"))}
	if len(filters.Search) > 100 {
		response.BadRequest(c, "Search is too long")
		return
	}
	if raw := c.Query("group_id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 0 {
			response.BadRequest(c, "Invalid group_id")
			return
		}
		filters.GroupID = &id
	}
	keys, result, err := h.keys.List(c.Request.Context(), teamID, userID, params, filters)
	if response.ErrorFrom(c, err) {
		return
	}
	out := make([]teamKeyResponse, 0, len(keys))
	for i := range keys {
		out = append(out, teamKeyDTO(&keys[i], false, c.GetHeader("Accept-Language")))
	}
	response.Paginated(c, out, result.Total, page, size)
}

func (h *TeamAPIKeyHandler) Create(c *gin.Context) {
	teamID, userID, ok := h.caller(c)
	if !ok {
		return
	}
	var req struct {
		service.CreateAPIKeyRequest
		Verification *teamVerificationRequest `json:"verification"`
		Password     string                   `json:"password"`
	}
	if !bindTeamSensitiveBody(c, &req, false) {
		return
	}
	if req.Purpose != service.TeamKeyPurposePayment && !h.teams.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
		return
	}
	key, err := h.keys.Create(c.Request.Context(), teamID, userID, req.CreateAPIKeyRequest)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, teamKeyDTO(key, true, c.GetHeader("Accept-Language")))
}

func (h *TeamAPIKeyHandler) Update(c *gin.Context) {
	teamID, userID, ok := h.caller(c)
	if !ok {
		return
	}
	keyID, ok := parseTeamPathID(c, "key_id")
	if !ok {
		return
	}
	var req struct {
		service.UpdateAPIKeyRequest
		ExpiresAt    *string                  `json:"expires_at"`
		Regenerate   bool                     `json:"regenerate_key"`
		Verification *teamVerificationRequest `json:"verification"`
		Password     string                   `json:"password"`
	}
	if !bindTeamSensitiveBody(c, &req, false) {
		return
	}
	if req.ExpiresAt != nil {
		if *req.ExpiresAt == "" {
			req.ClearExpiration = true
		} else {
			expires, err := time.Parse(time.RFC3339, *req.ExpiresAt)
			if err != nil {
				response.BadRequest(c, "Invalid expires_at")
				return
			}
			req.UpdateAPIKeyRequest.ExpiresAt = &expires
		}
	}
	if req.Regenerate {
		if err := h.keys.AuthorizeRotation(c.Request.Context(), teamID, keyID, userID); response.ErrorFrom(c, err) {
			return
		}
		if !h.keys.IsPaymentKey(c.Request.Context(), teamID, keyID, userID) && !h.teams.requireSensitiveVerification(c, userID, req.Verification, req.Password) {
			return
		}
	}
	key, err := h.keys.Update(c.Request.Context(), teamID, keyID, userID, req.UpdateAPIKeyRequest, req.Regenerate)
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, teamKeyDTO(key, req.Regenerate, c.GetHeader("Accept-Language")))
}

func (h *TeamAPIKeyHandler) Delete(c *gin.Context) {
	teamID, userID, ok := h.caller(c)
	if !ok {
		return
	}
	keyID, ok := parseTeamPathID(c, "key_id")
	if !ok {
		return
	}
	if err := h.keys.Delete(c.Request.Context(), teamID, keyID, userID); response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, gin.H{"message": "API key deleted successfully"})
}
