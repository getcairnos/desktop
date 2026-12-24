package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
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

func TestBugAPostFlashDoubleJumpAndDoneHoldGuards(t *testing.T) {
	for _, needle := range []string{
		`onboardDoneHold: false`,
		`if (state.onboardDoneHold) return true;`,
		`if (isOnboardWizardActive() || state.onboardDoneHold || Boolean(bwState.flashPollTimer))`,
		`setTimeout(function () { refreshAll(false); }, 600);`,
		`openOnboardQuickStartPanel({ dismissBeginnerWizard: true });`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing Bug A guard %q", needle)
		}
	}
	// Dead refreshStatus call in renderOnboardWizard must be gone
	if strings.Contains(panelScriptHTML, `typeof refreshStatus === 'function'`) {
		t.Fatalf("dead refreshStatus reference must be replaced with refreshAll")
	}
	// btnWizardDoneConnectVPS, btnWizardDoneEnterMain, btnOnboardQuickStartCollapse must clear onboardDoneHold
	for _, anchor := range []string{`btnWizardDoneConnectVPS`, `btnWizardDoneEnterMain`, `btnOnboardQuickStartCollapse`} {
		idx := strings.Index(panelScriptHTML, `$('`+anchor+`').addEventListener('click'`)
		if idx < 0 {
			t.Fatalf("click listener for %s not found", anchor)
		}
		chunk := panelScriptHTML[idx : idx+450]
		if !strings.Contains(chunk, `state.onboardDoneHold = false;`) {
			t.Fatalf("click listener for %s must clear state.onboardDoneHold = false", anchor)
		}
	}
}

