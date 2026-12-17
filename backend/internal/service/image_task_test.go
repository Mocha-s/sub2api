package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type imageTaskMemoryStore struct {
	task    *ImageTaskRecord
	ttl     time.Duration
	saveErr error
	getErr  error
}

func (s *imageTaskMemoryStore) Save(_ context.Context, task *ImageTaskRecord, ttl time.Duration) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	copy := *task
	s.task = &copy
	s.ttl = ttl
	return nil
}

func (s *imageTaskMemoryStore) Get(_ context.Context, _ string) (*ImageTaskRecord, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.task == nil {
		return nil, ErrImageTaskNotFound
	}
	copy := *s.task
	return &copy, nil
}

func TestImageTaskServiceLifecycleAndOwnership(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, 10*time.Minute)
	owner := ImageTaskOwner{UserID: 7, APIKeyID: 9}

	created, err := svc.Create(context.Background(), owner)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusProcessing, created.Status)
	require.Equal(t, created.ID, created.TaskID)
	require.Equal(t, "image.generation.task", created.Object)
	require.Equal(t, time.Hour, store.ttl)
	require.Equal(t, owner.UserID, store.task.UserID)
	require.Equal(t, owner.APIKeyID, store.task.APIKeyID)

	_, err = svc.Get(context.Background(), ImageTaskOwner{UserID: 7, APIKeyID: 10}, created.ID)
	require.ErrorIs(t, err, ErrImageTaskNotFound)

	result := json.RawMessage(`{"created":123,"data":[{"url":"https://example.test/image.png"}]}`)
	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, result))

	completed, err := svc.Get(context.Background(), owner, created.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusCompleted, completed.Status)
	require.Equal(t, http.StatusOK, completed.HTTPStatus)
	require.Equal(t, "https://example.test/image.png", completed.ImageURL)
	require.JSONEq(t, string(result), string(completed.Result))
	require.NotNil(t, completed.CompletedAt)
}

func TestTeamImageTaskRetainsWalletScope(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	teamID := int64(13)
	owner := ImageTaskOwner{UserID: 7, APIKeyID: 9, TeamID: &teamID}
	created, err := svc.Create(context.Background(), owner)
	require.NoError(t, err)
	_, err = svc.Get(context.Background(), owner, created.ID)
	require.NoError(t, err)
	owner.TeamID = nil
	_, err = svc.Get(context.Background(), owner, created.ID)
	require.ErrorIs(t, err, ErrImageTaskNotFound)
}

func TestImageTaskServicePersistsAndRestoresPricingAt(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	frozen := time.Date(2026, 10, 21, 5, 30, 0, 0, time.UTC)
	created, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 7, APIKeyID: 9, PricingAt: frozen})
	require.NoError(t, err)
	require.Equal(t, frozen, store.task.PricingAt)
	require.Equal(t, frozen, OpenAIPricingAtFromContext(svc.WithPricingContext(context.Background(), created.ID)))
}

func TestAsyncNativeImageStoresOriginalBytesAndPollableURL(t *testing.T) {
	storage := &fakeImageStorage{}
	svc := NewImageTaskServiceWithUploader(&imageTaskMemoryStore{}, NewImageResultUploader(storage, "images/", 4, nil), time.Hour, time.Minute)
	owner := ImageTaskOwner{UserID: 7, APIKeyID: 9}
	task, err := svc.Create(t.Context(), owner)
	require.NoError(t, err)
	payload := json.RawMessage(`{"model":"gemini-image","size":"1x1","data":[{"url":"data:image/png;base64,iVBORw0KGgo="}]}`)
	capture := &ImageTaskLogCapture{nativeResults: []ImageTaskLogResult{{Data: []byte("\x89PNG\r\n\x1a\n"), ContentType: "image/png"}}}
	require.NoError(t, svc.CompleteWithCapture(t.Context(), task.ID, http.StatusOK, payload, capture))
	got, err := svc.Get(t.Context(), owner, task.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusCompleted, got.Status)
	require.Equal(t, "https://cdn.test/images/"+task.ID+"-0.png", got.ImageURL)
	require.Contains(t, string(got.Result), `"size":"1x1"`)
	require.NotContains(t, string(got.Result), "base64")
	require.Len(t, storage.saved, 1)
	require.Equal(t, capture.nativeResults[0].Data, storage.saved[0].data)
}

func TestImageTaskServiceInvalidResultBecomesFailed(t *testing.T) {
	store := &imageTaskMemoryStore{}
	svc := NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	created, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.NoError(t, err)

	require.NoError(t, svc.Complete(context.Background(), created.ID, http.StatusOK, json.RawMessage(`not-json`)))
	got, err := svc.Get(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2}, created.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusFailed, got.Status)
	require.Equal(t, http.StatusBadGateway, got.HTTPStatus)
	require.Contains(t, string(got.Error), "non-JSON")
}

func TestImageTaskServiceOffloadFailureIsReportedAsFailure(t *testing.T) {
	store := &imageTaskMemoryStore{}
	uploader := NewImageResultUploader(&fakeImageStorage{err: errors.New("object storage unavailable")}, "images/", 1<<20, nil)
	svc := NewImageTaskServiceWithUploader(store, uploader, time.Hour, time.Minute)
	task, err := svc.Create(t.Context(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.NoError(t, err)
	result := json.RawMessage(`{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(pngBytes) + `"}]}`)

	err = svc.CompleteWithCapture(t.Context(), task.ID, http.StatusOK, result, nil)
	require.ErrorIs(t, err, ErrImageTaskOffloadFailed)
	got, err := svc.Get(t.Context(), ImageTaskOwner{UserID: 1, APIKeyID: 2}, task.ID)
	require.NoError(t, err)
	require.Equal(t, ImageTaskStatusFailed, got.Status)
	require.Contains(t, string(got.Error), "failed to store generated image")
}

func TestImageTaskServiceMapsStoreFailures(t *testing.T) {
	store := &imageTaskMemoryStore{saveErr: errors.New("redis down")}
	svc := NewImageTaskService(store)

	_, err := svc.Create(context.Background(), ImageTaskOwner{UserID: 1, APIKeyID: 2})
	require.ErrorIs(t, err, ErrImageTaskUnavailable)
}
