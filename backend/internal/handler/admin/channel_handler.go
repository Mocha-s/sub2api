package admin

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// ChannelHandler handles admin channel management
type ChannelHandler struct {
	accountRepo    service.AccountRepository
	channelService *service.ChannelService
	billingService *service.BillingService
	pricingService *service.PricingService
	canvasVideo    *service.CanvasVideoPolicyService
}

// NewChannelHandler creates a new admin channel handler
func NewChannelHandler(channelService *service.ChannelService, billingService *service.BillingService, pricingService *service.PricingService, accountRepo service.AccountRepository, canvasVideo *service.CanvasVideoPolicyService) *ChannelHandler {
	return &ChannelHandler{channelService: channelService, billingService: billingService, pricingService: pricingService, accountRepo: accountRepo, canvasVideo: canvasVideo}
}

func (h *ChannelHandler) UpstreamModels(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	ctx := c.Request.Context()
	accounts, err := h.accountRepo.ListActive(ctx)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	models, err := h.channelService.AdminUpstreamModels(ctx, accounts)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, models)
}

// --- Request / Response types ---

type createChannelRequest struct {
	SourceGroupID              *int64                           `json:"source_group_id"`
	Name                       string                           `json:"name" binding:"required,max=100"`
	Description                string                           `json:"description"`
	GroupIDs                   []int64                          `json:"group_ids"`
	ModelPricing               []channelModelPricingRequest     `json:"model_pricing"`
	ModelMapping               map[string]map[string]string     `json:"model_mapping"`
	BillingModelSource         string                           `json:"billing_model_source" binding:"omitempty,oneof=requested upstream channel_mapped response_model"`
	RestrictModels             bool                             `json:"restrict_models"`
	Features                   string                           `json:"features"`
	FeaturesConfig             map[string]any                   `json:"features_config"`
	ApplyPricingToAccountStats bool                             `json:"apply_pricing_to_account_stats"`
	AccountStatsPricingRules   []accountStatsPricingRuleRequest `json:"account_stats_pricing_rules"`
}

type updateChannelRequest struct {
	SourceGroupID              dto.NullableInt64Field            `json:"source_group_id"`
	Name                       string                            `json:"name" binding:"omitempty,max=100"`
	Description                *string                           `json:"description"`
	Status                     string                            `json:"status" binding:"omitempty,oneof=active disabled"`
	GroupIDs                   *[]int64                          `json:"group_ids"`
	ModelPricing               *[]channelModelPricingRequest     `json:"model_pricing"`
	ModelMapping               map[string]map[string]string      `json:"model_mapping"`
	BillingModelSource         string                            `json:"billing_model_source" binding:"omitempty,oneof=requested upstream channel_mapped response_model"`
	RestrictModels             *bool                             `json:"restrict_models"`
	Features                   *string                           `json:"features"`
	FeaturesConfig             map[string]any                    `json:"features_config"`
	ApplyPricingToAccountStats *bool                             `json:"apply_pricing_to_account_stats"`
	AccountStatsPricingRules   *[]accountStatsPricingRuleRequest `json:"account_stats_pricing_rules"`
}

type channelModelPricingRequest struct {
	Platform                     string                     `json:"platform" binding:"omitempty,max=50"`
	Models                       []string                   `json:"models" binding:"required,min=1,max=100"`
	Description                  string                     `json:"description" binding:"max=500"`
	BillingMode                  string                     `json:"billing_mode" binding:"omitempty,oneof=token per_request image video video_reference audio"`
	InputPrice                   *float64                   `json:"input_price" binding:"omitempty,min=0"`
	OutputPrice                  *float64                   `json:"output_price" binding:"omitempty,min=0"`
	CacheWritePrice              *float64                   `json:"cache_write_price" binding:"omitempty,min=0"`
	CacheWrite1hPrice            *float64                   `json:"cache_write_1h_price" binding:"omitempty,min=0"`
	CacheReadPrice               *float64                   `json:"cache_read_price" binding:"omitempty,min=0"`
	FastMultiplier               *float64                   `json:"fast_multiplier" binding:"omitempty,gt=0"`
	FlexMultiplier               *float64                   `json:"flex_multiplier" binding:"omitempty,gt=0"`
	ReasoningEffortMultipliers   map[string]float64         `json:"reasoning_effort_multipliers"`
	AudioModelPrices             map[string]float64         `json:"audio_model_prices"`
	ImageInputPrice              *float64                   `json:"image_input_price" binding:"omitempty,min=0"`
	ImageOutputPrice             *float64                   `json:"image_output_price" binding:"omitempty,min=0"`
	PerRequestPrice              *float64                   `json:"per_request_price" binding:"omitempty,min=0"`
	VideoPricePerSecond          *float64                   `json:"video_price_per_second" binding:"omitempty,min=0"`
	VideoReferencePricePerSecond *float64                   `json:"video_reference_price_per_second" binding:"omitempty,min=0"`
	VideoDefaultSeconds          *int                       `json:"video_default_seconds" binding:"omitempty,min=1,max=3600"`
	VideoExtraSeconds            int                        `json:"video_extra_seconds" binding:"min=0,max=3600"`
	VideoAllowedSeconds          []int                      `json:"video_allowed_seconds" binding:"omitempty,dive,min=1,max=3600"`
	Intervals                    []pricingIntervalRequest   `json:"intervals"`
	TimePricing                  *channelTimePricingRequest `json:"time_pricing"`
}

