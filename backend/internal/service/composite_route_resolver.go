package service

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
)

const (
	// CompositeRouteReasonAmbiguous marks a model whose explicit account
	// mappings span several provider platforms.
	CompositeRouteReasonAmbiguous = "model is exposed by multiple provider platforms"
	// CompositeRouteReasonOAuthAmbiguous is the ambiguous case where a claimant
	// holds an OAuth / setup-token credential that only the OpenAI gateway can
	// carry, and the model-name fallback would also pick an OpenAI-gateway
	// platform. The unresolved request would land in the Anthropic gateway
	// handler and select those credentials, so this group misconfiguration must
	// be rejected instead of guessing a platform from the model name.
	CompositeRouteReasonOAuthAmbiguous = "model is exposed by multiple provider platforms including OAuth accounts"
)

// OAuthAmbiguous reports whether the request must be rejected because the
// cross-platform ownership involves OpenAI-gateway OAuth credentials.
func (d CompositeRouteDecision) OAuthAmbiguous() bool {
	return !d.Matched && d.Reason == CompositeRouteReasonOAuthAmbiguous
}

// AmbiguousMessage is the client-facing rejection for an OAuthAmbiguous decision.
func (d CompositeRouteDecision) AmbiguousMessage() string {
	return fmt.Sprintf("Model %q is mapped on multiple provider platforms in this group; configure an explicit composite route", d.PublicModel)
}

type CompositeRouteResolver struct {
	repo                   CompositeModelRouteRepository
	modelOwnershipResolver CompositeModelOwnershipResolver
	targetRepo             CompositeGroupTargetRepository
}

func NewCompositeRouteResolver(repo CompositeModelRouteRepository) *CompositeRouteResolver {
	return &CompositeRouteResolver{repo: repo}
}

func (r *CompositeRouteResolver) SetModelOwnershipResolver(resolver CompositeModelOwnershipResolver) {
	if r != nil {
		r.modelOwnershipResolver = resolver
	}
}

func (r *CompositeRouteResolver) SetTargetRepository(repo CompositeGroupTargetRepository) {
	if r != nil {
		r.targetRepo = repo
	}
}

func (r *CompositeRouteResolver) ListCompositeTargets(ctx context.Context, groupID int64) ([]CompositeGroupTarget, error) {
	return r.loadTargets(ctx, groupID)
}

// ListExactPublicModels returns enabled, concrete route IDs suitable for a model catalog.
func (r *CompositeRouteResolver) ListExactPublicModels(ctx context.Context, groupID int64, endpoint string, includeSystemOne bool) ([]string, error) {
	if r == nil || r.repo == nil || groupID <= 0 {
		return nil, nil
	}
	routes, err := r.repo.ListByGroup(ctx, groupID, false)
	if err != nil {
		return nil, err
	}
	models := make([]string, 0, len(routes))
	for _, route := range routes {
		if route.Enabled && route.MatchType == CompositeRouteMatchExact &&
			(endpoint == "" || normalizeCompositeRouteEndpoint(route.Endpoint) == CompositeRouteEndpointAny || normalizeCompositeRouteEndpoint(route.Endpoint) == endpoint) {
			if model := strings.TrimSpace(route.PublicModel); model != "" {
				models = append(models, model)
			}
		}
	}
	if !includeSystemOne {
		models = filterSystemOneRouteModels(routes, models, endpoint)
	}
	return models, nil
}

func (r *CompositeRouteResolver) FilterCodexModels(ctx context.Context, groupID int64, models []string) ([]string, error) {
	if r == nil || r.repo == nil || groupID <= 0 {
		return models, nil
	}
	routes, err := r.repo.ListByGroup(ctx, groupID, false)
	if err != nil {
		return nil, err
	}
	return filterSystemOneRouteModels(routes, models, CompositeRouteEndpointResponses), nil
}

