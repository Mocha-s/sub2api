package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const videoTaskMaxSeconds = 3600

// VideoTaskMaxOutputs bounds immutable video settlement snapshots. The create endpoint
// currently produces one output, while 16 leaves room for bounded multi-output adapters.
const VideoTaskMaxOutputs = 16

// These limits exceed practical representations of 1..3600 while bounding big.Rat allocation.
const (
	videoTaskMaxNumericTextLength = 128
	videoTaskMaxMantissaDigits    = 64
	videoTaskMaxExponentDigits    = 4
	videoTaskMaxExponentMagnitude = 1000
)

var videoResolutionSuffixPattern = regexp.MustCompile(`(?i)(?:^|[-_])(480p|720p|1080p|4k)$`)
var videoTaskDecimalPattern = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

type VideoTaskEffectiveParams struct {
	Seconds    int    `json:"seconds"`
	Resolution string `json:"resolution"`
	VideoCount int    `json:"video_count"`
}

type VideoTaskQuote struct {
	BillingMode                  BillingMode              `json:"billing_mode"`
	BillingModel                 string                   `json:"billing_model"`
	Effective                    VideoTaskEffectiveParams `json:"effective"`
	BillingSeconds               int                      `json:"billing_seconds,omitempty"`
	AccountBillingSeconds        int                      `json:"account_billing_seconds,omitempty"`
	ReferenceVideoSeconds        int                      `json:"reference_video_seconds,omitempty"`
	UnitPriceUSD                 float64                  `json:"unit_price_usd"`
	GrossCostUSD                 float64                  `json:"gross_cost_usd"`
	ActualCostUSD                float64                  `json:"actual_cost_usd"`
	AccountUnitPriceUSD          float64                  `json:"account_unit_price_usd"`
	AccountBaseCostUSD           float64                  `json:"account_base_cost_usd"`
	AccountCostUSD               float64                  `json:"account_cost_usd"`
	RateMultiplier               float64                  `json:"rate_multiplier"`
	AccountRateMultiplier        float64                  `json:"account_rate_multiplier"`
	GeneratedUnitPriceUSD        *float64                 `json:"generated_unit_price_usd,omitempty"`
	AccountGeneratedUnitPriceUSD *float64                 `json:"account_generated_unit_price_usd,omitempty"`
	AccountReferenceVideoSeconds int                      `json:"account_reference_video_seconds,omitempty"`
}

type VideoTaskPricingResolveInput struct {
	GroupID        int64
	UserID         int64
	APIKey         *APIKey
	Account        *Account
	RequestedModel string
	UpstreamModel  string
}

type VideoTaskPricingSelection struct {
	Pricing               *ChannelModelPricing
	AccountStatsPricing   *ChannelModelPricing
	BillingModel          string
	BillingModelSource    string
	ChannelID             int64
	RateMultiplier        float64
	AccountRateMultiplier float64
}

type videoTaskPricingResolver interface {
	ResolveVideoTaskPricing(ctx context.Context, input VideoTaskPricingResolveInput) VideoTaskPricingSelection
}

func (o *ExclusiveMediaOffer) validVideoRoute(groupID int64, model string) bool {
	return o.matchesSource(groupID) && o.SalesGroup != nil && o.SalesGroup.ID > 0 && o.SalesGroup.ID != groupID &&
		o.SalesGroup.IsExclusive && !o.SourceGroup.IsExclusive && (o.SalesGroup.Platform == PlatformOpenAI || o.SalesGroup.Platform == PlatformComposite) &&
		GroupAllowsVideoGeneration(o.SalesGroup) && GroupAllowsVideoGeneration(o.SourceGroup) && o.PublicModel == model &&
		o.SalesChannelID > 0 && o.SalesChannelID != o.SourceChannelID
}

func (o *ExclusiveMediaOffer) fixedVideoUnitPrice() (float64, bool) {
	if !validExclusivePrice(o.Pricing) || o.SourcePricing == nil || !sameExclusiveMediaUnit(o.Pricing.BillingMode, o.SourcePricing.BillingMode) || !explicitSourceMediaPrice(o.SourcePricing) {
		return 0, false
	}
	switch o.Pricing.BillingMode {
	case BillingModeVideo:
		return *o.Pricing.VideoPricePerSecond, true
	case BillingModePerRequest:
		return *o.Pricing.PerRequestPrice, true
	default:
		return 0, false
	}
}

