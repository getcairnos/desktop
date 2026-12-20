package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	diagNotifyCooldown    = 5 * time.Minute
	diagNotifyMaxEntries  = 64
	diagFlushDNSTimeout   = 5 * time.Second
)

var validDiagCategoryRegex = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// DiagAutoFixSnapshot summarizes local conflict counts before/after auto-fix.
type DiagAutoFixSnapshot struct {
	SystemProxyConflict bool     `json:"system_proxy_conflict"`
	EnvProxyConflict    bool     `json:"env_proxy_conflict"`
	HostsConflictCount  int      `json:"hosts_conflict_count"`
	ThirdPartyVPNCount  int      `json:"third_party_vpn_count"`
	ThirdPartyVPNNames  []string `json:"third_party_vpn_names,omitempty"`
	TotalIssues         int      `json:"total_issues"`
}

// DiagAutoFixAction records one concrete repair step executed during auto-fix.
type DiagAutoFixAction struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Applied bool   `json:"applied"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail"`
}

// DiagAutoFixResult is returned by POST /api/diag/auto-fix.
type DiagAutoFixResult struct {
	OK               bool                `json:"ok"`
	Before           DiagAutoFixSnapshot `json:"before"`
	After            DiagAutoFixSnapshot `json:"after"`
	Actions          []DiagAutoFixAction `json:"actions"`
	ThirdPartyGuides []string            `json:"third_party_guides,omitempty"`
	FixedCount       int                 `json:"fixed_count"`
	RemainingCount   int                 `json:"remaining_count"`
	Message          string              `json:"message"`
}

// DiagNotifyAdminResult is returned by POST /api/diag/notify-admin.
type DiagNotifyAdminResult struct {
	OK        bool   `json:"ok"`
	DiagCode  string `json:"diag_code,omitempty"`
	Notified  bool   `json:"notified"`
	Throttled bool   `json:"throttled,omitempty"`
	Message   string `json:"message"`
}

type diagNotifyRecord struct {
	at       time.Time
	diagCode string
	inFlight bool
}

var (
	diagNotifyMu      sync.Mutex
	diagNotifyHistory = map[string]diagNotifyRecord{}

	// Testable hooks for hermetic unit testing.
	diagCollectConflictsFn = CollectLocalOSConflicts
	diagFlushDNSFn         = FlushDNS
	diagNowFn              = time.Now
)

func resetDiagNotifyCooldownForTest() {
	diagNotifyMu.Lock()
	diagNotifyHistory = map[string]diagNotifyRecord{}
	diagNotifyMu.Unlock()
}

func summarizeConflictsForAutoFix(c LocalOSConflictSnapshot) DiagAutoFixSnapshot {
	names := make([]string, 0, len(c.ConflictingAdapters))
	for _, a := range c.ConflictingAdapters {
		n := strings.TrimSpace(a.Name)
		if n != "" {
			names = append(names, n)
		}
	}
	sysConflict := c.SystemProxy.HasConflict
	envConflict := c.EnvProxy.HasConflict
	hostsCnt := len(c.HostsOverrideDomains)
	if hostsCnt == 0 && c.HostsFile.HasAIOverride {
		hostsCnt = len(c.HostsFile.AIDomainOverrides)
	}
	total := 0
	if sysConflict {
		total++
	}
	if envConflict {
		total++
	}
	if hostsCnt > 0 {
		total++
	}
	if len(names) > 0 {
		total++
	}
	return DiagAutoFixSnapshot{
		SystemProxyConflict: sysConflict,
		EnvProxyConflict:    envConflict,
		HostsConflictCount:  hostsCnt,
		ThirdPartyVPNCount:  len(names),
		ThirdPartyVPNNames:  names,
		TotalIssues:         total,
	}
}

