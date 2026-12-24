package routes

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	limiter "github.com/Wei-Shaw/sub2api/internal/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func RegisterTeamRoutes(v1 *gin.RouterGroup, h *handler.Handlers, jwt middleware.JWTAuthMiddleware, optionalJWT middleware.OptionalJWTAuthMiddleware, audit middleware.AuditLogMiddleware, settings *service.SettingService, limits *middleware.PanelRateLimiter, cfg *config.Config, redisClient *redis.Client) {
	if h == nil || h.Team == nil {
		return
	}
	enabled := func(c *gin.Context) {
		ok, err := settings.IsTeamsEnabled(c.Request.Context())
		if err != nil {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "TEAMS_UNAVAILABLE", "Teams settings are unavailable")
			return
		}
		if !ok || cfg.RunMode == config.RunModeSimple {
			middleware.AbortWithError(c, http.StatusForbidden, "TEAMS_DISABLED", "Teams are disabled")
			return
		}
		c.Next()
	}
	v1.GET("/teams/invitations/preview", limits.PublicIP(), gin.HandlerFunc(optionalJWT), middleware.BackendModeUserGuard(settings), enabled, h.Team.GetInvitationPreview)
	attempts := limiter.NewRateLimiter(redisClient)
	verifyLimit := func(c *gin.Context) {
		subject, ok := middleware.GetAuthSubjectFromContext(c)
		if !ok || subject.UserID <= 0 {
			middleware.AbortWithError(c, http.StatusUnauthorized, "UNAUTHORIZED", "Sign in to continue")
			return
		}
		if redisClient == nil {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "TEAMS_UNAVAILABLE", "Verification temporarily unavailable")
			return
		}
		limit, err := attempts.Allow(c.Request.Context(), "team:verification:user:"+strconv.FormatInt(subject.UserID, 10), 10, time.Minute)
		if err != nil {
			middleware.AbortWithError(c, http.StatusServiceUnavailable, "TEAMS_UNAVAILABLE", "Verification temporarily unavailable")
			return
		}
		if !limit.Allowed {
			middleware.AbortWithError(c, http.StatusTooManyRequests, "TEAM_VERIFICATION_RATE_LIMITED", "Too many verification attempts")
			return
		}
		c.Next()
	}
	team := v1.Group("/teams", gin.HandlerFunc(jwt), middleware.BackendModeUserGuard(settings), limits.Global(), gin.HandlerFunc(audit), enabled)
	team.GET("", h.Team.ListMyTeams)
	team.POST("", h.Team.CreateTeam)
	team.GET("/invitations/mine", h.Team.ListMyInvitations)
	team.POST("/invitations/accept", h.Team.AcceptInvitation)
	team.POST("/invitations/:invite_id/accept", h.Team.AcceptInvitationByID)
	team.POST("/invitations/:invite_id/decline", h.Team.DeclineInvitation)
	team.GET("/:id", h.Team.GetTeamDetail)
	team.PATCH("/:id", h.Team.UpdateTeam)
	team.DELETE("/:id", verifyLimit, h.Team.DissolveTeam)
	team.POST("/:id/wallet/deposit", verifyLimit, h.Team.DepositToTeam)
	team.POST("/:id/wallet/withdraw", verifyLimit, h.Team.WithdrawFromTeam)
	team.GET("/:id/wallet/ledger", limits.Heavy(), h.Team.ListWalletLedger)
	team.GET("/:id/members", h.Team.ListMembers)
	team.PATCH("/:id/members/:user_id", h.Team.UpdateMember)
	team.POST("/:id/members/:user_id/reset-quota", h.Team.ResetMemberQuota)
	team.DELETE("/:id/members/:user_id", h.Team.RemoveMember)
	team.POST("/:id/leave", h.Team.LeaveTeam)
	team.POST("/:id/transfer-ownership", verifyLimit, h.Team.TransferOwnership)
	team.GET("/:id/invitations", h.Team.ListTeamInvitations)
	team.POST("/:id/invitations", h.Team.CreateInvitation)
	team.DELETE("/:id/invitations/:invite_id", h.Team.RevokeInvitation)
	team.GET("/:id/usage", limits.Heavy(), h.Team.GetTeamUsage)
	team.POST("/:id/usage/batch", limits.Heavy(), h.Team.GetTeamUsageBatch)
	team.GET("/:id/usage/summary", limits.Heavy(), h.Team.GetTeamUsageSummary)
	team.GET("/:id/usage/members", limits.Heavy(), h.Team.GetTeamMemberUsageBreakdown)
	if h.TeamAPIKey != nil {
		team.GET("/:id/api-keys", h.TeamAPIKey.List)
		team.POST("/:id/api-keys", verifyLimit, h.TeamAPIKey.Create)
		team.PUT("/:id/api-keys/:key_id", verifyLimit, h.TeamAPIKey.Update)
		team.DELETE("/:id/api-keys/:key_id", h.TeamAPIKey.Delete)
	}
}

func registerAdminTeamRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	if h.Admin.Team == nil {
		return
	}
	team := h.Admin.Team
	g := admin.Group("/teams")
	g.GET("", team.List)
	g.GET("/:id", team.Get)
	g.PUT("/:id", team.Update)
	g.POST("/:id/status", team.SetStatus)
	g.POST("/:id/balance", team.AdjustBalance)
	g.GET("/:id/members", team.ListMembers)
	g.DELETE("/:id/members/:user_id", team.RemoveMember)
	g.GET("/:id/usage", team.ListUsage)
	g.GET("/:id/usage/summary", team.GetUsageSummary)
	g.GET("/:id/ledger", team.ListLedger)
	g.DELETE("/:id", team.Dissolve)
	admin.GET("/users/:id/teams", team.ListUserTeams)
}
