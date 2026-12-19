package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebPanelFixedPort18618AndFallback(t *testing.T) {
	app1 := NewAppController("192.168.101.1", 80)
	app1.settingsPath = filepath.Join(t.TempDir(), "s1.json")
	defer app1.Shutdown()

	// Check if 18618 is currently free; if free, first server MUST grab 18618 and second MUST fall back.
	// If 18618 is already occupied by a running local instance, StartWebPanelServer MUST cleanly fall back!
	probeLn, probeErr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", DefaultWebPanelPort))
	if probeErr == nil {
		_ = probeLn.Close()
		wp1, err := StartWebPanelServer(app1)
		if err != nil {
			t.Fatalf("StartWebPanelServer primary failed: %v", err)
		}
		defer wp1.Close()
		wantPrimary := fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort)
		if wp1.URL() != wantPrimary {
			t.Fatalf("expected primary WebPanel URL %q, got %q", wantPrimary, wp1.URL())
		}

		app2 := NewAppController("192.168.101.1", 80)
		app2.settingsPath = filepath.Join(t.TempDir(), "s2.json")
		defer app2.Shutdown()
		wp2, err := StartWebPanelServer(app2)
		if err != nil {
			t.Fatalf("StartWebPanelServer fallback failed: %v", err)
		}
		defer wp2.Close()
		if wp2.URL() == wantPrimary || !strings.HasPrefix(wp2.URL(), "http://127.0.0.1:") {
			t.Fatalf("expected fallback URL != %q on 127.0.0.1, got %q", wantPrimary, wp2.URL())
		}
	} else {
		wpFallback, err := StartWebPanelServer(app1)
		if err != nil {
			t.Fatalf("StartWebPanelServer fallback when 18618 busy failed: %v", err)
		}
		defer wpFallback.Close()
		if wpFallback.URL() == fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort) {
			t.Fatalf("expected fallback port when 18618 already occupied")
		}
	}
}

func TestParseDesktopFeedRouterStatusAndCallerGeo(t *testing.T) {
	raw := map[string]any{
		"router_status": map[string]any{
			"enabled":             true,
			"pause_mode":          "none",
			"proxy_count":         5,
			"bound_device_count":  3,
			"online_device_count": 8,
			"guardian_mode":       "smart",
		},
		"caller_env_geo": map[string]any{
			"detected":               true,
			"device_ip":              "192.168.101.50",
			"slot_id":                "slot-1",
			"slot_name":              "美国芝加哥原生专线",
			"exit_ip":                "38.99.10.22",
			"country_code":           "US",
			"country_name":           "美国",
			"iana_tz":                "America/Chicago",
			"recommended_windows_tz": "Central Standard Time",
		},
	}
	snap := ParseDesktopFeedPayload(raw, "http://192.168.101.1", false)
	if !snap.RouterStatus.Enabled || snap.RouterStatus.ProxyCount != 5 || snap.RouterStatus.OnlineDeviceCount != 8 {
		t.Fatalf("unexpected RouterStatus: %+v", snap.RouterStatus)
	}
	if !snap.CallerEnvGeo.Detected || snap.CallerEnvGeo.SlotName != "美国芝加哥原生专线" || snap.CallerEnvGeo.ExitIP != "38.99.10.22" || snap.CallerEnvGeo.IANATZ != "America/Chicago" {
		t.Fatalf("unexpected CallerEnvGeo: %+v", snap.CallerEnvGeo)
	}
}

func TestWebPanelMinimalistTrayPopoverAndRemoteToolBus(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	for _, must := range []string{
		`id="trayPopoverShell"`,
		`id="popoverRouterCard"`,
		`id="popoverRoamingCard"`,
		`id="popoverPrefsCard"`,
		`id="pairDrawerCard"`,
		`id="ucCodeInput"`,
		`id="chkRoamingAuto"`,
		`id="chkAutoStart"`,
		`id="chkMuteNotif"`,
		`id="btnOpenRouterAdmin"`,
		`打开路由器管理后台`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("minimalist tray popover HTML missing required element %s", must)
		}
	}
	if cnt := strings.Count(html, `id="ucCodeInput"`); cnt != 1 {
		t.Fatalf("expected exactly 1 universal invite input #ucCodeInput, got %d", cnt)
	}
	for _, removedLegacy := range []string{
		`id="tab-overview"`,
		`id="tab-routing"`,
		`id="tab-remote"`,
		`id="tab-advanced"`,
		`id="topInviteCode"`,
		`id="rmInviteCode"`,
		`id="raCodeInput"`,
	} {
		if strings.Contains(html, removedLegacy) {
			t.Fatalf("legacy 4-tab or duplicate element %s must be removed in Phase 2 tray popover", removedLegacy)
		}
	}

	// Verify ToolBus registers all 5 remote-controlled local capability families + purity/process.
	defs := GetToolBusDefinitions()
	seen := make(map[string]bool, len(defs))
	for _, d := range defs {
		seen[d.Name] = true
	}
	for _, reqTool := range []string{
		"check_network_env",
		"flush_dns",
		"scan_ai_tools",
		"check_proxy_conflict",
		"get_env_status",
		"sync_env_mode",
		"mcp_manage",
		"compute_manage",
		"workspace_manage",
		"preflight_manage",
		"purity_manage",
		"process_telemetry_manage",
	} {
		if !seen[reqTool] {
			t.Fatalf("GetToolBusDefinitions missing required remote tool %q", reqTool)
		}
	}

	// Verify stateful dispatch works cleanly for preflight_manage & purity_manage.
	res := app.dispatchBusTool(t.Context(), "preflight_manage", map[string]any{"action": "status"}, "192.168.101.1", 80)
	if !res.OK {
		t.Fatalf("preflight_manage status failed: %+v", res)
	}
	res2 := app.dispatchBusTool(t.Context(), "purity_manage", map[string]any{"action": "status"}, "192.168.101.1", 80)
	if !res2.OK {
		t.Fatalf("purity_manage status failed: %+v", res2)
	}
}

