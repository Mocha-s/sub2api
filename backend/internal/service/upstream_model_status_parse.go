package service

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	UpstreamStatusOK       = "ok"
	UpstreamStatusDegraded = "degraded"
	UpstreamStatusDown     = "down"

	upstreamStatusMinSamples = 5
	upstreamStatusDayMinutes = 24 * 60
)

// UpstreamModelStatus 是三家上游状态接口归一后的单模型记录。SuccessRate 为 0–100。
type UpstreamModelStatus struct {
	Level             string
	SuccessRate       *float64
	CompletionSeconds *float64
	WindowMinutes     int
	UpdatedAt         time.Time
	expiresAt         time.Time // 仅供本地过滤比默认 TTL 更早到期的快照，不对外返回。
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

func positivePtr(v *float64) *float64 {
	if v == nil || *v <= 0 {
		return nil
	}
	return v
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
					HasData bool `json:"has_data"`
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
	out := make(map[string]upstreamStatusRecord, len(resp.Data.Rows))
	for _, row := range resp.Data.Rows {
		samples := 0
		for _, b := range row.Buckets {
			if b.HasData {
				samples++
			}
		}
		name := strings.ToLower(strings.TrimSpace(row.Model))
		if samples == 0 || name == "" || row.SuccessRate == nil || *row.SuccessRate < 0 || *row.SuccessRate > 100 {
			continue
		}
		rate := *row.SuccessRate
		out[category+"|"+name] = upstreamStatusRecord{samples: samples, UpstreamModelStatus: UpstreamModelStatus{
			Level: upstreamLevelFromRate(rate), SuccessRate: &rate, CompletionSeconds: positivePtr(row.AvgSeconds),
			WindowMinutes: window, UpdatedAt: upstreamStatusTime(resp.Data.UpdatedAt, now),
		}}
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
		out[strings.ToLower(strings.TrimSpace(name))] = upstreamStatusRecord{UpstreamModelStatus: UpstreamModelStatus{
			Level: level, SuccessRate: &rate, CompletionSeconds: positivePtr(m.AvgSeconds),
			WindowMinutes: resp.Data.WindowHours * 60, UpdatedAt: upstreamStatusTime(resp.Data.UpdatedAt, now),
		}}
	}
	return out, nil
}

// parseCangyuanStatus 合并苍元两个接口：monitors 给档位与耗时，history 给视频近 24 小时成功率。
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
					Pace     *struct {
						MS float64 `json:"ms"`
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
			if h.Pace != nil {
				seconds := h.Pace.MS / 1000
				rec.CompletionSeconds = positivePtr(&seconds)
			}
			out[name] = rec
		}
	}
	if history != nil {
		var resp struct {
			Data struct {
				Ready       bool  `json:"ready"`
				GeneratedAt int64 `json:"generated_at"`
				Models      map[string]struct {
					Tasks []struct {
						Status     string `json:"status"`
						SubmitTime int64  `json:"submit_time"`
					} `json:"tasks"`
				} `json:"models"`
			} `json:"data"`
		}
		if err := json.Unmarshal(history, &resp); err != nil {
			return nil, err
		}
		if !resp.Data.Ready || resp.Data.Models == nil {
			return nil, errors.New("沧元：视频历史快照未就绪")
		}
		updated := upstreamStatusTime(resp.Data.GeneratedAt, now)
		cutoff := now.Add(-24 * time.Hour).Unix()
		for name, m := range resp.Data.Models {
			total, ok := 0, 0
			for _, task := range m.Tasks {
				if task.SubmitTime < cutoff || task.SubmitTime > now.Unix() || (task.Status != "FAILURE" && task.Status != "SUCCESS") {
					continue
				}
				total++
				if task.Status == "SUCCESS" {
					ok++
				}
			}
			if total < upstreamStatusMinSamples {
				continue
			}
			rate := float64(ok) / float64(total) * 100
			key := strings.ToLower(strings.TrimSpace(name))
			if noEvidence[key] || key == "" {
				continue
			}
			rec, seen := out[key]
			if !seen {
				rec = upstreamStatusRecord{UpstreamModelStatus: UpstreamModelStatus{
					Level: upstreamLevelFromRate(rate), WindowMinutes: upstreamStatusDayMinutes, UpdatedAt: updated,
				}}
			}
			if updated.Before(rec.UpdatedAt) {
				rec.UpdatedAt = updated
			}
			rec.SuccessRate = &rate
			rec.samples = total
			out[key] = rec
		}
	}
	return out, nil
}

// mergeUpstreamStatuses 合并同一广场模型的多个上游记录：档位一致取该档位，否则记波动
// （所以只有全部不可用才是不可用）；成功率与耗时取有值者的平均；窗口取最大；时间取最早。
func mergeUpstreamStatuses(list []UpstreamModelStatus, now time.Time) *UpstreamModelStatus {
	if len(list) == 1 && list[0].fresh(now) {
		return &list[0]
	}
	var out UpstreamModelStatus
	var rateSum, secSum float64
	var rateN, secN int
	for _, s := range list {
		if !s.fresh(now) {
			continue
		}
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
		}
		out.WindowMinutes = max(out.WindowMinutes, s.WindowMinutes)
		if s.UpdatedAt.Before(out.UpdatedAt) {
			out.UpdatedAt = s.UpdatedAt
		}
	}
	if out.Level == "" {
		return nil
	}
	if rateN > 0 {
		v := rateSum / float64(rateN)
		out.SuccessRate = &v
	}
	if secN > 0 {
		v := secSum / float64(secN)
		out.CompletionSeconds = &v
	}
	return &out
}
