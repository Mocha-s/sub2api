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

var canvasSourceVersion = regexp.MustCompile(`seedance[-_]?([0-9]+(?:\.[0-9]+)+)`)
var canvasSourceID = regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.:/-]{0,199}$`)

// Opaque upstream aliases carry no version facts; the administrator's explicit roster is authoritative.
func canvasFamilyMatches(family, model string) bool {
	model = strings.ToLower(model)
	m := canvasSourceVersion.FindStringSubmatchIndex(model)
	if m == nil {
		return true
	}
	version, variants, _ := strings.Cut(strings.TrimPrefix(family, "seedance-"), "-")
	if model[m[2]:m[3]] != version {
		return false
	}
	modelTokens := strings.FieldsFunc(model[m[1]:], func(r rune) bool { return r < 'a' || r > 'z' })
	familyTokens := strings.Split(variants, "-")
	for _, variant := range []string{"fast", "mini", "pro", "lite"} {
		if slices.Contains(modelTokens, variant) != slices.Contains(familyTokens, variant) {
			return false
		}
	}
	return true
}

func readCanvasVideoConfig(ch *Channel) (*canvasVideoConfig, json.RawMessage, error) {
	if ch == nil {
		return nil, nil, nil
	}
	value, set := ch.FeaturesConfig[canvasVideoFeatureKey]
	if !set {
		return nil, nil, nil
	}
	bad := func(reason string) (*canvasVideoConfig, json.RawMessage, error) {
		return nil, nil, infraerrors.BadRequest("INVALID_CANVAS_VIDEO_POLICY", reason)
	}
	if !CanvasVideoEnabled(ch) {
		return bad("Canvas video policies require an exclusive channel with a source group")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return bad("Invalid canvas video configuration")
	}
	var cfg canvasVideoConfig
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil || len(cfg.Families) == 0 || len(cfg.Families) > 32 {
		return bad("Configure 1–32 canvas video families")
	}
	var rawConfig struct {
		Families []map[string]json.RawMessage `json:"families"`
	}
	if err := json.Unmarshal(raw, &rawConfig); err != nil || len(rawConfig.Families) != len(cfg.Families) {
		return bad("Invalid canvas video configuration")
	}
	families, models := map[string]bool{}, map[string]bool{}
	for i, f := range cfg.Families {
		if !ValidCanvasVideoFamily(f.Family) || families[f.Family] {
			return bad("Use a unique canonical Seedance family ID")
		}
		families[f.Family] = true
		if f.BalancedMinSuccessRate <= 0 || f.BalancedMinSuccessRate > 100 || !finitePrice(&f.EconomyMaxUSD) {
			return bad("Balanced success threshold must be (0,100] and economy maximum order price must be positive")
		}
		if _, present := rawConfig.Families[i]["billing_mode"]; !present {
			return nil, nil, infraerrors.BadRequest("CANVAS_VIDEO_SALES_PRICING_REQUIRED", fmt.Sprintf("Billing mode and sales pricing are required for family %s", f.Family))
		}
		if len(f.SalesPricing.Tiers) == 0 {
			if _, present := rawConfig.Families[i]["sales_pricing"]; !present {
				return nil, nil, infraerrors.BadRequest("CANVAS_VIDEO_SALES_PRICING_REQUIRED", fmt.Sprintf("Sales pricing is required for family %s", f.Family))
			}
			return bad(fmt.Sprintf("Sales pricing tiers are required for family %s", f.Family))
		}
		if f.BillingMode != BillingModeVideo && f.BillingMode != BillingModePerRequest {
			return bad("Canvas billing_mode must be video or per_request")
		}
		rawPricing := map[string]json.RawMessage{}
		if err := json.Unmarshal(rawConfig.Families[i]["sales_pricing"], &rawPricing); err != nil {
			return bad(fmt.Sprintf("Invalid sales pricing for family %s", f.Family))
		}
		var rawTiers []map[string]json.RawMessage
		if err := json.Unmarshal(rawPricing["tiers"], &rawTiers); err != nil || len(rawTiers) != len(f.SalesPricing.Tiers) {
			return bad(fmt.Sprintf("Sales pricing tiers are required for family %s", f.Family))
		}
		tiers := map[string]bool{}
		for i := range f.SalesPricing.Tiers {
			tier := &f.SalesPricing.Tiers[i]
			label := normalizeCanvasSalesTier(tier.TierLabel)
			if label == "" || tiers[label] {
				return bad(fmt.Sprintf("Invalid or duplicate sales pricing tier %q for family %s", tier.TierLabel, f.Family))
			}
			tiers[label] = true
			if _, present := rawTiers[i]["price_usd"]; !present {
				return bad(fmt.Sprintf("Missing sales price at family %s tier %s", f.Family, label))
			}
			if _, present := rawTiers[i]["reference_price_usd"]; !present {
				return bad(fmt.Sprintf("Missing reference price at family %s tier %s", f.Family, label))
			}
			if !finiteNonNegativePrice(tier.PriceUSD) || !finiteNonNegativePrice(tier.ReferencePriceUSD) {
				return bad(fmt.Sprintf("Invalid sales pricing amount at family %s tier %s", f.Family, label))
			}
		}
		for _, required := range []string{"480p", "720p", "1080p"} {
			if !tiers[required] {
				return bad(fmt.Sprintf("Missing sales pricing tier %s for family %s", required, f.Family))
			}
		}
		for _, m := range f.SourceModels {
			key := strings.ToLower(m)
			if !canvasSourceID.MatchString(m) || IsCanvasVideoStrategyID(m) || models[key] || !canvasFamilyMatches(f.Family, m) {
				return bad("Use a unique exact source model matching its configured family")
			}
			models[key] = true
		}
	}
	return &cfg, raw, nil
}

func finiteNonNegativePrice(v float64) bool {
	return v >= 0 && !math.IsInf(v, 0) && !math.IsNaN(v)
}

func normalizeCanvasSalesTier(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "480", "480p", "854x480", "480x854":
		return "480p"
	case "720", "720p", "1280x720", "720x1280":
		return "720p"
	case "1080", "1080p", "1920x1080", "1080x1920":
		return "1080p"
	case "768p", "1366x768", "768x1366":
		return "768p"
	case "4k", "2160p", "3840x2160", "2160x3840":
		return "4k"
	default:
		return ""
	}
}

func canvasFamilySourceModels(cat *canvasVideoCatalog, f canvasVideoFamily) []string {
	if cat == nil || cat.lookup.channel == nil || cat.groups == nil || cat.groups.SourceGroup == nil {
		return nil
	}
	source := cat.groups.SourceGroup
	candidates := map[string]struct{}{}
	for _, m := range cat.lookup.channel.SupportedModels() {
		if m.Platform == source.Platform && !strings.Contains(m.Name, "*") {
			candidates[m.Name] = struct{}{}
		}
	}
	for i := range cat.accounts {
		if cat.accounts[i].Platform != source.Platform {
			continue
		}
		for model := range cat.accounts[i].GetModelMapping() {
			if !strings.Contains(model, "*") {
				candidates[model] = struct{}{}
			}
		}
	}
	for _, model := range f.SourceModels {
		candidates[model] = struct{}{}
	}
	out := make([]string, 0, len(candidates))
	for model := range candidates {
		if model == "" || IsCanvasVideoStrategyID(model) || !canvasFamilyMatches(f.Family, model) || !source.ModelAllowlist.Allows(model) {
			continue
		}
		out = append(out, model)
	}
	sort.Strings(out)
	return out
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
	Candidates                                                   []CanvasVideoCandidate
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
	userID   int64
	config   *canvasVideoConfig
	policy   json.RawMessage
	sale     *Channel
	groups   *ExclusiveMediaCatalog
	lookup   channelLookup
	accounts []Account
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
	return cat, err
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

func (s *CanvasVideoPolicyService) routes(cat *canvasVideoCatalog, f canvasVideoFamily) []canvasVideoRoute {
	var out []canvasVideoRoute
	if cat.lookup.channel == nil {
		return out
	}
	source := cat.groups.SourceGroup
	for _, model := range canvasFamilySourceModels(cat, f) {
		if !source.ModelAllowlist.Allows(model) {
			continue
		}
		mapping := resolveMapping(&cat.lookup, source.ID, model)
		mapped := mapping.MappedModel
		if !canvasFamilyMatches(f.Family, mapped) {
			continue
		}
		for i := range cat.accounts {
			a := &cat.accounts[i]
			upstream, adapter, ok := canvasVideoAccountRoute(a, mapped)
			if !ok || !canvasFamilyMatches(f.Family, upstream) {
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
			rate := s.status.videoRouteSuccessRate(upstreamStatusHost(a.GetCredential("base_url")), upstream)
			out = append(out, canvasVideoRoute{account: a, price: price, billingModel: billing, successRate: rate, candidate: CanvasVideoCandidate{AccountID: a.ID, Platform: a.Platform, SourceModel: model, MappedModel: mapped, UpstreamModel: upstream, Adapter: adapter, EndpointFingerprint: canvasEndpointFingerprint(a, adapter)}})
		}
	}
	return out
}

// Some source SKUs encode a fixed resolution or duration; adapter validation alone accepts both as free fields.
func canvasVideoModelDimensions(c CanvasVideoCandidate) (resolution string, seconds int, compatible bool) {
	for _, id := range []string{c.SourceModel, c.MappedModel, c.UpstreamModel} {
		for _, word := range strings.FieldsFunc(strings.ToLower(id), func(r rune) bool { return r == '-' || r == '_' || r == '/' || r == ':' || r == '.' }) {
			switch word {
			case "480p", "720p", "768p", "1080p", "2160p", "4k":
				tier := NormalizeVideoResolutionTier(word)
				if resolution != "" && resolution != tier {
					return "", 0, false
				}
				resolution = tier
			default:
				if val, ok := strings.CutSuffix(word, "s"); ok {
					if n, err := strconv.Atoi(val); err == nil {
						if n < 1 || n > videoTaskMaxSeconds || seconds != 0 && seconds != n {
							return "", 0, false
						}
						seconds = n
					}
				}
			}
		}
	}
	return resolution, seconds, true
}

func canvasVideoPricingSupportsResolution(pricing *ChannelModelPricing, resolution string) bool {
	if pricing == nil || strings.TrimSpace(resolution) == "" {
		return false
	}
	resolution = NormalizeVideoResolutionTier(resolution)
	if resolution == "" {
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
			if NormalizeVideoResolutionTier(interval.TierLabel) == resolution && videoPriceValid(interval.VideoPricePerSecond, interval.VideoReferencePricePerSecond) {
				return true
			}
		}
	case BillingModePerRequest:
		if len(pricing.Intervals) == 0 {
			return finitePrice(pricing.PerRequestPrice)
		}
		for i := range pricing.Intervals {
			interval := &pricing.Intervals[i]
			if NormalizeVideoResolutionTier(interval.TierLabel) == resolution && finitePrice(interval.PerRequestPrice) {
				return true
			}
		}
	}
	return false
}

func (s *CanvasVideoPolicyService) candidate(ctx context.Context, cat *canvasVideoCatalog, r canvasVideoRoute, body []byte) (CanvasVideoCandidate, bool) {
	c := r.candidate
	res, seconds, compatible := canvasVideoModelDimensions(c)
	requestPayload, err := decodeVideoPricingPayload(body)
	if err != nil {
		return c, false
	}
	requestResolution := resolveVideoTaskResolution(requestPayload, c.SourceModel)
	if !compatible || (res != "" && res != requestResolution) || (res == "" && !canvasVideoPricingSupportsResolution(r.price, requestResolution)) || (seconds != 0 && int64(seconds) != gjson.GetBytes(body, "seconds").Int()) {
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
		for _, field := range []struct{ from, to string }{{"images", "referenceImages"}, {"videos", "referenceVideos"}, {"audios", "referenceAudios"}} {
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
	q, err := ResolveVideoTaskQuote(pricingBody, r.billingModel, r.price, rate, r.account.BillingRateMultiplier())
	if err != nil || q.ActualCostUSD <= 0 {
		return c, false
	}
	statsPrice := findVideoAccountStatsPricing(cat.lookup.channel, r.account.ID, source.ID, source.Platform, r.billingModel)
	applyVideoAccountStatsPricing(&q, statsPrice, pricingBody)
	if !ValidVideoTaskQuote(&q) {
		return c, false
	}
	c.Payload = payload
	c.Quote = q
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
	SourceModel string   `json:"source_model"`
	AccountID   int64    `json:"account_id"`
	PriceUSD    float64  `json:"price_usd"`
	SuccessRate *float64 `json:"success_rate"`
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
	cat, err := s.catalog(ctx, sale)
	if err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"prompt": "preview", "seconds": seconds, "resolution": resolution})
	out := []CanvasVideoPreviewStrategy{}
	for _, f := range cat.config.Families {
		routes := s.routes(cat, f)
		for _, mode := range []string{"reliable", "balanced", "economy"} {
			id := f.Family + "-" + mode
			if !cat.groups.SalesGroup.ModelAllowlist.Allows(id) {
				continue
			}
			row := CanvasVideoPreviewStrategy{CanvasVideoStrategy: CanvasVideoStrategy{ID: id, Family: f.Family, Mode: mode}, Candidates: []canvasVideoPreviewRoute{}}
			for _, r := range s.rank(ctx, cat, f, routes, mode, body) {
				c := canvasVideoPreviewRoute{SourceModel: r.candidate.SourceModel, AccountID: r.account.ID, PriceUSD: r.candidate.Quote.ActualCostUSD}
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
		for _, r := range s.routes(cat, f) {
			if s.canQuoteRoute(ctx, cat, r) {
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

func (s *CanvasVideoPolicyService) canQuoteRoute(ctx context.Context, cat *canvasVideoCatalog, r canvasVideoRoute) bool {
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
		if _, ok := s.candidate(ctx, cat, r, body); ok {
			return true
		}
		if r.price.BillingMode == BillingModeVideoReference {
			body, _ = sjson.SetBytes(body, "videos", []string{"https://example.invalid/reference.mp4"})
			if _, ok := s.candidate(ctx, cat, r, body); ok {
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
		c, ok := s.candidate(ctx, cat, r, body)
		if !ok || (mode == "economy" && c.Quote.ActualCostUSD > f.EconomyMaxUSD) {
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
	if !cat.groups.SalesGroup.ModelAllowlist.Allows(model) {
		return nil, ErrCanvasVideoNotFound
	}
	split := strings.LastIndexByte(model, '-')
	family, mode := model[:split], model[split+1:]
	for _, f := range cat.config.Families {
		if f.Family != family {
			continue
		}
		eligible := s.rank(ctx, cat, f, s.routes(cat, f), mode, body)
		if len(eligible) == 0 {
			return nil, ErrCanvasVideoUnavailable
		}
		n := len(eligible)
		if !fallback {
			n = 1
		}
		plan := &CanvasVideoPlan{SalesGroupID: salesGroupID, SalesChannelID: sale.ID, SourceGroupID: cat.groups.SourceGroup.ID, SourceChannelID: cat.lookup.channel.ID, Strategy: CanvasVideoStrategy{ID: model, Family: family, Mode: mode}, Policy: cat.policy}
		for _, r := range eligible[:n] {
			plan.Candidates = append(plan.Candidates, r.candidate)
			plan.PriceUSD = math.Max(plan.PriceUSD, r.candidate.Quote.ActualCostUSD)
		}
		return plan, nil
	}
	return nil, ErrCanvasVideoNotFound
}