// RunDiagAutoFix inspects local network conflicts, automatically repairs safe items
// (stale system proxy, env proxy, hosts conflicts, DNS cache flush), provides plain-language
// guidance for third-party proxy software, and re-tests immediately.
func (a *AppController) RunDiagAutoFix(ctx context.Context) DiagAutoFixResult {
	a.mu.RLock()
	routerIP := a.routerIP
	connected := a.busState == BusStateConnected
	a.mu.RUnlock()
	rtSt := a.GetRoamingTunnelStatus()
	ownRoaming := rtSt.TunnelConnected || rtSt.TunActive

	beforeRaw := diagCollectConflictsFn(routerIP, connected, ownRoaming)
	before := summarizeConflictsForAutoFix(beforeRaw)

	actions := make([]DiagAutoFixAction, 0, 4)

	// 1. Clean stale local system proxy if conflicting.
	if before.SystemProxyConflict {
		res, err := a.RepairSystemProxy()
		if err != nil {
			actions = append(actions, DiagAutoFixAction{
				Key:     "system_proxy",
				Title:   "清理失效本机系统代理残留",
				Applied: true,
				OK:      false,
				Detail:  err.Error(),
			})
		} else {
			actions = append(actions, DiagAutoFixAction{
				Key:     "system_proxy",
				Title:   "清理失效本机系统代理残留",
				Applied: true,
				OK:      res.OK,
				Detail:  res.Message,
			})
		}
	}

	// 2. Clean conflicting user env proxy variables if present.
	if before.EnvProxyConflict {
		res, err := a.RepairEnvProxy()
		if err != nil {
			actions = append(actions, DiagAutoFixAction{
				Key:     "env_proxy",
				Title:   "清理终端环境变量代理残留",
				Applied: true,
				OK:      false,
				Detail:  err.Error(),
			})
		} else {
			actions = append(actions, DiagAutoFixAction{
				Key:     "env_proxy",
				Title:   "清理终端环境变量代理残留",
				Applied: true,
				OK:      res.OK,
				Detail:  res.Message,
			})
		}
	}

	// 3. Clean AI conflict hosts entries if present (reuses AppController.CleanHostsConflicts atomic UAC guard).
	if before.HostsConflictCount > 0 {
		hRes, hErr := a.CleanHostsConflicts()
		if hErr != nil {
			actions = append(actions, DiagAutoFixAction{
				Key:     "hosts_clean",
				Title:   "清理冲突 hosts 域名指向",
				Applied: true,
				OK:      false,
				Detail:  hErr.Error(),
			})
		} else {
			actions = append(actions, DiagAutoFixAction{
				Key:     "hosts_clean",
				Title:   "清理冲突 hosts 域名指向",
				Applied: true,
				OK:      hRes.OK,
				Detail:  hRes.Message,
			})
		}
	}

	// 4. Flush Windows DNS cache with an independent short timeout (never starved by UAC waits).
	dnsCtx, cancel := context.WithTimeout(context.Background(), diagFlushDNSTimeout)
	defer cancel()
	dnsRes := diagFlushDNSFn(dnsCtx)
	dnsDetail := "已刷新本机 DNS 缓存"
	if !dnsRes.OK {
		dnsDetail = "刷新 DNS 缓存未成功：" + strings.TrimSpace(dnsRes.Output)
	}
	actions = append(actions, DiagAutoFixAction{
		Key:     "flush_dns",
		Title:   "刷新本机 DNS 缓存",
		Applied: true,
		OK:      dnsRes.OK,
		Detail:  dnsDetail,
	})

	// 5. Re-collect after fixes.
	afterRaw := diagCollectConflictsFn(routerIP, connected, ownRoaming)
	after := summarizeConflictsForAutoFix(afterRaw)

	guides := make([]string, 0)
	if after.ThirdPartyVPNCount > 0 {
		guides = append(guides, fmt.Sprintf(
			"检测到本机仍在运行其他代理/加速软件（%s），为避免抢占网络出口，请在电脑右下角托盘先完全退出该软件后再重试。",
			strings.Join(after.ThirdPartyVPNNames, "、"),
		))
	}

	fixedCount := before.TotalIssues - after.TotalIssues
	if fixedCount < 0 {
		fixedCount = 0
	}

	failedActions := 0
	for _, act := range actions {
		if act.Applied && !act.OK {
			failedActions++
		}
	}
	overallOK := failedActions == 0

	msg := ""
	switch {
	case !overallOK:
		msg = fmt.Sprintf("部分修复步骤未完成（%d 项失败或已取消），请查看下方明细后重试。", failedActions)
	case before.TotalIssues == 0 && after.TotalIssues == 0:
		msg = "本机网络环境干净，已顺便刷新 DNS 缓存。"
	case after.TotalIssues == 0:
		msg = fmt.Sprintf("已自动修复 %d 项本机冲突并复测通过，当前网络环境正常。", fixedCount)
	case fixedCount > 0:
		msg = fmt.Sprintf("已自动修复 %d 项冲突，另有 %d 项需按下方提示手动关闭第三方代理软件。", fixedCount, after.TotalIssues)
	default:
		msg = fmt.Sprintf("已完成 DNS 刷新与复测，仍有 %d 项冲突需按下方提示处理。", after.TotalIssues)
	}

	return DiagAutoFixResult{
		OK:               overallOK,
		Before:           before,
		After:            after,
		Actions:          actions,
		ThirdPartyGuides: guides,
		FixedCount:       fixedCount,
		RemainingCount:   after.TotalIssues,
		Message:          msg,
	}
}

