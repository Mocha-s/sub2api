package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestStudioChargeRefIngress(t *testing.T) {
	r := gin.New()
	r.Use(StudioChargeRef())
	r.POST("/v1/messages", func(c *gin.Context) {
		require.Empty(t, c.Request.Header.Values("X-Studio-Charge-Ref"))
		c.String(200, service.StudioChargeRefFromContext(c.Request.Context()))
	})
	for _, values := range [][]string{nil, {"abc.XY_7-9"}, {strings.Repeat("A", 128)}, {""}, {"abc", "abc"}, {"a,b"}, {"%zz"}, {" "}, {"中文"}, {strings.Repeat("A", 129)}} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		for _, v := range values {
			req.Header.Add("x-studio-charge-ref", v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		switch {
		case values == nil:
			require.Equal(t, 200, w.Code)
			require.Empty(t, w.Body.String())
		case values[0] == "abc.XY_7-9" || values[0] == strings.Repeat("A", 128):
			require.Equal(t, 200, w.Code)
			require.Equal(t, values[0], w.Body.String())
		default:
			require.Equal(t, 400, w.Code, values)
		}
	}
}
