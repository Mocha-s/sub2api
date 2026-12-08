package service

import (
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	UpstreamStatusOK       = "ok"
	UpstreamStatusDegraded = "degraded"
	UpstreamStatusDown     = "down"

	upstreamStatusMinSamples   = 5
	upstreamStatusHistoryLimit = 20
	upstreamStatusDayMinutes   = 24 * 60
	// 沧元每个模型只回最近 ≤20 条任务；只取 24 小时会让低频模型只剩 1–7 条，7 天内足够新又不会拿几周前的结果冒充现状。
	upstreamStatusTaskHistoryWindow = 7 * 24 * time.Hour
)

// UpstreamModelStatus 是三家上游状态接口归一后的单模型记录。SuccessRate 为 0–100。
type UpstreamModelStatus struct {
	Level               string
	SuccessRate         *float64
	CompletionSeconds   *float64
	CompletionStatistic string
	History             *UpstreamStatusHistory
	WindowMinutes       int
	UpdatedAt           time.Time
	expiresAt           time.Time // 仅供本地过滤比默认 TTL 更早到期的快照，不对外返回。
}

// UpstreamStatusHistory 只包含归一化后的观察结果，按旧到新排列。
type UpstreamStatusHistory struct {
	Kind   string   `json:"kind"`
	States []string `json:"states"`
}

// upstreamStatusRecord 附带样本量，仅用于 aicost 同名模型跨类别时取数据更多的一条。
type upstreamStatusRecord struct {
	UpstreamModelStatus
	samples int
}

func upstreamLevelFromRate(rate float64) string {
	switch {
	case rate >= 80:
		return UpstreamStatusOK
	case rate >= 60:
		return UpstreamStatusDegraded
	default:
		return UpstreamStatusDown
	}
}

func (s UpstreamModelStatus) fresh(now time.Time) bool {
	return !s.UpdatedAt.IsZero() && now.Before(s.UpdatedAt.Add(upstreamStatusMaxAge)) && (s.expiresAt.IsZero() || now.Before(s.expiresAt))
}

func (s *UpstreamModelStatus) setCompletion(seconds *float64, statistic string) {
	if seconds != nil && *seconds > 0 {
		s.CompletionSeconds, s.CompletionStatistic = seconds, statistic
	}
}

type statusBucket struct {
	at    int64
	state string
}

func bucketHistory(kind string, buckets []statusBucket, asOf int64) *UpstreamStatusHistory {
	buckets = slices.DeleteFunc(buckets, func(b statusBucket) bool { return b.at <= 0 || b.at > asOf })
	sort.SliceStable(buckets, func(i, j int) bool { return buckets[i].at < buckets[j].at })
	buckets = buckets[max(0, len(buckets)-upstreamStatusHistoryLimit):]
	states := make([]string, len(buckets))
	known := false
	for i, b := range buckets {
		states[i] = b.state
		if b.state == "" {
			states[i] = "unknown"
		} else {
			known = true
		}
	}
	if !known {
		return nil
	}
	return &UpstreamStatusHistory{Kind: kind, States: states}
}

// 上游重复返回同一份快照时，不把本轮抓取时间冒充为指标更新时间。
func upstreamStatusTime(timestamp int64, fetched time.Time) time.Time {
	if timestamp > 0 && timestamp <= fetched.Unix() {
		return time.Unix(timestamp, 0).UTC()
	}
	return fetched
}

