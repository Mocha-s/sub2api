package service

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

const (
	localRouteStatusWindow   = time.Hour
	localRouteStatusInterval = time.Minute
	localRouteStatusMaxAge   = 5 * time.Minute
	// 本站权重 = n/(n+prior)：样本越多越接近本站实测，少量调用不会盖过上游。
	localRouteStatusPrior = 20.0
	// 只有本站数据时，样本太少（如 1 次失败）不足以判定线路状态。
	localRouteStatusMinSamples = 5
)

type LocalRouteUsage struct {
	GroupID                                        int64
	Model                                          string
	Success, Failure, DurationSumMs, DurationCount int64
}

type LocalRouteError struct {
	GroupID int64
	Model   string
	Input   ChannelMonitorV2ErrorInput
}

type LocalRouteVideo struct {
	GroupID                     int64
	Model, Status, ErrorMessage string
}

// LocalRouteActivity 是统计窗口内本站调用的原始结果，分类与合并在 service 层完成。
type LocalRouteActivity struct {
	Usage  []LocalRouteUsage
	Errors []LocalRouteError
	Videos []LocalRouteVideo
}

type LocalRouteStatusReader interface {
	ListLocalRouteActivity(ctx context.Context, since time.Time) (*LocalRouteActivity, error)
}

type localRouteKey struct {
	groupID int64
	model   string
}

type localRouteStat struct {
	success, failure, durSumMs, durN int64
	// tasks 为本站视频任务结果（旧到新），用于并入上游的「最近 N 次任务」。
	tasks []string
}

type localRouteSnapshot struct {
	stats map[localRouteKey]localRouteStat
	at    time.Time
}

// 同步调用只把线路侧问题算作失败；用户参数、审核、余额、取消等不计入。
var localRouteFailureCategories = map[string]bool{
	"upstream_5xx": true, "timeout": true, "transport_or_stream": true, "rate_or_capacity": true,
	"account_pool_unavailable": true, "upstream_forbidden": true, "authentication": true, "internal": true,
}

// 视频任务已被上游受理，失败默认算线路问题，只排除用户自身原因。
var localVideoUserCategories = map[string]bool{
	"content_policy": true, "invalid_request": true, "context_limit": true,
	"quota_or_balance": true, "group_access": true, "client_cancelled": true,
}

func buildLocalRouteSnapshot(a *LocalRouteActivity, at time.Time) *localRouteSnapshot {
	snap := &localRouteSnapshot{stats: make(map[localRouteKey]localRouteStat), at: at}
	add := func(gid int64, model string, f func(*localRouteStat)) {
		k := localRouteKey{gid, strings.ToLower(strings.TrimSpace(model))}
		if k.model == "" {
			return
		}
		st := snap.stats[k]
		f(&st)
		snap.stats[k] = st
	}
	for _, u := range a.Usage {
		add(u.GroupID, u.Model, func(st *localRouteStat) {
			st.success += u.Success
			st.failure += u.Failure
			st.durSumMs += u.DurationSumMs
			st.durN += u.DurationCount
		})
	}
	for _, e := range a.Errors {
		if localRouteFailureCategories[ClassifyChannelMonitorV2Error(e.Input)] {
			add(e.GroupID, e.Model, func(st *localRouteStat) { st.failure++ })
		}
	}
	for _, v := range a.Videos {
		switch VideoTaskStatus(v.Status) {
		case VideoTaskStatusCompleted:
			add(v.GroupID, v.Model, func(st *localRouteStat) { st.success++; st.tasks = append(st.tasks, UpstreamStatusOK) })
		case VideoTaskStatusFailed, VideoTaskStatusExpired:
			if !localVideoUserCategories[ClassifyChannelMonitorV2Error(ChannelMonitorV2ErrorInput{Message: v.ErrorMessage})] {
				add(v.GroupID, v.Model, func(st *localRouteStat) { st.failure++; st.tasks = append(st.tasks, UpstreamStatusDown) })
			}
		}
	}
	return snap
}

