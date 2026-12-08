//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type localRouteReaderStub struct {
	activity *LocalRouteActivity
	err      error
	since    time.Time
}

func (s *localRouteReaderStub) ListLocalRouteActivity(_ context.Context, since time.Time) (*LocalRouteActivity, error) {
	s.since = since
	return s.activity, s.err
}

func TestBuildLocalRouteSnapshot_CountsOnlyRouteFailures(t *testing.T) {
	snap := buildLocalRouteSnapshot(&LocalRouteActivity{
		Usage: []LocalRouteUsage{{GroupID: 1, Model: "GPT-X", Success: 8, Failure: 1, DurationSumMs: 4000, DurationCount: 2}},
		Errors: []LocalRouteError{
			{GroupID: 1, Model: "gpt-x", Input: ChannelMonitorV2ErrorInput{StatusCode: 502, UpstreamStatusCode: 502, ErrorOwner: "provider", Message: "bad gateway"}},
			{GroupID: 1, Model: "gpt-x", Input: ChannelMonitorV2ErrorInput{StatusCode: 400, Message: "content policy violation"}},
			{GroupID: 1, Model: "gpt-x", Input: ChannelMonitorV2ErrorInput{StatusCode: 400, Message: "invalid request: missing required parameter"}},
		},
		Videos: []LocalRouteVideo{
			{GroupID: 2, Model: "vid", Status: "completed"},
			{GroupID: 2, Model: "vid", Status: "failed", ErrorMessage: "generation failed"},
			{GroupID: 2, Model: "vid", Status: "expired", ErrorMessage: "video task polling deadline exceeded"},
			{GroupID: 2, Model: "vid", Status: "failed", ErrorMessage: "rejected by moderation"},
			{GroupID: 2, Model: "vid", Status: "cancelled"},
		},
	}, time.Now())

	require.Equal(t, localRouteStat{success: 8, failure: 2, durSumMs: 4000, durN: 2}, snap.stats[localRouteKey{1, "gpt-x"}], "用量与错误按小写模型合并，只计线路类错误")
	require.Equal(t, localRouteStat{success: 1, failure: 2, tasks: []string{UpstreamStatusOK, UpstreamStatusDown, UpstreamStatusDown}}, snap.stats[localRouteKey{2, "vid"}], "视频审核失败与取消不计入")
}

func TestMergeLocalRouteStatus(t *testing.T) {
	at := time.Now()
	upRate := 90.0
	up := &UpstreamModelStatus{Level: UpstreamStatusOK, SuccessRate: &upRate, WindowMinutes: 1440, UpdatedAt: at}

	require.Same(t, up, mergeLocalRouteStatus(up, localRouteStat{}, at), "无本站样本原样返回")

	// 20 次本站调用、成功率 50%：权重 0.5 → 70%。
	got := mergeLocalRouteStatus(up, localRouteStat{success: 10, failure: 10}, at)
	require.InDelta(t, 70.0, *got.SuccessRate, 1e-9)
	require.Equal(t, UpstreamStatusDegraded, got.Level)
	require.Equal(t, 90.0, *up.SuccessRate, "不得修改已发布的上游状态")
	require.Equal(t, 1440, got.WindowMinutes)

	require.Nil(t, mergeLocalRouteStatus(nil, localRouteStat{failure: 1}, at), "只有本站数据且样本不足时不显示")
	only := mergeLocalRouteStatus(nil, localRouteStat{success: 4, failure: 1, durSumMs: 6000, durN: 4}, at)
	require.InDelta(t, 80.0, *only.SuccessRate, 1e-9)
	require.Equal(t, UpstreamStatusOK, only.Level)
	require.Equal(t, 60, only.WindowMinutes)
	require.InDelta(t, 1.5, *only.CompletionSeconds, 1e-9)

	videoOnly := mergeLocalRouteStatus(nil, localRouteStat{success: 4, failure: 1, tasks: []string{"ok", "ok", "down", "ok", "ok"}}, at)
	require.Equal(t, &UpstreamStatusHistory{Kind: "tasks", States: []string{"ok", "ok", "down", "ok", "ok"}}, videoOnly.History)

	// 按任务计数的上游：本站任务接在后面，取最近 20 条，成功率与档位按合并序列计算。
	upStates := make([]string, 20)
	for i := range upStates {
		upStates[i] = UpstreamStatusOK
	}
	tasksUp := &UpstreamModelStatus{Level: UpstreamStatusOK, SuccessRate: &upRate, History: &UpstreamStatusHistory{Kind: "tasks", States: upStates}, UpdatedAt: at}
	merged := mergeLocalRouteStatus(tasksUp, localRouteStat{failure: 5, tasks: []string{"down", "down", "down", "down", "down"}}, at)
	require.Len(t, merged.History.States, 20)
	require.Equal(t, []string{"ok", "down", "down", "down", "down", "down"}, merged.History.States[14:])
	require.InDelta(t, 75.0, *merged.SuccessRate, 1e-9)
	require.Equal(t, UpstreamStatusDegraded, merged.Level)
	require.Len(t, tasksUp.History.States, 20, "不得修改已发布的上游历史")
	require.Equal(t, UpstreamStatusOK, tasksUp.History.States[19])

	levelOnly := &UpstreamModelStatus{Level: UpstreamStatusOK, UpdatedAt: at}
	require.Nil(t, mergeLocalRouteStatus(levelOnly, localRouteStat{failure: 5}, at).SuccessRate, "上游只有档位、本站样本少时沿用上游")
	down := mergeLocalRouteStatus(levelOnly, localRouteStat{failure: 20}, at)
	require.Equal(t, UpstreamStatusDown, down.Level)
	require.Equal(t, UpstreamStatusOK, levelOnly.Level)
}

