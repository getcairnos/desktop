package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFilterConflictingVPNAdapters_EaseTunAndOwnRoaming(t *testing.T) {
	adapters := []AdapterItem{
		{Name: "Ethernet", Description: "Intel I225-V", Status: "Up"},
		{Name: "easetun0", Description: "EaseTun Virtual Adapter", Status: "Up"},
		{Name: "WireGuard", Description: "WireGuard Tunnel", Status: "Up"},
		{Name: "cairn-roam-tun0", Description: "Cairn Roaming Wintun", Status: "Up"},
	}

	// When own roaming tunnel is NOT active, all 3 VPN/TUN adapters are flagged.
	all := FilterConflictingVPNAdapters(adapters, false)
	if len(all) != 3 {
		t.Fatalf("expected 3 VPN/TUN adapters when ownRoaming=false, got %d: %+v", len(all), all)
	}

	// When own roaming tunnel IS active, cairn-roam-tun0 is excluded while easetun0 & WireGuard stay flagged.
	filtered := FilterConflictingVPNAdapters(adapters, true)
	if len(filtered) != 2 {
		t.Fatalf("expected 2 conflicting adapters when ownRoaming=true, got %d: %+v", len(filtered), filtered)
	}
	for _, ad := range filtered {
		if strings.Contains(strings.ToLower(ad.Name), "cairn") {
			t.Fatalf("own cairn roaming adapter should be excluded, got %+v", ad)
		}
	}
}

func TestDeviceEnvReporter_ReportsAndRefreshesStateWithoutDirectBalloons(t *testing.T) {
	var receivedSnap DeviceEnvSnapshot
	var receivedAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/device-env" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		receivedAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&receivedSnap); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"snapshot": receivedSnap,
			"alerts": []map[string]any{
				{
					"id":       "alert:residential-drift:slot_us_resi",
					"category": "residential_risk",
					"severity": "critical",
					"title":    "高风控住宅出口 US-Resi 发生 IP 漂移",
					"summary":  "线路 US-Resi 触发防漂移熔断，已阻断访问",
					"slot_id":  "slot_us_resi",
				},
			},
		})
	}))
	defer srv.Close()

	var refreshCalls int
	var lastRefreshedAlerts []DeviceEnvAlertNotice
	fakeNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	rep := NewDeviceEnvReporter(
		func() (PairingCache, bool) {
			return PairingCache{McpToken: "test-mcp-token-xyz"}, true
		},
		nil,
		nil,
	)
	rep.SetOnReportUpdated(func(snap DeviceEnvSnapshot, alerts []DeviceEnvAlertNotice) {
		refreshCalls++
		lastRefreshedAlerts = append([]DeviceEnvAlertNotice(nil), alerts...)
	})
	rep.client = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	rep.nowFn = func() time.Time { return fakeNow }
	rep.collectFn = func() DeviceEnvSnapshot {
		return DeviceEnvSnapshot{
			Hostname:       "WORK-PC",
			OSTimezone:     "China Standard Time",
			OSIANATimezone: "Asia/Shanghai",
			VPNTunConflict: true,
			VPNTunAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Description: "EaseTun Adapter", Status: "Up"}},
			ActiveRiskApps: []string{"Claude.exe"},
			HelperVersion:  "1.5.0",
		}
	}

	snap, alerts, err := rep.ReportOnce(context.Background())
	if err != nil {
		t.Fatalf("ReportOnce error: %v", err)
	}
	if receivedAuth != "Bearer test-mcp-token-xyz" {
		t.Fatalf("expected Bearer auth header, got %q", receivedAuth)
	}
	if !receivedSnap.VPNTunConflict || len(receivedSnap.VPNTunAdapters) != 1 || receivedSnap.VPNTunAdapters[0].Name != "easetun0" {
		t.Fatalf("unexpected uploaded snapshot: %+v", receivedSnap)
	}
	if snap.Hostname != "WORK-PC" || len(alerts) != 1 {
		t.Fatalf("unexpected return snap/alerts: snap=%+v alerts=%+v", snap, alerts)
	}
	if refreshCalls != 1 || len(lastRefreshedAlerts) != 1 || lastRefreshedAlerts[0].ID != "alert:residential-drift:slot_us_resi" {
		t.Fatalf("expected onReportUpdated to refresh local state/badges, got calls=%d alerts=%+v", refreshCalls, lastRefreshedAlerts)
	}
	if cached := rep.LastAlerts(); len(cached) != 1 || cached[0].ID != "alert:residential-drift:slot_us_resi" {
		t.Fatalf("expected LastAlerts to cache router alerts for badge display, got %+v", cached)
	}
}

