package routes

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanvasVideoOrdinaryKeyCannotProbeStrategy(t *testing.T) {
	router := newGatewayRoutesTestRouter()
	for _, path := range []string{"/v1/videos/estimate", "/v1/videos", "/videos", "/v1/chat/completions", "/v1/images/generations", "/v1/messages", "/v1/videos/edits", "/api/v3/contents/generations/tasks", "/v1/videos/task_canvas_00000000000000000000000000000001/content"} {
		t.Run(path, func(t *testing.T) {
			method := "POST"
			if strings.HasSuffix(path, "/content") {
				method = "GET"
			}
			req := httptest.NewRequest(method, path, strings.NewReader(`{"model":"seedance-2.0-reliable","prompt":"test"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, 404, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), "seedance-2.0-reliable")
		})
	}
}
