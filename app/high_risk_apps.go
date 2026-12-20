package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultAntiBanSnoozeDuration = 30 * time.Minute
	MaxAntiBanSnoozeMinutes      = 240 // 4h cap
	defaultAntiBanPortsCacheTTL  = 10 * time.Second
)

// HighRiskDesktopAppRule defines a maintainable whitelist rule for detecting a high-risk desktop client.
// Privacy-strict: matches ONLY executable/process names (never window titles or command-line arguments).
type HighRiskDesktopAppRule struct {
	AppID       string
	DisplayName string
	Category    string // "ai" | "ide" | "social" | "commerce"
	ExeNames    []string
}

// HighRiskDesktopApp is the sanitized summary of an active high-risk desktop application.
// Intentionally contains ONLY AppID, DisplayName, ProcessName, and Category — zero window titles or cmdline args.
type HighRiskDesktopApp struct {
	AppID       string `json:"app_id"`
	DisplayName string `json:"display_name"`
	ProcessName string `json:"process_name"`
	Category    string `json:"category"`
}

// DefaultHighRiskDesktopAppRules is the pure-white built-in whitelist of common AI and cross-border desktop clients.
var DefaultHighRiskDesktopAppRules = []HighRiskDesktopAppRule{
	{AppID: "claude_desktop", DisplayName: "Claude", Category: "ai", ExeNames: []string{"Claude.exe", "Claude"}},
	{AppID: "chatgpt_desktop", DisplayName: "ChatGPT", Category: "ai", ExeNames: []string{"ChatGPT.exe", "ChatGPT"}},
	{AppID: "cursor", DisplayName: "Cursor", Category: "ide", ExeNames: []string{"Cursor.exe", "Cursor"}},
	{AppID: "windsurf", DisplayName: "Windsurf", Category: "ide", ExeNames: []string{"Windsurf.exe", "Windsurf"}},
	{AppID: "antigravity", DisplayName: "Antigravity", Category: "ide", ExeNames: []string{"Antigravity.exe", "Antigravity"}},
	{AppID: "vscode", DisplayName: "VS Code", Category: "ide", ExeNames: []string{"Code.exe", "Code"}},
	{AppID: "discord", DisplayName: "Discord", Category: "social", ExeNames: []string{"Discord.exe", "Discord"}},
	{AppID: "telegram", DisplayName: "Telegram", Category: "social", ExeNames: []string{"Telegram.exe", "Telegram"}},
	{AppID: "tiktok", DisplayName: "TikTok", Category: "commerce", ExeNames: []string{"TikTok.exe", "TikTok", "TikTokLIVEStudio.exe", "TikTokLIVEStudio"}},
	{AppID: "whatsapp", DisplayName: "WhatsApp", Category: "social", ExeNames: []string{"WhatsApp.exe", "WhatsApp"}},
	{AppID: "slack", DisplayName: "Slack", Category: "social", ExeNames: []string{"Slack.exe", "Slack"}},
}

// AntiBanAction describes a safe interactive button on the desktop Anti-Ban Guard card.
// Strictly enforces fixed landing exit IP policy: NEVER offers switching or rotating exit IPs.
type AntiBanAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"` // "inspect_conflicts" | "export_joint_diag" | "snooze"
}

// AntiBanGuardStatus is the structured runtime guard payload embedded in GET /api/status.
type AntiBanGuardStatus struct {
	RiskLevel          string               `json:"risk_level"` // "ok" | "warn" | "critical"
	Active             bool                 `json:"active"`
	ActiveApps         []HighRiskDesktopApp `json:"active_apps"`
	Reasons            []string             `json:"reasons"`
	ConflictProxyPorts []int                `json:"conflict_proxy_ports,omitempty"`
	Snoozed            bool                 `json:"snoozed"`
	SnoozedUntil       string               `json:"snoozed_until,omitempty"`
	RecommendedActions []AntiBanAction      `json:"recommended_actions"`
	Guidance           string               `json:"guidance,omitempty"`
}

// AntiBanEvalInput gathers active high-risk desktop apps, local VPN/proxy conflicts, and router exit alerts.
type AntiBanEvalInput struct {
	ActiveApps          []HighRiskDesktopApp
	ConflictingAdapters []DeviceEnvVPNAdapter
	ConflictProxyPorts  []int
	RouterEnvAlerts     []DeviceEnvAlertNotice
	FeedAlerts          []DesktopAlertItem
}

var listRunningProcessNamesFn = listRunningProcessNamesPlatform

