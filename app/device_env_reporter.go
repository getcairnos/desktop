package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DefaultDeviceEnvReportInterval     = 60 * time.Second
	DefaultDeviceEnvMinTriggerInterval = 2 * time.Second

	// Canonical OS-level conflict codes aligned 1:1 with the router DeviceEnvSnapshot hub contract:
	//   - THIRD_PARTY_VPN_ACTIVE : severity="critical", auto_fixable=false
	//   - SYSTEM_PROXY_ACTIVE    : severity="high",     auto_fixable=true
	//   - ENV_PROXY_ACTIVE       : severity="medium",   auto_fixable=false
	//   - DNS_OR_HOSTS_BYPASS    : severity="high",     auto_fixable=false
	//   - IPV6_PUBLIC_LEAK       : severity="high",     auto_fixable=false
	ConflictCodeThirdPartyVPNActive = "THIRD_PARTY_VPN_ACTIVE"
	ConflictCodeSystemProxyActive   = "SYSTEM_PROXY_ACTIVE"
	ConflictCodeEnvProxyActive      = "ENV_PROXY_ACTIVE"
	ConflictCodeDNSOrHostsBypass    = "DNS_OR_HOSTS_BYPASS"
	ConflictCodeIPv6PublicLeak      = "IPV6_PUBLIC_LEAK"
)

// DeviceEnvVPNAdapter mirrors the router state hub's DeviceEnvVPNAdapter JSON contract.
type DeviceEnvVPNAdapter struct {
	Name               string `json:"name"`
	Description        string `json:"description,omitempty"`
	Status             string `json:"status,omitempty"`
	HijacksPublicRoute bool   `json:"hijacks_public_route,omitempty"`
	RouteScope         string `json:"route_scope,omitempty"` // "public_default" | "private_only" | "unknown"
	Trusted            bool   `json:"trusted,omitempty"`
}

// DeviceEnvOSInfo is the structured Phase 1 OS-layer environment block (ADR-012).
type DeviceEnvOSInfo struct {
	IANATimezone       string   `json:"iana_timezone,omitempty"`
	SystemLocale       string   `json:"system_locale,omitempty"`
	DNSServers         []string `json:"dns_servers,omitempty"`
	DNSPointsToRouter  bool     `json:"dns_points_to_router"`
	DoHBypass          bool     `json:"doh_bypass,omitempty"`
	IPv6PublicDetected bool     `json:"ipv6_public_detected"`
}

// DeviceEnvConflictItem is a structured OS-level conflict reported to the router state hub.
type DeviceEnvConflictItem struct {
	Code        string `json:"code"`
	Severity    string `json:"severity"` // "critical" | "high" | "medium"
	Summary     string `json:"summary"`
	AutoFixable bool   `json:"auto_fixable"`
}

// DeviceEnvActiveAIApp is a privacy-safe summary of a detected AI desktop/IDE/CLI app.
// Strictly contains NO command-line arguments or secrets.
type DeviceEnvActiveAIApp struct {
	AppID            string   `json:"app_id"`
	DisplayName      string   `json:"display_name"`
	EcosystemIDs     []string `json:"ecosystem_ids,omitempty"`
	ProcessCount     int      `json:"process_count"`
	ConnCount        int      `json:"conn_count"`
	PreflightVerdict string   `json:"preflight_verdict,omitempty"`
}

// DeviceEnvRoamingInfo captures the host's roaming tunnel, WFP outbound lock & fail-closed status.
type DeviceEnvRoamingInfo struct {
	TunnelActive           bool                   `json:"tunnel_active"`
	LinkMode               string                 `json:"link_mode,omitempty"`
	LinkLatencyMs          int64                  `json:"link_latency_ms"`
	SplitMode              string                 `json:"split_mode,omitempty"`
	WFPArmed               bool                   `json:"wfp_armed"`
	WFPDynamicSession      bool                   `json:"wfp_dynamic_session"`
	WFPRuleCount           int                    `json:"wfp_rule_count"`
	SlotPinTripped         bool                   `json:"slot_pin_tripped"`
	FailClosedBlockedCount int                    `json:"fail_closed_blocked_count"`
	RecentBlocks           []FailClosedBlockEvent `json:"recent_blocks,omitempty"`
}