type channelTimePricingRequest struct {
	Timezone     string                            `json:"timezone"`
	WeekdaysOnly bool                              `json:"weekdays_only"`
	Periods      []channelTimePricingPeriodRequest `json:"periods"`
}

type channelTimePricingPeriodRequest struct {
	StartTime  string  `json:"start_time"`
	EndTime    string  `json:"end_time"`
	Multiplier float64 `json:"multiplier"`
}

type pricingIntervalRequest struct {
	MinTokens                    int      `json:"min_tokens"`
	MaxTokens                    *int     `json:"max_tokens"`
	TierLabel                    string   `json:"tier_label"`
	InputPrice                   *float64 `json:"input_price"`
	OutputPrice                  *float64 `json:"output_price"`
	CacheWritePrice              *float64 `json:"cache_write_price"`
	CacheWrite1hPrice            *float64 `json:"cache_write_1h_price"`
	CacheReadPrice               *float64 `json:"cache_read_price"`
	InputMultiplier              *float64 `json:"input_multiplier" binding:"omitempty,gt=0"`
	OutputMultiplier             *float64 `json:"output_multiplier" binding:"omitempty,gt=0"`
	CacheWriteMultiplier         *float64 `json:"cache_write_multiplier" binding:"omitempty,gt=0"`
	CacheReadMultiplier          *float64 `json:"cache_read_multiplier" binding:"omitempty,gt=0"`
	PerRequestPrice              *float64 `json:"per_request_price"`
	VideoPricePerSecond          *float64 `json:"video_price_per_second"`
	VideoReferencePricePerSecond *float64 `json:"video_reference_price_per_second"`
	SortOrder                    int      `json:"sort_order"`
}

type accountStatsPricingRuleRequest struct {
	Name       string                       `json:"name"`
	GroupIDs   []int64                      `json:"group_ids"`
	AccountIDs []int64                      `json:"account_ids"`
	Pricing    []channelModelPricingRequest `json:"pricing"`
}

type channelResponse struct {
	SourceGroupID              *int64                            `json:"source_group_id,omitempty"`
	ID                         int64                             `json:"id"`
	Name                       string                            `json:"name"`
	Description                string                            `json:"description"`
	Status                     string                            `json:"status"`
	BillingModelSource         string                            `json:"billing_model_source"`
	RestrictModels             bool                              `json:"restrict_models"`
	Features                   string                            `json:"features"`
	FeaturesConfig             map[string]any                    `json:"features_config"`
	GroupIDs                   []int64                           `json:"group_ids"`
	ModelPricing               []channelModelPricingResponse     `json:"model_pricing"`
	ModelMapping               map[string]map[string]string      `json:"model_mapping"`
	ApplyPricingToAccountStats bool                              `json:"apply_pricing_to_account_stats"`
	AccountStatsPricingRules   []accountStatsPricingRuleResponse `json:"account_stats_pricing_rules"`
	CreatedAt                  string                            `json:"created_at"`
	UpdatedAt                  string                            `json:"updated_at"`
}

