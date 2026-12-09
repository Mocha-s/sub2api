package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

type canvasVideoAttemptKey struct{}
type canvasVideoDownloadKey struct{}

// 上游返回的签名 URL 使用公网直连，实际拨号时校验 IP，同时保留 Range 和 HEAD。
var canvasResultClient = func() *http.Client {
	client := newSSRFSafeHTTPClient(5 * time.Minute)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}()

func doVideoHTTPRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	if HTTPUpstreamRedirectsDisabled(req.Context()) {
		clone := *client
		clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return clone.Do(req)
	}
	return client.Do(req)
}

// 部分供应商只透传幂等头，禁止 HTTP transport 自行重发 POST。
func protectCanvasVideoPost(req *http.Request) {
	if req.Method == http.MethodPost && req.Context().Value(canvasVideoAttemptKey{}) == true {
		req.GetBody = nil
		req.Header.Set("Idempotency-Key", videoTaskRequestIDFromContext(req.Context()))
	}
}

type CanvasVideoWorker struct {
	repo     CanvasVideoRepository
	accounts videoTaskAccountLookup
	provider VideoTaskProvider
	cancel   context.CancelFunc
	done     chan struct{}
}

func ProvideCanvasVideoWorker(repo CanvasVideoRepository, accounts AccountRepository, videos *VideoTaskService) *CanvasVideoWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &CanvasVideoWorker{repo: repo, accounts: accounts, provider: videos.provider, cancel: cancel, done: make(chan struct{})}
	go w.run(ctx)
	return w
}
func (w *CanvasVideoWorker) run(ctx context.Context) {
	defer close(w.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.RunOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("canvas video worker could not advance queue", "error_type", fmt.Sprintf("%T", err))
			}
		}
	}
}
func (w *CanvasVideoWorker) Stop() {
	if w != nil && w.cancel != nil {
		w.cancel()
		<-w.done
	}
}
func (w *CanvasVideoWorker) RunOnce(ctx context.Context) error {
	token, err := generateVideoTaskPollLeaseToken()
	if err != nil {
		return err
	}
	started := time.Now()
	claimCtx, cancel := context.WithTimeout(ctx, videoTaskPollClaimTimeout)
	c, err := w.repo.Claim(claimCtx, token, videoTaskPollLockTTL)
	cancel()
	if err != nil || c == nil {
		return err
	}
	deadline := started.Add(videoTaskPollFetchTimeout)
	if c.Deadline.Before(deadline) {
		deadline = c.Deadline
	}
	workCtx, stop := context.WithDeadline(ctx, deadline)
	defer stop()
	out := w.execute(workCtx, c)
	persist, done := context.WithTimeout(context.WithoutCancel(ctx), videoTaskPersistenceTimeout)
	defer done()
	return w.repo.Advance(persist, c, token, out)
}
func canvasEndpointFingerprint(a *Account, adapter string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(openAIVideoBaseURL(a), "/") + "\x00" + adapter))
	return hex.EncodeToString(sum[:])
}
func canvasFrozenTask(c *CanvasVideoClaim) *VideoTask {
	m := make(map[string]any, len(c.Metadata)+1)
	for k, v := range c.Metadata {
		m[k] = v
	}
	m[VideoAdapterMetadataKey] = c.Candidate.Adapter
	return &VideoTask{PublicTaskID: c.JobID, ProviderTaskID: c.ProviderID, AccountID: c.Candidate.AccountID, Model: c.Candidate.UpstreamModel, Metadata: m}
}