const maxEnvSnapshotRecentBlocks = 10

// TruncateRecentFailClosedBlocks returns up to maxEnvSnapshotRecentBlocks (10) most recent
// sanitized Fail-Closed block events suitable for POST /api/host/env-snapshot.
func TruncateRecentFailClosedBlocks(events []FailClosedBlockEvent) []FailClosedBlockEvent {
	if len(events) == 0 {
		return nil
	}
	start := 0
	if len(events) > maxEnvSnapshotRecentBlocks {
		start = len(events) - maxEnvSnapshotRecentBlocks
	}
	out := make([]FailClosedBlockEvent, len(events)-start)
	copy(out, events[start:])
	return out
}

// DeviceEnvSnapshot is the ADR-012 OS/desktop environment snapshot reported by CairnHelper
// to POST /api/host/env-snapshot (with 404 fallback to POST /api/ai-butler/device-env).
type DeviceEnvSnapshot struct {
	// Phase 1 structured contract fields (arch §3.4)
	SchemaVersion int                     `json:"schema_version"`
	ClientID      string                  `json:"client_id,omitempty"`
	OS            string                  `json:"os,omitempty"`
	GuardState    string                  `json:"guard_state,omitempty"`
	OSEnv         *DeviceEnvOSInfo        `json:"os_env,omitempty"`
	Conflicts     []DeviceEnvConflictItem `json:"conflicts,omitempty"`
	ActiveAIApps  []DeviceEnvActiveAIApp  `json:"active_ai_apps,omitempty"`
	Roaming       *DeviceEnvRoamingInfo   `json:"roaming,omitempty"`

	// Existing flat fields preserved for full compatibility
	DeviceIP             string                `json:"device_ip,omitempty"`
	Hostname             string                `json:"hostname,omitempty"`
	OSPlatform           string                `json:"os_platform,omitempty"`
	OSVersion            string                `json:"os_version,omitempty"`
	OSTimezone           string                `json:"os_timezone,omitempty"`
	OSIANATimezone       string                `json:"os_iana_timezone,omitempty"`
	OSLocale             string                `json:"os_locale,omitempty"`
	DNSServers           []string              `json:"dns_servers,omitempty"`
	DNSBypass            bool                  `json:"dns_bypass"`
	SystemProxyOn        bool                  `json:"system_proxy_on"`
	SystemProxyAddr      string                `json:"system_proxy_addr,omitempty"`
	WinHTTPProxyOn       bool                  `json:"winhttp_proxy_on"`
	EnvProxyOn           bool                  `json:"env_proxy_on"`
	HostsAIOverride      bool                  `json:"hosts_ai_override"`
	HostsOverrideDomains []string              `json:"hosts_override_domains,omitempty"`
	IPv6DirectLeak       bool                  `json:"ipv6_direct_leak"`
	RoamingActive        bool                  `json:"roaming_active"`
	VPNTunConflict       bool                  `json:"vpn_tun_conflict"`
	VPNTunAdapters       []DeviceEnvVPNAdapter `json:"vpn_tun_adapters,omitempty"`
	ActiveRiskApps       []string              `json:"active_risk_apps,omitempty"`
	ActiveHighRiskApps   []HighRiskDesktopApp  `json:"active_high_risk_apps,omitempty"`
	HelperVersion        string                `json:"helper_version,omitempty"`
	ReportedAt           string                `json:"reported_at,omitempty"`
}

// DeviceEnvAlertNotice represents a device-scoped anti-risk alert returned by the router state hub.
type DeviceEnvAlertNotice struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	SlotID   string `json:"slot_id,omitempty"`
	SlotName string `json:"slot_name,omitempty"`
}

// FilterConflictingVPNAdapters returns VPN/TUN adapters that conflict with Cairn router routing,
// excluding CairnHelper's own roaming tunnel adapter when ownRoamingActive is true, and excluding
// pure private-network adapters (RouteScope == "private_only" && !HijacksPublicRoute).
func FilterConflictingVPNAdapters(adapters []AdapterItem, ownRoamingActive bool) []DeviceEnvVPNAdapter {
	conflicting, _ := FilterConflictingVPNAdaptersWithTrusted(adapters, ownRoamingActive, nil)
	return conflicting
}