func resolveSelectedVideoTaskQuote(ctx context.Context, body []byte, selection VideoTaskPricingSelection, referenceSeconds int) (*VideoTaskQuote, error) {
	offer := ExclusiveMediaFromContext(ctx)
	pricing := selection.Pricing
	var fixedUnit float64
	if offer != nil {
		var ok bool
		if fixedUnit, ok = offer.fixedVideoUnitPrice(); !ok || pricing != offer.SourcePricing {
			return nil, ErrExclusiveMediaUnavailable
		}
	} else if pricing == nil || (!isVideoBillingMode(pricing.BillingMode) && pricing.BillingMode != BillingModePerRequest) {
		return nil, nil
	}
	quote, err := resolveVideoTaskQuote(body, selection.BillingModel, pricing, selection.RateMultiplier, selection.AccountRateMultiplier, referenceSeconds)
	if err != nil {
		return nil, err
	}
	// Historical per-request quotes use zero when no tier or base price matched.
	if offer != nil && quote.UnitPriceUSD <= 0 {
		return nil, ErrExclusiveMediaUnavailable
	}
	applyVideoAccountStatsPricing(&quote, selection.AccountStatsPricing, body)
	if offer != nil {
		quote.BillingModel, quote.RateMultiplier, quote.UnitPriceUSD = offer.PublicModel, 1, fixedUnit
		quote.BillingMode, quote.BillingSeconds = offer.Pricing.BillingMode, 0
		quantity := quote.Effective.VideoCount
		if quote.BillingMode == BillingModeVideo {
			quantity *= quote.Effective.Seconds
		}
		quote.GrossCostUSD, err = NormalizeVideoTaskPricingAmount(quote.UnitPriceUSD * float64(quantity))
		if err != nil {
			return nil, err
		}
		quote.ActualCostUSD, err = NormalizeVideoTaskSettlementAmount(quote.GrossCostUSD)
		if err != nil || quote.ActualCostUSD <= 0 || !ValidVideoTaskQuote(&quote) {
			return nil, ErrExclusiveMediaUnavailable
		}
	}
	return &quote, nil
}

// ResolveVideoTaskQuote 不计入参考视频时长；需要按参考视频实际时长计费时用 resolveVideoTaskQuote。
func ResolveVideoTaskQuote(body []byte, billingModel string, pricing *ChannelModelPricing, rateMultiplier, accountRateMultiplier float64) (VideoTaskQuote, error) {
	return resolveVideoTaskQuote(body, billingModel, pricing, rateMultiplier, accountRateMultiplier, 0)
}

func resolveVideoTaskQuote(body []byte, billingModel string, pricing *ChannelModelPricing, rateMultiplier, accountRateMultiplier float64, referenceSeconds int) (VideoTaskQuote, error) {
	if pricing == nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("matched pricing is required")
	}
	switch pricing.BillingMode {
	case BillingModeVideo:
		quote, err := resolveDurationVideoTaskQuote(body, billingModel, pricing, rateMultiplier, accountRateMultiplier)
		if err != nil {
			return VideoTaskQuote{}, err
		}
		if payload, err := decodeVideoPricingPayload(body); err == nil && referenceSeconds > 0 && hasReferenceVideos(payload) {
			quote.ReferenceVideoSeconds = referenceSeconds
		}
		return quote, nil
	case BillingModeVideoReference:
		return resolveVideoReferenceTaskQuote(body, billingModel, pricing, rateMultiplier, accountRateMultiplier, referenceSeconds)
	case BillingModePerRequest:
		return resolvePerRequestVideoTaskQuote(body, billingModel, pricing, rateMultiplier, accountRateMultiplier)
	default:
		return VideoTaskQuote{}, invalidVideoPricingConfig("matched pricing must use video or per-request billing mode")
	}
}