type channelModelPricingResponse struct {
	ID                           int64                       `json:"id"`
	Platform                     string                      `json:"platform"`
	Models                       []string                    `json:"models"`
	Description                  *string                     `json:"description,omitempty"`
	BillingMode                  string                      `json:"billing_mode"`
	InputPrice                   *float64                    `json:"input_price"`
	OutputPrice                  *float64                    `json:"output_price"`
	CacheWritePrice              *float64                    `json:"cache_write_price"`
	CacheWrite1hPrice            *float64                    `json:"cache_write_1h_price"`
	CacheReadPrice               *float64                    `json:"cache_read_price"`
	FastMultiplier               *float64                    `json:"fast_multiplier"`
	FlexMultiplier               *float64                    `json:"flex_multiplier"`
	ReasoningEffortMultipliers   map[string]float64          `json:"reasoning_effort_multipliers"`
	AudioModelPrices             map[string]float64          `json:"audio_model_prices"`
	ImageInputPrice              *float64                    `json:"image_input_price"`
	ImageOutputPrice             *float64                    `json:"image_output_price"`
	PerRequestPrice              *float64                    `json:"per_request_price"`
	VideoPricePerSecond          *float64                    `json:"video_price_per_second"`
	VideoReferencePricePerSecond *float64                    `json:"video_reference_price_per_second"`
	VideoDefaultSeconds          *int                        `json:"video_default_seconds"`
	VideoExtraSeconds            int                         `json:"video_extra_seconds"`
	VideoAllowedSeconds          []int                       `json:"video_allowed_seconds"`
	Intervals                    []pricingIntervalResponse   `json:"intervals"`
	TimePricing                  *channelTimePricingResponse `json:"time_pricing"`
}

type channelTimePricingResponse struct {
	Timezone     string                             `json:"timezone"`
	WeekdaysOnly bool                               `json:"weekdays_only"`
	Periods      []channelTimePricingPeriodResponse `json:"periods"`
}

type channelTimePricingPeriodResponse struct {
	StartTime  string  `json:"start_time"`
	EndTime    string  `json:"end_time"`
	Multiplier float64 `json:"multiplier"`
}

type pricingIntervalResponse struct {
	ID                           int64    `json:"id"`
	MinTokens                    int      `json:"min_tokens"`
	MaxTokens                    *int     `json:"max_tokens"`
	TierLabel                    string   `json:"tier_label,omitempty"`
	InputPrice                   *float64 `json:"input_price"`
	OutputPrice                  *float64 `json:"output_price"`
	CacheWritePrice              *float64 `json:"cache_write_price"`
	CacheWrite1hPrice            *float64 `json:"cache_write_1h_price"`
	CacheReadPrice               *float64 `json:"cache_read_price"`
	InputMultiplier              *float64 `json:"input_multiplier"`
	OutputMultiplier             *float64 `json:"output_multiplier"`
	CacheWriteMultiplier         *float64 `json:"cache_write_multiplier"`
	CacheReadMultiplier          *float64 `json:"cache_read_multiplier"`
	PerRequestPrice              *float64 `json:"per_request_price"`
	VideoPricePerSecond          *float64 `json:"video_price_per_second"`
	VideoReferencePricePerSecond *float64 `json:"video_reference_price_per_second"`
	SortOrder                    int      `json:"sort_order"`
}

type accountStatsPricingRuleResponse struct {
	ID         int64                         `json:"id"`
	Name       string                        `json:"name"`
	GroupIDs   []int64                       `json:"group_ids"`
	AccountIDs []int64                       `json:"account_ids"`
	Pricing    []channelModelPricingResponse `json:"pricing"`
}

type pricingScope uint8

const (
	pricingScopePrimary pricingScope = iota
	pricingScopeAccountStats
)

