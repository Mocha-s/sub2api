package handler

import (
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// ModelPlazaHandler 处理「模型广场」查询。
//
// 广场路由挂广场专用可选认证（middleware.NewModelPlazaOptionalAuth）：匿名可访问
// （除非 require_auth 开启），带 JWT 或 API key 则识别为对应用户。可见性规则
// （橱窗语义，与「可用渠道」的可绑定语义不同）：
//   - 匿名：仅非专属分组（订阅型照常展示）；
//   - 登录：非专属分组 + user_allowed_groups 授权或持有有效订阅的专属分组；
//     若该用户开启了公开分组限制，则公开分组同样需要落在授权集合内。
type ModelPlazaHandler struct {
	plazaService   *service.ModelPlazaService
	apiKeyService  *service.APIKeyService
	settingService *service.SettingService
}

// NewModelPlazaHandler 创建模型广场 handler。
func NewModelPlazaHandler(
	plazaService *service.ModelPlazaService,
	apiKeyService *service.APIKeyService,
	settingService *service.SettingService,
) *ModelPlazaHandler {
	return &ModelPlazaHandler{
		plazaService:   plazaService,
		apiKeyService:  apiKeyService,
		settingService: settingService,
	}
}

// modelPlazaOfficialPricing 官方参考价（USD per token，与计费目录同源）。
type modelPlazaOfficialPricing struct {
	InputPrice        *float64 `json:"input_price"`
	OutputPrice       *float64 `json:"output_price"`
	CacheWritePrice   *float64 `json:"cache_write_price"`
	CacheWrite1hPrice *float64 `json:"cache_write_1h_price,omitempty"`
	CacheReadPrice    *float64 `json:"cache_read_price"`
	// Intervals 官方长上下文阶梯，仅多档模型给出。
	Intervals []userPricingIntervalDTO `json:"intervals,omitempty"`
}

// modelPlazaTimePricingPeriod 分时倍率时段（配置时区当天 [start, end)）。
type modelPlazaTimePricingPeriod struct {
	StartTime  string  `json:"start_time"`
	EndTime    string  `json:"end_time"`
	Multiplier float64 `json:"multiplier"`
}

// modelPlazaTimePricing 计费会生效的分时倍率（仅倍率 ≠ 1 的时段）。
// WeekdaysOnly 为 true 时时段仅周一至周五生效，周末整天按标准价计费。
type modelPlazaTimePricing struct {
	Timezone     string                        `json:"timezone"`
	WeekdaysOnly bool                          `json:"weekdays_only,omitempty"`
	Periods      []modelPlazaTimePricingPeriod `json:"periods"`
}

// modelPlazaModel 广场模型条目：实收口径展示定价（白名单形态）+ 官方参考价。
type modelPlazaModel struct {
	Name            string                     `json:"name"`
	Description     string                     `json:"description,omitempty"`
	Platform        string                     `json:"platform"`
	Pricing         *userSupportedModelPricing `json:"pricing"`
	OfficialPricing *modelPlazaOfficialPricing `json:"official_pricing"`
	// LongContextBasis 多档时的计价基准："whole_request"（整单按档）| "marginal"（仅超出部分）。
	LongContextBasis string `json:"long_context_basis,omitempty"`
	// TimePricing 分时倍率时段，落在时段内的请求整单乘倍率；无分时省略。
	TimePricing *modelPlazaTimePricing `json:"time_pricing,omitempty"`
	Status      *modelPlazaModelStatus `json:"status,omitempty"`
	// RateMultiplier 为已含专属倍率的模型报价倍率；省略时使用当前分组规则。
	RateMultiplier *float64 `json:"rate_multiplier,omitempty"`
	Recommended    bool     `json:"recommended,omitempty"`
	BestValue      bool     `json:"best_value,omitempty"`
	rankRate       float64  // 原始成功率，未知为 -1；不改变公开状态字段的精度。
}

// modelPlazaModelStatus 上游可用状态；不含上游身份。成功率为 0–100 的整数。
type modelPlazaModelStatus struct {
	Level               string                         `json:"level"`
	SuccessRate         *int                           `json:"success_rate,omitempty"`
	CompletionSeconds   *int                           `json:"completion_seconds,omitempty"`
	CompletionStatistic string                         `json:"completion_statistic,omitempty"`
	History             *service.UpstreamStatusHistory `json:"history,omitempty"`
	WindowMinutes       int                            `json:"window_minutes"`
	UpdatedAt           time.Time                      `json:"updated_at"`
}

func toModelPlazaModelStatus(s *service.UpstreamModelStatus) *modelPlazaModelStatus {
	if s == nil {
		return nil
	}
	round := func(v *float64) *int {
		if v == nil {
			return nil
		}
		n := int(math.Round(*v))
		return &n
	}
	return &modelPlazaModelStatus{
		Level: s.Level, SuccessRate: round(s.SuccessRate), CompletionSeconds: round(s.CompletionSeconds),
		CompletionStatistic: s.CompletionStatistic, History: s.History,
		WindowMinutes: s.WindowMinutes, UpdatedAt: s.UpdatedAt.UTC(),
	}
}

// modelPlazaGroup 广场分组条目（白名单字段）。
type modelPlazaGroup struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Platform           string   `json:"platform"`
	SubscriptionType   string   `json:"subscription_type"`
	RateMultiplier     float64  `json:"rate_multiplier"`
	UserRateMultiplier *float64 `json:"user_rate_multiplier,omitempty"`
	PeakRateEnabled    bool     `json:"peak_rate_enabled"`
	PeakStart          string   `json:"peak_start"`
	PeakEnd            string   `json:"peak_end"`
	PeakRateMultiplier float64  `json:"peak_rate_multiplier"`
	IsExclusive        bool     `json:"is_exclusive"`
	// 生图独立倍率：为 true 时图片计费模型的实付倍率取 ImageRateMultiplier，
	// 不取分组/用户专属倍率。
	ImageRateIndependent bool    `json:"image_rate_independent"`
	ImageRateMultiplier  float64 `json:"image_rate_multiplier"`
	VideoRateIndependent bool    `json:"video_rate_independent"`
	VideoRateMultiplier  float64 `json:"video_rate_multiplier"`
	// 分组是否启用长上下文阶梯计费；关闭时模型实付列只展示最低档/基础价。
	LongContextPricingEnabled bool              `json:"long_context_pricing_enabled"`
	Models                    []modelPlazaModel `json:"models"`
}

