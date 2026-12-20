package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeWFPBackend struct {
	mu            sync.Mutex
	rules         []WFPRuleSpec
	applyCalls    int
	clearCalls    int
	orphanCalls   int
	healthCalls   int
	closeCalls    int
	failNextApply error
	failNextHealth error
	closed        bool
}

func (f *fakeWFPBackend) Name() string          { return "fake_wfp_sandbox" }
func (f *fakeWFPBackend) IsDynamicSession() bool { return true }

func (f *fakeWFPBackend) ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applyCalls++
	if f.failNextApply != nil {
		err := f.failNextApply
		f.failNextApply = nil
		return WFPApplyResult{}, err
	}
	if !dryRun {
		f.rules = append([]WFPRuleSpec(nil), rules...)
	}
	permCnt, blkCnt := countWFPRuleActions(rules)
	return WFPApplyResult{
		TotalApplied:  len(rules),
		PermitApplied: permCnt,
		BlockApplied:  blkCnt,
	}, nil
}

func (f *fakeWFPBackend) ClearAll() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clearCalls++
	f.rules = nil
	return nil
}

func (f *fakeWFPBackend) CleanupOrphans() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orphanCalls++
	return nil
}

func (f *fakeWFPBackend) HealthCheck() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.healthCalls++
	if f.failNextHealth != nil {
		err := f.failNextHealth
		f.failNextHealth = nil
		return err
	}
	return nil
}

func (f *fakeWFPBackend) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeCalls++
	f.closed = true
	f.rules = nil
	return nil
}

