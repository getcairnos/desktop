package main

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const maxDiagSummaryLines = 12

// OnboardDiagSummaryFields holds structured sanitized telemetry for customer support / WorkBuddy.
// Strictly excludes public IPs, tokens, passwords, accounts, or private credentials.
type OnboardDiagSummaryFields struct {
	HelperVersion         string `json:"helper_version"`
	Platform              string `json:"platform"`
	ConnectionMode        string `json:"connection_mode"` // "lan_direct" | "roaming_tunnel" | "unpaired" | "offline"
	RouterVersion         string `json:"router_version,omitempty"`
	ExitRegion            string `json:"exit_region,omitempty"`
	ExitOnline            bool   `json:"exit_online"`
	ExitReady             bool   `json:"exit_ready"`
	ExitDrift             bool   `json:"exit_drift"`
	SystemProxyConflict   bool   `json:"system_proxy_conflict"`
	EnvProxyConflictCount int    `json:"env_proxy_conflict_count"`
	ConflictAdapterCount  int    `json:"conflict_adapter_count"`
	CurrentTimezone       string `json:"current_timezone"`
	TargetTimezone        string `json:"target_timezone,omitempty"`
	TimezoneAligned       bool   `json:"timezone_aligned"`
	VaultCount            int    `json:"vault_count"`
	RunningVaultCount     int    `json:"running_vault_count"`
	ExtensionInstalled    bool   `json:"extension_installed"`
	ExtensionVersion      string `json:"extension_version,omitempty"`
	TZServiceReady        bool   `json:"tz_service_ready"`
	LastResumeHeal        string `json:"last_resume_heal"`
}

// OnboardDiagSummaryResult is returned by GET /api/onboard/diag-summary and onboard_diag_summary MCP tool.
type OnboardDiagSummaryResult struct {
	OK          bool                     `json:"ok"`
	GeneratedAt string                   `json:"generated_at"`
	LineCount   int                      `json:"line_count"`
	SummaryText string                   `json:"summary_text"`
	Fields      OnboardDiagSummaryFields `json:"fields"`
}

type onboardDiagSummaryDeps struct {
	nowFn            func() time.Time
	helperVersion    string
	platform         string
	statusSnapFn     func() StatusSnapshot
	tunnelSnapFn     func() RoamingTunnelStatus
	vaultSnapFn      func(ctx context.Context) VaultStatusSnapshot
	envAuditFn       func(ctx context.Context) LocalAIEnvAuditReport
	resumeHealSnapFn func() ResumeHealStatus
}

func buildOnboardDiagSummaryDeps(app *AppController) onboardDiagSummaryDeps {
	deps := onboardDiagSummaryDeps{
		nowFn:         time.Now,
		helperVersion: FormatAppVersionDisplay(),
		platform:      runtime.GOOS + "/" + runtime.GOARCH,
	}
	if app != nil {
		deps.statusSnapFn = app.StatusSnapshot
		deps.tunnelSnapFn = app.GetRoamingTunnelStatus
		deps.vaultSnapFn = func(ctx context.Context) VaultStatusSnapshot {
			return app.VaultManager().StatusSnapshot(ctx)
		}
		deps.envAuditFn = func(ctx context.Context) LocalAIEnvAuditReport {
			return RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(app))
		}
		deps.resumeHealSnapFn = app.GetResumeHealStatus
	} else {
		deps.envAuditFn = func(ctx context.Context) LocalAIEnvAuditReport {
			return RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(nil))
		}
	}
	return deps
}

var (
	diagSecretKVRe    = regexp.MustCompile(`(?i)\b(bearer\s+[a-z0-9._\-+/=]{8,}|(?:token|password|passwd|secret|apikey|api_key|authorization|cookie)\s*[:=]\s*[^\s,;]+)`)
	diagKnownSecretRe = regexp.MustCompile(`\b(sk-[A-Za-z0-9_\-]{12,}|ghp_[A-Za-z0-9]{16,}|gho_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`)
	diagIPv4TokenRe   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	diagEmailRe       = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
)

