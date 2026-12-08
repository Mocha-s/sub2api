//go:build unit

package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseAicostStatus(t *testing.T) {
	now := time.Unix(1795716171, 0)
	body := []byte(`{"success":true,"data":{"category":"video","updated_at":1795712571,"window_minutes":1440,"rows":[
	 {"model":"Seedance2.0-900-3","success_rate":58.7,"average_completion_seconds":320.3,"buckets":[
	   {"start":1795708800,"has_data":true,"success_rate":0},
	   {"start":1795698000,"has_data":true,"success_rate":80},
	   {"start":1795705200,"has_data":false,"success_rate":0},
	   {"start":1795701600,"has_data":true,"success_rate":60},
	   {"start":1795723200,"has_data":false}]},
	 {"model":"good","success_rate":92.1,"average_completion_seconds":null,"buckets":[{"has_data":true}]},
	 {"model":"mid","success_rate":74.3,"buckets":[{"has_data":true}]},
	 {"model":"empty","success_rate":0,"buckets":[{"has_data":false}]}]}}`)
	got, err := parseAicostStatus("video", body, now)
	require.NoError(t, err)
	require.Len(t, got, 3, "没有带数据桶的模型不产生记录")
	r := got["video|seedance2.0-900-3"]
	require.Equal(t, UpstreamStatusDown, r.Level)
	require.InDelta(t, 58.7, *r.SuccessRate, 1e-9)
	require.InDelta(t, 320.3, *r.CompletionSeconds, 1e-9)
	require.Equal(t, 1440, r.WindowMinutes)
	require.Equal(t, 3, r.samples)
	require.Equal(t, "mean", r.CompletionStatistic)
	require.Equal(t, &UpstreamStatusHistory{"hourly", []string{"ok", "degraded", "unknown", "down"}}, r.History)
	require.Nil(t, got["video|good"].History, "legacy has_data alone has no time or outcome")
	require.Equal(t, now.Add(-time.Hour).Unix(), r.UpdatedAt.Unix(), "反复读取同一份快照不能延长有效期")
	require.Equal(t, UpstreamStatusOK, got["video|good"].Level)
	require.Nil(t, got["video|good"].CompletionSeconds)
	require.Equal(t, UpstreamStatusDegraded, got["video|mid"].Level)

	_, err = parseAicostStatus("video", []byte(`{"success":false,"message":"nope"}`), now)
	require.Error(t, err)
}

func TestParseAicostLatestBuckets(t *testing.T) {
	var buckets []string
	for h := 24; h > 0; h-- {
		rate := 100
		if h == 5 || h == 24 {
			rate = 0
		}
		buckets = append(buckets, fmt.Sprintf(`{"start":%d,"has_data":true,"success_rate":%d}`, 3600*h, rate))
	}
	got, err := parseAicostStatus("image", []byte(`{"success":true,"data":{"rows":[{"model":"img","success_rate":90,"buckets":[`+strings.Join(buckets, ",")+`]}]}}`), time.Unix(24*3600, 0))
	require.NoError(t, err)
	h := got["image|img"].History
	require.NotNil(t, h)
	require.Len(t, h.States, 20)
	require.Equal(t, "down", h.States[0])
	require.Equal(t, "down", h.States[19])
}

