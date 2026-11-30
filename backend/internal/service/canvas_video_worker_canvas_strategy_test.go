//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCanvasVideoWorkerSkipsFrozenExplicitResolutionMismatch(t *testing.T) {
	w, repo, account := canvasWorkerFixture()
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		called = true
		t.Fatalf("mismatched frozen candidate must not be submitted")
	}))
	defer server.Close()
	account.Credentials["base_url"] = server.URL
	repo.claim.Candidate.SourceModel = "logical-1080p"
	repo.claim.Candidate.Payload = json.RawMessage(`{"model":"logical-1080p","prompt":"ocean","duration":5,"resolution":"720p"}`)
	repo.claim.Candidate.Quote.Effective = VideoTaskEffectiveParams{Seconds: 5, Resolution: "720p", VideoCount: 1}
	repo.claim.Candidate.EndpointFingerprint = canvasEndpointFingerprint(account, repo.claim.Candidate.Adapter)
	repo.claim.CapabilityFingerprint = CanvasVideoCapabilityFingerprint(repo.claim.Candidate)

	require.NoError(t, w.RunOnce(context.Background()))
	require.Equal(t, "failed", repo.out.State)
	require.Equal(t, "candidate_unavailable", repo.out.ErrorCode)
	require.False(t, called)
}

func TestCanvasVideoWorkerKeepsFrozenResolutionForGenericCandidate(t *testing.T) {
	w, repo, account := canvasWorkerFixture()
	var gotResolution string
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		gotResolution, _ = body["resolution"].(string)
		t.Logf("upstream body: %#v", body)
		_, _ = rw.Write([]byte(`{"id":"generic-1","status":"queued"}`))
	}))
	defer server.Close()
	account.Credentials["base_url"] = server.URL
	repo.claim.Candidate.UpstreamModel = "logical"
	repo.claim.Candidate.MappedModel = "logical"
	repo.claim.Candidate.Payload = json.RawMessage(`{"model":"logical","prompt":"ocean","duration":5,"resolution":"720p"}`)
	repo.claim.Candidate.Quote.Effective = VideoTaskEffectiveParams{Seconds: 5, Resolution: "720p", VideoCount: 1}
	repo.claim.Candidate.EndpointFingerprint = canvasEndpointFingerprint(account, repo.claim.Candidate.Adapter)
	repo.claim.CapabilityFingerprint = CanvasVideoCapabilityFingerprint(repo.claim.Candidate)

	require.NoError(t, w.RunOnce(context.Background()))
	require.Equal(t, "720p", gotResolution)
	require.Equal(t, "accepted", repo.out.State)
}