func resolveDurationVideoTaskQuote(body []byte, billingModel string, pricing *ChannelModelPricing, rateMultiplier, accountRateMultiplier float64) (VideoTaskQuote, error) {
	if pricing.VideoDefaultSeconds == nil || *pricing.VideoDefaultSeconds <= 0 || *pricing.VideoDefaultSeconds > videoTaskMaxSeconds {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video_default_seconds must be between 1 and 3600")
	}
	if !validVideoPriceMultiplier(rateMultiplier) || !validVideoPriceMultiplier(accountRateMultiplier) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video pricing multipliers must be finite and non-negative")
	}

	payload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoTaskRequest("invalid video create JSON: %v", err)
	}
	seconds, err := resolveVideoTaskSeconds(payload, *pricing.VideoDefaultSeconds, pricing.VideoAllowedSeconds)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	resolution := resolveVideoTaskResolution(payload, billingModel)
	unitPrice, err := resolveVideoTaskUnitPrice(pricing, resolution, false)
	if err != nil {
		return VideoTaskQuote{}, err
	}

	grossCost, err := NormalizeVideoTaskPricingAmount(unitPrice * float64(seconds))
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video gross cost must be finite")
	}
	actualCost := grossCost * rateMultiplier
	if !validVideoPriceMultiplier(actualCost) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video actual cost must be finite")
	}
	accountUnitPrice, _ := decimal.NewFromFloat(unitPrice).Round(10).Float64()
	accountBaseCost, err := NormalizeVideoTaskPricingAmount(accountUnitPrice * float64(seconds))
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account base cost is outside pricing precision")
	}
	accountCost := accountBaseCost * accountRateMultiplier
	if !validVideoPriceMultiplier(accountCost) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account cost must be finite")
	}
	actualCost, err = NormalizeVideoTaskSettlementAmount(actualCost)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video actual cost is outside applied precision")
	}
	accountCost, err = NormalizeVideoTaskSettlementAmount(accountCost)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account cost is outside applied precision")
	}
	return VideoTaskQuote{
		BillingMode:           BillingModeVideo,
		BillingModel:          strings.TrimSpace(billingModel),
		Effective:             VideoTaskEffectiveParams{Seconds: seconds, Resolution: resolution, VideoCount: 1},
		UnitPriceUSD:          unitPrice,
		GrossCostUSD:          grossCost,
		ActualCostUSD:         actualCost,
		AccountUnitPriceUSD:   accountUnitPrice,
		AccountBaseCostUSD:    accountBaseCost,
		AccountCostUSD:        accountCost,
		RateMultiplier:        rateMultiplier,
		AccountRateMultiplier: accountRateMultiplier,
	}, nil
}

// resolveVideoReferenceTaskQuote 无参考视频时加收配置秒数，有参考视频时加收参考视频实际总时长；生成时长不变。
func resolveVideoReferenceTaskQuote(body []byte, billingModel string, pricing *ChannelModelPricing, rateMultiplier, accountRateMultiplier float64, referenceSeconds int) (VideoTaskQuote, error) {
	if pricing.VideoDefaultSeconds == nil || *pricing.VideoDefaultSeconds <= 0 || *pricing.VideoDefaultSeconds > videoTaskMaxSeconds {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video_default_seconds must be between 1 and 3600")
	}
	if !validVideoPriceMultiplier(rateMultiplier) || !validVideoPriceMultiplier(accountRateMultiplier) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video pricing multipliers must be finite and non-negative")
	}

	payload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoTaskRequest("invalid video create JSON: %v", err)
	}
	seconds, err := resolveVideoTaskSeconds(payload, *pricing.VideoDefaultSeconds, pricing.VideoAllowedSeconds)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	resolution := resolveVideoTaskResolution(payload, billingModel)
	referenceVideo := hasReferenceVideos(payload)
	if !referenceVideo {
		referenceSeconds = 0
	}
	billingSeconds, err := videoTaskBillingSeconds(pricing, seconds, referenceVideo, referenceSeconds)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	splitReferencePricing := referenceVideo && referenceSeconds > 0 && pricing.BillingMode == BillingModeVideoReference
	unitPrice, err := resolveVideoTaskUnitPrice(pricing, resolution, referenceVideo)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	generatedUnitPrice := unitPrice
	if splitReferencePricing {
		generatedUnitPrice, err = resolveVideoTaskUnitPrice(pricing, resolution, false)
		if err != nil {
			return VideoTaskQuote{}, err
		}
	}
	generatedSeconds := billingSeconds
	if splitReferencePricing {
		generatedSeconds = seconds
	}
	grossCost, err := videoReferenceTotalCost(unitPrice, generatedUnitPrice, generatedSeconds, referenceSeconds, splitReferencePricing)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	actualCost := grossCost * rateMultiplier
	if !validVideoPriceMultiplier(actualCost) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video actual cost must be finite")
	}
	accountUnitPrice, _ := decimal.NewFromFloat(unitPrice).Round(10).Float64()
	accountGeneratedUnitPrice, _ := decimal.NewFromFloat(generatedUnitPrice).Round(10).Float64()
	accountBaseCost, err := videoReferenceTotalCost(accountUnitPrice, accountGeneratedUnitPrice, generatedSeconds, referenceSeconds, splitReferencePricing)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account base cost is outside pricing precision")
	}
	accountCost := accountBaseCost * accountRateMultiplier
	if !validVideoPriceMultiplier(accountCost) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account cost must be finite")
	}
	actualCost, err = NormalizeVideoTaskSettlementAmount(actualCost)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video actual cost is outside applied precision")
	}
	accountCost, err = NormalizeVideoTaskSettlementAmount(accountCost)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video account cost is outside applied precision")
	}
	quote := VideoTaskQuote{
		BillingMode:           BillingModeVideoReference,
		BillingModel:          strings.TrimSpace(billingModel),
		Effective:             VideoTaskEffectiveParams{Seconds: seconds, Resolution: resolution, VideoCount: 1},
		UnitPriceUSD:          unitPrice,
		GrossCostUSD:          grossCost,
		ActualCostUSD:         actualCost,
		AccountUnitPriceUSD:   accountUnitPrice,
		AccountBaseCostUSD:    accountBaseCost,
		AccountCostUSD:        accountCost,
		RateMultiplier:        rateMultiplier,
		AccountRateMultiplier: accountRateMultiplier,
		ReferenceVideoSeconds: referenceSeconds,
	}
	if splitReferencePricing {
		quote.GeneratedUnitPriceUSD = &generatedUnitPrice
		quote.AccountGeneratedUnitPriceUSD = &accountGeneratedUnitPrice
		quote.AccountReferenceVideoSeconds = referenceSeconds
	}
	if billingSeconds != seconds {
		quote.BillingSeconds = billingSeconds
		quote.AccountBillingSeconds = billingSeconds
	}
	return quote, nil
}

