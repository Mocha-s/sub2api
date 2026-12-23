package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const canvasVideoFeatureKey = "canvas_video"

// The public catalog contains policy identifiers, never the exact source roster.
type CanvasVideoStrategy struct {
	ID     string `json:"id"`
	Family string `json:"family"`
	Mode   string `json:"mode"`
}

type canvasVideoFamily struct {
	Family                 string                  `json:"family"`
	SourceModels           []string                `json:"source_models,omitempty"` // legacy read-only compatibility
	BalancedMinSuccessRate float64                 `json:"balanced_min_success_rate"`
	EconomyMaxUSD          float64                 `json:"economy_max_usd"`
	BillingMode            BillingMode             `json:"billing_mode"`
	SalesPricing           canvasVideoSalesPricing `json:"sales_pricing"`
}

type canvasVideoSalesPricing struct {
	Tiers []canvasVideoSalesTier `json:"tiers"`
}

type canvasVideoSalesTier struct {
	TierLabel         string  `json:"tier_label"`
	PriceUSD          float64 `json:"price_usd"`
	ReferencePriceUSD float64 `json:"reference_price_usd"`
}

type canvasVideoConfig struct {
	Families []canvasVideoFamily `json:"families"`
}

// Presence, even malformed, must not open the legacy fixed-price routes.
func CanvasVideoEnabled(ch *Channel) bool {
	if ch == nil || ch.SourceGroupID == nil {
		return false
	}
	_, set := ch.FeaturesConfig[canvasVideoFeatureKey]
	return set
}