func TestRoamingAIGuardStateMachineAndSplitModes(t *testing.T) {
	eng := NewRoamingAIGuardEngine("", true)
	eng.SetDomesticCIDRs([]string{"223.5.5.0/24", "114.114.114.0/24"})

	// 1. Default split mode must be ai_focus (ADR-014)
	if st := eng.Status(); st.SplitMode != RoamingSplitModeAIFocus || st.GeoIPAttribution != DBIPAttribution {
		t.Fatalf("expected default ai_focus + DB-IP attribution, got %+v", st)
	}

	// 2. LAN_GUARD -> zero-TUN direct_local for everything
	eng.UpdateGuardState(GuardStateLANGuard)
	d := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "Claude.exe", Domain: "claude.ai"})
	if d.Action != RouteActionDirectLocal || d.Layer != "LAN" {
		t.Fatalf("LAN_GUARD must route direct_local, got %+v", d)
	}

	// 3. ROAMING_CONNECTED + default ai_focus
	eng.UpdateGuardState(GuardStateRoamingConnected)

	// L0: Captive portal & LAN private IPs -> direct_local
	for _, tc := range []RouteEvalRequest{
		{ProcessName: "svchost.exe", Domain: "msftconnecttest.com"},
		{ProcessName: "chrome.exe", Domain: "connectivitycheck.gstatic.com"},
		{ProcessName: "Cursor.exe", DestIP: "192.168.101.1"},
		{ProcessName: "Cursor.exe", DestIP: "127.0.0.1"},
		{ProcessName: "Cursor.exe", DestIP: "100.64.0.1"},
	} {
		dec := eng.EvaluateConnection(tc)
		if dec.Action != RouteActionDirectLocal || dec.Layer != "L0_LOCAL" {
			t.Fatalf("L0 %+v must be direct_local, got %+v", tc, dec)
		}
	}

	// L1: Protected AI desktop + CLI (node.exe running claude-code) + browser high-risk ecosystem -> home_router
	for _, tc := range []RouteEvalRequest{
		{ProcessName: "Cursor.exe", Domain: "api2.cursor.sh"},
		{ProcessName: "node.exe", Cmdline: `node.exe @anthropic-ai/claude-code --api-key sk-ant-SECRET123`, Domain: "api.anthropic.com"},
		{ProcessName: "chrome.exe", Domain: "claude.ai"},
		{ProcessName: "chrome.exe", Domain: "oaistatic.com"},
		{ProcessName: "chrome.exe", Domain: "generativelanguage.googleapis.com"},
	} {
		dec := eng.EvaluateConnection(tc)
		if dec.Action != RouteActionHomeRouter || dec.Layer != "L1_PROTECTED_AI" {
			t.Fatalf("L1 %+v must route home_router, got %+v", tc, dec)
		}
	}

	// L2: Domestic traffic -> direct_local (protects home broadband upload)
	for _, tc := range []RouteEvalRequest{
		{ProcessName: "WeChat.exe", Domain: "weixin.qq.com"},
		{ProcessName: "chrome.exe", Domain: "www.baidu.com"},
		{ProcessName: "chrome.exe", DestIP: "223.5.5.5"},
	} {
		dec := eng.EvaluateConnection(tc)
		if dec.Action != RouteActionDirectLocal || dec.Layer != "L2_DOMESTIC" {
			t.Fatalf("L2 %+v must be direct_local, got %+v", tc, dec)
		}
	}

	// L3: Non-AI overseas in ai_focus -> direct_local
	dOver := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "chrome.exe", Domain: "news.ycombinator.com", DestIP: "209.216.230.240"})
	if dOver.Action != RouteActionDirectLocal || dOver.Layer != "L3_OVERSEAS" {
		t.Fatalf("ai_focus non-AI overseas must be direct_local, got %+v", dOver)
	}

	// Switch to all_overseas -> L3 routes home_router, L2 still direct_local
	allMode := RoamingSplitModeAllOverseas
	eng.SetConfig(&allMode, nil)
	dOverAll := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "chrome.exe", Domain: "news.ycombinator.com", DestIP: "209.216.230.240"})
	if dOverAll.Action != RouteActionHomeRouter || dOverAll.Layer != "L3_OVERSEAS" {
		t.Fatalf("all_overseas L3 must route home_router, got %+v", dOverAll)
	}
	dDomAll := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "chrome.exe", Domain: "www.baidu.com"})
	if dDomAll.Action != RouteActionDirectLocal || dDomAll.Layer != "L2_DOMESTIC" {
		t.Fatalf("all_overseas L2 domestic must remain direct_local, got %+v", dDomAll)
	}

	// 4. Fail-Closed on disconnect & privacy check (cmdline NEVER leaked in audit)
	eng.UpdateGuardState(GuardStateRoamingFailClosed)
	secretCmd := `node.exe @anthropic-ai/claude-code --token sk-secret-never-log-me`
	dBlock := eng.EvaluateConnection(RouteEvalRequest{
		ProcessName: "node.exe",
		Cmdline:     secretCmd,
		Domain:      "api.anthropic.com",
		DestIP:      "160.79.104.10",
	})
	if dBlock.Action != RouteActionBlockFailClosed || dBlock.MatchedAppID != "claude_code_cli" {
		t.Fatalf("ROAMING_FAIL_CLOSED must block protected CLI, got %+v", dBlock)
	}
	st := eng.Status()
	if st.FailClosedBlockedCount != 1 || len(st.RecentBlocks) != 1 {
		t.Fatalf("expected 1 fail-closed audit entry, got %+v", st)
	}
	rawAudit, _ := json.Marshal(st)
	if strings.Contains(string(rawAudit), "sk-secret-never-log-me") {
		t.Fatalf("PRIVACY VIOLATION: cmdline secret leaked into audit status: %s", string(rawAudit))
	}

	// Domestic and Captive Portal MUST remain accessible during ROAMING_FAIL_CLOSED
	if d := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "chrome.exe", Domain: "captive.apple.com"}); d.Action != RouteActionDirectLocal {
		t.Fatalf("captive portal must not be blocked in Fail-Closed: %+v", d)
	}
	if d := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "WeChat.exe", Domain: "weixin.qq.com"}); d.Action != RouteActionDirectLocal {
		t.Fatalf("domestic traffic must not be blocked in Fail-Closed: %+v", d)
	}

	// 5. SlotPinTripped forces Fail-Closed even when tunnel is connected
	eng.UpdateGuardState(GuardStateRoamingConnected)
	eng.SetSlotPinTripped(true)
	if st := eng.Status(); st.GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("SlotPinTripped must force ROAMING_FAIL_CLOSED, got %s", st.GuardState)
	}
	if d := eng.EvaluateConnection(RouteEvalRequest{ProcessName: "Claude.exe", Domain: "claude.ai"}); d.Action != RouteActionBlockFailClosed {
		t.Fatalf("SlotPinTripped must block Claude.exe, got %+v", d)
	}
	eng.SetSlotPinTripped(false)

	// 6. Power-resume 0ms pessimistic lock
	eng.UpdateGuardState(GuardStateLANGuard)
	next := eng.OnPowerResume()
	if next != GuardStateRoamingFailClosed {
		t.Fatalf("OnPowerResume from LAN_GUARD must enter ROAMING_FAIL_CLOSED at 0ms, got %s", next)
	}
	if st := eng.Status(); st.PowerResumeCount != 1 || st.AlertBanner == "" {
		t.Fatalf("expected PowerResumeCount=1 and alert banner, got %+v", st)
	}
}

