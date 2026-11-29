package service

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// ExclusiveMediaOffer 是本次准入的报价快照，不改写持久化的 Key 或来源价卡。
type ExclusiveMediaOffer struct {
	SalesGroup, SourceGroup         *Group
	SalesChannelID, SourceChannelID int64
	SourceChannel                   *Channel
	PublicModel, SourceModel        string
	Pricing, SourcePricing          *ChannelModelPricing
}

type exclusiveMediaContextKey struct{}

func WithExclusiveMediaOffer(ctx context.Context, offer *ExclusiveMediaOffer) context.Context {
	return context.WithValue(ctx, exclusiveMediaContextKey{}, offer)
}
func ExclusiveMediaFromContext(ctx context.Context) *ExclusiveMediaOffer {
	if ctx == nil {
		return nil
	}
	v, _ := ctx.Value(exclusiveMediaContextKey{}).(*ExclusiveMediaOffer)
	return v
}

type ExclusiveMediaCatalog struct {
	SalesGroup, SourceGroup *Group
	Offers                  []ExclusiveMediaOffer
}

func (c *ExclusiveMediaCatalog) Lookup(model string) *ExclusiveMediaOffer {
	for i := range c.Offers {
		if c.Offers[i].PublicModel == model {
			return &c.Offers[i]
		}
	}
	return nil
}
func (c *ExclusiveMediaCatalog) supported() []SupportedModel {
	result := make([]SupportedModel, 0, len(c.Offers))
	for _, o := range c.Offers {
		result = append(result, SupportedModel{Name: o.PublicModel, Platform: o.SourceGroup.Platform, Pricing: o.Pricing})
	}
	return result
}

// 生产读取权威绑定，不用可能过期的“未启用”缓存来决定是否走普通价。
type exclusiveMediaChannelReader interface {
	ExclusiveMediaChannelID(context.Context, int64) (int64, error)
}

func (s *ChannelService) exclusiveSalesChannel(ctx context.Context, gid int64) (*Channel, error) {
	if reader, ok := s.repo.(exclusiveMediaChannelReader); ok {
		id, err := reader.ExclusiveMediaChannelID(ctx, gid)
		if err != nil || id == 0 {
			return nil, err
		}
		ch, err := s.repo.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if ch.SourceGroupID == nil {
			return nil, ErrExclusiveMediaUnavailable
		}
		return ch, nil
	}
	rows, err := s.repo.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rows[i].SourceGroupID != nil && len(rows[i].GroupIDs) == 1 && rows[i].GroupIDs[0] == gid {
			return &rows[i], nil
		}
	}
	return nil, nil
}

var ErrExclusiveMediaUnavailable = infraerrors.NotFound("MEDIA_MODEL_UNAVAILABLE", "Media model is unavailable for this group")

// nil,nil 专指未启用；任何读取失败都不允许回退到旧目录或旧计费路径。
func (s *ChannelService) ExclusiveMedia(ctx context.Context, sale *Group) (*ExclusiveMediaCatalog, error) {
	if s == nil || sale == nil || sale.ID <= 0 {
		return nil, nil
	}
	ch, err := s.exclusiveSalesChannel(ctx, sale.ID)
	if err != nil || ch == nil {
		return nil, err
	}
	return s.deriveExclusiveMedia(ctx, sale, ch)
}

