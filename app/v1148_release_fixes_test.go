package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAssistantFeedbackFlywheelZeroPIIAndOptInGate(t *testing.T) {
	// 1. BuildAssistantFeedbackPayload validation & PII stripping
	if _, err := BuildAssistantFeedbackPayload("open_tftp", "", AssistantTierL0, "invalid", "windows"); err == nil {
		t.Fatalf("expected error for invalid outcome")
	}
	// Inject raw PII / email / IP into intent_id and kb_id -> must be stripped to empty string
	p, err := BuildAssistantFeedbackPayload("user@example.com 192.168.1.5", "sk-secret1234567890", AssistantTierL1, "resolved", "windows")
	if err != nil {
		t.Fatalf("BuildAssistantFeedbackPayload failed: %v", err)
	}
	if p.IntentID != "" || p.KBID != "" {
		t.Fatalf("expected unsafe/PII IDs to be stripped, got intent=%q kb=%q", p.IntentID, p.KBID)
	}
	if p.Outcome != "resolved" || p.Tier != AssistantTierL1 || p.OSFamily != "windows" {
		t.Fatalf("unexpected sanitized payload: %+v", p)
	}
	if err := ValidateAnonymousPayload(p); err != nil {
		t.Fatalf("sanitized payload failed ValidateAnonymousPayload: %v", err)
	}

	// Valid structured IDs are preserved
	pValid, err := BuildAssistantFeedbackPayload("open_tftp_recovery", "kb_tftp_red_led", AssistantTierL0, "unresolved", "windows")
	if err != nil {
		t.Fatalf("BuildAssistantFeedbackPayload valid failed: %v", err)
	}
	if pValid.IntentID != "open_tftp_recovery" || pValid.KBID != "kb_tftp_red_led" {
		t.Fatalf("expected valid IDs preserved, got %+v", pValid)
	}
	if err := ValidateAnonymousPayload(pValid); err != nil {
		t.Fatalf("valid payload failed ValidateAnonymousPayload: %v", err)
	}

	// 2. HTTP handler: opt-in OFF -> zero network calls
	var hitCount atomic.Int32
	var receivedBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount.Add(1)
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		receivedBody.Store(m)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tmpSettingsPath := filepath.Join(t.TempDir(), "settings.json")
	cfgOff := ReadHelperSettingsAt(tmpSettingsPath)
	cfgOff.TelemetryOptIn = false
	if err := SaveHelperSettingsAt(tmpSettingsPath, cfgOff); err != nil {
		t.Fatalf("save settings off: %v", err)
	}
	appCtrl := &AppController{settingsPath: tmpSettingsPath}
	wp := &WebPanelServer{
		app:       appCtrl,
		telemetry: NewTelemetryFlywheelClient(srv.URL),
	}
	wp.telemetryOnce.Do(func() {}) // prevent overwriting injected test client

	reqOff := httptest.NewRequest(http.MethodPost, "/api/assistant/feedback", strings.NewReader(`{"intent_id":"open_tftp_recovery","kb_id":"","tier":"L0","outcome":"resolved"}`))
	recOff := httptest.NewRecorder()
	wp.handleAssistantFeedback(recOff, reqOff)
	if recOff.Code != http.StatusOK {
		t.Fatalf("expected 200 when opt-in off, got %d: %s", recOff.Code, recOff.Body.String())
	}
	var respOff map[string]any
	_ = json.Unmarshal(recOff.Body.Bytes(), &respOff)
	if respOff["ok"] != true || respOff["reported"] != false || respOff["opt_in"] != false {
		t.Fatalf("unexpected opt-in OFF response: %+v", respOff)
	}
	time.Sleep(80 * time.Millisecond)
	if hitCount.Load() != 0 {
		t.Fatalf("expected 0 outbound requests when TelemetryOptIn=false, got %d", hitCount.Load())
	}

	// 3. HTTP handler: opt-in ON -> async zero-PII telemetry delivery
	cfgOn := ReadHelperSettingsAt(tmpSettingsPath)
	cfgOn.TelemetryOptIn = true
	if err := SaveHelperSettingsAt(tmpSettingsPath, cfgOn); err != nil {
		t.Fatalf("save settings on: %v", err)
	}
	reqOn := httptest.NewRequest(http.MethodPost, "/api/assistant/feedback", strings.NewReader(`{"intent_id":"open_dns_conflict_fix","kb_id":"kb_dual_nic","tier":"L1","outcome":"unresolved"}`))
	recOn := httptest.NewRecorder()
	wp.handleAssistantFeedback(recOn, reqOn)
	if recOn.Code != http.StatusOK {
		t.Fatalf("expected 200 when opt-in on, got %d: %s", recOn.Code, recOn.Body.String())
	}
	var respOn map[string]any
	_ = json.Unmarshal(recOn.Body.Bytes(), &respOn)
	if respOn["ok"] != true || respOn["reported"] != true || respOn["opt_in"] != true {
		t.Fatalf("unexpected opt-in ON response: %+v", respOn)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hitCount.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if hitCount.Load() != 1 {
		t.Fatalf("expected 1 outbound telemetry request when TelemetryOptIn=true, got %d", hitCount.Load())
	}
	bodyMap, ok := receivedBody.Load().(map[string]any)
	if !ok || bodyMap["event_type"] != "assistant_feedback" || bodyMap["outcome"] != "unresolved" || bodyMap["intent_id"] != "open_dns_conflict_fix" || bodyMap["kb_id"] != "kb_dual_nic" || bodyMap["tier"] != "L1" {
		t.Fatalf("unexpected telemetry payload sent: %+v", bodyMap)
	}
	if _, hasQuery := bodyMap["query"]; hasQuery {
		t.Fatalf("privacy violation: raw query field must never be present in telemetry payload")
	}

	// 4. UI wiring verification
	for _, needle := range []string{
		`id="intentResultFeedback"`,
		`id="btnIntentFeedbackResolved"`,
		`id="btnIntentFeedbackUnresolved"`,
		`已解决 👍`,
		`没解决`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing feedback element %q", needle)
		}
	}
	if !strings.Contains(panelScriptHTML, `/api/assistant/feedback`) || !strings.Contains(panelScriptHTML, `submitAssistantFeedback`) {
		t.Fatalf("panelScriptHTML missing /api/assistant/feedback wiring")
	}
}