func TestSanitizeProtectedExePathAndWFPRuleSpecs(t *testing.T) {
	// Injection & malformed paths must be rejected
	badPaths := []string{
		"",
		"   ",
		`C:\Apps\Claude.exe" & calc.exe`,
		`C:\Apps\Claude.exe; netsh advfirewall reset`,
		`C:\Apps\..\Windows\System32\cmd.exe`,
		`relative\Claude.exe`,
		`C:\Apps\script.bat`,
		"C:\\Apps\\Claude.exe\nwhoami",
		`\\attacker\share\Claude.exe`,
		`//attacker/share/Claude.exe`,
	}
	for _, p := range badPaths {
		if _, err := SanitizeProtectedExePath(p); err == nil {
			t.Fatalf("expected SanitizeProtectedExePath(%q) to fail", p)
		}
	}

	good, err := SanitizeProtectedExePaths([]string{
		`C:\Users\dev\AppData\Local\Programs\cursor\Cursor.exe`,
		`c:\users\dev\appdata\local\programs\cursor\cursor.exe`, // duplicate case-insensitive
		`C:\Users\dev\AppData\Local\AnthropicClaude\Claude.exe`,
	})
	if err != nil || len(good) != 2 {
		t.Fatalf("expected 2 deduplicated valid paths, got %v (err=%v)", good, err)
	}

	// Anti-lockout invariant: LAN_GUARD, UNPAIRED, disabled, or empty exe list -> 0 rules
	for _, pol := range []WFPGuardPolicy{
		{GuardState: GuardStateLANGuard, FailClosedEnabled: true, ProtectedExePaths: good},
		{GuardState: GuardStateUnpaired, FailClosedEnabled: true, ProtectedExePaths: good},
		{GuardState: GuardStateRoamingFailClosed, FailClosedEnabled: false, ProtectedExePaths: good},
		{GuardState: GuardStateRoamingFailClosed, FailClosedEnabled: true, ProtectedExePaths: nil},
	} {
		rules, err := BuildWFPRuleSpecs(pol)
		if err != nil || len(rules) != 0 {
			t.Fatalf("policy %+v must emit 0 rules (anti-lockout), got %d (err=%v)", pol, len(rules), err)
		}
	}

	// ROAMING_CONNECTED: local permits + Wintun permits + per-app blocks (never global block)
	connRules, err := BuildWFPRuleSpecs(WFPGuardPolicy{
		GuardState:        GuardStateRoamingConnected,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: good,
		TunInterfaceName:  easyTierTunDevName,
	})
	if err != nil || len(connRules) == 0 {
		t.Fatalf("ROAMING_CONNECTED rules failed: len=%d err=%v", len(connRules), err)
	}
	wintunPermits := 0
	blockCount := 0
	for _, r := range connRules {
		if r.Action == WFPActionPermit && r.InterfaceName == easyTierTunDevName {
			wintunPermits++
		}
		if r.Action == WFPActionBlock {
			blockCount++
			if r.AppPath == "" {
				t.Fatalf("ANTI-LOCKOUT VIOLATION: block rule without AppPath: %+v", r)
			}
		}
	}
	if wintunPermits != 2 || blockCount != 4 {
		t.Fatalf("ROAMING_CONNECTED expected 2 Wintun permits & 4 per-app blocks, got %d & %d", wintunPermits, blockCount)
	}

	// ROAMING_FAIL_CLOSED: NO Wintun permits, only local permits + per-app blocks
	fcRules, err := BuildWFPRuleSpecs(WFPGuardPolicy{
		GuardState:        GuardStateRoamingFailClosed,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: good,
		TunInterfaceName:  easyTierTunDevName,
	})
	if err != nil || len(fcRules) == 0 {
		t.Fatalf("ROAMING_FAIL_CLOSED rules failed: len=%d err=%v", len(fcRules), err)
	}
	for _, r := range fcRules {
		if r.InterfaceName != "" {
			t.Fatalf("ROAMING_FAIL_CLOSED must NOT permit Wintun egress: %+v", r)
		}
		if r.Action == WFPActionBlock && r.AppPath == "" {
			t.Fatalf("ANTI-LOCKOUT VIOLATION: block rule without AppPath: %+v", r)
		}
	}
}

