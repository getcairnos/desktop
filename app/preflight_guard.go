package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultPreflightScanInterval = 2500 * time.Millisecond
	DefaultPreflightAppCooldown  = 15 * time.Second
	MaxPreflightAuditLogs        = 10
)

var DefaultWatchedAIApps = []string{
	"Claude.exe",
	"ChatGPT.exe",
	"Cursor.exe",
	"Windsurf.exe",
}

type PreflightCheckResult struct {
	CheckedAt        string               `json:"checked_at"`
	CheckedTime      string               `json:"checked_time"`
	Trigger          string               `json:"trigger"` // "auto" | "manual"
	Source           string               `json:"source"`  // "router" | "local_fallback"
	App              string               `json:"app"`
	TargetDomain     string               `json:"target_domain,omitempty"`
	Verdict          string               `json:"verdict"` // "safe" | "warning" | "block_recommended"
	DeviceManaged    bool                 `json:"device_managed"`
	AIEgressOK       bool                 `json:"ai_egress_ok"`
	TimezoneMismatch bool                 `json:"timezone_mismatch"`
	LocalTimezone    string               `json:"local_timezone,omitempty"`
	DeviceIP         string               `json:"device_ip,omitempty"`
	DeviceName       string               `json:"device_name,omitempty"`
	RouteSource      string               `json:"route_source,omitempty"`
	SlotID           string               `json:"slot_id,omitempty"`
	SlotName         string               `json:"slot_name,omitempty"`
	ExitIP           string               `json:"exit_ip,omitempty"`
	ExitCountryCode  string               `json:"exit_country_code,omitempty"`
	ExitCountry      string               `json:"exit_country,omitempty"`
	IANATZ           string               `json:"iana_tz,omitempty"`
	LatencyMs        int                  `json:"latency_ms,omitempty"`
	ExitSummary      string               `json:"exit_summary"`
	Summary          string               `json:"summary"`
	Risks            []string             `json:"risks"`
	QuickFix         *DesktopActionButton `json:"quick_fix,omitempty"`
	Jump             DesktopJumpTarget    `json:"jump"`
}

type PreflightGuardStatus struct {
	Enabled      bool                   `json:"enabled"`
	Supported    bool                   `json:"supported"`
	WatchedApps  []string               `json:"watched_apps"`
	RunningApps  []string               `json:"running_apps"`
	MatchedApps  []MatchedAIProcess     `json:"matched_apps,omitempty"`
	ActiveAlert  *PreflightCheckResult  `json:"active_alert,omitempty"`
	RecentChecks []PreflightCheckResult `json:"recent_checks"`
}

// PreflightEdgeTracker tracks watched AI desktop apps and emits launch events ONLY on 0 -> >=1 active instance transitions
// (preventing multi-process Electron renderer/GPU child spawns from spamming repeated checks while an app stays open).
type PreflightEdgeTracker struct {
	mu            sync.Mutex
	seeded        bool
	watchedLower  map[string]string // lower(exe) -> canonical display exe
	runningApps   map[string]bool   // lower(exe) -> was running in previous snapshot
	lastTriggerAt map[string]time.Time
	cooldown      time.Duration
}

func NewPreflightEdgeTracker(watched []string, cooldown time.Duration) *PreflightEdgeTracker {
	if len(watched) == 0 {
		watched = DefaultWatchedAIApps
	}
	if cooldown < 0 {
		cooldown = 0
	}
	wl := make(map[string]string, len(watched))
	for _, w := range watched {
		clean := strings.TrimSpace(w)
		if clean != "" {
			wl[strings.ToLower(clean)] = clean
		}
	}
	return &PreflightEdgeTracker{
		watchedLower:  wl,
		runningApps:   make(map[string]bool, len(wl)),
		lastTriggerAt: make(map[string]time.Time, len(wl)),
		cooldown:      cooldown,
	}
}

// Update processes a fresh process snapshot and returns watched apps that newly launched since the previous tick,
// along with the currently running watched apps list. The initial seed call never triggers alerts.
func (t *PreflightEdgeTracker) Update(procs []RunningProcessInfo, now time.Time) (newlyLaunched []string, currentlyRunning []string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	cur := make(map[string]bool, len(t.watchedLower))
	for _, p := range procs {
		low := strings.ToLower(strings.TrimSpace(p.ExeName))
		if _, watched := t.watchedLower[low]; watched {
			cur[low] = true
		}
	}

	for _, canonical := range DefaultWatchedAIApps {
		low := strings.ToLower(canonical)
		if cur[low] {
			currentlyRunning = append(currentlyRunning, canonical)
		}
	}
	for low, canonical := range t.watchedLower {
		if cur[low] && !containsFold(currentlyRunning, canonical) {
			currentlyRunning = append(currentlyRunning, canonical)
		}
	}

	if !t.seeded {
		t.seeded = true
		t.runningApps = cur
		return nil, currentlyRunning
	}

	for low, isNowRunning := range cur {
		if !isNowRunning || t.runningApps[low] {
			continue
		}
		if t.cooldown > 0 {
			if prev, ok := t.lastTriggerAt[low]; ok && now.Sub(prev) < t.cooldown {
				continue
			}
		}
		t.lastTriggerAt[low] = now
		newlyLaunched = append(newlyLaunched, t.watchedLower[low])
	}
	t.runningApps = cur
	return newlyLaunched, currentlyRunning
}

