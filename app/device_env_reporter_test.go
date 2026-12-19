package main

import (
	"context"
	"encoding/json"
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
