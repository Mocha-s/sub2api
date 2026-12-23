package routes

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCanvasServiceAuthScope(t *testing.T) {
	cfg := &config.Config{}
	r := gin.New()
	v1 := r.Group("/api/v1")
	RegisterCanvasServiceRoutes(v1, handler.NewCanvasServiceHandler(service.NewCanvasService(nil, nil)), cfg)
	v1.GET("/admin/groups", gin.HandlerFunc(middleware.NewAdminAuthMiddleware(nil, nil, nil, nil)), func(c *gin.Context) { t.Fatal("Canvas granted admin access") })
	check := func(method, path, secret string, code int, reason string) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader("{}"))
		if secret != "" {
			req.Header.Set("X-Canvas-Service-Key", secret)
		}
		r.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), reason)
	}
	check("GET", "canvas/service/groups", "", 503, "CANVAS_SERVICE_NOT_CONFIGURED")
	cfg.Canvas.ServiceKey = "dedicated"
	check("GET", "admin/groups", "dedicated", 401, "UNAUTHORIZED")
	for _, route := range r.Routes() {
		if strings.Contains(route.Path, "/admin/") {
			continue
		}
		path := strings.ReplaceAll(strings.TrimPrefix(route.Path, "/api/v1/"), ":id", "1")
		for _, secret := range []string{"", "incorrect"} {
			check(route.Method, path, secret, 401, "UNAUTHORIZED")
		}
	}
	check("PUT", "canvas/service/groups", "dedicated", 400, "INVALID_REQUEST")
	check("POST", "canvas/service/keys/ensure", "dedicated", 400, "INVALID_REQUEST")
	check("POST", "canvas/service/team-keys/ensure", "dedicated", 400, "INVALID_REQUEST")
	check("GET", "canvas/service/team-keys/1?user_id=7", "dedicated", 400, "INVALID_REQUEST")
}