func TestMapWindowsTZToIANA_DeterministicAndNoPrefixKeys(t *testing.T) {
	cases := map[string]string{
		"China Standard Time":     "Asia/Shanghai",
		"Eastern Standard Time":   "America/New_York",
		"Central Standard Time":   "America/Chicago",
		"Pacific Standard Time":   "America/Los_Angeles",
		"Tokyo Standard Time":     "Asia/Tokyo",
		"Singapore Standard Time": "Asia/Singapore",
		"GMT Standard Time":       "Europe/London",
		"UTC":                     "Etc/UTC",
	}
	for winTZ, want := range cases {
		for i := 0; i < 20; i++ {
			got := mapWindowsTZToIANA(winTZ)
			if got != want {
				t.Fatalf("mapWindowsTZToIANA(%q) iter=%d: want %q, got %q", winTZ, i, want, got)
			}
		}
	}
	// Ensure no prefix-only keys are ever returned even for repeated lookups.
	for i := 0; i < 20; i++ {
		got := mapWindowsTZToIANA("Eastern Standard Time")
		if ianaPrefixOnlyKeys[got] {
			t.Fatalf("mapWindowsTZToIANA returned invalid prefix-only key %q", got)
		}
	}
}

func TestDesktopFeedManager_SoleArbitratedBalloonExitRespectsAllHints(t *testing.T) {
	hint := "badge_only"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/host/env-snapshot":
			_, _ = w.Write([]byte(`{"ok":true,"alerts":[{"id":"a1","category":"residential_risk","severity":"critical","title":"冲突 VPN","summary":"检测到第三方 VPN"}]}`))
		case "/api/ai-butler/desktop-feed":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                   true,
				"notify_dispatch_hint": hint,
				"alerts": []map[string]any{
					{
						"id":       "a1",
						"category": "residential_risk",
						"severity": "critical",
						"title":    "冲突 VPN",
						"summary":  "检测到第三方 VPN",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var balloons [][2]string
	feed := NewDesktopFeedManager(func() bool { return false }, func(title, body string) {
		balloons = append(balloons, [2]string{title, body})
	})
	rc := &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	creds := PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-single-exit"}

	rep := NewDeviceEnvReporter(func() (PairingCache, bool) { return creds, true }, nil, nil)
	rep.client = rc
	rep.collectFn = func() DeviceEnvSnapshot {
		return DeviceEnvSnapshot{
			VPNTunConflict: true,
			VPNTunAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Status: "Up"}},
		}
	}

	// 1. DeviceEnvReporter uploads snapshot & alerts; NEVER emits a balloon directly.
	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce failed: %v", err)
	}
	if len(balloons) != 0 {
		t.Fatalf("DeviceEnvReporter must NOT emit direct balloons, got %+v", balloons)
	}

	// 2. DesktopFeedManager respects badge_only, suppressed_dedup, and suppressed_dismissed -> 0 balloons.
	for _, suppressHint := range []string{"badge_only", "suppressed_dedup", "suppressed_dismissed"} {
		hint = suppressHint
		snap, err := feed.FetchOnce(context.Background(), creds, rc, true)
		if err != nil {
			t.Fatalf("FetchOnce(%s) failed: %v", suppressHint, err)
		}
		if len(snap.Alerts) != 1 {
			t.Fatalf("expected alert to remain visible in badge/feed under %s, got %+v", suppressHint, snap.Alerts)
		}
		if len(balloons) != 0 {
			t.Fatalf("expected 0 balloons under notify_dispatch_hint=%q, got %+v", suppressHint, balloons)
		}
	}

	// 3. When notifyArbiter returns "notify", DesktopFeedManager emits exactly ONE deduplicated balloon.
	hint = "notify"
	if _, err := feed.FetchOnce(context.Background(), creds, rc, true); err != nil {
		t.Fatalf("FetchOnce(notify) failed: %v", err)
	}
	if len(balloons) != 1 {
		t.Fatalf("expected 1 balloon under notify_dispatch_hint=notify, got %d: %+v", len(balloons), balloons)
	}
	// Repeat fetch within cooldown -> still 1 balloon total (deduplicated).
	if _, err := feed.FetchOnce(context.Background(), creds, rc, true); err != nil {
		t.Fatalf("FetchOnce(notify #2) failed: %v", err)
	}
	if len(balloons) != 1 {
		t.Fatalf("expected cooldown dedup to keep 1 balloon total, got %d", len(balloons))
	}
}