// validateFrozenCanvasCandidate verifies only immutable facts retained in the claim.
func validateFrozenCanvasCandidate(_ context.Context, claim CanvasVideoClaim, _ *Account) error {
	candidate := claim.Candidate
	payload := candidate.Payload
	if len(payload) == 0 || !json.Valid(payload) || candidate.UpstreamModel == "" || claim.Family == "" || claim.Model == "" || claim.Strategy == "" || claim.QuoteFingerprint == "" || claim.CapabilityFingerprint == "" || claim.CapabilityFingerprint != CanvasVideoCapabilityFingerprint(candidate) {
		return ErrCanvasVideoCandidateUnavailable
	}
	request := map[string]any{}
	decoder := json.NewDecoder(strings.NewReader(string(payload)))
	decoder.UseNumber()
	if err := decoder.Decode(&request); err != nil || request == nil {
		return ErrCanvasVideoCandidateUnavailable
	}
	modelResolution, modelSeconds, compatible := canvasVideoModelDimensions(candidate)
	if !compatible {
		return ErrCanvasVideoCandidateUnavailable
	}
	requestResolution := resolveVideoTaskResolution(request, candidate.SourceModel)
	if modelResolution != "" && modelResolution != requestResolution {
		return ErrCanvasVideoCandidateUnavailable
	}
	if effective := candidate.Quote.Effective.Resolution; effective != "" && NormalizeVideoResolutionTier(effective) != requestResolution {
		return ErrCanvasVideoCandidateUnavailable
	}
	requestSeconds := resolveOptionalVideoTaskSeconds(request)
	if modelSeconds != 0 && requestSeconds != modelSeconds {
		return ErrCanvasVideoCandidateUnavailable
	}
	if effective := candidate.Quote.Effective.Seconds; effective > 0 && requestSeconds != effective {
		return ErrCanvasVideoCandidateUnavailable
	}
	if gjson.GetBytes(payload, "seed").Exists() && candidate.Adapter != VideoAdapterMegaAi {
		return ErrCanvasVideoCandidateUnavailable
	}
	return nil
}

