package routes

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// 认证失败的订单重试仅可从数据库读取；正常请求仍由原中间件完成资金检查。
func canvasReplayAwareAuth(auth middleware.APIKeyAuthMiddleware, h *handler.Handlers) middleware.APIKeyAuthMiddleware {
	replay := func(c *gin.Context, key *service.APIKey) bool {
		if h.Gateway == nil || h.VideoTask == nil || key.GroupID == nil {
			return false
		}
		ctx := c.Request.Context()
		ch, err := h.Gateway.ExclusiveMediaBinding(ctx, *key.GroupID)
		if err != nil || ch == nil || len(ch.GroupIDs) != 1 || ch.GroupIDs[0] != *key.GroupID || h.Gateway.AuthorizeExclusiveMedia(ctx, key, true) != nil {
			return false
		}
		return h.VideoTask.ReplayCanvasVideo(c, key, ch.ID)
	}
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodPost && (c.FullPath() == "/v1/videos" || c.FullPath() == "/videos") {
			c.Set(middleware.CanvasVideoReplayOnBillingLimit, replay)
		}
		auth(c)
	}
}

// 路由模板来自 Gin 注册表；不得按用户提交的路径子串开放其他协议。
func exclusiveMediaGateway(h *handler.GatewayHandler, videos *handler.VideoTaskHandler, subscriptions *service.SubscriptionService) gin.HandlerFunc {
	return func(c *gin.Context) {
		key, ok := middleware.GetAPIKeyFromContext(c)
		if !ok || key == nil || key.Group == nil || h == nil {
			if rejectCanvasProbe(c) {
				return
			}
			c.Next()
			return
		}
		ch, err := h.ExclusiveMediaBinding(c.Request.Context(), key.Group.ID)
		if err != nil {
			status := http.StatusServiceUnavailable
			if errors.Is(err, service.ErrExclusiveMediaUnavailable) {
				status = http.StatusNotFound
			}
			c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"message": "Media channel unavailable"}})
			return
		}
		if ch == nil {
			if rejectCanvasProbe(c) {
				return
			}
			c.Next()
			return
		}
		if err := h.AuthorizeExclusiveMedia(c.Request.Context(), key, middleware.IsCanvasVideoParentRead(c)); err != nil {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": gin.H{"type": "permission_error", "message": "Media channel unavailable"}})
			return
		}
		path := strings.TrimPrefix(c.FullPath(), "/v1/")
		path = strings.TrimPrefix(path, "/")
		method := c.Request.Method
		deny := func() {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Model or endpoint is unavailable for this group"}})
		}
		image := path == "images/generations" || path == "images/edits" || path == "images/generations/async" || path == "images/edits/async"
		video := path == "videos" || path == "videos/estimate" || path == "video/generations" || path == "video/generations/estimate"
		listing := method == http.MethodGet && (path == "models" || path == "models/:model")
		canvasParent := strings.HasPrefix(c.Param("request_id"), "task_canvas_")
		canvasMode := service.CanvasVideoEnabled(ch)
		if canvasParent || (canvasMode && (listing || c.Request.Method == http.MethodPost && (video || image))) {
			if videos == nil || (!ch.IsActive() && !canvasParent) {
				deny()
				return
			}
			videos.CanvasVideo(c, key, ch, path)
			c.Abort()
			return
		}
		if !canvasMode && rejectCanvasProbe(c) {
			return
		}
		if !listing && (method != http.MethodPost || (!image && !video)) {
			// 查已提交任务继续沿用原 handler 的用户归属检查，不授予新任务入口或原生 Grok 查询。
			lifecycle := false
			switch path {
			case "usage", "sub2api/billing", "videos", "video/generations", "images/tasks/:task_id":
				lifecycle = method == http.MethodGet
			case "videos/:request_id", "video/generations/:request_id", "videos/:request_id/content", "video/generations/:request_id/content", "videos/:request_id/cancel", "video/generations/:request_id/cancel", "videos/:request_id/refresh", "video/generations/:request_id/refresh":
				lifecycle = isLocalDurableVideoTaskID(c.Param("request_id"))
			}
			if lifecycle {
				c.Request = c.Request.WithContext(service.WithResolvedTargetPlatform(c.Request.Context(), service.PlatformOpenAI))
				c.Next()
				return
			}
			deny()
			return
		}
		if method == http.MethodPost && (path == "videos" || path == "video/generations") && videos != nil && videos.TryExclusiveReplay(c, key, path == "video/generations") {
			c.Abort()
			return
		}
		catalog, err := h.DeriveExclusiveMedia(c.Request.Context(), key.Group, ch)
		if err != nil {
			if errors.Is(err, service.ErrExclusiveMediaUnavailable) {
				deny()
			} else {
				c.AbortWithStatusJSON(503, gin.H{"error": gin.H{"message": "Media channel unavailable"}})
			}
			return
		}
		if method == http.MethodGet && (path == "models" || path == "models/:model") {
			data := make([]gin.H, 0, len(catalog.Offers))
			for _, o := range catalog.Offers {
				model := gin.H{"id": o.PublicModel, "object": "model", "owned_by": o.SourceGroup.Platform}
				if path == "models/:model" && c.Param("model") == o.PublicModel {
					c.AbortWithStatusJSON(200, model)
					return
				}
				data = append(data, model)
			}
			if path == "models/:model" {
				deny()
				return
			}
			c.AbortWithStatusJSON(200, gin.H{"object": "list", "data": data})
			return
		}
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			status := http.StatusBadRequest
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				status = http.StatusRequestEntityTooLarge
			}
			c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"message": "Cannot read request body"}})
			return
		}
		requestmodel.ResetRequestBody(c.Request, body)
		models := requestmodel.FromBodyCandidates(c.FullPath(), c.GetHeader("Content-Type"), body)
		if len(models) == 0 && image {
			models = []string{"gpt-image-2"}
		}
		if len(models) == 0 {
			deny()
			return
		}
		offer := catalog.Lookup(models[0])
		if offer == nil || image != (offer.Pricing.BillingMode == service.BillingModeImage) {
			deny()
			return
		}
		for _, candidate := range models {
			if candidate != offer.PublicModel {
				deny()
				return
			}
		}
		if key.TeamID != nil {
			if !service.TeamGatewayGroupAllowed(catalog.SalesGroup) || !service.TeamGatewayGroupAllowed(offer.SourceGroup) {
				deny()
				return
			}
		} else if catalog.SalesGroup.IsSubscriptionType() {
			if subscriptions == nil || !installCompositeTargetSubscription(c, service.ExclusiveSalesKey(key, catalog.SalesGroup), subscriptions) {
				if !c.IsAborted() {
					deny()
				}
				return
			}
		} else if key.User == nil || key.User.Balance <= 0 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": gin.H{"type": "insufficient_balance", "message": "Insufficient account balance"}})
			return
		}
		ctx := service.WithExclusiveMediaOffer(c.Request.Context(), offer)
		ctx = service.WithResolvedTargetPlatform(ctx, offer.SourceGroup.Platform)
		ctx = service.WithEffectiveCompositeGroup(ctx, offer.SourceGroup)
		k := *key
		k.GroupID = &offer.SourceGroup.ID
		k.Group = offer.SourceGroup
		c.Set(string(middleware.ContextKeyAPIKey), &k)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// 防止配置切换时，一个旧聚合路由把未授权的普通 Key 当成销售组 Key。
