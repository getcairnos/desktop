package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDetectHighRiskDesktopAppsDedupAndPrivacy(t *testing.T) {
	raw := []string{
		"svchost.exe",
		"Cursor.exe",
		"cursor.exe",
		`C:\Users\secret_alice\AppData\Local\Programs\Cursor\Cursor.exe --user-data-dir=secret_token_123`,
		"Claude.exe",
		"Discord.exe",
		"Discord.exe",
		"Telegram.exe",
		"Code.exe",
		"TikTokLIVEStudio.exe",
		"notepad.exe",
	}

	got := DetectHighRiskDesktopAppsFromNames(raw)
	if len(got) != 6 {
		t.Fatalf("expected 6 deduplicated high-risk apps, got %d: %+v", len(got), got)
	}

	seenIDs := make(map[string]bool)
	for _, app := range got {
		if seenIDs[app.AppID] {
			t.Fatalf("duplicate app_id %q", app.AppID)
		}
		seenIDs[app.AppID] = true
		// Privacy boundary: must never contain paths, usernames, or command-line flags.
		joined := app.AppID + "|" + app.DisplayName + "|" + app.ProcessName + "|" + app.Category
		for _, forbidden := range []string{"secret_alice", "secret_token", "--user-data-dir", `C:\`, `\`, "/"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("privacy violation: %q leaked %q", joined, forbidden)
			}
		}
	}

	for _, wantID := range []string{"claude_desktop", "cursor", "discord", "telegram", "tiktok", "vscode"} {
		if !seenIDs[wantID] {
			t.Fatalf("expected app_id %q in detected list: %+v", wantID, got)
		}
	}
}

func TestEvaluateAntiBanGuardRequiresBothAppAndRisk(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	apps := []HighRiskDesktopApp{
		{AppID: "claude_desktop", DisplayName: "Claude", ProcessName: "Claude.exe", Category: "ai"},
	}

	// 1. High-risk app active, but NO local conflict and NO router alert -> ok / inactive.
	st := EvaluateAntiBanGuard(AntiBanEvalInput{ActiveApps: apps}, now, time.Time{})
	if st.RiskLevel != "ok" || st.Active {
		t.Fatalf("expected ok/inactive when no conflict exists, got %+v", st)
	}

	// 2. VPN/TUN conflict active, but NO high-risk desktop app running -> ok / inactive.
	st = EvaluateAntiBanGuard(AntiBanEvalInput{
		ConflictingAdapters: []DeviceEnvVPNAdapter{{Name: "WireGuard", Description: "WG Tunnel"}},
	}, now, time.Time{})
	if st.RiskLevel != "ok" || st.Active {
		t.Fatalf("expected ok/inactive when no high-risk app is running, got %+v", st)
	}

	// 3. High-risk app + conflicting local proxy port -> warn / active.
	st = EvaluateAntiBanGuard(AntiBanEvalInput{
		ActiveApps:         apps,
		ConflictProxyPorts: []int{7890, 7890, 10808},
	}, now, time.Time{})
	if st.RiskLevel != "warn" || !st.Active {
		t.Fatalf("expected warn/active for proxy port conflict, got %+v", st)
	}
	if len(st.ConflictProxyPorts) != 2 || st.ConflictProxyPorts[0] != 7890 || st.ConflictProxyPorts[1] != 10808 {
		t.Fatalf("expected deduplicated sorted ports [7890 10808], got %v", st.ConflictProxyPorts)
	}

	// 4. High-risk app + VPN/TUN conflict + router residential_risk -> critical / active.
	st = EvaluateAntiBanGuard(AntiBanEvalInput{
		ActiveApps:          apps,
		ConflictingAdapters: []DeviceEnvVPNAdapter{{Name: "easetun0", Description: "Third-party TUN"}},
		RouterEnvAlerts: []DeviceEnvAlertNotice{
			{ID: "pin-1", Category: "residential_risk", Severity: "critical", Title: "固定住宅出口触发保护锁定"},
		},
	}, now, time.Time{})
	if st.RiskLevel != "critical" || !st.Active {
		t.Fatalf("expected critical/active for VPN+router alert, got %+v", st)
	}
	if len(st.Reasons) < 2 {
		t.Fatalf("expected >=2 aggregated reasons, got %v", st.Reasons)
	}
	if len(st.RecommendedActions) != 3 {
		t.Fatalf("expected 3 recommended actions, got %+v", st.RecommendedActions)
	}

	// Fixed landing exit IP iron rule: NEVER suggest switching/rotating exit IP.
	allText := st.Guidance + " " + strings.Join(st.Reasons, " ")
	for _, act := range st.RecommendedActions {
		allText += " " + act.Label
	}
	for _, forbidden := range []string{"切换落地", "换一个节点", "更换节点", "轮换出口", "切换出口", "换美国节点"} {
		if strings.Contains(allText, forbidden) {
			t.Fatalf("fixed exit IP policy violation: found forbidden phrase %q in %q", forbidden, allText)
		}
	}
}

func TestAntiBanGuardSnoozeExpiryAndRecovery(t *testing.T) {
	cur := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	mgr := NewAntiBanGuardManager()
	mgr.nowFn = func() time.Time { return cur }
	mgr.listProcsFn = func() []string { return []string{"Claude.exe", "Cursor.exe"} }
	mgr.probePortsFn = func(ctx context.Context) []int { return []int{7890} }

	st := mgr.Evaluate(nil, nil, nil)
	if !st.Active || st.Snoozed || st.RiskLevel != "warn" {
		t.Fatalf("expected initial active warn state, got %+v", st)
	}

	until := mgr.Snooze(30 * time.Minute)
	if !until.Equal(cur.Add(30 * time.Minute)) {
		t.Fatalf("unexpected snoozed_until: %v", until)
	}

	// 29m59s later -> still snoozed.
	cur = cur.Add(29*time.Minute + 59*time.Second)
	st = mgr.Evaluate(nil, nil, nil)
	if st.Active || !st.Snoozed || st.SnoozedUntil == "" {
		t.Fatalf("expected snoozed state before expiry, got %+v", st)
	}

	// 30m01s later -> automatically recovered!
	cur = cur.Add(2 * time.Second)
	st = mgr.Evaluate(nil, nil, nil)
	if !st.Active || st.Snoozed || st.SnoozedUntil != "" {
		t.Fatalf("expected recovered active state after 30m expiry, got %+v", st)
	}
}

func TestAntiBanGuardSnoozeBoundsAndNilSafety(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	app.antiBan.nowFn = func() time.Time { return now }

	// Negative and 0 minutes default to 30m.
	for _, m := range []int{-100, 0} {
		until := app.SnoozeAntiBanGuard(m)
		if !until.Equal(now.Add(30 * time.Minute)) {
			t.Fatalf("minutes=%d: expected +30m, got %v", m, until.Sub(now))
		}
	}
	// Extreme values (math.MaxInt) must not overflow and must clamp to 4h (240m).
	for _, m := range []int{241, 999999999, math.MaxInt} {
		until := app.SnoozeAntiBanGuard(m)
		if !until.Equal(now.Add(240 * time.Minute)) {
			t.Fatalf("minutes=%d: expected +240m cap, got %v", m, until.Sub(now))
		}
	}

	// Nil receiver safety.
	var nilMgr *AntiBanGuardManager
	if !nilMgr.Snooze(10 * time.Minute).IsZero() {
		t.Fatalf("expected zero time on nil Snooze")
	}
	nilMgr.ClearSnooze()
	if !nilMgr.SnoozedUntil().IsZero() {
		t.Fatalf("expected zero time on nil SnoozedUntil")
	}
	if st := nilMgr.Evaluate(nil, nil, nil); st.RiskLevel != "ok" || st.Active {
		t.Fatalf("expected ok/inactive on nil Evaluate, got %+v", st)
	}
}

func TestAntiBanGuardSnoozeEndpointAndStatusIntegration(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()

	app.antiBan.listProcsFn = func() []string { return []string{"Discord.exe", "Claude.exe"} }
	app.antiBan.probePortsFn = func(ctx context.Context) []int { return []int{7890} }

	wp := &WebPanelServer{app: app}

	// 1. GET /api/status should include active antiban_guard.
	reqStatus := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/status", nil)
	recStatus := httptest.NewRecorder()
	wp.handleStatus(recStatus, reqStatus)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("GET /api/status failed: %d", recStatus.Code)
	}
	var snap StatusSnapshot
	if err := json.Unmarshal(recStatus.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode status failed: %v", err)
	}
	if !snap.AntiBanGuard.Active || snap.AntiBanGuard.RiskLevel != "warn" || len(snap.AntiBanGuard.ActiveApps) != 2 {
		t.Fatalf("unexpected antiban_guard in status: %+v", snap.AntiBanGuard)
	}

	// 2. POST /api/antiban/snooze should snooze for 30m and immediately deactivate card.
	reqSnooze := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/antiban/snooze", bytes.NewBufferString(`{"minutes":30}`))
	reqSnooze.Header.Set("Content-Type", "application/json")
	recSnooze := httptest.NewRecorder()
	wp.handleAntiBanSnooze(recSnooze, reqSnooze)
	if recSnooze.Code != http.StatusOK {
		t.Fatalf("POST /api/antiban/snooze failed: %d %s", recSnooze.Code, recSnooze.Body.String())
	}
	var snoozeResp struct {
		OK           bool               `json:"ok"`
		SnoozedUntil string             `json:"snoozed_until"`
		AntiBanGuard AntiBanGuardStatus `json:"antiban_guard"`
	}
	if err := json.Unmarshal(recSnooze.Body.Bytes(), &snoozeResp); err != nil {
		t.Fatalf("decode snooze resp failed: %v", err)
	}
	if !snoozeResp.OK || snoozeResp.SnoozedUntil == "" || snoozeResp.AntiBanGuard.Active || !snoozeResp.AntiBanGuard.Snoozed {
		t.Fatalf("unexpected snooze response: %+v", snoozeResp)
	}

	// 3. Subsequent GET /api/status must stay snoozed.
	recStatus2 := httptest.NewRecorder()
	wp.handleStatus(recStatus2, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/status", nil))
	var snap2 StatusSnapshot
	if err := json.Unmarshal(recStatus2.Body.Bytes(), &snap2); err != nil {
		t.Fatalf("decode status2 failed: %v", err)
	}
	if snap2.AntiBanGuard.Active || !snap2.AntiBanGuard.Snoozed {
		t.Fatalf("expected status2 antiban_guard to remain snoozed, got %+v", snap2.AntiBanGuard)
	}
}

func TestAntiBanGuardConcurrencySafety(t *testing.T) {
	mgr := NewAntiBanGuardManager()
	mgr.listProcsFn = func() []string { return []string{"Cursor.exe"} }
	mgr.probePortsFn = func(ctx context.Context) []int { return []int{7890} }

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if (idx+j)%3 == 0 {
					mgr.Snooze(30 * time.Minute)
				} else if (idx+j)%5 == 0 {
					mgr.ClearSnooze()
				}
				_ = mgr.Evaluate(nil, nil, nil)
			}
		}(i)
	}
	wg.Wait()
}

func TestDeviceEnvSnapshotIncludesActiveHighRiskApps(t *testing.T) {
	orig := listRunningProcessNamesFn
	listRunningProcessNamesFn = func() []string { return []string{"Claude.exe", "Telegram.exe"} }
	defer func() { listRunningProcessNamesFn = orig }()

	snap := DeviceEnvSnapshot{
		SchemaVersion:      1,
		ActiveHighRiskApps: DetectActiveHighRiskDesktopApps(),
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot failed: %v", err)
	}
	if !strings.Contains(string(raw), `"active_high_risk_apps"`) || !strings.Contains(string(raw), `"Claude"`) || !strings.Contains(string(raw), `"Telegram"`) {
		t.Fatalf("expected active_high_risk_apps in JSON, got %s", string(raw))
	}
}

func TestWebPanelContainsAntiBanGuardCardElements(t *testing.T) {
	for _, token := range []string{
		`id="antiBanGuardCard"`,
		`id="btnAntiBanInspect"`,
		`id="btnAntiBanJointDiag"`,
		`id="btnAntiBanSnooze"`,
		`查看冲突与修复`,
		`导出联合排障包`,
		`暂缓 30 分钟`,
	} {
		if !strings.Contains(panelBodyHTML, token) {
			t.Fatalf("panelBodyHTML missing %q", token)
		}
	}
	for _, token := range []string{
		`renderAntiBanGuard`,
		`/api/antiban/snooze`,
		`exportJointDiagBundle`,
	} {
		if !strings.Contains(panelScriptHTML, token) {
			t.Fatalf("panelScriptHTML missing %q", token)
		}
	}
}
