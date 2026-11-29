package service

import (
	"context"
	"encoding/json"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const CanvasVideoMaxCandidates = 8

var (
	ErrCanvasVideoFunding      = infraerrors.New(402, "CANVAS_VIDEO_FUNDING", "Insufficient subscription quota for this video")
	ErrCanvasVideoNotFound     = infraerrors.NotFound("CANVAS_VIDEO_NOT_FOUND", "Video resource not found")
	ErrCanvasVideoQuoteExpired = infraerrors.New(410, "CANVAS_VIDEO_QUOTE_EXPIRED", "Video quote has expired")
	ErrCanvasVideoConflict     = infraerrors.Conflict("CANVAS_VIDEO_CONFLICT", "Quote or idempotency key already used with different parameters")
	ErrCanvasVideoUnavailable  = infraerrors.Conflict("CANVAS_VIDEO_UNAVAILABLE", "Quoted video strategy is no longer available")
	ErrCanvasVideoClaimLost    = infraerrors.Conflict("CANVAS_VIDEO_CLAIM_LOST", "Video job claim is no longer current")
)

type CanvasVideoScope struct{ UserID, APIKeyID, SalesGroupID, ChannelID int64 }

// Internal frozen dispatch information; never serialize candidates to a client.
type CanvasVideoCandidate struct {
	AccountID                                                                       int64
	Platform, SourceModel, MappedModel, UpstreamModel, Adapter, EndpointFingerprint string
	Payload                                                                         json.RawMessage
	Quote                                                                           VideoTaskQuote
}

type CanvasVideoQuote struct {
	ID                                   string
	Scope                                CanvasVideoScope
	SourceGroupID, SourceChannelID       int64
	Family, Model, Strategy, Fingerprint string
	Price                                float64
	Policy                               json.RawMessage
	Candidates                           []CanvasVideoCandidate
	ExpiresAt                            time.Time
}

type CanvasVideoJob struct {
	ID, Model, Status string
	CreatedAt         time.Time
	Result            json.RawMessage
}

type CanvasVideoClaim struct {
	Scope                          CanvasVideoScope
	SourceGroupID, SourceChannelID int64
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
	Cost                         *float64
}

type CanvasVideoRepository interface {
	SaveQuote(context.Context, *CanvasVideoQuote) error
	GetQuote(ctx context.Context, scope CanvasVideoScope, quoteID string) (*CanvasVideoQuote, error)
	CreateJob(ctx context.Context, scope CanvasVideoScope, quoteID, idempotencyKey, fingerprint string) (*CanvasVideoJob, error)
	ReplayJob(ctx context.Context, scope CanvasVideoScope, quoteID, idempotencyKey, fingerprint string) (*CanvasVideoJob, error)
	GetJob(ctx context.Context, scope CanvasVideoScope, jobID string) (*CanvasVideoJob, error)
	GetWinner(ctx context.Context, scope CanvasVideoScope, jobID string) (*CanvasVideoClaim, error)
	Claim(ctx context.Context, token string, ttl time.Duration) (*CanvasVideoClaim, error)
	Advance(ctx context.Context, claim *CanvasVideoClaim, token string, outcome CanvasVideoOutcome) error
}