func videoReferenceTotalCost(referenceUnitPrice, generatedUnitPrice float64, generatedSeconds, referenceSeconds int, splitReferencePricing bool) (float64, error) {
	amount := referenceUnitPrice * float64(generatedSeconds)
	if splitReferencePricing {
		amount = generatedUnitPrice*float64(generatedSeconds) + referenceUnitPrice*float64(referenceSeconds)
	}
	cost, err := NormalizeVideoTaskPricingAmount(amount)
	if err != nil {
		return 0, invalidVideoPricingConfig("video gross cost is outside pricing precision")
	}
	return cost, nil
}

// videoTaskBillingSeconds 仅参考视频独立单价模式加时：无参考加额外计费秒数，有参考加参考视频实际总时长。
func videoTaskBillingSeconds(pricing *ChannelModelPricing, seconds int, referenceVideo bool, referenceSeconds int) (int, error) {
	if pricing.VideoExtraSeconds < 0 || pricing.VideoExtraSeconds > videoTaskMaxSeconds {
		return 0, invalidVideoPricingConfig("video_extra_seconds must be between 0 and 3600")
	}
	if pricing.BillingMode != BillingModeVideoReference {
		return seconds, nil
	}
	if !referenceVideo {
		return seconds + pricing.VideoExtraSeconds, nil
	}
	if referenceSeconds < 0 || referenceSeconds > videoTaskMaxSeconds {
		return 0, invalidVideoTaskRequest("reference video duration must be between 0 and 3600 seconds")
	}
	return seconds + referenceSeconds, nil
}

// referenceVideoFields 与适配器实际转发的参考视频字段一致：MegaAi 原生、统一协议 videos 及沧元别名。
var referenceVideoFields = []string{"referenceVideos", "videos", "reference_videos", "video", "video_url", "input_video"}

// hasReferenceVideos 检测请求体是否携带参考视频（任一字段非空，或 content 中有视频片段）。
func hasReferenceVideos(payload map[string]any) bool {
	for _, key := range referenceVideoFields {
		v := payload[key]
		// MegaAi 原生 referenceVideos 只接受数组；其余别名可能是单个 URL 字符串。
		if _, isString := v.(string); isString && key == "referenceVideos" {
			continue
		}
		if nonEmptyVideoReference(v) {
			return true
		}
	}
	parts, _ := payload["content"].([]any)
	for _, part := range parts {
		m, _ := part.(map[string]any)
		kind, _ := m["type"].(string)
		role, _ := m["role"].(string)
		if strings.Contains(strings.ToLower(kind), "video") || strings.Contains(strings.ToLower(role), "video") {
			return true
		}
	}
	return false
}

func nonEmptyVideoReference(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		for _, item := range x {
			if nonEmptyVideoReference(item) {
				return true
			}
		}
	case map[string]any:
		return len(x) > 0
	}
	return false
}