func isPrivateOrLoopbackIPv4(ipStr string) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] == 10 || v4[0] == 127 {
		return true
	}
	if v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31 {
		return true
	}
	if v4[0] == 192 && v4[1] == 168 {
		return true
	}
	if v4[0] == 169 && v4[1] == 254 {
		return true
	}
	if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

// SanitizeDiagSummaryText strips any accidental public IPv4 addresses, tokens, passwords, emails,
// and enforces the <= 12 lines compact contract.
func SanitizeDiagSummaryText(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = diagSecretKVRe.ReplaceAllString(s, "[REDACTED]")
	s = diagKnownSecretRe.ReplaceAllString(s, "[REDACTED]")
	s = diagEmailRe.ReplaceAllString(s, "[REDACTED_EMAIL]")
	s = diagIPv4TokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		ip := net.ParseIP(tok)
		if ip == nil || ip.To4() == nil {
			return tok
		}
		if isPrivateOrLoopbackIPv4(tok) {
			return "[LAN_IP]"
		}
		return "[REDACTED_IP]"
	})

	rawLines := strings.Split(s, "\n")
	cleanLines := make([]string, 0, maxDiagSummaryLines)
	for _, line := range rawLines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		cleanLines = append(cleanLines, t)
		if len(cleanLines) >= maxDiagSummaryLines {
			break
		}
	}
	return strings.Join(cleanLines, "\n")
}