func TestBuildStructuredConflicts_MatchesRouterCanonicalMetadata(t *testing.T) {
	local := LocalOSConflictSnapshot{
		ConflictingAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Status: "Up"}},
		SystemProxy:         SystemProxyCheck{HasConflict: true, ProxyServer: "127.0.0.1:7890"},
		WinHTTPProxy:        WinHTTPProxyCheck{Enabled: true, ProxyServer: "127.0.0.1:8888"},
		EnvProxy: EnvProxyCheck{
			HasConflict: true,
			Variables:   []EnvProxyVar{{Name: "HTTPS_PROXY", Process: "http://127.0.0.1:7890"}},
		},
		DNSBypass:      true,
		IPv6DirectLeak: true,
	}
	got := buildStructuredConflicts(local)
	type expectedMeta struct {
		severity    string
		autoFixable bool
	}
	want := map[string]expectedMeta{
		ConflictCodeThirdPartyVPNActive: {severity: "critical", autoFixable: false},
		ConflictCodeSystemProxyActive:   {severity: "high", autoFixable: true},
		ConflictCodeEnvProxyActive:      {severity: "medium", autoFixable: false},
		ConflictCodeDNSOrHostsBypass:    {severity: "high", autoFixable: false},
		ConflictCodeIPv6PublicLeak:      {severity: "high", autoFixable: false},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d conflicts, got %d: %+v", len(want), len(got), got)
	}
	for _, item := range got {
		exp, ok := want[item.Code]
		if !ok {
			t.Fatalf("unexpected conflict code %q", item.Code)
		}
		if item.Severity != exp.severity || item.AutoFixable != exp.autoFixable {
			t.Fatalf("conflict %s metadata drift: got severity=%q auto_fixable=%v, want severity=%q auto_fixable=%v",
				item.Code, item.Severity, item.AutoFixable, exp.severity, exp.autoFixable)
		}
	}

	// WinHTTP-only proxy conflict must also stay aligned with router canonical auto_fixable=true.
	winHTTPOnly := buildStructuredConflicts(LocalOSConflictSnapshot{
		WinHTTPProxy: WinHTTPProxyCheck{Enabled: true, ProxyServer: "127.0.0.1:8888"},
	})
	if len(winHTTPOnly) != 1 || winHTTPOnly[0].Code != ConflictCodeSystemProxyActive || winHTTPOnly[0].Severity != "high" || !winHTTPOnly[0].AutoFixable {
		t.Fatalf("unexpected WinHTTP-only conflict metadata: %+v", winHTTPOnly)
	}
}

func TestDeviceEnvReporter_ConcurrentStartStopAndSnapshotDeepCopy(t *testing.T) {
	rep := NewDeviceEnvReporter(nil, nil, nil)
	rep.reportInterval = 50 * time.Millisecond
	rep.collectFn = func() DeviceEnvSnapshot {
		return DeviceEnvSnapshot{
			Hostname:       "HOST-A",
			VPNTunConflict: true,
			VPNTunAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Status: "Up"}},
			ActiveRiskApps: []string{"Claude.exe"},
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep.Start()
			rep.TriggerReport()
		}()
	}
	wg.Wait()
	rep.Stop()

	snap := rep.Snapshot()
	if len(snap.VPNTunAdapters) != 1 || len(snap.ActiveRiskApps) != 1 {
		t.Fatalf("expected populated snapshot, got %+v", snap)
	}
	// Mutating returned snapshot slices must not corrupt internal cached snapshot.
	snap.VPNTunAdapters[0].Name = "MUTATED"
	snap.ActiveRiskApps[0] = "MUTATED"
	snap2 := rep.Snapshot()
	if snap2.VPNTunAdapters[0].Name != "easetun0" || snap2.ActiveRiskApps[0] != "Claude.exe" {
		t.Fatalf("Snapshot() did not deep-copy slices: %+v", snap2)
	}
}

