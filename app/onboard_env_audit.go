package main

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// LocalAIEnvAuditItem describes one deterministic check in Stage 6 (local AI client environment audit).
type LocalAIEnvAuditItem struct {
	Key       string   `json:"key"`      // "env_proxy" | "system_proxy" | "virtual_adapter" | "exit_profile"
	Category  string   `json:"category"` // "env_proxy" | "system_proxy" | "virtual_adapter" | "exit_profile"
	Status    string   `json:"status"`   // "ok" | "warn" | "error"
	Title     string   `json:"title"`
	Detail    string   `json:"detail"`
	Reason    string   `json:"reason,omitempty"`
	Cleanable bool     `json:"cleanable"`
	Values    []string `json:"values,omitempty"`
}

// LocalAIEnvAuditReport is the read-only Stage 6 audit summary (exposed via WebUI and onboard_env_audit MCP).
type LocalAIEnvAuditReport struct {
	OK             bool                  `json:"ok"`
	Clean          bool                  `json:"clean"`
	IssueCount     int                   `json:"issue_count"`
	CleanableCount int                   `json:"cleanable_count"`
	CheckedAt      string                `json:"checked_at"`
	Summary        string                `json:"summary"`
	Items          []LocalAIEnvAuditItem `json:"items"`
	HasBackup      bool                  `json:"has_backup"`
	BackupSummary  string                `json:"backup_summary,omitempty"`
}

// LocalAIEnvCleanRequest requires explicit user confirmation before touching user env vars or system proxy.
type LocalAIEnvCleanRequest struct {
	Confirmed        bool `json:"confirmed"`
	CleanEnvProxy    bool `json:"clean_env_proxy"`
	CleanSystemProxy bool `json:"clean_system_proxy"`
}

// LocalAIEnvCleanResult is returned by POST /api/onboard/env-audit/clean.
type LocalAIEnvCleanResult struct {
	OK           bool                  `json:"ok"`
	CleanedItems []string              `json:"cleaned_items,omitempty"`
	Message      string                `json:"message,omitempty"`
	Error        string                `json:"error,omitempty"`
	Audit        LocalAIEnvAuditReport `json:"audit"`
}

type localAIEnvAuditDeps struct {
	readUserEnvProxy   func() map[string]string
	readProcessEnv     func(key string) string
	readSystemProxyRaw func() SystemProxyBackup
	dialProxyPort      func(hostPort string) bool
	collectConflicts   func() LocalOSConflictSnapshot
	fetchExitProfile   func(ctx context.Context) ExitProfileFetchResult
	roamingActivePort  func() (bool, int)
	readBackupStatus   func() (bool, string)
}