func TestWebPanelThreeTabLayoutAndStickyFooter(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	for _, must := range []string{
		`id="popoverTabNav"`,
		`id="btnTabConnect"`,
		`id="btnTabDevices"`,
		`id="btnTabSettings"`,
		`id="tabDevicesBadge"`,
		`id="paneConnect"`,
		`id="paneDevices"`,
		`id="paneSettings"`,
		`id="btnToggleUcDrawer"`,
		`id="ucCodeDrawer"`,
		`id="popoverStickyFooter"`,
		`id="brandFaviconLink"`,
		`/favicon.svg?v=cairn1`,
		`id="headerOnlineDot"`,
		`max-width: 450px`,
		`height: min(680px, calc(100vh - 36px))`,
		`--primary: #2563eb;`,
		`--bg: #070708;`,
		`--primary: #4d8eff;`,
		`font-variant-numeric: tabular-nums`,
		`flex: 1;`,
		`min-height: 0;`,
		`overflow-y: auto;`,
		`scrollbar-gutter: stable`,
		`data-active-tab`,
		`setActiveTab(`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("3-tab webpanel HTML missing required token %s", must)
		}
	}

	// Verify card placement inside each tab pane and sticky footer outside all panes.
	idxPaneConnect := strings.Index(html, `id="paneConnect"`)
	idxPaneDevices := strings.Index(html, `id="paneDevices"`)
	idxPaneSettings := strings.Index(html, `id="paneSettings"`)
	idxStickyFooter := strings.Index(html, `id="popoverStickyFooter"`)
	if !(idxPaneConnect > 0 && idxPaneConnect < idxPaneDevices && idxPaneDevices < idxPaneSettings && idxPaneSettings < idxStickyFooter) {
		t.Fatalf("unexpected 3-tab section ordering: connect=%d devices=%d settings=%d footer=%d",
			idxPaneConnect, idxPaneDevices, idxPaneSettings, idxStickyFooter)
	}

	idxRemoteLan := strings.Index(html, `id="popoverRemoteLanCard"`)
	idxRouter := strings.Index(html, `id="popoverRouterCard"`)
	idxRoaming := strings.Index(html, `id="popoverRoamingCard"`)
	idxLanDevices := strings.Index(html, `id="popoverLanDevicesCard"`)
	idxCompute := strings.Index(html, `id="popoverComputeEnginesCard"`)
	idxPrefs := strings.Index(html, `id="popoverPrefsCard"`)
	idxCheckUpdate := strings.Index(html, `id="btnCheckUpdate"`)
	idxOpenAdmin := strings.Index(html, `id="btnOpenRouterAdmin"`)

	if !(idxPaneConnect < idxRemoteLan && idxRemoteLan < idxRouter && idxRouter < idxRoaming && idxRoaming < idxPaneDevices) {
		t.Fatalf("Tab 1 (connect) cards misplaced")
	}
	if !(idxPaneDevices < idxLanDevices && idxLanDevices < idxCompute && idxCompute < idxPaneSettings) {
		t.Fatalf("Tab 2 (devices) cards misplaced")
	}
	if !(idxPaneSettings < idxPrefs && idxPrefs < idxCheckUpdate && idxCheckUpdate < idxStickyFooter) {
		t.Fatalf("Tab 3 (settings) cards misplaced")
	}
	if !(idxStickyFooter < idxOpenAdmin) {
		t.Fatalf("#btnOpenRouterAdmin must live inside #popoverStickyFooter")
	}

	// Verify /favicon.svg and /favicon.ico serve the official Cairn logo SVG.
	for _, favPath := range []string{"/favicon.svg", "/favicon.ico"} {
		fResp, err := http.Get(wp.URL() + favPath)
		if err != nil {
			t.Fatalf("GET %s failed: %v", favPath, err)
		}
		fBody, _ := io.ReadAll(fResp.Body)
		fResp.Body.Close()
		if fResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", favPath, fResp.StatusCode)
		}
		if ct := fResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/svg+xml") {
			t.Fatalf("GET %s expected image/svg+xml Content-Type, got %q", favPath, ct)
		}
		fSVG := string(fBody)
		if !strings.Contains(fSVG, "#35E3D6") || !strings.Contains(fSVG, "#3B82FF") || !strings.Contains(fSVG, `viewBox="0 0 512 512"`) {
			t.Fatalf("GET %s did not return official Cairn logo SVG", favPath)
		}
	}
}