func TestDeviceEnvReporter_ActiveEntryResolver(t *testing.T) {
	var hits int
	roamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/device-env" && r.Method == http.MethodPost {
			hits++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer roamSrv.Close()

	rep := NewDeviceEnvReporter(
		func() (PairingCache, bool) {
			// Unreachable LAN IP; must route via activeEntryResolver instead.
			return PairingCache{RouterIP: "198.51.100.1", RouterPort: 80, McpToken: "tok"}, true
		},
		nil,
		nil,
	)
	rep.SetActiveEntryResolver(func() string { return roamSrv.URL })
	rep.collectFn = func() DeviceEnvSnapshot { return DeviceEnvSnapshot{Hostname: "ROAM-PC"} }

	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("expected ReportOnce via activeEntryResolver to succeed, got %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected 1 hit on roaming unified entry server, got %d", hits)
	}
}

func TestDetectVpnAdapters_IgnoresDownAdaptersAndUtunWordBoundary(t *testing.T) {
	adapters := []AdapterItem{
		{Name: "easetun0", Description: "EaseTun Virtual Adapter", Status: "Down"},
		{Name: "WireGuard", Description: "WireGuard Tunnel", Status: "Disconnected"},
		{Name: "Ethernet", Description: "Realtek Gaming Bluetooth/AutoTune NIC", Status: "Up"},
		{Name: "utun3", Description: "macOS/Linux utun", Status: "Up"},
	}
	res := DetectVpnAdapters(adapters)
	if !res.HasConflict || len(res.VpnTunAdapters) != 1 || res.VpnTunAdapters[0].Name != "utun3" {
		t.Fatalf("expected only active utun3 to match, got %+v", res)
	}
}

func TestWinHTTPAndDNSBypassAndIPv6Helpers(t *testing.T) {
	// WinHTTP binary: flags=0x03 (manual proxy enabled), len=14, "127.0.0.1:7890"
	proxyStr := "127.0.0.1:7890"
	bin := make([]byte, 16+len(proxyStr))
	bin[0] = 0x28
	bin[8] = 0x03
	bin[12] = byte(len(proxyStr))
	copy(bin[16:], proxyStr)
	on, addr := ParseWinHTTPSettingsBinary(bin)
	if !on || addr != proxyStr {
		t.Fatalf("expected WinHTTP enabled (%s), got on=%v addr=%q", proxyStr, on, addr)
	}

	// WinHTTP direct access binary: flags=0x01
	binDirect := make([]byte, 16)
	binDirect[0] = 0x28
	binDirect[8] = 0x01
	if on2, _ := ParseWinHTTPSettingsBinary(binDirect); on2 {
		t.Fatalf("expected WinHTTP direct access to return false")
	}

	// Netsh parser (English & Chinese)
	if on3, _ := ParseNetshWinHTTPProxyOutput("Current WinHTTP proxy settings:\n\n    Direct access (no proxy server)."); on3 {
		t.Fatalf("expected netsh direct access false")
	}
	if on4, s4 := ParseNetshWinHTTPProxyOutput("Current WinHTTP proxy settings:\n\n    Proxy Server(s) :  127.0.0.1:8888"); !on4 || s4 != "127.0.0.1:8888" {
		t.Fatalf("expected netsh proxy 127.0.0.1:8888, got on=%v s=%q", on4, s4)
	}

	// DNS bypass logic
	if EvaluateDNSBypass(false, "192.168.101.1", []string{"8.8.8.8"}) {
		t.Fatalf("disconnected should not report dns_bypass")
	}
	if EvaluateDNSBypass(true, "192.168.101.1", []string{"192.168.101.1"}) {
		t.Fatalf("router DNS should not report dns_bypass")
	}
	if !EvaluateDNSBypass(true, "192.168.101.1", []string{"223.5.5.5", "8.8.8.8"}) {
		t.Fatalf("external DNS while connected should report dns_bypass=true")
	}

	// IPv6 global unicast leak detection (pure IP classification, zero network calls)
	if isGlobalPublicIPv6(net.ParseIP("fe80::1")) {
		t.Fatalf("link-local IPv6 must not be flagged as global leak")
	}
	if isGlobalPublicIPv6(net.ParseIP("fd00:1234::1")) {
		t.Fatalf("ULA IPv6 must not be flagged as global leak")
	}
	if !isGlobalPublicIPv6(net.ParseIP("240e:390:1234::1")) {
		t.Fatalf("global unicast IPv6 must be flagged as leak")
	}
}