func TestTFTPCableUnplugReminderAndNICRefresh(t *testing.T) {
	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", IPv4: "192.168.10.100", Status: "up"}}
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "192.168.10.1" && r.URL.Path == "/" {
				return httpResp(200, `<html><title>Cudy TR3600</title><body>cudy.com luci-static/cudy</body></html>`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}
	eng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
		toolDeps:     td,
		netRestoreFn: func(string) error { return nil },
		backupPathFn: func() string { return filepath.Join(t.TempDir(), "onboard_nic_backup.json") },
		countdownSec: 2,
		tickInterval: 20 * time.Millisecond,
		platformStr:  "windows",
	})
	defer eng.StopServer()
	eng.startFlashCountdown(TFTPTelemetry{PeerIP: "192.168.1.112", Percent: 100})
	st := eng.Status(context.Background())
	if !strings.Contains(st.RedLEDReassurance, "拔下连接主路由的网线") || !strings.Contains(st.RedLEDReassurance, "防 DHCP 冲突") {
		t.Fatalf("RedLEDReassurance missing cable unplug reminder: %q", st.RedLEDReassurance)
	}
	res := eng.RestoreNetwork(context.Background(), "以太网")
	if !res.OK || !res.StockVerified {
		t.Fatalf("expected RestoreNetwork OK & StockVerified, got %+v", res)
	}
	if len(res.EthernetAdapters) != 1 || res.EthernetAdapters[0].IPv4 != "192.168.10.100" {
		t.Fatalf("expected RestoreNetwork to refresh EthernetAdapters, got %+v", res.EthernetAdapters)
	}
	if !strings.Contains(panelBodyHTML, "拔下连接主路由的网线") {
		t.Fatalf("panelBodyHTML missing TFTP cable unplug reminder")
	}
	if !strings.Contains(panelScriptHTML, "await refreshTFTPRecoveryStatus();") {
		t.Fatalf("panelScriptHTML missing post-restore NIC refresh")
	}
}

func TestOptimalAdminURLNeverPointsTo18080OnLANOrUnconfigured(t *testing.T) {
	for _, needle := range []string{
		`function resolveRouterAdminURL()`,
		`var isLanDirect =`,
		`var isRoamingNotConfigured =`,
		`var target = resolveRouterAdminURL();`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing %q", needle)
		}
	}
	// Anti-regression: renderRoaming must not blindly assign st.local_entry_url without LAN/configured guards
	fnIdx := strings.Index(panelScriptHTML, `function renderRoaming(st)`)
	if fnIdx < 0 {
		t.Fatalf("renderRoaming not found")
	}
	fnChunk := panelScriptHTML[fnIdx : fnIdx+900]
	if !strings.Contains(fnChunk, `isLanDirect`) || !strings.Contains(fnChunk, `isRoamingNotConfigured`) {
		t.Fatalf("renderRoaming missing LAN-direct / not_configured guard for optimalAdminUrl")
	}
}

func TestOnboardWizardDoneCopyAndZeroLinesOverviewGuide(t *testing.T) {
	// 1. Wizard done copy highlights CairnOS + Wi-Fi + next action buttons
	for _, needle := range []string{
		`已成功刷入成蹊 CairnOS`,
		`id="btnWizardDoneConnectVPS"`,
		`id="btnWizardDoneEnterMain"`,
		`去接入云主机`,
		`进入主面板`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing wizard done element %q", needle)
		}
	}

	// 2. 0-lines overview cloud host guide card (Single Source of Truth: reuses Step 2)
	for _, needle := range []string{
		`id="overviewZeroLinesCloudCard"`,
		`id="btnOverviewConnectCloudHost"`,
		`尚未接入云主机`,
		`一键接入固定云出口`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing 0-line cloud guide %q", needle)
		}
	}
	for _, needle := range []string{
		`function openCloudHostWizardStep2()`,
		`bwSetActiveStep(2, true);`,
		`function updateOverviewZeroLinesGuide()`,
		`function refreshOverviewZeroLinesGuide(force)`,
		`rep.lines.length === 0`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing 0-line cloud guide JS %q", needle)
		}
	}
}
