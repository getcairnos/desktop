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
		`id="pairCodeInput"`,
		`id="btnPairImportCairnFile"`,
		`id="chkSettingsRoamingAuto"`,
		`id="roamingAutoStatusPill"`,
		`id="btnJumpSettingsRoamingAuto"`,
		`id="chkAutoStart"`,
		`id="chkMuteNotif"`,
		`id="btnOpenRouterAdmin"`,
		`打开路由器管理后台`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("minimalist tray popover HTML missing required element %s", must)
		}
	}
	if cnt := strings.Count(html, `id="pairCodeInput"`); cnt != 1 {
		t.Fatalf("expected exactly 1 unified connect input #pairCodeInput, got %d", cnt)
	}
	for _, removedLegacy := range []string{
		`id="tab-overview"`,
		`id="tab-routing"`,
		`id="tab-remote"`,
		`id="tab-advanced"`,
		`id="topInviteCode"`,
		`id="rmInviteCode"`,
		`id="raCodeInput"`,
		`id="ucCodeInput"`,
		`id="ucCodeDrawer"`,
		`id="rlPairCodeInput"`,
	} {
		if strings.Contains(html, removedLegacy) {
			t.Fatalf("legacy 4-tab or duplicate element %s must be removed in unified connect UI", removedLegacy)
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
		`id="btnTabOverview"`,
		`id="btnTabRoaming"`,
		`id="btnTabAI"`,
		`id="btnTabDevices"`,
		`id="btnTabSettings"`,
		`id="tabDevicesBadge"`,
		`id="paneOverview"`,
		`id="paneRoaming"`,
		`id="paneAI"`,
		`id="paneDevices"`,
		`id="paneSettings"`,
		`id="btnToggleUcDrawer"`,
		`id="pairCodeInput"`,
		`id="btnPairImportCairnFile"`,
		`id="brandFaviconLink"`,
		`/favicon.png?v=cairn3`,
		`/favicon.ico?v=cairn3`,
		`id="headerOnlineDot"`,
		`width: 436px`,
		`@media (max-width: 540px)`,
		`id="popoverFooter"`,
		`id="localStatusGuide"`,
		`id="lanDevicesExpandToggle"`,
		`id="settingsAdvancedToggle"`,
		`id="popoverAdvancedSettingsCard"`,
		`常规设置`,
		`高级设置与系统服务`,
		`id="btnOpenRiskDrawer"`,
		`id="riskAlertDrawer"`,
		`id="btnCloseRiskDrawer"`,
		`id="riskDrawerTitle"`,
		`openRiskDrawer()`,
		`closeRiskDrawer()`,
		`ev.key === 'Escape'`,
		`--primary: #2563eb;`,
		`--bg: #070708;`,
		`--primary: #4d8eff;`,
		`font-variant-numeric: tabular-nums`,
		`flex: 1;`,
		`min-height: 0;`,
		`overflow-y: auto;`,
		`scrollbar-gutter: auto`,
		`data-active-tab`,
		`setActiveTab(`,
		`curRole === 'member'`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("5-tab webpanel HTML missing required token %s", must)
		}
	}

	if strings.Contains(html, `id="popoverStickyFooter"`) {
		t.Fatalf("giant #popoverStickyFooter CTA must be removed from Overview tab")
	}

	// Verify 5-tab card placement and ordering: Overview -> Roaming -> AI -> Devices -> Settings.
	idxPaneOverview := strings.Index(html, `id="paneOverview"`)
	idxPaneRoaming := strings.Index(html, `id="paneRoaming"`)
	idxPaneAI := strings.Index(html, `id="paneAI"`)
	idxPaneDevices := strings.Index(html, `id="paneDevices"`)
	idxPaneSettings := strings.Index(html, `id="paneSettings"`)
	if !(idxPaneOverview > 0 && idxPaneOverview < idxPaneRoaming && idxPaneRoaming < idxPaneAI && idxPaneAI < idxPaneDevices && idxPaneDevices < idxPaneSettings) {
		t.Fatalf("unexpected 5-tab section ordering: overview=%d roaming=%d ai=%d devices=%d settings=%d",
			idxPaneOverview, idxPaneRoaming, idxPaneAI, idxPaneDevices, idxPaneSettings)
	}

	idxRouter := strings.Index(html, `id="popoverRouterCard"`)
	idxLocalStatus := strings.Index(html, `id="popoverLocalStatusCard"`)
	idxRoaming := strings.Index(html, `id="popoverRoamingCard"`)
	idxRemoteLan := strings.Index(html, `id="popoverRemoteLanCard"`)
	idxAIShareHub := strings.Index(html, `id="popoverAIShareHubCard"`)
	idxCompute := strings.Index(html, `id="popoverComputeEnginesCard"`)
	idxAIGuard := strings.Index(html, `id="aiShareGuardCard"`)
	idxLanDevices := strings.Index(html, `id="popoverLanDevicesCard"`)
	idxPrefs := strings.Index(html, `id="popoverPrefsCard"`)
	idxOpenAdmin := strings.Index(html, `id="btnOpenRouterAdmin"`)
	idxCheckUpdate := strings.Index(html, `id="btnCheckUpdate"`)

	if !(idxPaneOverview < idxRouter && idxRouter < idxLocalStatus && idxLocalStatus < idxPaneRoaming) {
		t.Fatalf("Tab 1 (overview) cards misplaced: overview=%d router=%d localStatus=%d roamingPane=%d",
			idxPaneOverview, idxRouter, idxLocalStatus, idxPaneRoaming)
	}
	if !(idxPaneRoaming < idxRoaming && idxRoaming < idxRemoteLan && idxRemoteLan < idxPaneAI) {
		t.Fatalf("Tab 2 (roaming) cards misplaced: roamingPane=%d roaming=%d remotelan=%d aiPane=%d",
			idxPaneRoaming, idxRoaming, idxRemoteLan, idxPaneAI)
	}
	if !(idxPaneAI < idxAIShareHub && idxAIShareHub < idxCompute && idxCompute < idxAIGuard && idxAIGuard < idxPaneDevices) {
		t.Fatalf("Tab 3 (ai) cards misplaced: aiPane=%d hub=%d compute=%d guard=%d devicesPane=%d",
			idxPaneAI, idxAIShareHub, idxCompute, idxAIGuard, idxPaneDevices)
	}
	if !(idxPaneDevices < idxLanDevices && idxLanDevices < idxPaneSettings) {
		t.Fatalf("Tab 4 (devices) cards misplaced")
	}
	if !(idxPaneSettings < idxPrefs && idxPrefs < idxOpenAdmin && idxOpenAdmin < idxCheckUpdate) {
		t.Fatalf("Tab 5 (settings) cards or secondary #btnOpenRouterAdmin misplaced")
	}

	// Verify /favicon.png serves PNG (图 2 official icon128.png) and /favicon.ico serves multi-res ICO.
	fResp, err := http.Get(wp.URL() + "/favicon.png")
	if err != nil {
		t.Fatalf("GET /favicon.png failed: %v", err)
	}
	fBody, _ := io.ReadAll(fResp.Body)
	fResp.Body.Close()
	if fResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /favicon.png expected 200, got %d", fResp.StatusCode)
	}
	if ct := fResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/png") {
		t.Fatalf("GET /favicon.png expected image/png Content-Type, got %q", ct)
	}
	if cc := fResp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET /favicon.png expected Cache-Control no-cache, got %q", cc)
	}
	if len(fBody) < 8 || string(fBody[:4]) != "\x89PNG" {
		t.Fatalf("GET /favicon.png did not return valid PNG bytes")
	}

	icoResp, err := http.Get(wp.URL() + "/favicon.ico")
	if err != nil {
		t.Fatalf("GET /favicon.ico failed: %v", err)
	}
	icoBody, _ := io.ReadAll(icoResp.Body)
	icoResp.Body.Close()
	if icoResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /favicon.ico expected 200, got %d", icoResp.StatusCode)
	}
	if ct := icoResp.Header.Get("Content-Type"); !strings.Contains(ct, "image/x-icon") {
		t.Fatalf("GET /favicon.ico expected image/x-icon Content-Type, got %q", ct)
	}
	if cc := icoResp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("GET /favicon.ico expected Cache-Control no-cache, got %q", cc)
	}
	if len(icoBody) < 6 || icoBody[0] != 0 || icoBody[1] != 0 || icoBody[2] != 1 || icoBody[3] != 0 || icoBody[4] != 6 {
		t.Fatalf("GET /favicon.ico expected 6-layer ICO (16/32/48/64/128/256), got header %x", icoBody[:min(6, len(icoBody))])
	}
}
