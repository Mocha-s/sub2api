package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type CanvasServiceHandler struct{ canvas *service.CanvasService }

func NewCanvasServiceHandler(canvas *service.CanvasService) *CanvasServiceHandler {
	return &CanvasServiceHandler{canvas: canvas}
}

func (h *CanvasServiceHandler) Groups(c *gin.Context) {
	groups, err := h.canvas.Groups(c.Request.Context())
	if !response.ErrorFrom(c, err) {
		response.Success(c, groups)
	}
}

func (h *CanvasServiceHandler) Group(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.ErrorFrom(c, service.ErrGroupNotFound)
		return
	}
	g, err := h.canvas.Group(c.Request.Context(), id)
	if !response.ErrorFrom(c, err) {
		response.Success(c, g)
	}
}

func (h *CanvasServiceHandler) UpsertGroup(c *gin.Context) {
	var in service.CanvasGroupInput
	if c.ShouldBindJSON(&in) != nil {
		response.ErrorFrom(c, service.ErrCanvasInvalidInput)
		return
	}
	g, err := h.canvas.UpsertGroup(c.Request.Context(), in)
	if !response.ErrorFrom(c, err) {
		response.Success(c, g)
	}
}

func (h *CanvasServiceHandler) EnsureKey(team bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in service.CanvasKeyInput
		if c.ShouldBindJSON(&in) != nil {
			response.ErrorFrom(c, service.ErrCanvasInvalidInput)
			return
		}
		key, err := h.canvas.EnsureKey(c.Request.Context(), in, team)
		if !response.ErrorFrom(c, err) {
			response.Success(c, key)
		}
	}
}

func (h *CanvasServiceHandler) KeyStatus(team bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := strconv.ParseInt(c.Param("id"), 10, 64)
		if err != nil || id <= 0 {
			response.ErrorFrom(c, service.ErrAPIKeyNotFound)
			return
		}
		uid, err := strconv.ParseInt(c.Query("user_id"), 10, 64)
		if err != nil || uid <= 0 {
			response.ErrorFrom(c, service.ErrCanvasInvalidInput)
			return
		}
		var tid int64
		if team {
			tid, err = strconv.ParseInt(c.Query("team_id"), 10, 64)
			if err != nil || tid <= 0 {
				response.ErrorFrom(c, service.ErrCanvasInvalidInput)
				return
			}
		}
		key, err := h.canvas.KeyStatus(c.Request.Context(), id, uid, tid)
		if !response.ErrorFrom(c, err) {
			response.Success(c, key)
		}
	}
}
