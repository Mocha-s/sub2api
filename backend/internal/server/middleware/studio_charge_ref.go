package middleware

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// StudioChargeRef consumes the private header before logging, cloning or forwarding the request.
func StudioChargeRef() gin.HandlerFunc {
	return func(c *gin.Context) {
		const header = "X-Studio-Charge-Ref"
		values := c.Request.Header.Values(header)
		if len(values) == 0 {
			c.Next()
			return
		}
		c.Request.Header.Del(header)
		ref, ok := service.ParseStudioChargeRef(values)
		if !ok {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": "Send X-Studio-Charge-Ref once, using 1–128 ASCII letters, digits, dots, underscores or hyphens."}})
			return
		}
		c.Request = c.Request.WithContext(service.WithStudioChargeRef(c.Request.Context(), ref))
		c.Next()
	}
}