func containsFold(list []string, target string) bool {
	for _, v := range list {
		if strings.EqualFold(v, target) {
			return true
		}
	}
	return false
}

func mapInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch n := v.(type) {
			case float64:
				return int(n)
			case int:
				return n
			}
		}
	}
	return 0
}

func mapStringSlice(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range arr {
		if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func isTimezoneConflictWithExit(localWinTZ, exitCC, exitIANATZ string) bool {
	localWinTZ = strings.TrimSpace(localWinTZ)
	if localWinTZ == "" {
		return false
	}
	if strings.TrimSpace(exitIANATZ) != "" {
		if mappedWinTZ, ok := ianaToWindowsTZ[strings.TrimSpace(exitIANATZ)]; ok && mappedWinTZ != "" {
			return !strings.EqualFold(localWinTZ, mappedWinTZ)
		}
	}
	cc := strings.ToUpper(strings.TrimSpace(exitCC))
	if strings.EqualFold(localWinTZ, "China Standard Time") {
		switch cc {
		case "", "CN", "HK", "MO", "TW", "SG", "MY", "PH":
			return false
		default:
			return true
		}
	}
	return false
}

func buildPreflightExitSummary(res PreflightCheckResult) string {
	var parts []string
	if res.SlotName != "" {
		parts = append(parts, "线路 "+res.SlotName)
	}
	loc := firstNonEmptyStr(res.ExitCountry, res.ExitCountryCode)
	if loc != "" {
		parts = append(parts, loc)
	}
	if res.IANATZ != "" {
		parts = append(parts, res.IANATZ)
	}
	if res.LatencyMs > 0 {
		parts = append(parts, fmt.Sprintf("%dms", res.LatencyMs))
	}
	if len(parts) == 0 {
		if !res.AIEgressOK {
			return "无可用海外出口"
		}
		return "默认出口"
	}
	return strings.Join(parts, " · ")
}

func ParseRouterPreflightResponse(raw map[string]any, appName, localWinTZ, routerBaseURL string) PreflightCheckResult {
	inner := nestedPayload(raw)
	now := time.Now()
	res := PreflightCheckResult{
		CheckedAt:     firstNonEmptyStr(firstString(inner, "checked_at"), now.Format(time.RFC3339)),
		CheckedTime:   now.Format("15:04:05"),
		Source:        "router",
		App:           firstNonEmptyStr(firstString(inner, "app"), appName),
		TargetDomain:  firstString(inner, "target_domain"),
		Verdict:       firstNonEmptyStr(strings.ToLower(firstString(inner, "verdict")), "safe"),
		LocalTimezone: localWinTZ,
		DeviceIP:      firstString(inner, "device_ip"),
		DeviceName:    firstString(inner, "device_name"),
		RouteSource:   firstString(inner, "route_source"),
		SlotID:        firstString(inner, "slot_id"),
		SlotName:      firstString(inner, "slot_name"),
		ExitIP:        firstString(inner, "exit_ip"),
		ExitCountryCode: strings.ToUpper(firstString(inner, "exit_country_code", "country_code")),
		ExitCountry:   firstString(inner, "exit_country", "country"),
		IANATZ:        firstString(inner, "iana_tz", "timezone"),
		LatencyMs:     mapInt(inner, "latency_ms"),
		Risks:         mapStringSlice(inner, "risks"),
		Jump:          parseJumpTarget(inner, routerBaseURL),
	}
	if b, ok := mapBool(inner, "device_managed"); ok {
		res.DeviceManaged = b
	}
	if b, ok := mapBool(inner, "ai_egress_ok"); ok {
		res.AIEgressOK = b
	}
	if qfObj, ok := inner["quick_fix"].(map[string]any); ok && len(qfObj) > 0 {
		if btn, valid := parseSingleActionObj(qfObj, "primary"); valid {
			res.QuickFix = &btn
		}
	}

	tzConflict := isTimezoneConflictWithExit(localWinTZ, res.ExitCountryCode, res.IANATZ)
	for _, r := range res.Risks {
		if strings.Contains(r, "时区") {
			tzConflict = true
		}
	}
	res.TimezoneMismatch = tzConflict

	// If router didn't receive local_tz or omitted timezone risk while local TZ clearly conflicts with overseas exit:
	if tzConflict && res.Verdict == "safe" && res.AIEgressOK {
		res.Verdict = "warning"
		res.Risks = append(res.Risks, fmt.Sprintf("海外 AI 出口已就绪（%s · %s），但本机时区仍为 %s，建议一键对齐时区降低风控概率",
			firstNonEmptyStr(res.ExitCountry, res.ExitCountryCode, "海外"), firstNonEmptyStr(res.IANATZ, "海外时区"), localWinTZ))
	}

	res.ExitSummary = buildPreflightExitSummary(res)
	if len(res.Risks) > 0 {
		res.Summary = res.Risks[0]
	} else {
		res.Summary = fmt.Sprintf("起飞安检通过：设备已纳管，%s 走海外安全出口（%s）且时区一致", res.App, res.ExitSummary)
	}
	return res
}

// PreflightGuardManager watches for newly launched AI desktop clients and performs millisecond pre-flight checks.
type PreflightGuardManager struct {
	mu             sync.Mutex
	scanInterval   time.Duration
	tracker        *PreflightEdgeTracker
	catalog        *ProcessCatalogManager
	snapshotFn     func() ([]RunningProcessInfo, error)
	localTZFn        func() string
	envFallbackFn    func(ctx context.Context) EnvSyncStatus
	roamingExposedFn func() (bool, *RoamingHomeProfile)
	getEnabled       func() bool
	getMute        func() bool
	getRouterConn  func() (routerIP string, routerPort int, creds *PairingCache)
	onBalloon      func(title, body string)
	onMatchedApps  func(matched []MatchedAIProcess)
	clientOverride *RouterClient
	cancel         context.CancelFunc
	done           chan struct{}
	supported      bool
	runningApps    []string
	matchedApps    []MatchedAIProcess
	activeAlert    *PreflightCheckResult
	recentChecks   []PreflightCheckResult
}

func NewPreflightGuardManager(
	getEnabled func() bool,
	getMute func() bool,
	getRouterConn func() (string, int, *PairingCache),
	envFallbackFn func(ctx context.Context) EnvSyncStatus,
	onBalloon func(title, body string),
) *PreflightGuardManager {
	cat := NewProcessCatalogManager("")
	watched := cat.Catalog().WatchedExeNames()
	if len(watched) == 0 {
		watched = DefaultWatchedAIApps
	}
	return &PreflightGuardManager{
		scanInterval: DefaultPreflightScanInterval,
		tracker:      NewPreflightEdgeTracker(watched, DefaultPreflightAppCooldown),
		catalog:      cat,
		snapshotFn:   snapshotRunningProcesses,
		localTZFn: func() string {
			return readLocalEnvSnapshot().Timezone
		},
		envFallbackFn: envFallbackFn,
		getEnabled:    getEnabled,
		getMute:       getMute,
		getRouterConn: getRouterConn,
		onBalloon:     onBalloon,
		supported:     true,
		runningApps:   []string{},
		recentChecks:  []PreflightCheckResult{},
	}
}

func (m *PreflightGuardManager) Start() {
	m.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	m.mu.Lock()
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.runWatchLoop(ctx)
	}()
}

func (m *PreflightGuardManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *PreflightGuardManager) Status() PreflightGuardStatus {
	enabled := true
	if m.getEnabled != nil {
		enabled = m.getEnabled()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	watched := make([]string, len(DefaultWatchedAIApps))
	copy(watched, DefaultWatchedAIApps)
	if m.catalog != nil {
		if catWatched := m.catalog.Catalog().WatchedExeNames(); len(catWatched) > 0 {
			watched = catWatched
		}
	}
	running := make([]string, len(m.runningApps))
	copy(running, m.runningApps)
	matched := make([]MatchedAIProcess, len(m.matchedApps))
	copy(matched, m.matchedApps)
	checks := make([]PreflightCheckResult, len(m.recentChecks))
	copy(checks, m.recentChecks)

	var alertCopy *PreflightCheckResult
	if m.activeAlert != nil {
		cp := *m.activeAlert
		alertCopy = &cp
	}

	return PreflightGuardStatus{
		Enabled:      enabled,
		Supported:    m.supported,
		WatchedApps:  watched,
		RunningApps:  running,
		MatchedApps:  matched,
		ActiveAlert:  alertCopy,
		RecentChecks: checks,
	}
}

func (m *PreflightGuardManager) SetCatalogManager(cat *ProcessCatalogManager) {
	m.mu.Lock()
	m.catalog = cat
	if cat != nil {
		if watched := cat.Catalog().WatchedExeNames(); len(watched) > 0 {
			m.tracker = NewPreflightEdgeTracker(watched, DefaultPreflightAppCooldown)
		}
	}
	m.mu.Unlock()
}

func (m *PreflightGuardManager) SetOnMatchedApps(fn func(matched []MatchedAIProcess)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onMatchedApps = fn
	m.mu.Unlock()
}

func (m *PreflightGuardManager) DismissActiveAlert() {
	m.mu.Lock()
	m.activeAlert = nil
	m.mu.Unlock()
}

func (m *PreflightGuardManager) runWatchLoop(ctx context.Context) {
	m.scanProcessesOnce(ctx)

	every := m.scanInterval
	if every <= 0 {
		every = DefaultPreflightScanInterval
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.scanProcessesOnce(ctx)
		}
	}
}

func (m *PreflightGuardManager) scanProcessesOnce(ctx context.Context) {
	if m.snapshotFn == nil {
		return
	}
	procs, err := m.snapshotFn()
	if err != nil {
		return
	}
	m.mu.Lock()
	tracker := m.tracker
	cat := m.catalog
	m.mu.Unlock()

	var launched, running []string
	if tracker != nil {
		launched, running = tracker.Update(procs, time.Now())
	}

	var matched []MatchedAIProcess
	if cat != nil {
		matched = cat.MatchProcesses(procs)
		if labels := CanonicalRiskAppLabels(matched); len(labels) > 0 {
			running = labels
		}
	}

	m.mu.Lock()
	m.runningApps = running
	m.matchedApps = matched
	onMatched := m.onMatchedApps
	m.mu.Unlock()

	if onMatched != nil {
		onMatched(matched)
	}

	enabled := true
	if m.getEnabled != nil {
		enabled = m.getEnabled()
	}
	if !enabled || len(launched) == 0 {
		return
	}
	for _, appName := range launched {
		checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_ = m.RunCheck(checkCtx, appName, "auto")
		cancel()
	}
}

// RunCheck performs a millisecond pre-flight account safety check against the router (with graceful local fallback).
func (m *PreflightGuardManager) RunCheck(ctx context.Context, appName, trigger string) PreflightCheckResult {
	appName = strings.TrimSpace(appName)
	if appName == "" {
		appName = "Claude.exe"
	}
	if trigger == "" {
		trigger = "manual"
	}

	localTZ := ""
	if m.localTZFn != nil {
		localTZ = strings.TrimSpace(m.localTZFn())
	}

	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}

	m.mu.Lock()
	rc := m.clientOverride
	m.mu.Unlock()
	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}
	baseURL := rc.baseURL()
	token := ""
	if creds != nil {
		token = strings.TrimSpace(creds.McpToken)
	}

	var result PreflightCheckResult
	usedRouter := false

	checkURL := fmt.Sprintf("%s/api/ai-butler/preflight-check?app=%s&local_tz=%s",
		baseURL, url.QueryEscape(appName), url.QueryEscape(localTZ))
	parsed, _, _, err := rc.doJSON(ctx, http.MethodGet, checkURL, token, nil, 3*time.Second)
	if err == nil && parsed != nil {
		result = ParseRouterPreflightResponse(parsed, appName, localTZ, baseURL)
		result.Trigger = trigger
		usedRouter = true
		m.mu.Lock()
		m.supported = true
		m.mu.Unlock()
	} else {
		if IsHTTPStatus(err, http.StatusNotFound) {
			m.mu.Lock()
			m.supported = false
			m.mu.Unlock()
		}
		result = m.evaluateLocalFallback(ctx, appName, trigger, localTZ, baseURL)
	}
	_ = usedRouter

	m.recordAndNotify(result)
	return result
}

