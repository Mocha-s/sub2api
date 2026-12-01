//go:build unit

package handler

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// canvasHandlerGroupRepo implements service.GroupRepository partially.
type canvasHandlerGroupRepo struct {
	service.GroupRepository
	group *service.Group
	err   error
}

func (r *canvasHandlerGroupRepo) GetByIDLite(_ context.Context, _ int64) (*service.Group, error) {
	return r.group, r.err
}

func (r *canvasHandlerGroupRepo) ListActive(context.Context) ([]service.Group, error) { return nil, nil }

// canvasHandlerUserRepo implements service.UserRepository partially.
type canvasHandlerUserRepo struct {
	service.UserRepository
	user *service.User
}

func (r *canvasHandlerUserRepo) GetByID(_ context.Context, _ int64) (*service.User, error) {
	return r.user, nil
}

// canvasHandlerSubRepo implements service.UserSubscriptionRepository partially.
type canvasHandlerSubRepo struct{ service.UserSubscriptionRepository }

func (r *canvasHandlerSubRepo) ListActiveByUserID(_ context.Context, _ int64) ([]service.UserSubscription, error) {
	return nil, nil
}

func newCanvasHandlerSvc(loginID int64) *service.APIKeyService {
	cfg := &config.Config{Canvas: config.CanvasConfig{LoginGroupID: loginID, FallbackGroupID: loginID + 10}}
	grp := &service.Group{ID: loginID, Name: "g", Status: "active"}
	usr := &service.User{ID: 7, Status: "active"}
	return service.NewAPIKeyService(nil, &canvasHandlerUserRepo{user: usr}, &canvasHandlerGroupRepo{group: grp}, &canvasHandlerSubRepo{}, nil, nil, cfg)
}

func TestEnsureCanvasGroupUsesJWTUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewAPIKeyHandler(newCanvasHandlerSvc(10))
	r := gin.New()
	r.POST("/ensure", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 7})
		c.Next()
	}, h.EnsureCanvasGroup)

	w := httptest.NewRecorder()
	// 请求体中伪造 user_id=999，断言使用 JWT 中的 7
	req := httptest.NewRequest("POST", "/ensure",
		strings.NewReader(`{"purpose":"canvas-login","user_id":999}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"group_id":10`)
	require.Contains(t, w.Body.String(), `"user_id":7`)
}

func TestEnsureCanvasGroupRequiresAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewAPIKeyHandler(newCanvasHandlerSvc(10))
	r := gin.New()
	r.POST("/ensure", h.EnsureCanvasGroup)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/ensure", strings.NewReader(`{"purpose":"canvas-login"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, 401, w.Code)
}