func TestParseMegaStatus(t *testing.T) {
	now := time.Unix(1795716200, 0)
	body := []byte(`{"success":true,"data":{"window_hours":12,"models":{
	 "T5-Seedance-2.5":{"status":"operational","success_rate":0.9415,"has_valid_data":true,"avg_use_time_seconds":723.8,"hourly":[
	   {"timestamp":1795712400,"has_data":true,"status":"outage","success_rate":0},
	   {"timestamp":1795701600,"has_data":false,"status":"no_data","success_rate":0},
	   {"timestamp":1795687200,"has_data":true,"status":"operational","success_rate":0.75},
	   {"timestamp":1795690800,"has_data":true,"status":"excluded","has_valid_data":false,"success_rate":0},
	   {"timestamp":1795694400,"has_data":true,"status":"outage","collection_complete":false},
	   {"timestamp":1795705200,"has_data":true,"success_rate":0.6},
	   {"timestamp":1795698000,"has_data":true,"status":"degraded","success_rate":0.7}]},
	 "claude-opus-5-5":{"status":"degraded","success_rate":0.73,"has_valid_data":true,"avg_use_time_seconds":0},
	 "T1-wan-3.0":{"status":"outage","success_rate":0.2,"has_valid_data":true,"avg_use_time_seconds":310},
	 "partial":{"status":"operational","success_rate":1,"has_valid_data":true,"collection_complete":false},
	 "nodata":{"status":"no_data","success_rate":0,"has_valid_data":false}}}}`)
	got, err := parseMegaStatus(body, now)
	require.NoError(t, err)
	require.Len(t, got, 3)
	r := got["t5-seedance-2.5"]
	require.Equal(t, UpstreamStatusOK, r.Level)
	require.InDelta(t, 94.15, *r.SuccessRate, 1e-9)
	require.Equal(t, 720, r.WindowMinutes)
	require.Equal(t, &UpstreamStatusHistory{"hourly", []string{"ok", "unknown", "unknown", "degraded", "unknown", "degraded", "down"}}, r.History)
	require.Equal(t, "mean", r.CompletionStatistic)
	require.Empty(t, got["claude-opus-5-5"].CompletionStatistic)
	require.Equal(t, UpstreamStatusDegraded, got["claude-opus-5-5"].Level)
	require.Nil(t, got["claude-opus-5-5"].CompletionSeconds, "耗时 0 视为缺失")
	require.Equal(t, UpstreamStatusDown, got["t1-wan-3.0"].Level)
}