func channelToResponse(ch *service.Channel) *channelResponse {
	if ch == nil {
		return nil
	}
	resp := &channelResponse{
		ID:             ch.ID,
		Name:           ch.Name,
		Description:    ch.Description,
		Status:         ch.Status,
		RestrictModels: ch.RestrictModels,
		Features:       ch.Features,
		FeaturesConfig: ch.FeaturesConfig,
		GroupIDs:       ch.GroupIDs,
		SourceGroupID:  ch.SourceGroupID,
		ModelMapping:   ch.ModelMapping,
		CreatedAt:      ch.CreatedAt.Format("2006-01-02T15:04:05Z"),
		UpdatedAt:      ch.UpdatedAt.Format("2006-01-02T15:04:05Z"),
	}
	resp.BillingModelSource = ch.BillingModelSource
	if resp.GroupIDs == nil {
		resp.GroupIDs = []int64{}
	}
	if resp.ModelMapping == nil {
		resp.ModelMapping = map[string]map[string]string{}
	}

	resp.ModelPricing = make([]channelModelPricingResponse, 0, len(ch.ModelPricing))
	for _, p := range ch.ModelPricing {
		resp.ModelPricing = append(resp.ModelPricing, pricingToResponse(&p))
	}

	resp.ApplyPricingToAccountStats = ch.ApplyPricingToAccountStats
	resp.AccountStatsPricingRules = make([]accountStatsPricingRuleResponse, 0, len(ch.AccountStatsPricingRules))
	for _, rule := range ch.AccountStatsPricingRules {
		ruleResp := accountStatsPricingRuleResponse{
			ID:         rule.ID,
			Name:       rule.Name,
			GroupIDs:   rule.GroupIDs,
			AccountIDs: rule.AccountIDs,
			Pricing:    make([]channelModelPricingResponse, 0, len(rule.Pricing)),
		}
		if ruleResp.GroupIDs == nil {
			ruleResp.GroupIDs = []int64{}
		}
		if ruleResp.AccountIDs == nil {
			ruleResp.AccountIDs = []int64{}
		}
		for i := range rule.Pricing {
			ruleResp.Pricing = append(ruleResp.Pricing, pricingToResponse(&rule.Pricing[i], pricingScopeAccountStats))
		}
		resp.AccountStatsPricingRules = append(resp.AccountStatsPricingRules, ruleResp)
	}

	return resp
}

func pricingToResponse(p *service.ChannelModelPricing, scopes ...pricingScope) channelModelPricingResponse {
	models := p.Models
	if models == nil {
		models = []string{}
	}
	billingMode := string(p.BillingMode)
	if billingMode == "" {
		billingMode = string(service.BillingModeToken)
	}
	platform := p.Platform
	if platform == "" {
		platform = service.PlatformAnthropic
	}
	intervals := make([]pricingIntervalResponse, 0, len(p.Intervals))
	for _, iv := range p.Intervals {
		intervals = append(intervals, intervalToResponse(iv))
	}
	var description *string
	if len(scopes) == 0 || scopes[0] == pricingScopePrimary {
		description = &p.Description
	}
	return channelModelPricingResponse{
		ID:                           p.ID,
		Platform:                     platform,
		Models:                       models,
		Description:                  description,
		BillingMode:                  billingMode,
		InputPrice:                   p.InputPrice,
		OutputPrice:                  p.OutputPrice,
		CacheWritePrice:              p.CacheWritePrice,
		CacheWrite1hPrice:            p.CacheWrite1hPrice,
		CacheReadPrice:               p.CacheReadPrice,
		FastMultiplier:               p.FastMultiplier,
		FlexMultiplier:               p.FlexMultiplier,
		ReasoningEffortMultipliers:   p.ReasoningEffortMultipliers,
		AudioModelPrices:             p.AudioModelPrices,
		ImageInputPrice:              p.ImageInputPrice,
		ImageOutputPrice:             p.ImageOutputPrice,
		PerRequestPrice:              p.PerRequestPrice,
		VideoPricePerSecond:          p.VideoPricePerSecond,
		VideoReferencePricePerSecond: p.VideoReferencePricePerSecond,
		VideoDefaultSeconds:          p.VideoDefaultSeconds,
		VideoExtraSeconds:            p.VideoExtraSeconds,
		VideoAllowedSeconds:          p.VideoAllowedSeconds,
		Intervals:                    intervals,
		TimePricing:                  timePricingToResponse(p.TimePricing),
	}
}

func timePricingToResponse(value *service.ChannelTimePricing) *channelTimePricingResponse {
	if value == nil {
		return nil
	}
	periods := make([]channelTimePricingPeriodResponse, 0, len(value.Periods))
	for _, period := range value.Periods {
		periods = append(periods, channelTimePricingPeriodResponse{
			StartTime:  period.StartTime,
			EndTime:    period.EndTime,
			Multiplier: period.Multiplier,
		})
	}
	return &channelTimePricingResponse{
		Timezone:     value.Timezone,
		WeekdaysOnly: value.WeekdaysOnly,
		Periods:      periods,
	}
}