func resolvePerRequestVideoTaskQuote(body []byte, billingModel string, pricing *ChannelModelPricing, rateMultiplier, accountRateMultiplier float64) (VideoTaskQuote, error) {
	unitPrice := 0.0
	if pricing.PerRequestPrice != nil {
		unitPrice = *pricing.PerRequestPrice
	}
	if !validVideoPriceMultiplier(unitPrice) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("per-request price must be finite and non-negative")
	}
	if !validVideoPriceMultiplier(rateMultiplier) || !validVideoPriceMultiplier(accountRateMultiplier) {
		return VideoTaskQuote{}, invalidVideoPricingConfig("video pricing multipliers must be finite and non-negative")
	}
	// 先按默认按次价完成金额校验，保持配置错误优先于请求体错误的既有次序。
	amounts, err := perRequestVideoTaskAmounts(unitPrice, rateMultiplier, accountRateMultiplier)
	if err != nil {
		return VideoTaskQuote{}, err
	}
	payload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return VideoTaskQuote{}, invalidVideoTaskRequest("invalid video create JSON: %v", err)
	}
	// 按次计费同样按请求分辨率命中档位（与按秒路径一致），未命中回退默认按次价。
	resolution := resolveVideoTaskResolution(payload, billingModel)
	if tierPrice := perRequestVideoTierPrice(pricing, resolution); tierPrice != nil && *tierPrice != unitPrice {
		amounts, err = perRequestVideoTaskAmounts(*tierPrice, rateMultiplier, accountRateMultiplier)
		if err != nil {
			return VideoTaskQuote{}, err
		}
		unitPrice = *tierPrice
	}
	return VideoTaskQuote{
		BillingMode:           BillingModePerRequest,
		BillingModel:          strings.TrimSpace(billingModel),
		Effective:             VideoTaskEffectiveParams{Seconds: resolveOptionalVideoTaskSeconds(payload), Resolution: resolution, VideoCount: 1},
		UnitPriceUSD:          unitPrice,
		GrossCostUSD:          amounts.gross,
		ActualCostUSD:         amounts.actual,
		AccountUnitPriceUSD:   amounts.accountUnit,
		AccountBaseCostUSD:    amounts.accountBase,
		AccountCostUSD:        amounts.accountCost,
		RateMultiplier:        rateMultiplier,
		AccountRateMultiplier: accountRateMultiplier,
	}, nil
}

// perRequestVideoTierPrice 按请求分辨率返回按次档位价（tier_label 归一化匹配，与按秒路径一致）。
func perRequestVideoTierPrice(pricing *ChannelModelPricing, resolution string) *float64 {
	for i := range pricing.Intervals {
		interval := &pricing.Intervals[i]
		if NormalizeVideoResolutionTier(interval.TierLabel) != resolution || interval.PerRequestPrice == nil {
			continue
		}
		return interval.PerRequestPrice
	}
	return nil
}

// perRequestVideoTaskAmount 按次报价的派生金额（毛额、实付、账户侧口径）。
type perRequestVideoTaskAmount struct {
	gross       float64
	actual      float64
	accountUnit float64
	accountBase float64
	accountCost float64
}

// perRequestVideoTaskAmounts 由按次单价派生报价金额；命中档位价后按同一口径重算。
func perRequestVideoTaskAmounts(unitPrice, rateMultiplier, accountRateMultiplier float64) (perRequestVideoTaskAmount, error) {
	if !validVideoPriceMultiplier(unitPrice) {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request price must be finite and non-negative")
	}
	grossCost, err := NormalizeVideoTaskPricingAmount(unitPrice)
	if err != nil {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request gross cost must be finite")
	}
	actualCost := grossCost * rateMultiplier
	if !validVideoPriceMultiplier(actualCost) {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request actual cost must be finite")
	}
	accountUnitPrice, _ := decimal.NewFromFloat(unitPrice).Round(10).Float64()
	accountBaseCost, err := NormalizeVideoTaskPricingAmount(accountUnitPrice)
	if err != nil {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request account base cost is outside pricing precision")
	}
	accountCost := accountBaseCost * accountRateMultiplier
	if !validVideoPriceMultiplier(accountCost) {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request account cost must be finite")
	}
	actualCost, err = NormalizeVideoTaskSettlementAmount(actualCost)
	if err != nil {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request actual cost is outside applied precision")
	}
	accountCost, err = NormalizeVideoTaskSettlementAmount(accountCost)
	if err != nil {
		return perRequestVideoTaskAmount{}, invalidVideoPricingConfig("per-request account cost is outside applied precision")
	}
	return perRequestVideoTaskAmount{
		gross:       grossCost,
		actual:      actualCost,
		accountUnit: accountUnitPrice,
		accountBase: accountBaseCost,
		accountCost: accountCost,
	}, nil
}