func TestBugBDualNICLANMigrationReleaseRenewAndLocalAddrBinding(t *testing.T) {
	t.Run("refreshEthernetDHCPWithRunner runs /release then /renew strictly on targeted adapters", func(t *testing.T) {
		var calls [][]string
		refreshed := refreshEthernetDHCPWithRunner(
			context.Background(),
			[]string{"以太网-直连", "以太网-直连", " ", "bad\nname", "*", "eth?", "/all", "-v"},
			func(_ context.Context, name string, args ...string) (string, error) {
				row := append([]string{name}, args...)
				calls = append(calls, row)
				// Simulate /release returning benign error (e.g. already released) while /renew succeeds
				if len(args) >= 1 && args[0] == "/release" {
					return "", errors.New("already released")
				}
				return "ok", nil
			},
		)
		wantCalls := [][]string{
			{"ipconfig", "/release", "以太网-直连"},
			{"ipconfig", "/renew", "以太网-直连"},
		}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("expected /release then /renew sequence %v, got %v", wantCalls, calls)
		}
		if !reflect.DeepEqual(refreshed, []string{"以太网-直连"}) {
			t.Fatalf("expected refreshed=[以太网-直连], got %v", refreshed)
		}
	})

	t.Run("newDirectLANDialer binds LocalAddr only when IPv4 is provided", func(t *testing.T) {
		dUnbound := newDirectLANDialer(3*time.Second, nil)
		if dUnbound.LocalAddr != nil {
			t.Fatalf("expected nil LocalAddr when localIP is nil, got %v", dUnbound.LocalAddr)
		}
		dBound := newDirectLANDialer(3*time.Second, net.ParseIP("192.168.123.88"))
		tcpAddr, ok := dBound.LocalAddr.(*net.TCPAddr)
		if !ok || tcpAddr == nil || tcpAddr.IP.String() != "192.168.123.88" {
			t.Fatalf("expected LocalAddr=192.168.123.88, got %#v", dBound.LocalAddr)
		}
	})

	t.Run("dual-NIC migration captures Ethernet before safe-apply, retries DHCP, and binds 192.168.123.x LocalAddr", func(t *testing.T) {
		var renewCount int
		var renewCalls [][]string
		var boundIPs []string
		var finishLocalIP string
		var safeApplyDone atomic.Bool

		td := &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				// Before safe-apply: Ethernet is on 192.168.1.50, Wi-Fi is on 192.168.101.20
				if !safeApplyDone.Load() {
					return []OnboardNICInfo{
						{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1"},
						{Name: "以太网 2", Type: "ethernet", Status: "up", IPv4: "192.168.1.50", Gateway: "192.168.1.1"},
					}
				}
				// After 1st renew: Ethernet momentarily has no IP (reloading)
				if renewCount < 2 {
					return []OnboardNICInfo{
						{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1"},
						{Name: "以太网 2", Type: "ethernet", Status: "up", IPv4: "", Gateway: ""},
					}
				}
				// After 2nd renew: Ethernet acquired 192.168.123.88
				return []OnboardNICInfo{
					{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1"},
					{Name: "以太网 2", Type: "ethernet", Status: "up", IPv4: "192.168.123.88", Gateway: "192.168.123.1"},
				}
			},
			refreshDHCP: func(_ context.Context, names []string) []string {
				renewCount++
				cp := append([]string(nil), names...)
				renewCalls = append(renewCalls, cp)
				return names
			},
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "192.168.1.1" && r.URL.Path == "/api/network/safe-apply" {
					safeApplyDone.Store(true)
					return httpResp(200, `{"ok":true,"id":"chg-dual","confirm_token":"tok-dual"}`, nil), nil
				}
				return httpResp(404, "not found", nil), nil
			}),
		}
		td.confirmClientFactory = func(timeout time.Duration, localIP net.IP) *http.Client {
			ipStr := ""
			if localIP != nil {
				ipStr = localIP.String()
			}
			boundIPs = append(boundIPs, ipStr)
			return &http.Client{
				Timeout: timeout,
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/safe-confirm":
						if ipStr != "192.168.123.88" {
							return nil, errors.New("dial tcp 192.168.123.1:80: i/o timeout (leaked out Wi-Fi)")
						}
						return httpResp(200, `{"ok":true}`, nil), nil
					case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/lan-transition/finish":
						finishLocalIP = ipStr
						return httpResp(200, `{"ok":true}`, nil), nil
					}
					return httpResp(404, "not found", nil), nil
				}),
			}
		}

		newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
			context.Background(),
			td,
			"192.168.1.1",
			80,
			[]*http.Cookie{{Name: "cairn_sid", Value: "sid-dual"}},
			"mcp-tok",
			"Cairn-Ab34-Xy89",
			5*time.Millisecond,
			5*time.Millisecond,
			6,
		)
		if !switched || newIP != "192.168.123.1" {
			t.Fatalf("expected dual-NIC switch to succeed, got ip=%q switched=%v note=%q", newIP, switched, note)
		}
		if renewCount != 2 {
			t.Fatalf("expected 2 DHCP release+renew calls (initial + 1 retry), got %d (%v)", renewCount, renewCalls)
		}
		for i, rc := range renewCalls {
			if !reflect.DeepEqual(rc, []string{"以太网 2"}) {
				t.Fatalf("renew call #%d touched wrong adapters: %v (must NEVER touch Wi-Fi)", i+1, rc)
			}
		}
		if finishLocalIP != "192.168.123.88" {
			t.Fatalf("expected lan-transition/finish to reuse LocalAddr=192.168.123.88, got %q (all boundIPs=%v)", finishLocalIP, boundIPs)
		}
	})

	t.Run("fallback to 192.168.1.1 surfaces visible non-collapsed note in doneMsg", func(t *testing.T) {
		eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
			setupRouterPassword: func(_ context.Context, _ string, _ int, _ string) ([]*http.Cookie, error) {
				return []*http.Cookie{{Name: "cairn_sid", Value: "s1"}}, nil
			},
			tryAutoPair: func(_ context.Context, ip string, port int, _ string) (PairingCache, bool, error) {
				return PairingCache{RouterIP: ip, RouterPort: port, McpToken: "tok-1"}, false, nil
			},
			switchDefaultLANSubnet: func(_ context.Context, oldIP string, _ int, _ []*http.Cookie, _ string, _ string) (string, bool, string) {
				return oldIP, false, "新网段 192.168.123.1 探测超时，已安全保留 192.168.1.1"
			},
			passcodeStorePathFn: func() string { return filepath.Join(t.TempDir(), "router_passcode.dat") },
		})
		st, code, err := eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
			GatewayIP:        "192.168.1.1",
			Password:         "Cairn-Test-1234",
			ConfirmPassword:  "Cairn-Test-1234",
			AcceptCompliance: true,
		})
		if err != nil || code != http.StatusOK || st.State != wizardStateDone {
			t.Fatalf("unexpected SetupRouterAndPair result: code=%d err=%v st=%+v", code, err, st)
		}
		if !strings.Contains(st.Message, "192.168.1.1") || !strings.Contains(st.Message, "网段自动切换回退") {
			t.Fatalf("fallback must be visibly surfaced in doneMsg, got: %q", st.Message)
		}
	})
}