// FilterConflictingVPNAdaptersWithTrusted applies Layer-1 route-scope intent classification and
// Layer-2 user-trusted virtual adapter filtering with the public-route hijack safety guardrail:
//   - Own Cairn roaming adapter is skipped when ownRoamingActive is true.
//   - Pure private-only adapters (RouteScope == "private_only" && !HijacksPublicRoute) are placed
//     in privateOnly (never flagged as conflicting).
//   - Public-default hijacking adapters (HijacksPublicRoute == true) are ALWAYS flagged in conflicting
//     even if trusted (Trusted=true), ensuring safety guardrail re-alerts when e.g. Exit Node is enabled.
//   - Unknown-scope adapters (!HijacksPublicRoute && RouteScope == "unknown") are silently ignored when
//     trusted, and conservatively flagged when untrusted.
func FilterConflictingVPNAdaptersWithTrusted(adapters []AdapterItem, ownRoamingActive bool, trustedAdapters []string) (conflicting []DeviceEnvVPNAdapter, privateOnly []DeviceEnvVPNAdapter) {
	vpn := DetectVpnAdapters(adapters)
	if len(vpn.VpnTunAdapters) == 0 {
		return nil, nil
	}
	for _, ad := range vpn.VpnTunAdapters {
		lowName := strings.ToLower(strings.TrimSpace(ad.Name))
		lowDesc := strings.ToLower(strings.TrimSpace(ad.Description))
		if ownRoamingActive && (strings.Contains(lowName, "cairn") || strings.Contains(lowDesc, "cairn")) {
			continue
		}
		hijacks, scope := NormalizeRouteScope(ad.HijacksPublicRoute, ad.RouteScope)
		trusted := IsTrustedVirtualAdapter(ad.Name, ad.Description, trustedAdapters)
		item := DeviceEnvVPNAdapter{
			Name:               strings.TrimSpace(ad.Name),
			Description:        strings.TrimSpace(ad.Description),
			Status:             strings.TrimSpace(ad.Status),
			HijacksPublicRoute: hijacks,
			RouteScope:         scope,
			Trusted:            trusted,
		}
		if !hijacks && scope == RouteScopePrivateOnly {
			privateOnly = append(privateOnly, item)
			continue
		}
		if !hijacks && trusted {
			continue
		}
		conflicting = append(conflicting, item)
	}
	return conflicting, privateOnly
}

// windowsTZToCanonicalIANA provides deterministic canonical IANA mappings for common Windows timezone IDs.
var windowsTZToCanonicalIANA = map[string]string{
	"china standard time":          "Asia/Shanghai",
	"taipei standard time":         "Asia/Taipei",
	"singapore standard time":      "Asia/Singapore",
	"tokyo standard time":          "Asia/Tokyo",
	"korea standard time":          "Asia/Seoul",
	"se asia standard time":        "Asia/Bangkok",
	"eastern standard time":        "America/New_York",
	"central standard time":        "America/Chicago",
	"mountain standard time":       "America/Denver",
	"pacific standard time":        "America/Los_Angeles",
	"alaskan standard time":        "America/Anchorage",
	"hawaiian standard time":       "Pacific/Honolulu",
	"gmt standard time":            "Europe/London",
	"w. europe standard time":      "Europe/Berlin",
	"romance standard time":        "Europe/Paris",
	"central europe standard time": "Europe/Budapest",
	"aus eastern standard time":    "Australia/Sydney",
	"utc":                          "Etc/UTC",
}

// ianaPrefixOnlyKeys lists non-leaf prefix entries present in ianaToWindowsTZ that are not valid IANA IDs.
var ianaPrefixOnlyKeys = map[string]bool{
	"America/Indiana":      true,
	"America/Kentucky":     true,
	"America/North_Dakota": true,
	"America/Argentina":    true,
}

