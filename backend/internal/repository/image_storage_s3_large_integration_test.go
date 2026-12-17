//go:build unit

package repository

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type largeImageTaskMemoryStore struct {
	mu    sync.Mutex
	tasks map[string]*service.ImageTaskRecord
}

func (s *largeImageTaskMemoryStore) Save(_ context.Context, task *service.ImageTaskRecord, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *task
	copy.Result = bytes.Clone(task.Result)
	copy.Error = bytes.Clone(task.Error)
	s.tasks[task.ID] = &copy
	return nil
}

func (s *largeImageTaskMemoryStore) Get(_ context.Context, id string) (*service.ImageTaskRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task := s.tasks[id]
	if task == nil {
		return nil, service.ErrImageTaskNotFound
	}
	copy := *task
	copy.Result = bytes.Clone(task.Result)
	copy.Error = bytes.Clone(task.Error)
	return &copy, nil
}

type localS3ImageService struct {
	mu          sync.Mutex
	objects     map[string][]byte
	putCount    int
	getCount    int
	putAuth     string
	serverError error
}

func (s *localS3ImageService) snapshot() (putCount, getCount int, putAuth string, serverErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putCount, s.getCount, s.putAuth, s.serverError
}

func (s *localS3ImageService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch r.Method {
	case http.MethodPut:
		data, err := io.ReadAll(r.Body)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.putCount++
		s.putAuth = r.Header.Get("Authorization")
		if err != nil {
			s.serverError = err
			http.Error(w, "failed to read object body", http.StatusInternalServerError)
			return
		}
		s.objects[path] = data
		etag := md5.Sum(data)
		w.Header().Set("ETag", `"`+hex.EncodeToString(etag[:])+`"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		s.mu.Lock()
		s.getCount++
		data, ok := s.objects[path]
		s.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data)
	default:
		http.Error(w, "unsupported S3 operation", http.StatusMethodNotAllowed)
	}
}

func TestAsyncImageOffloadOver64MiBThroughS3ClientRoundTripsObject(t *testing.T) {
	// Opaque RGBA input is encoded as RGB, so use enough pixels to exceed 64 MiB after encoding.
	const width, height = 8192, 2800
	pixels := make([]byte, width*height*4)
	random := rand.New(rand.NewSource(1))
	_, err := random.Read(pixels)
	require.NoError(t, err)
	for i := 3; i < len(pixels); i += 4 {
		pixels[i] = 255
	}
	var pngBytes bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(&pngBytes, &image.RGBA{
		Pix: pixels, Stride: width * 4, Rect: image.Rect(0, 0, width, height),
	}))
	require.Greater(t, pngBytes.Len(), 64<<20, "fixture must exceed the previous 64 MiB transfer limit")

	var sourceRequests atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/generated/large.png" {
			http.NotFound(w, r)
			return
		}
		sourceRequests.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes.Bytes())
	}))
	defer source.Close()

	s3Service := &localS3ImageService{objects: make(map[string][]byte)}
	s3Server := httptest.NewServer(s3Service)
	defer s3Server.Close()
	storage, err := NewS3ImageStorage(t.Context(), &config.ImageStorageConfig{
		Endpoint: s3Server.URL, Region: "us-east-1", Bucket: "integration-images",
		AccessKeyID: "integration-key", SecretAccessKey: "integration-secret",
		Prefix: "large-images/", ForcePathStyle: true,
	})
	require.NoError(t, err)
	uploader := service.NewImageResultUploader(storage, "large-images/", 384<<20, nil)
	store := &largeImageTaskMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, uploader, time.Hour, time.Minute)
	owner := service.ImageTaskOwner{UserID: 71, APIKeyID: 91}
	task, err := tasks.Create(t.Context(), owner)
	require.NoError(t, err)
	result, err := json.Marshal(map[string]any{"data": []map[string]string{{"url": source.URL + "/generated/large.png"}}})
	require.NoError(t, err)

	require.NoError(t, tasks.Complete(t.Context(), task.ID, http.StatusOK, result))
	completed, err := tasks.Get(t.Context(), owner, task.ID)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusCompleted, completed.Status)
	require.Equal(t, http.StatusOK, completed.HTTPStatus)
	require.Equal(t, int32(1), sourceRequests.Load())
	putCount, _, putAuth, serverErr := s3Service.snapshot()
	require.Equal(t, 1, putCount)
	require.NoError(t, serverErr)
	require.Contains(t, putAuth, "AWS4-HMAC-SHA256 Credential=integration-key/")
	require.NotEmpty(t, completed.ImageURL)
	require.NotContains(t, string(completed.Result), "b64_json")
	var storedResult struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(completed.Result, &storedResult))
	require.Len(t, storedResult.Data, 1)
	require.Equal(t, completed.ImageURL, storedResult.Data[0].URL)

	resultURL, err := http.NewRequestWithContext(t.Context(), http.MethodGet, completed.ImageURL, nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(resultURL)
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Contains(t, response.Header.Get("Content-Type"), "image/png")
	stored, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	_, getCount, _, _ := s3Service.snapshot()
	require.Equal(t, 1, getCount)
	require.Equal(t, pngBytes.Len(), len(stored))
	require.True(t, bytes.Equal(pngBytes.Bytes(), stored), "object contents must match the generated PNG byte-for-byte")
	parsedURL, err := http.NewRequestWithContext(t.Context(), http.MethodGet, completed.ImageURL, nil)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(parsedURL.URL.Path, "/integration-images/large-images/"))
}