func probeLoopbackPortReachable(hostPort string) bool {
	conn, err := net.DialTimeout("tcp", hostPort, 350*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func extractProxyHostPort(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "=") {
		for _, part := range strings.Split(s, ";") {
			if _, val, ok := strings.Cut(part, "="); ok {
				s = strings.TrimSpace(val)
				break
			}
		}
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u == nil || strings.TrimSpace(u.Host) == "" {
		return ""
	}
	return u.Host
}

func isOwnCairnRoamingProxy(proxyServer string, roamingActive bool, roamingPort int) bool {
	if !roamingActive || roamingPort <= 0 {
		return false
	}
	hp := strings.ToLower(strings.TrimSpace(extractProxyHostPort(proxyServer)))
	expected := fmt.Sprintf("127.0.0.1:%d", roamingPort)
	expectedLocalhost := fmt.Sprintf("localhost:%d", roamingPort)
	return hp == expected || hp == expectedLocalhost
}

// fetchExitProfileFromAppOrCache queries the router exit profile via AppController when available,
// or falls back to local pairing.json (strictly RFC1918) for --mcp-local-stdio mode where app == nil.
func fetchExitProfileFromAppOrCache(
	ctx context.Context,
	app *AppController,
	pairingPath string,
	fetchFn func(ctx context.Context, baseURL, token string) ExitProfileFetchResult,
) ExitProfileFetchResult {
	if app != nil {
		vm := app.VaultManager()
		if vm != nil && vm.fetchExitProfileFn != nil {
			return vm.fetchExitProfileFn(ctx)
		}
	}
	if strings.TrimSpace(pairingPath) == "" {
		pairingPath = GetPairingCachePath()
	}
	cached, err := ReadPairingCacheAt(pairingPath)
	if err != nil || cached == nil || strings.TrimSpace(cached.McpToken) == "" || strings.TrimSpace(cached.RouterIP) == "" {
		return ExitProfileFetchResult{OK: false, Paired: false, Message: "尚未配对路由器"}
	}
	cleanIP, vErr := validateRFC1918IP(cached.RouterIP)
	if vErr != nil {
		return ExitProfileFetchResult{OK: false, Paired: false, Message: "本地配对记录中的路由器地址无效"}
	}
	port := cached.RouterPort
	if port <= 0 || port > 65535 {
		port = 80
	}
	if fetchFn == nil {
		fetchFn = FetchRouterExitProfile
	}
	return fetchFn(ctx, RouterBaseURL(cleanIP, port), strings.TrimSpace(cached.McpToken))
}

func buildLocalAIEnvAuditDeps(app *AppController) localAIEnvAuditDeps {
	return buildLocalAIEnvAuditDepsWithPaths(app, GetPairingCachePath(), GetHelperSettingsPath(), FetchRouterExitProfile)
}

func buildLocalAIEnvAuditDepsWithPaths(
	app *AppController,
	pairingPath string,
	settingsPath string,
	fetchExitFn func(ctx context.Context, baseURL, token string) ExitProfileFetchResult,
) localAIEnvAuditDeps {
	var rOps RepairOps = windowsRepairOps{}
	var rMgr *RepairManager
	if app != nil && app.repair != nil {
		rMgr = app.repair
		if rMgr.ops != nil {
			rOps = rMgr.ops
		}
	}
	return localAIEnvAuditDeps{
		readUserEnvProxy:   rOps.ReadUserEnvProxy,
		readProcessEnv:     os.Getenv,
		readSystemProxyRaw: rOps.ReadSystemProxyRaw,
		dialProxyPort:      probeLoopbackPortReachable,
		collectConflicts: func() LocalOSConflictSnapshot {
			if app != nil {
				app.mu.RLock()
				routerIP := app.routerIP
				paired := app.creds != nil && strings.TrimSpace(app.creds.McpToken) != ""
				app.mu.RUnlock()
				roamingActive := app.isOwnRoamingActive()
				if rMgr != nil {
					return rMgr.Status(routerIP, paired, roamingActive).Conflicts
				}
				return CollectLocalOSConflictsWithTrusted(routerIP, paired, roamingActive, app.GetTrustedVirtualAdapters())
			}
			// Standalone --mcp-local-stdio mode: load user's trusted virtual adapter whitelist & pairing state from disk.
			trusted := ReadHelperSettingsAt(settingsPath).TrustedVirtualAdapters
			routerIP := ""
			paired := false
			if cached, err := ReadPairingCacheAt(pairingPath); err == nil && cached != nil && strings.TrimSpace(cached.McpToken) != "" {
				routerIP = strings.TrimSpace(cached.RouterIP)
				paired = true
			}
			return CollectLocalOSConflictsWithTrusted(routerIP, paired, false, trusted)
		},
		fetchExitProfile: func(ctx context.Context) ExitProfileFetchResult {
			return fetchExitProfileFromAppOrCache(ctx, app, pairingPath, fetchExitFn)
		},
		roamingActivePort: func() (bool, int) {
			if app == nil {
				return false, 0
			}
			return app.isOwnRoamingActive(), app.getRoamingProxyPort()
		},
		readBackupStatus: func() (bool, string) {
			bPath := GetRepairBackupPath()
			if rMgr != nil && strings.TrimSpace(rMgr.backupPath) != "" {
				bPath = rMgr.backupPath
			}
			if b, err := ReadRepairBackupAt(bPath); err == nil && b != nil {
				return true, formatRepairBackupSummary(b)
			}
			return false, ""
		},
	}
}

// RunLocalAIEnvAudit performs a strictly read-only audit of local AI client interference factors (Stage 6).
func RunLocalAIEnvAudit(ctx context.Context, deps localAIEnvAuditDeps) LocalAIEnvAuditReport {
	if ctx == nil {
		ctx = context.Background()
	}
	items := make([]LocalAIEnvAuditItem, 0, 4)
	issueCount := 0
	cleanableCount := 0

	// 1. Residual proxy environment variables (HKCU user env + current process env)
	// Align with doctor.go: standalone NO_PROXY / no_proxy without any actual HTTP_PROXY /
	// HTTPS_PROXY / ALL_PROXY is benign and must NOT trigger a false-positive warning.
	envSeen := map[string]string{}
	hasActualProxy := false
	recordEnvProxy := func(k, v string) {
		val := strings.TrimSpace(v)
		if val == "" {
			return
		}
		if strings.EqualFold(strings.TrimSpace(k), "NO_PROXY") {
			return
		}
		if _, exists := envSeen[k]; !exists {
			envSeen[k] = val
		}
		hasActualProxy = true
	}
	if deps.readUserEnvProxy != nil {
		for k, v := range deps.readUserEnvProxy() {
			recordEnvProxy(k, v)
		}
	}
	if deps.readProcessEnv != nil {
		for _, k := range repairEnvProxyKeys {
			recordEnvProxy(k, deps.readProcessEnv(k))
		}
	}
	if hasActualProxy && len(envSeen) > 0 {
		keys := make([]string, 0, len(envSeen))
		for k := range envSeen {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		vals := make([]string, 0, len(keys))
		for _, k := range keys {
			vals = append(vals, fmt.Sprintf("%s=%s", k, envSeen[k]))
		}
		issueCount++
		cleanableCount++
		items = append(items, LocalAIEnvAuditItem{
			Key:       "env_proxy",
			Category:  "env_proxy",
			Status:    "warn",
			Title:     "残留代理环境变量",
			Detail:    fmt.Sprintf("发现 %d 个代理环境变量（%s）", len(vals), strings.Join(keys, ", ")),
			Reason:    "Claude Code / Cursor / Codex 等 AI 客户端会优先读取这些变量，容易导致流量被旧端口劫持或报错断连。",
			Cleanable: true,
			Values:    vals,
		})
	} else {
		items = append(items, LocalAIEnvAuditItem{
			Key:       "env_proxy",
			Category:  "env_proxy",
			Status:    "ok",
			Title:     "代理环境变量",
			Detail:    "未发现冲突代理环境变量（HTTP_PROXY / HTTPS_PROXY / ALL_PROXY）",
			Cleanable: false,
		})
	}

	// 2. Conflicting Windows system proxy
	roamingActive, roamingPort := false, 0
	if deps.roamingActivePort != nil {
		roamingActive, roamingPort = deps.roamingActivePort()
	}
	var sysProxy SystemProxyBackup
	if deps.readSystemProxyRaw != nil {
		sysProxy = deps.readSystemProxyRaw()
	}
	sysEnabled := sysProxy.HasProxyEnable && sysProxy.ProxyEnable != 0
	pacSet := sysProxy.HasAutoConfigURL && strings.TrimSpace(sysProxy.AutoConfigURL) != ""
	if (sysEnabled && !isOwnCairnRoamingProxy(sysProxy.ProxyServer, roamingActive, roamingPort)) || pacSet {
		vals := make([]string, 0, 2)
		detail := "系统代理已开启"
		reason := "路由器已接管全网固定出口，开启外部系统代理会导致桌面 AI 客户端走错出口或连接超时。"
		if sysEnabled && strings.TrimSpace(sysProxy.ProxyServer) != "" {
			vals = append(vals, "ProxyServer="+strings.TrimSpace(sysProxy.ProxyServer))
			detail = fmt.Sprintf("系统代理指向 %s", strings.TrimSpace(sysProxy.ProxyServer))
			if hp := extractProxyHostPort(sysProxy.ProxyServer); hp != "" && deps.dialProxyPort != nil && !deps.dialProxyPort(hp) {
				detail += "（端口已失效）"
				reason = "该代理端口当前无服务监听，会导致桌面 AI 客户端与浏览器直接报连接失败。"
			}
		}
		if pacSet {
			vals = append(vals, "AutoConfigURL="+strings.TrimSpace(sysProxy.AutoConfigURL))
			if !sysEnabled {
				detail = "检测到系统 PAC 自动代理脚本"
			}
		}
		issueCount++
		cleanableCount++
		items = append(items, LocalAIEnvAuditItem{
			Key:       "system_proxy",
			Category:  "system_proxy",
			Status:    "warn",
			Title:     "冲突系统代理",
			Detail:    detail,
			Reason:    reason,
			Cleanable: true,
			Values:    vals,
		})
	} else {
		detail := "系统代理未开启，无劫持风险"
		if sysEnabled && isOwnCairnRoamingProxy(sysProxy.ProxyServer, roamingActive, roamingPort) {
			detail = fmt.Sprintf("当前由本机随身护航代理（127.0.0.1:%d）托管，正常", roamingPort)
		}
		items = append(items, LocalAIEnvAuditItem{
			Key:       "system_proxy",
			Category:  "system_proxy",
			Status:    "ok",
			Title:     "系统代理",
			Detail:    detail,
			Cleanable: false,
		})
	}

	// 3. Conflicting third-party virtual adapters (respects trusted whitelist; never kills processes)
	var conflicts LocalOSConflictSnapshot
	if deps.collectConflicts != nil {
		conflicts = deps.collectConflicts()
	}
	if len(conflicts.ConflictingAdapters) > 0 {
		names := make([]string, 0, len(conflicts.ConflictingAdapters))
		for _, ad := range conflicts.ConflictingAdapters {
			label := strings.TrimSpace(ad.Name)
			if label == "" {
				label = strings.TrimSpace(ad.Description)
			}
			if label != "" {
				names = append(names, label)
			}
		}
		issueCount++
		items = append(items, LocalAIEnvAuditItem{
			Key:       "virtual_adapter",
			Category:  "virtual_adapter",
			Status:    "warn",
			Title:     "第三方虚拟网卡冲突",
			Detail:    fmt.Sprintf("检测到 %d 个第三方虚拟网卡：%s", len(names), strings.Join(names, "、")),
			Reason:    "第三方客户端接管路由会导致流量绕开路由器固定出口；请手动关闭对应软件，或确认属于办公软件后在设置中忽略（助手不会强杀进程）。",
			Cleanable: false,
			Values:    names,
		})
	} else {
		items = append(items, LocalAIEnvAuditItem{
			Key:       "virtual_adapter",
			Category:  "virtual_adapter",
			Status:    "ok",
			Title:     "虚拟网卡",
			Detail:    "未检测到冲突第三方虚拟网卡",
			Cleanable: false,
		})
	}

	// 4. Router fixed exit readiness
	var exitRes ExitProfileFetchResult
	if deps.fetchExitProfile != nil {
		exitRes = deps.fetchExitProfile(ctx)
	}
	if exitRes.OK && exitRes.Profile != nil && exitRes.Profile.Ready && exitRes.Profile.Online && !exitRes.Profile.DriftDetected {
		loc := strings.TrimSpace(exitRes.Profile.CountryCode)
		if exitRes.Profile.City != "" {
			loc = strings.TrimSpace(loc + " · " + exitRes.Profile.City)
		}
		detail := "路由器固定出口已就绪"
		if loc != "" {
			detail += "（" + loc + "）"
		}
		items = append(items, LocalAIEnvAuditItem{
			Key:       "exit_profile",
			Category:  "exit_profile",
			Status:    "ok",
			Title:     "路由器固定出口",
			Detail:    detail,
			Cleanable: false,
		})
	} else {
		status := "warn"
		detail := "路由器固定出口尚未就绪"
		reason := "请先完成路由器配对并确认固定出口线路在线，避免本机直连触发账号异常。"
		if !exitRes.Paired {
			detail = "尚未配对路由器"
		} else if exitRes.Profile != nil && exitRes.Profile.DriftDetected {
			status = "error"
			detail = "检测到出口 IP 漂移"
			reason = "当前出口与锁定落地 IP 不一致，请先在路由器管理台检查前置中转节点。"
		} else if strings.TrimSpace(exitRes.Message) != "" {
			detail = strings.TrimSpace(exitRes.Message)
		}
		issueCount++
		items = append(items, LocalAIEnvAuditItem{
			Key:       "exit_profile",
			Category:  "exit_profile",
			Status:    status,
			Title:     "路由器固定出口",
			Detail:    detail,
			Reason:    reason,
			Cleanable: false,
		})
	}

	hasBackup, backupSummary := false, ""
	if deps.readBackupStatus != nil {
		hasBackup, backupSummary = deps.readBackupStatus()
	}

	summary := "本机 AI 客户端环境干净，固定出口已就绪，可放心使用 Claude Code / Cursor / Codex。"
	if issueCount > 0 {
		if cleanableCount > 0 {
			summary = fmt.Sprintf("发现 %d 项环境问题（其中 %d 项支持确认后一键清理并自动备份）。", issueCount, cleanableCount)
		} else {
			summary = fmt.Sprintf("发现 %d 项待处理提醒，请按下方提示排查。", issueCount)
		}
	}

	return LocalAIEnvAuditReport{
		OK:             true,
		Clean:          issueCount == 0,
		IssueCount:     issueCount,
		CleanableCount: cleanableCount,
		CheckedAt:      time.Now().Format(time.RFC3339),
		Summary:        summary,
		Items:          items,
		HasBackup:      hasBackup,
		BackupSummary:  backupSummary,
	}
}

// CleanLocalAIEnv safely clears user-level proxy env vars and/or conflicting Windows system proxy after explicit confirmation.
// It NEVER touches HKLM system variables and NEVER kills third-party processes.
func CleanLocalAIEnv(ctx context.Context, app *AppController, req LocalAIEnvCleanRequest) LocalAIEnvCleanResult {
	auditBefore := RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(app))
	if !req.Confirmed {
		return LocalAIEnvCleanResult{
			OK:    false,
			Error: "安全限制：必须先经用户明确确认（confirmed=true）后才允许清理环境变量或系统代理。",
			Audit: auditBefore,
		}
	}
	if !req.CleanEnvProxy && !req.CleanSystemProxy {
		return LocalAIEnvCleanResult{
			OK:    false,
			Error: "请至少选择一项需要清理的项目（代理环境变量或系统代理）。",
			Audit: auditBefore,
		}
	}

	var rMgr *RepairManager
	if app != nil && app.repair != nil {
		rMgr = app.repair
	} else {
		rMgr = NewRepairManager("", nil)
	}

	var cleaned []string
	var errs []string

	if req.CleanEnvProxy {
		res, err := rMgr.RepairEnvProxy()
		if err != nil {
			errs = append(errs, "清理用户代理环境变量失败："+err.Error())
		} else {
			cleaned = append(cleaned, res.AppliedItems...)
			if len(res.AppliedItems) == 0 {
				cleaned = append(cleaned, "用户级代理环境变量已确认清空")
			}
		}
	}
	if req.CleanSystemProxy {
		res, err := rMgr.RepairSystemProxy()
		if err != nil {
			errs = append(errs, "关闭冲突系统代理失败："+err.Error())
		} else {
			cleaned = append(cleaned, res.AppliedItems...)
		}
	}

	auditAfter := RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(app))
	if len(errs) > 0 {
		return LocalAIEnvCleanResult{
			OK:           false,
			CleanedItems: cleaned,
			Error:        strings.Join(errs, "；"),
			Audit:        auditAfter,
		}
	}

	msg := "已自动备份原有设置并完成清理，不会影响系统关键变量或第三方进程；如需恢复可随时一键还原。"
	return LocalAIEnvCleanResult{
		OK:           true,
		CleanedItems: cleaned,
		Message:      msg,
		Audit:        auditAfter,
	}
}