func rejectIndirectMediaSale(c *gin.Context, h *handler.GatewayHandler, d service.CompositeRouteDecision) bool {
	if h == nil || d.TargetGroupID == nil {
		return false
	}
	ch, err := h.ExclusiveMediaBinding(c.Request.Context(), *d.TargetGroupID)
	if ch == nil && err == nil {
		return false
	}
	c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Media model unavailable"}})
	return true
}

// 保留的画布 ID 必须在普通视频适配器和透传分支之前拒绝。
func rejectCanvasProbe(c *gin.Context) bool {
	deny := func() bool {
		c.Header("Cache-Control", "private, no-store")
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "not_found_error", "message": "Model or endpoint is unavailable for this group"}})
		return true
	}
	actionModel, _, _ := strings.Cut(strings.TrimPrefix(c.Param("modelAction"), "/"), ":")
	if service.IsCanvasVideoStrategyID(actionModel) || service.IsCanvasVideoStrategyID(c.Query("model")) || service.IsCanvasVideoStrategyID(c.Param("model")) || strings.HasPrefix(c.Param("request_id"), "task_canvas_") {
		return deny()
	}
	if c.Request.Method != http.MethodPost || actionModel != "" || c.Param("request_id") != "" {
		return false
	}
	body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		status := http.StatusBadRequest
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"type": "invalid_request_error", "message": "Cannot read request body"}})
		return true
	}
	requestmodel.ResetRequestBody(c.Request, body)
	for _, id := range requestmodel.FromBodyCandidates(c.FullPath(), c.GetHeader("Content-Type"), body) {
		if service.IsCanvasVideoStrategyID(id) {
			return deny()
		}
	}
	return false
}