// BuildOnboardDiagSummary aggregates a <= 12 line sanitized diagnostic summary for customer support & WorkBuddy.
func BuildOnboardDiagSummary(ctx context.Context, deps onboardDiagSummaryDeps) OnboardDiagSummaryResult {
	now := time.Now()
	if deps.nowFn != nil {
		now = deps.nowFn()
	}
	helperVer := strings.TrimSpace(deps.helperVersion)
	if helperVer == "" {
		helperVer = FormatAppVersionDisplay()
	}
	plat := strings.TrimSpace(deps.platform)
	if plat == "" {
		plat = runtime.GOOS + "/" + runtime.GOARCH
	}

	var st StatusSnapshot
	if deps.statusSnapFn != nil {
		st = deps.statusSnapFn()
	}
	var tun RoamingTunnelStatus
	if deps.tunnelSnapFn != nil {
		tun = deps.tunnelSnapFn()
	}
	var vaultSnap VaultStatusSnapshot
	if deps.vaultSnapFn != nil {
		vaultSnap = deps.vaultSnapFn(ctx)
	}
	var envAudit LocalAIEnvAuditReport
	if deps.envAuditFn != nil {
		envAudit = deps.envAuditFn(ctx)
	}
	var healSnap ResumeHealStatus
	if deps.resumeHealSnapFn != nil {
		healSnap = deps.resumeHealSnapFn()
	}

	// 1. Connection mode
	connMode := "unpaired"
	connLabel := "未配对"
	roamingOn := tun.TunnelConnected || tun.TunActive || tun.Mode == RoamingTunnelModeTunnel || tun.Mode == RoamingTunnelModeEasyTierTun
	switch {
	case roamingOn:
		connMode = "roaming_tunnel"
		if tun.TunActive || tun.Mode == RoamingTunnelModeEasyTierTun {
			connLabel = "随身护航 (EasyTier 原IP直连)"
		} else {
			connLabel = "随身护航 (EasyTier 零驱动)"
		}
	case st.BusState == BusStateConnected:
		connMode = "lan_direct"
		connLabel = "局域网直连 (已在线)"
	case st.Paired || st.HasCreds:
		connMode = "offline"
		connLabel = "已配对 · 当前离线"
	}

	// 2. Router version & exit-profile health (strictly NO public IP / NO token)
	routerVer := strings.TrimSpace(st.RouterHandshake.FirmwareVersion)
	if routerVer == "" {
		routerVer = "未知版本"
	}
	ep := vaultSnap.ExitProfile.Profile
	exitRegion := "未知"
	exitOnline := false
	exitReady := false
	exitDrift := false
	exitLine := fmt.Sprintf("路由出口: CairnOS %s · 未获取到出口画像", routerVer)
	if ep != nil {
		exitOnline = ep.Online
		exitReady = ep.Ready
		exitDrift = ep.DriftDetected
		regionParts := make([]string, 0, 2)
		if cc := strings.TrimSpace(ep.CountryCode); cc != "" {
			regionParts = append(regionParts, cc)
		}
		if tz := strings.TrimSpace(ep.IANATimezone); tz != "" {
			regionParts = append(regionParts, tz)
		}
		if len(regionParts) > 0 {
			exitRegion = strings.Join(regionParts, "/")
		}
		onlineTxt := "离线"
		if ep.Online {
			onlineTxt = "在线"
		}
		driftTxt := "无漂移"
		if ep.DriftDetected {
			driftTxt = "检测到漂移"
		}
		readyTxt := "未就绪"
		if ep.Ready {
			readyTxt = "就绪"
		}
		exitLine = fmt.Sprintf("路由出口: CairnOS %s · %s · %s/%s · %s", routerVer, exitRegion, onlineTxt, readyTxt, driftTxt)
	} else if vaultSnap.ExitProfile.UpgradeRequired {
		exitLine = fmt.Sprintf("路由出口: CairnOS %s · 固件待升级以支持出口画像", routerVer)
	}

	// 3. Local proxy env & virtual adapter conflicts
	sysProxyConflict := false
	envProxyCount := 0
	conflictAdapterCount := 0
	for _, item := range envAudit.Items {
		if strings.EqualFold(strings.TrimSpace(item.Status), "ok") {
			continue
		}
		switch item.Category {
		case "system_proxy":
			sysProxyConflict = true
		case "env_proxy":
			if len(item.Values) > 0 {
				envProxyCount += len(item.Values)
			} else {
				envProxyCount++
			}
		case "virtual_adapter":
			if len(item.Values) > 0 {
				conflictAdapterCount += len(item.Values)
			} else {
				conflictAdapterCount++
			}
		}
	}
	sysProxyTxt := "干净"
	if sysProxyConflict {
		sysProxyTxt = "存在手动代理/PAC"
	}
	envLine := fmt.Sprintf("本机环境: 系统代理=%s · 代理环境变量=%d 项 · 冲突虚拟网卡=%d 个", sysProxyTxt, envProxyCount, conflictAdapterCount)

	// 4. Timezone alignment
	curTZLabel := FormatFriendlyTimezoneLabel(vaultSnap.CurrentIANA, vaultSnap.CurrentWinTZ)
	targetIANA := ""
	if ep != nil {
		targetIANA = strings.TrimSpace(ep.IANATimezone)
	}
	tzAligned := false
	if targetIANA != "" && strings.EqualFold(strings.TrimSpace(vaultSnap.CurrentIANA), targetIANA) {
		tzAligned = true
	}
	tzModePrefix := "常规模式"
	if len(vaultSnap.RunningVaultIDs) > 0 || vaultSnap.TZSwitched {
		tzModePrefix = "安全舱联动"
	}
	tzLine := fmt.Sprintf("系统时区: %s · %s", tzModePrefix, curTZLabel)
	if targetIANA != "" {
		alignTxt := "按需切换"
		if tzAligned {
			alignTxt = "已对齐"
		}
		tzLine += fmt.Sprintf(" · 出口目标=%s (%s)", targetIANA, alignTxt)
	}

	// 5. Vault & browser extension status
	vaultCount := len(vaultSnap.Vaults)
	runningCount := len(vaultSnap.RunningVaultIDs)
	extInstalled := false
	extVer := ""
	for _, v := range vaultSnap.Vaults {
		if v.ExtensionInstalled {
			extInstalled = true
			if extVer == "" && strings.TrimSpace(v.ExtensionVersion) != "" {
				extVer = strings.TrimSpace(v.ExtensionVersion)
			}
		}
	}
	extTxt := "未安装"
	if extInstalled {
		if extVer != "" {
			extTxt = "已安装 v" + extVer
		} else {
			extTxt = "已安装"
		}
	} else if vaultSnap.PreparedExtensionReady {
		if vaultSnap.PreparedExtensionVersion != "" {
			extTxt = "已备好待加载 v" + vaultSnap.PreparedExtensionVersion
		} else {
			extTxt = "已备好待加载"
		}
	}
	tzSvcReady := vaultSnap.Platform != "windows" || (vaultSnap.ServiceInstalled && vaultSnap.ServiceRunning)
	tzSvcTxt := "就绪"
	if !tzSvcReady {
		tzSvcTxt = "未就绪"
	}
	vaultLine := fmt.Sprintf("AI 安全舱: 已建 %d 个 (运行中 %d) · 扩展=%s · 时区服务=%s", vaultCount, runningCount, extTxt, tzSvcTxt)

	// 6. Latest sleep/wake auto-heal status
	healTxt := "无异常记录"
	if healSnap.InProgress {
		healTxt = "正在执行休眠/切网自愈探活"
	} else if healSnap.LastEvent != nil {
		ev := healSnap.LastEvent
		healTxt = fmt.Sprintf("%s -> %s (%s)", ev.Trigger, ev.Outcome, firstNonEmptyStr(ev.Summary, ev.ActionTaken, "已完成"))
	}
	healLine := fmt.Sprintf("休眠自愈: %s (累计重连 %d 次)", healTxt, healSnap.TotalHeals)

	// 7. Actionable one-line advice
	advice := "核心链路健康，可正常使用"
	switch {
	case connMode == "unpaired":
		advice = "请先配对 AI 路由器"
	case connMode == "offline":
		advice = "路由器当前离线，请检查局域网连接或开启随身护航"
	case exitDrift:
		advice = "检测到出口 IP 漂移，请在路由器核查固定住宅线路"
	case !exitOnline || !exitReady:
		advice = "固定出口未就绪，请检查路由器线路状态"
	case sysProxyConflict || envProxyCount > 0 || conflictAdapterCount > 0:
		advice = "发现本机代理/网卡冲突，请使用「本机 AI 环境一键体检」清理"
	case vaultCount > 0 && !extInstalled:
		advice = "安全舱尚未加载 AI 浏览器插件，可点击「一键准备浏览器插件」"
	}

	lines := []string{
		fmt.Sprintf("[成蹊脱敏诊断摘要] CairnHelper %s (%s) · %s", helperVer, plat, now.Format("2006-01-02 15:04")),
		fmt.Sprintf("连接模式: %s", connLabel),
		exitLine,
		envLine,
		tzLine,
		vaultLine,
		healLine,
		fmt.Sprintf("排障建议: %s", advice),
	}

	sanitized := SanitizeDiagSummaryText(strings.Join(lines, "\n"))
	lineCount := 0
	if sanitized != "" {
		lineCount = len(strings.Split(sanitized, "\n"))
	}

	return OnboardDiagSummaryResult{
		OK:          true,
		GeneratedAt: now.UTC().Format(time.RFC3339),
		LineCount:   lineCount,
		SummaryText: sanitized,
		Fields: OnboardDiagSummaryFields{
			HelperVersion:         helperVer,
			Platform:              plat,
			ConnectionMode:        connMode,
			RouterVersion:         routerVer,
			ExitRegion:            exitRegion,
			ExitOnline:            exitOnline,
			ExitReady:             exitReady,
			ExitDrift:             exitDrift,
			SystemProxyConflict:   sysProxyConflict,
			EnvProxyConflictCount: envProxyCount,
			ConflictAdapterCount:  conflictAdapterCount,
			CurrentTimezone:       curTZLabel,
			TargetTimezone:        targetIANA,
			TimezoneAligned:       tzAligned,
			VaultCount:            vaultCount,
			RunningVaultCount:     runningCount,
			ExtensionInstalled:    extInstalled,
			ExtensionVersion:      extVer,
			TZServiceReady:        tzSvcReady,
			LastResumeHeal:        healTxt,
		},
	}
}
