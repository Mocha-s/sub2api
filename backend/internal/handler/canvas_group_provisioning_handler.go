package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CanvasGroupProvisioningHandler struct {
	service *service.CanvasGroupProvisioningService
}

func NewCanvasGroupProvisioningHandler(svc *service.CanvasGroupProvisioningService) *CanvasGroupProvisioningHandler {
	return &CanvasGroupProvisioningHandler{service: svc}
}

func (h *CanvasGroupProvisioningHandler) Ensure(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}
	var req struct {
		Purpose string `json:"purpose" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	result, err := h.service.Ensure(c.Request.Context(), subject.UserID, req.Purpose)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}
