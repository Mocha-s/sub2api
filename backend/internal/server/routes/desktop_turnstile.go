package routes

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

const desktopTurnstileTTL = 5 * time.Minute
const desktopTurnstilePrefix = "auth:desktop-turnstile:"

var errDesktopTurnstileSession = errors.New("desktop Turnstile session is missing or invalid")

type desktopTurnstileState struct {
	CredentialHash string `json:"credential_hash"`
	Token          string `json:"token,omitempty"`
}

type desktopTurnstileSessionRequest struct{}
type desktopTurnstileCredentialRequest struct {
	Credential string `json:"credential" binding:"required"`
}
type desktopTurnstileCompleteRequest struct {
	Credential string `json:"credential" binding:"required"`
	Token      string `json:"token" binding:"required"`
}

func registerDesktopTurnstileRoutes(auth *gin.RouterGroup, redisClient *redis.Client, settings *service.SettingService, limiter *middleware.RateLimiter) {
	auth.POST("/desktop-turnstile/sessions", limiter.LimitWithOptions("desktop-turnstile-start", 10, time.Minute, middleware.RateLimitOptions{FailureMode: middleware.RateLimitFailClose}), func(c *gin.Context) {
		var req desktopTurnstileSessionRequest
		if c.ShouldBindJSON(&req) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		public, err := settings.GetPublicSettings(c.Request.Context())
		if err != nil || !public.TurnstileEnabled || strings.TrimSpace(public.TurnstileSiteKey) == "" {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Turnstile is unavailable"})
			return
		}
		sessionID, err := randomDesktopTurnstileValue(24)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not start verification"})
			return
		}
		credential, err := randomDesktopTurnstileValue(32)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not start verification"})
			return
		}
		hash := sha256.Sum256([]byte(credential))
		state, _ := json.Marshal(desktopTurnstileState{CredentialHash: hex.EncodeToString(hash[:])})
		if err := redisClient.Set(c.Request.Context(), desktopTurnstilePrefix+sessionID, state, desktopTurnstileTTL).Err(); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "verification session unavailable"})
			return
		}
		c.JSON(http.StatusCreated, gin.H{
			"session_id":    sessionID,
			"credential":    credential,
			"challenge_url": "/api/v1/auth/desktop-turnstile/" + sessionID,
			"expires_in":    int(desktopTurnstileTTL.Seconds()),
		})
	})

	auth.GET("/desktop-turnstile/:sessionID", limiter.LimitWithOptions("desktop-turnstile-page", 60, time.Minute, middleware.RateLimitOptions{FailureMode: middleware.RateLimitFailClose}), desktopTurnstileChallengeHandler(redisClient, settings))

	auth.POST("/desktop-turnstile/:sessionID/complete", limiter.LimitWithOptions("desktop-turnstile-complete", 10, time.Minute, middleware.RateLimitOptions{FailureMode: middleware.RateLimitFailClose}), desktopTurnstileCompleteHandler(redisClient))

	auth.POST("/desktop-turnstile/:sessionID/token", limiter.LimitWithOptions("desktop-turnstile-poll", 30, time.Minute, middleware.RateLimitOptions{FailureMode: middleware.RateLimitFailClose}), desktopTurnstileTokenHandler(redisClient))
}

func desktopTurnstileChallengeHandler(redisClient *redis.Client, settings *service.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) {
		public, err := settings.GetPublicSettings(c.Request.Context())
		if err != nil || !public.TurnstileEnabled || strings.TrimSpace(public.TurnstileSiteKey) == "" {
			c.String(http.StatusServiceUnavailable, "Verification is unavailable. Return to the desktop app and try again.")
			return
		}
		exists, err := redisClient.Exists(c.Request.Context(), desktopTurnstilePrefix+c.Param("sessionID")).Result()
		if err != nil {
			c.String(http.StatusServiceUnavailable, "Verification service unavailable.")
			return
		}
		if exists == 0 {
			c.String(http.StatusGone, "Verification expired. Return to the desktop app and try again.")
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; script-src 'unsafe-inline' https://challenges.cloudflare.com; style-src 'unsafe-inline'; connect-src 'self'; frame-src https://challenges.cloudflare.com; base-uri 'none'; form-action 'self'")
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(renderDesktopTurnstilePage(template.HTMLEscapeString(public.TurnstileSiteKey), template.HTMLEscapeString(c.Param("sessionID")))))
	}
}