func intervalToResponse(iv service.PricingInterval) pricingIntervalResponse {
	return pricingIntervalResponse{
		ID:                           iv.ID,
		MinTokens:                    iv.MinTokens,
		MaxTokens:                    iv.MaxTokens,
		TierLabel:                    iv.TierLabel,
		InputPrice:                   iv.InputPrice,
		OutputPrice:                  iv.OutputPrice,
		CacheWritePrice:              iv.CacheWritePrice,
		CacheWrite1hPrice:            iv.CacheWrite1hPrice,
		CacheReadPrice:               iv.CacheReadPrice,
		InputMultiplier:              iv.InputMultiplier,
		OutputMultiplier:             iv.OutputMultiplier,
		CacheWriteMultiplier:         iv.CacheWriteMultiplier,
		CacheReadMultiplier:          iv.CacheReadMultiplier,
		PerRequestPrice:              iv.PerRequestPrice,
		VideoPricePerSecond:          iv.VideoPricePerSecond,
		VideoReferencePricePerSecond: iv.VideoReferencePricePerSecond,
		SortOrder:                    iv.SortOrder,
	}
}

// pricingTierLabelForMode 只把视频计费档位归一化成分辨率（hd→720p）；按次/图片档位按原样保存，
// 否则 MJ 的 hd/sd 档位会被改写成 720p/480p。计费匹配两侧都会归一化，存原样不影响命中。
func pricingTierLabelForMode(label string, mode service.BillingMode) string {
	if mode == service.BillingModeVideo || mode == service.BillingModeVideoReference {
		return service.NormalizeVideoBillingTierLabel(label)
	}
	return strings.TrimSpace(label)
}

func pricingRequestToService(reqs []channelModelPricingRequest, scope any) []service.ChannelModelPricing {
	allowChannelMultipliers := true
	if value, ok := scope.(bool); ok {
		allowChannelMultipliers = value
	} else if value, ok := scope.(pricingScope); ok {
		allowChannelMultipliers = value == pricingScopePrimary
	}
	result := make([]service.ChannelModelPricing, 0, len(reqs))
	for _, r := range reqs {
		billingMode := service.BillingMode(r.BillingMode)
		if billingMode == "" {
			billingMode = service.BillingModeToken
		}
		platform := r.Platform
		intervals := make([]service.PricingInterval, 0, len(r.Intervals))
		for _, iv := range r.Intervals {
			var inputMultiplier, outputMultiplier, cacheWriteMultiplier, cacheReadMultiplier *float64
			if allowChannelMultipliers {
				inputMultiplier = iv.InputMultiplier
				outputMultiplier = iv.OutputMultiplier
				cacheWriteMultiplier = iv.CacheWriteMultiplier
				cacheReadMultiplier = iv.CacheReadMultiplier
			}
			intervals = append(intervals, service.PricingInterval{
				MinTokens:                    iv.MinTokens,
				MaxTokens:                    iv.MaxTokens,
				TierLabel:                    pricingTierLabelForMode(iv.TierLabel, billingMode),
				InputPrice:                   iv.InputPrice,
				OutputPrice:                  iv.OutputPrice,
				CacheWritePrice:              iv.CacheWritePrice,
				CacheWrite1hPrice:            iv.CacheWrite1hPrice,
				CacheReadPrice:               iv.CacheReadPrice,
				InputMultiplier:              inputMultiplier,
				OutputMultiplier:             outputMultiplier,
				CacheWriteMultiplier:         cacheWriteMultiplier,
				CacheReadMultiplier:          cacheReadMultiplier,
				PerRequestPrice:              iv.PerRequestPrice,
				VideoPricePerSecond:          iv.VideoPricePerSecond,
				VideoReferencePricePerSecond: iv.VideoReferencePricePerSecond,
				SortOrder:                    iv.SortOrder,
			})
		}
		var fastMultiplier, flexMultiplier *float64
		if allowChannelMultipliers {
			fastMultiplier = r.FastMultiplier
			flexMultiplier = r.FlexMultiplier
		}
		description := ""
		if allowChannelMultipliers {
			description = strings.TrimSpace(r.Description)
		}
		result = append(result, service.ChannelModelPricing{
			Platform:                     platform,
			Models:                       r.Models,
			Description:                  description,
			BillingMode:                  billingMode,
			InputPrice:                   r.InputPrice,
			OutputPrice:                  r.OutputPrice,
			CacheWritePrice:              r.CacheWritePrice,
			CacheWrite1hPrice:            r.CacheWrite1hPrice,
			CacheReadPrice:               r.CacheReadPrice,
			FastMultiplier:               fastMultiplier,
			FlexMultiplier:               flexMultiplier,
			ReasoningEffortMultipliers:   r.ReasoningEffortMultipliers,
			AudioModelPrices:             r.AudioModelPrices,
			ImageInputPrice:              r.ImageInputPrice,
			ImageOutputPrice:             r.ImageOutputPrice,
			PerRequestPrice:              r.PerRequestPrice,
			VideoPricePerSecond:          r.VideoPricePerSecond,
			VideoReferencePricePerSecond: r.VideoReferencePricePerSecond,
			VideoDefaultSeconds:          r.VideoDefaultSeconds,
			VideoExtraSeconds:            r.VideoExtraSeconds,
			VideoAllowedSeconds:          r.VideoAllowedSeconds,
			Intervals:                    intervals,
			TimePricing:                  timePricingRequestToService(r.TimePricing),
		})
	}
	return result
}

