package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRemoteLanBootstrapRoamingForwardAddrPortAndFallback(t *testing.T) {
	sendForward := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/remote-lan/client/bootstrap" {
			http.NotFound(w, r)
			return
		}
		resp := map[string]any{
			"ok": true,
			"router": map[string]any{
				"router_name": "Cairn-Home",
				"virtual_ip":  "10.144.144.1",
				"webui_url":   "http://10.144.144.1",
			},
			"tunnel": map[string]any{
				"assigned_ip":       "10.144.144.10",
				"router_public_key": "pub-key-1",
				"endpoints":         []string{"1.2.3.4:51820"},
				"allowed_lan_cidrs": []string{"192.168.101.0/24"},
				"allow_exit_node":   true,
				"dns_servers":       []string{"10.144.144.1"},
			},
			"quick_services": []any{},
			"config_version": 2,
		}
		if sendForward {
			resp["tunnel"].(map[string]any)["roaming_forward_addr"] = "10.144.144.1"
			resp["tunnel"].(map[string]any)["roaming_forward_port"] = 8080
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	statePath := filepath.Join(t.TempDir(), "remote_lan_state.json")
	mgr := NewRemoteLanManager(statePath, "test-pc", nil)
	defer mgr.Stop()
	mgr.mu.Lock()
	mgr.state.Routers = []RemoteLanRouterProfile{
		{
			RouterID:    "router-1",
			RouterURL:   srv.URL,
			RouterName:  "Cairn-Home",
			DeviceID:    "dev-1",
			DeviceToken: "tok-1",
			Status:      RemoteLanStatusIdle,
		},
	}
	mgr.state.ActiveRouterID = "router-1"
	mgr.mu.Unlock()

	if err := mgr.Bootstrap(context.Background(), "router-1"); err != nil {
		t.Fatalf("Bootstrap with roaming_forward failed: %v", err)
	}
	addr, port := mgr.ActiveRoamingForwardEndpoint()
	if addr != "10.144.144.1" || port != 8080 {
		t.Fatalf("expected roaming forward 10.144.144.1:8080, got %q:%d", addr, port)
	}
	snap := mgr.StatusSnapshot()
	if len(snap.Routers) != 1 || snap.Routers[0].RoamingForwardAddr != "10.144.144.1" || snap.Routers[0].RoamingForwardPort != 8080 {
		t.Fatalf("expected router view to expose roaming_forward_addr/port, got %+v", snap.Routers)
	}

	// Now verify graceful fallback when router omits roaming_forward_addr / roaming_forward_port
	sendForward = false
	if err := mgr.Bootstrap(context.Background(), "router-1"); err != nil {
		t.Fatalf("Bootstrap fallback failed: %v", err)
	}
	addr, port = mgr.ActiveRoamingForwardEndpoint()
	if addr != "" || port != 0 {
		t.Fatalf("expected empty fallback when bootstrap omits roaming_forward, got %q:%d", addr, port)
	}
}

func TestAIGuardStateSyncsToOwnRoamingActiveAndFullDiagReport(t *testing.T) {
	app := NewAppController("127.0.0.1", 1)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	app.aiGuard.UpdateGuardState(GuardStateLANGuard)
	if app.isOwnRoamingActive() {
		t.Fatalf("expected isOwnRoamingActive=false in LAN_GUARD")
	}

	app.aiGuard.UpdateGuardState(GuardStateRoamingConnected)
	if !app.isOwnRoamingActive() {
		t.Fatalf("expected isOwnRoamingActive=true in ROAMING_CONNECTED")
	}

	app.aiGuard.UpdateGuardState(GuardStateRoamingFailClosed)
	if !app.isOwnRoamingActive() {
		t.Fatalf("expected isOwnRoamingActive=true in ROAMING_FAIL_CLOSED")
	}

	rep := app.BuildFullDiagReport(context.Background())
	if rep.RoamingGuardState != GuardStateRoamingFailClosed {
		t.Fatalf("expected FullDiagReport.RoamingGuardState=%q, got %q", GuardStateRoamingFailClosed, rep.RoamingGuardState)
	}
	if !rep.RoamingFailClosed {
		t.Fatalf("expected FullDiagReport.RoamingFailClosed=true")
	}
	if !strings.Contains(rep.ReportText, "出差漫游守卫: 状态=ROAMING_FAIL_CLOSED") {
		t.Fatalf("expected ReportText to include roaming guard status, got:\n%s", rep.ReportText)
	}
	foundFailClosedIssue := false
	for _, iss := range rep.Issues {
		if strings.Contains(iss.Title, "Fail-Closed") {
			foundFailClosedIssue = true
			break
		}
	}
	if !foundFailClosedIssue {
		t.Fatalf("expected Fail-Closed issue in FullDiagReport.Issues, got %+v", rep.Issues)
	}
}

