package handler

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type canvasVideoAPI interface {
	List(context.Context, service.CanvasVideoScope) ([]service.CanvasVideoStrategy, error)
	Estimate(context.Context, service.CanvasVideoScope, []byte) (*service.CanvasVideoQuote, error)
	Create(context.Context, service.CanvasVideoScope, []byte, string) (*service.CanvasVideoJob, error)
	Replay(context.Context, service.CanvasVideoScope, []byte, string) (*service.CanvasVideoJob, error)
	Get(context.Context, service.CanvasVideoScope, string) (*service.CanvasVideoJob, error)
}
type canvasVideoContent interface {
	Content(context.Context, service.CanvasVideoScope, string, http.Header, string) (*service.VideoContentStream, error)
}

func canvasError(c *gin.Context, err error) {
	status := infraerrors.Code(err)
	if status < 400 || status >= 500 {
		videoTaskErrorResponse(c, 503, "server_error", "Video service unavailable")
		return
	}
	if status == 404 || errors.Is(err, service.ErrCanvasVideoNotFound) {
		videoTaskErrorResponse(c, 404, "not_found_error", "Model or endpoint is unavailable for this group")
		return
	}
	videoTaskErrorResponse(c, status, "invalid_request_error", infraerrors.Message(err))
}

// ReplayCanvasVideo 只在资金检查拦截后查询幂等订单，未命中则保留原计费错误。
func (h *VideoTaskHandler) ReplayCanvasVideo(c *gin.Context, key *service.APIKey, channelID int64) bool {
	if h == nil || h.canvas == nil || key.GroupID == nil || key.Group == nil || *key.GroupID != key.Group.ID {
		return false
	}
	ct, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || ct != "application/json" {
		return false
	}
	body, ok := readVideoTaskBody(c)
	if !ok {
		return true
	}
	if !service.IsCanvasVideoStrategyID(gjson.GetBytes(body, "model").String()) {
		return false
	}
	scope := service.CanvasVideoScope{UserID: key.UserID, APIKeyID: key.ID, TeamID: key.TeamID, TeamKeyHash: key.TeamKeyHash, SalesGroupID: key.Group.ID, ChannelID: channelID}
	j, err := h.canvas.Replay(c.Request.Context(), scope, body, c.GetHeader("Idempotency-Key"))
	if j == nil && err == nil {
		return false
	}
	c.Header("Cache-Control", "private, no-store")
	if err != nil {
		canvasError(c, err)
	} else {
		c.JSON(http.StatusAccepted, canvasPublicJob(j))
	}
	return true
}