func timePricingRequestToService(value *channelTimePricingRequest) *service.ChannelTimePricing {
	if value == nil {
		return nil
	}
	periods := make([]service.ChannelTimePricingPeriod, 0, len(value.Periods))
	for _, period := range value.Periods {
		periods = append(periods, service.ChannelTimePricingPeriod{
			StartTime:  period.StartTime,
			EndTime:    period.EndTime,
			Multiplier: period.Multiplier,
		})
	}
	return &service.ChannelTimePricing{
		Timezone:     value.Timezone,
		WeekdaysOnly: value.WeekdaysOnly,
		Periods:      periods,
	}
}

func accountStatsPricingRuleRequestToService(r accountStatsPricingRuleRequest) service.AccountStatsPricingRule {
	return service.AccountStatsPricingRule{
		Name:       r.Name,
		GroupIDs:   r.GroupIDs,
		AccountIDs: r.AccountIDs,
		Pricing:    pricingRequestToService(r.Pricing, false),
	}
}

// --- Handlers ---

// List handles listing channels with pagination
// GET /api/v1/admin/channels
func (h *ChannelHandler) List(c *gin.Context) {
	page, pageSize := response.ParsePagination(c)
	status := c.Query("status")
	search := strings.TrimSpace(c.Query("search"))
	if len(search) > 100 {
		search = search[:100]
	}

	channels, pag, err := h.channelService.List(c.Request.Context(), pagination.PaginationParams{
		Page:      page,
		PageSize:  pageSize,
		SortBy:    c.DefaultQuery("sort_by", "created_at"),
		SortOrder: c.DefaultQuery("sort_order", "desc"),
	}, status, search)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	out := make([]*channelResponse, 0, len(channels))
	for i := range channels {
		out = append(out, channelToResponse(&channels[i]))
	}
	response.Paginated(c, out, pag.Total, page, pageSize)
}

// GetByID handles getting a channel by ID
// GET /api/v1/admin/channels/:id
func (h *ChannelHandler) GetByID(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_CHANNEL_ID", "Invalid channel ID"))
		return
	}

	channel, err := h.channelService.GetByID(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, channelToResponse(channel))
}