func TestPhase3VersionAndADR016RoamingBoxTokens(t *testing.T) {
	if AppVersion != "1.14.7" {
		t.Fatalf("expected AppVersion 1.14.7, got %q", AppVersion)
	}
	if DBIPAttribution != "IP Geolocation by DB-IP" {
		t.Fatalf("unexpected DB-IP attribution: %q", DBIPAttribution)
	}
	for _, bad := range []string{"var(--radius-ctrl)", "var(--surface)"} {
		if strings.Contains(panelHeadCSS, bad) {
			t.Fatalf("panelHeadCSS must not reference removed pre-ADR-016 token %q", bad)
		}
	}
	if !strings.Contains(panelHeadCSS, ".roaming-svc-row") || !strings.Contains(panelHeadCSS, "background: var(--card-alt);") {
		t.Fatalf("panelHeadCSS must style .roaming-svc-row with ADR-016 --card-alt token")
	}
	if !strings.Contains(panelHeadCSS, ".discover-pill") || !strings.Contains(panelBodyHTML, `id="pairDiscoverRow"`) {
		t.Fatalf("expected P1-4B LAN discovery pill styles and DOM container")
	}
	if !strings.Contains(panelScriptHTML, "parseSmartPairInput") || !strings.Contains(panelScriptHTML, "qs.get('open') === 'ai'") {
		t.Fatalf("expected P1-4A/B smart pair parser and ?open=ai handler in panelScriptHTML")
	}
	if regexp.MustCompile(`\besc\(`).MatchString(panelScriptHTML) {
		t.Fatalf("panelScriptHTML must not call undefined esc(...); use escHTML(...)")
	}
	if !strings.Contains(panelScriptHTML, `data-discover-ip="' + escHTML(r.ip)`) {
		t.Fatalf("expected .discover-pill rendering to escape via escHTML(...)")
	}
	if strings.Contains(panelScriptHTML, "'操作已完成'") {
		t.Fatalf("panelScriptHTML must not use ambiguous '操作已完成' hint; must recheck and report clear outcome")
	}
	for _, want := range []string{"已修复，复检通过", "复检仍存在该异常", "data-ar-recheck", "/api/repair/open-hosts-dir"} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Fatalf("panelScriptHTML missing v1.3.3 anti-risk recheck UX marker %q", want)
		}
	}
}