// DetectActiveHighRiskDesktopApps inspects currently running OS processes and returns a deduplicated,
// privacy-safe list of active high-risk desktop apps (display name + process name only).
func DetectActiveHighRiskDesktopApps() []HighRiskDesktopApp {
	if listRunningProcessNamesFn == nil {
		return nil
	}
	names := listRunningProcessNamesFn()
	return DetectHighRiskDesktopAppsFromNames(names)
}

// DetectHighRiskDesktopAppsFromNames matches raw executable names against the high-risk desktop app whitelist.
// It strips any directory prefix, ignores command-line arguments if accidentally passed, deduplicates by AppID,
// and returns a deterministically sorted slice.
func DetectHighRiskDesktopAppsFromNames(procNames []string) []HighRiskDesktopApp {
	if len(procNames) == 0 {
		return nil
	}
	byExe := make(map[string]HighRiskDesktopAppRule, len(DefaultHighRiskDesktopAppRules)*2)
	for _, rule := range DefaultHighRiskDesktopAppRules {
		for _, exe := range rule.ExeNames {
			norm := normalizeProcessBaseName(exe)
			if norm != "" {
				byExe[norm] = rule
			}
		}
	}

	seen := make(map[string]HighRiskDesktopApp)
	for _, raw := range procNames {
		cleanBase := sanitizeProcessBaseName(raw)
		if cleanBase == "" {
			continue
		}
		rule, ok := byExe[strings.ToLower(cleanBase)]
		if !ok {
			continue
		}
		if _, exists := seen[rule.AppID]; exists {
			continue
		}
		canonicalProc := cleanBase
		if len(rule.ExeNames) > 0 {
			canonicalProc = rule.ExeNames[0]
		}
		seen[rule.AppID] = HighRiskDesktopApp{
			AppID:       rule.AppID,
			DisplayName: rule.DisplayName,
			ProcessName: canonicalProc,
			Category:    rule.Category,
		}
	}

	if len(seen) == 0 {
		return nil
	}
	out := make([]HighRiskDesktopApp, 0, len(seen))
	for _, item := range seen {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DisplayName != out[j].DisplayName {
			return out[i].DisplayName < out[j].DisplayName
		}
		return out[i].AppID < out[j].AppID
	})
	return out
}

func sanitizeProcessBaseName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Defensive: if a caller ever passes a string containing whitespace/args, take only the executable token.
	if idx := strings.IndexAny(s, " \t\r\n"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.Trim(s, `"'`)
	if s == "" {
		return ""
	}
	// Strip both Windows and POSIX path separators so user paths never leak.
	if idx := strings.LastIndexAny(s, `\/`); idx >= 0 {
		s = s[idx+1:]
	}
	return strings.TrimSpace(filepath.Base(s))
}

func normalizeProcessBaseName(raw string) string {
	return strings.ToLower(sanitizeProcessBaseName(raw))
}

func isRouterExitDriftOrRiskAlert(category, kind, id string) bool {
	cat := strings.ToLower(strings.TrimSpace(category))
	k := strings.ToLower(strings.TrimSpace(kind))
	lowID := strings.ToLower(strings.TrimSpace(id))
	if cat == "residential_risk" || cat == "pin_tripped" || cat == "proxy_health" || cat == "exit_drift" {
		return true
	}
	if k == "residential_risk" || k == "pin_tripped" || k == "exit_drift" {
		return true
	}
	return strings.Contains(lowID, "residential") || strings.Contains(lowID, "pin_tripped") || strings.Contains(lowID, "exit_drift")
}

