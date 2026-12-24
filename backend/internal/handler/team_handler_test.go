package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type teamHandlerUserRepo struct {
	service.UserRepository
	user service.User
}

func (r teamHandlerUserRepo) GetByID(context.Context, int64) (*service.User, error) {
	user := r.user
	return &user, nil
}

func (teamHandlerUserRepo) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

type teamHandlerTotpCache struct {
	service.TotpCache
	err error
}

func (r teamHandlerTotpCache) HasStepUpGrant(_ context.Context, userID int64, sessionKey string) (bool, error) {
	return userID == 11 && (sessionKey == "verified-session" || sessionKey == "u11"), r.err
}

func TestTeamSensitiveVerification(t *testing.T) {
	user := service.User{ID: 11, Status: service.StatusActive}
	require.NoError(t, user.SetPassword("team-test-password"))
	for _, tc := range []struct {
		name, sid, password, reason string
		verification                *teamVerificationRequest
		totpEnabled                 bool
		cacheErr                    error
		status                      int
	}{
		{name: "password only when no second factor", password: "team-test-password", status: 200},
		{name: "invalid password", password: "wrong", reason: "PASSWORD_INCORRECT", status: 400},
		{name: "missing proof", reason: "VERIFY_REQUIRED", status: 403},
		{name: "password does not bypass bound TOTP", sid: "other-session", password: "team-test-password", totpEnabled: true, reason: "STEP_UP_REQUIRED", status: 403},
		{name: "user-scoped legacy grant does not count", password: "team-test-password", totpEnabled: true, reason: "STEP_UP_SESSION_REQUIRED", status: 403},
		{name: "current session grant", sid: "verified-session", totpEnabled: true, status: 200},
		{name: "explicit invalid proof cannot use grant", sid: "verified-session", totpEnabled: true, verification: &teamVerificationRequest{Method: "unknown"}, reason: "VERIFY_INVALID_METHOD", status: 400},
		{name: "passkey challenge without assertion is not proof", verification: &teamVerificationRequest{Method: "passkey", PasskeySessionToken: "challenge-only"}, reason: "PASSKEY_SESSION_INVALID", status: 400},
		{name: "cache failure despite correct password", sid: "verified-session", password: "team-test-password", totpEnabled: true, cacheErr: errors.New("unavailable"), reason: "STEP_UP_UNAVAILABLE", status: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user.TotpEnabled = tc.totpEnabled
			users := teamHandlerUserRepo{user: user}
			h := &TeamHandler{
				userService:    service.NewUserService(users, nil, nil, nil),
				totpService:    service.NewTotpService(users, nil, teamHandlerTotpCache{err: tc.cacheErr}, nil, nil, nil),
				passkeyService: &service.PasskeyService{},
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodDelete, "/teams/9", nil)
			c.Set(middleware.ContextKeySessionID, tc.sid)
			accepted := h.requireSensitiveVerification(c, user.ID, tc.verification, tc.password)
			require.Equal(t, tc.status == 200, accepted)
			require.Equal(t, tc.status, w.Code)
			if tc.reason != "" {
				require.Contains(t, w.Body.String(), tc.reason)
			}
		})
	}
}

func TestTeamHandlersRejectMachineAuthentication(t *testing.T) {
	h := &TeamHandler{}
	for _, endpoint := range []gin.HandlerFunc{h.ListMyTeams, h.GetInvitationPreview, h.DissolveTeam} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/teams?token=example", nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 3})
		endpoint(c)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
	}
}

func TestTeamSensitiveBodyRejectsOversizeAndTrailingJSON(t *testing.T) {
	h := &TeamHandler{teamService: &service.TeamService{}}
	for _, body := range []string{`{} {}`, `null`, `{}` + strings.Repeat(" ", 16<<10), `{"password":"` + strings.Repeat("a", 16<<10) + `"}`} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodDelete, "/teams/9", strings.NewReader(body))
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		c.Params = gin.Params{{Key: "id", Value: "9"}}
		h.DissolveTeam(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
}

type teamHandlerSettingRepo struct{ service.SettingRepository }

func (teamHandlerSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if key != service.SettingKeyTeamsEnabled {
		return "", service.ErrSettingNotFound
	}
	return "true", nil
}

type teamHandlerUsageMembers struct{ service.TeamRepository }

func (teamHandlerUsageMembers) GetTeamByID(_ context.Context, id int64) (*service.Team, error) {
	return &service.Team{ID: id}, nil
}

func (teamHandlerUsageMembers) GetMember(_ context.Context, teamID, userID int64) (*service.TeamMember, error) {
	if teamID != 9 || userID != 11 {
		return nil, service.ErrTeamNotMember
	}
	return &service.TeamMember{TeamID: teamID, UserID: userID, Status: service.TeamMemberStatusActive, Role: service.TeamRoleMember}, nil
}

