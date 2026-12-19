//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/server/routes"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCanvasServiceLifecycle(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Canvas.ServiceKey = "test-service"
	cfg.APIKeyCreate.MaxActivePerUser = 1
	cfg.APIKeyCreate.MaxPerUserPerHour = 1
	cfg.APIKeyAuth.L2TTLSeconds = 60
	u := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	actor := u.ID
	a := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
	b := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString(), Platform: service.PlatformOpenAI})
	teams := NewTeamRepository(integrationDB)
	team, _, err := teams.CreateTeamAtomic(ctx, service.TeamCreateInput{OwnerUserID: actor, Name: "Studio", MaxMembers: 2, MaxAPIKeys: 1, MaxOwnedTeams: 1, TeamPaymentEnabled: true})
	require.NoError(t, err)
	settings := NewSettingRepository(client)
	require.NoError(t, settings.Set(ctx, service.SettingKeyTeamsEnabled, "true"))
	t.Cleanup(func() { _ = settings.Delete(context.Background(), service.SettingKeyTeamsEnabled) })
	ss := service.NewSettingService(settings, cfg)
	repo := NewAPIKeyRepository(client, integrationDB)
	rates := NewUserGroupRateRepository(integrationDB)
	keys := service.NewAPIKeyService(repo, NewUserRepository(client, integrationDB), NewGroupRepository(client, integrationDB), NewUserSubscriptionRepository(client), rates, NewAPIKeyCache(testRedis(t)), cfg)
	keys.SetTeamAuthDependencies(teams, ss)
	canvas := service.NewCanvasService(NewCanvasRepository(client, integrationDB), keys)
	router := gin.New()
	routes.RegisterCanvasServiceRoutes(router.Group("/api/v1"), handler.NewCanvasServiceHandler(canvas), cfg)
	request := func(method, path, body string, status int, reason string) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/canvas/service/"+path, strings.NewReader(body))
		req.Header.Set("X-Canvas-Service-Key", cfg.Canvas.ServiceKey)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, w.Body.String())
		var out struct {
			Code   int
			Reason string
			Data   json.RawMessage
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.Equal(t, reason, out.Reason)
		if status == 200 {
			require.Zero(t, out.Code)
		} else {
			require.Equal(t, status, out.Code)
		}
		return out.Data
	}
	name, external := uuid.NewString(), "studio:test:"+uuid.NewString()
	put := func(target int64, extra string) service.ManagedGroup {
		t.Helper()
		body := fmt.Sprintf(`{"name":%q,"description":"Studio channel","external_key":%q,"target_group_id":%d%s}`, name, external, target, extra)
		var g service.ManagedGroup
		require.NoError(t, json.Unmarshal(request("PUT", "groups", body, 200, ""), &g))
		require.Equal(t, []int64{target}, g.TargetGroupIDs)
		require.Equal(t, 1, g.ActiveTargetCount)
		require.Equal(t, "canvas", g.ManagedBy)
		require.True(t, g.HiddenFromUsers && g.DynamicRateBillingEnabled)
		require.Equal(t, "composite", g.Platform)
		require.Equal(t, "standard", g.SubscriptionType)
		require.Equal(t, &external, g.ExternalKey)
		return g
	}
	g := put(a.ID, "")
	require.Equal(t, "active", g.Status)
	require.Equal(t, g.ID, put(b.ID, "").ID)
	var detail service.ManagedGroup
	require.NoError(t, json.Unmarshal(request("GET", fmt.Sprintf("groups/%d", g.ID), "", 200, ""), &detail))
	require.Equal(t, []int64{b.ID}, detail.TargetGroupIDs)
	var all service.CanvasGroups
	require.NoError(t, json.Unmarshal(request("GET", "groups", "", 200, ""), &all))
	require.Contains(t, all.ManagedGroups, detail)
	require.Contains(t, string(request("GET", "groups", "", 200, "")), a.Name)
	request("GET", fmt.Sprintf("groups/%d", a.ID), "", 404, "GROUP_NOT_FOUND")
	request("PUT", "groups", fmt.Sprintf(`{"name":%q,"external_key":"other","target_group_id":%d}`, name, a.ID), 409, "GROUP_NAME_CONFLICT")
	request("PUT", "groups", fmt.Sprintf(`{"name":"bad","external_key":"bad","target_group_id":%d}`, g.ID), 400, "INVALID_TARGET_GROUP")
	request("PUT", "groups", `{"name":"bad","external_key":"bad","target_group_id":99999999}`, 404, "TARGET_GROUP_NOT_FOUND")

	raw := "sk-" + strings.Repeat("a", 64)
	personal := fmt.Sprintf(`{"user_id":%d,"group_id":%d,"name":"managed","custom_key":%q}`, actor, g.ID, raw)
	payment := fmt.Sprintf(`{"user_id":%d,"team_id":%d,"group_id":%d,"name":"payment"}`, actor, team.ID, g.ID)
	ensure := func(path, body string) service.CanvasKey {
		t.Helper()
		var k service.CanvasKey
		require.NoError(t, json.Unmarshal(request("POST", path+"/ensure", body, 200, ""), &k))
		require.Equal(t, "canvas", k.Source)
		require.Equal(t, &g.ID, k.GroupID)
		return k
	}
	_, err = keys.GetByKey(ctx, raw)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	k := ensure("keys", personal)
	require.Equal(t, raw, k.Key)
	require.Equal(t, k, ensure("keys", strings.Replace(personal, raw, "sk-"+strings.Repeat("b", 64), 1)))
	live, err := keys.GetByKey(ctx, raw)
	require.NoError(t, err)
	require.Equal(t, "canvas", live.Source)
	require.True(t, live.Group.HiddenFromUsers)
	require.Equal(t, &external, live.Group.ExternalKey)
	keyPath := fmt.Sprintf("keys/%d?user_id=%d", k.ID, actor)
	require.Contains(t, string(request("GET", keyPath, "", 200, "")), `"user_active":true`)
	request("GET", keyPath+"0", "", 404, "API_KEY_NOT_FOUND")
	request("GET", fmt.Sprintf("keys/%d", k.ID), "", 400, "INVALID_REQUEST")
	tk := ensure("team-keys", payment)
	require.True(t, strings.HasPrefix(tk.Key, "sk-team-pay.") && strings.HasSuffix(tk.Key, "-t"))
	replay := ensure("team-keys", payment)
	require.Equal(t, tk.ID, replay.ID)
	require.Empty(t, replay.Key)
	teamPath := fmt.Sprintf("team-keys/%d?user_id=%d&team_id=%d", tk.ID, actor, team.ID)
	status := string(request("GET", teamPath, "", 200, ""))
	for _, field := range []string{"team_active", "team_payment_enabled", "member_active", "group_eligible"} {
		require.Contains(t, status, `"`+field+`":true`)
	}
	require.NotContains(t, status, `"key":`)
	request("GET", teamPath+"0", "", 404, "API_KEY_NOT_FOUND")
	request("GET", fmt.Sprintf("keys/%d?user_id=%d", tk.ID, actor), "", 404, "API_KEY_NOT_FOUND")
	rotated := ensure("team-keys", strings.Replace(payment, "}", `,"regenerate":true}`, 1))
	require.Equal(t, tk.ID, rotated.ID)
	require.NotEqual(t, tk.Key, rotated.Key)
	_, err = keys.GetByKey(ctx, tk.Key)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	live, err = keys.GetByKey(ctx, rotated.Key)
	require.NoError(t, err)
	require.Equal(t, "canvas", live.Source)
	require.True(t, live.Group.HiddenFromUsers)

	require.NoError(t, client.User.UpdateOneID(actor).SetRestrictPublicGroups(true).Exec(ctx))
	_, err = integrationDB.ExecContext(ctx, "UPDATE teams SET balance=20 WHERE id=$1", team.ID)
	require.NoError(t, err)
	require.NoError(t, NewUsageBillingRepository(client, integrationDB).CheckTeamBillingAdmission(ctx, live, 1, "", nil))
	require.NoError(t, client.User.UpdateOneID(actor).SetRestrictPublicGroups(false).Exec(ctx))
	require.NoError(t, client.UserAllowedGroup.Create().SetUserID(actor).SetGroupID(g.ID).Exec(ctx))
	profile, err := NewUserRepository(client, integrationDB).GetByID(ctx, actor)
	require.NoError(t, err)
	require.NotContains(t, dto.UserFromService(profile).AllowedGroups, g.ID)
	require.Contains(t, dto.UserFromServiceAdmin(profile).AllowedGroups, g.ID)
	require.NoError(t, rates.SyncUserGroupRates(ctx, actor, map[int64]*float64{g.ID: new(1.1), a.ID: new(1.2)}))
	visible, _, err := keys.GetUserGroupVisibility(ctx, actor)
	require.NoError(t, err)
	require.NotContains(t, visible, g.ID)
	userRates, err := keys.GetUserGroupRates(ctx, actor)
	require.NoError(t, err)
	require.Equal(t, map[int64]float64{a.ID: 1.2}, userRates)
	available, err := keys.GetAvailableGroups(ctx, actor)
	require.NoError(t, err)
	for _, group := range available {
		require.NotEqual(t, g.ID, group.ID)
	}

	page := pagination.PaginationParams{Page: 1, PageSize: 20}
	userKey, err := keys.Create(ctx, actor, service.CreateAPIKeyRequest{Name: "normal", GroupID: &a.ID})
	require.NoError(t, err)
	request("GET", fmt.Sprintf("keys/%d?user_id=%d", userKey.ID, actor), "", 404, "API_KEY_NOT_FOUND")
	_, err = keys.Create(ctx, actor, service.CreateAPIKeyRequest{Name: "extra"})
	require.ErrorIs(t, err, service.ErrAPIKeyCountExceeded)
	cfg.APIKeyCreate.MaxActivePerUser = 0
	_, err = keys.Create(ctx, actor, service.CreateAPIKeyRequest{Name: "extra"})
	require.ErrorIs(t, err, service.ErrAPIKeyCreateLimited)
	_, err = keys.Create(ctx, actor, service.CreateAPIKeyRequest{Name: "forbidden", GroupID: &g.ID})
	require.ErrorIs(t, err, service.ErrGroupNotAllowed)
	_, err = keys.Update(ctx, userKey.ID, actor, service.UpdateAPIKeyRequest{GroupID: &g.ID})
	require.ErrorIs(t, err, service.ErrGroupNotAllowed)
	_, err = keys.GetByID(ctx, k.ID)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	_, err = keys.Update(ctx, k.ID, actor, service.UpdateAPIKeyRequest{Name: new("rename")})
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	require.ErrorIs(t, keys.Delete(ctx, k.ID, actor), service.ErrAPIKeyNotFound)
	list, p, err := keys.List(ctx, actor, page, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.EqualValues(t, 1, p.Total)
	require.Equal(t, userKey.ID, list[0].ID)
	_, p, err = repo.ListByUserID(ctx, actor, page, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.EqualValues(t, 2, p.Total)

	teamKeys := service.NewTeamAPIKeyService(keys, service.NewTeamService(teams, nil, nil, ss))
	normal, err := teamKeys.Create(ctx, team.ID, actor, service.CreateAPIKeyRequest{Name: "normal", GroupID: &a.ID})
	require.NoError(t, err)
	_, err = teamKeys.Create(ctx, team.ID, actor, service.CreateAPIKeyRequest{Name: "extra", GroupID: &a.ID})
	require.ErrorIs(t, err, service.ErrTeamAPIKeyLimitReached)
	_, err = teamKeys.Create(ctx, team.ID, actor, service.CreateAPIKeyRequest{Name: "bad", GroupID: &g.ID})
	require.ErrorIs(t, err, service.ErrGroupNotAllowed)
	_, err = teamKeys.Update(ctx, team.ID, normal.ID, actor, service.UpdateAPIKeyRequest{GroupID: &g.ID}, false)
	require.ErrorIs(t, err, service.ErrGroupNotAllowed)
	_, err = teamKeys.Update(ctx, team.ID, tk.ID, actor, service.UpdateAPIKeyRequest{}, true)
	require.ErrorIs(t, err, service.ErrAPIKeyNotFound)
	require.ErrorIs(t, teamKeys.Delete(ctx, team.ID, tk.ID, actor), service.ErrAPIKeyNotFound)
	list, p, err = teamKeys.List(ctx, team.ID, actor, page, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.EqualValues(t, 1, p.Total)
	require.Equal(t, normal.ID, list[0].ID)
	usage := service.NewUsageService(NewUsageLogRepository(client, integrationDB), nil, client, nil)
	require.ErrorIs(t, usage.ValidateUserFilters(ctx, g.ID, 0), service.ErrGroupNotAllowed)
	require.ErrorIs(t, usage.ValidateUserFilters(ctx, 0, tk.ID), service.ErrAPIKeyNotFound)
	require.NoError(t, usage.ValidateUserFilters(ctx, a.ID, normal.ID))
	cfg.APIKeyCreate.MaxActivePerUser = 1
	extra := strings.Replace(strings.Replace(personal, "managed", "second", 1), raw, "sk-"+strings.Repeat("c", 64), 1)
	require.NotEqual(t, k.ID, ensure("keys", extra).ID)
	require.NotEqual(t, tk.ID, ensure("team-keys", strings.Replace(payment, "payment", "second", 1)).ID)
	testCanvasUserEndpoints(t, keys, teamKeys, service.NewTeamService(teams, nil, nil, ss), usage, actor, team.ID, g.ID, k.ID, tk.ID, userKey.ID, normal.ID)

	outsider := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	request("POST", "team-keys/ensure", strings.Replace(payment, fmt.Sprintf(`"user_id":%d`, actor), fmt.Sprintf(`"user_id":%d`, outsider.ID), 1), 403, "TEAM_NOT_MEMBER")
	request("POST", "keys/ensure", strings.Replace(personal, fmt.Sprintf(`"group_id":%d`, g.ID), fmt.Sprintf(`"group_id":%d`, a.ID), 1), 403, "GROUP_NOT_ALLOWED")
	request("POST", "keys/ensure", strings.Replace(personal, fmt.Sprintf(`"user_id":%d`, actor), `"user_id":99999999`, 1), 404, "USER_NOT_FOUND")
	_, err = integrationDB.ExecContext(ctx, "UPDATE teams SET status='disabled' WHERE id=$1", team.ID)
	require.NoError(t, err)
	request("POST", "team-keys/ensure", payment, 403, "TEAM_DISABLED")
	require.Contains(t, string(request("GET", teamPath, "", 200, "")), `"team_active":false`)
	_, err = integrationDB.ExecContext(ctx, "UPDATE teams SET status='active',team_payment_enabled=false WHERE id=$1", team.ID)
	require.NoError(t, err)
	request("POST", "team-keys/ensure", payment, 403, "TEAM_PAYMENT_DISABLED")
	require.Contains(t, string(request("GET", teamPath, "", 200, "")), `"team_payment_enabled":false`)
	_, err = integrationDB.ExecContext(ctx, "UPDATE teams SET team_payment_enabled=true WHERE id=$1", team.ID)
	require.NoError(t, err)
	require.NoError(t, client.User.UpdateOneID(actor).SetStatus("disabled").Exec(ctx))
	request("POST", "keys/ensure", personal, 403, "USER_INACTIVE")
	require.Contains(t, string(request("GET", keyPath, "", 200, "")), `"user_active":false`)
	require.NoError(t, client.User.UpdateOneID(actor).SetStatus("active").Exec(ctx))

	require.Equal(t, "inactive", put(a.ID, `,"enabled":false`).Status)
	require.Equal(t, "inactive", put(a.ID, "").Status)
	live, err = keys.GetByKey(ctx, raw)
	require.NoError(t, err)
	require.Equal(t, "inactive", live.Group.Status)
	request("POST", "keys/ensure", personal, 403, "GROUP_DISABLED")
	request("POST", "team-keys/ensure", payment, 403, "GROUP_DISABLED")
	for _, credential := range []string{raw, rotated.Key} {
		gateway := gin.New()
		gateway.Use(gin.HandlerFunc(middleware.NewAPIKeyAuthMiddleware(keys, nil, cfg)))
		gateway.Any("/v1/videos/:request_id", func(c *gin.Context) { c.Status(200) })
		for method, want := range map[string]int{"GET": 200, "POST": 403} {
			req := httptest.NewRequest(method, "/v1/videos/task_1", nil)
			req.Header.Set("X-API-Key", credential)
			w := httptest.NewRecorder()
			gateway.ServeHTTP(w, req)
			require.Equal(t, want, w.Code, w.Body.String())
		}
	}
	_, err = integrationDB.ExecContext(ctx, "UPDATE api_keys SET deleted_at=NOW() WHERE id IN ($1,$2)", k.ID, tk.ID)
	require.NoError(t, err)
	request("GET", keyPath, "", 404, "API_KEY_NOT_FOUND")
	request("GET", teamPath, "", 404, "API_KEY_NOT_FOUND")
	_, err = integrationDB.ExecContext(ctx, "UPDATE groups SET deleted_at=NOW() WHERE id=$1", g.ID)
	require.NoError(t, err)
	request("GET", fmt.Sprintf("groups/%d", g.ID), "", 404, "GROUP_NOT_FOUND")
	name = strings.Repeat("名", 100)
	require.NotEqual(t, g.ID, put(a.ID, "").ID)
}

func TestCanvasConcurrentEnsure(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	u := mustCreateUser(t, client, &service.User{Email: uuid.NewString() + "@example.test"})
	a := mustCreateGroup(t, client, &service.Group{Name: uuid.NewString()})
	keys := service.NewAPIKeyService(NewAPIKeyRepository(client, integrationDB), nil, nil, nil, nil, nil, &config.Config{})
	svc := service.NewCanvasService(NewCanvasRepository(client, integrationDB), keys)
	input := service.CanvasGroupInput{ExternalKey: uuid.NewString(), Name: uuid.NewString(), TargetGroupID: a.ID}
	var wg sync.WaitGroup
	ids := make([]int64, 6)
	for i := range ids {
		wg.Go(func() {
			g, err := svc.UpsertGroup(ctx, input)
			if err != nil {
				t.Error(err)
				return
			}
			k, err := svc.EnsureKey(ctx, service.CanvasKeyInput{UserID: u.ID, GroupID: g.ID, Name: "race", CustomKey: fmt.Sprintf("sk-%064x", i+1)}, false)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = k.ID
		})
	}
	wg.Wait()
	require.Positive(t, ids[0])
	for _, id := range ids {
		require.Equal(t, ids[0], id)
	}
}

func testCanvasUserEndpoints(t *testing.T, keys *service.APIKeyService, teamKeys *service.TeamAPIKeyService, teams *service.TeamService, usage *service.UsageService, actor, teamID, gid, kid, tkid, regular, regularTeam int64) {
	t.Helper()
	h := handler.NewAPIKeyHandler(keys)
	th := handler.NewTeamHandler(teams, usage, nil, nil, nil)
	kh := handler.NewTeamAPIKeyHandler(teamKeys, th)
	u := handler.NewUsageHandler(usage, keys, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: actor}) })
	r.POST("/keys", h.Create)
	r.GET("/keys/:id", h.GetByID)
	r.PUT("/keys/:id", h.Update)
	r.DELETE("/keys/:id", h.Delete)
	r.POST("/teams/:id/api-keys", kh.Create)
	r.PUT("/teams/:id/api-keys/:key_id", kh.Update)
	r.DELETE("/teams/:id/api-keys/:key_id", kh.Delete)
	r.GET("/usage", u.List)
	r.GET("/teams/:id/usage", th.GetTeamUsage)
	team := fmt.Sprintf("/teams/%d", teamID)
	personal := fmt.Sprintf("/keys/%d", kid)
	payment := fmt.Sprintf("%s/api-keys/%d", team, tkid)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"POST", "/keys", 403}, {"PUT", fmt.Sprintf("/keys/%d", regular), 403},
		{"POST", team + "/api-keys", 403}, {"PUT", fmt.Sprintf("%s/api-keys/%d", team, regularTeam), 403},
		{"GET", personal, 404}, {"PUT", personal, 404}, {"DELETE", personal, 404},
		{"PUT", payment, 404}, {"DELETE", payment, 404},
		{"GET", fmt.Sprintf("/usage?group_id=%d", gid), 403}, {"GET", fmt.Sprintf("/usage?api_key_id=%d", kid), 404},
		{"GET", fmt.Sprintf("%s/usage?group_id=%d", team, gid), 403}, {"GET", fmt.Sprintf("%s/usage?api_key_id=%d", team, tkid), 404},
	} {
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"name":"try","purpose":"team_payment","group_id":%d}`, gid)
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(body)))
		require.Equal(t, tc.status, w.Code, "%s %s %s", tc.method, tc.path, w.Body.String())
		if tc.status == 403 {
			require.Contains(t, w.Body.String(), "GROUP_NOT_ALLOWED")
		}
	}
}

func TestCanvasUsageHistory(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	f := newVideoSettlementFixture(t, false, true)
	require.NoError(t, client.Group.UpdateOneID(f.groupID).SetHiddenFromUsers(true).SetName("private-"+uuid.NewString()).Exec(ctx))
	require.NoError(t, client.APIKey.UpdateOneID(f.apiKeyID).SetSource("canvas").SetName("private-key").Exec(ctx))
	_, err := integrationDB.ExecContext(ctx, "UPDATE usage_logs SET group_id=$1,actual_cost=3.25,total_cost=4.75 WHERE id=$2", f.groupID, f.usageLogID)
	require.NoError(t, err)
	usage := service.NewUsageService(NewUsageLogRepository(client, integrationDB), nil, client, nil)
	h := handler.NewUsageHandler(usage, nil, nil, nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: f.userID})
	})
	r.GET("/usage", h.List)
	r.GET("/usage/:id", h.GetByID)
	r.GET("/snapshot", h.DashboardSnapshotV2)
	for _, path := range []string{"/usage", fmt.Sprintf("/usage/%d", f.usageLogID), "/snapshot?include_group_stats=true&include_trend=false&include_model_stats=false&start_date=2020-01-01&end_date=2099-01-01"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		require.Equal(t, 200, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "Studio")
		require.NotContains(t, w.Body.String(), "private-")
		require.Contains(t, w.Body.String(), "3.25")
		require.Contains(t, w.Body.String(), "4.75")
	}
}
