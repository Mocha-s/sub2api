package handler

import (
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

func (m *modelPlazaModel) tokenPriced() bool {
	return m.Pricing == nil || m.Pricing.BillingMode == string(service.BillingModeToken)
}

func (m *modelPlazaModel) officialOutputPrice() float64 {
	if p := m.OfficialPricing; p != nil && p.OutputPrice != nil {
		return *p.OutputPrice
	}
	return -1
}

func rankPlazaModels(g *modelPlazaGroup) {
	if len(g.Models) < 2 {
		return
	}
	// 与原网页 localeCompare 的模型名次序一致；比较器仅在当前请求内使用。
	names := collate.New(language.English)
	slices.SortStableFunc(g.Models, func(a, b modelPlazaModel) int {
		if a.rankRate != b.rankRate {
			return cmp.Compare(b.rankRate, a.rankRate)
		}
		if a.tokenPriced() != b.tokenPriced() {
			if a.tokenPriced() {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(b.officialOutputPrice(), a.officialOutputPrice()); c != 0 {
			return c
		}
		return names.CompareString(b.Name, a.Name)
	})
	if !slices.ContainsFunc(g.Models, func(m modelPlazaModel) bool { return m.Recommended }) {
		return
	}

	type pricedModel struct {
		model  *modelPlazaModel
		prices []float64
	}
	peers := map[string][]pricedModel{}
	for i := range g.Models {
		m := &g.Models[i]
		key, prices := plazaComparablePrices(g, m)
		if len(prices) > 0 {
			peers[key] = append(peers[key], pricedModel{m, prices})
		}
	}
	for _, group := range peers {
		if len(group) < 2 {
			continue
		}
		medians := make([]float64, len(group[0].prices))
		column := make([]float64, len(group))
		for j := range medians {
			for i, item := range group {
				column[i] = item.prices[j]
			}
			slices.Sort(column)
			lo, hi := column[(len(column)-1)/2], column[len(column)/2]
			medians[j] = lo + (hi-lo)/2
		}
		for _, item := range group {
			if !item.model.Recommended {
				continue
			}
			cheaper := false
			for i, v := range item.prices {
				if v > medians[i] {
					cheaper = false
					break
				}
				cheaper = cheaper || v < medians[i]
			}
			item.model.BestValue = cheaper
		}
	}
}

// 媒体平价行有时只在公开名标明规格（如 720p、10s）。不从厂商名或私有上游映射猜测规格。
var plazaMediaSpecToken = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+)?(?:p|k|s)|[0-9]+x[0-9]+)$`)

func plazaComparablePrices(g *modelPlazaGroup, m *modelPlazaModel) (string, []float64) {
	p := m.Pricing
	if p == nil {
		return "", nil
	}
	mode := service.BillingMode(p.BillingMode)
	rate := g.RateMultiplier
	if g.UserRateMultiplier != nil {
		rate = *g.UserRateMultiplier
	}
	if m.RateMultiplier != nil {
		rate = *m.RateMultiplier
	}
	switch mode {
	case service.BillingModeVideo, service.BillingModeVideoReference:
		if g.VideoRateIndependent {
			rate = g.VideoRateMultiplier
		}
	case service.BillingModeImage:
		if g.ImageRateIndependent {
			rate = g.ImageRateMultiplier
		}
	case service.BillingModePerRequest, service.BillingModeToken:
	default:
		return "", nil
	}
	// 同组同模式的零倍率使全组实付相同，不能产生严格低于中位价的标签。
	if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return "", nil
	}
	prices := map[string]float64{}
	valid := true
	add := func(key string, price *float64) {
		if price == nil {
			return
		}
		v := *price * rate
		if _, dup := prices[key]; dup || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			valid = false
			return
		}
		prices[key] = v
	}
	var mediaSpec []string
	if !m.tokenPriced() {
		for _, s := range strings.FieldsFunc(strings.ToLower(m.Name), func(r rune) bool { return strings.ContainsRune("-_/ :", r) }) {
			if plazaMediaSpecToken.MatchString(s) {
				mediaSpec = append(mediaSpec, s)
			}
		}
		slices.Sort(mediaSpec)
		if len(mediaSpec) == 0 && len(p.Intervals) == 0 {
			return "", nil
		}
	}
	if m.tokenPriced() {
		// 输入和输出都是必需维度；缓存、图片 token 等只有两边都报价时才可比较。
		add("image-in", p.ImageInputPrice)
		add("image-out", p.ImageOutputPrice)
		ivs := p.Intervals
		if len(ivs) == 0 {
			ivs = []userPricingIntervalDTO{{}}
		}
		for _, iv := range ivs {
			prefix := strconv.Itoa(iv.MinTokens) + ":"
			if iv.MaxTokens != nil {
				prefix += strconv.Itoa(*iv.MaxTokens)
			}
			prefix += "/"
			in := plazaTierPrice(iv.InputPrice, iv.InputMultiplier, p.InputPrice)
			out := plazaTierPrice(iv.OutputPrice, iv.OutputMultiplier, p.OutputPrice)
			if in == nil || out == nil {
				return "", nil
			}
			add(prefix+"input", in)
			add(prefix+"output", out)
			add(prefix+"write", plazaTierPrice(iv.CacheWritePrice, iv.CacheWriteMultiplier, p.CacheWritePrice))
			add(prefix+"write1h", plazaTierPrice(cmp.Or(iv.CacheWrite1hPrice, iv.CacheWritePrice), iv.CacheWriteMultiplier, p.CacheWrite1hPrice))
			add(prefix+"read", plazaTierPrice(iv.CacheReadPrice, iv.CacheReadMultiplier, p.CacheReadPrice))
		}
	} else {
		addUnit := func(prefix string, unit, reference *float64) {
			add(prefix, unit)
			if mode == service.BillingModeVideoReference {
				add(prefix+"/ref", cmp.Or(reference, unit, p.VideoReferencePricePerSecond))
			}
		}
		video := mode == service.BillingModeVideo || mode == service.BillingModeVideoReference
		if len(p.Intervals) == 0 {
			base := p.PerRequestPrice
			if video {
				base = cmp.Or(p.VideoPricePerSecond, base)
			}
			if base == nil {
				return "", nil
			}
			addUnit("base", base, p.VideoReferencePricePerSecond)
		}
		for _, iv := range p.Intervals {
			tier := service.NormalizeVideoBillingTierLabel(iv.TierLabel)
			if tier == "" {
				return "", nil
			}
			unit := iv.PerRequestPrice
			if video {
				unit = cmp.Or(iv.VideoPricePerSecond, unit)
			}
			if unit == nil {
				return "", nil
			}
			addUnit("tier:"+strconv.Quote(tier), unit, iv.VideoReferencePricePerSecond)
		}
	}
	if !valid || len(prices) == 0 {
		return "", nil
	}
	keys := slices.Sorted(maps.Keys(prices))
	amounts := make([]float64, len(keys))
	for i, k := range keys {
		amounts[i] = prices[k]
	}
	seconds := slices.Clone(p.VideoAllowedSeconds)
	slices.Sort(seconds)
	// 有序维度和生效条件共同标识价格表。JSON 保留字段边界，避免管理员自定义档名碰撞。
	key, err := json.Marshal([]any{mode, mediaSpec, keys, m.LongContextBasis, m.TimePricing, p.ReasoningEffortMultipliers, p.VideoDefaultSeconds, p.VideoExtraSeconds, seconds})
	if err != nil {
		return "", nil
	}
	return string(key), amounts
}

func plazaTierPrice(absolute, multiplier, base *float64) *float64 {
	if absolute != nil {
		return absolute
	}
	if base == nil || multiplier == nil {
		return base
	}
	v := *base * *multiplier
	return &v
}
