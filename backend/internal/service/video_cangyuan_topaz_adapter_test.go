//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTopazAdapterCangyuanVideoCreate(t *testing.T) {
	bodies := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST /v1/videos", r.Method+" "+r.RequestURI)
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		bodies <- string(body)
		fmt.Fprint(w, `{"id":"up-1","task_id":"up-1","status":"queued","progress":0}`)
	}))
	defer server.Close()

	provider := NewAccountVideoTaskProvider(nil, nil)
	account := &Account{ID: 9, Credentials: map[string]any{
		"base_url": server.URL, "api_key": "test-key", VideoAdapterMetadataKey: VideoAdapterCangyuanReferenceURLs,
	}}
	const custom = `{"model":"topaz-video-upscale","video_url":"https://cdn.example/src.mp4?x=1&y=2","upscale_factor":"4","topaz_model":"Nyx Fast","target_fps":"60"}`
	for _, tc := range []struct{ model, body, want string }{
		{TopazVideoModel, `{"model":"topaz-video-upscale","video_url":"https://cdn.example/src.mp4"}`,
			`{"model":"topaz-video-upscale","video_url":"https://cdn.example/src.mp4","upscale_factor":"2","topaz_model":"Proteus","target_fps":"source"}`},
		{"sd17-seedance-2.5-3", `{"model":"seedance","prompt":"city","seconds":"6","video_url":"https://cdn.example/src.mp4"}`,
			`{"model":"sd17-seedance-2.5-3","prompt":"city","duration":6,"reference_videos":["https://cdn.example/src.mp4"]}`},
		{TopazVideoModel, custom, custom},
	} {
		result, err := provider.Create(t.Context(), account, []byte(tc.body), "application/json", tc.model)
		require.NoError(t, err)
		require.JSONEq(t, tc.want, <-bodies)
		require.Equal(t, "up-1", result.ProviderTaskID)
		require.Equal(t, VideoTaskStatusQueued, result.Status)
		require.Equal(t, VideoAdapterCangyuanReferenceURLs, result.Metadata[VideoAdapterMetadataKey])
	}
}

func TestTopazAdapterFetchAndDownload(t *testing.T) {
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()

	polls := make(chan string, 2)
	polls <- `{"id":"up-1","task_id":"up-1","status":"in_progress","progress":42}`
	polls <- fmt.Sprintf(`{"id":"up-1","task_id":"up-1","status":"completed","progress":100,"metadata":{"url":"%s/result.mp4?v=2&sig=a%%2Fb/"}}`, server.URL)
	close(polls)
	mux.HandleFunc("GET /v1/videos/up-1", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		fmt.Fprint(w, <-polls)
	})
	mux.HandleFunc("GET /v1/videos/up-1/content", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unsupported", http.StatusBadRequest)
	})
	mux.HandleFunc("GET /v1/videos/ordinary/content", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer test-key", r.Header.Get("Authorization"))
		fmt.Fprint(w, "ordinary")
	})
	mux.HandleFunc("GET /result.mp4", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "v=2&sig=a%2Fb/", r.URL.RawQuery)
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "bytes=2-5", r.Header.Get("Range"))
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 2-5/8")
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, "clip")
	})

	repo := newFakeVideoTaskRepository(nil)
	repo.seedTask(&VideoTask{
		UserID: 7, AccountID: 9, Model: TopazVideoModel, Status: VideoTaskStatusQueued,
		PublicTaskID: "task_local", ProviderTaskID: "up-1",
		Metadata: map[string]any{VideoAdapterMetadataKey: VideoAdapterCangyuanReferenceURLs},
	})
	lookup := &fakeVideoTaskAccountStore{accounts: map[int64]*Account{9: {
		ID: 9, Credentials: map[string]any{"base_url": server.URL, "api_key": "test-key"},
	}}}
	svc := newVideoTaskServiceForTest(repo, lookup, nil, NewAccountVideoTaskProvider(nil, nil), nil)
	query := VideoTaskFetchParams{UserID: 7, PublicTaskID: "task_local"}
	progress, err := svc.Fetch(t.Context(), query)
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"task_local","task_id":"task_local","status":"in_progress","progress":42}`, string(progress.ResponseBody))
	completed, err := svc.Fetch(t.Context(), query)
	require.NoError(t, err)
	require.Equal(t, VideoTaskStatusCompleted, completed.Task.Status)
	require.NotContains(t, string(completed.ResponseBody), "up-1")

	params := VideoTaskContentParams{UserID: 8, PublicTaskID: "task_local", Header: http.Header{"Range": {"bytes=2-5"}, "Authorization": {"Bearer client"}}}
	_, err = svc.Content(t.Context(), params)
	require.ErrorIs(t, err, ErrVideoTaskNotFound)
	params.UserID = 7
	stream, err := svc.Content(t.Context(), params)
	require.NoError(t, err)
	defer stream.Body.Close()
	require.Equal(t, http.StatusPartialContent, stream.StatusCode)
	body, err := io.ReadAll(stream.Body)
	require.NoError(t, err)
	require.Equal(t, "clip", string(body))

	repo.seedTask(&VideoTask{
		UserID: 7, AccountID: 9, Model: "seedance", Status: VideoTaskStatusCompleted,
		PublicTaskID: "task_other", ProviderTaskID: "ordinary", Metadata: completed.Task.Metadata,
	})
	ordinary, err := svc.Content(t.Context(), VideoTaskContentParams{UserID: 7, PublicTaskID: "task_other"})
	require.NoError(t, err)
	defer ordinary.Body.Close()
	body, err = io.ReadAll(ordinary.Body)
	require.NoError(t, err)
	require.Equal(t, "ordinary", string(body))
}

func TestTopazAdapterRealNameVerificationFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET /v1/videos/up-2", r.Method+" "+r.RequestURI)
		fmt.Fprint(w, `{"id":"up-2","task_id":"up-2","status":"failed","error":{"message":"请先完成实名认证"}}`)
	}))
	defer server.Close()
	account := &Account{Credentials: map[string]any{"base_url": server.URL, "api_key": "test-key"}}
	task := &VideoTask{Model: TopazVideoModel, ProviderTaskID: "up-2"}
	result, err := NewCangyuanReferenceURLsVideoAdapter(nil).Fetch(t.Context(), account, task)
	require.NoError(t, err)
	require.Equal(t, VideoTaskStatusFailed, result.Status)
	require.Equal(t, "请先完成实名认证", result.ErrorMessage)
	require.False(t, result.RetryPoll)
}

func TestTopazAdapterEmptyCompletionFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"up-1","status":"completed","metadata":{}}`)
	}))
	defer server.Close()
	account := &Account{Credentials: map[string]any{"base_url": server.URL, "api_key": "test-key"}}
	task := &VideoTask{PublicTaskID: "task_local", ProviderTaskID: "up-1", Model: TopazVideoModel}
	result, err := NewCangyuanReferenceURLsVideoAdapter(nil).Fetch(t.Context(), account, task)
	require.NoError(t, err)
	require.Equal(t, VideoTaskStatusFailed, result.Status)
	require.Contains(t, string(result.RawBody), `"status":"failed"`)
	require.NotEmpty(t, result.ErrorMessage)
}
