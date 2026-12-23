package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// WithResolvedTargetPlatform stores the concrete provider chosen for a request
// made through a composite group.
func WithResolvedTargetPlatform(ctx context.Context, platform string) context.Context {
	platform = strings.TrimSpace(platform)
	if ctx == nil || platform == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.ResolvedTargetPlatform, platform)
}

// ResolvedTargetPlatformFromContext returns the concrete provider chosen for
// the current request, if one was resolved.
func ResolvedTargetPlatformFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	platform, ok := ctx.Value(ctxkey.ResolvedTargetPlatform).(string)
	platform = strings.TrimSpace(platform)
	if !ok || platform == "" {
		return "", false
	}
	return platform, true
}

func WithCompositeRouteDecision(ctx context.Context, decision CompositeRouteDecision) context.Context {
	if ctx == nil || !decision.Matched {
		return ctx
	}
	ctx = WithResolvedTargetPlatform(ctx, decision.TargetPlatform)
	if model := strings.TrimSpace(decision.UpstreamModel); model != "" {
		ctx = context.WithValue(ctx, ctxkey.ResolvedUpstreamModel, model)
	}
	if model := strings.TrimSpace(decision.PublicModel); model != "" {
		ctx = context.WithValue(ctx, ctxkey.RequestedPublicModel, model)
	}
	if source := strings.TrimSpace(decision.Source); source != "" {
		ctx = context.WithValue(ctx, ctxkey.CompositeRouteSource, source)
	}
	if decision.TargetGroupID != nil && *decision.TargetGroupID > 0 {
		ctx = context.WithValue(ctx, ctxkey.CompositeTargetGroupID, *decision.TargetGroupID)
	}
	return ctx
}

func CompositeTargetGroupIDFromContext(ctx context.Context) (int64, bool) {
	if ctx == nil {
		return 0, false
	}
	id, ok := ctx.Value(ctxkey.CompositeTargetGroupID).(int64)
	return id, ok && id > 0
}

func WithCompositeBillingGroup(ctx context.Context, group *Group) context.Context {
	if ctx == nil || !IsGroupContextValid(group) {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.CompositeBillingGroup, group)
}

func CompositeBillingGroupFromContext(ctx context.Context) (*Group, bool) {
	if ctx == nil {
		return nil, false
	}
	group, ok := ctx.Value(ctxkey.CompositeBillingGroup).(*Group)
	return group, ok && IsGroupContextValid(group)
}

// UsageLogGroupID returns the group ID to persist on usage_logs and ops_error_logs.
// For canvas-managed hidden composite groups, keep the composite group ID so
// hidden-group redaction and group_id filtering cannot be bypassed by target routing.
func UsageLogGroupID(ctx context.Context, fallback *int64) *int64 {
	if billingGroup, ok := CompositeBillingGroupFromContext(ctx); ok && billingGroup.IsCanvasManaged() {
		id := billingGroup.ID
		return &id
	}
	return fallback
}

func WithEffectiveCompositeGroup(ctx context.Context, group *Group) context.Context {
	if ctx == nil || !IsGroupContextValid(group) {
		return ctx
	}
	return context.WithValue(ctx, ctxkey.Group, group)
}

func EffectiveCompositeAPIKey(apiKey *APIKey, decision CompositeRouteDecision) (*APIKey, bool) {
	if apiKey == nil || decision.TargetGroup == nil || decision.TargetGroupID == nil {
		return apiKey, false
	}
	copy := *apiKey
	targetID := *decision.TargetGroupID
	targetGroup := *decision.TargetGroup
	if apiKey.Group != nil && apiKey.Group.Platform == PlatformComposite {
		// 生图/生视频是布尔串联规则：composite 分组与独立（目标）分组都必须
		// 打开，任一关闭即不放行。复制目标分组后再取与，避免就地改写共享的
		// 路由决策对象。
		targetGroup.AllowImageGeneration = targetGroup.AllowImageGeneration && apiKey.Group.AllowImageGeneration
		targetGroup.AllowVideoGeneration = targetGroup.AllowVideoGeneration && apiKey.Group.AllowVideoGeneration
	}
	copy.GroupID = &targetID
	copy.Group = &targetGroup
	if apiKey.User != nil {
		user := *apiKey.User
		user.UserGroupRPMOverride = nil
		copy.User = &user
	}
	return &copy, true
}

// customerBillingGroup returns the group whose user-facing rate/peak policy
// applies to this request. Target groups still own provider/account policy.
func customerBillingGroup(ctx context.Context, apiKey *APIKey) (*Group, *int64, bool) {
	if group, ok := CompositeBillingGroupFromContext(ctx); ok {
		id := group.ID
		return group, &id, group.DynamicRateBillingEnabled
	}
	if apiKey == nil || apiKey.Group == nil {
		return nil, nil, true
	}
	if apiKey.GroupID == nil {
		return apiKey.Group, nil, apiKey.Group.Platform != PlatformComposite || apiKey.Group.DynamicRateBillingEnabled
	}
	if apiKey.Group.Platform == PlatformComposite {
		return apiKey.Group, apiKey.GroupID, apiKey.Group.DynamicRateBillingEnabled
	}
	return apiKey.Group, apiKey.GroupID, true
}

func apiKeyWithBillingGroup(apiKey *APIKey, group *Group, groupID *int64) *APIKey {
	if apiKey == nil || group == nil || groupID == nil {
		return apiKey
	}
	copy := *apiKey
	copy.Group = group
	copy.GroupID = groupID
	return &copy
}

func ResolvedUpstreamModelFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	model, ok := ctx.Value(ctxkey.ResolvedUpstreamModel).(string)
	model = strings.TrimSpace(model)
	if !ok || model == "" {
		return "", false
	}
	return model, true
}

func RequestedPublicModelFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	model, ok := ctx.Value(ctxkey.RequestedPublicModel).(string)
	model = strings.TrimSpace(model)
	if !ok || model == "" {
		return "", false
	}
	return model, true
}

func CompositeRouteSourceFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	source, ok := ctx.Value(ctxkey.CompositeRouteSource).(string)
	source = strings.TrimSpace(source)
	if !ok || source == "" {
		return "", false
	}
	return source, true
}

// DetectModelPlatform maps common public model IDs to the concrete provider
// platform used by sub2api. It intentionally returns false for ambiguous model
// names so composite groups fail closed instead of guessing.
func DetectModelPlatform(model string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return "", false
	}

	normalized = strings.TrimPrefix(normalized, "models/")
	if slash := strings.IndexByte(normalized, '/'); slash > 0 {
		provider := strings.TrimSpace(normalized[:slash])
		rest := strings.TrimSpace(normalized[slash+1:])
		switch provider {
		case "anthropic", "claude":
			return PlatformAnthropic, true
		case "openai", "chatgpt":
			return PlatformOpenAI, true
		case "google", "google-ai-studio", "gemini":
			return PlatformGemini, true
		case "xai", "x-ai", "grok":
			return PlatformGrok, true
		case "kimi", "moonshot":
			return PlatformKimi, true
		case "zhipu", "glm", "bigmodel":
			return PlatformZhipu, true
		case "deepseek":
			return PlatformDeepseek, true
		case "minimax":
			return PlatformMiniMax, true
		case "typesafe", "jev":
			return PlatformTypeSafe, true
		}
		if rest != "" {
			normalized = strings.TrimPrefix(rest, "models/")
		}
	}

	switch {
	case strings.HasPrefix(normalized, "anthropic.claude-"),
		strings.HasPrefix(normalized, "claude-"):
		return PlatformAnthropic, true
	case strings.HasPrefix(normalized, "gpt-"),
		strings.HasPrefix(normalized, "chatgpt-"),
		strings.HasPrefix(normalized, "codex-"),
		strings.HasPrefix(normalized, "text-embedding-"),
		strings.HasPrefix(normalized, "text-moderation-"),
		strings.HasPrefix(normalized, "omni-moderation-"),
		strings.HasPrefix(normalized, "dall-e-"),
		strings.HasPrefix(normalized, "gpt-image-"),
		strings.HasPrefix(normalized, "tts-"),
		strings.HasPrefix(normalized, "whisper-"),
		hasOpenAISeriesPrefix(normalized):
		return PlatformOpenAI, true
	case strings.HasPrefix(normalized, "gemini-"),
		strings.HasPrefix(normalized, "learnlm-"):
		return PlatformGemini, true
	case normalized == "grok" || strings.HasPrefix(normalized, "grok-"):
		return PlatformGrok, true
	case normalized == "k3",
		normalized == "k3-256k",
		strings.HasPrefix(normalized, "kimi-"),
		strings.HasPrefix(normalized, "moonshot-"):
		return PlatformKimi, true
	case strings.HasPrefix(normalized, "glm-"):
		return PlatformZhipu, true
	case strings.HasPrefix(normalized, "deepseek-"):
		return PlatformDeepseek, true
	case strings.HasPrefix(normalized, "minimax-"),
		strings.HasPrefix(normalized, "abab5"),
		strings.HasPrefix(normalized, "abab6"),
		strings.HasPrefix(normalized, "abab7"):
		return PlatformMiniMax, true
	case normalized == "jev-latest" || strings.HasPrefix(normalized, "jev-"):
		return PlatformTypeSafe, true
	default:
		return "", false
	}
}

func hasOpenAISeriesPrefix(model string) bool {
	for _, prefix := range []string{"o1", "o3", "o4", "o5"} {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

func (s *GatewayService) resolveCompositeRouteDecision(ctx context.Context, group *Group, requestedModel, endpoint string) (CompositeRouteDecision, bool, error) {
	if group == nil || group.Platform != PlatformComposite {
		return CompositeRouteDecision{}, false, nil
	}
	if platform, ok := ResolvedTargetPlatformFromContext(ctx); ok {
		upstreamModel := requestedModel
		if resolvedModel, modelOK := ResolvedUpstreamModelFromContext(ctx); modelOK {
			upstreamModel = resolvedModel
		}
		source := CompositeRouteSourceDetector
		if resolvedSource, sourceOK := CompositeRouteSourceFromContext(ctx); sourceOK {
			source = resolvedSource
		}
		return CompositeRouteDecision{
			Matched:        true,
			Source:         source,
			GroupID:        group.ID,
			PublicModel:    requestedModel,
			TargetPlatform: platform,
			UpstreamModel:  upstreamModel,
			Endpoint:       normalizeCompositeRouteEndpoint(endpoint),
		}, true, nil
	}
	decision, err := s.compositeResolver.Resolve(ctx, group.ID, requestedModel, endpoint)
	if err != nil {
		return decision, false, err
	}
	return decision, decision.Matched, nil
}

func isConcreteRequestPlatform(platform string) bool {
	return domain.IsConcretePlatform(platform)
}
