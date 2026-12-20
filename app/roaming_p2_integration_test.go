package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestDeviceEnvSnapshotRoamingFieldsAndRecentBlocksTruncation(t *testing.T) {
	var received DeviceEnvSnapshot
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/host/env-snapshot" {
			http.NotFound(w, r)
			return
		}
		var snap DeviceEnvSnapshot
		if err := json.NewDecoder(r.Body).Decode(&snap); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = snap
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	// Simulate ROAMING_FAIL_CLOSED + WFP dynamic session armed + 14 blocked events
	modeAll := RoamingSplitModeAllOverseas
	app.aiGuard.SetConfig(&modeAll, nil)
	app.aiGuard.UpdateGuardState(GuardStateRoamingFailClosed)
	app.aiGuard.SetSlotPinTripped(true)
	app.aiGuard.UpdateWFPStatus(WFPGuardStatus{
		BackendName:    "windows_wfp_dynamic",
		Armed:          true,
		DynamicSession: true,
		GuardState:     GuardStateRoamingFailClosed,
		SplitMode:      RoamingSplitModeAllOverseas,
		RuleCount:      15,
		LastHealthOK:   true,
	})
	for i := 1; i <= 14; i++ {
		app.aiGuard.EvaluateConnection(RouteEvalRequest{
			ProcessName: "Claude.exe",
			Domain:      fmt.Sprintf("sub%d.claude.ai", i),
			DestPort:    443,
		})
	}

	app.deviceEnv.getConn = func() (PairingCache, bool) {
		return PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-test"}, true
	}
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL
	app.deviceEnv.client = rc

	if _, _, err := app.deviceEnv.ReportOnce(context.Background()); err != nil {
		t.Fatalf("ReportOnce failed: %v", err)
	}

	mu.Lock()
	got := received
	mu.Unlock()

	if got.GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("expected GuardState=%s, got %s", GuardStateRoamingFailClosed, got.GuardState)
	}
	if got.Roaming == nil {
		t.Fatalf("expected Roaming block in DeviceEnvSnapshot")
	}
	if got.Roaming.SplitMode != RoamingSplitModeAllOverseas {
		t.Fatalf("expected split_mode=all_overseas, got %q", got.Roaming.SplitMode)
	}
	if !got.Roaming.WFPArmed || !got.Roaming.WFPDynamicSession || got.Roaming.WFPRuleCount != 15 {
		t.Fatalf("unexpected WFP fields in snapshot: %+v", got.Roaming)
	}
	if !got.Roaming.SlotPinTripped {
		t.Fatalf("expected slot_pin_tripped=true")
	}
	if got.Roaming.FailClosedBlockedCount != 14 {
		t.Fatalf("expected fail_closed_blocked_count=14, got %d", got.Roaming.FailClosedBlockedCount)
	}
	if len(got.Roaming.RecentBlocks) != 10 {
		t.Fatalf("expected recent_blocks truncated to 10, got %d", len(got.Roaming.RecentBlocks))
	}
	if got.Roaming.RecentBlocks[0].Domain != "sub5.claude.ai" || got.Roaming.RecentBlocks[9].Domain != "sub14.claude.ai" {
		t.Fatalf("expected most recent 10 blocks (sub5..sub14), got first=%q last=%q",
			got.Roaming.RecentBlocks[0].Domain, got.Roaming.RecentBlocks[9].Domain)
	}
}

func TestAppPowerResumeResetsProtectedConnsAndLocksFailClosed(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	app.aiGuard.UpdateGuardState(GuardStateRoamingConnected)
	c1, c2 := net.Pipe()
	defer c2.Close()
	app.roamingIngress.TrackProtectedConn(c1)
	if app.roamingIngress.ActiveProtectedConnCount() != 1 {
		t.Fatalf("expected 1 tracked protected conn")
	}

	app.OnPowerResume()

	if app.aiGuard.Status().GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("expected ROAMING_FAIL_CLOSED after OnPowerResume, got %s", app.aiGuard.Status().GuardState)
	}
	if app.roamingIngress.ActiveProtectedConnCount() != 0 {
		t.Fatalf("expected active protected conns to be reset on OnPowerResume")
	}
}

