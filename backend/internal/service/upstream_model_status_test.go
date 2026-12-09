//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestUpstreamModelStatusService_SyncAndLookup(t *testing.T) {
	var gotAuth, gotUser string
	handle := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/dashboard/success_rate":
			gotAuth, gotUser = r.Header.Get("Authorization"), r.Header.Get("New-Api-User")
			switch r.URL.Query().Get("category") {
			case "video":
				_, _ = w.Write([]byte(`{"success":true,"data":{"window_minutes":1440,"rows":[
				 {"model":"up-vid","success_rate":90,"buckets":[{"has_data":true}]},
				 {"model":"up-req","success_rate":10,"buckets":[{"has_data":true}]}]}}`))
			case "image":
				_, _ = w.Write([]byte(`{"success":true,"data":{"window_minutes":1440,"rows":[
				 {"model":"up-req","success_rate":95,"buckets":[{"has_data":true},{"has_data":true}]}]}}`))
			default:
				_, _ = w.Write([]byte(`{"success":true,"data":{"rows":[]}}`))
			}
		default:
			http.NotFound(w, r)
		}
	})

	const host = "aicost.me"
	svc := newUpstreamModelStatusService(config.UpstreamStatusConfig{
		Aicost: config.UpstreamStatusSiteConfig{BaseURL: "https://www.aicost.me", AccessToken: "tok", UserID: 7},
	}, nil, nil, nil)
	svc.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handle.ServeHTTP(w, req)
		return w.Result(), nil
	})}
	svc.fetchAll(context.Background(), time.Now())
	require.Equal(t, "tok", gotAuth)
	require.Equal(t, "7", gotUser)

	video := svc.lookup(upstreamModelRef{Host: host, Model: "UP-VID", Mode: BillingModeVideo})
	require.NotNil(t, video)
	require.Equal(t, UpstreamStatusOK, video.Level)
	perReq := svc.lookup(upstreamModelRef{Host: host, Model: "up-req", Mode: BillingModePerRequest})
	require.InDelta(t, 95, *perReq.SuccessRate, 1e-9, "按次模型取 video/image 中数据桶更多的一条")
	require.Nil(t, svc.lookup(upstreamModelRef{Host: host, Model: "up-vid", Mode: BillingModeImage}))
	require.Nil(t, svc.lookup(upstreamModelRef{Host: "other.example", Model: "up-vid", Mode: BillingModeVideo}))
	staleImage := svc.records[host]["image|up-req"]
	staleImage.UpdatedAt = time.Now().Add(-3 * time.Hour)
	svc.records[host]["image|up-req"] = staleImage
	perReq = svc.lookup(upstreamModelRef{Host: host, Model: "up-req", Mode: BillingModePerRequest})
	require.NotNil(t, perReq)
	require.InDelta(t, 10, *perReq.SuccessRate, 1e-9, "样本更多的类别过期时，仍使用新鲜的另一类别")

	// 同步失败保留上次的值和原更新时间，不把上游故障变成模型 0% 或新鲜样本。
	svc.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
	})
	svc.fetchAll(context.Background(), time.Now().Add(time.Minute))
	require.Equal(t, video, svc.lookup(upstreamModelRef{Host: host, Model: "UP-VID", Mode: BillingModeVideo}))
}

func TestUpstreamModelStatusService_ThreeSitesKeepCredentialsAndHistorySeparate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := newUpstreamModelStatusService(config.UpstreamStatusConfig{
		Aicost:   config.UpstreamStatusSiteConfig{BaseURL: "https://www.aicost.me", AccessToken: "fixture-a", UserID: 7},
		MegaAI:   config.UpstreamStatusSiteConfig{BaseURL: "https://newapi.megaviews.top"},
		Cangyuan: config.UpstreamStatusSiteConfig{BaseURL: "https://ai.cangyuansuanli.cn", AccessToken: "fixture-c", UserID: 8},
	}, nil, nil, nil)
	calls := 0
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		var body, auth, uid string
		switch req.URL.Host + req.URL.Path {
		case "www.aicost.me/api/dashboard/success_rate":
			auth, uid = "fixture-a", "7"
			body = `{"success":true,"data":{"window_minutes":1440,"rows":[{"model":"shared-name","success_rate":90,"buckets":[{"start":1799996400,"has_data":true,"success_rate":90}]}]}}`
		case "newapi.megaviews.top/api/pricing/model_status":
			body = `{"success":true,"data":{"window_hours":12,"models":{"shared-name":{"status":"outage","has_valid_data":true,"success_rate":0,"hourly":[{"timestamp":1799996400,"has_data":true,"has_valid_data":true,"collection_complete":true,"status":"outage","success_rate":0}]}}}}`
		case "ai.cangyuansuanli.cn/api/pricing/video-history":
			body = `{"data":{"ready":true,"models":{"shared-name":{"tasks":[{"submit_time":1799996400,"finish_time":1799996582,"status":"SUCCESS"}]}}}}`
		case "ai.cangyuansuanli.cn/api/channel-monitors":
			auth, uid = "fixture-c", "8"
			body = `{"success":true,"data":{"health":[{"kind":"model","name":"shared-name","health_status":"available","evidence_state":"fresh"}]}}`
		default:
			t.Fatalf("请求了未预期的状态端点：%s", req.URL.Path)
		}
		require.Equal(t, auth, req.Header.Get("Authorization"))
		require.Equal(t, uid, req.Header.Get("New-Api-User"))
		w := httptest.NewRecorder()
		_, _ = w.WriteString(body)
		return w.Result(), nil
	})}
	s.fetchAll(t.Context(), now)
	require.Equal(t, 6, calls)
	for _, want := range []struct{ host, key, kind, state string }{
		{"aicost.me", "image|shared-name", "hourly", "ok"},
		{"megaviews.top", "shared-name", "hourly", "down"},
		{"cangyuansuanli.cn", "shared-name", "tasks", "ok"},
	} {
		r := s.records[want.host][want.key]
		require.NotNil(t, r.History, want.host)
		require.Equal(t, want.kind, r.History.Kind)
		require.Equal(t, []string{want.state}, r.History.States)
	}
}

