package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const (
	upstreamStatusMaxAge       = 2 * time.Hour
	upstreamStatusRetryDelay   = 15 * time.Second
	upstreamStatusMaxBodyBytes = 4 << 20
)

type upstreamStatusKey struct {
	groupID         int64
	platform, model string
}

type upstreamStatusView struct {
	// Feed maps are replaced on refresh, never mutated after publication.
	byHost           map[string]map[string]upstreamStatusRecord
	byModel          map[upstreamStatusKey][]UpstreamModelStatus
	compositeTargets map[int64][]int64
	renamed          map[int64][]CompositeModelRoute
}

// shortcut: 状态只在进程内存，多实例各自同步；实例数变多或上游限流时改为共享快照。
type UpstreamModelStatusService struct {
	cfg       config.UpstreamStatusConfig
	allowlist config.URLAllowlistConfig
	client    *http.Client
	channels  *ChannelService
	accounts  AccountRepository
	targets   CompositeGroupTargetRepository
	routes    CompositeModelRouteRepository
	// records 只有后台循环读写；请求只读原子发布后不再修改的 view。
	records map[string]map[string]upstreamStatusRecord
	view    atomic.Pointer[upstreamStatusView]
	// 本站调用统计独立按分钟刷新，在 StatusFor 读取时与上游状态合并。
	localReader LocalRouteStatusReader
	localSnap   atomic.Pointer[localRouteSnapshot]
	cancel      context.CancelFunc
	wg          sync.WaitGroup
}

func newUpstreamModelStatusService(c config.UpstreamStatusConfig, channels *ChannelService, accounts AccountRepository, targets CompositeGroupTargetRepository) *UpstreamModelStatusService {
	return &UpstreamModelStatusService{cfg: c, channels: channels, accounts: accounts, targets: targets, records: make(map[string]map[string]upstreamStatusRecord)}
}