func (s *ChannelService) deriveExclusiveMedia(ctx context.Context, sale *Group, ch *Channel) (*ExclusiveMediaCatalog, error) {
	if len(ch.GroupIDs) != 1 || sale == nil || sale.ID != ch.GroupIDs[0] || s.mediaAccounts == nil {
		return nil, ErrExclusiveMediaUnavailable
	}
	result, err := s.exclusiveMediaGroups(ctx, ch)
	if err != nil {
		return nil, err
	}
	sale, source := result.SalesGroup, result.SourceGroup
	id, err := s.repo.GetChannelIDByGroupID(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return result, nil
	}
	sc, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if sc == nil || !sc.IsActive() || sc.SourceGroupID != nil || !containsInt64(sc.GroupIDs, source.ID) {
		return result, nil
	}
	sc.normalizeBillingModelSource()
	accounts, err := s.mediaAccounts.ListSchedulableByGroupID(ctx, source.ID)
	if err != nil {
		return nil, err
	}
	// 通配符本身不是公开 ID。渠道与可调度账号均可提供具体候选，但出售要求两边同时支持。
	candidates := map[string]bool{}
	for _, m := range sc.SupportedModels() {
		if m.Platform == source.Platform {
			candidates[m.Name] = true
		}
	}
	for i := range accounts {
		if accounts[i].Platform == source.Platform {
			for m := range accounts[i].GetModelMapping() {
				if !strings.Contains(m, "*") {
					candidates[m] = true
				}
			}
		}
	}
	cache := populateChannelCache([]Channel{*sc}, map[int64]string{source.ID: source.Platform})
	lk := &channelLookup{cache: cache, channel: sc, platform: source.Platform}
	for m := range candidates {
		if m == "" || IsCanvasVideoStrategyID(m) || !source.ModelAllowlist.Allows(m) || !sale.ModelAllowlist.Allows(m) {
			continue
		}
		p := findPricingForModel(ch.ModelPricing, source.Platform, strings.ToLower(m))
		if !validExclusivePrice(p) || !mediaAllowed(sale, source, p.BillingMode) {
			continue
		}
		mapped := resolveMapping(lk, source.ID, m)
		var imageCapability OpenAIImagesCapability
		if p.BillingMode == BillingModeImage {
			req := OpenAIImagesRequest{Model: m, ExplicitModel: true, N: 1}
			req.RequiredCapability = classifyOpenAIImagesCapability(&req)
			imageCapability = req.RequiredCapabilityForModel(mapped.MappedModel)
		}
		var base *ChannelModelPricing
		ambiguous := false
		for i := range accounts {
			a := &accounts[i]
			if a.Platform != source.Platform || !a.IsSchedulable() || !a.IsModelSupported(mapped.MappedModel) {
				continue
			}
			if imageCapability != "" && !a.SupportsOpenAIImageCapability(imageCapability) {
				continue
			}
			name := m
			switch mapped.BillingModelSource {
			case BillingModelSourceChannelMapped:
				name = mapped.MappedModel
			case BillingModelSourceUpstream:
				name = a.GetMappedModel(mapped.MappedModel)
			case BillingModelSourceRequested:
			default:
				ambiguous = true
			}
			row := lookupPricingAcrossPlatforms(cache, source.ID, source.Platform, name)
			if row == nil || !sameExclusiveMediaUnit(p.BillingMode, row.BillingMode) || !explicitSourceMediaPrice(row) || (base != nil && base != row) {
				ambiguous = true
				break
			}
			base = row
		}
		if ambiguous || base == nil {
			continue
		}
		result.Offers = append(result.Offers, ExclusiveMediaOffer{SalesGroup: sale, SourceGroup: source, SalesChannelID: ch.ID, SourceChannelID: id, SourceChannel: sc, PublicModel: m, SourceModel: mapped.MappedModel, Pricing: p, SourcePricing: base})
	}
	sort.Slice(result.Offers, func(i, j int) bool { return result.Offers[i].PublicModel < result.Offers[j].PublicModel })
	return result, nil
}
func mediaAllowed(s, g *Group, mode BillingMode) bool {
	if mode == BillingModeImage {
		return s.AllowImageGeneration && g.AllowImageGeneration
	}
	return s.AllowVideoGeneration && g.AllowVideoGeneration
}
func finitePrice(p *float64) bool { return p != nil && *p > 0 && !math.IsInf(*p, 0) && !math.IsNaN(*p) }
func sameExclusiveMediaUnit(sale, source BillingMode) bool {
	return sale == source || (sale == BillingModeVideo && source == BillingModeVideoReference)
}
func explicitSourceMediaPrice(p *ChannelModelPricing) bool {
	if p == nil {
		return false
	}
	if isVideoBillingMode(p.BillingMode) {
		if finitePrice(p.VideoPricePerSecond) || finitePrice(p.VideoReferencePricePerSecond) {
			return true
		}
		for _, iv := range p.Intervals {
			if finitePrice(iv.VideoPricePerSecond) || finitePrice(iv.VideoReferencePricePerSecond) {
				return true
			}
		}
		return false
	}
	if finitePrice(p.PerRequestPrice) {
		return true
	}
	for _, iv := range p.Intervals {
		if finitePrice(iv.PerRequestPrice) {
			return true
		}
	}
	return false
}