func TestWFPGuardControllerRollbackCleanupAndDryRun(t *testing.T) {
	fb := &fakeWFPBackend{}
	ctrl := NewWFPGuardController(fb)

	if err := ctrl.StartupSelfHeal(); err != nil {
		t.Fatalf("StartupSelfHeal failed: %v", err)
	}
	if fb.orphanCalls != 1 {
		t.Fatalf("expected 1 orphan cleanup call, got %d", fb.orphanCalls)
	}

	exes := []string{`C:\Apps\Claude.exe`}

	// 1. Transactional failure -> must rollback (ClearAll) and stay disarmed
	fb.failNextApply = errors.New("simulated BFE txn error")
	st, err := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateRoamingFailClosed,
		FailClosedEnabled: true,
		ProtectedExePaths: exes,
	})
	if err == nil || st.Armed || st.RuleCount != 0 {
		t.Fatalf("expected rollback on apply error, got st=%+v err=%v", st, err)
	}
	if fb.clearCalls == 0 {
		t.Fatalf("expected ClearAll rollback after failed apply")
	}

	// 2. Normal apply -> armed
	st, err = ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateRoamingConnected,
		FailClosedEnabled: true,
		ProtectedExePaths: exes,
	})
	if err != nil || !st.Armed || st.RuleCount == 0 {
		t.Fatalf("expected armed WFP guard, got st=%+v err=%v", st, err)
	}

	// 3. HealthCheck failure triggers self-heal reapply
	fb.failNextHealth = errors.New("handle lost")
	prevApply := fb.applyCalls
	if err := ctrl.HealthCheck(); err != nil {
		t.Fatalf("HealthCheck self-heal failed: %v", err)
	}
	if fb.applyCalls != prevApply+1 {
		t.Fatalf("expected HealthCheck to self-heal reapply, applyCalls=%d", fb.applyCalls)
	}

	// 4. DisarmAndCleanup is idempotent and leaves zero rules
	if err := ctrl.DisarmAndCleanup(); err != nil {
		t.Fatalf("DisarmAndCleanup failed: %v", err)
	}
	if err := ctrl.DisarmAndCleanup(); err != nil {
		t.Fatalf("second DisarmAndCleanup failed: %v", err)
	}
	if final := ctrl.Status(); final.Armed || final.RuleCount != 0 || !fb.closed {
		t.Fatalf("expected fully disarmed & closed after cleanup, got %+v", final)
	}

	// 5. Real platform backend DryRun validation (safe non-destructive check)
	realCtrl := NewWFPGuardController(nil)
	drySt, err := realCtrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateRoamingFailClosed,
		FailClosedEnabled: true,
		ProtectedExePaths: exes,
		DryRun:            true,
	})
	if err != nil || drySt.Armed || !drySt.DryRun || drySt.RuleCount == 0 {
		t.Fatalf("platform DryRun failed: st=%+v err=%v", drySt, err)
	}
}

func TestRoamingServiceWFPGuardIPCAndPowerCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "roaming_svc_token")
	fb := &fakeWFPBackend{}

	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	srv.wfpGuard = NewWFPGuardController(fb)
	srv.healthInterval = 50 * time.Millisecond

	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start failed: %v", err)
	}

	baseURL := "http://" + srv.Addr()
	client := NewRoamingServiceClient(baseURL, tokenPath)
	ctx := context.Background()

	// Unauthorized requests to /svc/guard/apply and /svc/guard/disarm must return 401
	for _, path := range []string{"/svc/guard/apply", "/svc/guard/disarm"} {
		req, _ := http.NewRequest(http.MethodPost, baseURL+path, bytes.NewReader([]byte("{}")))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("unauth %s err: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s unauth want 401, got %d", path, resp.StatusCode)
		}
	}

	// Authorized ApplyGuard in LAN_GUARD: disarmed (0 rules) yet primes ProtectedExePaths for 0ms sleep/wake
	stLan, err := client.ApplyGuard(ctx, WFPGuardPolicy{
		GuardState:        GuardStateLANGuard,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{`C:\Apps\Claude.exe`, `C:\Apps\Cursor.exe`},
	})
	if err != nil || stLan.WFPArmed || stLan.WFPRuleCount != 0 || stLan.GuardState != GuardStateLANGuard {
		t.Fatalf("LAN_GUARD prime ApplyGuard failed: st=%+v err=%v", stLan, err)
	}

	// Simulate Windows SCM Power Resume event from LAN_GUARD -> must arm ROAMING_FAIL_CLOSED at 0ms
	srv.OnPowerEvent(0x0012) // PBT_APMRESUMEAUTOMATIC
	stAfterWake, err := client.Status(ctx)
	if err != nil {
		t.Fatalf("Status after wake failed: %v", err)
	}
	if stAfterWake.GuardState != GuardStateRoamingFailClosed || !stAfterWake.WFPArmed || stAfterWake.WFPRuleCount == 0 || stAfterWake.PowerResumeCount != 1 {
		t.Fatalf("expected armed ROAMING_FAIL_CLOSED + PowerResumeCount=1 after wake from LAN_GUARD, got %+v", stAfterWake)
	}

	// Authorized ApplyGuard in ROAMING_CONNECTED
	st, err := client.ApplyGuard(ctx, WFPGuardPolicy{
		GuardState:        GuardStateRoamingConnected,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{`C:\Apps\Claude.exe`, `C:\Apps\Cursor.exe`},
	})
	if err != nil || !st.WFPArmed || st.WFPRuleCount == 0 || st.GuardState != GuardStateRoamingConnected {
		t.Fatalf("ApplyGuard failed: st=%+v err=%v", st, err)
	}

	// Service Stop() MUST disarm & clean up all WFP rules
	srv.Stop()
	if fb.clearCalls == 0 || fb.closeCalls == 0 || len(fb.rules) != 0 {
		t.Fatalf("Stop() must clear and close WFP backend: clear=%d close=%d rules=%d", fb.clearCalls, fb.closeCalls, len(fb.rules))
	}
}

