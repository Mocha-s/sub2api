//go:build unit

package routes

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestVideoTaskDiagnosticsAdminRoute(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE video_tasks (
		public_task_id TEXT PRIMARY KEY, status TEXT, provider_status TEXT, error_message TEXT,
		request_body BLOB, upstream_response_body BLOB, retention_scrubbed_at TIMESTAMP,
		completed_at TIMESTAMP, updated_at TIMESTAMP, submitted_at TIMESTAMP, created_at TIMESTAMP
	)`)
	require.NoError(t, err)
	now := time.Now().UTC()
	insert := func(id, status string, age time.Duration, scrubbed any) {
		t.Helper()
		_, err := db.Exec(`INSERT INTO video_tasks VALUES(?,?,?,NULL,?,?,?,?,?,NULL,?)`, id, status, status,
			[]byte(`{"model":"demo","api_key":"omit-me"}`),
			[]byte(`{"id":"task_upstream_1","status":"failed","data":{"error":{"message":"视频生成超时，请稍后重试。"}},"private":"omit-me"}`),
			scrubbed, now.Add(-age), now, now.Add(-age))
		require.NoError(t, err)
	}
	insert("task_demo", "failed", 71*time.Hour, nil)
	insert("task_scrubbed", "failed", time.Hour, now)
	insert("task_old", "failed", 72*time.Hour, nil)
	insert("task_active", "in_progress", 95*time.Hour, nil)
	insert("task_stale", "in_progress", 96*time.Hour, nil)
	insert("task_canvas_demo", "failed", time.Hour, nil)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := &handler.Handlers{
		Admin:   &handler.AdminHandlers{},
		TaskLog: handler.NewTaskLogHandler(repository.NewTaskLogRepository(db), nil, nil, nil, nil, nil),
	}
	adminAuth := func(c *gin.Context) {
		switch c.GetHeader("Authorization") {
		case "":
			c.AbortWithStatus(http.StatusUnauthorized)
		case "user":
			c.AbortWithStatus(http.StatusForbidden)
		case "admin":
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
			c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
			c.Next()
		default:
			c.AbortWithStatus(http.StatusForbidden)
		}
	}
	pass := func(c *gin.Context) { c.Next() }
	group := router.Group("/api/v1")
	RegisterAdminRoutes(group, h, adminAuth, pass, pass, nil, nil)
	RegisterUserRoutes(group, h, middleware.JWTAuthMiddleware(pass), pass, nil, nil)
	server := httptest.NewServer(router)
	defer server.Close()
	getDiagnostics := func(prefix, kind, id, auth string, want int) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/"+prefix+"task-logs/"+kind+"/"+id+"/diagnostics", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", auth)
		res, err := server.Client().Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		var body strings.Builder
		_, err = io.Copy(&body, res.Body)
		require.NoError(t, err)
		require.Equal(t, want, res.StatusCode, id)
		if want == http.StatusOK {
			require.Contains(t, res.Header.Get("Cache-Control"), "no-store")
		}
		return body.String()
	}
	for _, kind := range []string{"video", "image"} {
		getDiagnostics("admin/", kind, "task_demo", "", 401)
		getDiagnostics("admin/", kind, "task_demo", "user", 403)
		getDiagnostics("", kind, "task_demo", "user", 404)
	}
	for _, id := range []string{"task_canvas_demo", "task_missing", "task_scrubbed", "task_old", "task_stale"} {
		getDiagnostics("admin/", "video", id, "admin", 404)
	}
	active := getDiagnostics("admin/", "video", "task_active", "admin", 200)
	require.Contains(t, active, `"status":"running"`)
	require.Contains(t, active, `"error_message":""`)
	body := getDiagnostics("admin/", "video", "task_demo", "admin", 200)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"task_id":"task_demo","status":"failed","provider_status":"failed","error_message":"视频生成超时，请稍后重试。","request_body":{"model":"demo","api_key":"[REDACTED]"},"request_body_truncated":false,"upstream_response_body":{"id":"task_upstream_1","status":"failed","data":"[REDACTED]","private":"[REDACTED]"},"upstream_response_body_truncated":false}}`, body)
}