// EvaluateAntiBanGuard computes the interactive Anti-Ban Guard state.
// Triggers ONLY when BOTH:
//  1. At least one high-risk desktop app is actively running, AND
//  2. Local VPN/TUN adapter conflict, conflicting local proxy port, or router exit drift/risk alert is present.
//
// Strictly enforces the fixed landing exit IP invariant: guidance NEVER suggests switching landing exit IPs.
func EvaluateAntiBanGuard(in AntiBanEvalInput, now time.Time, snoozedUntil time.Time) AntiBanGuardStatus {
	if now.IsZero() {
		now = time.Now()
	}
	apps := append([]HighRiskDesktopApp(nil), in.ActiveApps...)
	if apps == nil {
		apps = []HighRiskDesktopApp{}
	}
	base := AntiBanGuardStatus{
		RiskLevel:          "ok",
		Active:             false,
		ActiveApps:         apps,
		Reasons:            []string{},
		RecommendedActions: []AntiBanAction{},
	}
	if len(apps) == 0 {
		return base
	}

	var reasons []string
	riskLevel := "ok"

	if len(in.ConflictingAdapters) > 0 {
		names := make([]string, 0, len(in.ConflictingAdapters))
		for _, ad := range in.ConflictingAdapters {
			lbl := firstNonEmptyStr(ad.Name, ad.Description)
			if lbl != "" {
				names = append(names, lbl)
			}
		}
		adapterLabel := firstNonEmptyStr(strings.Join(names, "、"), "第三方虚拟网卡")
		reasons = append(reasons, fmt.Sprintf("检测到本机冲突虚拟网卡（%s），可能绕过路由器固定出口", adapterLabel))
		riskLevel = "critical"
	}

	var ports []int
	if len(in.ConflictProxyPorts) > 0 {
		seenPort := make(map[int]bool, len(in.ConflictProxyPorts))
		for _, p := range in.ConflictProxyPorts {
			if p > 0 && p <= 65535 && !seenPort[p] {
				seenPort[p] = true
				ports = append(ports, p)
			}
		}
		sort.Ints(ports)
		if len(ports) > 0 {
			portStrs := make([]string, 0, len(ports))
			for _, p := range ports {
				portStrs = append(portStrs, fmt.Sprintf("%d", p))
			}
			reasons = append(reasons, fmt.Sprintf("检测到本机冲突代理端口（%s），可能导致桌面应用分流异常", strings.Join(portStrs, "、")))
			if riskLevel == "ok" {
				riskLevel = "warn"
			}
		}
	}

	seenRouterReason := make(map[string]bool)
	for _, al := range in.RouterEnvAlerts {
		if !isRouterExitDriftOrRiskAlert(al.Category, "", al.ID) {
			continue
		}
		detail := firstNonEmptyStr(al.Title, al.Summary, "固定出口异常或漂移")
		if !seenRouterReason[detail] {
			seenRouterReason[detail] = true
			reasons = append(reasons, fmt.Sprintf("路由器出口告警：%s", detail))
		}
		riskLevel = "critical"
	}
	for _, fal := range in.FeedAlerts {
		if !isRouterExitDriftOrRiskAlert("", fal.Kind, fal.ID) {
			continue
		}
		detail := firstNonEmptyStr(fal.Title, fal.Detail, "固定出口异常或漂移")
		if !seenRouterReason[detail] {
			seenRouterReason[detail] = true
			reasons = append(reasons, fmt.Sprintf("路由器出口告警：%s", detail))
		}
		riskLevel = "critical"
	}

	if riskLevel == "ok" || len(reasons) == 0 {
		return base
	}

	snoozed := !snoozedUntil.IsZero() && now.Before(snoozedUntil)
	snoozedUntilStr := ""
	if snoozed {
		snoozedUntilStr = snoozedUntil.UTC().Format(time.RFC3339)
	}

	return AntiBanGuardStatus{
		RiskLevel:          riskLevel,
		Active:             !snoozed,
		ActiveApps:         apps,
		Reasons:            reasons,
		ConflictProxyPorts: ports,
		Snoozed:            snoozed,
		SnoozedUntil:       snoozedUntilStr,
		RecommendedActions: []AntiBanAction{
			{ID: "inspect_conflicts", Label: "查看冲突与修复", Kind: "inspect_conflicts"},
			{ID: "export_joint_diag", Label: "导出联合排障包", Kind: "export_joint_diag"},
			{ID: "snooze_30m", Label: "暂缓 30 分钟", Kind: "snooze"},
		},
		Guidance: "为保护账号稳定，请勿更换固定落地出口；请先关闭本机冲突代理/虚拟网卡，或导出联合排障包核查前置链路。",
	}
}

// AntiBanGuardManager tracks snooze expiration and short-TTL cached local conflict proxy ports
// so GET /api/status remains fast while delivering live high-risk app protection.
type AntiBanGuardManager struct {
	mu            sync.Mutex
	snoozedUntil  time.Time
	nowFn         func() time.Time
	listProcsFn   func() []string
	probePortsFn  func(ctx context.Context) []int
	portsCache    []int
	portsCacheAt  time.Time
	portsCacheTTL time.Duration
	evalOverride  func() *AntiBanEvalInput
}

func NewAntiBanGuardManager() *AntiBanGuardManager {
	return &AntiBanGuardManager{
		nowFn:         time.Now,
		listProcsFn:   func() []string { return listRunningProcessNamesFn() },
		probePortsFn:  func(ctx context.Context) []int { return ProbeConflictProxyPorts(ctx, DefaultConflictProxyPorts, JointDiagPortProbeTimeout) },
		portsCacheTTL: defaultAntiBanPortsCacheTTL,
	}
}