func TestHelperSettingsSplitModeAndWebPanelGuardAPI(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "helper_settings.json")

	// Default settings: ai_focus + fail_closed=true
	def := ReadHelperSettingsAt(cfgPath)
	if def.RoamingSplitMode != RoamingSplitModeAIFocus || !def.RoamingFailClosedEnabled {
		t.Fatalf("expected default ai_focus & fail_closed=true, got %+v", def)
	}

	// Save all_overseas & fail_closed=false and reload
	def.RoamingSplitMode = RoamingSplitModeAllOverseas
	def.RoamingFailClosedEnabled = false
	if err := SaveHelperSettingsAt(cfgPath, def); err != nil {
		t.Fatalf("SaveHelperSettingsAt failed: %v", err)
	}
	reloaded := ReadHelperSettingsAt(cfgPath)
	if reloaded.RoamingSplitMode != RoamingSplitModeAllOverseas || reloaded.RoamingFailClosedEnabled {
		t.Fatalf("expected persisted all_overseas & fail_closed=false, got %+v", reloaded)
	}

	// Tray visual state shows Fail-Closed alert when disconnected
	tv := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:          BusStateDisconnected,
		RoamingFailClosed: true,
	})
	if !strings.Contains(tv.StatusLine, "断链熔断") || !strings.Contains(tv.Tooltip, "断链熔断") {
		t.Fatalf("expected Fail-Closed alert in tray state, got %+v", tv)
	}

	// WebPanel guard endpoints round-trip
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmpDir, "panel_settings.json")
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	recGet := httptest.NewRecorder()
	wp.handleRoamingGuardStatus(recGet, httptest.NewRequest(http.MethodGet, "/api/roaming/guard/status", nil))
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET /api/roaming/guard/status code=%d", recGet.Code)
	}
	var gotStatus RoamingAIGuardStatus
	if err := json.Unmarshal(recGet.Body.Bytes(), &gotStatus); err != nil {
		t.Fatalf("decode guard status: %v", err)
	}
	if gotStatus.SplitMode != RoamingSplitModeAIFocus {
		t.Fatalf("expected initial split_mode=ai_focus, got %s", gotStatus.SplitMode)
	}

	recPost := httptest.NewRecorder()
	body := `{"split_mode":"all_overseas","fail_closed_enabled":true}`
	wp.handleRoamingGuardConfig(recPost, httptest.NewRequest(http.MethodPost, "/api/roaming/guard/config", strings.NewReader(body)))
	if recPost.Code != http.StatusOK {
		t.Fatalf("POST /api/roaming/guard/config code=%d body=%s", recPost.Code, recPost.Body.String())
	}
	if _, err := os.Stat(app.settingsPath); err != nil {
		t.Fatalf("expected settings persisted to %s: %v", app.settingsPath, err)
	}
	if app.GetRoamingGuardStatus().SplitMode != RoamingSplitModeAllOverseas {
		t.Fatalf("expected updated split_mode=all_overseas")
	}
}
