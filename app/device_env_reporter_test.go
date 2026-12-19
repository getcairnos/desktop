package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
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

func TestDeviceEnvReporter_ReportAndDeduplicatedBalloons(t *testing.T) {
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

	var balloons [][2]string
	muted := false
	fakeNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	rep := NewDeviceEnvReporter(
		func() (PairingCache, bool) {
			return PairingCache{McpToken: "test-mcp-token-xyz"}, true
		},
		func() bool { return muted },
		func(title, body string) {
			balloons = append(balloons, [2]string{title, body})
		},
		nil,
		nil,
	)
	rep.client = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	rep.alertCooldown = 30 * time.Minute
	rep.nowFn = func() time.Time { return fakeNow }
	rep.collectFn = func() DeviceEnvSnapshot {
		return DeviceEnvSnapshot{
			Hostname:       "WORK-PC",
			OSTimezone:     "China Standard Time",
			OSIANATimezone: "Asia/Shanghai",
			VPNTunConflict: true,
			VPNTunAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Description: "EaseTun Adapter", Status: "Up"}},
			ActiveRiskApps: []string{"Claude.exe"},
			HelperVersion:  "1.2.25",
		}
	}

	// 1. First report: uploads snapshot and emits 2 balloons (VPN conflict + residential drift).
	snap, alerts, err := rep.ReportOnce(context.Background())
	if err != nil {
		t.Fatalf("ReportOnce #1 error: %v", err)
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
	if len(balloons) != 2 {
		t.Fatalf("expected 2 balloons on first detection, got %d: %+v", len(balloons), balloons)
	}

	// 2. Second report 5 minutes later (within 30m cooldown): 0 new balloons!
	fakeNow = fakeNow.Add(5 * time.Minute)
	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce #2 error: %v", err)
	}
	if len(balloons) != 2 {
		t.Fatalf("expected cooldown to suppress duplicate balloons, got %d total", len(balloons))
	}

	// 3. Report after cooldown expires (31m later) while muted: still 0 new balloons!
	muted = true
	fakeNow = fakeNow.Add(31 * time.Minute)
	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce #3 error: %v", err)
	}
	if len(balloons) != 2 {
		t.Fatalf("expected mute to suppress balloons, got %d total", len(balloons))
	}

	// 4. Unmute after cooldown -> balloons fire again!
	muted = false
	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce #4 error: %v", err)
	}
	if len(balloons) != 4 {
		t.Fatalf("expected balloons to re-fire after cooldown & unmute, got %d total", len(balloons))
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

func TestDeviceEnvReporter_OrderIndependentAdapterDedup(t *testing.T) {
	var balloons [][2]string
	fakeNow := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	orderToggle := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	rep := NewDeviceEnvReporter(
		func() (PairingCache, bool) { return PairingCache{McpToken: "tok"}, true },
		func() bool { return false },
		func(title, body string) { balloons = append(balloons, [2]string{title, body}) },
		nil,
		nil,
	)
	rep.client = &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	rep.alertCooldown = 30 * time.Minute
	rep.nowFn = func() time.Time { return fakeNow }
	rep.collectFn = func() DeviceEnvSnapshot {
		adapters := []DeviceEnvVPNAdapter{
			{Name: "easetun0", Status: "Up"},
			{Name: "WireGuard", Status: "Up"},
		}
		if orderToggle {
			adapters[0], adapters[1] = adapters[1], adapters[0]
		}
		return DeviceEnvSnapshot{
			VPNTunConflict: true,
			VPNTunAdapters: adapters,
		}
	}

	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce #1 failed: %v", err)
	}
	if len(balloons) != 1 {
		t.Fatalf("expected 1 balloon initially, got %d", len(balloons))
	}

	// Flip adapter order 2 minutes later -> dedup key must stay identical, 0 new balloons.
	orderToggle = true
	fakeNow = fakeNow.Add(2 * time.Minute)
	if _, _, err := rep.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce #2 failed: %v", err)
	}
	if len(balloons) != 1 {
		t.Fatalf("expected adapter order flip within cooldown to be deduplicated, got %d balloons", len(balloons))
	}
}

func TestDeviceEnvReporter_ConcurrentStartStopAndSnapshotDeepCopy(t *testing.T) {
	rep := NewDeviceEnvReporter(nil, nil, nil, nil, nil)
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
