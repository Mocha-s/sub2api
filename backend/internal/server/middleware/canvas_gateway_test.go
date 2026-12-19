package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCanvasDisabledGroupTaskReads(t *testing.T) {
	g := &service.Group{ID: 8, HiddenFromUsers: true, IsExclusive: true, Status: "inactive"}
	k := &service.APIKey{Source: "canvas", GroupID: &g.ID, Group: g, User: &service.User{RestrictPublicGroups: true}}
	require.True(t, validateAPIKeyGroupAllowed(k))
	k.Source = "user"
	require.False(t, validateAPIKeyGroupAllowed(k))
	k.Source = "canvas"
	g.HiddenFromUsers = false
	require.False(t, validateAPIKeyGroupAllowed(k))
	g.ManagedBy = "canvas"
	require.True(t, validateAPIKeyGroupAllowed(k))
	for _, prefix := range []string{"", "/v1"} {
		for _, path := range []string{"/videos/task_1", "/videos/task_1/content", "/video/generations/x", "/video/generations/x/content", "/images/tasks/x", "/videos", "/video/generations", "/videos/x/refresh", "/videos/x/cancel", "/images/generations", "/chat/completions"} {
			for _, method := range []string{"GET", "POST", "DELETE"} {
				read := method == "GET" && (path == "/videos/task_1" || path == "/videos/task_1/content" || path == "/video/generations/x" || path == "/video/generations/x/content" || path == "/images/tasks/x")
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(method, prefix+path, nil)
				require.Equal(t, !read, abortIfAPIKeyGroupUnavailable(c, k), method+" "+prefix+path)
				if !read {
					require.Equal(t, 403, w.Code)
					require.Contains(t, w.Body.String(), "GROUP_DISABLED")
				}
			}
		}
	}
	r := gin.New()
	r.HEAD("/videos/:request_id/content", func(c *gin.Context) {
		if !abortIfAPIKeyGroupUnavailable(c, k) {
			c.Status(204)
		}
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("HEAD", "/videos/task_canvas_1/content", nil))
	require.Equal(t, 204, w.Code)
	for _, deleted := range []*service.Group{nil, {ID: 8, Status: "deleted"}} {
		k.Group = deleted
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/v1/videos/task_1/content", nil)
		require.True(t, abortIfAPIKeyGroupUnavailable(c, k))
		require.Contains(t, w.Body.String(), "GROUP_DELETED")
	}
}
