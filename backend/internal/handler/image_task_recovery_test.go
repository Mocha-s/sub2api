package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type recoveryImageStorage struct {
	attempts int
	err      error
}

func (s *recoveryImageStorage) Save(_ context.Context, key, _ string, _ []byte) (string, error) {
	s.attempts++
	if s.err != nil {
		return "", s.err
	}
	return "https://cdn.example.org/" + key, nil
}

func validRecoveryPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

func TestAsyncImageChargesAfterUpstreamSuccessEvenIfOffloadFails(t *testing.T) {
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	storage := &recoveryImageStorage{err: errors.New("object storage unavailable")}
	uploader := service.NewImageResultUploader(storage, "images/", 1<<20, nil)
	tasks := service.NewImageTaskServiceWithUploader(store, uploader, time.Hour, time.Minute)
	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	task, err := tasks.Create(t.Context(), owner)
	require.NoError(t, err)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader("{}"))
	tc, w, cancel := newAsyncImageContext(c, []byte("{}"), time.Minute)
	imageB64 := base64.StdEncoding.EncodeToString(validRecoveryPNG(t))
	generated, recorded, released := 0, 0, 0
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		generated++
		c.Set(asyncImageBillingFinalizerKey, &asyncImageBillingFinalizer{record: func(context.Context) { recorded++ }, release: func() { released++ }})
		c.JSON(http.StatusOK, gin.H{"data": []gin.H{{"b64_json": imageB64}}})
	}
	h.run(task.ID, service.PlatformGemini, tc, w, cancel)
	got, err := tasks.Get(t.Context(), owner, task.ID)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusFailed, got.Status, "upstream image succeeded, but permanent storage failure must remain visible")
	require.Equal(t, 1, generated, "never repeat the paid upstream generation")
	require.Equal(t, 2, storage.attempts, "retry the same stored bytes, without regenerating")
	require.Equal(t, 1, recorded, "settle user billing after successful upstream generation even when delivery storage failed")
	require.Equal(t, 1, released)
}
