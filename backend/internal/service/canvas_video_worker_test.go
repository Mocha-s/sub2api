//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type canvasWorkerRepo struct {
	CanvasVideoRepository
	claim *CanvasVideoClaim
	token string
	out   CanvasVideoOutcome
}

func (r *canvasWorkerRepo) Claim(_ context.Context, token string, _ time.Duration) (*CanvasVideoClaim, error) {
	r.token = token
	return r.claim, nil
}

func (r *canvasWorkerRepo) Advance(_ context.Context, claim *CanvasVideoClaim, token string, out CanvasVideoOutcome) error {
	if token == "" || token != r.token || claim != r.claim {
		return fmt.Errorf("unexpected lease")
	}
	r.out = out
	return nil
}

func canvasWorkerFixture() (*CanvasVideoWorker, *canvasWorkerRepo, *Account) {
	account := &Account{ID: 91, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, GroupIDs: []int64{17}, Credentials: map[string]any{VideoAdapterMetadataKey: VideoAdapterOpenAIVideosDuration, "api_key": "unit-test-token"}, Type: AccountTypeAPIKey}
	claim := &CanvasVideoClaim{JobID: "job_public", Action: "submit", Attempt: 2, SourceGroupID: 17, SourceChannelID: 6, Deadline: time.Now().Add(time.Hour), Candidate: CanvasVideoCandidate{AccountID: 91, Platform: account.Platform, SourceModel: "logical", MappedModel: "physical", UpstreamModel: "physical", Adapter: VideoAdapterOpenAIVideosDuration, Payload: json.RawMessage(`{"model":"logical","prompt":"ocean","duration":5}`)}}
	claim.Family, claim.Model, claim.Strategy, claim.QuoteFingerprint = "seedance-2.0", "seedance-2.0-reliable", "reliable", "frozen-fingerprint"
	claim.CapabilityFingerprint = CanvasVideoCapabilityFingerprint(claim.Candidate)
	repo := &canvasWorkerRepo{claim: claim}
	w := &CanvasVideoWorker{repo: repo, accounts: &fakeVideoTaskAccountStore{accounts: map[int64]*Account{91: account}}, provider: NewAccountVideoTaskProvider(nil, nil)}
	return w, repo, account
}

func TestCanvasVideoContentRejectsPrivateOrInsecureResultURL(t *testing.T) {
	ctx := context.WithValue(t.Context(), canvasVideoDownloadKey{}, true)
	for _, target := range []string{"http://cdn.example.invalid/file", "https://user@cdn.example.invalid/file", "https://127.0.0.1/file"} {
		_, err := fetchVideoResultURLWithDo(ctx, target, nil, func(*http.Request) (*http.Response, error) {
			t.Fatal("签名链接不应交给账号 HTTP 客户端")
			return nil, nil
		})
		require.Error(t, err)
	}
}

func TestCanvasVideoWorkerNeverRepostsWhenTaskIDKnown(t *testing.T) {
	w, repo, _ := canvasWorkerFixture()
	repo.claim.Action, repo.claim.ProviderID = "poll", "provider-known"
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/v1/videos/provider-known" {
			t.Errorf("unexpected %s %s", req.Method, req.URL.Path)
		}
		http.Error(rw, "upstream busy", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	account := w.accounts.(*fakeVideoTaskAccountStore).accounts[91]
	account.Credentials["base_url"] = server.URL
	repo.claim.Candidate.EndpointFingerprint = canvasEndpointFingerprint(account, repo.claim.Candidate.Adapter)
	repo.claim.CapabilityFingerprint = CanvasVideoCapabilityFingerprint(repo.claim.Candidate)
	require.NoError(t, w.RunOnce(context.Background()))
	require.Equal(t, "retry_poll", repo.out.State)
	require.Equal(t, "provider-known", repo.out.ProviderID)
	require.False(t, repo.out.NextPoll.IsZero())
}

func TestCanvasVideoWorkerSubmitsFrozenCandidateUnderLease(t *testing.T) {
	w, repo, account := canvasWorkerFixture()
	var requestID, idempotencyKey, model string
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		requestID = req.Header.Get("X-Request-ID")
		idempotencyKey = req.Header.Get("Idempotency-Key")
		var body struct{ Model string }
		_ = json.NewDecoder(req.Body).Decode(&body)
		model = body.Model
		_, _ = rw.Write([]byte(`{"id":"up-71","status":"queued"}`))
	}))
	defer server.Close()
	account.Credentials["base_url"] = server.URL
	repo.claim.Candidate.EndpointFingerprint = canvasEndpointFingerprint(account, repo.claim.Candidate.Adapter)
	repo.claim.CapabilityFingerprint = CanvasVideoCapabilityFingerprint(repo.claim.Candidate)
	require.NoError(t, w.RunOnce(context.Background()))
	require.Equal(t, "job_public:2", requestID)
	require.Equal(t, requestID, idempotencyKey)
	require.Equal(t, "physical", model)
	require.NotEmpty(t, repo.token)
	require.Equal(t, "accepted", repo.out.State)
	require.Equal(t, "up-71", repo.out.ProviderID)
	require.False(t, repo.out.NextPoll.IsZero())
	require.Nil(t, repo.out.Cost)
}