func (m *PreflightGuardManager) evaluateLocalFallback(ctx context.Context, appName, trigger, localTZ, routerBaseURL string) PreflightCheckResult {
	now := time.Now()
	res := PreflightCheckResult{
		CheckedAt:     now.Format(time.RFC3339),
		CheckedTime:   now.Format("15:04:05"),
		Trigger:       trigger,
		Source:        "local_fallback",
		App:           appName,
		Verdict:       "safe",
		LocalTimezone: localTZ,
		Risks:         []string{},
		Jump: DesktopJumpTarget{
			Tab:     "routing",
			JumpURL: BuildRouterJumpURL(routerBaseURL, DesktopJumpTarget{Tab: "routing"}),
		},
	}

	var envSnap EnvSyncStatus
	if m.envFallbackFn != nil {
		envSnap = m.envFallbackFn(ctx)
	}
	eg := envSnap.ExitGeo
	if localTZ == "" {
		localTZ = envSnap.CurrentTimezone
		res.LocalTimezone = localTZ
	}

	res.SlotID = eg.SlotID
	res.SlotName = eg.SlotName
	res.ExitIP = eg.IP
	res.ExitCountryCode = strings.ToUpper(eg.CountryCode)
	res.ExitCountry = firstNonEmptyStr(eg.CountryName, eg.CountryCode)
	res.IANATZ = eg.IANATZ
	res.RouteSource = eg.RouteSource
	res.DeviceManaged = strings.HasPrefix(eg.Source, "router")

	if m.roamingExposedFn != nil {
		if exposed, homeProf := m.roamingExposedFn(); exposed {
			res.Verdict = "block_recommended"
			res.AIEgressOK = false
			anchor := "家里固定海外住宅出口"
			if homeProf != nil && homeProf.AnchorExitIP != "" {
				anchor = fmt.Sprintf("家里固定住宅出口 %s (%s · %s)",
					firstNonEmptyStr(homeProf.AnchorSlotName, "专线"),
					firstNonEmptyStr(homeProf.AnchorCountryCode, "海外"),
					homeProf.AnchorExitIP)
			}
			res.Risks = append([]string{
				fmt.Sprintf("随身 AI 护航离网预警：当前已离开路由器局域网且未连通异地回连隧道，直接启动 %s 将偏离%s并触发异地裸连风控", appName, anchor),
			}, res.Risks...)
		}
	}

	if res.Verdict != "block_recommended" {
		if !eg.Detected || strings.EqualFold(eg.CountryCode, "CN") {
			res.Verdict = "block_recommended"
			res.AIEgressOK = false
			if strings.EqualFold(eg.CountryCode, "CN") {
				res.Risks = append(res.Risks, fmt.Sprintf("检测到当前出口位于中国大陆（%s），启动 %s 存在裸连封号风险，请先启用路由器海外 AI 线路", firstNonEmptyStr(eg.IP, "CN"), appName))
			} else {
				res.Risks = append(res.Risks, fmt.Sprintf("未检测到有效的海外 AI 代理出口，启动 %s 存在裸连或断流风险", appName))
			}
		} else {
			res.AIEgressOK = true
			if isTimezoneConflictWithExit(localTZ, eg.CountryCode, eg.IANATZ) {
				res.Verdict = "warning"
				res.TimezoneMismatch = true
				res.Risks = append(res.Risks, fmt.Sprintf("海外 AI 出口已就绪（%s · %s），但本机时区仍为 %s，建议一键对齐时区降低风控概率",
					firstNonEmptyStr(eg.CountryName, eg.CountryCode), firstNonEmptyStr(eg.IANATZ, eg.WindowsTZ), localTZ))
			}
		}
	}

	res.ExitSummary = buildPreflightExitSummary(res)
	if len(res.Risks) > 0 {
		res.Summary = res.Risks[0]
	} else {
		res.Summary = fmt.Sprintf("起飞安检通过：%s 海外出口（%s）与本机时区均正常", appName, res.ExitSummary)
	}
	return res
}