func TestWebPanelWhiteBoxRoamingGuardUIAndSplitSwitch(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Verify white-box DOM elements exist in panel HTML
	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	for _, id := range []string{
		`id="roamingGuardStatePill"`,
		`id="chkRoamingAllOverseas"`,
		`id="roamingWfpStatusRow"`,
		`id="roamingWfpStatusText"`,
		`id="roamingWfpHealthPill"`,
		`id="roamingBlockLogsWrap"`,
		`id="roamingBlockLogsList"`,
	} {
		if !strings.Contains(html, id) {
			t.Fatalf("white-box panel HTML missing %s", id)
		}
	}

	// 2. Toggle split_mode via POST /api/roaming/guard/config and verify via GET /api/roaming/guard/status
	postResp, err := http.Post(wp.URL()+"/api/roaming/guard/config", "application/json", bytes.NewBufferString(`{"split_mode":"all_overseas"}`))
	if err != nil {
		t.Fatalf("POST /api/roaming/guard/config failed: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", postResp.StatusCode)
	}

	getResp, err := http.Get(wp.URL() + "/api/roaming/guard/status")
	if err != nil {
		t.Fatalf("GET /api/roaming/guard/status failed: %v", err)
	}
	defer getResp.Body.Close()
	var gs RoamingAIGuardStatus
	if err := json.NewDecoder(getResp.Body).Decode(&gs); err != nil {
		t.Fatalf("decode guard status: %v", err)
	}
	if gs.SplitMode != RoamingSplitModeAllOverseas {
		t.Fatalf("expected split_mode=all_overseas, got %q", gs.SplitMode)
	}
}

type p2TestWFPBackend struct {
	rules []WFPRuleSpec
}

func (b *p2TestWFPBackend) Name() string           { return "p2_test_wfp_dynamic" }
func (b *p2TestWFPBackend) IsDynamicSession() bool { return true }
func (b *p2TestWFPBackend) ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error) {
	if !dryRun {
		b.rules = append([]WFPRuleSpec(nil), rules...)
	}
	permCnt, blkCnt := countWFPRuleActions(rules)
	return WFPApplyResult{
		TotalApplied:  len(rules),
		PermitApplied: permCnt,
		BlockApplied:  blkCnt,
	}, nil
}
func (b *p2TestWFPBackend) ClearAll() error       { b.rules = nil; return nil }
func (b *p2TestWFPBackend) CleanupOrphans() error { return nil }
func (b *p2TestWFPBackend) HealthCheck() error    { return nil }
func (b *p2TestWFPBackend) Close() error          { b.rules = nil; return nil }

func TestWFPGuardLANGuardPreservesProtectedExesAndRejectsInvalidPaths(t *testing.T) {
	backend := &p2TestWFPBackend{}
	ctrl := NewWFPGuardController(backend)

	validExe := `C:\Users\dev\AppData\Local\AnthropicClaude\Claude.exe`
	// Prime valid protected exe paths in LAN_GUARD
	if _, err := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateLANGuard,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{validExe},
	}); err != nil {
		t.Fatalf("prime LAN_GUARD failed: %v", err)
	}

	// Disarming with empty ProtectedExePaths must preserve previously validated paths
	if _, err := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateLANGuard,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: nil,
	}); err != nil {
		t.Fatalf("empty LAN_GUARD disarm failed: %v", err)
	}

	// Power-resume 0ms Fail-Closed must still know about validExe and arm WFP rules!
	st, err := ctrl.TriggerPowerResumeFailClosed()
	if err != nil {
		t.Fatalf("TriggerPowerResumeFailClosed failed: %v", err)
	}
	if !st.Armed || st.RuleCount == 0 {
		t.Fatalf("expected WFP rules armed using preserved ProtectedExePaths, got armed=%v rules=%d", st.Armed, st.RuleCount)
	}

	// Invalid path in LAN_GUARD must be rejected without clobbering lastPolicy
	if _, err := ctrl.ApplyPolicy(WFPGuardPolicy{
		GuardState:        GuardStateLANGuard,
		SplitMode:         RoamingSplitModeAIFocus,
		FailClosedEnabled: true,
		ProtectedExePaths: []string{`\\evil-unc\share\bad.exe`},
	}); err == nil {
		t.Fatalf("expected UNC path in LAN_GUARD ApplyPolicy to return error")
	}
}