// modelPlazaResponse 广场页响应。
type modelPlazaResponse struct {
	Description   string                  `json:"description"`
	Groups        []modelPlazaGroup       `json:"groups"`
	PricingTeams  []modelPlazaPricingTeam `json:"pricing_teams,omitempty"`
	PricingTeamID int64                   `json:"pricing_team_id,omitempty"`
}

type modelPlazaPricingTeam struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// 仅网页登录可选报价团队。未选择时仅在唯一可用团队下自动匹配，0 始终表示个人价。
func (h *ModelPlazaHandler) webPricingUser(c *gin.Context, userID int64, out *modelPlazaResponse) (int64, error) {
	raw, explicit := c.GetQueryArray("team_id")
	var selected int64
	if explicit {
		id, err := strconv.ParseInt(raw[0], 10, 64)
		if err != nil || id < 0 || len(raw) != 1 {
			return 0, service.ErrTeamInvalidInput
		}
		selected = id
	}
	teams, err := h.apiKeyService.ListPlazaPricingTeams(c.Request.Context(), userID)
	if err != nil {
		return 0, err
	}
	if !explicit && len(teams) > 0 {
		selected = teams[0].ID
	}
	for _, team := range teams {
		out.PricingTeams = append(out.PricingTeams, modelPlazaPricingTeam{ID: team.ID, Name: team.Name})
		if team.ID == selected {
			out.PricingTeamID = team.ID
			userID = team.OwnerUserID
		}
	}
	if selected != out.PricingTeamID {
		return 0, service.ErrTeamForbidden
	}
	return userID, nil
}