func (m *PreflightGuardManager) recordAndNotify(res PreflightCheckResult) {
	mute := false
	if m.getMute != nil {
		mute = m.getMute()
	}

	m.mu.Lock()
	next := make([]PreflightCheckResult, 0, MaxPreflightAuditLogs)
	next = append(next, res)
	for _, old := range m.recentChecks {
		if len(next) >= MaxPreflightAuditLogs {
			break
		}
		next = append(next, old)
	}
	m.recentChecks = next

	if res.Verdict == "safe" {
		// Clear active alert if environment is now healthy
		m.activeAlert = nil
	} else {
		cp := res
		m.activeAlert = &cp
	}
	onBalloon := m.onBalloon
	m.mu.Unlock()

	// All-green checks remain 100% silent (zero popup spam!).
	// High-risk / warning verdicts push a tray alert when triggered automatically (or when risky and not muted).
	if res.Verdict != "safe" && !mute && onBalloon != nil && res.Trigger == "auto" {
		title := fmt.Sprintf("%s · 起飞前安检预警 (%s)", AppNameCN, res.App)
		if res.Verdict == "block_recommended" {
			title = fmt.Sprintf("%s · 裸连高危预警 (%s)", AppNameCN, res.App)
		}
		onBalloon(title, res.Summary)
	}
}