func TestUpstreamModelStatusService_Origin(t *testing.T) {
	s := &UpstreamModelStatusService{}
	hosts := []string{"www.aicost.me"}
	for _, raw := range []string{"http://www.aicost.me", "https://other.example", "https://www.aicost.me:8443", "https://user@www.aicost.me", "https://www.aicost.me/path", "https://www.aicost.me/?token=secret"} {
		_, err := s.validateOrigin(raw, hosts)
		require.Error(t, err, raw)
		require.NotContains(t, err.Error(), "secret")
	}
	s.allowlist.Enabled = true
	_, err := s.validateOrigin("https://www.aicost.me", hosts)
	require.Error(t, err, "站点受信不等于管理员已允许")
	s.allowlist.UpstreamHosts = []string{"*.aicost.me"}
	base, err := s.validateOrigin("https://www.aicost.me/", hosts)
	require.NoError(t, err)
	require.Equal(t, "https://www.aicost.me", base)
}

func TestUpstreamModelStatusService_RebuildUsesEffectivePricing(t *testing.T) {
	ch := plazaPricedChannel(1, "ch", []int64{19, 41}, PlatformOpenAI, "public")
	group := Group{ID: 19, Status: StatusActive, Platform: PlatformOpenAI, ModelPricing: []ChannelModelPricing{{Models: []string{"public"}, BillingMode: BillingModeImage}}}
	channels := &ChannelService{groupRepo: &stubGroupRepoForAvailable{activeGroups: []Group{group, {ID: 41, Platform: PlatformComposite}}}}
	channels.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{19: PlatformOpenAI, 41: PlatformComposite}))
	svc := newUpstreamModelStatusService(config.UpstreamStatusConfig{}, channels, &tokenRefreshCandidateRepo{accounts: []Account{{
		GroupIDs: []int64{19}, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Extra: map[string]any{"openai_passthrough": true},
		Credentials: map[string]any{"base_url": "https://www.aicost.me", "model_mapping": map[string]any{"public": "upstream"}},
	}}}, compositeTargetRepoStub{targets: []CompositeGroupTarget{{Enabled: true, CompositeGroupID: 41, TargetGroupID: 19, TargetGroup: &group}}})
	svc.routes = compositeRouteRepoStub{}
	now := time.Now()
	svc.records["aicost.me"] = map[string]upstreamStatusRecord{
		"image|upstream":    {UpstreamModelStatus: UpstreamModelStatus{Level: UpstreamStatusOK, UpdatedAt: now}},
		"language|upstream": {UpstreamModelStatus: UpstreamModelStatus{Level: UpstreamStatusDown, UpdatedAt: now}},
	}
	svc.rebuild(context.Background())
	for _, gid := range []int64{19, 41} {
		got := svc.StatusFor(gid, PlatformOpenAI, "public")
		require.NotNil(t, got)
		require.Equal(t, UpstreamStatusOK, got.Level, "按分组覆盖的图片类别查找，不取同名文本记录")
	}
}