func TestParseCangyuanStatus(t *testing.T) {
	now := time.Unix(1795734352, 0)
	recent := now.Unix() - 3600
	old := now.Unix() - 8*24*3600
	monitors := []byte(`{"success":true,"data":{"health":[
	 {"kind":"model","name":"Omni-Fast","health_status":"available","evidence_state":"carried","pace":{"ms":76000}},
	 {"kind":"model","name":"img","health_status":"degraded","evidence_state":"fresh","pace":{"kind":"generation","statistic":"p50","ms":12500},
	  "timeline":{"started_at":1795730400,"ended_at":1795732800,"bucket_seconds":600,"statuses":["available","unknown","unavailable","degraded"]}},
	 {"kind":"model","name":"few-monitored","health_status":"available","evidence_state":"fresh","pace":{"kind":"generation","statistic":"average","ms":48000}},
	 {"kind":"model","name":"dead","health_status":"unavailable","evidence_state":"carried"},
	 {"kind":"model","name":"unk","health_status":"unknown","evidence_state":"none"},
	 {"kind":"group","name":"VIDEO","health_status":"available","evidence_state":"fresh"}]}}`)
	tasks := func(ok, fail int, ts int64) string {
		s := ""
		for i := 0; i < ok+fail; i++ {
			st := "SUCCESS"
			if i >= ok {
				st = "FAILURE"
			}
			if s != "" {
				s += ","
			}
			s += fmt.Sprintf(`{"status":%q,"submit_time":%d}`, st, ts)
		}
		return "[" + s + "]"
	}
	history := []byte(`{"data":{"ready":true,"models":{
	 "omni-fast":{"tasks":` + tasks(4, 1, recent) + `},
	 "unk":{"tasks":` + tasks(5, 0, recent) + `},
	 "few":{"tasks":` + tasks(4, 0, recent) + `},
	 "few-monitored":{"tasks":` + tasks(2, 1, recent) + `},
	 "stale":{"tasks":` + tasks(9, 1, old) + `},
	 "twodays":{"tasks":` + tasks(5, 0, now.Unix()-48*3600) + `},
	 "zero":{"tasks":` + tasks(0, 5, recent) + `},
	 "onlyhist":{"tasks":` + tasks(3, 2, recent) + `}}}}`)

	got, err := parseCangyuanStatus(monitors, history, now)
	require.NoError(t, err)
	r := got["omni-fast"]
	require.Equal(t, UpstreamStatusOK, r.Level, "档位取 monitors")
	require.InDelta(t, 80, *r.SuccessRate, 1e-9)
	require.InDelta(t, 76, *r.CompletionSeconds, 1e-9)
	require.Equal(t, "typical", r.CompletionStatistic)
	require.Equal(t, UpstreamStatusDegraded, got["img"].Level)
	require.Nil(t, got["img"].SuccessRate)
	require.Equal(t, &UpstreamStatusHistory{"health", []string{"ok", "unknown", "down", "degraded"}}, got["img"].History)
	require.Equal(t, "p50", got["img"].CompletionStatistic)
	require.Equal(t, 12.5, *got["img"].CompletionSeconds)
	sparse := got["few-monitored"]
	require.Equal(t, &UpstreamStatusHistory{"tasks", []string{"ok", "ok", "down"}}, sparse.History)
	require.Nil(t, sparse.SuccessRate, "monitor can supply a level without qualifying the sparse task sample")
	require.Equal(t, "mean", sparse.CompletionStatistic)
	require.Equal(t, UpstreamStatusDown, got["dead"].Level)
	require.NotContains(t, got, "unk")
	require.NotContains(t, got, "video", "group 条目忽略")
	require.NotContains(t, got, "few", "不足 5 单且无 monitors")
	require.NotContains(t, got, "stale", "超出 7 天")
	require.Len(t, got["twodays"].History.States, 5, "7 天内的低频任务不应被 24 小时截断")
	require.Equal(t, UpstreamStatusDegraded, got["onlyhist"].Level, "无 monitors 时按阈值定档: 60%")

	// 无令牌: 只有 history
	got, err = parseCangyuanStatus(nil, history, now)
	require.NoError(t, err)
	require.Equal(t, UpstreamStatusOK, got["omni-fast"].Level)
	require.Len(t, got, 5)
	zero := got["zero"]
	require.Equal(t, 0.0, *zero.SuccessRate)
	require.Equal(t, &UpstreamStatusHistory{"tasks", []string{"down", "down", "down", "down", "down"}}, zero.History)
	require.Nil(t, zero.CompletionSeconds)
}