func (w *CanvasVideoWorker) frozenAccount(ctx context.Context, c *CanvasVideoClaim, submit bool) (*Account, error) {
	a, err := w.accounts.GetByID(ctx, c.Candidate.AccountID)
	if err != nil {
		return nil, err
	}
	if a == nil || a.ID != c.Candidate.AccountID || a.Platform != c.Candidate.Platform || c.Candidate.EndpointFingerprint == "" || canvasEndpointFingerprint(a, c.Candidate.Adapter) != c.Candidate.EndpointFingerprint {
		return nil, ErrCanvasVideoUnavailable
	}
	if submit {
		adapter, e := resolveVideoAdapterName(a, nil)
		if e != nil || adapter != c.Candidate.Adapter || !containsInt64(a.GroupIDs, c.SourceGroupID) || !a.IsSchedulable() || !a.IsModelSupported(c.Candidate.MappedModel) || a.GetMappedModel(c.Candidate.MappedModel) != c.Candidate.UpstreamModel {
			return nil, ErrCanvasVideoUnavailable
		}
	}
	return a, nil
}
func (w *CanvasVideoWorker) execute(ctx context.Context, c *CanvasVideoClaim) CanvasVideoOutcome {
	next := time.Now().Add(nextVideoPollDelay(0))
	retry := CanvasVideoOutcome{State: "retry_poll", ProviderID: c.ProviderID, NextPoll: next}
	unknown := CanvasVideoOutcome{State: "uncertain", ErrorCode: "acceptance_unknown"}
	submit := c.Action == "submit" && c.ProviderID == ""
	if !submit && (c.Action != "poll" || c.ProviderID == "") {
		return unknown
	}
	a, err := w.frozenAccount(ctx, c, submit)
	if err != nil {
		if submit {
			return CanvasVideoOutcome{State: "failed", ErrorCode: "account_unavailable"}
		}
		return retry
	}
	if submit {
		if err := validateFrozenCanvasCandidate(ctx, *c, a); err != nil {
			return CanvasVideoOutcome{State: "failed", ErrorCode: "candidate_unavailable"}
		}
	}
	ctx = withVideoTaskEndpoint(WithHTTPUpstreamRedirectsDisabled(ctx), VideoTaskEndpointVideoGenerations)
	if !submit {
		r, e := w.provider.Fetch(ctx, a, canvasFrozenTask(c))
		if e != nil || r == nil || (r.ProviderTaskID != "" && r.ProviderTaskID != c.ProviderID) {
			return retry
		}
		return canvasProviderOutcome(c.ProviderID, r.Status, r.RawBody, r.Metadata, next)
	}
	if v, ok := w.provider.(VideoTaskCreateValidator); ok {
		if err := v.ValidateCreate(ctx, a, c.Candidate.Payload, "application/json", c.Candidate.UpstreamModel); err != nil {
			return CanvasVideoOutcome{State: "final_failed", ErrorCode: "invalid_request"}
		}
	}
	if ctx.Err() != nil {
		return CanvasVideoOutcome{State: "final_failed", ErrorCode: "dispatch_interrupted"}
	}
	ctx = withVideoTaskRequestID(context.WithValue(ctx, canvasVideoAttemptKey{}, true), fmt.Sprintf("%s:%d", c.JobID, c.Attempt))
	r, e := w.provider.Create(ctx, a, c.Candidate.Payload, "application/json", c.Candidate.UpstreamModel)
	if e != nil {
		var upstream *OpenAIVideoUpstreamError
		if errors.As(e, &upstream) {
			switch upstream.StatusCode {
			case 429:
				return CanvasVideoOutcome{State: "failed", ErrorCode: "upstream_rate_limit"}
			case 400, 401, 402, 403, 404, 413, 415, 422:
				return CanvasVideoOutcome{State: "final_failed", ErrorCode: "upstream_rejected"}
			}
		}
		return unknown
	}
	if r == nil || strings.TrimSpace(r.ProviderTaskID) == "" {
		return unknown
	}
	return canvasProviderOutcome(r.ProviderTaskID, r.Status, r.RawBody, r.Metadata, next)
}
func canvasProviderOutcome(id string, status VideoTaskStatus, raw []byte, meta map[string]any, next time.Time) CanvasVideoOutcome {
	out := CanvasVideoOutcome{State: "accepted", ProviderID: id, NextPoll: next, Metadata: meta}
	if progress, ok := openAIVideoNumber(meta["progress"]); ok && !math.IsNaN(progress) && !math.IsInf(progress, 0) {
		percent := int(math.Max(0, math.Min(100, progress)))
		out.Progress = &percent
	}
	switch status {
	case VideoTaskStatusCompleted:
		out.State = "succeeded"
	case VideoTaskStatusCancelled, VideoTaskStatusExpired:
		out.State = "final_failed"
		out.ErrorCode = "upstream_terminal"
	case VideoTaskStatusFailed:
		out.State = "final_failed"
		out.ErrorCode = "upstream_failed"
		switch gjson.GetBytes(raw, "error.code").String() {
		case "capacity_exhausted", "insufficient_capacity", "service_overloaded":
			out.State = "failed"
			out.ErrorCode = "upstream_capacity"
		}
	}
	actual := gjson.GetBytes(raw, "usage.actual_cost_usd")
	if actual.Type == gjson.Number {
		v, e := NormalizeVideoTaskSettlementAmount(actual.Float())
		if e == nil {
			out.Cost = &v
		}
	}
	return out
}

func (w *CanvasVideoWorker) TaskLogContent(ctx context.Context, submitterID int64, taskID string, headers http.Header, method string) (*VideoContentStream, error) {
	scope, err := w.repo.TaskLogScope(ctx, submitterID, taskID)
	if err != nil {
		return nil, err
	}
	return w.Content(ctx, scope, taskID, headers, method)
}

func (w *CanvasVideoWorker) Content(ctx context.Context, s CanvasVideoScope, id string, headers http.Header, method string) (*VideoContentStream, error) {
	c, err := w.repo.GetWinner(ctx, s, id)
	if err != nil {
		return nil, err
	}
	if c == nil || !c.Scope.samePayerScope(s) || c.JobID != id || c.ProviderID == "" {
		return nil, ErrCanvasVideoNotFound
	}
	a, err := w.frozenAccount(ctx, c, false)
	if err != nil {
		return nil, ErrCanvasVideoUnavailable
	}
	ctx = withVideoTaskContentMethod(WithHTTPUpstreamRedirectsDisabled(ctx), method)
	return w.provider.Content(context.WithValue(ctx, canvasVideoDownloadKey{}, true), a, canvasFrozenTask(c), headers)
}