func parseAicostStatus(category string, body []byte, now time.Time) (map[string]upstreamStatusRecord, error) {
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			UpdatedAt     int64 `json:"updated_at"`
			WindowMinutes int   `json:"window_minutes"`
			Rows          []struct {
				Model       string   `json:"model"`
				SuccessRate *float64 `json:"success_rate"`
				AvgSeconds  *float64 `json:"average_completion_seconds"`
				Buckets     []struct {
					Start       int64    `json:"start"`
					HasData     bool     `json:"has_data"`
					SuccessRate *float64 `json:"success_rate"`
				} `json:"buckets"`
			} `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if !resp.Success || resp.Data.Rows == nil {
		return nil, errors.New("aicost: 缺少状态快照")
	}
	window := resp.Data.WindowMinutes
	if window <= 0 {
		window = upstreamStatusDayMinutes
	}
	updated := upstreamStatusTime(resp.Data.UpdatedAt, now)
	out := make(map[string]upstreamStatusRecord, len(resp.Data.Rows))
	for _, row := range resp.Data.Rows {
		samples := 0
		buckets := make([]statusBucket, 0, len(row.Buckets))
		for _, b := range row.Buckets {
			var state string
			if b.HasData {
				samples++
				if b.SuccessRate != nil && *b.SuccessRate >= 0 && *b.SuccessRate <= 100 {
					state = upstreamLevelFromRate(*b.SuccessRate)
				}
			}
			buckets = append(buckets, statusBucket{b.Start, state})
		}
		name := strings.ToLower(strings.TrimSpace(row.Model))
		if samples == 0 || name == "" || row.SuccessRate == nil || *row.SuccessRate < 0 || *row.SuccessRate > 100 {
			continue
		}
		rate := *row.SuccessRate
		rec := upstreamStatusRecord{samples: samples, UpstreamModelStatus: UpstreamModelStatus{
			Level: upstreamLevelFromRate(rate), SuccessRate: &rate, History: bucketHistory("hourly", buckets, updated.Unix()),
			WindowMinutes: window, UpdatedAt: updated,
		}}
		rec.setCompletion(row.AvgSeconds, "mean")
		out[category+"|"+name] = rec
	}
	return out, nil
}

func parseMegaStatus(body []byte, now time.Time) (map[string]upstreamStatusRecord, error) {
	var resp struct {
		Success bool `json:"success"`
		Data    struct {
			UpdatedAt   int64 `json:"last_updated_timestamp"`
			WindowHours int   `json:"window_hours"`
			Models      map[string]struct {
				Status             string   `json:"status"`
				SuccessRate        *float64 `json:"success_rate"`
				HasValidData       bool     `json:"has_valid_data"`
				CollectionComplete *bool    `json:"collection_complete"`
				AvgSeconds         *float64 `json:"avg_use_time_seconds"`
				Hourly             []struct {
					Timestamp          int64    `json:"timestamp"`
					Status             string   `json:"status"`
					HasData            bool     `json:"has_data"`
					HasValidData       *bool    `json:"has_valid_data"`
					CollectionComplete *bool    `json:"collection_complete"`
					SuccessRate        *float64 `json:"success_rate"`
				} `json:"hourly"`
			} `json:"models"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if !resp.Success || resp.Data.Models == nil || resp.Data.WindowHours <= 0 {
		return nil, errors.New("mega: 缺少状态快照或统计窗口")
	}
	levels := map[string]string{"operational": UpstreamStatusOK, "degraded": UpstreamStatusDegraded, "outage": UpstreamStatusDown}
	out := make(map[string]upstreamStatusRecord, len(resp.Data.Models))
	for name, m := range resp.Data.Models {
		level, ok := levels[m.Status]
		if !ok || !m.HasValidData || (m.CollectionComplete != nil && !*m.CollectionComplete) || m.SuccessRate == nil || *m.SuccessRate < 0 || *m.SuccessRate > 1 || strings.TrimSpace(name) == "" {
			continue
		}
		rate := *m.SuccessRate * 100
		buckets := make([]statusBucket, 0, len(m.Hourly))
		for _, b := range m.Hourly {
			var state string
			if b.HasData && (b.HasValidData == nil || *b.HasValidData) && (b.CollectionComplete == nil || *b.CollectionComplete) {
				state = levels[b.Status]
				if b.Status == "" && b.SuccessRate != nil && *b.SuccessRate >= 0 && *b.SuccessRate <= 1 {
					state = upstreamLevelFromRate(*b.SuccessRate * 100)
				}
			}
			buckets = append(buckets, statusBucket{b.Timestamp, state})
		}
		updated := upstreamStatusTime(resp.Data.UpdatedAt, now)
		rec := upstreamStatusRecord{UpstreamModelStatus: UpstreamModelStatus{
			Level: level, SuccessRate: &rate, History: bucketHistory("hourly", buckets, updated.Unix()),
			WindowMinutes: resp.Data.WindowHours * 60, UpdatedAt: updated,
		}}
		rec.setCompletion(m.AvgSeconds, "mean")
		out[strings.ToLower(strings.TrimSpace(name))] = rec
	}
	return out, nil
}

