package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

func CanvasServiceAuth(cfg *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if cfg == nil || cfg.Canvas.ServiceKey == "" {
			response.ErrorWithDetails(c, http.StatusServiceUnavailable, "Canvas service is not configured", "CANVAS_SERVICE_NOT_CONFIGURED", nil)
			c.Abort()
			return
		}
		expected := sha256.Sum256([]byte(cfg.Canvas.ServiceKey))
		provided := sha256.Sum256([]byte(c.GetHeader("X-Canvas-Service-Key")))
		if subtle.ConstantTimeCompare(expected[:], provided[:]) != 1 {
			response.ErrorWithDetails(c, http.StatusUnauthorized, "Unauthorized", "UNAUTHORIZED", nil)
			c.Abort()
			return
		}
		c.Next()
	}
}