func TestUpstreamModelStatusService_StatusForMergesLocal(t *testing.T) {
	rate := 100.0
	now := time.Now()
	svc := newUpstreamModelStatusService(config.UpstreamStatusConfig{}, nil, nil, nil)
	svc.view.Store(&upstreamStatusView{
		byModel:          map[upstreamStatusKey][]UpstreamModelStatus{{19, PlatformOpenAI, "vid"}: {{Level: UpstreamStatusOK, SuccessRate: &rate, UpdatedAt: now}}},
		compositeTargets: map[int64][]int64{41: {19}},
		renamed:          map[int64][]CompositeModelRoute{41: {{PublicModel: "alias", MatchType: CompositeRouteMatchExact}}},
	})
	stub := &localRouteReaderStub{activity: &LocalRouteActivity{Usage: []LocalRouteUsage{
		{GroupID: 19, Model: "vid", Failure: 20},
		{GroupID: 41, Model: "own", Success: 9, Failure: 1},
		{GroupID: 19, Model: "alias", Success: 10},
	}}}
	svc.localReader = stub
	svc.refreshLocalRouteStatus(context.Background(), now)
	require.WithinDuration(t, now.Add(-localRouteStatusWindow), stub.since, time.Second)

	require.InDelta(t, 50.0, *svc.StatusFor(19, PlatformOpenAI, "VID").SuccessRate, 1e-9)
	require.InDelta(t, 50.0, *svc.StatusFor(41, PlatformOpenAI, "vid").SuccessRate, 1e-9, "聚合分组无自身数据时沿用目标分组")
	require.InDelta(t, 90.0, *svc.StatusFor(41, PlatformOpenAI, "own").SuccessRate, 1e-9, "上游没有的模型显示本站状态")
	require.Nil(t, svc.StatusFor(41, PlatformOpenAI, "alias"), "改名路由不借用目标分组的本站数据")

	// 刷新失败保留旧快照；快照过期后退回纯上游状态。
	stub.err = errors.New("db down")
	svc.refreshLocalRouteStatus(context.Background(), now.Add(time.Minute))
	require.InDelta(t, 50.0, *svc.StatusFor(19, PlatformOpenAI, "vid").SuccessRate, 1e-9)
	svc.localSnap.Store(&localRouteSnapshot{stats: svc.localSnap.Load().stats, at: now.Add(-localRouteStatusMaxAge - time.Minute)})
	require.Equal(t, 100.0, *svc.StatusFor(19, PlatformOpenAI, "vid").SuccessRate)
}