// mergeLocalRouteStatus 把本站统计合并进上游状态；不修改 up（它可能指向已发布视图）。
func mergeLocalRouteStatus(up *UpstreamModelStatus, loc localRouteStat, at time.Time) *UpstreamModelStatus {
	n := loc.success + loc.failure
	if n == 0 {
		return up
	}
	rate := float64(loc.success) * 100 / float64(n)
	if up == nil {
		if n < localRouteStatusMinSamples {
			return nil
		}
		st := &UpstreamModelStatus{Level: upstreamLevelFromRate(rate), SuccessRate: &rate, WindowMinutes: int(localRouteStatusWindow / time.Minute), UpdatedAt: at}
		if len(loc.tasks) > 0 {
			st.History = &UpstreamStatusHistory{Kind: "tasks", States: lastTaskStates(loc.tasks)}
		}
		if loc.durN > 0 {
			sec := float64(loc.durSumMs) / float64(loc.durN) / 1000
			st.setCompletion(&sec, "mean")
		}
		return st
	}
	out := *up
	if up.History != nil && up.History.Kind == "tasks" && len(loc.tasks) > 0 {
		// 按任务计数的来源：本站任务直接接在上游任务之后，成功次数与档位按合并后的序列计算。
		states := lastTaskStates(append(append([]string(nil), up.History.States...), loc.tasks...))
		ok := 0
		for _, s := range states {
			if s == UpstreamStatusOK {
				ok++
			}
		}
		v := float64(ok) * 100 / float64(len(states))
		out.History = &UpstreamStatusHistory{Kind: "tasks", States: states}
		out.SuccessRate = &v
		out.Level = upstreamLevelFromRate(v)
		return &out
	}
	w := float64(n) / (float64(n) + localRouteStatusPrior)
	if up.SuccessRate != nil {
		v := w*rate + (1-w)*(*up.SuccessRate)
		out.SuccessRate = &v
		out.Level = upstreamLevelFromRate(v)
	} else if w >= 0.5 {
		// 上游只给档位不给成功率（沧元）：本站样本占过半权重时以本站为准。
		out.SuccessRate = &rate
		out.Level = upstreamLevelFromRate(rate)
	}
	return &out
}

func lastTaskStates(states []string) []string {
	return states[max(0, len(states)-upstreamStatusHistoryLimit):]
}

func (s *UpstreamModelStatusService) localStat(view *upstreamStatusView, groupID int64, model string, renamed bool, now time.Time) (localRouteStat, time.Time) {
	snap := s.localSnap.Load()
	if snap == nil || now.Sub(snap.at) > localRouteStatusMaxAge {
		return localRouteStat{}, time.Time{}
	}
	if st, ok := snap.stats[localRouteKey{groupID, model}]; ok {
		return st, snap.at
	}
	if !renamed && view != nil {
		for _, gid := range view.compositeTargets[groupID] {
			if st, ok := snap.stats[localRouteKey{gid, model}]; ok {
				return st, snap.at
			}
		}
	}
	return localRouteStat{}, snap.at
}

func (s *UpstreamModelStatusService) runLocalRouteStatus(ctx context.Context) {
	defer s.wg.Done()
	t := time.NewTicker(localRouteStatusInterval)
	defer t.Stop()
	for ctx.Err() == nil {
		s.refreshLocalRouteStatus(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *UpstreamModelStatusService) refreshLocalRouteStatus(ctx context.Context, now time.Time) {
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	activity, err := s.localReader.ListLocalRouteActivity(qctx, now.Add(-localRouteStatusWindow))
	if err != nil {
		// 保留上一版快照，超过 localRouteStatusMaxAge 后自动退回纯上游状态。
		slog.Warn("local_route_status_refresh_failed", "error", err)
		return
	}
	s.localSnap.Store(buildLocalRouteSnapshot(activity, now))
	if elapsed := time.Since(now); elapsed > 5*time.Second {
		slog.Warn("local_route_status_refresh_slow", "elapsed_ms", elapsed.Milliseconds())
	}
}
