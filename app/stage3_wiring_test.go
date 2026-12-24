package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestStage3WebPanelWiringAndSecurityGuard(t *testing.T) {
	tmpDir := t.TempDir()
	settingsPath := filepath.Join(tmpDir, "helper_settings.json")

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = settingsPath
	app.initStage3Modules(settingsPath)
	defer app.Shutdown()

	if app.intentRouter == nil || app.reactLoop == nil || app.sandboxOffloader == nil || app.sandboxRunner == nil {
		t.Fatalf("expected Stage 3 Track 1 modules initialized")
	}
	if app.extTrustBridge == nil || app.handoffReceiver == nil || app.capabilitySync == nil {
		t.Fatalf("expected Stage 3 Track 2 modules initialized")
	}
	if app.fixDistiller == nil || app.hotkeyMgr == nil || app.toolOnboarding == nil || app.valueStats == nil || app.profileRoam == nil {
		t.Fatalf("expected Stage 3 Track 3 modules initialized")
	}

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. /api/ext/inherit-trust: reject arbitrary malicious webpage Origin with 403
	reqEvilExt := httptest.NewRequest(http.MethodPost, wp.URL()+"/api/ext/inherit-trust", strings.NewReader(`{"source_label":"evil"}`))
	reqEvilExt.RemoteAddr = "127.0.0.1:54321"
	reqEvilExt.Header.Set("Origin", "https://evil.example.com")
	wEvilExt := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(wEvilExt, reqEvilExt)
	if wEvilExt.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin on /api/ext/inherit-trust, got %d (%s)", wEvilExt.Code, wEvilExt.Body.String())
	}

	// 2. /api/ext/inherit-trust: allow exact official extension Origin + loopback
	reqGoodExt := httptest.NewRequest(http.MethodPost, wp.URL()+"/api/ext/inherit-trust", strings.NewReader(`{"source_label":"Official Ext"}`))
	reqGoodExt.RemoteAddr = "127.0.0.1:54321"
	reqGoodExt.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	wGoodExt := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(wGoodExt, reqGoodExt)
	if wGoodExt.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for official extension Origin on /api/ext/inherit-trust, got %d (%s)", wGoodExt.Code, wGoodExt.Body.String())
	}

	// 3. /api/handoff/local: reject evil Origin with 403
	reqEvilHandoff := httptest.NewRequest(http.MethodPost, wp.URL()+"/api/handoff/local", strings.NewReader(`{"primitive":"fs_table","action":"list_dir"}`))
	reqEvilHandoff.RemoteAddr = "127.0.0.1:54321"
	reqEvilHandoff.Header.Set("Origin", "https://attacker.example.org")
	wEvilHandoff := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(wEvilHandoff, reqEvilHandoff)
	if wEvilHandoff.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin on /api/handoff/local, got %d (%s)", wEvilHandoff.Code, wEvilHandoff.Body.String())
	}

	// 4. /api/hotkey/config: persist hotkey settings and verify GET /api/hotkey/status
	app.hotkeyMgr.SetRegisterFuncs(func(mods, vk uint32) error { return nil }, func() {})
	hkBody := `{"enabled":true,"combo":"Ctrl+Alt+K"}`
	reqHK := httptest.NewRequest(http.MethodPost, wp.URL()+"/api/hotkey/config", strings.NewReader(hkBody))
	reqHK.RemoteAddr = "127.0.0.1:54321"
	reqHK.Header.Set("Origin", wp.URL())
	wHK := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(wHK, reqHK)
	if wHK.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/hotkey/config, got %d (%s)", wHK.Code, wHK.Body.String())
	}
	reloaded := ReadHelperSettingsAt(settingsPath)
	if reloaded.HotkeyCombo != "Ctrl+Alt+K" || !boolOrDefault(reloaded.HotkeyEnabled, false) {
		t.Fatalf("expected persisted hotkey Ctrl+Alt+K enabled=true, got %+v", reloaded)
	}

	// 5. /api/value-stats & /api/profile/roam/export & /api/capabilities/samples
	for _, path := range []string{"/api/value-stats", "/api/profile/roam/export", "/api/capabilities/samples", "/api/onboarding/status", "/api/distiller/rules", "/api/intent/quick-recipes"} {
		req := httptest.NewRequest(http.MethodGet, wp.URL()+path, nil)
		req.RemoteAddr = "127.0.0.1:54321"
		w := httptest.NewRecorder()
		wp.server.Handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d (%s)", path, w.Code, w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["ok"] != true {
			t.Fatalf("GET %s expected ok=true JSON, got %s", path, w.Body.String())
		}
	}

	// 6. /api/intent/plan Dry-Run browser route
	planReq := bytes.NewReader([]byte(`{"query":"屏蔽网页弹窗广告","dry_run":true}`))
	reqPlan := httptest.NewRequest(http.MethodPost, wp.URL()+"/api/intent/plan", planReq)
	reqPlan.RemoteAddr = "127.0.0.1:54321"
	reqPlan.Header.Set("Origin", wp.URL())
	wPlan := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(wPlan, reqPlan)
	if wPlan.Code != http.StatusOK {
		t.Fatalf("POST /api/intent/plan expected 200, got %d (%s)", wPlan.Code, wPlan.Body.String())
	}
	var planResp IntentExecuteResult
	if err := json.Unmarshal(wPlan.Body.Bytes(), &planResp); err != nil || !planResp.OK || planResp.Route != IntentRouteBrowser {
		t.Fatalf("unexpected /api/intent/plan response: %+v", planResp)
	}
}

func TestStage3WebPanelHTMLAndScriptSmoke(t *testing.T) {
	htmlTokens := []string{
		`id="intentQuickBar"`,
		`id="intentQueryInput"`,
		`id="btnIntentSubmit"`,
		`id="intentResultCard"`,
		`id="toolOnboardingBanner"`,
		`id="extTrustPendingBanner"`,
		`id="weeklyValueCard"`,
		`id="stage3SettingsCard"`,
		`id="chkHotkeyEnabled"`,
		`id="inputHotkeyCombo"`,
		`id="hotkeyStatusPill"`,
		`id="btnSaveHotkey"`,
		`id="capSyncSummary"`,
		`id="btnCapSyncRefresh"`,
		`id="capSyncList"`,
		`id="btnRoamBackup"`,
		`id="btnRoamRestore"`,
		`id="btnRoamExport"`,
		`id="roamProfileHint"`,
		`v` + AppVersion + ` · CairnOS`,
	}
	for _, tok := range htmlTokens {
		if !strings.Contains(panelBodyHTML, tok) {
			t.Errorf("panelBodyHTML missing Stage 3 token: %s", tok)
		}
	}

	jsTokens := []string{
		`/api/assistant/query`,
		`/api/intent/quick-recipes`,
		`/api/onboarding/status`,
		`/api/onboarding/align`,
		`/api/ext/trust/pending`,
		`/api/ext/trust/decide`,
		`/api/value-stats`,
		`/api/hotkey/status`,
		`/api/hotkey/config`,
		`/api/capabilities/recipes`,
		`/api/capabilities/samples`,
		`/api/profile/roam/backup`,
		`/api/profile/roam/restore`,
		`/api/profile/roam/export`,
	}
	for _, tok := range jsTokens {
		if !strings.Contains(panelScriptHTML, tok) {
			t.Errorf("panelScriptHTML missing Stage 3 API call: %s", tok)
		}
	}
}
