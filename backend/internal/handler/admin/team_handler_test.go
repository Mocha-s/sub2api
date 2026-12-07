package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type adminTeamHandlerRepo struct {
	service.TeamRepository
	service.TeamAdminRepository
	status string
}

func (r *adminTeamHandlerRepo) AdminSetTeamStatusAtomic(_ context.Context, id int64, status string) (*service.Team, bool, error) {
	r.status = status
	return &service.Team{ID: id, Status: status}, true, nil
}

type adminTeamHandlerUsers struct{ service.UserRepository }

func (adminTeamHandlerUsers) GetByID(_ context.Context, id int64) (*service.User, error) {
	return &service.User{ID: id, Status: service.StatusActive, Role: service.RoleAdmin, TotpEnabled: true}, nil
}

func (adminTeamHandlerUsers) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

type adminTeamHandlerTotp struct{ service.TotpCache }

func (adminTeamHandlerTotp) HasStepUpGrant(_ context.Context, userID int64, sid string) (bool, error) {
	return userID == 11 && (sid == "current-session" || sid == "u11"), nil
}

func TestAdminTeamStatusRequiresSessionBoundStepUp(t *testing.T) {
	for _, tc := range []struct {
		name, method, role, sid, reason string
		status                          int
	}{
		{"machine key", service.AuditAuthMethodAdminAPIKey, service.RoleAdmin, "current-session", "STEP_UP_ADMIN_API_KEY_FORBIDDEN", 403},
		{"legacy token", service.AuditAuthMethodJWT, service.RoleAdmin, "", "STEP_UP_SESSION_REQUIRED", 403},
		{"unverified session", service.AuditAuthMethodJWT, service.RoleAdmin, "other-session", "STEP_UP_REQUIRED", 403},
		{"not a platform admin", service.AuditAuthMethodJWT, service.RoleUser, "current-session", "", 403},
		{"verified session", service.AuditAuthMethodJWT, service.RoleAdmin, "current-session", "", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &adminTeamHandlerRepo{}
			users := adminTeamHandlerUsers{}
			h := NewTeamHandler(
				service.NewTeamService(repo, nil, nil, nil), nil,
				service.NewUserService(users, nil, nil, nil),
				service.NewTotpService(users, nil, adminTeamHandlerTotp{}, nil, nil, nil),
			)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/teams/9/status", strings.NewReader(`{"status":"disabled"}`))
			c.Set("auth_method", tc.method)
			c.Set(middleware.ContextKeySessionID, tc.sid)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
			c.Set(string(middleware.ContextKeyUserRole), tc.role)
			c.Params = gin.Params{{Key: "id", Value: "9"}}
			h.SetStatus(c)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if tc.status == http.StatusOK {
				require.Equal(t, "disabled", repo.status)
			} else {
				require.Empty(t, repo.status)
				if tc.reason != "" {
					require.Contains(t, w.Body.String(), tc.reason)
				}
			}
		})
	}
}
