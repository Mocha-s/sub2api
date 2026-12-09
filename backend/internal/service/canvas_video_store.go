package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const CanvasVideoMaxCandidates = 8

var (
	ErrCanvasVideoFunding              = infraerrors.New(402, "CANVAS_VIDEO_FUNDING", "Insufficient subscription quota for this video")
	ErrCanvasVideoNotFound             = infraerrors.NotFound("CANVAS_VIDEO_NOT_FOUND", "Video resource not found")
	ErrCanvasVideoQuoteExpired         = infraerrors.New(410, "CANVAS_VIDEO_QUOTE_EXPIRED", "Video quote has expired")
	ErrCanvasVideoConflict             = infraerrors.Conflict("CANVAS_VIDEO_CONFLICT", "Quote or idempotency key already used with different parameters")
	ErrCanvasVideoUnavailable          = infraerrors.Conflict("CANVAS_VIDEO_UNAVAILABLE", "Quoted video strategy is no longer available")
	ErrCanvasVideoCandidateUnavailable = infraerrors.Conflict("CANVAS_VIDEO_CANDIDATE_UNAVAILABLE", "Frozen video candidate is no longer available")
	ErrCanvasVideoClaimLost            = infraerrors.Conflict("CANVAS_VIDEO_CLAIM_LOST", "Video job claim is no longer current")
)

type CanvasVideoScope struct {
	UserID, APIKeyID, SalesGroupID, ChannelID int64
	TeamID                                    *int64
	TeamKeyHash                               string `json:"-"`
}

func (s CanvasVideoScope) samePayerScope(other CanvasVideoScope) bool {
	return s.UserID == other.UserID && s.APIKeyID == other.APIKeyID && s.SalesGroupID == other.SalesGroupID && s.ChannelID == other.ChannelID && valueOrZero(s.TeamID) == valueOrZero(other.TeamID)
}

// Internal frozen dispatch information; never serialize candidates to a client.
type CanvasVideoCandidate struct {
	AccountID                                                                       int64
	Platform, SourceModel, MappedModel, UpstreamModel, Adapter, EndpointFingerprint string
	Payload                                                                         json.RawMessage
	Quote                                                                           VideoTaskQuote
	Sale                                                                            *CanvasVideoSale `json:",omitempty"`
}

// CanvasVideoSale is the frozen user-facing price input, separate from source cost.
type CanvasVideoSale struct {
	BillingMode    BillingMode `json:"billing_mode"`
	Resolution     string      `json:"resolution"`
	Seconds        int         `json:"seconds"`
	ReferenceVideo bool        `json:"reference_video"`
	UnitPriceUSD   *float64    `json:"unit_price_usd"`
}

func CanvasVideoCapabilityFingerprint(c CanvasVideoCandidate) string {
	sum := sha256.Sum256([]byte(c.SourceModel + "\x00" + c.MappedModel + "\x00" + c.UpstreamModel + "\x00" + c.Adapter + "\x00" + c.EndpointFingerprint))
	return hex.EncodeToString(sum[:])
}

func (s CanvasVideoSale) OrderPrice() (float64, error) {
	if s.UnitPriceUSD == nil || s.Seconds < 1 || s.Seconds > videoTaskMaxSeconds || !finiteNonNegativePrice(*s.UnitPriceUSD) {
		return 0, ErrCanvasVideoUnavailable
	}
	if NormalizeVideoResolutionTier(s.Resolution) == "" {
		return 0, ErrCanvasVideoUnavailable
	}
	amount := *s.UnitPriceUSD
	if s.BillingMode == BillingModeVideo {
		amount *= float64(s.Seconds)
	} else if s.BillingMode != BillingModePerRequest {
		return 0, ErrCanvasVideoUnavailable
	}
	return NormalizeVideoTaskSettlementAmount(amount)
}

type CanvasVideoQuote struct {
	ID                                   string
	Scope                                CanvasVideoScope
	SourceGroupID, SourceChannelID       int64
	Family, Model, Strategy, Fingerprint string
	Price                                float64
	SalesUnitPriceUSD                    float64
	SalesPriceUSD                        float64
	SalesBillingMode                     BillingMode
	SalesTierLabel                       string
	SalesReference                       bool
	Policy                               json.RawMessage
	Candidates                           []CanvasVideoCandidate
	ExpiresAt                            time.Time
}

type CanvasVideoJob struct {
	ID, Model, Status string
	Progress          int
	CreatedAt         time.Time
	Result            json.RawMessage
}

type CanvasVideoClaim struct {
	Scope                          CanvasVideoScope
	SourceGroupID, SourceChannelID int64
	Family, Model, Strategy        string
	QuoteFingerprint               string
	CapabilityFingerprint          string
	JobID                          string
	Attempt                        int
	Candidate                      CanvasVideoCandidate
	Action, ProviderID             string
	Metadata                       map[string]any
	Deadline                       time.Time
}

type CanvasVideoOutcome struct {
	State, ProviderID, ErrorCode string
	Result                       json.RawMessage
	Metadata                     map[string]any
	NextPoll                     time.Time
	Progress                     *int
	Cost                         *float64
}

type CanvasVideoRepository interface {
	SaveQuote(context.Context, *CanvasVideoQuote) error
	GetQuote(ctx context.Context, scope CanvasVideoScope, quoteID string) (*CanvasVideoQuote, error)
	CreateJob(ctx context.Context, scope CanvasVideoScope, quoteID, idempotencyKey, fingerprint string) (*CanvasVideoJob, error)
	ReplayJob(ctx context.Context, scope CanvasVideoScope, quoteID, idempotencyKey, fingerprint string) (*CanvasVideoJob, error)
	GetJob(ctx context.Context, scope CanvasVideoScope, jobID string) (*CanvasVideoJob, error)
	TaskLogScope(ctx context.Context, submitterID int64, taskID string) (CanvasVideoScope, error)
	GetWinner(ctx context.Context, scope CanvasVideoScope, jobID string) (*CanvasVideoClaim, error)
	Claim(ctx context.Context, token string, ttl time.Duration) (*CanvasVideoClaim, error)
	Advance(ctx context.Context, claim *CanvasVideoClaim, token string, outcome CanvasVideoOutcome) error
}