// 请求进入上游前按实际尺寸校验来源价格，不能让只有档位价的图片自动落回全局默认价。
func (o *ExclusiveMediaOffer) ImageSourceUnit(size string) (float64, bool) {
	if o == nil || o.SourcePricing == nil || o.SourcePricing.BillingMode != BillingModeImage {
		return 0, false
	}
	price := o.SourcePricing.PerRequestPrice
	if iv := o.SourcePricing.GetTierByLabel(NormalizeImageBillingTierOrDefault(size)); iv != nil && iv.PerRequestPrice != nil {
		price = iv.PerRequestPrice
	}
	if !finitePrice(price) {
		return 0, false
	}
	return *price, true
}
func validExclusivePrice(p *ChannelModelPricing) bool {
	if p == nil {
		return false
	}
	positiveBase := finitePrice(p.PerRequestPrice)
	if p.BillingMode == BillingModeVideo {
		positiveBase = finitePrice(p.VideoPricePerSecond)
	}
	return positiveBase && p.Platform == PlatformOpenAI && (p.BillingMode == BillingModeVideo || p.BillingMode == BillingModePerRequest || p.BillingMode == BillingModeImage) && len(p.Intervals) == 0 && p.TimePricing == nil
}
func validateChannelSalePricing(ch *Channel) error {
	if _, _, err := readCanvasVideoConfig(ch); err != nil {
		return err
	}
	if ch.SourceGroupID == nil {
		return validateChannelConfig(ch.ModelPricing, ch.ModelMapping)
	}
	if e := validateExclusiveChannel(ch); e != nil {
		return e
	}
	return validateNoConflictingModels(ch.ModelPricing)
}
func validateExclusiveChannel(ch *Channel) error {
	if ch.SourceGroupID == nil {
		return nil
	}
	bad := func(reason string) error { return infraerrors.BadRequest("INVALID_EXCLUSIVE_MEDIA_CHANNEL", reason) }
	if *ch.SourceGroupID <= 0 || len(ch.GroupIDs) != 1 || ch.GroupIDs[0] == *ch.SourceGroupID {
		return bad("Select one exclusive sales group and a different source group")
	}
	for _, mapping := range ch.ModelMapping {
		if len(mapping) > 0 {
			return bad("Exclusive channels use the source model IDs without aliases")
		}
	}
	for i := range ch.ModelPricing {
		p := &ch.ModelPricing[i]
		if !validExclusivePrice(p) || len(p.Models) == 0 {
			return bad(fmt.Sprintf("Invalid fixed media price at row %d", i+1))
		}
		for _, m := range p.Models {
			if strings.TrimSpace(m) == "" || strings.Contains(strings.TrimSuffix(m, "*"), "*") {
				return bad("Use exact model IDs or one trailing wildcard")
			}
		}
	}
	return nil
}

func ProvideChannelService(repo ChannelRepository, groups GroupRepository, auth APIKeyAuthCacheInvalidator, pricing *PricingService, pub ChannelCachePubSub, accounts AccountRepository, targets CompositeGroupTargetRepository) *ChannelService {
	s := NewChannelService(repo, groups, auth, pricing, pub)
	s.mediaAccounts, s.mediaTargets = accounts, targets
	return s
}