// mapWindowsTZToIANA maps common Windows timezone IDs to canonical IANA timezone IDs deterministically.
func mapWindowsTZToIANA(winTZ string) string {
	w := strings.TrimSpace(winTZ)
	if w == "" {
		return ""
	}
	if canonical, ok := windowsTZToCanonicalIANA[strings.ToLower(w)]; ok {
		return canonical
	}
	var candidates []string
	for iana, win := range ianaToWindowsTZ {
		if strings.EqualFold(win, w) && strings.Contains(iana, "/") && !ianaPrefixOnlyKeys[iana] {
			candidates = append(candidates, iana)
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.Strings(candidates)
	return candidates[0]
}

// DeviceEnvReporter periodically (and on event trigger) collects the local DeviceEnvSnapshot,
// reports it to the router state hub (POST /api/host/env-snapshot, fallback /api/ai-butler/device-env),
// and refreshes local state/badges. Desktop Toast popups are strictly converged into DesktopFeedManager
// so all alerts obey the router notifyArbiter's notify_dispatch_hint without duplicate popups.
type DeviceEnvReporter struct {
	lifecycleMu sync.Mutex

	mu                 sync.Mutex
	cancel             context.CancelFunc
	done               chan struct{}
	triggerCh          chan struct{}
	reportInterval     time.Duration
	minTriggerInterval time.Duration
	lastSnap           DeviceEnvSnapshot
	lastAlerts         []DeviceEnvAlertNotice
	lastReportAt       time.Time

	getConn             func() (PairingCache, bool)
	onReportUpdated     func(snap DeviceEnvSnapshot, alerts []DeviceEnvAlertNotice)
	collectFn           func() DeviceEnvSnapshot
	nowFn               func() time.Time
	activeEntryResolver func() string
	guardStateProvider      func() (guardState string, roaming *DeviceEnvRoamingInfo)
	matchedAppsProvider     func() []MatchedAIProcess
	clientIDProvider        func() string
	trustedAdaptersProvider func() []string
	client                  *RouterClient
}

func NewDeviceEnvReporter(
	getConn func() (PairingCache, bool),
	getRunningApps func() []string,
	isOwnRoamingActive func() bool,
) *DeviceEnvReporter {
	r := &DeviceEnvReporter{
		triggerCh:          make(chan struct{}, 1),
		reportInterval:     DefaultDeviceEnvReportInterval,
		minTriggerInterval: DefaultDeviceEnvMinTriggerInterval,
		getConn:            getConn,
		nowFn:              time.Now,
	}
	r.collectFn = func() DeviceEnvSnapshot {
		routerIP := ""
		connected := false
		if getConn != nil {
			if creds, ok := getConn(); ok && strings.TrimSpace(creds.McpToken) != "" {
				connected = true
				routerIP = strings.TrimSpace(creds.RouterIP)
			}
		}
		r.mu.Lock()
		gsProv := r.guardStateProvider
		mpProv := r.matchedAppsProvider
		cidProv := r.clientIDProvider
		taProv := r.trustedAdaptersProvider
		r.mu.Unlock()

		var trusted []string
		if taProv != nil {
			trusted = taProv()
		}
		snap := collectLocalDeviceEnvSnapshotWithTrusted(routerIP, connected, getRunningApps, isOwnRoamingActive, trusted)
		if cidProv != nil {
			snap.ClientID = strings.TrimSpace(cidProv())
		}
		if gsProv != nil {
			gs, roamInfo := gsProv()
			if strings.TrimSpace(gs) != "" {
				snap.GuardState = strings.TrimSpace(gs)
			}
			if roamInfo != nil {
				snap.Roaming = roamInfo
			}
		}
		if mpProv != nil {
			if matched := mpProv(); len(matched) > 0 {
				snap.ActiveAIApps = buildActiveAIAppsFromMatched(matched)
			}
		}
		return snap
	}
	return r
}

// SetTrustedAdaptersProvider configures an optional provider returning user-trusted virtual adapter names.
func (r *DeviceEnvReporter) SetTrustedAdaptersProvider(fn func() []string) {
	r.mu.Lock()
	r.trustedAdaptersProvider = fn
	r.mu.Unlock()
}

// SetActiveEntryResolver configures an optional resolver (e.g. roamingTunnel.ActiveUnifiedEntryURL)
// so device-env reports work seamlessly when roaming via zero-driver unified local entry.
func (r *DeviceEnvReporter) SetActiveEntryResolver(fn func() string) {
	r.mu.Lock()
	r.activeEntryResolver = fn
	r.mu.Unlock()
}

// SetOnReportUpdated registers a callback invoked after each snapshot report to refresh local
// tray state/badges and wake DesktopFeedManager without emitting direct Toast popups.
func (r *DeviceEnvReporter) SetOnReportUpdated(fn func(snap DeviceEnvSnapshot, alerts []DeviceEnvAlertNotice)) {
	r.mu.Lock()
	r.onReportUpdated = fn
	r.mu.Unlock()
}

// SetPhase1Providers configures optional structured providers for client_id, guard_state/roaming,
// and privacy-safe matched AI processes.
func (r *DeviceEnvReporter) SetPhase1Providers(
	clientIDFn func() string,
	guardStateFn func() (string, *DeviceEnvRoamingInfo),
	matchedAppsFn func() []MatchedAIProcess,
) {
	r.mu.Lock()
	r.clientIDProvider = clientIDFn
	r.guardStateProvider = guardStateFn
	r.matchedAppsProvider = matchedAppsFn
	r.mu.Unlock()
}

// MapRoamingStateToGuardState maps internal RoamingGuardManager states to Phase 1 canonical GuardState values.
func MapRoamingStateToGuardState(roamingState string, ownRoamingActive bool) string {
	switch strings.TrimSpace(roamingState) {
	case RoamingStateAtHomeLAN:
		return GuardStateLANGuard
	case RoamingStateRoamingTunnelHome:
		return GuardStateRoamingConnected
	case RoamingStateRoamingExposed:
		return GuardStateRoamingFailClosed
	default:
		if ownRoamingActive {
			return GuardStateRoamingConnected
		}
		return GuardStateLANGuard
	}
}

func buildActiveAIAppsFromMatched(matched []MatchedAIProcess) []DeviceEnvActiveAIApp {
	if len(matched) == 0 {
		return nil
	}
	out := make([]DeviceEnvActiveAIApp, 0, len(matched))
	for _, m := range matched {
		var ecos []string
		if eco := strings.TrimSpace(m.EcosystemID); eco != "" {
			ecos = []string{eco}
		}
		out = append(out, DeviceEnvActiveAIApp{
			AppID:            m.AppID,
			DisplayName:      firstNonEmptyStr(m.DisplayName, m.AppID),
			EcosystemIDs:     ecos,
			ProcessCount:     1,
			PreflightVerdict: "safe",
		})
	}
	return out
}

// buildStructuredConflicts maps local OS conflict diagnostics into canonical DeviceEnvConflictItem
// entries whose severity and auto_fixable flags match the router DeviceEnvSnapshot hub 1:1.
func buildStructuredConflicts(local LocalOSConflictSnapshot) []DeviceEnvConflictItem {
	var out []DeviceEnvConflictItem
	if len(local.ConflictingAdapters) > 0 {
		names := make([]string, 0, len(local.ConflictingAdapters))
		for _, ad := range local.ConflictingAdapters {
			if lbl := firstNonEmptyStr(ad.Name, ad.Description); lbl != "" {
				names = append(names, lbl)
			}
		}
		out = append(out, DeviceEnvConflictItem{
			Code:        ConflictCodeThirdPartyVPNActive,
			Severity:    "critical",
			Summary:     fmt.Sprintf("检测到第三方虚拟网卡：%s", firstNonEmptyStr(strings.Join(names, ", "), "VPN/TUN")),
			AutoFixable: false,
		})
	}
	if local.SystemProxy.HasConflict || local.WinHTTPProxy.Enabled {
		detail := firstNonEmptyStr(local.SystemProxy.ProxyServer, local.SystemProxy.AutoConfigURL, local.WinHTTPProxy.ProxyServer, "已启用")
		out = append(out, DeviceEnvConflictItem{
			Code:        ConflictCodeSystemProxyActive,
			Severity:    "high",
			Summary:     fmt.Sprintf("系统代理指向 %s", detail),
			AutoFixable: true,
		})
	}
	if local.EnvProxy.HasConflict {
		var names []string
		for _, v := range local.EnvProxy.Variables {
			if v.Name != "NO_PROXY" {
				names = append(names, v.Name)
			}
		}
		out = append(out, DeviceEnvConflictItem{
			Code:        ConflictCodeEnvProxyActive,
			Severity:    "medium",
			Summary:     fmt.Sprintf("存在环境变量代理：%s", firstNonEmptyStr(strings.Join(names, ", "), "HTTP_PROXY/HTTPS_PROXY")),
			AutoFixable: false,
		})
	}
	if local.DNSBypass || local.DoHBypass || local.HostsFile.HasAIOverride {
		summary := "本机 DNS 未指向路由器"
		if local.DoHBypass {
			summary = "本机启用了 Windows DoH 策略，可能绕过路由器智能 DNS"
		} else if local.HostsFile.HasAIOverride {
			summary = fmt.Sprintf("本机 hosts 覆盖 AI 域名：%s", strings.Join(local.HostsOverrideDomains, ", "))
		}
		out = append(out, DeviceEnvConflictItem{
			Code:        ConflictCodeDNSOrHostsBypass,
			Severity:    "high",
			Summary:     summary,
			AutoFixable: false,
		})
	}
	if local.IPv6DirectLeak {
		out = append(out, DeviceEnvConflictItem{
			Code:        ConflictCodeIPv6PublicLeak,
			Severity:    "high",
			Summary:     "本机物理网卡存在公网 IPv6 直连地址（2000::/3）",
			AutoFixable: false,
		})
	}
	return out
}

func collectLocalDeviceEnvSnapshot(routerIP string, connected bool, getRunningApps func() []string, isOwnRoamingActive func() bool) DeviceEnvSnapshot {
	return collectLocalDeviceEnvSnapshotWithTrusted(routerIP, connected, getRunningApps, isOwnRoamingActive, nil)
}

func collectLocalDeviceEnvSnapshotWithTrusted(routerIP string, connected bool, getRunningApps func() []string, isOwnRoamingActive func() bool, trustedAdapters []string) DeviceEnvSnapshot {
	hostname, _ := os.Hostname()
	ownRoam := isOwnRoamingActive != nil && isOwnRoamingActive()
	local := CollectLocalOSConflictsWithTrusted(routerIP, connected, ownRoam, trustedAdapters)

	var winTZ, locale string
	if tz, ok, err := regReadString(hkeyLocalMachine, `SYSTEM\CurrentControlSet\Control\TimeZoneInformation`, "TimeZoneKeyName"); err == nil && ok {
		winTZ = strings.TrimSpace(tz)
	}
	if loc, ok, err := regReadString(hkeyCurrentUser, `Control Panel\International`, "LocaleName"); err == nil && ok {
		locale = strings.TrimSpace(loc)
	}
	var riskApps []string
	if getRunningApps != nil {
		riskApps = append(riskApps, getRunningApps()...)
	}

	ianaTZ := mapWindowsTZToIANA(winTZ)
	dnsPointsToRouter := connected && routerIP != "" && containsString(local.DNSServers, routerIP) && !local.DoHBypass
	guardState := GuardStateLANGuard
	linkMode := "direct_lan"
	if ownRoam {
		guardState = GuardStateRoamingConnected
		linkMode = "p2p"
	}

	return DeviceEnvSnapshot{
		SchemaVersion: 1,
		OS:            runtime.GOOS,
		GuardState:    guardState,
		OSEnv: &DeviceEnvOSInfo{
			IANATimezone:       ianaTZ,
			SystemLocale:       locale,
			DNSServers:         append([]string(nil), local.DNSServers...),
			DNSPointsToRouter:  dnsPointsToRouter,
			DoHBypass:          local.DoHBypass,
			IPv6PublicDetected: local.IPv6DirectLeak,
		},
		Conflicts: buildStructuredConflicts(local),
		Roaming: &DeviceEnvRoamingInfo{
			TunnelActive: ownRoam,
			LinkMode:     linkMode,
		},
		Hostname:             strings.TrimSpace(hostname),
		OSPlatform:           runtime.GOOS,
		OSVersion:            ReadWindowsOSVersion(),
		OSTimezone:           winTZ,
		OSIANATimezone:       ianaTZ,
		OSLocale:             locale,
		DNSServers:           local.DNSServers,
		DNSBypass:            local.DNSBypass,
		SystemProxyOn:        local.SystemProxy.HasConflict,
		SystemProxyAddr:      firstNonEmptyStr(local.SystemProxy.ProxyServer, local.SystemProxy.AutoConfigURL),
		WinHTTPProxyOn:       local.WinHTTPProxy.Enabled,
		EnvProxyOn:           local.EnvProxy.HasConflict,
		HostsAIOverride:      local.HostsFile.HasAIOverride,
		HostsOverrideDomains: local.HostsOverrideDomains,
		IPv6DirectLeak:       local.IPv6DirectLeak,
		RoamingActive:        ownRoam,
		VPNTunConflict:       len(local.ConflictingAdapters) > 0,
		VPNTunAdapters:       local.ConflictingAdapters,
		ActiveRiskApps:       riskApps,
		ActiveHighRiskApps:   DetectActiveHighRiskDesktopApps(),
		HelperVersion:        AppVersion,
		ReportedAt:           time.Now().UTC().Format(time.RFC3339),
	}
}

func (r *DeviceEnvReporter) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func (r *DeviceEnvReporter) Start() {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.stopLocked()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.mu.Lock()
	r.cancel = cancel
	r.done = done
	r.mu.Unlock()

	go func() {
		defer close(done)
		r.runLoop(ctx)
	}()
}

func (r *DeviceEnvReporter) Stop() {
	r.lifecycleMu.Lock()
	defer r.lifecycleMu.Unlock()
	r.stopLocked()
}

func (r *DeviceEnvReporter) stopLocked() {
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.cancel = nil
	r.done = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// TriggerReport schedules an immediate out-of-band snapshot collection and report (non-blocking).
func (r *DeviceEnvReporter) TriggerReport() {
	r.mu.Lock()
	ch := r.triggerCh
	r.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (r *DeviceEnvReporter) Snapshot() DeviceEnvSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := r.lastSnap
	if len(r.lastSnap.DNSServers) > 0 {
		cp.DNSServers = append([]string(nil), r.lastSnap.DNSServers...)
	}
	if len(r.lastSnap.HostsOverrideDomains) > 0 {
		cp.HostsOverrideDomains = append([]string(nil), r.lastSnap.HostsOverrideDomains...)
	}
	if len(r.lastSnap.VPNTunAdapters) > 0 {
		cp.VPNTunAdapters = append([]DeviceEnvVPNAdapter(nil), r.lastSnap.VPNTunAdapters...)
	}
	if len(r.lastSnap.ActiveRiskApps) > 0 {
		cp.ActiveRiskApps = append([]string(nil), r.lastSnap.ActiveRiskApps...)
	}
	if len(r.lastSnap.ActiveHighRiskApps) > 0 {
		cp.ActiveHighRiskApps = append([]HighRiskDesktopApp(nil), r.lastSnap.ActiveHighRiskApps...)
	}
	if r.lastSnap.OSEnv != nil {
		osCopy := *r.lastSnap.OSEnv
		if len(r.lastSnap.OSEnv.DNSServers) > 0 {
			osCopy.DNSServers = append([]string(nil), r.lastSnap.OSEnv.DNSServers...)
		}
		cp.OSEnv = &osCopy
	}
	if len(r.lastSnap.Conflicts) > 0 {
		cp.Conflicts = append([]DeviceEnvConflictItem(nil), r.lastSnap.Conflicts...)
	}
	if len(r.lastSnap.ActiveAIApps) > 0 {
		cp.ActiveAIApps = make([]DeviceEnvActiveAIApp, len(r.lastSnap.ActiveAIApps))
		for i, a := range r.lastSnap.ActiveAIApps {
			cp.ActiveAIApps[i] = a
			if len(a.EcosystemIDs) > 0 {
				cp.ActiveAIApps[i].EcosystemIDs = append([]string(nil), a.EcosystemIDs...)
			}
		}
	}
	if r.lastSnap.Roaming != nil {
		rCopy := *r.lastSnap.Roaming
		if len(r.lastSnap.Roaming.RecentBlocks) > 0 {
			rCopy.RecentBlocks = append([]FailClosedBlockEvent(nil), r.lastSnap.Roaming.RecentBlocks...)
		}
		cp.Roaming = &rCopy
	}
	return cp
}

func (r *DeviceEnvReporter) LastAlerts() []DeviceEnvAlertNotice {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lastAlerts) == 0 {
		return nil
	}
	return append([]DeviceEnvAlertNotice(nil), r.lastAlerts...)
}

func (r *DeviceEnvReporter) runLoop(ctx context.Context) {
	_, _, _ = r.ReportOnce(ctx)
	interval := r.reportInterval
	if interval <= 0 {
		interval = DefaultDeviceEnvReportInterval
	}
	minGap := r.minTriggerInterval
	if minGap <= 0 {
		minGap = DefaultDeviceEnvMinTriggerInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _, _ = r.ReportOnce(ctx)
		case <-r.triggerCh:
			r.mu.Lock()
			last := r.lastReportAt
			r.mu.Unlock()
			if !last.IsZero() && r.now().Sub(last) < minGap {
				continue
			}
			_, _, _ = r.ReportOnce(ctx)
		}
	}
}

func parseDeviceEnvAlertNotices(raw map[string]any) []DeviceEnvAlertNotice {
	items := mapSliceOfMaps(raw, "alerts")
	if len(items) == 0 {
		return nil
	}
	out := make([]DeviceEnvAlertNotice, 0, len(items))
	for _, it := range items {
		id := firstString(it, "id")
		title := firstString(it, "title")
		if id == "" || title == "" {
			continue
		}
		out = append(out, DeviceEnvAlertNotice{
			ID:       id,
			Category: strings.ToLower(firstString(it, "category")),
			Severity: strings.ToLower(firstString(it, "severity")),
			Title:    title,
			Summary:  firstString(it, "summary", "detail"),
			SlotID:   firstString(it, "slot_id"),
			SlotName: firstString(it, "slot_name"),
		})
	}
	return out
}

// ReportOnce collects a fresh DeviceEnvSnapshot, uploads it to POST /api/host/env-snapshot
// (with 404 fallback to POST /api/ai-butler/device-env) when connected to the Cairn router,
// and refreshes local state/badges. Toast popups are strictly delegated to DesktopFeedManager.
func (r *DeviceEnvReporter) ReportOnce(ctx context.Context) (DeviceEnvSnapshot, []DeviceEnvAlertNotice, error) {
	var snap DeviceEnvSnapshot
	if r.collectFn != nil {
		snap = r.collectFn()
	}
	r.mu.Lock()
	r.lastSnap = snap
	r.lastReportAt = r.now()
	entryResolver := r.activeEntryResolver
	onUpdated := r.onReportUpdated
	r.mu.Unlock()

	if r.getConn == nil {
		if onUpdated != nil {
			onUpdated(snap, nil)
		}
		return snap, nil, nil
	}
	creds, connected := r.getConn()
	if !connected || strings.TrimSpace(creds.McpToken) == "" {
		if onUpdated != nil {
			onUpdated(snap, nil)
		}
		return snap, nil, nil
	}

	rc := r.client
	if rc == nil {
		rc = NewRouterClientForCreds(creds)
		if entryResolver != nil {
			if entryURL := strings.TrimRight(strings.TrimSpace(entryResolver()), "/"); entryURL != "" {
				rc.BaseURL = entryURL
			}
		}
	}
	// Prefer Phase 1 standard endpoint POST /api/host/env-snapshot; smoothly fall back to
	// legacy /api/ai-butler/device-env when talking to older router firmware returning 404.
	urlStr := rc.baseURL() + "/api/host/env-snapshot"
	parsed, _, _, err := rc.doJSON(ctx, http.MethodPost, urlStr, creds.McpToken, snap, 5*time.Second)
	if IsHTTPStatus(err, http.StatusNotFound) {
		legacyURL := rc.baseURL() + "/api/ai-butler/device-env"
		parsed, _, _, err = rc.doJSON(ctx, http.MethodPost, legacyURL, creds.McpToken, snap, 5*time.Second)
	}

	var routerAlerts []DeviceEnvAlertNotice
	if err == nil && parsed != nil {
		routerAlerts = parseDeviceEnvAlertNotices(parsed)
		r.mu.Lock()
		r.lastAlerts = routerAlerts
		r.mu.Unlock()
	}

	// Refresh local tray status/badges and trigger arbitrated DesktopFeedManager refresh;
	// never emit direct Windows Toast balloons here.
	if onUpdated != nil {
		onUpdated(snap, routerAlerts)
	}
	return snap, routerAlerts, err
}