func TestEnvSync_ADR012_NoPublicProbeOnCairnLAN(t *testing.T) {
	// Even with an unreachable router IP, when onCairnLAN=true, ADR-012 forbids falling back
	// to external public IP probing (must return immediately with Detected=false).
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	geo := DetectExitGeoWithLANState(ctx, "127.0.0.1", 1, nil, true)
	if geo.Detected {
		t.Fatalf("expected Detected=false when onCairnLAN=true and router returned no geo, got %+v", geo)
	}
	if geo.Source != "router_lan" {
		t.Fatalf("expected source=router_lan under ADR-012 suppression, got %q", geo.Source)
	}
	_ = start
}

func TestThreeFactorLANFingerprint(t *testing.T) {
	home := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-home-001",
	}

	// 1. All 3 factors match -> verified
	okRes := VerifyThreeFactorLANFingerprint(home, "192.168.101.1", []string{"192.168.101.1"}, "AA-BB-CC-DD-EE-FF", "gw-home-001", true)
	if !okRes.Verified || okRes.MismatchReason != "" {
		t.Fatalf("expected verified LAN, got %+v", okRes)
	}

	// 2. Hotel Wi-Fi shares 192.168.101.1 but different MAC -> caught!
	macMismatch := VerifyThreeFactorLANFingerprint(home, "192.168.101.1", []string{"192.168.101.1"}, "11:22:33:44:55:66", "gw-home-001", true)
	if macMismatch.Verified || !strings.Contains(macMismatch.MismatchReason, "gateway_mac_mismatch") {
		t.Fatalf("expected gateway_mac_mismatch, got %+v", macMismatch)
	}

	// 3. Same IP + MAC but different router gateway_id -> caught!
	idMismatch := VerifyThreeFactorLANFingerprint(home, "192.168.101.1", []string{"192.168.101.1"}, "aa:bb:cc:dd:ee:ff", "gw-other-999", true)
	if idMismatch.Verified || !strings.Contains(idMismatch.MismatchReason, "gateway_id_mismatch") {
		t.Fatalf("expected gateway_id_mismatch, got %+v", idMismatch)
	}

	// 4. Different subnet (e.g. phone hotspot 172.20.10.1) -> not verified, no collision mismatch
	roamRes := VerifyThreeFactorLANFingerprint(home, "192.168.101.1", []string{"172.20.10.1"}, "", "", false)
	if roamRes.Verified || roamRes.MismatchReason != "" {
		t.Fatalf("expected clean non-home subnet result, got %+v", roamRes)
	}
}

