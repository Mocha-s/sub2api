//go:build unit

package routes

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestTaskLogDetailRoutes(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.Exec(query, args...)
		require.NoError(t, err)
	}
	exec(`CREATE TABLE video_tasks (
		id INTEGER PRIMARY KEY, public_task_id TEXT, requested_model TEXT, status TEXT, user_id INTEGER, api_key_id INTEGER,
		request_body BLOB, retention_scrubbed_at TIMESTAMP, user_deleted_at TIMESTAMP,
		completed_at TIMESTAMP, updated_at TIMESTAMP, submitted_at TIMESTAMP, created_at TIMESTAMP
	);
	CREATE TABLE video_task_settlements (id INTEGER PRIMARY KEY, video_task_id INTEGER, team_id INTEGER, state TEXT,
		billing_type INTEGER, pricing_snapshot TEXT, gross_cost_usd NUMERIC, actual_cost_usd NUMERIC, refunded_cost_usd NUMERIC);
	CREATE TABLE video_task_settlement_events (settlement_id INTEGER, event_type TEXT, amount_usd NUMERIC);
	CREATE TABLE api_keys (id INTEGER, team_id INTEGER);
	CREATE TABLE team_members (team_id INTEGER, user_id INTEGER, status TEXT, deleted_at TIMESTAMP);
	CREATE TABLE teams (id INTEGER, owner_user_id INTEGER, status TEXT, deleted_at TIMESTAMP);
	CREATE TABLE settings (key TEXT, value TEXT);`)
	now := time.Now().UTC()
	exec(`INSERT INTO video_tasks(id,public_task_id,requested_model,status,user_id,api_key_id,completed_at)
		VALUES (1,'task_demo','demo','completed',1,10,?)`, now)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := &handler.Handlers{Admin: &handler.AdminHandlers{}, TaskLog: handler.NewTaskLogHandler(repository.NewTaskLogRepository(db), nil, nil, nil, nil, nil)}
	auth := func(c *gin.Context) {
		switch c.GetHeader("Authorization") {
		case "owner":
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		case "other", "admin":
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 2})
			if c.GetHeader("Authorization") == "admin" {
				c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
			}
		}
		c.Next()
	}
	pass := func(c *gin.Context) { c.Next() }
	group := router.Group("/api/v1")
	RegisterAdminRoutes(group, h, auth, pass, pass, nil, nil)
	RegisterUserRoutes(group, h, auth, pass, nil, nil)
	server := httptest.NewServer(router)
	defer server.Close()
	get := func(path, role string, status int) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/api/v1/"+path+"/detail", nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", role)
		resp, err := server.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, status, resp.StatusCode, "%s %s %s", role, path, body)
		if status == http.StatusOK {
			require.Contains(t, resp.Header.Get("Cache-Control"), "no-store")
		}
		return string(body)
	}

	const video = "task-logs/video/task_demo"
	get(video, "", 401)
	get("admin/"+video, "", 401)
	get("admin/"+video, "owner", 403)
	get(video, "other", 404)
	get(video, "admin", 404)
	get("task-logs/video/task_canvas_demo", "owner", 404)
	get("task-logs/batch-image/task_demo", "owner", 404)
	const empty = `{"code":0,"message":"success","data":{"task_id":"task_demo","request":{},"billing":{}}}`
	require.JSONEq(t, empty, get(video, "owner", 200))
	require.JSONEq(t, empty, get("admin/"+video, "admin", 200))

	exec(`UPDATE video_tasks SET request_body=?`, []byte(`{"ratio":"16:9","images":["https://example.org/private",{"url":"inline"}],
		"videos":["input"],"audios":[],"prompt":"private","seconds":5,"api_key":"private"}`))
	exec(`INSERT INTO video_task_settlements VALUES(31,1,NULL,'charged',0,?,1.4,0.7,0)`,
		`{"billing_mode":"video_reference","billing_model":"demo","effective":{"resolution":"1080p","seconds":5,"video_count":1},
		"unit_price_usd":0.1,"generated_unit_price_usd":0.2,"billing_seconds":9,"reference_video_seconds":4,"rate_multiplier":0.5,
		"account_cost_usd":55,"account_rate_multiplier":42,"upstream_model":"private","account_billing_seconds":33}`)
	exec(`INSERT INTO video_task_settlement_events VALUES(31,'reserve',0.7),(31,'capture',0.7)`)
	const charged = `{"code":0,"message":"success","data":{"task_id":"task_demo",
		"request":{"aspect_ratio":"16:9","resolution":"1080p","seconds":5,"image_count":2,"video_count":1,"audio_count":0},
		"billing":{"billing_mode":"video_reference","billing_model":"demo","billing_source":"balance",
			"unit_price_usd":0.1,"generated_unit_price_usd":0.2,"gross_cost_usd":1.4,"rate_multiplier":0.5,
			"billing_seconds":9,"reference_video_seconds":4,"initial_cost_usd":0.7,"final_cost_usd":0.7}}}`
	require.JSONEq(t, charged, get(video, "owner", 200))
	require.JSONEq(t, charged, get("admin/"+video, "admin", 200))

	exec(`CREATE TABLE image_task_logs (task_id TEXT PRIMARY KEY,user_id INTEGER,team_id INTEGER,api_key_id INTEGER,request_id TEXT,
		status TEXT,request_body BLOB,request_body_truncated BOOLEAN,finished_at TIMESTAMP,deadline_at TIMESTAMP);
	CREATE TABLE usage_logs (id INTEGER PRIMARY KEY,user_id INTEGER,team_id INTEGER,api_key_id INTEGER,request_id TEXT,
		billing_type INTEGER,billing_mode TEXT,rate_multiplier NUMERIC,total_cost NUMERIC,actual_cost NUMERIC,
		refunded_cost NUMERIC,refund_status TEXT,image_input_size TEXT,image_count INTEGER,video_count INTEGER);`)
	exec(`INSERT INTO image_task_logs VALUES ('img_demo',1,NULL,10,'request','completed',?,false,?,?)`,
		[]byte(`{"size":"1024x1024","aspect_ratio":"1:1","images":[{"image_url":"private"}],"n":3,"prompt":"private"}`), now, now)
	exec(`INSERT INTO usage_logs VALUES (1,1,NULL,10,'request',1,'image',0.5,2,1,0.25,'refunded',NULL,3,0),
		(2,1,NULL,11,'request',0,'image',1,50,50,0,'none',NULL,5,0)`)
	const image = "task-logs/image/img_demo"
	get(image, "", 401)
	get("admin/"+image, "owner", 403)
	get(image, "other", 404)
	get("task-logs/image/task_demo", "owner", 404)
	get("admin/task-logs/video/img_demo", "admin", 404)
	const refunded = `{"code":0,"message":"success","data":{"task_id":"img_demo",
		"request":{"aspect_ratio":"1:1","resolution":"1024x1024","image_count":1},
		"billing":{"billing_mode":"image","billing_source":"subscription","rate_multiplier":0.5,"gross_cost_usd":2,"final_cost_usd":0.75}}}`
	require.JSONEq(t, refunded, get(image, "owner", 200))
	require.JSONEq(t, refunded, get("admin/"+image, "admin", 200))

	exec(`UPDATE image_task_logs SET request_body_truncated=true`)
	exec(`UPDATE usage_logs SET refund_status='pending',image_input_size='2K' WHERE id=1`)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"task_id":"img_demo","request":{"resolution":"2K"},
		"billing":{"billing_mode":"image","billing_source":"subscription","rate_multiplier":0.5,"gross_cost_usd":2}}}`, get(image, "owner", 200))
	exec(`UPDATE usage_logs SET total_cost=0,actual_cost=0,refunded_cost=0,refund_status='none',rate_multiplier=0 WHERE id=1`)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"task_id":"img_demo","request":{"resolution":"2K"},
		"billing":{"billing_mode":"image","billing_source":"subscription","rate_multiplier":0,"gross_cost_usd":0,"final_cost_usd":0}}}`, get(image, "owner", 200))
	for _, change := range []string{"user_id=2", "user_id=1,team_id=1", "team_id=NULL,video_count=1", "video_count=0,request_id=''"} {
		exec("UPDATE usage_logs SET " + change + " WHERE id=1")
		require.JSONEq(t, `{"code":0,"message":"success","data":{"task_id":"img_demo","request":{},"billing":{}}}`, get(image, "owner", 200))
	}

	exec(`UPDATE video_tasks SET user_deleted_at=?`, now)
	get(video, "owner", 404)
	require.JSONEq(t, charged, get("admin/"+video, "admin", 200))
	exec(`UPDATE video_tasks SET user_deleted_at=NULL,retention_scrubbed_at=?`, now)
	get("admin/"+video, "admin", 404)
	exec(`UPDATE video_tasks SET retention_scrubbed_at=NULL,completed_at=?`, now.Add(-72*time.Hour))
	exec(`UPDATE image_task_logs SET finished_at=?`, now.Add(-72*time.Hour))
	for _, path := range []string{video, image} {
		get(path, "owner", 404)
		get("admin/"+path, "admin", 404)
	}
	exec(`UPDATE video_tasks SET status='in_progress',created_at=?`, now.Add(-95*time.Hour))
	get(video, "owner", 200)
	exec(`UPDATE video_tasks SET created_at=?`, now.Add(-96*time.Hour))
	get("admin/"+video, "admin", 404)
}