// parseCangyuanStatus 合并苍元两个接口：监控定档，视频优先用近 24 小时内最近的终态任务算成功率和耗时。
// 任一入参为 nil 表示该接口未拉取（如未配置令牌）。
func parseCangyuanStatus(monitors, history []byte, now time.Time) (map[string]upstreamStatusRecord, error) {
	out := map[string]upstreamStatusRecord{}
	noEvidence := map[string]bool{}
	if monitors != nil {
		var resp struct {
			Success bool `json:"success"`
			Data    struct {
				Meta struct {
					GeneratedAt int64 `json:"generated_at"`
					ExpiresAt   int64 `json:"expires_at"`
				} `json:"meta"`
				Health []struct {
					Kind     string `json:"kind"`
					Name     string `json:"name"`
					Status   string `json:"health_status"`
					Evidence string `json:"evidence_state"`
					Timeline struct {
						StartedAt     int64    `json:"started_at"`
						EndedAt       int64    `json:"ended_at"`
						BucketSeconds int64    `json:"bucket_seconds"`
						Statuses      []string `json:"statuses"`
					} `json:"timeline"`
					Pace *struct {
						Kind      string  `json:"kind"`
						Statistic string  `json:"statistic"`
						MS        float64 `json:"ms"`
					} `json:"pace"`
				} `json:"health"`
			} `json:"data"`
		}
		if err := json.Unmarshal(monitors, &resp); err != nil {
			return nil, err
		}
		if !resp.Success || resp.Data.Health == nil {
			return nil, errors.New("沧元：缺少健康快照")
		}
		updated := upstreamStatusTime(resp.Data.Meta.GeneratedAt, now)
		levels := map[string]string{"available": UpstreamStatusOK, "degraded": UpstreamStatusDegraded, "unavailable": UpstreamStatusDown}
		for _, h := range resp.Data.Health {
			level, ok := levels[h.Status]
			name := strings.ToLower(strings.TrimSpace(h.Name))
			if h.Kind != "model" || name == "" {
				continue
			}
			if !ok || h.Evidence == "none" || (resp.Data.Meta.ExpiresAt > 0 && resp.Data.Meta.ExpiresAt <= now.Unix()) {
				noEvidence[name] = true
				continue
			}
			rec := upstreamStatusRecord{UpstreamModelStatus: UpstreamModelStatus{Level: level, WindowMinutes: upstreamStatusDayMinutes, UpdatedAt: updated}}
			if resp.Data.Meta.ExpiresAt > 0 {
				rec.expiresAt = time.Unix(resp.Data.Meta.ExpiresAt, 0)
			}
			tl := h.Timeline
			if end := min(tl.EndedAt, updated.Unix()); tl.StartedAt > 0 && tl.StartedAt <= end && tl.BucketSeconds > 0 {
				var buckets []statusBucket
				for i, raw := range tl.Statuses {
					if int64(i) > (end-tl.StartedAt)/tl.BucketSeconds {
						break
					}
					buckets = append(buckets, statusBucket{tl.StartedAt + int64(i)*tl.BucketSeconds, levels[raw]})
				}
				rec.History = bucketHistory("health", buckets, end)
			}
			if p := h.Pace; p != nil && (p.Kind == "" || p.Kind == "generation") {
				statistic := "typical"
				switch strings.ToLower(p.Statistic) {
				case "p50":
					statistic = "p50"
				case "mean", "average", "avg":
					statistic = "mean"
				}
				seconds := p.MS / 1000
				rec.setCompletion(&seconds, statistic)
			}
			out[name] = rec
		}
	}
	if history != nil {
		var resp struct {
			Success *bool `json:"success"`
			Data    struct {
				Ready       bool  `json:"ready"`
				GeneratedAt int64 `json:"generated_at"`
				Models      map[string]struct {
					Tasks []struct {
						Status     string `json:"status"`
						SubmitTime int64  `json:"submit_time"`
						FinishTime int64  `json:"finish_time"`
					} `json:"tasks"`
				} `json:"models"`
			} `json:"data"`
		}
		if err := json.Unmarshal(history, &resp); err != nil {
			return nil, err
		}
		if (resp.Success != nil && !*resp.Success) || !resp.Data.Ready || resp.Data.Models == nil {
			return nil, errors.New("沧元：视频历史快照未就绪")
		}
		updated := upstreamStatusTime(resp.Data.GeneratedAt, now)
		cutoff := now.Add(-upstreamStatusTaskHistoryWindow).Unix()
		for name, m := range resp.Data.Models {
			key := strings.ToLower(strings.TrimSpace(name))
			if noEvidence[key] || key == "" {
				continue
			}
			tasks := m.Tasks[:0]
			for _, t := range m.Tasks {
				if t.SubmitTime > 0 && t.SubmitTime >= cutoff && t.SubmitTime <= now.Unix() && (t.Status == "FAILURE" || t.Status == "SUCCESS") {
					tasks = append(tasks, t)
				}
			}
			sort.SliceStable(tasks, func(i, j int) bool { return tasks[i].SubmitTime < tasks[j].SubmitTime })
			tasks = tasks[max(0, len(tasks)-upstreamStatusHistoryLimit):]
			rec, seen := out[key]
			if len(tasks) == 0 || (!seen && len(tasks) < upstreamStatusMinSamples) {
				continue
			}
			states := make([]string, len(tasks))
			var successes, durations int
			var seconds float64
			for i, t := range tasks {
				states[i] = UpstreamStatusDown
				if t.Status == "SUCCESS" {
					states[i] = UpstreamStatusOK
					successes++
					if t.FinishTime > t.SubmitTime && t.FinishTime <= now.Unix() {
						seconds += float64(t.FinishTime - t.SubmitTime)
						durations++
					}
				}
			}
			rate := float64(successes) / float64(len(tasks)) * 100
			if !seen {
				rec.Level, rec.WindowMinutes = upstreamLevelFromRate(rate), int(upstreamStatusTaskHistoryWindow/time.Minute)
			}
			if !seen || updated.Before(rec.UpdatedAt) {
				rec.UpdatedAt = updated
			}
			if len(tasks) >= upstreamStatusMinSamples {
				rec.SuccessRate = &rate
			}
			if durations > 0 {
				mean := seconds / float64(durations)
				rec.setCompletion(&mean, "mean")
			}
			rec.History = &UpstreamStatusHistory{Kind: "tasks", States: states}
			rec.samples = len(tasks)
			out[key] = rec
		}
	}
	return out, nil
}

