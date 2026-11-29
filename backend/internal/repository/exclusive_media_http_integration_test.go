//go:build integration

package repository

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestExclusiveMediaHTTPSourceAndSales(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.MaxBodySize = 1 << 20
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	var sends atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/images/generations" {
			fmt.Fprint(w, `{"created":1,"data":[{"b64_json":"AQID"}]}`)
			return
		}
		if r.Method == "POST" {
			sends.Add(1)
			b, _ := io.ReadAll(r.Body)
			if gjson.GetBytes(b, "model").String() != "seedance-2.0" {
				http.Error(w, "wrong upstream model", 400)
				return
			}
			fmt.Fprint(w, `{"id":"up-local","status":"queued"}`)
			return
		}
		fmt.Fprint(w, `{"id":"up-local","status":"failed"}`)
	}))
	defer up.Close()
	groups := NewGroupRepository(client, integrationDB)
	accounts := NewAccountRepository(client, integrationDB, nil)
	users := NewUserRepository(client, integrationDB)
	subs := NewUserSubscriptionRepository(client)
	channels := NewChannelRepository(integrationDB)
	targets := NewCompositeGroupTargetRepository(client, integrationDB)
	channelSvc := service.ProvideChannelService(channels, groups, nil, nil, nil, accounts, targets)
	all := []*service.Group{}
	for i, platform := range []string{"openai", "openai", "composite"} {
		rate := 1.0
		if i > 0 {
			rate = 3
		}
		g := mustCreateGroup(t, client, &service.Group{Name: fmt.Sprintf("%s-%d", t.Name(), i), Platform: platform, IsExclusive: i > 0, RateMultiplier: rate})
		_, err := integrationDB.Exec(`UPDATE groups SET allow_video_generation=true, allow_image_generation=true WHERE id=$1`, g.ID)
		require.NoError(t, err)
		all = append(all, g)
	}
	_, err := integrationDB.Exec(`INSERT INTO composite_group_targets(composite_group_id,target_group_id) VALUES($1,$2)`, all[2].ID, all[0].ID)
	require.NoError(t, err)
	acc := mustCreateAccount(t, client, &service.Account{Name: t.Name(), Platform: "openai", Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "local-test", "base_url": up.URL, "model_mapping": map[string]any{"seedance-2.0-fast-sec": "seedance-2.0", "source-only": "seedance-2.0", "gpt-image-2": "gpt-image-2"}}})
	_, err = integrationDB.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,$2)`, acc.ID, all[0].ID)
	require.NoError(t, err)
	authorized := mustCreateUser(t, client, &service.User{Balance: 40, AllowedGroups: []int64{all[1].ID, all[2].ID}})
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM video_task_refund_reporting_jobs j USING video_task_settlements s WHERE j.settlement_id=s.id AND s.user_id=$1`, `DELETE FROM video_task_cache_invalidation_jobs j USING video_task_settlements s WHERE j.settlement_id=s.id AND s.user_id=$1`} {
			_, err := integrationDB.Exec(q, authorized.ID)
			require.NoError(t, err)
		}
	})
	ordinary := mustCreateUser(t, client, &service.User{Balance: 40})
	var keys []*service.APIKey
	var ordinaryChannel *service.Channel
	for i, g := range all {
		price, defaultSeconds, model := 0.20, 5, "seedance-2.0-fast-*"
		var source *int64
		u := authorized
		if i == 0 {
			price, model, u = 0.8, "seedance-2.0-fast-sec", ordinary
		} else {
			source = &all[0].ID
		}
		ch := &service.Channel{Name: g.Name, Status: "active", BillingModelSource: service.BillingModelSourceRequested, GroupIDs: []int64{g.ID}, SourceGroupID: source, ModelPricing: []service.ChannelModelPricing{{Platform: "openai", Models: []string{model}, BillingMode: service.BillingModeVideo, VideoPricePerSecond: &price, VideoDefaultSeconds: &defaultSeconds}}}
		imgPrice := 0.10
		imgModel := "gpt-image-*"
		if i == 0 {
			imgPrice = 0.50
			imgModel = "gpt-image-2"
		}
		ch.ModelPricing = append(ch.ModelPricing, service.ChannelModelPricing{Platform: "openai", Models: []string{imgModel}, BillingMode: service.BillingModeImage, PerRequestPrice: &imgPrice})
		require.NoError(t, channels.Create(ctx, ch))
		if i == 0 {
			ordinaryChannel = ch
		}
		k := mustCreateApiKey(t, client, &service.APIKey{UserID: u.ID, GroupID: &g.ID, Name: g.Name, Key: fmt.Sprintf("sk-local-exclusive-media-%d", i)})
		keys = append(keys, k)
	}
	keySvc := service.NewAPIKeyService(NewAPIKeyRepository(client, integrationDB), users, groups, subs, nil, nil, cfg)
	subSvc := service.NewSubscriptionService(groups, subs, nil, client, cfg)
	defer subSvc.Stop()
	resolver := service.NewCompositeRouteResolver(NewCompositeModelRouteRepository(client))
	resolver.SetTargetRepository(targets)
	billing := service.NewBillingService(cfg, nil)
	pricing := service.NewModelPricingResolver(channelSvc, billing)
	gw := service.NewGatewayService(accounts, groups, nil, nil, users, subs, nil, nil, cfg, nil, nil, billing, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, channelSvc, pricing, resolver, nil, nil)
	billCache := service.NewBillingCacheService(NewBillingCache(integrationRedis), users, subs, NewAPIKeyRepository(client, integrationDB), nil, nil, cfg, nil)
	defer billCache.Stop()
	concurrency := service.NewConcurrencyService(NewConcurrencyCache(integrationRedis, 1, 60))
	logs := NewUsageLogRepository(client, integrationDB)
	usageBilling := NewUsageBillingRepository(client, integrationDB)
	openai := service.NewOpenAIGatewayService(accounts, logs, usageBilling, users, subs, nil, nil, cfg, nil, concurrency, billing, nil, billCache, NewHTTPUpstream(cfg), &service.DeferredService{}, nil, nil, pricing, channelSvc, nil, nil, nil)
	tasks := NewVideoTaskRepository(client, integrationDB)
	settle := service.NewVideoTaskSettlementService(NewVideoTaskSettlementRepository(client, integrationDB), tasks, nil, nil, nil, nil, nil)
	video := service.NewVideoTaskService(tasks, accounts, openai, settle, nil)
	h := &handler.Handlers{Gateway: handler.NewGatewayHandler(gw, openai, nil, nil, nil, nil, nil, nil, keySvc, nil, nil, nil, nil, cfg, nil), OpenAIGateway: handler.NewOpenAIGatewayHandler(openai, concurrency, billCache, keySvc, nil, nil, nil, nil, cfg), VideoTask: handler.NewVideoTaskHandler(video), AsyncImage: handler.NewAsyncImageHandler(nil, nil)}
	h.AsyncImage = handler.NewAsyncImageHandler(service.NewImageTaskServiceWithUploader(NewImageTaskStore(integrationRedis), nil, time.Minute, 10*time.Second), h.OpenAIGateway)
	r := gin.New()
	routes.RegisterGatewayRoutes(r, h, middleware.NewAPIKeyAuthMiddleware(keySvc, subSvc, cfg), keySvc, subSvc, nil, nil, resolver, cfg)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.Set(ctx, service.SettingKeyModelPlazaEnabled, "true"))
	plaza := handler.NewModelPlazaHandler(service.NewModelPlazaService(channels, groups, nil, billing, pricing, nil), keySvc, service.NewSettingService(settings, cfg))
	r.GET("/plaza", middleware.NewModelPlazaOptionalAuth(keySvc, func(c *gin.Context) { c.Next() }), plaza.Get)
	request := func(method, path string, k *service.APIKey, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("x-api-key", k.Key)
		if path == "/v1/videos" && method == "POST" {
			req.Header.Set("Idempotency-Key", "local-e2e-key")
		}
		req.Header.Set("content-type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, w.Body.String())
		return w.Body.String()
	}
	body := `{"model":"seedance-2.0-fast-sec","seconds":5,"prompt":"test"}`
	for i, k := range keys {
		models := request("GET", "/v1/models", k, "", 200)
		require.Contains(t, models, "seedance-2.0-fast-sec")
		window := request("GET", "/plaza", k, "", 200)
		if i == 0 {
			require.NotContains(t, window, all[1].Name)
		} else {
			require.Contains(t, window, all[i].Name)
			require.NotContains(t, models, "source-only")
		}
		want := 1.
		if i == 0 {
			want = 4
		}
		est := request("POST", "/v1/videos/estimate", k, body, 200)
		require.Equal(t, want, gjson.Get(est, "actual_cost_usd").Float(), est)
	}
	// 来源组热增删一个别名，两种销售组都不另存模型列表。
	const newID = "seedance-2.0-fast-new"
	require.NotContains(t, request("GET", "/v1/models", keys[1], "", 200), newID)
	setAlias := func(add bool) {
		m := map[string]any{"seedance-2.0-fast-sec": "seedance-2.0", "source-only": "seedance-2.0", "gpt-image-2": "gpt-image-2"}
		ids := []string{"seedance-2.0-fast-sec"}
		if add {
			m[newID] = "seedance-2.0"
			ids = append(ids, newID)
		}
		ordinaryChannel.ModelPricing[0].Models = ids
		require.NoError(t, channels.Update(ctx, ordinaryChannel))
		_, e := client.Account.UpdateOneID(acc.ID).SetCredentials(map[string]any{"base_url": up.URL, "api_key": "local-test", "model_mapping": m}).Save(ctx)
		require.NoError(t, e)
	}
	setAlias(true)
	for _, k := range keys[1:] {
		require.Contains(t, request("GET", "/v1/models", k, "", 200), newID)
	}
	setAlias(false)
	require.NotContains(t, request("GET", "/v1/models", keys[2], "", 200), newID)
	for _, path := range []string{"/v1/chat/completions", "/responses", "/v1/videos/generations", "/api/v3/contents/generations/tasks"} {
		request("POST", path, keys[1], body, 404)
	}
	request("POST", "/v1/videos", keys[2], `{"model":"source-only","prompt":"test"}`, 404)
	require.Zero(t, sends.Load())
	for _, k := range keys[1:] {
		res := request("POST", "/v1/videos", k, body, 200)
		id := gjson.Get(res, "id").String()
		require.NotEmpty(t, id)
		assertUserMoney(t, authorized.ID, 39, 0)
		_, err := integrationDB.Exec(`UPDATE channels SET status='disabled' WHERE id=(SELECT channel_id FROM channel_groups WHERE group_id=$1)`, *k.GroupID)
		require.NoError(t, err)
		replay := request("POST", "/v1/videos", k, body, 200)
		require.Equal(t, id, gjson.Get(replay, "id").String())
		request("POST", "/v1/videos/estimate", k, body, 404)
		request("GET", "/v1/videos/"+id, k, "", 200)
		_, err = integrationDB.Exec(`UPDATE channels SET status='active' WHERE id=(SELECT channel_id FROM channel_groups WHERE group_id=$1)`, *k.GroupID)
		require.NoError(t, err)
		assertUserMoney(t, authorized.ID, 40, 0)
	}
	require.EqualValues(t, 2, sends.Load())
	img := request("POST", "/v1/images/generations", keys[1], `{"model":"gpt-image-2","prompt":"test","size":"1024x1024","n":2}`, 200)
	require.Contains(t, img, "b64_json")
	assertUserMoney(t, authorized.ID, 39.9, 0)
	var gross, refunded float64
	require.NoError(t, integrationDB.QueryRow(`SELECT total_cost,refunded_total_cost FROM usage_logs WHERE user_id=$1 AND image_count=2`, authorized.ID).Scan(&gross, &refunded))
	require.InDelta(t, 0.20, gross, 1e-8)
	require.InDelta(t, 0.10, refunded, 1e-8)
	async := request("POST", "/v1/images/generations/async", keys[2], `{"model":"gpt-image-2","prompt":"async","n":1}`, 202)
	pollURL := gjson.Get(async, "poll_url").String()
	require.NotEmpty(t, pollURL)
	require.Eventually(t, func() bool {
		return gjson.Get(request("GET", pollURL, keys[2], "", 200), "status").String() == service.ImageTaskStatusCompleted
	}, 10*time.Second, 30*time.Millisecond)
	request("GET", pollURL, keys[1], "", 404)
	assertUserMoney(t, authorized.ID, 39.8, 0)
	_, err = integrationDB.Exec(`DELETE FROM user_allowed_groups WHERE user_id=$1 AND group_id=$2`, authorized.ID, all[2].ID)
	require.NoError(t, err)
	request("GET", "/v1/models", keys[2], "", 403)
}