func TestDesktopFeed_ClientAndForegroundHeaders(t *testing.T) {
	var gotClient, gotFG string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/desktop-feed" {
			http.NotFound(w, r)
			return
		}
		gotClient = r.Header.Get("X-Cairn-Client")
		gotFG = r.Header.Get("X-Cairn-Foreground")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"alerts":[],"pending_approvals":[],"recent_receipts":[]}`))
	}))
	defer srv.Close()

	fg := true
	mgr := NewDesktopFeedManager(nil, nil)
	mgr.SetForegroundProvider(func() bool { return fg })
	rc := &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}

	if _, err := mgr.FetchOnce(context.Background(), PairingCache{McpToken: "tok"}, rc, false); err != nil {
		t.Fatalf("FetchOnce #1 failed: %v", err)
	}
	if gotClient != "desktop" || gotFG != "true" {
		t.Fatalf("expected X-Cairn-Client=desktop X-Cairn-Foreground=true, got client=%q fg=%q", gotClient, gotFG)
	}

	fg = false
	if _, err := mgr.FetchOnce(context.Background(), PairingCache{McpToken: "tok"}, rc, false); err != nil {
		t.Fatalf("FetchOnce #2 failed: %v", err)
	}
	if gotClient != "desktop" || gotFG != "false" {
		t.Fatalf("expected X-Cairn-Client=desktop X-Cairn-Foreground=false, got client=%q fg=%q", gotClient, gotFG)
	}
}

func TestAntiRiskGuard_ADR011AndSnoozeExpiry(t *testing.T) {
	guard := NewAntiRiskGuardManager()
	fakeNow := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	guard.nowFn = func() time.Time { return fakeNow }

	in := AntiRiskEvalInput{
		RouterBaseURL: "http://192.168.101.1",
		LocalConflicts: LocalOSConflictSnapshot{
			SystemProxy:          SystemProxyCheck{HasConflict: true, ProxyServer: "127.0.0.1:7890"},
			EnvProxy:             EnvProxyCheck{HasConflict: true},
			ConflictingAdapters:  []DeviceEnvVPNAdapter{{Name: "easetun0", Description: "EaseTun", Status: "Up"}},
			DNSBypass:            true,
			DNSServers:           []string{"8.8.8.8"},
			IPv6DirectLeak:       true,
			HostsOverrideDomains: []string{"claude.ai"},
		},
		RouterEnvAlerts: []DeviceEnvAlertNotice{
			{
				ID:       "pin_tripped:slot_us_resi",
				Category: "residential_risk",
				Severity: "critical",
				Title:    "固定住宅出口 US-Resi 触发防漂移熔断",
				Summary:  "检测到出口 IP 漂移，已阻断访问保护账号",
			},
		},
		MatchedProcesses: []MatchedAIProcess{
			{AppID: "claude-code", DisplayName: "Claude Code CLI", ExeName: "node.exe", Tier: "L2", EcosystemID: "claude"},
		},
		LANVerified:       false,
		LANMismatchReason: "gateway_mac_mismatch: 疑似酒店撞车",
	}

	resp := guard.EvaluateAlerts(in)
	if len(resp.Alerts) != 7 {
		t.Fatalf("expected 7 alert cards (5 local + lan_mismatch + residential_risk), got %d", len(resp.Alerts))
	}

	// ADR-011 Iron Law: verify NO card or action proposes switching/rotating fixed landing exit IP!
	raw, _ := json.Marshal(resp)
	s := string(raw)
	for _, forbidden := range []string{"切换落地", "更换出口", "换一个节点", "换节点", "switch_slot", "switch_exit"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("ADR-011 VIOLATION: found forbidden phrase %q in anti-risk alerts: %s", forbidden, s)
		}
	}

	// Snooze for 30 minutes and verify expiry
	guard.Snooze("local:vpn_tun", 30*time.Minute)
	resp2 := guard.EvaluateAlerts(in)
	if resp2.SnoozedCount != 1 || len(resp2.Alerts) != 6 {
		t.Fatalf("expected 1 snoozed and 6 visible, got snoozed=%d visible=%d", resp2.SnoozedCount, len(resp2.Alerts))
	}

	fakeNow = fakeNow.Add(31 * time.Minute)
	resp3 := guard.EvaluateAlerts(in)
	if resp3.SnoozedCount != 0 || len(resp3.Alerts) != 7 {
		t.Fatalf("expected snooze expired -> 7 visible, got snoozed=%d visible=%d", resp3.SnoozedCount, len(resp3.Alerts))
	}
}

func TestRouterIdentityHMACChallenge_VerifyAndRejectSpoofedGateway(t *testing.T) {
	token := "host-secret-token-001"
	routerID := "gw-home-001"
	nonce := "0123456789abcdef0123456789abcdef"
	validHMAC := ComputeRouterIdentityHMAC(token, routerID, nonce)

	// 1. Direct HMAC challenge verification
	if ok, reason := VerifyRouterIdentityChallenge(token, routerID, routerID, nonce, validHMAC); !ok || reason != "" {
		t.Fatalf("expected valid HMAC challenge to pass, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := VerifyRouterIdentityChallenge(token, routerID, routerID, nonce, "deadbeef"); ok || !strings.Contains(reason, "hmac_challenge_failed") {
		t.Fatalf("expected tampered HMAC to fail, got ok=%v reason=%q", ok, reason)
	}
	if ok, reason := VerifyRouterIdentityChallenge(token, routerID, "gw-evil-999", nonce, ComputeRouterIdentityHMAC(token, "gw-evil-999", nonce)); ok || !strings.Contains(reason, "gateway_id_mismatch") {
		t.Fatalf("expected mismatched router_id to fail, got ok=%v reason=%q", ok, reason)
	}

	home := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  routerID,
	}

	// 2. Three-factor + HMAC challenge integration
	passRes := VerifyThreeFactorLANFingerprintWithChallenge(home, "192.168.101.1", []string{"192.168.101.1"}, "aa:bb:cc:dd:ee:ff", routerID, true, true, true, "")
	if !passRes.Verified || !passRes.ChallengeVerified || passRes.MismatchReason != "" {
		t.Fatalf("expected verified + challenge_verified, got %+v", passRes)
	}
	failRes := VerifyThreeFactorLANFingerprintWithChallenge(home, "192.168.101.1", []string{"192.168.101.1"}, "aa:bb:cc:dd:ee:ff", routerID, true, true, false, "hmac_challenge_failed: spoofed")
	if failRes.Verified || failRes.ChallengeVerified || !strings.Contains(failRes.MismatchReason, "hmac_challenge_failed") {
		t.Fatalf("expected spoofed HMAC to fail verification, got %+v", failRes)
	}

	// 3. End-to-end RoamingGuardManager.CheckOnce with mock router-identity endpoint
	mode := "valid"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/session":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "gateway_id": routerID})
		case "/api/pairing/router-identity":
			if mode == "legacy404" {
				http.NotFound(w, r)
				return
			}
			n := r.URL.Query().Get("nonce")
			sig := ComputeRouterIdentityHMAC(token, routerID, n)
			if mode == "spoofed" {
				sig = ComputeRouterIdentityHMAC("wrong-token", routerID, n)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"router_id": routerID,
				"nonce":     n,
				"hmac":      sig,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newGuard := func() *RoamingGuardManager {
		cachePath := filepath.Join(t.TempDir(), "roaming_profile.json")
		mgr := NewRoamingGuardManager(
			cachePath,
			func() (string, int, *PairingCache) {
				return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: token}
			},
			func() bool { return true },
			nil,
		)
		// Registered AFTER t.TempDir() so LIFO cleanup stops & drains async profile sync BEFORE RemoveAll.
		t.Cleanup(mgr.Stop)
		mgr.homeProfile = cloneRoamingHomeProfile(home, false)
		mgr.clientOverride = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
		mgr.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
		mgr.localIPsFn = func() []string { return []string{"192.168.101.88"} }
		mgr.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }
		return mgr
	}

	// 3a. Valid HMAC -> enters LAN_GUARD (at_home_lan) with ChallengeVerified=true
	mode = "valid"
	stValid := newGuard().CheckOnce(context.Background())
	if stValid.State != RoamingStateAtHomeLAN || !stValid.LANVerified || !stValid.LANChallengeOK {
		t.Fatalf("expected at_home_lan with LANChallengeOK=true, got %+v", stValid)
	}

	// 3b. Spoofed gateway on same IP returning 200 with bad HMAC -> strictly rejected (never enters LAN_GUARD)
	mode = "spoofed"
	stSpoof := newGuard().CheckOnce(context.Background())
	if stSpoof.State == RoamingStateAtHomeLAN || stSpoof.LANVerified || stSpoof.LANChallengeOK || !strings.Contains(stSpoof.LANMismatchReason, "hmac_challenge_failed") {
		t.Fatalf("spoofed gateway MUST NOT enter at_home_lan, got %+v", stSpoof)
	}

	// 3c. Legacy firmware returning 404 on /api/pairing/router-identity -> smooth fallback to gateway_id
	mode = "legacy404"
	stLegacy := newGuard().CheckOnce(context.Background())
	if stLegacy.State != RoamingStateAtHomeLAN || !stLegacy.LANVerified || stLegacy.LANChallengeOK {
		t.Fatalf("expected legacy 404 fallback to enter at_home_lan with LANChallengeOK=false, got %+v", stLegacy)
	}
}

func TestRoamingGuardStopDrainsInFlightAsyncProfileSyncBeforeTempDirCleanup(t *testing.T) {
	profileEntered := make(chan struct{}, 1)
	handlerExited := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/session":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "gateway_id": "gw-drain-01"})
		case "/api/pairing/router-identity":
			http.NotFound(w, r)
		case "/api/ai-butler/roaming-profile":
			select {
			case profileEntered <- struct{}{}:
			default:
			}
			defer close(handlerExited)
			select {
			case <-r.Context().Done():
				return
			case <-time.After(3 * time.Second):
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "router_name": "LateWrite"})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cachePath := filepath.Join(tmpDir, "roaming_profile.json")
	mgr := NewRoamingGuardManager(
		cachePath,
		func() (string, int, *PairingCache) {
			return "192.168.101.1", 80, &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-drain"}
		},
		func() bool { return true },
		nil,
	)
	t.Cleanup(mgr.Stop)
	mgr.homeProfile = &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-drain-01",
	}
	mgr.clientOverride = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	mgr.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
	mgr.localIPsFn = func() []string { return []string{"192.168.101.88"} }
	mgr.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }

	st := mgr.CheckOnce(context.Background())
	if st.State != RoamingStateAtHomeLAN {
		t.Fatalf("expected at_home_lan, got %+v", st)
	}

	select {
	case <-profileEntered:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for async profile sync to enter HTTP handler")
	}

	stopStart := time.Now()
	mgr.Stop()
	if elapsed := time.Since(stopStart); elapsed > 1500*time.Millisecond {
		t.Fatalf("expected mgr.Stop() to cancel async profile sync promptly, took %v", elapsed)
	}

	select {
	case <-handlerExited:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected server handler to observe canceled request context before/upon Stop()")
	}

	// Verify canceled async refresh did NOT write any file or .tmp file into tmpDir after Stop().
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir(%s) failed: %v", tmpDir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected zero files written by canceled async profile sync, found %d entries", len(entries))
	}
}

func TestWindowsDoHBypassEvaluation(t *testing.T) {
	if EvaluateWindowsDoHBypass(false, "192.168.101.1", 2, []string{"8.8.8.8"}) {
		t.Fatalf("disconnected host must not report DoH bypass")
	}
	if !EvaluateWindowsDoHBypass(true, "192.168.101.1", 2, nil) {
		t.Fatalf("EnableAutoDoh=2 while connected must report DoH bypass")
	}
	if EvaluateWindowsDoHBypass(true, "192.168.101.1", 0, []string{"192.168.101.1"}) {
		t.Fatalf("router IP DoH only should not report bypass")
	}
	if !EvaluateWindowsDoHBypass(true, "192.168.101.1", 0, []string{"1.1.1.1"}) {
		t.Fatalf("external static DoH server 1.1.1.1 must report DoH bypass")
	}
}

func TestDeviceEnvReporter_Phase1HostEnvSnapshotAnd60sInterval(t *testing.T) {
	if DefaultDeviceEnvReportInterval != 60*time.Second {
		t.Fatalf("expected DefaultDeviceEnvReportInterval=60s per arch §3.4, got %v", DefaultDeviceEnvReportInterval)
	}

	var hitPath string
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitPath = r.URL.Path
		if r.URL.Path != "/api/host/env-snapshot" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotPayload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"alerts":[]}`))
	}))
	defer srv.Close()

	rep := NewDeviceEnvReporter(
		func() (PairingCache, bool) { return PairingCache{RouterIP: "192.168.101.1", McpToken: "tok-p1"}, true },
		func() []string { return []string{"Cursor.exe", "claude-code"} },
		func() bool { return false },
	)
	rep.client = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	rep.SetPhase1Providers(
		func() string { return "host_dev_01" },
		func() (string, *DeviceEnvRoamingInfo) {
			return GuardStateLANGuard, &DeviceEnvRoamingInfo{TunnelActive: false, LinkMode: "direct_lan", LinkLatencyMs: 1}
		},
		func() []MatchedAIProcess {
			return []MatchedAIProcess{
				{AppID: "cursor_ide", DisplayName: "Cursor", ExeName: "Cursor.exe", Tier: "L1", EcosystemID: "cursor"},
				{AppID: "claude-code", DisplayName: "Claude Code CLI", ExeName: "node.exe", Tier: "L2", EcosystemID: "anthropic"},
			}
		},
	)

	snap, _, err := rep.ReportOnce(context.Background())
	if err != nil {
		t.Fatalf("ReportOnce to /api/host/env-snapshot failed: %v", err)
	}
	if hitPath != "/api/host/env-snapshot" {
		t.Fatalf("expected primary POST /api/host/env-snapshot, got %q", hitPath)
	}
	if snap.SchemaVersion != 1 || snap.ClientID != "host_dev_01" || snap.GuardState != GuardStateLANGuard {
		t.Fatalf("unexpected Phase 1 snapshot header: %+v", snap)
	}
	if snap.OSEnv == nil || snap.Roaming == nil || snap.Roaming.TunnelActive {
		t.Fatalf("expected LAN_GUARD os_env & zero-TUN roaming block, got os_env=%+v roaming=%+v", snap.OSEnv, snap.Roaming)
	}
	if len(snap.ActiveAIApps) != 2 {
		t.Fatalf("expected 2 structured active_ai_apps, got %+v", snap.ActiveAIApps)
	}
	for _, key := range []string{"schema_version", "client_id", "os", "guard_state", "os_env", "active_ai_apps", "roaming"} {
		if _, ok := gotPayload[key]; !ok {
			t.Fatalf("expected JSON key %q in POST /api/host/env-snapshot payload, got %v", key, gotPayload)
		}
	}
}
