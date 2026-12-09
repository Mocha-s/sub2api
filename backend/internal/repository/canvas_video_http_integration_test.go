//go:build integration

package repository

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCanvasVideoHTTP(t *testing.T) {
	for _, tc := range []struct {
		name           string
		balance, quota float64
	}{
		{"funded", 5, 5},
		{"last_balance", 2, 5},
		{"last_key_quota", 5, 2},
	} {
		t.Run(tc.name, func(t *testing.T) { testCanvasVideoHTTP(t, tc.balance, tc.quota) })
	}
}

func testCanvasVideoHTTP(t *testing.T, balance, quota float64) {
	ctx := t.Context()
	client := testEntClient(t)
	rdb := testRedis(t)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Gateway.MaxBodySize = 1 << 20
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.AllowPrivateHosts = true

	groups := NewGroupRepository(client, integrationDB)
	accounts := NewAccountRepository(client, integrationDB, nil)
	users := NewUserRepository(client, integrationDB)
	keys := NewAPIKeyRepository(client, integrationDB)
	subs := NewUserSubscriptionRepository(client)
	channels := NewChannelRepository(integrationDB)
	source := mustCreateGroup(t, client, &service.Group{Name: t.Name() + "-source", Platform: service.PlatformOpenAI, RateMultiplier: 1})
	sale := mustCreateGroup(t, client, &service.Group{Name: t.Name() + "-sale", Platform: service.PlatformOpenAI, IsExclusive: true, RateMultiplier: 3})
	_, err := integrationDB.Exec(`UPDATE groups SET allow_video_generation=true WHERE id IN ($1,$2)`, source.ID, sale.ID)
	require.NoError(t, err)

	const family, model = "seedance-2.0", "seedance-2.0-reliable"
	const primary, backup = family + "-source-a", family + "-source-b"
	const salesPricing = `{"tiers":[{"tier_label":"480p","price_usd":1,"reference_price_usd":1},{"tier_label":"720p","price_usd":1,"reference_price_usd":1},{"tier_label":"1080p","price_usd":1,"reference_price_usd":1}]}`
	var submitted, content [2]atomic.Int32
	var polls atomic.Int32
	sourceChannel := &service.Channel{Name: source.Name, Status: "active", GroupIDs: []int64{source.ID}, BillingModelSource: service.BillingModelSourceRequested}
	var winner int64
	for i, alias := range []string{primary, backup} {
		upstreamModel := "provider-" + alias
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer local-"+alias {
				t.Errorf("unexpected upstream authorization on %s", alias)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch {
			case r.Method == "POST" && r.URL.Path == "/v1/videos":
				submitted[i].Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil || gjson.GetBytes(body, "model").String() != upstreamModel || gjson.GetBytes(body, "duration").Int() != 5 || gjson.GetBytes(body, "resolution").String() != "720p" {
					t.Errorf("unexpected %s request %s: %v", alias, body, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if alias == primary {
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"error":{"message":"at capacity"}}`)
					return
				}
				fmt.Fprint(w, `{"id":"private-winner","status":"in_progress","progress":36.8}`)
			case r.Method == "GET" && r.URL.Path == "/v1/videos/private-winner":
				if polls.Add(1) == 1 {
					fmt.Fprint(w, `{"id":"private-winner","status":"in_progress","progress":72.9}`)
					return
				}
				fmt.Fprint(w, `{"id":"private-winner","status":"completed","progress":0,"usage":{"actual_cost_usd":0.75}}`)
			case (r.Method == "GET" || r.Method == "HEAD") && r.URL.Path == "/v1/videos/private-winner/content":
				content[i].Add(1)
				w.Header().Set("Content-Type", "video/mp4")
				if r.Header.Get("Range") == "bytes=0-4" {
					w.Header().Set("Content-Range", "bytes 0-4/20")
					w.WriteHeader(http.StatusPartialContent)
					if r.Method == "GET" {
						fmt.Fprint(w, "video")
					}
					return
				}
				if r.Method == "GET" {
					fmt.Fprint(w, "video-from-"+alias)
				}
			default:
				t.Errorf("unexpected upstream request on %s: %s %s", alias, r.Method, r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(up.Close)
		a := mustCreateAccount(t, client, &service.Account{Name: alias, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "local-" + alias, "base_url": up.URL, service.VideoAdapterMetadataKey: service.VideoAdapterOpenAIVideosDuration, "model_mapping": map[string]any{alias: upstreamModel}}})
		_, err := integrationDB.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES ($1,$2)`, a.ID, source.ID)
		require.NoError(t, err)
		unit, seconds := .4, 5
		if alias == backup {
			unit, winner = .2, a.ID
		}
		sourceChannel.ModelPricing = append(sourceChannel.ModelPricing, service.ChannelModelPricing{Platform: service.PlatformOpenAI, Models: []string{alias}, BillingMode: service.BillingModeVideo, VideoPricePerSecond: &unit, VideoDefaultSeconds: &seconds})
	}
	require.NoError(t, channels.Create(ctx, sourceChannel))
	saleChannel := &service.Channel{Name: sale.Name, Status: "active", GroupIDs: []int64{sale.ID}, SourceGroupID: &source.ID, FeaturesConfig: map[string]any{"canvas_video": map[string]any{"families": []any{map[string]any{
		"family": family, "balanced_min_success_rate": 90, "economy_max_usd": 3, "billing_mode": "video",
		"sales_pricing": json.RawMessage(salesPricing),
	}}}}}
	require.NoError(t, channels.Create(ctx, saleChannel))
	buyer := mustCreateUser(t, client, &service.User{Balance: balance, AllowedGroups: []int64{sale.ID}})
	owner := mustCreateApiKey(t, client, &service.APIKey{UserID: buyer.ID, GroupID: &sale.ID, Quota: quota})
	sibling := mustCreateApiKey(t, client, &service.APIKey{UserID: buyer.ID, GroupID: &sale.ID})
	ordinaryUser := mustCreateUser(t, client, &service.User{Balance: 10})
	ordinary := mustCreateApiKey(t, client, &service.APIKey{UserID: ordinaryUser.ID, GroupID: &source.ID})

	channelSvc := service.ProvideChannelService(channels, groups, nil, nil, nil, accounts, nil)
	keySvc := service.NewAPIKeyService(keys, users, groups, subs, nil, NewAPIKeyCache(rdb), cfg)
	subSvc := service.NewSubscriptionService(groups, subs, nil, client, cfg)
	defer subSvc.Stop()
	billing := service.NewBillingService(cfg, nil)
	pricing := service.NewModelPricingResolver(channelSvc, billing)
	gw := service.NewGatewayService(accounts, groups, nil, nil, users, subs, nil, nil, cfg, nil, nil, billing, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, channelSvc, pricing, nil, nil, nil)
	billCache := service.NewBillingCacheService(NewBillingCache(rdb), users, subs, keys, nil, nil, cfg, nil)
	defer billCache.Stop()
	logs := NewUsageLogRepository(client, integrationDB)
	openai := service.NewOpenAIGatewayService(accounts, logs, NewUsageBillingRepository(client, integrationDB), users, subs, nil, nil, cfg, nil, nil, billing, nil, billCache, NewHTTPUpstream(cfg), nil, nil, nil, pricing, channelSvc, nil, nil, nil)
	tasks := NewVideoTaskRepository(client, integrationDB)
	settlement := service.NewVideoTaskSettlementService(NewVideoTaskSettlementRepository(client, integrationDB), tasks, logs, billCache, keySvc, nil, nil)
	videos := service.NewVideoTaskService(tasks, accounts, openai, settlement, nil)
	store := ProvideCanvasVideoRepository(integrationDB, settlement, cfg, billCache)
	canvas := service.NewCanvasVideoService(store, service.NewCanvasVideoPolicyService(channelSvc, videos, nil))
	worker := service.ProvideCanvasVideoWorker(store, accounts, videos)
	worker.Stop() // Drive each queued attempt explicitly so the hold can be checked between sends.
	h := &handler.Handlers{Gateway: handler.NewGatewayHandler(gw, openai, nil, nil, nil, nil, nil, nil, keySvc, nil, nil, nil, nil, cfg, nil), VideoTask: handler.ProvideVideoTaskHandler(videos, nil, canvas, worker)}
	r := gin.New()
	routes.RegisterGatewayRoutes(r, h, middleware.NewAPIKeyAuthMiddleware(keySvc, subSvc, cfg), keySvc, subSvc, nil, nil, nil, cfg)
	request := func(key *service.APIKey, method, path, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Api-Key", key.Key)
		req.Header.Set("Content-Type", "application/json")
		if method == "POST" && path == "/v1/videos" {
			req.Header.Set("Idempotency-Key", "canvas-local-order")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.String()
	}
	catalog := request(owner, "GET", "/v1/models", "", 200)
	require.ElementsMatch(t, []string{model, family + "-balanced", family + "-economy"}, gjson.Get(catalog, "data.#.id").Value())
	require.NotContains(t, catalog, primary)
	require.NotContains(t, catalog, backup)
	require.Equal(t, model, gjson.Get(request(owner, "GET", "/v1/models/"+model, "", 200), "id").String())
	require.NotContains(t, request(ordinary, "GET", "/v1/models", "", 200), model)
	request(ordinary, "GET", "/v1/models/"+model, "", 404)
	body := `{"model":"seedance-2.0-reliable","prompt":"harbor","resolution":"720p","seconds":5,"fallback_enabled":true}`
	request(ordinary, "POST", "/v1/videos/estimate", body, 404)
	estimate := request(owner, "POST", "/v1/videos/estimate", body, 200)
	require.Equal(t, 5., gjson.Get(estimate, "actual_cost_usd").Float())
	quote := gjson.Get(estimate, "quote_id").String()
	require.NotEmpty(t, quote)
	order := strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"quote_id":%q}`, quote)
	// Simulate a live, unconsumed quote issued before sales pricing was required.
	_, err = integrationDB.Exec(`UPDATE canvas_video_quotes SET policy=policy #- '{families,0,sales_pricing}' WHERE id=$1`, quote)
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE channels SET features_config=features_config #- '{canvas_video,families,0,sales_pricing}' WHERE id=$1`, saleChannel.ID)
	require.NoError(t, err)
	request(owner, "POST", "/v1/videos/estimate", body, 400)
	request(owner, "POST", "/v1/videos", order, 400)
	assertUserMoney(t, buyer.ID, balance, 0)
	_, err = integrationDB.Exec(`UPDATE channels SET features_config=jsonb_set(features_config, '{canvas_video,families,0,sales_pricing}', $2::jsonb) WHERE id=$1`, saleChannel.ID, salesPricing)
	require.NoError(t, err)
	estimate = request(owner, "POST", "/v1/videos/estimate", body, 200)
	quote = gjson.Get(estimate, "quote_id").String()
	order = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"quote_id":%q}`, quote)
	request(ordinary, "POST", "/v1/videos", order, 404)
	request(sibling, "POST", "/v1/videos", order, 404)
	assertUserMoney(t, buyer.ID, balance, 0)
	if balance < 5 {
		request(owner, "POST", "/v1/videos", order, 400)
		assertUserMoney(t, buyer.ID, balance, 0)
		return
	}
	if quota < 5 {
		request(owner, "POST", "/v1/videos", order, 429)
		assertUserMoney(t, buyer.ID, balance, 0)
		return
	}
	job := request(owner, "POST", "/v1/videos", order, 202)
	id := gjson.Get(job, "id").String()
	require.True(t, strings.HasPrefix(id, "task_canvas_"), job)
	replay := request(owner, "POST", "/v1/videos", order, 202)
	require.Equal(t, id, gjson.Get(replay, "id").String())
	request(owner, "POST", "/v1/videos", strings.Replace(order, "harbor", "forest", 1), 409)
	assertUserMoney(t, buyer.ID, balance-5, 5)
	require.Zero(t, submitted[0].Load())
	require.Zero(t, submitted[1].Load())
	require.NoError(t, worker.RunOnce(ctx))
	require.EqualValues(t, 1, submitted[0].Load())
	require.Zero(t, submitted[1].Load())
	assertUserMoney(t, buyer.ID, balance-5, 5)
	require.NoError(t, worker.RunOnce(ctx))
	for _, percent := range []int{36, 72} {
		running := request(owner, "GET", "/v1/videos/"+id, "", 200)
		require.Equal(t, "in_progress", gjson.Get(running, "status").String())
		require.EqualValues(t, percent, gjson.Get(running, "progress").Int())
		_, err = integrationDB.Exec(`UPDATE canvas_video_jobs SET next_run_at=now() WHERE id=$1`, id)
		require.NoError(t, err)
		require.NoError(t, worker.RunOnce(ctx))
	}
	require.EqualValues(t, 1, submitted[0].Load())
	require.EqualValues(t, 1, submitted[1].Load())
	assertUserMoney(t, buyer.ID, balance-5, 0)
	var billed int
	var reqID, billedModel string
	var accountID, keyID, groupID, channelID int64
	var charge, sourceCost, quotaUsed float64
	require.NoError(t, integrationDB.QueryRow(`SELECT count(*) FROM usage_logs WHERE user_id=$1`, buyer.ID).Scan(&billed))
	require.Equal(t, 1, billed)
	require.NoError(t, integrationDB.QueryRow(`SELECT l.request_id,l.requested_model,l.account_id,l.api_key_id,l.group_id,l.channel_id,l.actual_cost,l.account_stats_cost,k.quota_used FROM usage_logs l JOIN api_keys k ON k.id=l.api_key_id WHERE l.user_id=$1`, buyer.ID).Scan(&reqID, &billedModel, &accountID, &keyID, &groupID, &channelID, &charge, &sourceCost, &quotaUsed))
	require.Equal(t, service.VideoTaskChargeRequestID(id), reqID)
	require.Equal(t, model, billedModel)
	require.Equal(t, []int64{winner, owner.ID, sale.ID, saleChannel.ID}, []int64{accountID, keyID, groupID, channelID})
	require.Equal(t, []float64{5, .75, 5}, []float64{charge, sourceCost, quotaUsed})
	path := "/v1/videos/" + id
	for _, key := range []*service.APIKey{sibling, ordinary} {
		request(key, "GET", path, "", 404)
		request(key, "GET", path+"/content", "", 404)
	}
	result := request(owner, "GET", path, "", 200)
	require.Equal(t, "completed", gjson.Get(result, "status").String())
	require.EqualValues(t, 100, gjson.Get(result, "progress").Int())
	require.Equal(t, path+"/content", gjson.Get(result, "result_url").String())
	require.NotContains(t, result, "private-winner")
	require.Equal(t, "video-from-"+backup, request(owner, "GET", path+"/content", "", 200))
	require.Empty(t, request(owner, "HEAD", path+"/content", "", 200))
	_, err = integrationDB.Exec(`DELETE FROM user_allowed_groups WHERE user_id=$1 AND group_id=$2`, buyer.ID, sale.ID)
	require.NoError(t, err)
	request(owner, "GET", path+"/content", "", 403)
	require.Zero(t, content[0].Load())
	require.EqualValues(t, 2, content[1].Load())

	// Use the same frozen winner to exercise the historical team-quote lookup.
	rows, _, err := NewTaskLogRepository(integrationDB).List(ctx, pagination.PaginationParams{Page: 1, PageSize: 1}, service.TaskLogFilter{TaskID: id})
	require.NoError(t, err)
	require.Empty(t, rows)
	for _, submitter := range []int64{0, buyer.ID} {
		_, err := worker.TaskLogContent(ctx, submitter, id, nil, http.MethodGet)
		require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	}
	team, _, err := NewTeamRepository(integrationDB).CreateTeamAtomic(ctx, service.TeamCreateInput{OwnerUserID: buyer.ID, Name: "Canvas content", MaxMembers: 2, MaxAPIKeys: 2, MaxOwnedTeams: 2})
	require.NoError(t, err)
	_, err = integrationDB.Exec(`UPDATE canvas_video_quotes SET team_id=$2 WHERE id=$1`, quote, team.ID)
	require.NoError(t, err)
	for _, tc := range []struct {
		submitter    int64
		method, body string
	}{{buyer.ID, http.MethodGet, "video"}, {0, http.MethodHead, ""}} {
		stream, err := worker.TaskLogContent(ctx, tc.submitter, id, http.Header{"Range": {"bytes=0-4"}}, tc.method)
		require.NoError(t, err)
		data, err := io.ReadAll(stream.Body)
		stream.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusPartialContent, stream.StatusCode)
		require.Equal(t, tc.body, string(data))
	}
	for _, wrong := range []int64{-1, ordinaryUser.ID} {
		_, err = worker.TaskLogContent(ctx, wrong, id, nil, http.MethodGet)
		require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	}
	_, err = integrationDB.Exec(`UPDATE canvas_video_attempts SET updated_at=now()-interval '72 hours' WHERE job_id=$1 AND attempt=2`, id)
	require.NoError(t, err)
	_, err = worker.TaskLogContent(ctx, 0, id, nil, http.MethodGet)
	require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	_, err = integrationDB.Exec(`UPDATE canvas_video_jobs SET status='failed',attempt=1 WHERE id=$1`, id)
	require.NoError(t, err)
	_, err = worker.TaskLogContent(ctx, 0, id, nil, http.MethodGet)
	require.ErrorIs(t, err, service.ErrCanvasVideoNotFound)
	require.EqualValues(t, 4, content[1].Load())
}