// Create handles creating a new channel
// POST /api/v1/admin/channels
func (h *ChannelHandler) Create(c *gin.Context) {
	var req createChannelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("VALIDATION_ERROR", err.Error()))
		return
	}

	pricing := pricingRequestToService(req.ModelPricing, true)
	// Main model_pricing requires a platform; default to anthropic for backward compatibility.
	for i := range pricing {
		if pricing[i].Platform == "" {
			pricing[i].Platform = service.PlatformAnthropic
		}
	}

	var statsRules []service.AccountStatsPricingRule
	for i, r := range req.AccountStatsPricingRules {
		if len(r.GroupIDs) == 0 && len(r.AccountIDs) == 0 {
			response.ErrorFrom(c, infraerrors.BadRequest("PRICING_RULE_EMPTY_SCOPE",
				fmt.Sprintf("pricing rule #%d must have at least one group or account", i+1)))
			return
		}
		if len(r.Pricing) == 0 {
			response.ErrorFrom(c, infraerrors.BadRequest("PRICING_RULE_EMPTY_PRICING",
				fmt.Sprintf("pricing rule #%d must have at least one pricing entry", i+1)))
			return
		}
		rule := accountStatsPricingRuleRequestToService(r)
		rule.SortOrder = i
		statsRules = append(statsRules, rule)
	}

	channel, err := h.channelService.Create(c.Request.Context(), &service.CreateChannelInput{
		Name:                       req.Name,
		Description:                req.Description,
		SourceGroupID:              req.SourceGroupID,
		GroupIDs:                   req.GroupIDs,
		ModelPricing:               pricing,
		ModelMapping:               req.ModelMapping,
		BillingModelSource:         req.BillingModelSource,
		RestrictModels:             req.RestrictModels,
		Features:                   req.Features,
		FeaturesConfig:             req.FeaturesConfig,
		ApplyPricingToAccountStats: req.ApplyPricingToAccountStats,
		AccountStatsPricingRules:   statsRules,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, channelToResponse(channel))
}

// Update handles updating a channel
// PUT /api/v1/admin/channels/:id
func (h *ChannelHandler) Update(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_CHANNEL_ID", "Invalid channel ID"))
		return
	}

	var req updateChannelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("VALIDATION_ERROR", err.Error()))
		return
	}

	input := &service.UpdateChannelInput{
		Name:                       req.Name,
		Description:                req.Description,
		Status:                     req.Status,
		SourceGroupID:              service.NullableInt64Update{Set: req.SourceGroupID.Set, Value: req.SourceGroupID.Value},
		GroupIDs:                   req.GroupIDs,
		ModelMapping:               req.ModelMapping,
		BillingModelSource:         req.BillingModelSource,
		RestrictModels:             req.RestrictModels,
		Features:                   req.Features,
		FeaturesConfig:             req.FeaturesConfig,
		ApplyPricingToAccountStats: req.ApplyPricingToAccountStats,
	}
	if req.ModelPricing != nil {
		pricing := pricingRequestToService(*req.ModelPricing, true)
		for i := range pricing {
			if pricing[i].Platform == "" {
				pricing[i].Platform = service.PlatformAnthropic
			}
		}
		input.ModelPricing = &pricing
	}
	if req.AccountStatsPricingRules != nil {
		statsRules := make([]service.AccountStatsPricingRule, 0, len(*req.AccountStatsPricingRules))
		for i, r := range *req.AccountStatsPricingRules {
			if len(r.GroupIDs) == 0 && len(r.AccountIDs) == 0 {
				response.ErrorFrom(c, infraerrors.BadRequest("PRICING_RULE_EMPTY_SCOPE",
					fmt.Sprintf("pricing rule #%d must have at least one group or account", i+1)))
				return
			}
			if len(r.Pricing) == 0 {
				response.ErrorFrom(c, infraerrors.BadRequest("PRICING_RULE_EMPTY_PRICING",
					fmt.Sprintf("pricing rule #%d must have at least one pricing entry", i+1)))
				return
			}
			rule := accountStatsPricingRuleRequestToService(r)
			rule.SortOrder = i
			statsRules = append(statsRules, rule)
		}
		input.AccountStatsPricingRules = &statsRules
	}

	channel, err := h.channelService.Update(c.Request.Context(), id, input)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, channelToResponse(channel))
}

// Delete handles deleting a channel
// DELETE /api/v1/admin/channels/:id
func (h *ChannelHandler) Delete(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.ErrorFrom(c, infraerrors.BadRequest("INVALID_CHANNEL_ID", "Invalid channel ID"))
		return
	}

	if err := h.channelService.Delete(c.Request.Context(), id); err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, gin.H{"message": "Channel deleted successfully"})
}

