package service

import (
	"context"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

type CanvasVideoService struct {
	store  CanvasVideoRepository
	policy *CanvasVideoPolicyService
}

func NewCanvasVideoService(store CanvasVideoRepository, policy *CanvasVideoPolicyService) *CanvasVideoService {
	return &CanvasVideoService{store: store, policy: policy}
}
func (s *CanvasVideoService) List(ctx context.Context, scope CanvasVideoScope) ([]CanvasVideoStrategy, error) {
	return s.policy.List(ctx, scope.SalesGroupID)
}
func (s *CanvasVideoService) Estimate(ctx context.Context, scope CanvasVideoScope, body []byte) (*CanvasVideoQuote, error) {
	r, err := parseCanvasVideoRequest(body, false)
	if err != nil {
		return nil, err
	}
	p, err := s.policy.Quote(ctx, scope.UserID, scope.SalesGroupID, r.model, r.payload, r.fallback)
	if err != nil {
		return nil, err
	}
	if p == nil || p.SalesGroupID != scope.SalesGroupID || p.SalesChannelID != scope.ChannelID || len(p.Candidates) == 0 {
		return nil, ErrCanvasVideoNotFound
	}
	q := &CanvasVideoQuote{ID: "cq_" + uuid.NewString(), Scope: scope, Model: r.model, Family: p.Strategy.Family, Strategy: string(p.Strategy.Mode), Fingerprint: r.hash, Price: p.PriceUSD, Candidates: p.Candidates, Policy: p.Policy, SourceGroupID: p.SourceGroupID, SourceChannelID: p.SourceChannelID, ExpiresAt: time.Now().UTC().Add(5 * time.Minute)}
	if err = s.store.SaveQuote(ctx, q); err != nil {
		return nil, err
	}
	return q, nil
}
func (s *CanvasVideoService) Create(ctx context.Context, scope CanvasVideoScope, body []byte, idem string) (*CanvasVideoJob, error) {
	return s.submit(ctx, scope, body, idem, s.store.CreateJob)
}

func (s *CanvasVideoService) Replay(ctx context.Context, scope CanvasVideoScope, body []byte, idem string) (*CanvasVideoJob, error) {
	return s.submit(ctx, scope, body, idem, s.store.ReplayJob)
}

func (s *CanvasVideoService) submit(ctx context.Context, scope CanvasVideoScope, body []byte, idem string, lookup func(context.Context, CanvasVideoScope, string, string, string) (*CanvasVideoJob, error)) (*CanvasVideoJob, error) {
	if idem == "" || len(idem) > 128 || strings.TrimSpace(idem) != idem || strings.IndexFunc(idem, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return nil, infraerrors.BadRequest("INVALID_IDEMPOTENCY_KEY", "A stable Idempotency-Key header is required")
	}
	r, err := parseCanvasVideoRequest(body, true)
	if err != nil {
		return nil, err
	}
	return lookup(ctx, scope, r.quoteID, idem, r.hash)
}
func (s *CanvasVideoService) Get(ctx context.Context, scope CanvasVideoScope, id string) (*CanvasVideoJob, error) {
	return s.store.GetJob(ctx, scope, id)
}

// 展示策略本身；整单价格必须从 estimate 取得。
func canvasCatalogEntries(ch *Channel, sale *Group) []SupportedModel {
	models, err := CanvasVideoConfiguredStrategies(ch)
	if err != nil || len(ch.GroupIDs) != 1 || ch.GroupIDs[0] != sale.ID {
		return nil
	}
	out := make([]SupportedModel, 0, len(models))
	for _, m := range models {
		if sale.ModelAllowlist.Allows(m.ID) {
			out = append(out, SupportedModel{Name: m.ID, Platform: PlatformOpenAI})
		}
	}
	return out
}
