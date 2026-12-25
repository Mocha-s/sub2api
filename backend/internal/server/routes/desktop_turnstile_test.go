package routes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newDesktopTurnstileRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return server, client
}

func seedDesktopTurnstileSession(t *testing.T, client *redis.Client, sessionID, credential string) {
	t.Helper()
	hash := sha256.Sum256([]byte(credential))
	state, err := json.Marshal(desktopTurnstileState{CredentialHash: hex.EncodeToString(hash[:])})
	require.NoError(t, err)
	require.NoError(t, client.Set(context.Background(), desktopTurnstilePrefix+sessionID, state, desktopTurnstileTTL).Err())
}

func TestDesktopTurnstileHandoffSingleUse(t *testing.T) {
	_, client := newDesktopTurnstileRedis(t)
	seedDesktopTurnstileSession(t, client, "session-a", "credential-a")

	token, ready, err := takeDesktopTurnstileToken(context.Background(), client, "session-a", "credential-a")
	require.NoError(t, err)
	require.False(t, ready)
	require.Empty(t, token)

	completed, err := completeDesktopTurnstile(context.Background(), client, "session-a", "credential-a", "token-a")
	require.NoError(t, err)
	require.True(t, completed)

	token, ready, err = takeDesktopTurnstileToken(context.Background(), client, "session-a", "credential-a")
	require.NoError(t, err)
	require.True(t, ready)
	require.Equal(t, "token-a", token)

	_, _, err = takeDesktopTurnstileToken(context.Background(), client, "session-a", "credential-a")
	require.ErrorIs(t, err, errDesktopTurnstileSession)
}

func TestDesktopTurnstileHandoffRejectsInvalidAndExpiredSessions(t *testing.T) {
	server, client := newDesktopTurnstileRedis(t)
	seedDesktopTurnstileSession(t, client, "session-a", "credential-a")

	_, err := completeDesktopTurnstile(context.Background(), client, "session-a", "wrong", "token-a")
	require.ErrorIs(t, err, errDesktopTurnstileSession)
	_, _, err = takeDesktopTurnstileToken(context.Background(), client, "session-a", "wrong")
	require.ErrorIs(t, err, errDesktopTurnstileSession)

	server.FastForward(desktopTurnstileTTL + 1)
	_, err = completeDesktopTurnstile(context.Background(), client, "session-a", "credential-a", "token-a")
	require.ErrorIs(t, err, errDesktopTurnstileSession)
	_, _, err = takeDesktopTurnstileToken(context.Background(), client, "session-a", "credential-a")
	require.ErrorIs(t, err, errDesktopTurnstileSession)
}

func TestDesktopTurnstileHandoffKeepsSessionsIsolated(t *testing.T) {
	_, client := newDesktopTurnstileRedis(t)
	seedDesktopTurnstileSession(t, client, "session-a", "credential-a")
	seedDesktopTurnstileSession(t, client, "session-b", "credential-b")

	completed, err := completeDesktopTurnstile(context.Background(), client, "session-a", "credential-a", "token-a")
	require.NoError(t, err)
	require.True(t, completed)

	_, ready, err := takeDesktopTurnstileToken(context.Background(), client, "session-b", "credential-b")
	require.NoError(t, err)
	require.False(t, ready)

	token, ready, err := takeDesktopTurnstileToken(context.Background(), client, "session-a", "credential-a")
	require.NoError(t, err)
	require.True(t, ready)
	require.Equal(t, "token-a", token)
}

type desktopTurnstileSettingsRepoStub struct {
	values map[string]string
	err    error
}

func (s *desktopTurnstileSettingsRepoStub) Get(context.Context, string) (*service.Setting, error) {
	panic("unexpected Get call")
}

func (s *desktopTurnstileSettingsRepoStub) GetValue(context.Context, string) (string, error) {
	panic("unexpected GetValue call")
}

func (s *desktopTurnstileSettingsRepoStub) Set(context.Context, string, string) error {
	panic("unexpected Set call")
}

func (s *desktopTurnstileSettingsRepoStub) GetMultiple(context.Context, []string) (map[string]string, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.values, nil
}

func (s *desktopTurnstileSettingsRepoStub) SetMultiple(context.Context, map[string]string) error {
	panic("unexpected SetMultiple call")
}

func (s *desktopTurnstileSettingsRepoStub) GetAll(context.Context) (map[string]string, error) {
	panic("unexpected GetAll call")
}

func (s *desktopTurnstileSettingsRepoStub) Delete(context.Context, string) error {
	panic("unexpected Delete call")
}

func desktopTurnstileTestSettings() *service.SettingService {
	return service.NewSettingService(&desktopTurnstileSettingsRepoStub{values: map[string]string{
		service.SettingKeyTurnstileEnabled: "true",
		service.SettingKeyTurnstileSiteKey: "test-site-key",
	}}, &config.Config{})
}

func TestDesktopTurnstileHTTPMapsInvalidSessionToGone(t *testing.T) {
	_, client := newDesktopTurnstileRedis(t)
	router := gin.New()
	router.POST("/complete/:sessionID", desktopTurnstileCompleteHandler(client))

	req := httptest.NewRequest(http.MethodPost, "/complete/missing", bytes.NewBufferString(`{"credential":"credential-a","token":"token-a"}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusGone, recorder.Code)
}

func TestDesktopTurnstileHTTPMapsRedisFailureToServiceUnavailable(t *testing.T) {
	server, client := newDesktopTurnstileRedis(t)
	server.Close()
	router := gin.New()
	router.POST("/complete/:sessionID", desktopTurnstileCompleteHandler(client))

	req := httptest.NewRequest(http.MethodPost, "/complete/session-a", bytes.NewBufferString(`{"credential":"credential-a","token":"token-a"}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)

	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
}

func TestDesktopTurnstileChallengePageRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	_, client := newDesktopTurnstileRedis(t)
	limiter := middleware.NewRateLimiter(client)
	router := gin.New()
	registerDesktopTurnstileRoutes(router.Group("/auth"), client, desktopTurnstileTestSettings(), limiter)

	for i := 0; i < 60; i++ {
		req := httptest.NewRequest(http.MethodGet, "/auth/desktop-turnstile/missing", nil)
		req.RemoteAddr = "198.51.100.10:1234"
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusGone, recorder.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/auth/desktop-turnstile/missing", nil)
	req.RemoteAddr = "198.51.100.10:1234"
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
}