// GetModelDefaultPricing 获取模型的默认定价（用于前端自动填充）
// GET /api/v1/admin/channels/model-pricing?model=claude-sonnet-4
func (h *ChannelHandler) GetModelDefaultPricing(c *gin.Context) {
	model := strings.TrimSpace(c.Query("model"))
	if model == "" {
		response.ErrorFrom(c, infraerrors.BadRequest("MISSING_PARAMETER", "model parameter is required").
			WithMetadata(map[string]string{"param": "model"}))
		return
	}

	pricing, err := h.billingService.GetModelPricing(model)
	if err != nil {
		// 模型不在定价列表中
		response.Success(c, gin.H{"found": false})
		return
	}
	cacheWritePrice := pricing.CacheCreationPricePerToken
	var cacheWrite1hPrice *float64
	if pricing.SupportsCacheBreakdown {
		if pricing.CacheCreation5mPrice > 0 {
			cacheWritePrice = pricing.CacheCreation5mPrice
		}
		cacheWrite1hPrice = &pricing.CacheCreation1hPrice
	}

	response.Success(c, gin.H{
		"found":                        true,
		"input_price":                  pricing.InputPricePerToken,
		"output_price":                 pricing.OutputPricePerToken,
		"cache_write_price":            cacheWritePrice,
		"cache_write_1h_price":         cacheWrite1hPrice,
		"cache_read_price":             pricing.CacheReadPricePerToken,
		"reasoning_effort_multipliers": pricing.ReasoningEffortMultipliers,
		"image_input_price":            pricing.ImageInputPricePerToken,
		"image_output_price":           pricing.ImageOutputPricePerToken,
	})
}

// platformLiteLLMProvider maps a channel platform name to the corresponding
// LiteLLM provider string used as the key in the pricing catalog (platform list).
func platformLiteLLMProvider(platform string) (string, bool) {
	spec, ok := domain.LookupPlatform(platform)
	if !ok || spec.LiteLLMProvider == "" {
		return "", false
	}
	return spec.LiteLLMProvider, true
}

// SyncPricingModels 返回 LiteLLM 定价目录中指定平台的最新模型列表
// GET /api/v1/admin/channels/pricing/sync-models?platform=anthropic
func (h *ChannelHandler) SyncPricingModels(c *gin.Context) {
	platform := strings.ToLower(strings.TrimSpace(c.Query("platform")))
	if platform == "" {
		response.ErrorFrom(c, infraerrors.BadRequest("MISSING_PARAMETER", "platform parameter is required").
			WithMetadata(map[string]string{"param": "platform"}))
		return
	}

	provider, ok := platformLiteLLMProvider(platform)
	if !ok {
		response.ErrorFrom(c, infraerrors.BadRequest("UNSUPPORTED_PLATFORM",
			fmt.Sprintf("unsupported platform: %s", platform)).
			WithMetadata(map[string]string{"param": "platform"}))
		return
	}

	models := h.pricingService.ListModelNamesByProvider(provider)
	response.Success(c, gin.H{"models": models})
}

func (h *ChannelHandler) PreviewExclusiveMedia(c *gin.Context) {
	var req struct {
		createChannelRequest
		Seconds    *int   `json:"preview_seconds" binding:"omitempty,min=1,max=3600"`
		Resolution string `json:"preview_resolution" binding:"omitempty,oneof=480p 720p 768p 1080p 4k"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	ctx := c.Request.Context()
	draft := &service.Channel{Status: service.StatusActive, SourceGroupID: req.SourceGroupID, GroupIDs: req.GroupIDs, ModelMapping: req.ModelMapping, ModelPricing: pricingRequestToService(req.ModelPricing, true), FeaturesConfig: req.FeaturesConfig}
	if service.CanvasVideoEnabled(draft) {
		seconds := 5
		if req.Seconds != nil {
			seconds = *req.Seconds
		}
		if req.Resolution == "" {
			req.Resolution = "720p"
		}
		strategies, err := h.canvasVideo.Preview(ctx, draft, seconds, req.Resolution)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		response.Success(c, gin.H{"strategies": strategies})
		return
	}
	cat, err := h.channelService.PreviewExclusiveMedia(ctx, draft)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	rows := make([]gin.H, 0, len(cat.Offers))
	for _, o := range cat.Offers {
		price := o.Pricing.PerRequestPrice
		if o.Pricing.BillingMode == service.BillingModeVideo {
			price = o.Pricing.VideoPricePerSecond
		}
		rows = append(rows, gin.H{"model": o.PublicModel, "billing_mode": o.Pricing.BillingMode, "unit_price": price})
	}
	response.Success(c, rows)
}
