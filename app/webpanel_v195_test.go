package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestV195MergedTopbarAndCompactCollapseContract(t *testing.T) {
	html := panelHeadCSS + panelBodyHTML + panelScriptHTML

	// 1. Merged single-row 44px topbar (status dot + 5 equal tabs + theme button)
	for _, must := range []string{
		`class="popover-header popover-topbar" id="popoverTopbar"`,
		`height: 44px;`,
		`id="headerConnPill"`,
		`id="headerOnlineDot"`,
		`id="popoverTabNav"`,
		`id="btnQuickTheme"`,
		`grid-template-columns: repeat(5, minmax(0, 1fr))`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.5 merged topbar missing %q", must)
		}
	}

	// Ensure removed legacy 2-layer header zombie DOM/CSS are gone
	for _, removed := range []string{
		`id="brandLogoImg"`,
		`id="headerConnText"`,
		`class="header-status-pills"`,
		`.brand-row {`,
	} {
		if strings.Contains(html, removed) {
			t.Fatalf("v1.9.5 must not retain removed legacy header element/CSS %q", removed)
		}
	}

	// Role pill and expiry pill moved into Overview calm router card single row
	idxCalm := strings.Index(panelBodyHTML, `id="routerCalmRow"`)
	idxCalmEnd := strings.Index(panelBodyHTML, `id="btnCalmTogglePairBox"`)
	if idxCalm < 0 || idxCalmEnd <= idxCalm {
		t.Fatalf("missing #routerCalmRow in panelBodyHTML")
	}
	calmRow := panelBodyHTML[idxCalm:idxCalmEnd]
	if !strings.Contains(calmRow, `id="headerRolePill"`) || !strings.Contains(calmRow, `id="headerExpiresPill"`) {
		t.Fatalf("#headerRolePill and #headerExpiresPill must be placed inside #routerCalmRow")
	}

	// 2. Roaming tab: LAN computers pin/star + 5-item cap + expand toggle + hide empty services
	for _, must := range []string{
		`id="lanToolsDevicesExpandToggle"`,
		`id="lanToolsDevicesExpandText"`,
		`id="lanToolsServicesSection"`,
		`id="lanToolsSynergySection"`,
		`data-lan-pin-key`,
		`togglePinLanDevice`,
		`/api/settings/pinned-lan-devices`,
		`cairn_pinned_lan_devices`,
		`展开其余 `,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.5 Roaming LAN tools pin/collapse missing %q", must)
		}
	}

	// 3. AI tab: hide uninstalled engines in both cards + clean ready pill + collapsible custom API form
	for _, must := range []string{
		`e && (e.installed || e.ready || e.cooling_down)`,
		`暂未检测到已安装的本机 AI 引擎`,
		` 个就绪`,
		`pillParts.join(' · ')`,
		`id="routerCardRolePill"`,
		`id="routerCardExpiresPill"`,
		`function isValidIPv4(s)`,
		`id="btnToggleCustomApiForm"`,
		`添加自定义本地 API ▸`,
		`class="ai-hub-custom-form hidden" id="aiHubCustomForm"`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.5 AI tab compact contract missing %q", must)
		}
	}
	if strings.Contains(panelScriptHTML, `readyCnt + '/' + cliEngines.length + ' 就绪'`) {
		t.Fatalf("v1.9.5 must not retain confusing X/Y ready pill format")
	}

	// 4. Devices & Settings tabs: collapsible cards default collapsed, zero feature removal (Single Source of Truth)
	for _, must := range []string{
		`class="section-card collapsible-card is-collapsed" id="popoverIsolationCard"`,
		`class="section-card collapsible-card is-collapsed" id="popoverPluginSynergyCard"`,
		`class="section-card collapsible-card is-collapsed" id="trustedAdaptersCard"`,
		`class="section-card collapsible-card is-collapsed" id="desktopSafetyGuardCard"`,
		`class="section-card collapsible-card is-collapsed" id="stage3SettingsCard"`,
		`data-collapse-card="popoverIsolationCard"`,
		`data-collapse-card="popoverPluginSynergyCard"`,
		`data-collapse-card="trustedAdaptersCard"`,
		`data-collapse-card="desktopSafetyGuardCard"`,
		`data-collapse-card="stage3SettingsCard"`,
		`id="btnSettingsRestoreBackup"`,
		`id="btnAddDesktopWs"`,
		`id="btnSaveHotkey"`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.5 Devices/Settings collapsible card contract missing %q", must)
		}
	}
}