func filterSystemOneRouteModels(routes []CompositeModelRoute, models []string, endpoint string) []string {
	filtered := make([]string, 0, len(models))
	for _, model := range models {
		route, matched := matchCompositeRoute(routes, model, normalizeCompositeRouteEndpoint(endpoint))
		if !matched || route.TargetPlatform != PlatformTypeSafe {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

func (r *CompositeRouteResolver) Resolve(ctx context.Context, groupID int64, model, endpoint string) (CompositeRouteDecision, error) {
	model = strings.TrimSpace(model)
	endpoint = normalizeCompositeRouteEndpoint(endpoint)
	decision := CompositeRouteDecision{
		GroupID:     groupID,
		PublicModel: model,
		Endpoint:    endpoint,
	}
	if model == "" {
		decision.Reason = "model is required"
		return decision, nil
	}
	targets, err := r.loadTargets(ctx, groupID)
	if err != nil {
		return decision, err
	}
	decision.DynamicTargetsConfigured = len(targets) > 0

	if r != nil && r.repo != nil && groupID > 0 {
		routes, err := memoLoad(ctx, func(m *compositeResolveMemo) map[int64][]CompositeModelRoute { return m.routes }, groupID, func() ([]CompositeModelRoute, error) {
			return r.repo.ListByGroup(ctx, groupID, false)
		})
		if err != nil {
			return decision, fmt.Errorf("list composite routes: %w", err)
		}
		if route, ok := matchCompositeRoute(routes, model, endpoint); ok {
			upstreamModel := strings.TrimSpace(route.UpstreamModel)
			if upstreamModel == "" {
				upstreamModel = model
			}
			decision := CompositeRouteDecision{
				Matched:        true,
				Source:         CompositeRouteSourceExplicit,
				GroupID:        groupID,
				PublicModel:    model,
				TargetPlatform: route.TargetPlatform,
				UpstreamModel:  upstreamModel,
				Endpoint:       endpoint,
				Route:          &route,
			}
			if route.TargetGroupID != nil {
				if !applyCompositeTarget(&decision, targets, *route.TargetGroupID) {
					decision.Matched = false
					decision.Reason = "explicit route target group is unavailable or mismatched"
					return decision, nil
				}
			} else if len(targets) > 0 && !applyDetectedCompositeTarget(&decision, targets, route.TargetPlatform) {
				decision.Matched = false
				decision.Reason = "no enabled target group matches explicit route platform"
				return decision, nil
			}
			return decision, nil
		}
	}

	if r != nil && r.modelOwnershipResolver != nil && groupID > 0 {
		ownership, err := r.modelOwnershipResolver(ctx, groupID, model)
		if err != nil {
			// A recognizable model can still use the existing detector when the
			// account catalog is temporarily unavailable. Unknown aliases cannot.
			if _, detectable := DetectModelPlatform(model); !detectable {
				return decision, fmt.Errorf("resolve account model ownership: %w", err)
			}
		} else if ownership.Ambiguous {
			decision.Reason = CompositeRouteReasonAmbiguous
			// 未解析的请求由下游 handler 按模型名前缀兜底选平台；只有兜底落在
			// OpenAI 网关族时，OpenAI 网关 OAuth 声明方才会被误送进 Anthropic 管线。
			if guessed, ok := DetectModelPlatform(model); ok && ownership.OpenAIGatewayOAuthClaimed && domain.UsesOpenAIGateway(guessed) {
				decision.Reason = CompositeRouteReasonOAuthAmbiguous
			}
			return decision, nil
		} else if ownership.Matched {
			platform := strings.TrimSpace(ownership.TargetPlatform)
			if !isConcreteRequestPlatform(platform) {
				decision.Reason = "account model ownership has no concrete target platform"
				return decision, nil
			}
			decision := CompositeRouteDecision{
				Matched:        true,
				Source:         CompositeRouteSourceAccount,
				GroupID:        groupID,
				PublicModel:    model,
				TargetPlatform: platform,
				UpstreamModel:  model,
				Endpoint:       endpoint,
			}
			decision.DynamicTargetsConfigured = len(targets) > 0
			selected := false
			if ownership.TargetGroupID != nil {
				selected = applyCompositeTarget(&decision, targets, *ownership.TargetGroupID)
				if selected {
					preferEligibleCompositeTarget(&decision, targets, platform)
				}
			}
			if len(targets) > 0 && !selected && (ownership.TargetGroupID != nil || !applyDetectedCompositeTarget(&decision, targets, platform)) {
				decision.Matched = false
				decision.Reason = "no enabled target group matches account model ownership"
			}
			return decision, nil
		}
	}

	if platform, ok := DetectModelPlatform(model); ok {
		decision := CompositeRouteDecision{
			Matched:        true,
			Source:         CompositeRouteSourceDetector,
			GroupID:        groupID,
			PublicModel:    model,
			TargetPlatform: platform,
			UpstreamModel:  model,
			Endpoint:       endpoint,
		}
		if len(targets) > 0 {
			if !applyDetectedCompositeTarget(&decision, targets, platform) {
				decision.Matched = false
				decision.Reason = "no enabled target group matches detected platform"
				return decision, nil
			}
		}
		return decision, nil
	}
	decision.Reason = "no explicit route or built-in detector match"
	return decision, nil
}

func (r *CompositeRouteResolver) loadTargets(ctx context.Context, groupID int64) ([]CompositeGroupTarget, error) {
	if r == nil || r.targetRepo == nil || groupID <= 0 {
		return nil, nil
	}
	return memoLoad(ctx, func(m *compositeResolveMemo) map[int64][]CompositeGroupTarget { return m.targets }, groupID, func() ([]CompositeGroupTarget, error) {
		return r.targetRepo.ListByCompositeGroup(ctx, groupID, true)
	})
}

func applyCompositeTarget(decision *CompositeRouteDecision, targets []CompositeGroupTarget, targetID int64) bool {
	for _, target := range targets {
		if target.TargetGroupID != targetID || target.DeletedAt != nil || !target.Enabled || target.TargetGroup == nil || !target.TargetGroup.IsActive() || !isConcreteRequestPlatform(target.TargetGroup.Platform) || target.TargetGroup.Platform != decision.TargetPlatform {
			continue
		}
		decision.TargetGroupID = &target.TargetGroupID
		decision.TargetGroup = target.TargetGroup
		return true
	}
	return false
}

// compositeEndpointTargetAllows reports whether a target group may serve the
// request endpoint's capability: 生图/生视频是布尔串联的第二道门，目标分组没开
// 对应开关时不该被选中。
func compositeEndpointTargetAllows(endpoint string, group *Group) bool {
	if group == nil {
		return false
	}
	switch endpoint {
	case CompositeRouteEndpointImages:
		return group.AllowImageGeneration
	case CompositeRouteEndpointVideo:
		return group.AllowVideoGeneration
	default:
		return true
	}
}

// orderedCompositeTargets copies targets sorted by (priority, target_group_id),
// matching the legacy detector order.
func orderedCompositeTargets(targets []CompositeGroupTarget) []CompositeGroupTarget {
	ordered := append([]CompositeGroupTarget(nil), targets...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Priority != ordered[j].Priority {
			return ordered[i].Priority < ordered[j].Priority
		}
		return ordered[i].TargetGroupID < ordered[j].TargetGroupID
	})
	return ordered
}

func selectableCompositeTarget(target CompositeGroupTarget, platform string) bool {
	return target.DeletedAt == nil && target.Enabled && target.TargetGroup != nil &&
		target.TargetGroup.IsActive() && target.TargetGroup.Platform == platform
}

// applyEligibleCompositeTarget selects the first target that satisfies the
// endpoint capability; returns false when no target qualifies.
func applyEligibleCompositeTarget(decision *CompositeRouteDecision, targets []CompositeGroupTarget, platform string) bool {
	for _, target := range orderedCompositeTargets(targets) {
		if !selectableCompositeTarget(target, platform) || !compositeEndpointTargetAllows(decision.Endpoint, target.TargetGroup) {
			continue
		}
		decision.TargetGroupID = &target.TargetGroupID
		decision.TargetGroup = target.TargetGroup
		return true
	}
	return false
}

// preferEligibleCompositeTarget keeps the current selection when it can serve
// the endpoint capability; otherwise it switches to an eligible target of the
// same platform and falls back to the previous selection when none exists, so
// today's rejection behaviour is preserved.
func preferEligibleCompositeTarget(decision *CompositeRouteDecision, targets []CompositeGroupTarget, platform string) {
	if decision == nil || compositeEndpointTargetAllows(decision.Endpoint, decision.TargetGroup) {
		return
	}
	prevID, prevGroup := decision.TargetGroupID, decision.TargetGroup
	if applyEligibleCompositeTarget(decision, targets, platform) {
		return
	}
	decision.TargetGroupID, decision.TargetGroup = prevID, prevGroup
}

func applyDetectedCompositeTarget(decision *CompositeRouteDecision, targets []CompositeGroupTarget, platform string) bool {
	ordered := orderedCompositeTargets(targets)
	// 端点能力准入：生图/生视频端点优先选已开启对应开关的同平台目标；
	// 没有任何合格目标时退回原有顺序，既有拒绝行为不变。
	for _, target := range ordered {
		if !selectableCompositeTarget(target, platform) || !compositeEndpointTargetAllows(decision.Endpoint, target.TargetGroup) {
			continue
		}
		decision.TargetGroupID = &target.TargetGroupID
		decision.TargetGroup = target.TargetGroup
		return true
	}
	for _, target := range ordered {
		if !selectableCompositeTarget(target, platform) {
			continue
		}
		decision.TargetGroupID = &target.TargetGroupID
		decision.TargetGroup = target.TargetGroup
		return true
	}
	return false
}

func matchCompositeRoute(routes []CompositeModelRoute, model, endpoint string) (CompositeModelRoute, bool) {
	if len(routes) == 0 {
		return CompositeModelRoute{}, false
	}

	type candidate struct {
		route          CompositeModelRoute
		matchStrength  int
		endpointWeight int
		prefixLen      int
	}
	candidates := make([]candidate, 0, len(routes))
	for _, route := range routes {
		route.Endpoint = normalizeCompositeRouteEndpoint(route.Endpoint)
		if route.Endpoint != endpoint && route.Endpoint != CompositeRouteEndpointAny {
			continue
		}
		route.MatchType = normalizeCompositeRouteMatchType(route.MatchType)
		publicModel := strings.TrimSpace(route.PublicModel)
		if publicModel == "" {
			continue
		}

		matchStrength := 0
		prefixLen := len(publicModel)
		switch route.MatchType {
		case CompositeRouteMatchExact:
			if publicModel != model {
				continue
			}
			matchStrength = 2
		case CompositeRouteMatchPrefix:
			if !strings.HasPrefix(model, publicModel) {
				continue
			}
			matchStrength = 1
		default:
			continue
		}
		endpointWeight := 0
		if route.Endpoint == endpoint {
			endpointWeight = 1
		}
		candidates = append(candidates, candidate{
			route:          route,
			matchStrength:  matchStrength,
			endpointWeight: endpointWeight,
			prefixLen:      prefixLen,
		})
	}
	if len(candidates) == 0 {
		return CompositeModelRoute{}, false
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.matchStrength != b.matchStrength {
			return a.matchStrength > b.matchStrength
		}
		if a.endpointWeight != b.endpointWeight {
			return a.endpointWeight > b.endpointWeight
		}
		if a.prefixLen != b.prefixLen {
			return a.prefixLen > b.prefixLen
		}
		if a.route.Priority != b.route.Priority {
			return a.route.Priority < b.route.Priority
		}
		return a.route.ID < b.route.ID
	})
	return candidates[0].route, true
}