func TestComplianceNoticeModalUncheckedAndPureWhite(t *testing.T) {
	// Checkbox before one-click flash must be UNCHECKED by default
	if strings.Contains(panelBodyHTML, `id="chkWizardPreEula" checked`) {
		t.Fatalf("chkWizardPreEula must be unchecked by default")
	}
	for _, needle := range []string{
		`<input type="checkbox" id="chkWizardPreEula">`,
		`id="btnOpenComplianceNotice"`,
		`《成蹊 CairnOS 使用须知与合规协议》`,
		`id="complianceNoticeModal"`,
		`id="btnCloseComplianceModal"`,
		`id="btnComplianceModalCancel"`,
		`id="btnComplianceModalAgree"`,
		`1. 合法合规使用：`,
		`2. 本地配置与隐私边界：`,
		`3. 固件刷写责任与第四条说明：`,
		`第四条 · 匿名体验改进计划`,
		`第五条 · 硬件固件刷写须知`,
		`我已阅读并同意`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing compliance modal element %q", needle)
		}
	}
	for _, needle := range []string{
		`function openComplianceNoticeModal()`,
		`function closeComplianceNoticeModal()`,
		`btnOpenComplianceNotice`,
		`btnComplianceModalAgree`,
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing compliance modal wiring %q", needle)
		}
	}
}