var canvasSourceVersion = regexp.MustCompile(`(?:^|[^a-z0-9])seedance[-_]?([0-9]+(?:\.[0-9]+)+)`)
var canvasSourceID = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.:/-]{0,199}$`)

const canvasSalesPricingRequired = "CANVAS_VIDEO_SALES_PRICING_REQUIRED"

func canvasFamilyKey(family string) (string, []string) {
	parts := strings.Split(strings.TrimPrefix(family, "seedance-"), "-")
	slices.Sort(parts[1:])
	return strings.Join(parts, "-"), parts[1:]
}

// Opaque aliases are neutral, but at least one ID must identify Seedance and explicit IDs must agree.
func canvasRouteFamily(variants map[string]bool, fallback string, models ...string) string {
	family := ""
	anySeedance := false
	for _, model := range models {
		model = strings.ToLower(model)
		loc := canvasSourceVersion.FindStringSubmatchIndex(model)
		if loc == nil {
			continue
		}
		if canvasSourceVersion.MatchString(model[loc[1]:]) {
			return ""
		}
		anySeedance = true
		tokens := strings.FieldsFunc(model[loc[1]:], func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9')
		})
		tokens = slices.DeleteFunc(tokens, func(token string) bool { return !variants[token] })
		slices.Sort(tokens)
		key := strings.Join(append([]string{model[loc[2]:loc[3]]}, slices.Compact(tokens)...), "-")
		if family != "" && family != key {
			return ""
		}
		family = key
	}
	if family != "" {
		return family
	}
	// 仅当至少一个 ID 识别为 Seedance 版本时才使用 fallback（单家族不透明路由）。
	if anySeedance {
		return fallback
	}
	return ""
}

func readCanvasVideoConfig(ch *Channel) (*canvasVideoConfig, json.RawMessage, error) {
	if ch == nil {
		return nil, nil, nil
	}
	value, set := ch.FeaturesConfig[canvasVideoFeatureKey]
	if !set {
		return nil, nil, nil
	}
	if !CanvasVideoEnabled(ch) {
		return nil, nil, infraerrors.BadRequest("INVALID_CANVAS_VIDEO_POLICY", "Canvas video policies require an exclusive channel with a source group")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, nil, infraerrors.BadRequest("INVALID_CANVAS_VIDEO_POLICY", "Invalid canvas video configuration")
	}
	cfg, err := parseCanvasVideoConfig(raw)
	return cfg, raw, err
}

func parseCanvasVideoConfig(raw json.RawMessage) (*canvasVideoConfig, error) {
	var input struct {
		Families []struct {
			canvasVideoFamily
			SalesPricing *struct {
				Tiers []struct {
					TierLabel         string          `json:"tier_label"`
					PriceUSD          json.RawMessage `json:"price_usd"`
					ReferencePriceUSD json.RawMessage `json:"reference_price_usd"`
				} `json:"tiers"`
			} `json:"sales_pricing"`
		} `json:"families"`
	}
	bad := func(format string, args ...any) (*canvasVideoConfig, error) {
		return nil, infraerrors.BadRequest("INVALID_CANVAS_VIDEO_POLICY", fmt.Sprintf(format, args...))
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || len(input.Families) == 0 || len(input.Families) > 32 {
		return bad("Configure 1–32 canvas video families")
	}
	cfg := &canvasVideoConfig{Families: make([]canvasVideoFamily, 0, len(input.Families))}
	families := map[string]bool{}
	for _, entry := range input.Families {
		f := entry.canvasVideoFamily
		if !ValidCanvasVideoFamily(f.Family) {
			return bad("Use a unique canonical Seedance family ID, got %q", f.Family)
		}
		key, variants := canvasFamilyKey(f.Family)
		if families[key] || len(slices.Compact(variants)) != len(variants) {
			return bad("Use a unique canonical Seedance family ID, got %q", f.Family)
		}
		families[key] = true
		if f.BalancedMinSuccessRate <= 0 || f.BalancedMinSuccessRate > 100 || !finitePrice(&f.EconomyMaxUSD) {
			return bad("Family %s: balanced success threshold must be (0,100] and economy maximum order price must be positive", f.Family)
		}
		if f.BillingMode == "" || entry.SalesPricing == nil {
			return nil, infraerrors.BadRequest(canvasSalesPricingRequired, fmt.Sprintf("Billing mode and sales pricing are required for family %s", f.Family))
		}
		if f.BillingMode != BillingModeVideo && f.BillingMode != BillingModePerRequest {
			return bad("Family %s: billing_mode must be video or per_request", f.Family)
		}
		seen := map[string]bool{}
		for _, tier := range entry.SalesPricing.Tiers {
			label := normalizeCanvasVideoTier(tier.TierLabel)
			if label == "" || seen[label] {
				return bad("Invalid or duplicate sales pricing tier %q for family %s", tier.TierLabel, f.Family)
			}
			seen[label] = true
			var price, reference *float64
			if err := json.Unmarshal(tier.PriceUSD, &price); err != nil || price == nil || !validVideoPriceMultiplier(*price) {
				return bad("Family %s tier %s: price_usd must be an explicit finite, non-negative number", f.Family, label)
			}
			if err := json.Unmarshal(tier.ReferencePriceUSD, &reference); err != nil || reference == nil || !validVideoPriceMultiplier(*reference) {
				return bad("Family %s tier %s: reference_price_usd must be an explicit finite, non-negative number", f.Family, label)
			}
			f.SalesPricing.Tiers = append(f.SalesPricing.Tiers, canvasVideoSalesTier{TierLabel: label, PriceUSD: *price, ReferencePriceUSD: *reference})
		}
		for _, required := range []string{"480p", "720p", "1080p"} {
			if !seen[required] {
				return bad("Missing sales pricing tier %s for family %s", required, f.Family)
			}
		}
		cfg.Families = append(cfg.Families, f)
	}
	return cfg, nil
}

func canvasSourceModels(cat *canvasVideoCatalog) []string {
	source := cat.groups.SourceGroup
	models := map[string]bool{}
	add := func(model string) {
		model = strings.ToLower(strings.TrimSpace(model))
		if canvasSourceID.MatchString(model) && !IsCanvasVideoStrategyID(model) && source.ModelAllowlist.Allows(model) {
			models[model] = true
		}
	}
	for _, m := range cat.lookup.channel.SupportedModels() {
		if m.Platform == source.Platform {
			add(m.Name)
		}
	}
	for i := range cat.accounts {
		a := &cat.accounts[i]
		if a.Platform == source.Platform && a.IsSchedulable() {
			for model := range a.GetModelMapping() {
				add(model)
			}
		}
	}
	out := make([]string, 0, len(models))
	for model := range models {
		out = append(out, model)
	}
	sort.Strings(out)
	return out
}

// ValidateCanvasVideoQuotePolicy rejects pre-matrix snapshots for new orders.
func ValidateCanvasVideoQuotePolicy(raw json.RawMessage) error {
	_, err := parseCanvasVideoConfig(raw)
	return err
}

func finiteNonNegativePrice(v float64) bool {
	return v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

func normalizeCanvasSalesTier(value string) string {
	return normalizeCanvasVideoTier(value)
}

func CanvasVideoConfiguredStrategies(ch *Channel) ([]CanvasVideoStrategy, error) {
	cfg, _, err := readCanvasVideoConfig(ch)
	if cfg == nil {
		return nil, err
	}
	out := make([]CanvasVideoStrategy, 0, len(cfg.Families)*3)
	for _, f := range cfg.Families {
		for _, mode := range []string{"reliable", "balanced", "economy"} {
			out = append(out, CanvasVideoStrategy{ID: f.Family + "-" + mode, Family: f.Family, Mode: mode})
		}
	}
	return out, nil
}

type CanvasVideoPlan struct {
	SalesGroupID, SalesChannelID, SourceGroupID, SourceChannelID int64
	Strategy                                                     CanvasVideoStrategy
	Policy                                                       json.RawMessage
	PriceUSD                                                     float64
	SalesUnitPriceUSD                                            float64
	SalesPriceUSD                                                float64
	SalesBillingMode                                             BillingMode
	SalesTierLabel                                               string
	SalesReference                                               bool
	Candidates                                                   []CanvasVideoCandidate
}

// resolveCanvasSalesPrice reads only the frozen Canvas sales matrix. Source pricing is
// deliberately not a fallback: a missing matrix entry makes the route unavailable.
func resolveCanvasSalesPrice(family canvasVideoFamily, resolution string, referenceVideo bool, seconds int) (unitPrice float64, orderPrice float64, err error) {
	resolution = normalizeCanvasSalesTier(resolution)
	if resolution == "" || seconds < 1 || seconds > videoTaskMaxSeconds {
		return 0, 0, ErrCanvasVideoUnavailable
	}
	for _, tier := range family.SalesPricing.Tiers {
		if normalizeCanvasSalesTier(tier.TierLabel) != resolution {
			continue
		}
		unitPrice = tier.PriceUSD
		if referenceVideo {
			unitPrice = tier.ReferencePriceUSD
		}
		if !finiteNonNegativePrice(unitPrice) {
			return 0, 0, ErrCanvasVideoUnavailable
		}
		switch family.BillingMode {
		case BillingModeVideo:
			orderPrice, err = NormalizeVideoTaskSettlementAmount(unitPrice * float64(seconds))
		case BillingModePerRequest:
			orderPrice, err = NormalizeVideoTaskSettlementAmount(unitPrice)
		default:
			return 0, 0, ErrCanvasVideoUnavailable
		}
		if err != nil || orderPrice < 0 {
			return 0, 0, ErrCanvasVideoUnavailable
		}
		return unitPrice, orderPrice, nil
	}
	return 0, 0, ErrCanvasVideoUnavailable
}

func canvasSalesRequest(body []byte) (resolution string, seconds int, reference bool, ok bool) {
	payload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return "", 0, false, false
	}
	resolution = NormalizeVideoResolutionTier(resolveVideoTaskResolution(payload, ""))
	seconds = resolveOptionalVideoTaskSeconds(payload)
	if seconds == 0 {
		seconds = 1
	}
	if videos, exists := payload["videos"]; exists {
		if list, isList := videos.([]any); isList {
			reference = len(list) > 0
		} else if list, isList := videos.([]string); isList {
			reference = len(list) > 0
		}
	}
	return resolution, seconds, reference, resolution != ""
}

type CanvasVideoPolicyService struct {
	channels *ChannelService
	videos   *VideoTaskService
	status   *UpstreamModelStatusService
}

func NewCanvasVideoPolicyService(channels *ChannelService, videos *VideoTaskService, status *UpstreamModelStatusService) *CanvasVideoPolicyService {
	return &CanvasVideoPolicyService{channels, videos, status}
}

type canvasVideoCatalog struct {
	userID         int64
	config         *canvasVideoConfig
	policy         json.RawMessage
	sale           *Channel
	groups         *ExclusiveMediaCatalog
	lookup         channelLookup
	accounts       []Account
	routesByFamily map[string][]canvasVideoRoute
	// referenceSeconds 是本次请求参考视频实际总时长，由 Quote 读取一次供所有候选报价使用。
	referenceSeconds int
}

func (s *CanvasVideoPolicyService) catalog(ctx context.Context, sale *Channel) (*canvasVideoCatalog, error) {
	cfg, raw, err := readCanvasVideoConfig(sale)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, ErrCanvasVideoNotFound
	}
	groups, err := s.channels.exclusiveMediaGroups(ctx, sale)
	if err != nil {
		return nil, err
	}
	cat := &canvasVideoCatalog{config: cfg, policy: raw, sale: sale, groups: groups}
	source := groups.SourceGroup
	if !mediaAllowed(groups.SalesGroup, source, BillingModeVideo) || s.channels.mediaAccounts == nil {
		return cat, nil
	}
	id, err := s.channels.repo.GetChannelIDByGroupID(ctx, source.ID)
	if err != nil || id == 0 {
		return cat, err
	}
	sc, err := s.channels.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if sc == nil || !sc.IsActive() || sc.SourceGroupID != nil || !containsInt64(sc.GroupIDs, source.ID) {
		return cat, nil
	}
	cache := populateChannelCache([]Channel{*sc}, map[int64]string{source.ID: source.Platform})
	cat.lookup = channelLookup{channel: cache.byID[id], cache: cache, platform: source.Platform}
	cat.accounts, err = s.channels.mediaAccounts.ListSchedulableByGroupID(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	cat.routesByFamily = s.discoverCanvasVideoRoutes(cat)
	return cat, nil
}

func canvasVideoAccountRoute(a *Account, mapped string) (string, string, bool) {
	if a == nil || a.ID <= 0 || a.Platform != PlatformOpenAI || !a.IsSchedulable() || !a.IsModelSupported(mapped) || a.GetModelRateLimitRemainingTime(mapped) > 0 {
		return "", "", false
	}
	if _, err := openAIVideoToken(a); err != nil {
		return "", "", false
	}
	upstream := strings.TrimSpace(a.GetMappedModel(mapped))
	adapter, err := resolveVideoAdapterName(a, nil)
	// Auto detection can POST probes and does not identify the provider at quote time.
	return upstream, adapter, err == nil && upstream != "" && adapter != VideoAdapterAutoVideoGenerations
}

type canvasVideoRoute struct {
	account      *Account
	candidate    CanvasVideoCandidate
	billingModel string
	price        *ChannelModelPricing
	successRate  float64 // -1 means there is no attributable, fresh numeric observation.
}

func (s *CanvasVideoPolicyService) discoverCanvasVideoRoutes(cat *canvasVideoCatalog) map[string][]canvasVideoRoute {
	variants := map[string]bool{"fast": true, "mini": true, "pro": true, "lite": true, "turbo": true}
	families := map[string]string{}
	for _, f := range cat.config.Families {
		key, suffix := canvasFamilyKey(f.Family)
		families[key] = f.Family
		for _, variant := range suffix {
			if normalizeCanvasVideoTier(variant) == "" {
				variants[variant] = true
			}
		}
	}
	type routeKey struct {
		model, upstream string
		accountID       int64
	}
	type matchedRoute struct {
		route  canvasVideoRoute
		family string
		exact  bool
	}
	var matched []matchedRoute
	seen := map[routeKey]int{}
	owners := map[string]string{}
	source := cat.groups.SourceGroup
	for _, model := range canvasSourceModels(cat) {
		mapping := resolveMapping(&cat.lookup, source.ID, model)
		mapped := mapping.MappedModel
		if !canvasSourceID.MatchString(mapped) || IsCanvasVideoStrategyID(mapped) {
			continue
		}
		for i := range cat.accounts {
			a := &cat.accounts[i]
			upstream, adapter, ok := canvasVideoAccountRoute(a, mapped)
			if !ok || !canvasSourceID.MatchString(upstream) || IsCanvasVideoStrategyID(upstream) {
				continue
			}
			fallback := ""
			if len(cat.config.Families) == 1 {
				fallback, _ = canvasFamilyKey(cat.config.Families[0].Family)
			}
			family := canvasRouteFamily(variants, fallback, model, mapped, upstream)
			if family == "" {
				continue
			}
			billing := model
			switch mapping.BillingModelSource {
			case BillingModelSourceRequested:
			case BillingModelSourceChannelMapped:
				billing = mapped
			case BillingModelSourceUpstream:
				billing = upstream
			default:
				continue
			}
			price := lookupPricingAcrossPlatforms(cat.lookup.cache, source.ID, source.Platform, billing)
			if price == nil || (!isVideoBillingMode(price.BillingMode) && price.BillingMode != BillingModePerRequest) || !explicitSourceMediaPrice(price) {
				continue
			}
			key := routeKey{strings.ToLower(model), strings.ToLower(upstream), a.ID}
			// Conflicting account mappings must not put one source model in two families.
			if owner, exists := owners[key.model]; !exists {
				owners[key.model] = family
			} else if owner != family {
				owners[key.model] = ""
			}
			if families[family] == "" {
				continue
			}
			_, exact := a.GetModelMapping()[mapped]
			at, duplicate := seen[key]
			if duplicate && (!exact || matched[at].exact) {
				continue
			}
			rate := s.status.videoRouteSuccessRate(upstreamStatusHost(a.GetCredential("base_url")), upstream)
			route := canvasVideoRoute{account: a, price: price, billingModel: billing, successRate: rate, candidate: CanvasVideoCandidate{AccountID: a.ID, Platform: a.Platform, SourceModel: model, MappedModel: mapped, UpstreamModel: upstream, Adapter: adapter, EndpointFingerprint: canvasEndpointFingerprint(a, adapter)}}
			entry := matchedRoute{route, family, exact}
			if duplicate {
				matched[at] = entry
			} else {
				seen[key] = len(matched)
				matched = append(matched, entry)
			}
		}
	}
	out := map[string][]canvasVideoRoute{}
	for _, m := range matched {
		if owners[strings.ToLower(m.route.candidate.SourceModel)] == m.family {
			family := families[m.family]
			out[family] = append(out[family], m.route)
		}
	}
	return out
}

// Some source SKUs encode a fixed resolution or duration; adapter validation alone accepts both as free fields.
func canvasVideoModelDimensions(c CanvasVideoCandidate) (resolution string, seconds int, compatible bool) {
	for _, id := range []string{c.SourceModel, c.MappedModel, c.UpstreamModel} {
		for _, word := range strings.FieldsFunc(strings.ToLower(id), func(r rune) bool { return r == '-' || r == '_' || r == '/' || r == ':' || r == '.' }) {
			if tier := normalizeCanvasVideoTier(word); tier != "" {
				if resolution != "" && resolution != tier {
					return "", 0, false
				}
				resolution = tier
			} else if val, ok := strings.CutSuffix(word, "s"); ok {
				if n, err := strconv.Atoi(val); err == nil {
					if n < 1 || n > videoTaskMaxSeconds || seconds != 0 && seconds != n {
						return "", 0, false
					}
					seconds = n
				}
			}
		}
	}
	return resolution, seconds, true
}

func canvasVideoPricingSupportsResolution(pricing *ChannelModelPricing, resolution string) bool {
	resolution = normalizeCanvasVideoTier(resolution)
	if pricing == nil || resolution == "" {
		return false
	}
	videoPriceValid := func(video, reference *float64) bool {
		if finitePrice(video) {
			return true
		}
		return pricing.BillingMode == BillingModeVideoReference && finitePrice(reference)
	}
	switch pricing.BillingMode {
	case BillingModeVideo, BillingModeVideoReference:
		if len(pricing.Intervals) == 0 {
			return videoPriceValid(pricing.VideoPricePerSecond, pricing.VideoReferencePricePerSecond)
		}
		for i := range pricing.Intervals {
			interval := &pricing.Intervals[i]
			if normalizeCanvasVideoTier(interval.TierLabel) == resolution && videoPriceValid(interval.VideoPricePerSecond, interval.VideoReferencePricePerSecond) {
				return true
			}
		}
	case BillingModePerRequest:
		if len(pricing.Intervals) == 0 {
			return finitePrice(pricing.PerRequestPrice)
		}
		for i := range pricing.Intervals {
			interval := &pricing.Intervals[i]
			if normalizeCanvasVideoTier(interval.TierLabel) == resolution && finitePrice(interval.PerRequestPrice) {
				return true
			}
		}
	}
	return false
}

func (s *CanvasVideoPolicyService) candidate(ctx context.Context, cat *canvasVideoCatalog, family canvasVideoFamily, r canvasVideoRoute, body []byte) (CanvasVideoCandidate, bool) {
	c := r.candidate
	res, seconds, compatible := canvasVideoModelDimensions(c)
	requestPayload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return c, false
	}
	requestResolution := resolveVideoTaskResolution(requestPayload, c.SourceModel)
	if !compatible || (res != "" && res != requestResolution) || !canvasVideoPricingSupportsResolution(r.price, requestResolution) || (seconds != 0 && int64(seconds) != gjson.GetBytes(body, "seconds").Int()) {
		return c, false
	}
	// Only the Mega adapter actually forwards seed; other adapters may silently drop it.
	if gjson.GetBytes(body, "seed").Exists() && c.Adapter != VideoAdapterMegaAi {
		return c, false
	}
	if s.videos == nil {
		return c, false
	}
	validator, ok := s.videos.provider.(VideoTaskCreateValidator)
	if !ok {
		return c, false
	}
	payload, err := sjson.SetBytes(body, "model", c.UpstreamModel)
	if err != nil {
		return c, false
	}
	pricingBody := payload
	// Existing video-reference price cards read referenceVideos. Preserve the adapter's own field names on dispatch.
	if refs := gjson.GetBytes(payload, "videos"); refs.Exists() {
		pricingBody, _ = sjson.SetRawBytes(pricingBody, "referenceVideos", []byte(refs.Raw))
	}
	if c.Adapter == VideoAdapterMegaAi {
		if rawPayload, err := seedanceRawPayload(payload); err != nil {
			return c, false
		} else if references, present, err := megaAiReferenceImages(rawPayload); err != nil {
			return c, false
		} else if present {
			encoded, err := json.Marshal(references)
			if err != nil {
				return c, false
			}
			payload, err = sjson.SetRawBytes(payload, "referenceImages", encoded)
			if err != nil {
				return c, false
			}
		}
		payload, _ = sjson.DeleteBytes(payload, "images")
		for _, field := range []struct{ from, to string }{{"videos", "referenceVideos"}, {"audios", "referenceAudios"}} {
			if refs := gjson.GetBytes(payload, field.from); refs.Exists() {
				payload, _ = sjson.SetRawBytes(payload, field.to, []byte(refs.Raw))
				payload, _ = sjson.DeleteBytes(payload, field.from)
			}
		}
	}
	if err := validator.ValidateCreate(withVideoTaskEndpoint(ctx, VideoTaskEndpointVideoGenerations), r.account, payload, "application/json", c.UpstreamModel); err != nil {
		return c, false
	}
	source := cat.groups.SourceGroup
	key := &APIKey{GroupID: &source.ID, Group: source}
	rate := source.RateMultiplier
	if isVideoBillingMode(r.price.BillingMode) {
		rate = resolveVideoRateMultiplier(key, rate)
	} else {
		rate, _ = computePeakAwareMultipliers(key, rate, time.Now())
	}
	// 正式订单使用请求者在来源组的有效倍率，草稿预览没有买家，显示来源基准价。
	if cat.userID > 0 {
		if s.videos.pricingResolver == nil {
			return c, false
		}
		selection := s.videos.pricingResolver.ResolveVideoTaskPricing(ctx, VideoTaskPricingResolveInput{GroupID: source.ID, UserID: cat.userID, APIKey: key, Account: r.account, RequestedModel: c.SourceModel, UpstreamModel: c.UpstreamModel})
		if selection.Pricing == nil || selection.BillingModel != r.billingModel || selection.ChannelID != cat.lookup.channel.ID {
			return c, false
		}
		rate = selection.RateMultiplier
	}
	q, err := resolveVideoTaskQuote(pricingBody, r.billingModel, r.price, rate, r.account.BillingRateMultiplier(), cat.referenceSeconds)
	if err != nil || q.ActualCostUSD <= 0 {
		return c, false
	}
	statsPrice := findVideoAccountStatsPricing(cat.lookup.channel, r.account.ID, source.ID, source.Platform, r.billingModel)
	applyVideoAccountStatsPricing(&q, statsPrice, pricingBody)
	if !ValidVideoTaskQuote(&q) {
		return c, false
	}
	resolution, salesSeconds, reference, ok := canvasSalesRequest(body)
	if !ok {
		return c, false
	}
	if q.BillingSeconds > 0 {
		salesSeconds = q.BillingSeconds
	}
	unitPrice, orderPrice, err := resolveCanvasSalesPrice(family, resolution, reference, salesSeconds)
	if err != nil {
		return c, false
	}
	c.Payload = payload
	c.Quote = q
	c.Sale = &CanvasVideoSale{BillingMode: family.BillingMode, Resolution: resolution, Seconds: salesSeconds, ReferenceVideo: reference, UnitPriceUSD: &unitPrice}
	if fixed, err := c.Sale.OrderPrice(); err != nil || fixed != orderPrice {
		return c, false
	}
	return c, true
}

func (s *CanvasVideoPolicyService) List(ctx context.Context, salesGroupID int64) ([]CanvasVideoStrategy, error) {
	sale, err := s.channels.exclusiveSalesChannel(ctx, salesGroupID)
	if err != nil {
		return nil, err
	}
	if sale == nil || !slices.Equal(sale.GroupIDs, []int64{salesGroupID}) {
		return nil, ErrCanvasVideoNotFound
	}
	return s.ListDraft(ctx, sale)
}

type canvasVideoPreviewRoute struct {
	SourceModel        string   `json:"source_model"`
	AccountID          int64    `json:"account_id"`
	SourcePriceUSD     float64  `json:"source_price_usd"`
	SalesUnitPriceUSD  float64  `json:"sales_unit_price_usd"`
	SalesOrderPriceUSD float64  `json:"sales_order_price_usd"`
	SuccessRate        *float64 `json:"success_rate"`
	RequestResolution  string   `json:"request_resolution"`
	BaselinePreview    bool     `json:"baseline_preview"`
}

type CanvasVideoPreviewStrategy struct {
	CanvasVideoStrategy
	Candidates []canvasVideoPreviewRoute `json:"candidates"`
}

// Preview uses the same dry-run validators and ranking as Quote and never writes a quote.
func (s *CanvasVideoPolicyService) Preview(ctx context.Context, sale *Channel, seconds int, resolution string) ([]CanvasVideoPreviewStrategy, error) {
	if err := validateChannelSalePricing(sale); err != nil {
		return nil, err
	}
	if s == nil {
		return nil, ErrCanvasVideoUnavailable
	}
	if resolution = normalizeCanvasVideoTier(resolution); resolution == "" {
		return nil, errCanvasRequest
	}
	cat, err := s.catalog(ctx, sale)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"prompt": "preview", "seconds": seconds, "resolution": resolution})
	out := []CanvasVideoPreviewStrategy{}
	for _, f := range cat.config.Families {
		routes := cat.routesByFamily[f.Family]
		for _, mode := range []string{"reliable", "balanced", "economy"} {
			id := f.Family + "-" + mode
			if !cat.groups.SalesGroup.ModelAllowlist.Allows(id) {
				continue
			}
			row := CanvasVideoPreviewStrategy{CanvasVideoStrategy: CanvasVideoStrategy{ID: id, Family: f.Family, Mode: mode}, Candidates: []canvasVideoPreviewRoute{}}
			for _, r := range s.rank(ctx, cat, f, routes, mode, body) {
				price, err := r.candidate.Sale.OrderPrice()
				if err != nil {
					continue
				}
				c := canvasVideoPreviewRoute{SourceModel: r.candidate.SourceModel, AccountID: r.account.ID, SourcePriceUSD: r.candidate.Quote.ActualCostUSD, SalesUnitPriceUSD: *r.candidate.Sale.UnitPriceUSD, SalesOrderPriceUSD: price, RequestResolution: resolution, BaselinePreview: true}
				if r.successRate >= 0 {
					c.SuccessRate = &r.successRate
				}
				row.Candidates = append(row.Candidates, c)
			}
			out = append(out, row)
		}
	}
	return out, nil
}

// ListDraft previews catalog visibility. Actual strategy eligibility depends on the request and current status.
func (s *CanvasVideoPolicyService) ListDraft(ctx context.Context, sale *Channel) ([]CanvasVideoStrategy, error) {
	cat, err := s.catalog(ctx, sale)
	if err != nil {
		return nil, err
	}
	out := []CanvasVideoStrategy{}
	for _, f := range cat.config.Families {
		available := false
		for _, r := range cat.routesByFamily[f.Family] {
			if s.canQuoteRoute(ctx, cat, f, r) {
				available = true
				break
			}
		}
		if !available {
			continue
		}
		for _, mode := range []string{"reliable", "balanced", "economy"} {
			id := f.Family + "-" + mode
			if cat.groups.SalesGroup.ModelAllowlist.Allows(id) {
				out = append(out, CanvasVideoStrategy{ID: id, Family: f.Family, Mode: mode})
			}
		}
	}
	return out, nil
}

func (s *CanvasVideoPolicyService) canQuoteRoute(ctx context.Context, cat *canvasVideoCatalog, family canvasVideoFamily, r canvasVideoRoute) bool {
	seconds := 5
	if p := r.price.VideoDefaultSeconds; p != nil {
		seconds = *p
	}
	if len(r.price.VideoAllowedSeconds) > 0 {
		seconds = r.price.VideoAllowedSeconds[0]
	}
	fixedRes, fixedSeconds, compatible := canvasVideoModelDimensions(r.candidate)
	if !compatible {
		return false
	}
	if fixedSeconds > 0 {
		seconds = fixedSeconds
	}
	for _, res := range []string{"720p", "480p", "1080p", "768p", "4k"} {
		if fixedRes != "" && res != fixedRes {
			continue
		}
		body := []byte(fmt.Sprintf(`{"prompt":"preview","resolution":%q,"seconds":%d}`, res, seconds))
		if _, ok := s.candidate(ctx, cat, family, r, body); ok {
			return true
		}
		if r.price.BillingMode == BillingModeVideoReference {
			body, _ = sjson.SetBytes(body, "videos", []string{"https://example.invalid/reference.mp4"})
			if _, ok := s.candidate(ctx, cat, family, r, body); ok {
				return true
			}
		}
	}
	return false
}

func (s *CanvasVideoPolicyService) rank(ctx context.Context, cat *canvasVideoCatalog, f canvasVideoFamily, routes []canvasVideoRoute, mode string, body []byte) []canvasVideoRoute {
	var eligible []canvasVideoRoute
	for _, r := range routes {
		if mode == "balanced" && r.successRate < f.BalancedMinSuccessRate {
			continue
		}
		c, ok := s.candidate(ctx, cat, f, r, body)
		if !ok {
			continue
		}
		if mode == "economy" && c.Quote.ActualCostUSD > f.EconomyMaxUSD {
			continue
		}
		r.candidate = c
		eligible = append(eligible, r)
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if mode != "reliable" && a.candidate.Quote.ActualCostUSD != b.candidate.Quote.ActualCostUSD {
			return a.candidate.Quote.ActualCostUSD < b.candidate.Quote.ActualCostUSD
		}
		if a.successRate != b.successRate {
			return a.successRate > b.successRate
		}
		if a.candidate.SourceModel != b.candidate.SourceModel {
			return a.candidate.SourceModel < b.candidate.SourceModel
		}
		if a.account.Priority != b.account.Priority {
			return a.account.Priority < b.account.Priority
		}
		return a.account.ID < b.account.ID
	})
	return eligible[:min(len(eligible), CanvasVideoMaxCandidates)]
}

// canvasReferenceSeconds 在任一候选的来源价或账户成本价为「参考视频独立单价」且请求带参考视频时，
// 经该候选账户读取一次参考视频总时长；读不出即拒绝。
func (s *CanvasVideoPolicyService) canvasReferenceSeconds(ctx context.Context, cat *canvasVideoCatalog, routes []canvasVideoRoute, body []byte) (int, error) {
	payload, err := decodeVideoPricingPayload(body)
	if err != nil || !hasReferenceVideos(payload) || s.videos == nil {
		return 0, nil
	}
	for _, r := range routes {
		stats := findVideoAccountStatsPricing(cat.lookup.channel, r.account.ID, cat.groups.SourceGroup.ID, cat.groups.SourceGroup.Platform, r.billingModel)
		if r.price.BillingMode == BillingModeVideoReference || (stats != nil && stats.BillingMode == BillingModeVideoReference) {
			return probeReferenceVideoSeconds(ctx, r.account, payload, s.videos.openReferenceVideo)
		}
	}
	return 0, nil
}

func (s *CanvasVideoPolicyService) Quote(ctx context.Context, userID, salesGroupID int64, model string, body []byte, fallback bool) (*CanvasVideoPlan, error) {
	if !IsCanvasVideoStrategyID(model) {
		return nil, ErrCanvasVideoNotFound
	}
	sale, err := s.channels.exclusiveSalesChannel(ctx, salesGroupID)
	if err != nil {
		return nil, err
	}
	if sale == nil || !slices.Equal(sale.GroupIDs, []int64{salesGroupID}) {
		return nil, ErrCanvasVideoNotFound
	}
	cat, err := s.catalog(ctx, sale)
	if err != nil {
		return nil, err
	}
	cat.userID = userID
	// 团队按所有者的来源价筛选线路，销售端的固定价不变。
	if teamID, _ := ctx.Value(ctxkey.TeamID).(int64); teamID > 0 && userID > 0 {
		cat.userID = requestRateUserID(ctx)
	}
	if !cat.groups.SalesGroup.ModelAllowlist.Allows(model) {
		return nil, ErrCanvasVideoNotFound
	}
	split := strings.LastIndexByte(model, '-')
	family, mode := model[:split], model[split+1:]
	for _, f := range cat.config.Families {
		if f.Family != family {
			continue
		}
		if cat.referenceSeconds, err = s.canvasReferenceSeconds(ctx, cat, cat.routesByFamily[f.Family], body); err != nil {
			return nil, err
		}
		eligible := s.rank(ctx, cat, f, cat.routesByFamily[f.Family], mode, body)
		if len(eligible) == 0 {
			return nil, ErrCanvasVideoUnavailable
		}
		n := len(eligible)
		if !fallback {
			n = 1
		}
		plan := &CanvasVideoPlan{SalesGroupID: salesGroupID, SalesChannelID: sale.ID, SourceGroupID: cat.groups.SourceGroup.ID, SourceChannelID: cat.lookup.channel.ID, Strategy: CanvasVideoStrategy{ID: model, Family: family, Mode: mode}, Policy: cat.policy}
		for _, r := range eligible[:n] {
			if r.candidate.Sale == nil {
				return nil, ErrCanvasVideoUnavailable
			}
			if len(plan.Candidates) == 0 {
				plan.SalesUnitPriceUSD = *r.candidate.Sale.UnitPriceUSD
				plan.SalesBillingMode = r.candidate.Sale.BillingMode
				plan.SalesTierLabel = r.candidate.Sale.Resolution
				plan.SalesReference = r.candidate.Sale.ReferenceVideo
				plan.SalesPriceUSD, err = r.candidate.Sale.OrderPrice()
				if err != nil {
					return nil, err
				}
				plan.PriceUSD = plan.SalesPriceUSD
			} else {
				// 备用线路售价须与首选一致；不一致（如来源计费秒数不同）只剔除该备用，不拒绝整单。
				other, err := r.candidate.Sale.OrderPrice()
				if err != nil || other != plan.SalesPriceUSD || *r.candidate.Sale.UnitPriceUSD != plan.SalesUnitPriceUSD || r.candidate.Sale.BillingMode != plan.SalesBillingMode || r.candidate.Sale.Resolution != plan.SalesTierLabel || r.candidate.Sale.ReferenceVideo != plan.SalesReference {
					continue
				}
			}
			plan.Candidates = append(plan.Candidates, r.candidate)
		}
		return plan, nil
	}
	return nil, ErrCanvasVideoNotFound
}