// mergeUpstreamStatuses 合并同一广场模型的多个上游记录：档位一致取该档位，否则记波动
// （所以只有全部不可用才是不可用）；成功率与耗时取有值者的平均；窗口取最大；时间取最早。
func mergeUpstreamStatuses(list []UpstreamModelStatus, now time.Time) *UpstreamModelStatus {
	var out UpstreamModelStatus
	var rateSum, secSum float64
	var rateN, secN, freshCount, freshIndex int
	for i, s := range list {
		if !s.fresh(now) {
			continue
		}
		freshCount++
		freshIndex = i
		if out.Level == "" {
			out.Level = s.Level
			out.UpdatedAt = s.UpdatedAt
		} else if s.Level != out.Level {
			out.Level = UpstreamStatusDegraded
		}
		if s.SuccessRate != nil {
			rateSum += *s.SuccessRate
			rateN++
		}
		if s.CompletionSeconds != nil {
			secSum += *s.CompletionSeconds
			secN++
			out.CompletionStatistic = s.CompletionStatistic
		}
		out.WindowMinutes = max(out.WindowMinutes, s.WindowMinutes)
		if s.UpdatedAt.Before(out.UpdatedAt) {
			out.UpdatedAt = s.UpdatedAt
		}
	}
	switch freshCount {
	case 0:
		return nil
	case 1:
		return &list[freshIndex]
	}
	if rateN > 0 {
		v := rateSum / float64(rateN)
		out.SuccessRate = &v
	}
	if secN > 0 {
		v := secSum / float64(secN)
		out.CompletionSeconds = &v
		if secN > 1 {
			out.CompletionStatistic = "typical" // 多个上游指标的等权平均并非逐单平均或 P50。
		}
	}
	return &out
}