// 调用方已按销售 Key 验权。每次按四重归属读写，不接收客户端提供的组/用户 ID。
func (h *VideoTaskHandler) CanvasVideo(c *gin.Context, key *service.APIKey, ch *service.Channel, path string) {
	c.Header("Cache-Control", "private, no-store")
	ctx := c.Request.Context()
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID != key.UserID || key.Group == nil || key.GroupID == nil || *key.GroupID != key.Group.ID || ch.SourceGroupID == nil || len(ch.GroupIDs) != 1 || ch.GroupIDs[0] != key.Group.ID {
		canvasError(c, service.ErrCanvasVideoNotFound)
		return
	}
	if h == nil || h.canvas == nil {
		videoTaskErrorResponse(c, 503, "server_error", "Video service unavailable")
		return
	}
	scope := service.CanvasVideoScope{UserID: key.UserID, APIKeyID: key.ID, TeamID: key.TeamID, TeamKeyHash: key.TeamKeyHash, SalesGroupID: key.Group.ID, ChannelID: ch.ID}
	if c.Request.Method == http.MethodGet && (path == "models" || path == "models/:model") {
		models, err := h.canvas.List(ctx, scope)
		if err != nil {
			canvasError(c, err)
			return
		}
		items := make([]gin.H, 0, len(models))
		for _, m := range models {
			item := gin.H{"id": m.ID, "object": "model", "owned_by": "sub2api", "family": m.Family, "strategy": m.Mode}
			if path == "models/:model" && c.Param("model") == m.ID {
				c.JSON(200, item)
				return
			}
			items = append(items, item)
		}
		if path == "models/:model" {
			canvasError(c, service.ErrCanvasVideoNotFound)
			return
		}
		c.JSON(200, gin.H{"object": "list", "data": items})
		return
	}
	if id := c.Param("request_id"); strings.HasPrefix(id, "task_canvas_") {
		switch {
		case c.Request.Method == http.MethodGet && path == "videos/:request_id":
			j, err := h.canvas.Get(ctx, scope, id)
			if err != nil {
				canvasError(c, err)
				return
			}
			c.JSON(200, canvasPublicJob(j))
		case (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) && path == "videos/:request_id/content":
			if h.canvasContent == nil {
				videoTaskErrorResponse(c, 503, "server_error", "Video content unavailable")
				return
			}
			headers := http.Header{}
			if v := c.GetHeader("Range"); v != "" {
				headers.Set("Range", v)
			}
			stream, err := h.canvasContent.Content(ctx, scope, id, headers, c.Request.Method)
			if err != nil {
				if errors.Is(err, service.ErrCanvasVideoNotFound) {
					canvasError(c, err)
				} else {
					videoTaskErrorResponse(c, http.StatusBadGateway, "server_error", "Video content is unavailable")
				}
				return
			}
			if stream == nil || strings.TrimSpace(stream.ContentType) == "" {
				if stream != nil && stream.Body != nil {
					_ = stream.Body.Close()
				}
				videoTaskErrorResponse(c, http.StatusBadGateway, "server_error", "Video content is unavailable")
				return
			}
			writeVideoTaskContentStream(c, stream)
		default:
			canvasError(c, service.ErrCanvasVideoNotFound)
		}
		return
	}
	if c.Request.Method != http.MethodPost || (path != "videos" && path != "videos/estimate") {
		canvasError(c, service.ErrCanvasVideoNotFound)
		return
	}
	ct, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || ct != "application/json" {
		videoTaskErrorResponse(c, 415, "invalid_request_error", "Canvas video requires application/json")
		return
	}
	body, ok := readVideoTaskBody(c)
	if !ok {
		return
	}
	model := gjson.GetBytes(body, "model").String()
	if !service.IsCanvasVideoStrategyID(model) {
		canvasError(c, service.ErrCanvasVideoNotFound)
		return
	}
	if !h.checkSecurityAuditBeforeSubmit(c, key, body) {
		return
	}
	if path == "videos/estimate" {
		q, err := h.canvas.Estimate(ctx, scope, body)
		if err != nil {
			canvasError(c, err)
			return
		}
		c.JSON(200, gin.H{"object": "video.estimate", "model": q.Model, "quote_id": q.ID, "expires_at": q.ExpiresAt, "currency": "USD", "actual_cost_usd": q.Price})
		return
	}
	j, err := h.canvas.Create(ctx, scope, body, c.GetHeader("Idempotency-Key"))
	if err != nil {
		canvasError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, canvasPublicJob(j))
}
func canvasPublicJob(j *service.CanvasVideoJob) gin.H {
	state := j.Status
	switch state {
	case "completed", "failed", "cancelled", "expired", "in_progress":
	default:
		state = "queued"
	}
	out := gin.H{"id": j.ID, "task_id": j.ID, "object": "video", "model": j.Model, "status": state, "progress": j.Progress, "created_at": j.CreatedAt.Unix()}
	if state == "completed" {
		out["result_url"] = "/v1/videos/" + j.ID + "/content"
	}
	if state == "failed" || state == "expired" {
		out["error"] = gin.H{"code": "generation_failed", "message": "Video generation did not complete"}
	}
	return out
}