func ExclusiveMediaFundingKey(ctx context.Context, key *APIKey) *APIKey {
	if o := ExclusiveMediaFromContext(ctx); o != nil && key != nil {
		return apiKeyWithBillingGroup(key, o.SalesGroup, &o.SalesGroup.ID)
	}
	return key
}

// PreviewExclusiveMedia 对未保存的配置采用与线上完全相同的目录算法。
func (s *ChannelService) PreviewExclusiveMedia(ctx context.Context, ch *Channel) (*ExclusiveMediaCatalog, error) {
	if ch.SourceGroupID == nil {
		return nil, ErrExclusiveMediaUnavailable
	}
	if e := validateChannelSalePricing(ch); e != nil {
		return nil, e
	}
	return s.deriveExclusiveMedia(ctx, &Group{ID: ch.GroupIDs[0]}, ch)
}
func (s *GatewayService) AuthorizeExclusiveMedia(ctx context.Context, key *APIKey, parentRead bool) error {
	if s == nil || s.channelService == nil || key == nil || key.GroupID == nil {
		return ErrExclusiveMediaUnavailable
	}
	r, ok := s.channelService.repo.(interface {
		ExclusiveMediaKeyAllowed(context.Context, int64, int64, int64, bool) (bool, error)
	})
	if !ok {
		return ErrExclusiveMediaUnavailable
	}
	allowed, err := r.ExclusiveMediaKeyAllowed(ctx, key.ID, key.UserID, *key.GroupID, parentRead)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrExclusiveMediaUnavailable
	}
	return nil
}

func ExclusiveSalesKey(key *APIKey, g *Group) *APIKey { return apiKeyWithBillingGroup(key, g, &g.ID) }

// LoadExclusiveMediaBinding 包含已停用渠道，便于读取存量任务而不开放新订单。
func (s *GatewayService) LoadExclusiveMediaBinding(ctx context.Context, gid int64) (*Channel, error) {
	if s == nil || s.channelService == nil || gid <= 0 {
		return nil, nil
	}
	return s.channelService.exclusiveSalesChannel(ctx, gid)
}
func (s *GatewayService) DeriveExclusiveMedia(ctx context.Context, sale *Group, ch *Channel) (*ExclusiveMediaCatalog, error) {
	return s.channelService.deriveExclusiveMedia(ctx, sale, ch)
}

func (s *ChannelService) exclusiveMediaGroups(ctx context.Context, ch *Channel) (*ExclusiveMediaCatalog, error) {
	if !ch.IsActive() || len(ch.GroupIDs) != 1 || s.groupRepo == nil {
		return nil, ErrExclusiveMediaUnavailable
	}
	sale, err := s.groupRepo.GetByIDLite(ctx, ch.GroupIDs[0])
	if err != nil {
		return nil, err
	}
	source, err := s.groupRepo.GetByIDLite(ctx, *ch.SourceGroupID)
	if err != nil {
		return nil, err
	}
	if sale == nil || source == nil || !sale.IsActive() || !sale.IsExclusive || !source.IsActive() || source.IsExclusive || source.Platform != PlatformOpenAI || sale.ID == source.ID || (sale.Platform != PlatformComposite && sale.Platform != source.Platform) {
		return nil, ErrExclusiveMediaUnavailable
	}
	if sale.Platform == PlatformComposite {
		if s.mediaTargets == nil {
			return nil, ErrExclusiveMediaUnavailable
		}
		targets, err := s.mediaTargets.ListByCompositeGroup(ctx, sale.ID, false)
		if err != nil {
			return nil, err
		}
		if len(targets) != 1 || !targets[0].Enabled || targets[0].TargetGroupID != source.ID {
			return nil, ErrExclusiveMediaUnavailable
		}
	}
	return &ExclusiveMediaCatalog{SalesGroup: sale, SourceGroup: source}, nil
}
