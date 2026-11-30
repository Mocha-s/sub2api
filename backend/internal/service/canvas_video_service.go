package service

import (
	"context"
	"fmt"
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
	q := &CanvasVideoQuote{ID: "cq_" + uuid.NewString(), Scope: scope, Model: r.model, Family: p.Strategy.Family, Strategy: string(p.Strategy.Mode), Fingerprint: canvasPlanFingerprint(r.hash, p), Price: p.SalesPriceUSD, SalesUnitPriceUSD: p.SalesUnitPriceUSD, SalesPriceUSD: p.SalesPriceUSD, SalesBillingMode: p.SalesBillingMode, SalesTierLabel: p.SalesTierLabel, SalesReference: p.SalesReference, Candidates: p.Candidates, Policy: p.Policy, SourceGroupID: p.SourceGroupID, SourceChannelID: p.SourceChannelID, ExpiresAt: time.Now().UTC().Add(5 * time.Minute)}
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
	q, err := s.store.GetQuote(ctx, scope, r.quoteID)
	if err != nil {
		return nil, err
	}
	return lookup(ctx, scope, r.quoteID, idem, canvasQuoteFingerprint(r.hash, q))
}

func canvasPlanFingerprint(requestHash string, p *CanvasVideoPlan) string {
	if p == nil || len(p.Candidates) == 0 || p.Candidates[0].Sale == nil || p.Candidates[0].Sale.UnitPriceUSD == nil {
		return requestHash
	}
	sale := p.Candidates[0].Sale
	return fmt.Sprintf("%s:%s:%s:%s:%t:%d:%s:%g:%g", requestHash, p.Strategy.Family, p.Strategy.Mode, sale.BillingMode, sale.ReferenceVideo, sale.Seconds, sale.Resolution, *sale.UnitPriceUSD, p.SalesPriceUSD)
}

func canvasQuoteFingerprint(requestHash string, q *CanvasVideoQuote) string {
	if q == nil || len(q.Candidates) == 0 || q.Candidates[0].Sale == nil {
		return requestHash
	}
	sale := q.Candidates[0].Sale
	return fmt.Sprintf("%s:%s:%s:%s:%t:%d:%s:%g:%g", requestHash, q.Family, q.Strategy, sale.BillingMode, sale.ReferenceVideo, sale.Seconds, sale.Resolution, *sale.UnitPriceUSD, q.Price)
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