func decodeVideoPricingPayload(body []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, fmt.Errorf("body must be an object")
	}
	return payload, nil
}

func resolveVideoTaskSeconds(payload map[string]any, defaultSeconds int, allowed []int) (int, error) {
	seconds := defaultSeconds
	for _, field := range []string{"seconds", "duration", "duration_seconds"} {
		value, exists := payload[field]
		if !exists {
			continue
		}
		parsed, err := parseVideoTaskSeconds(value)
		if err != nil {
			return 0, invalidVideoTaskRequest("%s must be an integer between 1 and 3600", field)
		}
		seconds = parsed
		break
	}
	if seconds <= 0 || seconds > videoTaskMaxSeconds {
		return 0, invalidVideoTaskRequest("video seconds must be between 1 and 3600")
	}
	if len(allowed) > 0 {
		matched := false
		for _, candidate := range allowed {
			if seconds == candidate {
				matched = true
				break
			}
		}
		if !matched {
			return 0, invalidVideoTaskRequest("video seconds %d is not allowed", seconds)
		}
	}
	return seconds, nil
}

func resolveOptionalVideoTaskSeconds(payload map[string]any) int {
	for _, field := range []string{"seconds", "duration", "duration_seconds"} {
		value, exists := payload[field]
		if !exists {
			continue
		}
		seconds, err := parseVideoTaskSeconds(value)
		if err != nil {
			return 0
		}
		return seconds
	}
	return 0
}

func parseVideoTaskSeconds(value any) (int, error) {
	var text string
	switch value := value.(type) {
	case json.Number:
		text = value.String()
	case string:
		text = strings.TrimSpace(value)
	default:
		return 0, fmt.Errorf("not a number or numeric string")
	}
	if text == "" {
		return 0, fmt.Errorf("not an integer")
	}
	if !videoTaskDecimalPattern.MatchString(text) {
		return 0, fmt.Errorf("not a decimal number")
	}
	if !videoTaskDurationTextWithinBounds(text) {
		return 0, fmt.Errorf("numeric representation is too large")
	}
	number, ok := new(big.Rat).SetString(text)
	if !ok || number.Sign() <= 0 || number.Cmp(big.NewRat(videoTaskMaxSeconds, 1)) > 0 || number.Denom().Cmp(big.NewInt(1)) != 0 {
		return 0, fmt.Errorf("outside supported range")
	}
	return int(number.Num().Int64()), nil
}

func videoTaskDurationTextWithinBounds(text string) bool {
	if len(text) > videoTaskMaxNumericTextLength {
		return false
	}
	mantissa := text
	exponent := ""
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		mantissa = text[:index]
		exponent = text[index+1:]
	}
	mantissaDigits := 0
	for _, char := range mantissa {
		if char >= '0' && char <= '9' {
			mantissaDigits++
		}
	}
	if mantissaDigits > videoTaskMaxMantissaDigits {
		return false
	}
	if exponent == "" {
		return true
	}
	exponent = strings.TrimPrefix(strings.TrimPrefix(exponent, "+"), "-")
	if len(exponent) > videoTaskMaxExponentDigits {
		return false
	}
	magnitude, err := strconv.Atoi(exponent)
	return err == nil && magnitude <= videoTaskMaxExponentMagnitude
}

func resolveVideoTaskResolution(payload map[string]any, model string) string {
	if value, ok := payload["resolution"].(string); ok {
		if normalized := NormalizeVideoResolutionTier(value); normalized != "" {
			return normalized
		}
	}
	if value, ok := payload["size"].(string); ok {
		if normalized := NormalizeVideoResolutionTier(value); normalized != "" {
			return normalized
		}
	}
	if match := videoResolutionSuffixPattern.FindStringSubmatch(strings.TrimSpace(model)); len(match) == 2 {
		return strings.ToLower(match[1])
	}
	return "720p"
}

// NormalizeVideoResolutionTier returns the canonical label used for video tier matching.
func NormalizeVideoResolutionTier(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	switch value {
	case "854x480", "480x854", "480p":
		return "480p"
	case "1280x720", "720x1280", "720p":
		return "720p"
	case "1366x768", "768x1366", "768p":
		return "768p"
	case "1920x1080", "1080x1920", "1080p":
		return "1080p"
	case "3840x2160", "2160x3840", "2160p", "4k":
		return "4k"
	default:
		// 按次档位按原样保存（hd/sd 等），视频结算仍按分辨率别名命中。
		if normalized, ok := LookupVideoBillingResolution(value); ok {
			return normalized
		}
		return value
	}
}