// Get 返回模型广场数据。
// GET /api/v1/model-plaza
func (h *ModelPlazaHandler) Get(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	if h.settingService == nil {
		response.NotFound(c, "Model plaza is not enabled")
		return
	}
	rt := h.settingService.GetModelPlazaRuntime(c.Request.Context())
	if !rt.Enabled {
		response.NotFound(c, "Model plaza is not enabled")
		return
	}

	subject, authed := middleware.GetAuthSubjectFromContext(c)
	if rt.RequireAuth && !authed {
		response.Unauthorized(c, "Authentication required")
		return
	}
	interactive := authed && !isTeamMachineAuth(c)
	if _, explicit := c.GetQuery("team_id"); explicit && !interactive {
		response.ErrorFrom(c, service.ErrTeamForbidden)
		return
	}

	groups, err := h.plazaService.ListGroups(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// allowedGroups == nil 表示匿名；登录用户恒为非 nil（可能为空集合）。
	var allowedGroups map[int64]struct{}
	var restrictPublicGroups bool
	var userRates map[int64]float64
	var personalRates map[int64]float64
	out := modelPlazaResponse{Description: rt.Description}
	apiKey, _ := middleware.GetAPIKeyFromContext(c)
	canvasKey := authed && apiKey != nil && apiKey.Source == service.APIKeySourceCanvas
	if authed && !canvasKey {
		allowedGroups, restrictPublicGroups, err = h.apiKeyService.GetUserGroupVisibility(c.Request.Context(), subject.UserID)
		if err != nil {
			// 可见性数据拿不到时不能静默降级成匿名视图（会错漏专属分组），直接报错。
			response.ErrorFrom(c, err)
			return
		}
	}
	if authed {
		rateUserID := apiKey.RateUserID(subject.UserID)
		if interactive {
			rateUserID, err = h.webPricingUser(c, subject.UserID, &out)
			if response.ErrorFrom(c, err) {
				return
			}
		}
		if rateUserID > 0 {
			userRates, err = h.apiKeyService.PlazaGroupRates(c.Request.Context(), rateUserID)
			if err != nil {
				slog.Warn("model_plaza_user_rates_failed", "error", err, "user_id", rateUserID)
				if out.PricingTeamID != 0 || (apiKey != nil && apiKey.TeamID != nil) {
					response.ErrorFrom(c, service.ErrServiceUnavailable)
					return
				}
				userRates = nil
			}
		}
		if interactive && out.PricingTeamID != 0 {
			personalRates, err = h.apiKeyService.GetUserGroupRates(c.Request.Context(), subject.UserID)
			if err != nil {
				slog.Warn("model_plaza_personal_rates_failed", "error", err, "user_id", subject.UserID)
				response.ErrorFrom(c, service.ErrServiceUnavailable)
				return
			}
		}
	}

	visible := filterPlazaVisibleGroups(groups, allowedGroups, restrictPublicGroups)
	if out.PricingTeamID == 0 && apiKey != nil {
		switch {
		case canvasKey:
			visible = nil
			if apiKey.GroupID != nil {
				bound := filterPlazaBoundGroup(groups, *apiKey.GroupID)
				if len(bound) > 0 {
					g := bound[0]
					switch {
					case apiKey.TeamID != nil && g.SubscriptionType != service.SubscriptionTypeStandard:
						visible = nil
					case g.IsCanvasManaged():
						visible = bound
					default:
						allowedGroups, restrictPublicGroups, err = h.apiKeyService.GetUserGroupVisibility(c.Request.Context(), subject.UserID)
						if err != nil {
							response.ErrorFrom(c, err)
							return
						}
						visible = filterPlazaVisibleGroups(bound, allowedGroups, restrictPublicGroups)
					}
				}
			}
		case apiKey.TeamID != nil:
			// 团队 Key 按所有者取价，只展示成员可见的绑定标准分组。
			visible = filterPlazaTeamKeyGroups(visible, apiKey.GroupID)
		case apiKey.GroupID != nil:
			// 个人 Key 只在绑定分组计费：只展示该分组（用户专属倍率照常），否则同一模型
			// 出现在多个分组、价格各异，调用方无从判断按哪个计费。
			visible = filterPlazaBoundGroup(visible, *apiKey.GroupID)
		}
	}

	// 广场可匿名访问，分组文案随请求语言变化，提示中间缓存按语言区分。
	// 追加而非覆盖：CORS 中间件已为具体来源写入 Vary: Origin。
	c.Writer.Header().Add("Vary", "Accept-Language")
	teamPricing := out.PricingTeamID != 0 || (apiKey != nil && apiKey.TeamID != nil)
	if err := h.plazaService.ApplyAccountRates(c.Request.Context(), visible); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	out.Groups = toLocalizedModelPlazaGroups(visible, userRates, personalRates, c.GetHeader("Accept-Language"), teamPricing)
	response.Success(c, out)
}

// filterPlazaVisibleGroups 按登录态裁剪分组可见性。
// allowedGroups == nil 表示匿名（仅非专属）；非 nil 包含普通授权及有效订阅分组。
// restrictPublicGroups 为 true 时，公开分组也必须落在 allowedGroups 内，否则用户会
// 在广场看到自己实际绑定不了的分组。
func filterPlazaVisibleGroups(
	groups []service.PlazaGroup,
	allowedGroups map[int64]struct{},
	restrictPublicGroups bool,
) []service.PlazaGroup {
	visible := make([]service.PlazaGroup, 0, len(groups))
	for _, g := range groups {
		if g.HiddenFromUsers {
			continue
		}
		if g.IsExclusive || (restrictPublicGroups && allowedGroups != nil) {
			if allowedGroups == nil {
				continue
			}
			if _, ok := allowedGroups[g.ID]; !ok {
				continue
			}
		}
		visible = append(visible, g)
	}
	return visible
}

// filterPlazaBoundGroup 只保留个人 Key 绑定的那一个分组；不可见时返回空，不借用其他分组的价格。
func filterPlazaBoundGroup(groups []service.PlazaGroup, groupID int64) []service.PlazaGroup {
	out := groups[:0:0]
	for _, g := range groups {
		if g.ID == groupID {
			out = append(out, g)
		}
	}
	return out
}

// filterPlazaTeamKeyGroups 只保留团队 Key 当前绑定、且网关可服务（标准钱包分组）的那一个分组。
func filterPlazaTeamKeyGroups(groups []service.PlazaGroup, groupID *int64) []service.PlazaGroup {
	out := groups[:0:0]
	for _, g := range groups {
		if groupID != nil && g.ID == *groupID && g.SubscriptionType == service.SubscriptionTypeStandard {
			out = append(out, g)
		}
	}
	return out
}

// toLocalizedModelPlazaGroups 转换可见分组，并把名称与描述换成请求首选语言的版本。
func toLocalizedModelPlazaGroups(visible []service.PlazaGroup, userRates, personalRates map[int64]float64, acceptLanguage string, teamPricing bool) []modelPlazaGroup {
	out := make([]modelPlazaGroup, 0, len(visible))
	for i := range visible {
		rates := userRates
		groupTeamPricing := teamPricing && visible[i].SubscriptionType == service.SubscriptionTypeStandard
		if teamPricing && !groupTeamPricing {
			rates = personalRates
		}
		group := toModelPlazaGroupDTO(&visible[i], rates, groupTeamPricing)
		group.Name, group.Description = visible[i].I18n.Localize(acceptLanguage, group.Name, group.Description)
		out = append(out, group)
	}
	return out
}

// toModelPlazaGroupDTO 将 service 层广场分组映射为白名单 DTO,并合并用户专属倍率。
func toModelPlazaGroupDTO(g *service.PlazaGroup, userRates map[int64]float64, teamPricing bool) modelPlazaGroup {
	models := make([]modelPlazaModel, 0, len(g.Models))
	for i := range g.Models {
		m := &g.Models[i]
		rate := -1.0
		if s := m.Status; s != nil && s.SuccessRate != nil && *s.SuccessRate >= 0 && *s.SuccessRate <= 100 {
			rate = *s.SuccessRate
		}
		models = append(models, modelPlazaModel{
			rankRate:         rate,
			Recommended:      rate >= 90 && m.Status.Level == service.UpstreamStatusOK,
			Name:             m.Name,
			Description:      m.Description,
			Platform:         m.Platform,
			Pricing:          toUserPricing(m.Pricing),
			OfficialPricing:  toModelPlazaOfficialPricing(m.OfficialPricing),
			LongContextBasis: string(m.LongContextBasis),
			TimePricing:      toModelPlazaTimePricing(m.TimePricing),
			Status:           toModelPlazaModelStatus(m.Status),
			RateMultiplier:   m.RateMultiplier,
		})
	}
	dto := modelPlazaGroup{
		ID:                        g.ID,
		Name:                      g.Name,
		Description:               g.Description,
		Platform:                  g.Platform,
		SubscriptionType:          g.SubscriptionType,
		RateMultiplier:            g.RateMultiplier,
		PeakRateEnabled:           g.PeakRateEnabled,
		PeakStart:                 g.PeakStart,
		PeakEnd:                   g.PeakEnd,
		PeakRateMultiplier:        g.PeakRateMultiplier,
		IsExclusive:               g.IsExclusive,
		ImageRateIndependent:      g.ImageRateIndependent,
		ImageRateMultiplier:       g.ImageRateMultiplier,
		VideoRateIndependent:      g.VideoRateIndependent,
		VideoRateMultiplier:       g.VideoRateMultiplier,
		LongContextPricingEnabled: g.LongContextPricingEnabled,
		Models:                    models,
	}
	if !g.FixedMediaPrice {
		groupRate, hasGroupRate := userRates[g.ID]
		if g.ProjectedTargetGroupID > 0 {
			if targetRate, ok := userRates[g.ProjectedTargetGroupID]; ok {
				dto.UserRateMultiplier = new(targetRate)
			} else if hasGroupRate {
				if teamPricing {
					dto.UserRateMultiplier = new(groupRate)
				} else {
					dto.UserRateMultiplier = new(g.RateMultiplier * groupRate)
				}
			}
		} else if hasGroupRate {
			dto.UserRateMultiplier = new(groupRate)
		}
		for i, model := range g.Models {
			if model.RateMultiplier == nil || plazaModelUsesIndependentMediaRate(g, model.Pricing) {
				continue
			}
			if rate, ok := userRates[model.RateGroupID]; ok && model.RateGroupDefault > 0 {
				if teamPricing {
					dto.Models[i].RateMultiplier = new(rate)
				} else {
					dto.Models[i].RateMultiplier = new(*model.RateMultiplier * (rate / model.RateGroupDefault))
				}
			} else if hasGroupRate {
				if teamPricing {
					dto.Models[i].RateMultiplier = new(groupRate)
				} else if g.Platform != service.PlatformComposite {
					// 直连组的个人专属倍率是绝对售价，覆盖账号实际倍率。
					dto.Models[i].RateMultiplier = nil
				} else {
					dto.Models[i].RateMultiplier = new(*model.RateMultiplier * groupRate)
				}
			}
		}
	}
	rankPlazaModels(&dto)
	return dto
}

func plazaModelUsesIndependentMediaRate(group *service.PlazaGroup, pricing *service.ChannelModelPricing) bool {
	if group == nil || pricing == nil {
		return false
	}
	switch pricing.BillingMode {
	case service.BillingModeImage:
		return group.ImageRateIndependent
	case service.BillingModeVideo, service.BillingModeVideoReference:
		return group.VideoRateIndependent
	default:
		return false
	}
}

// toModelPlazaTimePricing 转换分时倍率；nil 透传（JSON 省略）。
func toModelPlazaTimePricing(p *service.TimePricingSchedule) *modelPlazaTimePricing {
	if p == nil || len(p.Periods) == 0 {
		return nil
	}
	periods := make([]modelPlazaTimePricingPeriod, 0, len(p.Periods))
	for _, period := range p.Periods {
		periods = append(periods, modelPlazaTimePricingPeriod{
			StartTime:  period.StartTime,
			EndTime:    period.EndTime,
			Multiplier: period.Multiplier,
		})
	}
	return &modelPlazaTimePricing{Timezone: p.Timezone, WeekdaysOnly: p.WeekdaysOnly, Periods: periods}
}

// toModelPlazaOfficialPricing 转换官方参考价；nil 透传（前端显示 "-"）。
func toModelPlazaOfficialPricing(p *service.PlazaOfficialPricing) *modelPlazaOfficialPricing {
	if p == nil {
		return nil
	}
	return &modelPlazaOfficialPricing{
		InputPrice:        p.InputPrice,
		OutputPrice:       p.OutputPrice,
		CacheWritePrice:   p.CacheWritePrice,
		CacheWrite1hPrice: p.CacheWrite1hPrice,
		CacheReadPrice:    p.CacheReadPrice,
		Intervals:         toUserPricingIntervals(p.Intervals),
	}
}