func (m *AntiBanGuardManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// Snooze suppresses the interactive Anti-Ban Guard card for duration (defaults to 30 minutes).
func (m *AntiBanGuardManager) Snooze(duration time.Duration) time.Time {
	if m == nil {
		return time.Time{}
	}
	if duration <= 0 {
		duration = DefaultAntiBanSnoozeDuration
	}
	maxDur := time.Duration(MaxAntiBanSnoozeMinutes) * time.Minute
	if duration > maxDur {
		duration = maxDur
	}
	until := m.now().Add(duration)
	m.mu.Lock()
	m.snoozedUntil = until
	m.mu.Unlock()
	return until
}

// ClearSnooze immediately cancels any active snooze.
func (m *AntiBanGuardManager) ClearSnooze() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.snoozedUntil = time.Time{}
	m.mu.Unlock()
}

// SnoozedUntil returns the current snooze deadline (zero if not snoozed or expired).
func (m *AntiBanGuardManager) SnoozedUntil() time.Time {
	if m == nil {
		return time.Time{}
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.snoozedUntil.IsZero() && !now.Before(m.snoozedUntil) {
		m.snoozedUntil = time.Time{}
	}
	return m.snoozedUntil
}

// ActiveApps detects currently running high-risk desktop applications via the configured process enumerator.
func (m *AntiBanGuardManager) ActiveApps() []HighRiskDesktopApp {
	if m == nil {
		return DetectActiveHighRiskDesktopApps()
	}
	m.mu.Lock()
	fn := m.listProcsFn
	m.mu.Unlock()
	if fn == nil {
		return DetectActiveHighRiskDesktopApps()
	}
	return DetectHighRiskDesktopAppsFromNames(fn())
}

// CachedConflictProxyPorts returns local conflicting proxy listen ports using a short TTL cache
// so frequent /api/status polls stay sub-millisecond.
func (m *AntiBanGuardManager) CachedConflictProxyPorts() []int {
	if m == nil {
		return nil
	}
	now := m.now()
	m.mu.Lock()
	ttl := m.portsCacheTTL
	if ttl <= 0 {
		ttl = defaultAntiBanPortsCacheTTL
	}
	if !m.portsCacheAt.IsZero() {
		if elapsed := now.Sub(m.portsCacheAt); elapsed >= 0 && elapsed < ttl {
			cached := append([]int(nil), m.portsCache...)
			m.mu.Unlock()
			return cached
		}
	}
	probeFn := m.probePortsFn
	m.mu.Unlock()

	if probeFn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	ports := probeFn(ctx)

	m.mu.Lock()
	m.portsCache = append([]int(nil), ports...)
	m.portsCacheAt = now
	m.mu.Unlock()
	return ports
}

// Evaluate computes the current AntiBanGuardStatus using live process detection, cached port probing,
// local VPN/TUN conflicts, and router alerts.
func (m *AntiBanGuardManager) Evaluate(
	conflictingAdapters []DeviceEnvVPNAdapter,
	routerEnvAlerts []DeviceEnvAlertNotice,
	feedAlerts []DesktopAlertItem,
) AntiBanGuardStatus {
	if m == nil {
		return AntiBanGuardStatus{
			RiskLevel:          "ok",
			ActiveApps:         []HighRiskDesktopApp{},
			Reasons:            []string{},
			RecommendedActions: []AntiBanAction{},
		}
	}
	now := m.now()
	snoozedUntil := m.SnoozedUntil()

	m.mu.Lock()
	ovr := m.evalOverride
	m.mu.Unlock()
	if ovr != nil {
		if custom := ovr(); custom != nil {
			return EvaluateAntiBanGuard(*custom, now, snoozedUntil)
		}
	}

	activeApps := m.ActiveApps()
	if len(activeApps) == 0 {
		return EvaluateAntiBanGuard(AntiBanEvalInput{ActiveApps: activeApps}, now, snoozedUntil)
	}

	ports := m.CachedConflictProxyPorts()
	return EvaluateAntiBanGuard(AntiBanEvalInput{
		ActiveApps:          activeApps,
		ConflictingAdapters: conflictingAdapters,
		ConflictProxyPorts:  ports,
		RouterEnvAlerts:     routerEnvAlerts,
		FeedAlerts:          feedAlerts,
	}, now, snoozedUntil)
}