func ProvideUpstreamModelStatusService(cfg *config.Config, channels *ChannelService, accounts AccountRepository, targets CompositeGroupTargetRepository, routes CompositeModelRouteRepository, local LocalRouteStatusReader) (*UpstreamModelStatusService, error) {
	c := cfg.UpstreamStatus
	if c.Aicost.BaseURL == "" && c.MegaAI.BaseURL == "" && c.Cangyuan.BaseURL == "" {
		return nil, nil
	}
	s := newUpstreamModelStatusService(c, channels, accounts, targets)
	s.allowlist = cfg.Security.URLAllowlist
	s.routes = routes
	pooled, err := httpclient.GetClient(httpclient.Options{Timeout: 20 * time.Second, ValidateResolvedIP: true})
	if err != nil {
		return nil, err
	}
	s.client = &http.Client{Transport: pooled.Transport, Timeout: pooled.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	if local != nil {
		s.localReader = local
		s.wg.Add(1)
		go s.runLocalRouteStatus(ctx)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		interval := max(c.IntervalSeconds, 60)
		t := time.NewTicker(time.Duration(interval) * time.Second)
		defer t.Stop()
		for ctx.Err() == nil {
			s.fetchAll(ctx, time.Now())
			if ctx.Err() == nil && s.rebuild(ctx) == 0 && s.hasRecords() {
				// 重启后首轮重建曾出现有快照却零匹配，要等满一个周期（默认 5 分钟）
				// 广场才有线路状态；短暂等待后补一次，根因见 resolved 日志的分阶段计数。
				select {
				case <-ctx.Done():
				case <-time.After(upstreamStatusRetryDelay):
					s.rebuild(ctx)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return s, nil
}

func (s *UpstreamModelStatusService) Stop() {
	if s != nil && s.cancel != nil {
		s.cancel()
		s.wg.Wait()
	}
}

func (s *UpstreamModelStatusService) StatusFor(groupID int64, platform, model string) *UpstreamModelStatus {
	if s == nil {
		return nil
	}
	model = strings.ToLower(strings.TrimSpace(model))
	now := time.Now()
	view := s.view.Load()
	up, renamed := upstreamStatusFor(view, groupID, platform, model, now)
	loc, at := s.localStat(view, groupID, model, renamed, now)
	return mergeLocalRouteStatus(up, loc, at)
}

// upstreamStatusFor 返回上游状态，以及该模型是否为显式改名的聚合路由。
func upstreamStatusFor(view *upstreamStatusView, groupID int64, platform, model string, now time.Time) (*UpstreamModelStatus, bool) {
	if view == nil {
		return nil, false
	}
	// 显式改名的聚合路由不沿用目标分组的同名模型，以免把另一条线路的状态显示给用户。
	for _, r := range view.renamed[groupID] {
		if (r.MatchType == CompositeRouteMatchExact && strings.EqualFold(r.PublicModel, model)) || (r.MatchType == CompositeRouteMatchPrefix && strings.HasPrefix(model, strings.ToLower(r.PublicModel))) {
			return nil, true
		}
	}
	fresh := func(gid int64) *UpstreamModelStatus {
		return mergeUpstreamStatuses(view.byModel[upstreamStatusKey{gid, platform, model}], now)
	}
	if st := fresh(groupID); st != nil {
		return st, false
	}
	for _, gid := range view.compositeTargets[groupID] {
		if st := fresh(gid); st != nil {
			return st, false
		}
	}
	return nil, false
}

func (s *UpstreamModelStatusService) videoRouteSuccessRate(host, model string) float64 {
	if s != nil {
		if view := s.view.Load(); view != nil {
			st := lookupUpstreamStatus(view.byHost[host], upstreamModelRef{Host: host, Model: model, Mode: BillingModeVideo})
			if st != nil && st.SuccessRate != nil && *st.SuccessRate >= 0 && *st.SuccessRate <= 100 {
				return *st.SuccessRate
			}
		}
	}
	return -1
}

func (s *UpstreamModelStatusService) lookup(ref upstreamModelRef) *UpstreamModelStatus {
	return lookupUpstreamStatus(s.records[ref.Host], ref)
}

func lookupUpstreamStatus(recs map[string]upstreamStatusRecord, ref upstreamModelRef) *UpstreamModelStatus {
	if len(recs) == 0 {
		return nil
	}
	model := strings.ToLower(strings.TrimSpace(ref.Model))
	key := model
	if ref.Host == "aicost.me" {
		switch {
		case isVideoBillingMode(ref.Mode):
			key = "video|" + model
		case ref.Mode == BillingModeImage:
			key = "image|" + model
		case ref.Mode == BillingModePerRequest:
			key = "video|" + model
			image := recs["image|"+model]
			if image.fresh(time.Now()) && (!recs[key].fresh(time.Now()) || image.samples > recs[key].samples) {
				key = "image|" + model
			}
		default:
			key = "language|" + model
		}
	}
	rec, ok := recs[key]
	if !ok || !rec.fresh(time.Now()) {
		return nil
	}
	return &rec.UpstreamModelStatus
}

// 仅向三站的指定 HTTPS 源发送请求；账号的 base_url 只用于关联，不是取数地址。
func (s *UpstreamModelStatusService) fetchAll(ctx context.Context, now time.Time) {
	for _, feed := range []struct {
		domain string
		hosts  []string
		site   config.UpstreamStatusSiteConfig
	}{
		{"aicost.me", []string{"www.aicost.me", "aicost.me"}, s.cfg.Aicost},
		{"megaviews.top", []string{"newapi.megaviews.top", "megaviews.top", "www.megaviews.top"}, s.cfg.MegaAI},
		{"cangyuansuanli.cn", []string{"ai.cangyuansuanli.cn"}, s.cfg.Cangyuan},
	} {
		if feed.site.BaseURL == "" || ctx.Err() != nil {
			continue
		}
		base, err := s.validateOrigin(feed.site.BaseURL, feed.hosts)
		var recs map[string]upstreamStatusRecord
		if err == nil {
			recs, err = s.fetchSite(ctx, base, feed.domain, feed.site, now)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("upstream_model_status_fetch_failed", "upstream", feed.domain, "error", err)
			}
			continue
		}
		s.records[feed.domain] = recs
		slog.Info("upstream_model_status_fetched", "upstream", feed.domain, "records", len(recs))
	}
}

func (s *UpstreamModelStatusService) validateOrigin(raw string, hosts []string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.EscapedPath() != "" && u.EscapedPath() != "/" || u.Port() != "" && u.Port() != "443" {
		return "", errors.New("上游状态地址必须是对应站点的 HTTPS 源")
	}
	base, err := urlvalidator.ValidateHTTPSURL(u.String(), urlvalidator.ValidationOptions{AllowedHosts: hosts, RequireAllowlist: true})
	if err != nil {
		return "", errors.New("上游状态地址不符合站点白名单")
	}
	if s.allowlist.Enabled {
		if _, err = urlvalidator.ValidateHTTPSURL(base, urlvalidator.ValidationOptions{AllowedHosts: s.allowlist.UpstreamHosts, RequireAllowlist: true}); err != nil {
			return "", errors.New("未获 security.url_allowlist.upstream_hosts 授权")
		}
	}
	return base, nil
}

func (s *UpstreamModelStatusService) fetchSite(ctx context.Context, base, domain string, site config.UpstreamStatusSiteConfig, now time.Time) (map[string]upstreamStatusRecord, error) {
	get := func(path string, auth bool) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		if auth {
			if site.AccessToken == "" || site.UserID <= 0 {
				return nil, errors.New("缺少上游状态访问令牌或用户 ID")
			}
			req.Header.Set("Authorization", site.AccessToken)
			req.Header.Set("New-Api-User", strconv.Itoa(site.UserID))
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s: HTTP %d", path, resp.StatusCode)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, upstreamStatusMaxBodyBytes+1))
		if err != nil {
			return nil, err
		}
		if len(body) > upstreamStatusMaxBodyBytes {
			return nil, errors.New("上游状态响应超过 4 MiB")
		}
		return body, nil
	}
	switch domain {
	case "aicost.me":
		out := map[string]upstreamStatusRecord{}
		for _, category := range []string{"image", "video", "language"} {
			body, err := get("/api/dashboard/success_rate?window_minutes=1440&limit=2000&category="+category, true)
			if err != nil {
				return nil, err
			}
			recs, err := parseAicostStatus(category, body, now)
			if err != nil {
				return nil, err
			}
			for k, v := range recs {
				out[k] = v
			}
		}
		return out, nil
	case "megaviews.top":
		body, err := get("/api/pricing/model_status", false)
		if err != nil {
			return nil, err
		}
		return parseMegaStatus(body, now)
	case "cangyuansuanli.cn":
		history, err := get("/api/pricing/video-history", false)
		if err != nil {
			return nil, err
		}
		var monitors []byte
		if site.AccessToken != "" {
			if monitors, err = get("/api/channel-monitors", true); err != nil {
				monitors = nil
				slog.Warn("upstream_model_status_monitors_failed", "upstream", domain, "error", err)
			}
		}
		recs, err := parseCangyuanStatus(monitors, history, now)
		if err != nil && monitors != nil {
			// 监控接口出错（如令牌失效回 success:false）不连带丢掉匿名可读的视频历史。
			slog.Warn("upstream_model_status_monitors_failed", "upstream", domain, "error", err)
			return parseCangyuanStatus(nil, history, now)
		}
		return recs, err
	default:
		return nil, errors.New("未知上游状态来源")
	}
}

func (s *UpstreamModelStatusService) hasRecords() bool {
	for _, recs := range s.records {
		if len(recs) > 0 {
			return true
		}
	}
	return false
}

// rebuild 返回匹配到状态的模型数；失败返回 -1（保留上一版视图）。
func (s *UpstreamModelStatusService) rebuild(ctx context.Context) int {
	accounts, err := s.accounts.ListActive(ctx)
	if err != nil {
		slog.Warn("upstream_model_status_rebuild_failed", "error", err)
		return -1
	}
	cache, err := s.channels.loadCache(ctx)
	if err != nil {
		slog.Warn("upstream_model_status_rebuild_failed", "error", err)
		return -1
	}
	groups, err := s.channels.groupRepo.ListActive(ctx)
	if err != nil {
		slog.Warn("upstream_model_status_rebuild_failed", "error", err)
		return -1
	}
	activeGroups := make(map[int64]*Group, len(groups))
	for i := range groups {
		activeGroups[groups[i].ID] = &groups[i]
	}
	eligible := make([]Account, 0, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		if a.IsSchedulable() {
			eligible = append(eligible, *a)
		}
	}
	view := &upstreamStatusView{byHost: maps.Clone(s.records), byModel: make(map[upstreamStatusKey][]UpstreamModelStatus), compositeTargets: make(map[int64][]int64), renamed: make(map[int64][]CompositeModelRoute)}
	// 分阶段计数用于定位零匹配：哪一层输入为空、或账号上游域名与快照对不上。
	refModels, refHosts := 0, map[string]int{}
	for gid, platforms := range cache.upstreamRefs(eligible, activeGroups, s.channels.pricingService) {
		for platform, models := range platforms {
			for model, refs := range models {
				refModels++
				var found []UpstreamModelStatus
				for _, ref := range refs {
					refHosts[ref.Host]++
					if st := s.lookup(ref); st != nil {
						found = append(found, *st)
					}
				}
				if len(found) > 0 {
					view.byModel[upstreamStatusKey{gid, platform, strings.ToLower(strings.TrimSpace(model))}] = found
				}
			}
		}
	}
	for gid, p := range cache.groupPlatform {
		if p != PlatformComposite {
			continue
		}
		targets, err := s.targets.ListByCompositeGroup(ctx, gid, false)
		if err != nil {
			slog.Warn("upstream_model_status_targets_failed", "group_id", gid, "error", err)
			return -1
		}
		routes, err := s.routes.ListByGroup(ctx, gid, false)
		if err != nil {
			slog.Warn("upstream_model_status_routes_failed", "group_id", gid, "error", err)
			return -1
		}
		for _, r := range routes {
			if r.Enabled && r.UpstreamModel != "" && (r.MatchType == CompositeRouteMatchPrefix || r.UpstreamModel != r.PublicModel) {
				view.renamed[gid] = append(view.renamed[gid], r)
			}
		}
		for _, t := range orderedCompositeTargets(targets) {
			if t.Enabled && t.DeletedAt == nil && t.TargetGroup != nil && t.TargetGroup.IsActive() {
				view.compositeTargets[gid] = append(view.compositeTargets[gid], t.TargetGroupID)
			}
		}
	}
	s.view.Store(view)
	recordCounts := map[string]int{}
	for host, recs := range s.records {
		recordCounts[host] = len(recs)
	}
	slog.Info("upstream_model_status_resolved", "matched_models", len(view.byModel),
		"accounts", len(accounts), "eligible_accounts", len(eligible), "active_groups", len(groups),
		"channels", len(cache.byID), "ref_models", refModels, "ref_hosts", refHosts, "records", recordCounts)
	return len(view.byModel)
}