func TestV195PinnedLanDevicesNormalizationAndPersistence(t *testing.T) {
	// 1. Normalization: MAC uppercase/dash -> lowercase colon, valid IP kept, invalid dropped, deduplicated
	got := NormalizePinnedLanDevices([]string{
		" AA-BB-CC-DD-EE-FF ",
		"aa:bb:cc:dd:ee:ff",
		"192.168.101.55",
		"not-an-ip-or-mac",
		"192.168.101.55",
		"10.0.0.8",
		"",
	})
	want := []string{"aa:bb:cc:dd:ee:ff", "192.168.101.55", "10.0.0.8"}
	if len(got) != len(want) {
		t.Fatalf("NormalizePinnedLanDevices len=%d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("NormalizePinnedLanDevices[%d]=%q, want %q", i, got[i], want[i])
		}
	}

	// 2. Round-trip persistence in helper_settings.json + API origin guard
	tmp := t.TempDir()
	settingsFile := filepath.Join(tmp, "helper_settings.json")
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = settingsFile
	app.cachePath = filepath.Join(tmp, "pairing.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	postPin := func(origin string, body map[string]any) (*http.Response, map[string]any) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/settings/pinned-lan-devices", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /api/settings/pinned-lan-devices failed: %v", err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	// Cross-origin rejected with 403
	rCross, _ := postPin("https://evil.example.com", map[string]any{"action": "pin", "key": "AA:BB:CC:DD:EE:01"})
	if rCross.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST expected 403, got %d", rCross.StatusCode)
	}

	// Invalid key rejected with 400
	rBad, _ := postPin(wp.URL(), map[string]any{"action": "pin", "key": "invalid_key"})
	if rBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid key expected 400, got %d", rBad.StatusCode)
	}

	// Toggle pin MAC -> persisted at front
	r1, out1 := postPin(wp.URL(), map[string]any{"action": "toggle", "key": "AA-BB-CC-DD-EE-07"})
	if r1.StatusCode != http.StatusOK || out1["ok"] != true {
		t.Fatalf("toggle pin expected 200 ok, got %d %+v", r1.StatusCode, out1)
	}
	r2, _ := postPin(wp.URL(), map[string]any{"action": "pin", "key": "192.168.101.88"})
	if r2.StatusCode != http.StatusOK {
		t.Fatalf("pin IP expected 200, got %d", r2.StatusCode)
	}

	// Reload from disk to verify helper_settings.json persistence
	reloaded := ReadHelperSettingsAt(settingsFile)
	if len(reloaded.PinnedLanDevices) != 2 || reloaded.PinnedLanDevices[0] != "192.168.101.88" || reloaded.PinnedLanDevices[1] != "aa:bb:cc:dd:ee:07" {
		t.Fatalf("reloaded PinnedLanDevices = %v, want [192.168.101.88 aa:bb:cc:dd:ee:07]", reloaded.PinnedLanDevices)
	}

	// StatusSnapshot exposes pinned_lan_devices
	snap := app.StatusSnapshot()
	if len(snap.PinnedLanDevices) != 2 || snap.PinnedLanDevices[0] != "192.168.101.88" {
		t.Fatalf("StatusSnapshot.PinnedLanDevices = %v, want 2 items", snap.PinnedLanDevices)
	}

	// Toggle again removes the MAC
	r3, _ := postPin(wp.URL(), map[string]any{"action": "toggle", "key": "aa:bb:cc:dd:ee:07"})
	if r3.StatusCode != http.StatusOK {
		t.Fatalf("toggle unpin expected 200, got %d", r3.StatusCode)
	}
	reloaded2 := ReadHelperSettingsAt(settingsFile)
	if len(reloaded2.PinnedLanDevices) != 1 || reloaded2.PinnedLanDevices[0] != "192.168.101.88" {
		t.Fatalf("after unpin reloaded PinnedLanDevices = %v, want [192.168.101.88]", reloaded2.PinnedLanDevices)
	}
}
