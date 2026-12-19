package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func RegisterCanvasServiceRoutes(v1 *gin.RouterGroup, h *handler.CanvasServiceHandler, cfg *config.Config) {
	canvas := v1.Group("/canvas/service", middleware.CanvasServiceAuth(cfg))
	canvas.GET("/groups", h.Groups)
	canvas.GET("/groups/:id", h.Group)
	canvas.PUT("/groups", h.UpsertGroup)
	canvas.POST("/keys/ensure", h.EnsureKey(false))
	canvas.GET("/keys/:id", h.KeyStatus(false))
	canvas.POST("/team-keys/ensure", h.EnsureKey(true))
	canvas.GET("/team-keys/:id", h.KeyStatus(true))
}