type teamHandlerUsageRepo struct {
	service.UsageLogRepository
	filters []usagestats.UsageLogFilters
	logs    []service.UsageLog
}

func (r *teamHandlerUsageRepo) ListWithFilters(_ context.Context, _ pagination.PaginationParams, filters usagestats.UsageLogFilters) ([]service.UsageLog, *pagination.PaginationResult, error) {
	r.filters = append(r.filters, filters)
	return r.logs, &pagination.PaginationResult{Total: int64(len(r.logs)), Page: 1, PageSize: 20}, nil
}

func TestTeamUsageMemberScopeAndRedactedFields(t *testing.T) {
	teamID := int64(9)
	privateValue := "private-request-value"
	repo := &teamHandlerUsageRepo{logs: []service.UsageLog{{
		ID: 21, TeamID: &teamID, UserID: 11, APIKeyID: 27, AccountID: 12, Model: "model",
		User:      &service.User{ID: 11, Username: "member", Balance: 45.25},
		APIKey:    &service.APIKey{ID: 27, Name: "key name", Key: "team-test-api-secret"},
		IPAddress: &privateValue, SessionID: &privateValue, UpstreamRequestID: &privateValue,
	}}}
	h := &TeamHandler{
		teamService:  service.NewTeamService(teamHandlerUsageMembers{}, nil, nil, service.NewSettingService(teamHandlerSettingRepo{}, nil)),
		usageService: service.NewUsageService(repo, nil, nil, nil),
	}
	request := func(query string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/teams/9/usage"+query, nil)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		c.Params = gin.Params{{Key: "id", Value: "9"}}
		h.GetTeamUsage(c)
		return w
	}

	require.Equal(t, http.StatusForbidden, request("?user_id=99").Code)
	require.Empty(t, repo.filters)
	require.Equal(t, http.StatusBadRequest, request("?start_date=2026-12-02&end_date=2026-12-01").Code)
	require.Empty(t, repo.filters)
	w := request("?team_id=99&api_key_id=27&group_id=4")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, repo.filters, 1)
	require.Equal(t, &teamID, repo.filters[0].TeamID)
	require.Equal(t, int64(11), repo.filters[0].UserID)
	require.Equal(t, int64(27), repo.filters[0].APIKeyID)
	require.Equal(t, int64(4), repo.filters[0].GroupID)
	var envelope struct {
		Data struct{ Items []map[string]any }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Len(t, envelope.Data.Items, 1)
	item := envelope.Data.Items[0]
	require.Equal(t, float64(9), item["team_id"])
	require.Equal(t, map[string]any{"id": float64(27), "name": "key name"}, item["api_key"])
	require.Equal(t, map[string]any{"id": float64(11), "username": "member"}, item["user"])
	for _, field := range []string{"upstream_request_id", "account_id", "ip_address", "session_id"} {
		require.NotContains(t, item, field)
	}

	otherTeam := int64(99)
	repo.logs[0].TeamID = &otherTeam
	w = request("")
	require.Equal(t, http.StatusInternalServerError, w.Code)
	require.NotContains(t, w.Body.String(), "key name")
}

func TestStudioChargeRefTeamUsage(t *testing.T) {
	teamID := int64(9)
	repo := &teamHandlerUsageRepo{logs: []service.UsageLog{{
		ID: 22, TeamID: &teamID, UserID: 11, APIKeyID: 27, AccountID: 111, RequestID: "request-a",
		StudioChargeRef: "AbC.1", ActualCost: 0.3, RefundedCost: 0.1, RefundStatus: "refunded",
	}}}
	h := &TeamHandler{
		teamService:  service.NewTeamService(teamHandlerUsageMembers{}, nil, nil, service.NewSettingService(teamHandlerSettingRepo{}, nil)),
		usageService: service.NewUsageService(repo, nil, nil, nil),
	}
	r := gin.New()
	r.GET("/api/v1/teams/:id/usage", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		if c.GetHeader("X-API-Key") != "" {
			c.Set("auth_method", "api_key")
		}
		h.GetTeamUsage(c)
	})
	request := func(path string, machine bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/teams/"+path, nil)
		if machine {
			req.Header.Set("X-API-Key", "test")
		}
		r.ServeHTTP(w, req)
		return w
	}
	const path = "9/usage?studio_charge_ref=AbC.1"
	for _, q := range []string{"", "a&studio_charge_ref=b", "a%20b", "a%FF", "a%ZZ", "a;b"} {
		require.Equal(t, 400, request("9/usage?studio_charge_ref="+q, false).Code, q)
	}
	require.Equal(t, 403, request(path, true).Code)
	require.Equal(t, 403, request(path+"&user_id=22", false).Code)
	require.Equal(t, 403, request("8/usage?studio_charge_ref=AbC.1", false).Code)
	require.Empty(t, repo.filters)
	w := request(path, false)
	require.Equal(t, 200, w.Code, w.Body.String())
	var body struct {
		Data struct{ Items []map[string]any }
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data.Items, 1)
	item := body.Data.Items[0]
	for key, want := range map[string]any{"team_id": 9.0, "user_id": 11.0, "api_key_id": 27.0, "request_id": "request-a", "studio_charge_ref": "AbC.1", "actual_cost": 0.3, "refunded_cost": 0.1, "net_actual_cost": 0.2, "refund_status": "refunded"} {
		require.Equal(t, want, item[key], key)
	}
	require.Equal(t, "AbC.1", repo.filters[0].StudioChargeRef)
	require.Equal(t, int64(11), repo.filters[0].UserID)
	require.NotContains(t, item, "account_id")
	list := request("9/usage", false)
	require.Equal(t, http.StatusOK, list.Code)
	require.NotContains(t, list.Body.String(), "studio_charge_ref")
	require.NotContains(t, list.Body.String(), "account_id")
}