func desktopTurnstileCompleteHandler(redisClient *redis.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req desktopTurnstileCompleteRequest
		if c.ShouldBindJSON(&req) != nil || strings.TrimSpace(req.Token) == "" || len(req.Token) > 2048 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "a valid verification response is required"})
			return
		}
		result, err := completeDesktopTurnstile(c.Request.Context(), redisClient, c.Param("sessionID"), req.Credential, req.Token)
		if err != nil {
			if errors.Is(err, errDesktopTurnstileSession) {
				c.JSON(http.StatusGone, gin.H{"error": "verification session expired or credential is invalid"})
			} else {
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "verification service unavailable; please retry"})
			}
			return
		}
		if !result {
			c.JSON(http.StatusConflict, gin.H{"error": "verification session already completed"})
			return
		}
		c.Status(http.StatusNoContent)
	}
}

func desktopTurnstileTokenHandler(redisClient *redis.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req desktopTurnstileCredentialRequest
		if c.ShouldBindJSON(&req) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		token, ready, err := takeDesktopTurnstileToken(c.Request.Context(), redisClient, c.Param("sessionID"), req.Credential)
		if err != nil {
			if errors.Is(err, errDesktopTurnstileSession) {
				c.JSON(http.StatusGone, gin.H{"error": "verification session expired, used, or credential is invalid"})
			} else {
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "verification service unavailable; please retry"})
			}
			return
		}
		if !ready {
			c.JSON(http.StatusAccepted, gin.H{"status": "pending"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"turnstile_token": token})
	}
}

func randomDesktopTurnstileValue(size int) (string, error) {
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

func completeDesktopTurnstile(ctx context.Context, client *redis.Client, sessionID, credential, token string) (bool, error) {
	hash := sha256.Sum256([]byte(credential))
	result, err := client.Eval(ctx, `
local raw = redis.call('GET', KEYS[1])
if not raw then return -1 end
local state = cjson.decode(raw)
if state.credential_hash ~= ARGV[1] then return -1 end
if state.token and state.token ~= '' then return 0 end
local ttl = redis.call('PTTL', KEYS[1])
if ttl <= 0 then return -1 end
state.token = ARGV[2]
redis.call('SET', KEYS[1], cjson.encode(state), 'PX', ttl)
return 1
`, []string{desktopTurnstilePrefix + sessionID}, hex.EncodeToString(hash[:]), token).Int()
	if err != nil {
		return false, err
	}
	if result == -1 {
		return false, errDesktopTurnstileSession
	}
	return result == 1, nil
}

func takeDesktopTurnstileToken(ctx context.Context, client *redis.Client, sessionID, credential string) (string, bool, error) {
	hash := sha256.Sum256([]byte(credential))
	value, err := client.Eval(ctx, `
local raw = redis.call('GET', KEYS[1])
if not raw then return '{"status":"missing"}' end
local state = cjson.decode(raw)
if state.credential_hash ~= ARGV[1] then return '{"status":"missing"}' end
if not state.token or state.token == '' then return '{"status":"pending"}' end
redis.call('DEL', KEYS[1])
return cjson.encode({status='ready', token=state.token})
`, []string{desktopTurnstilePrefix + sessionID}, hex.EncodeToString(hash[:])).Text()
	if err != nil {
		return "", false, err
	}
	var result struct {
		Status string `json:"status"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal([]byte(value), &result); err != nil {
		return "", false, err
	}
	switch result.Status {
	case "missing":
		return "", false, errDesktopTurnstileSession
	case "pending":
		return "", false, nil
	case "ready":
		return result.Token, true, nil
	default:
		return "", false, errDesktopTurnstileSession
	}
}

func renderDesktopTurnstilePage(siteKey, sessionID string) string {
	return `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer"><title>人机验证</title><style>body{font:16px system-ui,sans-serif;background:#f6f7f8;color:#202124;display:grid;place-items:center;min-height:100vh;margin:0}.card{background:white;border:1px solid #ddd;border-radius:14px;padding:28px;text-align:center;max-width:420px}#status{margin-top:16px;color:#555}</style><main class="card"><h1>完成安全验证</h1><p>请在下方完成验证，完成后返回桌面应用。</p><div id="widget"></div><p id="status" role="status">正在加载验证…</p></main><script src="https://challenges.cloudflare.com/turnstile/v0/api.js?onload=ready&render=explicit" async defer></script><script>const sid='` + sessionID + `';const credential=location.hash.slice(1);history.replaceState(null,'',location.pathname);const status=document.getElementById('status');function fail(){status.textContent='验证失败或已过期，请返回桌面应用重试。'}function ready(){if(!credential){fail();return}turnstile.render('#widget',{sitekey:'` + siteKey + `',callback:async token=>{status.textContent='验证已完成，正在交接…';try{const r=await fetch('/api/v1/auth/desktop-turnstile/'+encodeURIComponent(sid)+'/complete',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({credential,token})});status.textContent=r.ok?'验证完成，请返回桌面应用。':'验证未完成，请返回桌面应用重试。'}catch{fail()}},'expired-callback':fail,'error-callback':fail})}</script></html>`
}