func resolveVideoTaskUnitPrice(pricing *ChannelModelPricing, resolution string, referenceVideo bool) (float64, error) {
	for i := range pricing.Intervals {
		interval := &pricing.Intervals[i]
		if NormalizeVideoResolutionTier(interval.TierLabel) != resolution {
			continue
		}
		price := interval.VideoPricePerSecond
		if referenceVideo && interval.VideoReferencePricePerSecond != nil {
			price = interval.VideoReferencePricePerSecond
		}
		if price == nil {
			continue
		}
		if !validVideoPriceMultiplier(*price) {
			return 0, invalidVideoPricingConfig("video tier price must be finite and non-negative")
		}
		return *price, nil
	}
	price := pricing.VideoPricePerSecond
	if referenceVideo && pricing.VideoReferencePricePerSecond != nil {
		price = pricing.VideoReferencePricePerSecond
	}
	if price == nil || !validVideoPriceMultiplier(*price) {
		return 0, invalidVideoPricingConfig("video price is missing or invalid for resolution %s", resolution)
	}
	return *price, nil
}

func validVideoPriceMultiplier(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func applyEffectiveVideoDuration(body []byte, seconds int) ([]byte, error) {
	if seconds <= 0 || seconds > videoTaskMaxSeconds {
		return nil, invalidVideoTaskRequest("video seconds must be between 1 and 3600")
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, invalidVideoTaskRequest("invalid video create JSON: %v", err)
	}
	if payload == nil {
		return nil, invalidVideoTaskRequest("video create JSON body must be an object")
	}
	delete(payload, "duration")
	delete(payload, "duration_seconds")
	encoded, err := json.Marshal(strconv.Itoa(seconds))
	if err != nil {
		return nil, err
	}
	payload["seconds"] = encoded
	return json.Marshal(payload)
}

func invalidVideoTaskRequest(format string, args ...any) error {
	return infraerrors.Newf(http.StatusBadRequest, "VIDEO_TASK_INVALID_REQUEST", format, args...)
}

func invalidVideoPricingConfig(format string, args ...any) error {
	return infraerrors.Newf(http.StatusBadRequest, "VIDEO_TASK_PRICING_INVALID_CONFIG", format, args...)
}

func videoTaskQuoteFromMetadata(metadata map[string]any) (VideoTaskQuote, bool) {
	if metadata == nil {
		return VideoTaskQuote{}, false
	}
	requestMetadata, ok := videoTaskMetadataMap(metadata["request_metadata"])
	if !ok {
		return VideoTaskQuote{}, false
	}
	value, ok := requestMetadata["video_pricing_snapshot"]
	if !ok || value == nil {
		return VideoTaskQuote{}, false
	}
	if quote, ok := value.(VideoTaskQuote); ok {
		return quote, ValidVideoTaskQuote(&quote)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return VideoTaskQuote{}, false
	}
	var quote VideoTaskQuote
	if err := json.Unmarshal(raw, &quote); err != nil || !ValidVideoTaskQuote(&quote) {
		return VideoTaskQuote{}, false
	}
	return quote, true
}

func videoTaskMetadataMap(value any) (map[string]any, bool) {
	if metadata, ok := value.(map[string]any); ok {
		return metadata, true
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, false
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil || metadata == nil {
		return nil, false
	}
	return metadata, true
}

// ValidVideoTaskQuote checks immutable quote amounts against user and account billed durations.
func ValidVideoTaskQuote(quote *VideoTaskQuote) bool {
	if quote == nil || quote.Effective.VideoCount <= 0 || quote.Effective.VideoCount > VideoTaskMaxOutputs ||
		!validVideoPriceMultiplier(quote.UnitPriceUSD) || !validVideoPriceMultiplier(quote.GrossCostUSD) ||
		!validVideoPriceMultiplier(quote.ActualCostUSD) || !validVideoPriceMultiplier(quote.AccountUnitPriceUSD) ||
		!validVideoPriceMultiplier(quote.AccountBaseCostUSD) || !validVideoPriceMultiplier(quote.AccountCostUSD) ||
		!validVideoPriceMultiplier(quote.RateMultiplier) || !validVideoPriceMultiplier(quote.AccountRateMultiplier) {
		return false
	}
	count := decimal.NewFromInt(int64(quote.Effective.VideoCount))
	var gross, accountBase decimal.Decimal
	switch quote.BillingMode {
	case BillingModeVideo, BillingModeVideoReference:
		if quote.Effective.Seconds <= 0 || quote.Effective.Seconds > videoTaskMaxSeconds || strings.TrimSpace(quote.Effective.Resolution) == "" {
			return false
		}
		billingSeconds, accountSeconds := quote.BillingSeconds, quote.AccountBillingSeconds
		// 旧快照没有独立计费时长，按原生成时长回放。
		if billingSeconds == 0 {
			billingSeconds = quote.Effective.Seconds
		}
		if accountSeconds == 0 {
			accountSeconds = quote.Effective.Seconds
		}
		if billingSeconds < quote.Effective.Seconds || billingSeconds > quote.Effective.Seconds+videoTaskMaxSeconds ||
			accountSeconds < quote.Effective.Seconds || accountSeconds > quote.Effective.Seconds+videoTaskMaxSeconds ||
			(quote.BillingMode == BillingModeVideo && billingSeconds != quote.Effective.Seconds) {
			return false
		}
		if quote.GeneratedUnitPriceUSD != nil && (quote.BillingMode != BillingModeVideoReference || quote.ReferenceVideoSeconds < 1 ||
			quote.ReferenceVideoSeconds > videoTaskMaxSeconds || quote.Effective.Seconds+quote.ReferenceVideoSeconds != billingSeconds ||
			!validVideoPriceMultiplier(*quote.GeneratedUnitPriceUSD)) {
			return false
		}
		if quote.AccountGeneratedUnitPriceUSD != nil && (quote.AccountReferenceVideoSeconds < 1 || quote.AccountReferenceVideoSeconds > videoTaskMaxSeconds ||
			quote.Effective.Seconds+quote.AccountReferenceVideoSeconds != accountSeconds || !validVideoPriceMultiplier(*quote.AccountGeneratedUnitPriceUSD)) {
			return false
		}
		if quote.AccountGeneratedUnitPriceUSD == nil && quote.AccountReferenceVideoSeconds != 0 {
			return false
		}
		grossSeconds, accountCostSeconds := billingSeconds, accountSeconds
		generatedUnitPrice, accountGeneratedUnitPrice := quote.UnitPriceUSD, quote.AccountUnitPriceUSD
		if quote.GeneratedUnitPriceUSD != nil {
			grossSeconds = quote.Effective.Seconds
			generatedUnitPrice = *quote.GeneratedUnitPriceUSD
		}
		if quote.AccountGeneratedUnitPriceUSD != nil {
			accountCostSeconds = quote.Effective.Seconds
			accountGeneratedUnitPrice = *quote.AccountGeneratedUnitPriceUSD
		}
		gross = decimal.NewFromFloat(generatedUnitPrice).Mul(decimal.NewFromInt(int64(grossSeconds)))
		accountBase = decimal.NewFromFloat(accountGeneratedUnitPrice).Mul(decimal.NewFromInt(int64(accountCostSeconds)))
		if quote.GeneratedUnitPriceUSD != nil {
			gross = gross.Add(decimal.NewFromFloat(quote.UnitPriceUSD).Mul(decimal.NewFromInt(int64(quote.ReferenceVideoSeconds))))
		}
		if quote.AccountGeneratedUnitPriceUSD != nil {
			accountBase = accountBase.Add(decimal.NewFromFloat(quote.AccountUnitPriceUSD).Mul(decimal.NewFromInt(int64(quote.AccountReferenceVideoSeconds))))
		}
		gross = gross.Mul(count).Round(10)
		accountBase = accountBase.Mul(count).Round(10)
	case BillingModePerRequest:
		if quote.Effective.Seconds < 0 || quote.Effective.Seconds > videoTaskMaxSeconds || quote.BillingSeconds != 0 || quote.AccountBillingSeconds != 0 {
			return false
		}
		gross = decimal.NewFromFloat(quote.UnitPriceUSD).Mul(count).Round(10)
		accountBase = decimal.NewFromFloat(quote.AccountUnitPriceUSD).Mul(count).Round(10)
	default:
		return false
	}
	expectedActual := decimal.NewFromFloat(quote.GrossCostUSD).Mul(decimal.NewFromFloat(quote.RateMultiplier)).Round(8)
	expectedAccount := decimal.NewFromFloat(quote.AccountBaseCostUSD).Mul(decimal.NewFromFloat(quote.AccountRateMultiplier)).Round(8)
	return gross.Equal(decimal.NewFromFloat(quote.GrossCostUSD)) && accountBase.Equal(decimal.NewFromFloat(quote.AccountBaseCostUSD)) && expectedActual.Equal(decimal.NewFromFloat(quote.ActualCostUSD)) && expectedAccount.Equal(decimal.NewFromFloat(quote.AccountCostUSD))
}