func TestTFTPTriggersAndStockProbeAutoResetWizardToIdle(t *testing.T) {
	// 1. Direct ResetToIdle behavior: resets done -> idle, preserves running
	t.Run("ResetToIdle resets done and preserves running", func(t *testing.T) {
		eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{})
		eng.mu.Lock()
		eng.status.State = wizardStateDone
		eng.status.Step = 6
		eng.status.ProgressPct = 100
		eng.status.RouterURL = "http://192.168.123.1"
		eng.status.Logs = []string{"old log"}
		eng.mu.Unlock()

		st := eng.ResetToIdle()
		if st.State != wizardStateIdle || st.Step != 0 || st.ProgressPct != 0 || st.RouterURL != "" || len(st.Logs) != 0 {
			t.Fatalf("expected clean idle status after ResetToIdle from done, got %+v", st)
		}

		eng.mu.Lock()
		eng.status.State = wizardStateRunning
		eng.status.Step = 3
		eng.status.ProgressPct = 45
		eng.mu.Unlock()

		stRunning := eng.ResetToIdle()
		if stRunning.State != wizardStateRunning || stRunning.Step != 3 {
			t.Fatalf("ResetToIdle must preserve active running wizard, got %+v", stRunning)
		}
	})

	// 2. HTTP handlers (start / net-restore / one-click) reset done wizard back to idle
	makeDoneWP := func() *WebPanelServer {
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
		tftpEng := newTFTPRecoveryEngineWithDeps(tftpRecoveryDeps{
			toolDeps:           td,
			netPrepFn:          func(string) error { return nil },
			netRestoreFn:       func(string) error { return nil },
			backupPathFn:       func() string { return filepath.Join(t.TempDir(), "nic_backup.json") },
			listenAddr:         "127.0.0.1:0",
			countdownSec:       3,
			tickInterval:       15 * time.Millisecond,
			postTransferSettle: 10 * time.Millisecond,
			probeInterval:      15 * time.Millisecond,
			platformStr:        "windows",
		})
		wizEng := newOnboardWizardEngineWithDeps(onboardWizardDeps{})
		wizEng.mu.Lock()
		wizEng.status.State = wizardStateDone
		wizEng.status.Step = 6
		wizEng.status.ProgressPct = 100
		wizEng.mu.Unlock()
		return &WebPanelServer{
			wizard:       wizEng,
			tftpRecovery: tftpEng,
		}
	}

	makeSameOriginPost := func(path, body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Host = "127.0.0.1:18618"
		req.Header.Set("Origin", "http://127.0.0.1:18618")
		req.Header.Set("Content-Type", "application/json")
		return req
	}

	t.Run("handleOnboardTFTPStart resets done wizard to idle", func(t *testing.T) {
		wp := makeDoneWP()
		defer wp.tftpRecoveryEngine().StopServer()
		rec := httptest.NewRecorder()
		wp.handleOnboardTFTPStart(rec, makeSameOriginPost("/api/onboard/tftp/start", `{}`))
		if got := wp.wizardEngine().Status().State; got != wizardStateIdle {
			t.Fatalf("expected wizard state idle after handleOnboardTFTPStart, got %q", got)
		}
	})

	t.Run("handleOnboardTFTPNetRestore resets done wizard to idle", func(t *testing.T) {
		wp := makeDoneWP()
		defer wp.tftpRecoveryEngine().StopServer()
		rec := httptest.NewRecorder()
		wp.handleOnboardTFTPNetRestore(rec, makeSameOriginPost("/api/onboard/tftp/net-restore", `{"adapter_name":"以太网"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 from net-restore, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := wp.wizardEngine().Status().State; got != wizardStateIdle {
			t.Fatalf("expected wizard state idle after handleOnboardTFTPNetRestore, got %q", got)
		}
	})

	t.Run("handleOnboardTFTPOneClick resets done wizard to idle", func(t *testing.T) {
		wp := makeDoneWP()
		defer wp.tftpRecoveryEngine().StopServer()
		// Pre-load firmware so OneClickStart stays local without external network fetch
		wp.tftpRecovery.mu.Lock()
		wp.tftpRecovery.firmwareBytes = []byte("fake-stock-bin")
		wp.tftpRecovery.status.FirmwareReady = true
		wp.tftpRecovery.mu.Unlock()
		rec := httptest.NewRecorder()
		wp.handleOnboardTFTPOneClick(rec, makeSameOriginPost("/api/onboard/tftp/one-click", `{"adapter_name":"以太网"}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 from one-click, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := wp.wizardEngine().Status().State; got != wizardStateIdle {
			t.Fatalf("expected wizard state idle after handleOnboardTFTPOneClick, got %q", got)
		}
	})

	t.Run("auto-probe stock restored callback resets done wizard to idle", func(t *testing.T) {
		wp := makeDoneWP()
		tftpEng := wp.tftpRecoveryEngine() // wires SetOnStockRestored -> wp.resetWizardIfNotRunning
		defer tftpEng.StopServer()

		tftpEng.startFlashCountdown(TFTPTelemetry{PeerIP: "192.168.1.112", Percent: 100})
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if tftpEng.Status(context.Background()).Phase == "restored" && wp.wizardEngine().Status().State == wizardStateIdle {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected auto-probe restored callback to reset wizard to idle, got tftp=%+v wizard=%+v",
			tftpEng.Status(context.Background()).Phase, wp.wizardEngine().Status().State)
	})
}

func TestWizardDoneRestartableWithComplianceGateAndNoDuplicateTFTPHint(t *testing.T) {
	// 1. renderOnboardWizard must allow restarting from done state (never hardcode btnPrimary.disabled = true)
	fnIdx := strings.Index(panelScriptHTML, `function renderOnboardWizard(data)`)
	if fnIdx < 0 {
		t.Fatalf("renderOnboardWizard not found in panelScriptHTML")
	}
	fnEnd := strings.Index(panelScriptHTML[fnIdx:], `async function refreshOnboardWizardStatus()`)
	if fnEnd < 0 {
		t.Fatalf("end of renderOnboardWizard not found")
	}
	renderWizardChunk := panelScriptHTML[fnIdx : fnIdx+fnEnd]
	if strings.Contains(renderWizardChunk, `btnPrimary.disabled = true;`) {
		t.Fatalf("renderOnboardWizard must NOT hardcode btnPrimary.disabled = true in done state")
	}
	if !strings.Contains(renderWizardChunk, `btnPrimary.textContent = '重新开始装机';`) {
		t.Fatalf("renderOnboardWizard done state must offer '重新开始装机' button")
	}
	if !strings.Contains(renderWizardChunk, `hideBottomPrimary || st === 'running' || st === 'done'`) {
		t.Fatalf("wizardPreEulaBox must hide in done state so done card stays clean")
	}
	// Clicking '重新开始装机' in done state must reset compliance checkbox & cancel back to idle (never bypass gate)
	if !strings.Contains(panelScriptHTML, `else if (wizardSnap && wizardSnap.state === 'done')`) ||
		!strings.Contains(panelScriptHTML, `if (preChkReset) preChkReset.checked = false;`) {
		t.Fatalf("restarting from done state must reset pre-flash compliance checkbox and return to idle")
	}
	// Compliance gate on btnWizardPrimary click remains enforced
	if !strings.Contains(panelScriptHTML, `if (preChk && !preChk.checked)`) {
		t.Fatalf("btnWizardPrimary click must keep pre-flash compliance checkbox gate")
	}
	// Exiting done card via btnWizardDoneEnterMain resets done state via cancelOnboardWizard
	enterIdx := strings.Index(panelScriptHTML, `$('btnWizardDoneEnterMain').addEventListener('click'`)
	if enterIdx < 0 {
		t.Fatalf("btnWizardDoneEnterMain listener not found")
	}
	enterEnd := strings.Index(panelScriptHTML[enterIdx:], `function reopenBeginnerWizard(`)
	if enterEnd < 0 {
		t.Fatalf("end of btnWizardDoneEnterMain listener not found")
	}
	enterChunk := panelScriptHTML[enterIdx : enterIdx+enterEnd]
	if !strings.Contains(enterChunk, `if (wizardSnap && wizardSnap.state === 'done')`) || !strings.Contains(enterChunk, `cancelOnboardWizard();`) {
		t.Fatalf("btnWizardDoneEnterMain must reset done wizard state via cancelOnboardWizard()")
	}
	// updateOnboardQuickStartVisibility must not skip status sync forever once wizardSnap is non-null
	visIdx := strings.Index(panelScriptHTML, `function updateOnboardQuickStartVisibility()`)
	if visIdx < 0 {
		t.Fatalf("updateOnboardQuickStartVisibility not found")
	}
	visEnd := strings.Index(panelScriptHTML[visIdx:], `function openOnboardQuickStartPanel(`)
	if visEnd < 0 {
		t.Fatalf("end of updateOnboardQuickStartVisibility not found")
	}
	visChunk := panelScriptHTML[visIdx : visIdx+visEnd]
	if !strings.Contains(visChunk, `wizardLastSyncAt`) {
		t.Fatalf("updateOnboardQuickStartVisibility must support throttled wizard status sync")
	}

	// 2. renderTFTPRecovery must deduplicate stock_verify_detail between #tftpCountdownBanner and #tftpRecoveryHint
	tftpIdx := strings.Index(panelScriptHTML, `function renderTFTPRecovery(data)`)
	if tftpIdx < 0 {
		t.Fatalf("renderTFTPRecovery not found")
	}
	tftpEnd := strings.Index(panelScriptHTML[tftpIdx:], `async function refreshTFTPRecoveryStatus()`)
	if tftpEnd < 0 {
		t.Fatalf("end of renderTFTPRecovery not found")
	}
	tftpChunk := panelScriptHTML[tftpIdx : tftpIdx+tftpEnd]
	for _, needle := range []string{
		`var bannerShowsStockDetail = false;`,
		`bannerShowsStockDetail = true;`,
		`var dupStockDetail = bannerShowsStockDetail;`,
		`else if (dupStockDetail) {`,
		`setHint(hintEl, '', '');`,
		`if (phase === 'restored' && data.stock_verified)`,
		`refreshOnboardWizardStatus();`,
	} {
		if !strings.Contains(tftpChunk, needle) {
			t.Fatalf("renderTFTPRecovery missing expected dedup / wizard-sync logic %q", needle)
		}
	}
	if strings.Contains(tftpChunk, `data.message === data.stock_verify_detail`) {
		t.Fatalf("renderTFTPRecovery must only suppress hint when bannerShowsStockDetail is true (must not hide hint when stock_verified=false)")
	}
}

func TestSafeApplyExpectedDisconnectContinuesMigrationAndRejectsRealErrors(t *testing.T) {
	t.Run("safe-apply HTTP client uses short 8s timeout to stay within safe-confirm window", func(t *testing.T) {
		c := newSafeApplyHTTPClient(nil)
		if c.Timeout != 8*time.Second {
			t.Fatalf("expected safe-apply client timeout=8s, got %v", c.Timeout)
		}
	})

	t.Run("real TCP Hijack disconnect on safe-apply continues to DHCP renew and session safe-confirm", func(t *testing.T) {
		var applyReceived atomic.Bool
		hijackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/network/safe-apply" {
				applyReceived.Store(true)
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						// Immediately drop TCP connection before sending response headers
						// to reproduce br-lan reload (EOF / connection reset / wsarecv aborted).
						_ = conn.Close()
						return
					}
				}
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer hijackSrv.Close()

		var renewCount atomic.Int32
		var confirmOrigin, confirmCookie, confirmBody string
		var finishCalled atomic.Bool

		// Route 192.168.1.1:80 over real TCP to hijackSrv so httptrace + net/http run end-to-end.
		hijackAddr := hijackSrv.Listener.Addr().String()
		realDialer := &net.Dialer{Timeout: 2 * time.Second}
		td := &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				if renewCount.Load() == 0 {
					return []OnboardNICInfo{
						{Name: "以太网-直连", Type: "ethernet", Status: "up", IPv4: "192.168.1.123", Gateway: "192.168.1.1"},
						{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1"},
					}
				}
				return []OnboardNICInfo{
					{Name: "以太网-直连", Type: "ethernet", Status: "up", IPv4: "192.168.123.50", Gateway: "192.168.123.1"},
					{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1"},
				}
			},
			refreshDHCP: func(_ context.Context, names []string) []string {
				renewCount.Add(1)
				return names
			},
			lanTransport: &http.Transport{
				Proxy: nil,
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return realDialer.DialContext(ctx, network, hijackAddr)
				},
			},
			confirmClientFactory: func(timeout time.Duration, localIP net.IP) *http.Client {
				return &http.Client{
					Timeout: timeout,
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						switch {
						case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/safe-confirm":
							confirmOrigin = r.Header.Get("Origin")
							if c, err := r.Cookie("cairn_sid"); err == nil {
								confirmCookie = c.Value
							}
							b, _ := io.ReadAll(r.Body)
							confirmBody = strings.TrimSpace(string(b))
							return httpResp(200, `{"ok":true}`, nil), nil
						case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/lan-transition/finish":
							finishCalled.Store(true)
							return httpResp(200, `{"ok":true}`, nil), nil
						}
						return httpResp(404, "not found", nil), nil
					}),
				}
			},
		}

		newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
			context.Background(),
			td,
			"192.168.1.1",
			80,
			[]*http.Cookie{{Name: "cairn_sid", Value: "sid-hijack"}},
			"mcp-tok",
			"Cairn-Ab34-Xy89",
			5*time.Millisecond,
			5*time.Millisecond,
			5,
		)
		if !applyReceived.Load() {
			t.Fatalf("expected hijack server to receive POST /api/network/safe-apply")
		}
		if !switched || newIP != "192.168.123.1" {
			t.Fatalf("expected migration to succeed after expected safe-apply disconnect, got ip=%q switched=%v note=%q", newIP, switched, note)
		}
		if renewCount.Load() < 1 {
			t.Fatalf("expected Ethernet DHCP renew to run after safe-apply disconnect")
		}
		if confirmOrigin != "http://192.168.123.1" {
			t.Fatalf("expected same-origin Origin=http://192.168.123.1 for session safe-confirm, got %q", confirmOrigin)
		}
		if confirmCookie != "sid-hijack" {
			t.Fatalf("expected cairn_sid cookie forwarded to safe-confirm after disconnect, got %q", confirmCookie)
		}
		if confirmBody != "{}" {
			t.Fatalf("expected empty JSON object '{}' body for session safe-confirm after disconnect, got %q", confirmBody)
		}
		if !finishCalled.Load() {
			t.Fatalf("expected lan-transition/finish to be called after safe-confirm succeeded")
		}
	})

	t.Run("Windows wsarecv connection aborted continues migration", func(t *testing.T) {
		var confirmCalled atomic.Bool
		wsarecvErr := &net.OpError{
			Op:  "read",
			Net: "tcp",
			Err: errors.New("wsarecv: An established connection was aborted by the software in your host machine."),
		}
		td := &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{
					{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.123.66", Gateway: "192.168.123.1"},
				}
			},
			refreshDHCP: func(_ context.Context, names []string) []string { return names },
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "192.168.1.1" && r.URL.Path == "/api/network/safe-apply" {
					return nil, wsarecvErr
				}
				return httpResp(404, "not found", nil), nil
			}),
			confirmClientFactory: func(timeout time.Duration, _ net.IP) *http.Client {
				return &http.Client{
					Timeout: timeout,
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						if r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/safe-confirm" {
							confirmCalled.Store(true)
							return httpResp(200, `{"ok":true}`, nil), nil
						}
						if r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/lan-transition/finish" {
							return httpResp(200, `{"ok":true}`, nil), nil
						}
						return httpResp(404, "not found", nil), nil
					}),
				}
			},
		}

		newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
			context.Background(),
			td,
			"192.168.1.1",
			80,
			[]*http.Cookie{{Name: "cairn_sid", Value: "sid-win"}},
			"mcp-tok",
			"Cairn-Ab34-Xy89",
			5*time.Millisecond,
			5*time.Millisecond,
			4,
		)
		if !switched || newIP != "192.168.123.1" || !confirmCalled.Load() {
			t.Fatalf("expected wsarecv read abort to continue to safe-confirm and succeed, got ip=%q switched=%v confirm=%v note=%q", newIP, switched, confirmCalled.Load(), note)
		}
	})

	t.Run("HTTP 403, HTTP 500, and connection refused still fail fast and NEVER continue", func(t *testing.T) {
		// Allocate a local closed port for a real TCP connection refused test.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen failed: %v", err)
		}
		closedAddr := ln.Addr().String()
		_ = ln.Close()

		cases := []struct {
			name      string
			transport http.RoundTripper
			wantSub   string
		}{
			{
				name: "HTTP 403",
				transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return httpResp(403, `{"ok":false,"error":"forbidden"}`, nil), nil
				}),
				wantSub: "HTTP 403",
			},
			{
				name: "HTTP 500",
				transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return httpResp(500, `{"ok":false,"error":"uci apply failed"}`, nil), nil
				}),
				wantSub: "HTTP 500",
			},
			{
				name: "real TCP connection refused",
				transport: &http.Transport{
					Proxy: nil,
					DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
						return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, network, closedAddr)
					},
				},
				wantSub: "请求切换 192.168.123.1 失败",
			},
			{
				name: "dial timeout (never connected)",
				transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: context.DeadlineExceeded}
				}),
				wantSub: "请求切换 192.168.123.1 失败",
			},
			{
				name: "no route to host",
				transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return nil, errors.New("dial tcp 192.168.1.1:80: connect: no route to host")
				}),
				wantSub: "请求切换 192.168.123.1 失败",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var renewCalled, confirmCalled atomic.Bool
				td := &onboardToolDeps{
					collectNICs: func(_ context.Context) []OnboardNICInfo {
						return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.1.50", Gateway: "192.168.1.1"}}
					},
					refreshDHCP: func(_ context.Context, names []string) []string {
						renewCalled.Store(true)
						return names
					},
					lanTransport: tc.transport,
					confirmClientFactory: func(timeout time.Duration, _ net.IP) *http.Client {
						return &http.Client{
							Timeout: timeout,
							Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
								confirmCalled.Store(true)
								return httpResp(200, `{"ok":true}`, nil), nil
							}),
						}
					},
				}

				newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
					context.Background(),
					td,
					"192.168.1.1",
					80,
					[]*http.Cookie{{Name: "cairn_sid", Value: "sid-1"}},
					"mcp-tok",
					"Cairn-Ab34-Xy89",
					5*time.Millisecond,
					5*time.Millisecond,
					3,
				)
				if switched || newIP != "192.168.1.1" {
					t.Fatalf("expected fail-fast rollback on %s, got ip=%q switched=%v note=%q", tc.name, newIP, switched, note)
				}
				if renewCalled.Load() || confirmCalled.Load() {
					t.Fatalf("expected NO DHCP renew or safe-confirm on %s (renew=%v confirm=%v)", tc.name, renewCalled.Load(), confirmCalled.Load())
				}
				if !strings.Contains(note, tc.wantSub) {
					t.Fatalf("expected diagnostic note to contain %q, got %q", tc.wantSub, note)
				}
			})
		}
	})
}