// NotifyAdminIssue reports a sanitized connectivity/route issue to the router so the router
// notifies the admin with a CRND-* diagnostic code. Deduplicated per category for 5 minutes.
func (a *AppController) NotifyAdminIssue(ctx context.Context, summary, category string) (DiagNotifyAdminResult, int) {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	clientName := strings.TrimSpace(a.clientName)
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return DiagNotifyAdminResult{
			OK:      false,
			Message: "尚未配对成蹊路由器，暂无法向管理员上报异常",
		}, http.StatusUnauthorized
	}

	cat := strings.ToLower(strings.TrimSpace(category))
	if !validDiagCategoryRegex.MatchString(cat) {
		cat = "route_fluctuation"
	}
	sum := strings.TrimSpace(summary)
	if sum == "" {
		sum = "成员端检测到路由器线路波动，请管理员协助检查"
	}
	if len([]rune(sum)) > 240 {
		sum = string([]rune(sum)[:240])
	}
	if clientName == "" {
		clientName = "CairnHelper-PC"
	}

	now := diagNowFn()
	cooldownKey := creds.RouterIP + "|" + cat

	// Atomically prune expired entries, check cooldown/inFlight, and reserve slot under lock to prevent TOCTOU races.
	diagNotifyMu.Lock()
	for k, rec := range diagNotifyHistory {
		if !rec.inFlight && now.Sub(rec.at) >= diagNotifyCooldown {
			delete(diagNotifyHistory, k)
		}
	}
	if prev, ok := diagNotifyHistory[cooldownKey]; ok && (prev.inFlight || now.Sub(prev.at) < diagNotifyCooldown) {
		diagNotifyMu.Unlock()
		return DiagNotifyAdminResult{
			OK:        true,
			DiagCode:  prev.diagCode,
			Notified:  false,
			Throttled: true,
			Message:   "路由器线路波动，已自动通知管理员处理（5 分钟内不重复打扰）",
		}, http.StatusOK
	}
	// Cap map size against unbounded growth.
	if len(diagNotifyHistory) >= diagNotifyMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, rec := range diagNotifyHistory {
			if rec.inFlight {
				continue
			}
			if oldestKey == "" || rec.at.Before(oldestAt) {
				oldestKey = k
				oldestAt = rec.at
			}
		}
		if oldestKey != "" {
			delete(diagNotifyHistory, oldestKey)
		}
	}
	diagNotifyHistory[cooldownKey] = diagNotifyRecord{
		at:       now,
		inFlight: true,
	}
	diagNotifyMu.Unlock()

	rc := NewRouterClientForCreds(*creds)
	endpoint := rc.baseURL() + "/api/host/report-issue"
	payload := map[string]any{
		"summary":     sum,
		"client_name": clientName,
		"category":    cat,
	}
	parsed, _, status, err := rc.doJSON(ctx, http.MethodPost, endpoint, creds.McpToken, payload, 6*time.Second)
	if err != nil {
		// Roll back reserved slot on failure so callers can retry.
		diagNotifyMu.Lock()
		if cur, ok := diagNotifyHistory[cooldownKey]; ok && cur.inFlight {
			delete(diagNotifyHistory, cooldownKey)
		}
		diagNotifyMu.Unlock()
		if status <= 0 {
			status = http.StatusBadGateway
		}
		return DiagNotifyAdminResult{
			OK:      false,
			Message: fmt.Sprintf("暂无法联系路由器上报异常：%v", err),
		}, status
	}

	inner := nestedPayload(parsed)
	diagCode := firstString(inner, "diag_code")
	if diagCode == "" {
		diagCode = firstString(parsed, "diag_code")
	}
	notified := true
	if b, ok := mapBool(inner, "notified"); ok {
		notified = b
	} else if b, ok := mapBool(parsed, "notified"); ok {
		notified = b
	}

	diagNotifyMu.Lock()
	diagNotifyHistory[cooldownKey] = diagNotifyRecord{
		at:       now,
		diagCode: diagCode,
		inFlight: false,
	}
	diagNotifyMu.Unlock()

	msg := "路由器线路波动，已自动通知管理员处理"
	if diagCode != "" {
		msg = fmt.Sprintf("已通知管理员处理（诊断编号：%s）", diagCode)
	}
	return DiagNotifyAdminResult{
		OK:       true,
		DiagCode: diagCode,
		Notified: notified,
		Message:  msg,
	}, http.StatusOK
}

func (wp *WebPanelServer) handleDiagAutoFix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.RunDiagAutoFix(ctx))
}

func (wp *WebPanelServer) handleDiagNotifyAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Summary  string `json:"summary"`
		Category string `json:"category"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	res, status := wp.app.NotifyAdminIssue(ctx, req.Summary, req.Category)
	writeJSON(w, status, res)
}