func TestParseCangyuanLatestTerminalTasks(t *testing.T) {
	const now = 200000
	// Newest first: 20 recent terminal submissions, then one older success inside the day.
	tasks := []string{
		`{"status":"FAILURE","submit_time":199900,"finish_time":199999}`,
		`{"status":"SUCCESS","submit_time":199800,"finish_time":199820}`,
		`{"status":"SUCCESS","submit_time":199700,"finish_time":200001}`,
		`{"status":"SUCCESS","submit_time":199600,"finish_time":199599}`,
	}
	for i := range 16 {
		tasks = append(tasks, fmt.Sprintf(`{"status":"SUCCESS","submit_time":%d,"finish_time":%d}`, 199500-i, 199540-i))
	}
	tasks = append(tasks,
		`{"status":"SUCCESS","submit_time":120000,"finish_time":130000}`,
		`{"status":"FAILURE","submit_time":100000}`,
		`{"status":"SUCCESS","submit_time":201000}`,
		`{"status":"RUNNING","submit_time":199999}`,
	)
	body := []byte(`{"data":{"ready":true,"models":{"video":{"tasks":[` + strings.Join(tasks, ",") + `]}}}}`)
	got, err := parseCangyuanStatus(nil, body, time.Unix(now, 0))
	require.NoError(t, err)
	r := got["video"]
	require.Equal(t, 20, r.samples)
	require.NotNil(t, r.History)
	require.Equal(t, "tasks", r.History.Kind)
	require.Len(t, r.History.States, 20)
	require.Equal(t, "ok", r.History.States[0])
	require.Equal(t, "down", r.History.States[19])
	require.Equal(t, 95.0, *r.SuccessRate)
	require.Equal(t, "mean", r.CompletionStatistic)
	require.NotNil(t, r.CompletionSeconds)
	require.InDelta(t, 660.0/17, *r.CompletionSeconds, 1e-9, "only successes with valid finish times contribute")

	monitors := []byte(`{"success":true,"data":{"health":[{"kind":"model","name":"video","health_status":"degraded","evidence_state":"fresh","pace":{"ms":76000,"statistic":"p50"},"timeline":{"started_at":198000,"ended_at":199200,"bucket_seconds":600,"statuses":["degraded","degraded"]}}]}}`)
	mixed, err := parseCangyuanStatus(monitors, body, time.Unix(now, 0))
	require.NoError(t, err)
	require.Equal(t, UpstreamStatusDegraded, mixed["video"].Level)
	require.Equal(t, r.History, mixed["video"].History, "tasks take precedence over health intervals")
	require.Equal(t, r.CompletionSeconds, mixed["video"].CompletionSeconds)
	require.Equal(t, "mean", mixed["video"].CompletionStatistic)

	_, err = parseCangyuanStatus(nil, []byte(`{"success":false,"data":{"ready":true,"models":{}}}`), time.Unix(now, 0))
	require.Error(t, err)
}

func TestMergeUpstreamStatuses(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	t0 := time.Unix(100, 0)
	t1 := time.Unix(200, 0)
	require.Nil(t, mergeUpstreamStatuses(nil, t1))
	m := mergeUpstreamStatuses([]UpstreamModelStatus{
		{Level: UpstreamStatusOK, SuccessRate: f(90), CompletionSeconds: f(10), WindowMinutes: 720, UpdatedAt: t1},
		{Level: UpstreamStatusDown, SuccessRate: f(50), WindowMinutes: 1440, UpdatedAt: t0},
		{Level: UpstreamStatusOK, WindowMinutes: 1440, UpdatedAt: t1},
	}, t1)
	require.Equal(t, UpstreamStatusDegraded, m.Level, "档位不一致记波动")
	require.InDelta(t, 70, *m.SuccessRate, 1e-9)
	require.InDelta(t, 10, *m.CompletionSeconds, 1e-9)
	require.Equal(t, 1440, m.WindowMinutes)
	require.Equal(t, t0, m.UpdatedAt)
	all := mergeUpstreamStatuses([]UpstreamModelStatus{{Level: UpstreamStatusDown, UpdatedAt: t1}, {Level: UpstreamStatusDown, UpdatedAt: t1}}, t1)
	require.Equal(t, UpstreamStatusDown, all.Level)
	require.Nil(t, all.SuccessRate)

	fresh := UpstreamModelStatus{Level: UpstreamStatusOK, UpdatedAt: t1, CompletionSeconds: f(20), CompletionStatistic: "p50", History: &UpstreamStatusHistory{"health", []string{"ok"}}}
	other := UpstreamModelStatus{Level: UpstreamStatusDown, UpdatedAt: t1, CompletionSeconds: f(30), CompletionStatistic: "mean", History: &UpstreamStatusHistory{"tasks", []string{"down"}}}
	mixed := mergeUpstreamStatuses([]UpstreamModelStatus{fresh, other}, t1)
	require.Nil(t, mixed.History, "distinct histories cannot be concatenated")
	require.Equal(t, "typical", mixed.CompletionStatistic)
	require.Equal(t, 25.0, *mixed.CompletionSeconds)
	other.expiresAt = t0
	require.Equal(t, &fresh, mergeUpstreamStatuses([]UpstreamModelStatus{other, fresh}, t1))
	require.Nil(t, mergeUpstreamStatuses([]UpstreamModelStatus{other}, t1))
}