func TestSanitizeRoamingForwardAddrAndBootstrapValidation(t *testing.T) {
	cases := []struct {
		raw      string
		wantIP   string
		wantPort int
	}{
		{raw: "100.64.0.1", wantIP: "100.64.0.1", wantPort: 0},
		{raw: "100.64.0.1:10868", wantIP: "100.64.0.1", wantPort: 10868},
		{raw: "192.168.101.1:8080", wantIP: "192.168.101.1", wantPort: 8080},
		{raw: "127.0.0.1:18080", wantIP: "127.0.0.1", wantPort: 18080},
		// Must reject public IPs, domains, unspecified, multicast, control/space chars, out-of-range ports
		{raw: "8.8.8.8", wantIP: "", wantPort: 0},
		{raw: "8.8.8.8:8080", wantIP: "", wantPort: 0},
		{raw: "evil.example", wantIP: "", wantPort: 0},
		{raw: "evil.example:443", wantIP: "", wantPort: 0},
		{raw: "0.0.0.0", wantIP: "", wantPort: 0},
		{raw: "224.0.0.1", wantIP: "", wantPort: 0},
		{raw: "100.64.0.1\r\n--evil", wantIP: "", wantPort: 0},
		{raw: "100.64.0.1 extra", wantIP: "", wantPort: 0},
		{raw: "100.64.0.1:0", wantIP: "", wantPort: 0},
		{raw: "100.64.0.1:70000", wantIP: "", wantPort: 0},
	}
	for _, tc := range cases {
		gotIP, gotPort := sanitizeRoamingForwardAddr(tc.raw)
		if gotIP != tc.wantIP || gotPort != tc.wantPort {
			t.Fatalf("sanitizeRoamingForwardAddr(%q) = (%q, %d), want (%q, %d)", tc.raw, gotIP, gotPort, tc.wantIP, tc.wantPort)
		}
	}

	// End-to-end Bootstrap + ActiveRoamingForwardEndpoint validation (host:port, public IP rejection, out-of-range port)
	var rawAddr string
	var rawPort int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"ok":     true,
			"router": map[string]any{"router_name": "Cairn-Home", "virtual_ip": "10.144.144.1", "webui_url": "http://10.144.144.1"},
			"tunnel": map[string]any{
				"assigned_ip":          "10.144.144.10",
				"roaming_forward_addr": rawAddr,
				"roaming_forward_port": rawPort,
			},
			"quick_services": []any{},
			"config_version": 3,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "remote_lan_state.json"), "test-pc", nil)
	defer mgr.Stop()
	mgr.mu.Lock()
	mgr.state.Routers = []RemoteLanRouterProfile{{RouterID: "r1", RouterURL: srv.URL, DeviceID: "d1", DeviceToken: "t1", Status: RemoteLanStatusIdle}}
	mgr.state.ActiveRouterID = "r1"
	mgr.mu.Unlock()

	// 1. ip:port format with port=0 -> adopts embedded port 10868
	rawAddr, rawPort = "100.64.0.1:10868", 0
	if err := mgr.Bootstrap(context.Background(), "r1"); err != nil {
		t.Fatalf("Bootstrap ip:port failed: %v", err)
	}
	if a, p := mgr.ActiveRoamingForwardEndpoint(); a != "100.64.0.1" || p != 10868 {
		t.Fatalf("expected 100.64.0.1:10868, got %q:%d", a, p)
	}

	// 2. Malicious public IP with valid port -> both rejected and fall back to ("", 0)
	rawAddr, rawPort = "8.8.8.8", 10868
	if err := mgr.Bootstrap(context.Background(), "r1"); err != nil {
		t.Fatalf("Bootstrap public IP failed: %v", err)
	}
	if a, p := mgr.ActiveRoamingForwardEndpoint(); a != "" || p != 0 {
		t.Fatalf("expected public IP rejected to ('', 0), got %q:%d", a, p)
	}

	// 3. Valid private IP with out-of-range port 70000 -> IP kept, invalid port falls back to 0
	rawAddr, rawPort = "100.64.0.1", 70000
	if err := mgr.Bootstrap(context.Background(), "r1"); err != nil {
		t.Fatalf("Bootstrap out-of-range port failed: %v", err)
	}
	if a, p := mgr.ActiveRoamingForwardEndpoint(); a != "100.64.0.1" || p != 0 {
		t.Fatalf("expected ('100.64.0.1', 0), got %q:%d", a, p)
	}

	// 4. Tampered persisted state rejected on read in ActiveRoamingForwardEndpoint
	mgr.mu.Lock()
	mgr.state.Routers[0].RoamingForwardAddr = "evil.example"
	mgr.state.Routers[0].RoamingForwardPort = 443
	mgr.mu.Unlock()
	if a, p := mgr.ActiveRoamingForwardEndpoint(); a != "" || p != 0 {
		t.Fatalf("expected tampered domain rejected on read, got %q:%d", a, p)
	}
}

func TestWebPanelGlobalWriteOriginMiddleware(t *testing.T) {
	app := NewAppController("127.0.0.1", 1)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Cross-site Origin on POST /api/roaming/guard/config -> 403
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/guard/config", strings.NewReader(`{"split_mode":"all_overseas"}`))
	reqCross.RemoteAddr = "127.0.0.1:54321"
	reqCross.Host = "127.0.0.1:18618"
	reqCross.Header.Set("Origin", "https://evil.example")
	recCross := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d (%s)", recCross.Code, recCross.Body.String())
	}

	// 2. DNS rebinding Host on POST /api/roaming/guard/config -> 403
	reqRebind := httptest.NewRequest(http.MethodPost, "http://evil.example:18618/api/roaming/guard/config", strings.NewReader(`{"split_mode":"all_overseas"}`))
	reqRebind.RemoteAddr = "127.0.0.1:54321"
	reqRebind.Host = "evil.example:18618"
	recRebind := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(recRebind, reqRebind)
	if recRebind.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d (%s)", recRebind.Code, recRebind.Body.String())
	}

	// 3. Same-origin POST /api/roaming/guard/config -> 200
	reqOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/guard/config", strings.NewReader(`{"split_mode":"all_overseas"}`))
	reqOK.RemoteAddr = "127.0.0.1:54321"
	reqOK.Host = "127.0.0.1:18618"
	reqOK.Header.Set("Origin", "http://127.0.0.1:18618")
	reqOK.Header.Set("Content-Type", "application/json")
	recOK := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for same-origin POST, got %d (%s)", recOK.Code, recOK.Body.String())
	}
}