func TestUpstreamModelStatusService_MegaLegacyRoute(t *testing.T) {
	const public = "agmg-seedance-2.5-age"
	group := Group{ID: 19, Status: StatusActive, Platform: PlatformOpenAI}
	ch := plazaPricedChannel(1, "video", []int64{group.ID}, PlatformOpenAI, public)
	ch.ModelPricing[0].BillingMode = BillingModePerRequest
	channels := &ChannelService{groupRepo: &stubGroupRepoForAvailable{activeGroups: []Group{group}}}
	channels.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{group.ID: PlatformOpenAI}))
	accounts := &tokenRefreshCandidateRepo{accounts: []Account{{
		GroupIDs: []int64{group.ID}, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"base_url": "https://newapi.megabyai.cc/v1", "model_mapping": map[string]any{public: "T2-seedance-2.5"}},
	}}}
	s := newUpstreamModelStatusService(config.UpstreamStatusConfig{}, channels, accounts, nil)
	rows, err := parseMegaStatus([]byte(`{"success":true,"data":{"window_hours":12,"models":{"T2-seedance-2.5":{"status":"outage","has_valid_data":true,"collection_complete":true,"success_rate":0}}}}`), time.Now())
	require.NoError(t, err)
	require.False(t, s.hasRecords())
	s.records["megaviews.top"] = rows
	require.True(t, s.hasRecords())
	require.Equal(t, 1, s.rebuild(t.Context()), "返回匹配到状态的模型数，供零匹配补跑判断")
	got := s.StatusFor(group.ID, PlatformOpenAI, public)
	require.NotNil(t, got, "Mega 的旧 API 域名必须关联同一份状态快照")
	require.Equal(t, UpstreamStatusDown, got.Level)
	require.NotNil(t, got.SuccessRate)
	require.Zero(t, *got.SuccessRate)

	accounts.accounts[0].Credentials["base_url"] = "https://unrelated.megabyai.cc/v1"
	require.Zero(t, s.rebuild(t.Context()))
	require.Nil(t, s.StatusFor(group.ID, PlatformOpenAI, public), "未核实的同域主机不能借用 Mega 快照")
}

func TestUpstreamModelStatusService_StatusFor(t *testing.T) {
	fresh := &UpstreamModelStatus{Level: UpstreamStatusOK, UpdatedAt: time.Now()}
	stale := &UpstreamModelStatus{Level: UpstreamStatusOK, UpdatedAt: time.Now().Add(-3 * time.Hour)}
	svc := newUpstreamModelStatusService(config.UpstreamStatusConfig{}, nil, nil, nil)
	svc.view.Store(&upstreamStatusView{
		byModel: map[upstreamStatusKey][]UpstreamModelStatus{
			{19, PlatformOpenAI, "vid"}:     {*fresh},
			{19, PlatformOpenAI, "stale"}:   {*stale},
			{19, PlatformOpenAI, "mixed"}:   {*stale, *fresh},
			{19, PlatformOpenAI, "expired"}: {{Level: UpstreamStatusOK, UpdatedAt: time.Now(), expiresAt: time.Now().Add(-time.Minute)}},
		},
		compositeTargets: map[int64][]int64{41: {28, 19}},
	})
	require.Equal(t, fresh, svc.StatusFor(19, PlatformOpenAI, "vid"))
	require.Nil(t, svc.StatusFor(19, PlatformOpenAI, "stale"), "超过 2 小时丢弃")
	require.Equal(t, fresh, svc.StatusFor(41, PlatformOpenAI, "vid"), "聚合分组回落到目标分组")
	require.Equal(t, fresh, svc.StatusFor(41, PlatformOpenAI, "MiXeD"), "过期来源不应压掉新鲜来源")
	require.Nil(t, svc.StatusFor(19, PlatformOpenAI, "expired"), "尊重上游声明的更短有效期")
	require.Nil(t, svc.StatusFor(41, PlatformGemini, "vid"))
	var nilSvc *UpstreamModelStatusService
	require.Nil(t, nilSvc.StatusFor(19, PlatformOpenAI, "vid"))
	nilSvc.Stop()
}

// 沧元访问令牌失效（接口 200 + success:false）时，仍用匿名可读的视频历史，不把整站状态清空。
func TestUpstreamModelStatusService_CangyuanBadTokenKeepsVideoHistory(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := newUpstreamModelStatusService(config.UpstreamStatusConfig{
		Cangyuan: config.UpstreamStatusSiteConfig{BaseURL: "https://ai.cangyuansuanli.cn", AccessToken: "expired", UserID: 8},
	}, nil, nil, nil)
	s.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch req.URL.Path {
		case "/api/pricing/video-history":
			task := `{"submit_time":1799996400,"finish_time":1799996582,"status":"SUCCESS"}`
			_, _ = w.WriteString(`{"data":{"ready":true,"models":{"vid":{"tasks":[` + strings.Repeat(task+",", 4) + task + `]}}}}`)
		case "/api/channel-monitors":
			_, _ = w.WriteString(`{"success":false,"message":"Unauthorized, invalid access token"}`)
		}
		return w.Result(), nil
	})}
	s.fetchAll(t.Context(), now)
	rec, ok := s.records["cangyuansuanli.cn"]["vid"]
	require.True(t, ok)
	require.Equal(t, "tasks", rec.History.Kind)
}