func TestTeamUsageBatchScopesAndReturnsPerRowChargeRefs(t *testing.T) {
	teamID := int64(9)
	repo := &teamHandlerUsageRepo{logs: []service.UsageLog{
		{ID: 31, TeamID: &teamID, UserID: 11, APIKeyID: 27, RequestID: "request-a", StudioChargeRef: "project.a", ActualCost: 0.3, RefundedCost: 0.1, RefundStatus: "partial"},
		{ID: 32, TeamID: &teamID, UserID: 11, APIKeyID: 27, RequestID: "request-b", StudioChargeRef: "project-b", ActualCost: 0.2, RefundedCost: 0.2, RefundStatus: "refunded"},
	}}
	h := &TeamHandler{
		teamService:  service.NewTeamService(teamHandlerUsageMembers{}, nil, nil, service.NewSettingService(teamHandlerSettingRepo{}, nil)),
		usageService: service.NewUsageService(repo, nil, nil, nil),
	}
	r := gin.New()
	r.POST("/api/v1/teams/:id/usage/batch", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		if c.GetHeader("X-Test-Machine") != "" {
			c.Set("auth_method", "api_key")
		}
		h.GetTeamUsageBatch(c)
	})
	request := func(path, body string, machine bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/teams/"+path, strings.NewReader(body))
		if machine {
			req.Header.Set("X-Test-Machine", "true")
		}
		r.ServeHTTP(w, req)
		return w
	}

	for _, body := range []string{
		`{}`,
		`{"studio_charge_refs":[]}`,
		`{"studio_charge_refs":["bad ref"]}`,
		`{"studio_charge_refs":["ok"],"unexpected":true}`,
		`{"studio_charge_refs":["ok"]} {}`,
	} {
		require.Equal(t, http.StatusBadRequest, request("9/usage/batch", body, false).Code, body)
	}
	tooMany := make([]string, maxTeamUsageChargeRefs+1)
	for i := range tooMany {
		tooMany[i] = "ref-" + strconv.Itoa(i)
	}
	tooManyJSON, err := json.Marshal(teamUsageBatchRequest{StudioChargeRefs: tooMany})
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, request("9/usage/batch", string(tooManyJSON), false).Code)
	require.Equal(t, http.StatusForbidden, request("8/usage/batch", `{"studio_charge_refs":["project.a"]}`, false).Code)
	require.Equal(t, http.StatusForbidden, request("9/usage/batch", `{"studio_charge_refs":["project.a"]}`, true).Code)
	require.Empty(t, repo.filters)

	body := `{"studio_charge_refs":["project.a","project-b","project.a"]}`
	w := request("9/usage/batch?page=1&page_size=2", body, false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Len(t, repo.filters, 1)
	require.Equal(t, &teamID, repo.filters[0].TeamID)
	require.Equal(t, int64(11), repo.filters[0].UserID)
	require.Empty(t, repo.filters[0].StudioChargeRef)
	require.Equal(t, []string{"project.a", "project-b"}, repo.filters[0].StudioChargeRefs)
	var responseBody struct {
		Data struct {
			Items []map[string]any `json:"items"`
			Pages int              `json:"pages"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &responseBody))
	require.Len(t, responseBody.Data.Items, 2)
	require.Equal(t, 1, responseBody.Data.Pages)
	require.Equal(t, "project.a", responseBody.Data.Items[0]["studio_charge_ref"])
	require.Equal(t, 0.2, responseBody.Data.Items[0]["net_actual_cost"])
	require.Equal(t, "project-b", responseBody.Data.Items[1]["studio_charge_ref"])
	require.Equal(t, 0.0, responseBody.Data.Items[1]["net_actual_cost"])
}
