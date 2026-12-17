package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type asyncImageTestStorage struct {
	err error
}

func (s asyncImageTestStorage) Save(context.Context, string, string, []byte) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return "https://images.example.test/result.png", nil
}

type asyncImageMemoryStore struct {
	mu    sync.RWMutex
	tasks map[string]*service.ImageTaskRecord
}

func (s *asyncImageMemoryStore) Save(_ context.Context, task *service.ImageTaskRecord, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	s.tasks[task.ID] = &copy
	return nil
}

func (s *asyncImageMemoryStore) Get(_ context.Context, id string) (*service.ImageTaskRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	task := s.tasks[id]
	if task == nil {
		return nil, service.ErrImageTaskNotFound
	}
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	return &copy, nil
}

func TestAsyncImageHandlerSubmitAndPoll(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	release := make(chan struct{})
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		<-release
		c.JSON(http.StatusOK, gin.H{"created": 123, "data": []gin.H{{"url": "https://example.test/image.png"}}})
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`)).WithContext(requestCtx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "3", w.Header().Get("Retry-After"))

	var accepted struct {
		TaskID  string `json:"task_id"`
		Status  string `json:"status"`
		PollURL string `json:"poll_url"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.Equal(t, service.ImageTaskStatusProcessing, accepted.Status)
	require.Equal(t, "/v1/images/tasks/"+accepted.TaskID, accepted.PollURL)
	require.Equal(t, accepted.PollURL, w.Header().Get("Location"))

	// The detached background request must survive completion of/cancellation
	// from the short submission request.
	cancelRequest()
	close(release)
	require.Eventually(t, func() bool {
		got, err := tasks.Get(context.Background(), service.ImageTaskOwner{UserID: 7, APIKeyID: 9}, accepted.TaskID)
		return err == nil && got.Status == service.ImageTaskStatusCompleted
	}, time.Second, 10*time.Millisecond)

	pollReq := httptest.NewRequest(http.MethodGet, accepted.PollURL, nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusOK, pollWriter.Code)
	require.Equal(t, "no-store", pollWriter.Header().Get("Cache-Control"))
	require.Empty(t, pollWriter.Header().Get("Retry-After"))
	require.Contains(t, pollWriter.Body.String(), "https://example.test/image.png")
}

func TestGeminiUnifiedAsyncSubmitAndPoll(t *testing.T) {
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(platform string, c *gin.Context) {
		if platform != service.PlatformGemini {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"url": "https://cdn.example.org/0.png"}, {"url": "https://cdn.example.org/1.png"}}})
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 9, UserID: 7,
			Group: &service.Group{ID: 1, Platform: service.PlatformGemini, AllowImageGeneration: true}})
	})
	router.POST("/v1/images/edits", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)
	for _, model := range []string{"gemini-nano-banana-2.1", "gemini-3-pro-image", "gemini-3.1-flash-image", "gemini-nano-banana-3"} {
		t.Run(model, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", strings.NewReader(`{"model":"`+model+`","prompt":"edit","async":true,"image":"https://cdn.example.org/ref.png"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			var response struct {
				Status string
				Data   []struct{ URL string }
				Result json.RawMessage
			}
			require.Eventually(t, func() bool {
				out := httptest.NewRecorder()
				router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, rec.Header().Get("Location"), nil))
				return out.Code == 200 && json.Unmarshal(out.Body.Bytes(), &response) == nil && response.Status == "completed"
			}, time.Second, time.Millisecond)
			require.Len(t, response.Data, 2)
			require.Equal(t, "https://cdn.example.org/1.png", response.Data[1].URL)
			require.Contains(t, string(response.Result), "https://cdn.example.org/0.png")
		})
	}
}

func TestAsyncImageBillingWaitsForOffloadAndRunsOnce(t *testing.T) {
	for _, tc := range []struct {
		name        string
		storageErr  error
		wantStatus  string
		wantRecord  int
		wantRelease int
	}{
		{name: "offload failed", storageErr: errors.New("object storage unavailable"), wantStatus: service.ImageTaskStatusFailed, wantRecord: 1, wantRelease: 1},
		{name: "offload succeeded", wantStatus: service.ImageTaskStatusCompleted, wantRecord: 1, wantRelease: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
			uploader := service.NewImageResultUploader(asyncImageTestStorage{err: tc.storageErr}, "images/", 1<<20, nil)
			tasks := service.NewImageTaskServiceWithUploader(store, uploader, time.Hour, time.Minute)
			var mu sync.Mutex
			recordCalls, releaseCalls := 0, 0
			payload := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake png"))
			h := &AsyncImageHandler{tasks: tasks}
			h.execute = func(_ string, c *gin.Context) {
				c.Set(asyncImageBillingFinalizerKey, &asyncImageBillingFinalizer{
					record: func(context.Context) {
						mu.Lock()
						recordCalls++
						mu.Unlock()
					},
					release: func() {
						mu.Lock()
						releaseCalls++
						mu.Unlock()
					},
				})
				c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"b64_json": payload}}})
			}
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 9, UserID: 7,
					Group: &service.Group{ID: 1, Platform: service.PlatformOpenAI, AllowImageGeneration: true}})
			})
			router.POST("/v1/images/generations/async", h.Submit)
			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"draw"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			var accepted struct {
				TaskID string `json:"task_id"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &accepted))
			owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
			require.Eventually(t, func() bool {
				got, err := tasks.Get(context.Background(), owner, accepted.TaskID)
				return err == nil && got.Status == tc.wantStatus
			}, time.Second, time.Millisecond)
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				return recordCalls == tc.wantRecord && releaseCalls == tc.wantRelease
			}, time.Second, time.Millisecond)
			mu.Lock()
			require.Equal(t, tc.wantRecord, recordCalls)
			require.Equal(t, tc.wantRelease, releaseCalls)
			mu.Unlock()
		})
	}
}

func TestAsyncImageBillingFinalizerIsIdempotent(t *testing.T) {
	var mu sync.Mutex
	recordCalls, releaseCalls := 0, 0
	finalizer := &asyncImageBillingFinalizer{
		record: func(context.Context) {
			mu.Lock()
			recordCalls++
			mu.Unlock()
		},
		release: func() {
			mu.Lock()
			releaseCalls++
			mu.Unlock()
		},
	}
	finalizer.finish(context.Background(), true)
	finalizer.finish(context.Background(), true)
	finalizer.finish(context.Background(), false)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, 1, recordCalls)
	require.Equal(t, 1, releaseCalls)
}

// When object storage is not configured the feature is fully disabled: the
// endpoints must return 404 without creating a task or writing to Redis.
func TestAsyncImageHandlerDisabledReturns404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithOptions(store, time.Hour, time.Minute) // enabled == false
	h := &AsyncImageHandler{tasks: tasks}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "not enabled")

	pollReq := httptest.NewRequest(http.MethodGet, "/v1/images/tasks/imgtask_missing", nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusNotFound, pollWriter.Code)

	// No task was created / persisted.
	require.Empty(t, store.tasks)
}
