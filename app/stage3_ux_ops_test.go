package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStage3FixDistiller(t *testing.T) {
	tmpDir := t.TempDir()
	rulesPath := filepath.Join(tmpDir, "fix_rules.json")

	snap1 := AutopilotEnvSnapshot{
		CapturedAt:          "2026-12-20T08:00:00Z",
		Scene:               SceneCompanyCairnLAN,
		SystemProxyConflict: true,
		EnvProxyConflict:    true,
		DevProxyIssues:      2,
		HostsConflictCount:  1,
		ThirdPartyVPNNames:  []string{"ClientA"},
		EnvConsistent:       false,
	}
	// Same symptom profile with different timestamps, counts (>0), and VPN names must yield identical fingerprint.
	snap2 := AutopilotEnvSnapshot{
		CapturedAt:          "2026-12-20T09:30:00Z",
		Scene:               SceneCompanyCairnLAN,
		SystemProxyConflict: true,
		EnvProxyConflict:    true,
		DevProxyIssues:      5,
		HostsConflictCount:  3,
		ThirdPartyVPNNames:  []string{"ClientB", "ClientC"},
		EnvConsistent:       false,
	}
	fp1 := ComputeSymptomFingerprint(snap1)
	fp2 := ComputeSymptomFingerprint(snap2)
	if fp1 == "" || fp1 != fp2 {
		t.Fatalf("expected deterministic identical fingerprints, got %q vs %q", fp1, fp2)
	}
	if strings.Contains(fp1, "ClientA") || strings.Contains(fp1, "ClientB") {
		t.Fatalf("fingerprint must not leak raw software names: %q", fp1)
	}

	distiller := NewFixDistiller(rulesPath)

	// Incomplete fix must NOT be distilled.
	if _, ok := distiller.DistillFromResult(snap1, AutopilotDiagResult{
		FixedCount:      1,
		RemainingIssues: 1,
		ExecutedActions: []AutopilotRepairAction{{Key: "clear_system_proxy", Applied: true, OK: true}},
	}); ok {
		t.Fatalf("expected incomplete fix (RemainingIssues > 0) not to distill")
	}

	// Complete fix with whitelisted actions must distill and persist.
	rule, ok := distiller.DistillFromResult(snap1, AutopilotDiagResult{
		FixedCount:      2,
		RemainingIssues: 0,
		ExecutedActions: []AutopilotRepairAction{
			{Key: "clear_system_proxy", Applied: true, OK: true},
			{Key: "clear_env_proxy", Applied: true, OK: true},
			{Key: "noop_failed", Applied: true, OK: false},
		},
	})
	if !ok || rule == nil {
		t.Fatalf("expected valid fix result to distill a rule")
	}
	if len(rule.Actions) != 2 || rule.Actions[0] != "clear_system_proxy" || rule.Actions[1] != "clear_env_proxy" {
		t.Fatalf("unexpected distilled actions: %v", rule.Actions)
	}

	// Reload from disk and verify 0-token match increments HitCount.
	reloaded := NewFixDistiller(rulesPath)
	matched, found := reloaded.MatchRule(snap2)
	if !found || matched == nil {
		t.Fatalf("expected reloaded FixDistiller to match identical symptom fingerprint")
	}
	if matched.HitCount != 1 {
		t.Fatalf("expected HitCount=1 after first match, got %d", matched.HitCount)
	}
	matched2, found2 := reloaded.MatchRule(snap2)
	if !found2 || matched2.HitCount != 2 {
		t.Fatalf("expected HitCount=2 after second match, got %d", matched2.HitCount)
	}

	// Export / Import / Delete lifecycle.
	exported := reloaded.ExportSanitizedRules()
	if len(exported) != 1 {
		t.Fatalf("expected 1 exported rule, got %d", len(exported))
	}
	other := NewFixDistiller(filepath.Join(tmpDir, "other_rules.json"))
	if n := other.ImportRules(exported); n != 1 {
		t.Fatalf("expected ImportRules to import 1 rule, got %d", n)
	}
	if !other.DeleteRule(rule.ID) {
		t.Fatalf("expected DeleteRule(%q) to succeed", rule.ID)
	}
	if len(other.ListRules()) != 0 {
		t.Fatalf("expected 0 rules after delete")
	}
}

func TestStage3Hotkey(t *testing.T) {
	// 1. Valid hotkey parsing & normalization.
	validCases := []struct {
		in   string
		norm string
	}{
		{"Alt+Shift+A", "Alt+Shift+A"},
		{"shift + alt + a", "Alt+Shift+A"},
		{"Ctrl+Alt+K", "Ctrl+Alt+K"},
		{"ctrl+shift+f9", "Ctrl+Shift+F9"},
	}
	for _, tc := range validCases {
		mods, vk, norm, err := ParseHotkeyCombo(tc.in)
		if err != nil {
			t.Fatalf("ParseHotkeyCombo(%q) unexpected error: %v", tc.in, err)
		}
		if mods == 0 || vk == 0 {
			t.Fatalf("ParseHotkeyCombo(%q) returned zero mods=%d or vk=%d", tc.in, mods, vk)
		}
		if norm != tc.norm {
			t.Fatalf("ParseHotkeyCombo(%q) normalized=%q, want %q", tc.in, norm, tc.norm)
		}
	}

	// 2. Invalid hotkey rejection (no modifier, empty, missing key).
	invalidCases := []string{"", "A", "F9", "Ctrl+Alt", "Alt+Shift+UnknownKey", "Alt+A+B"}
	for _, bad := range invalidCases {
		if _, _, _, err := ParseHotkeyCombo(bad); err == nil {
			t.Fatalf("expected ParseHotkeyCombo(%q) to fail, but succeeded", bad)
		}
	}

	// 3. Conflict graceful degradation & config update.
	var mu sync.Mutex
	var lastPayload HotkeyTriggerPayload
	windowOpened := false
	clipReads := 0

	dlp := NewLocalDLPShield(DefaultLocalDLPConfig())
	mgr := NewGlobalHotkeyManager(DefaultHotkeyConfig(), dlp, func(p HotkeyTriggerPayload) {
		mu.Lock()
		lastPayload = p
		mu.Unlock()
	})
	mgr.SetOpenWindowFunc(func() {
		mu.Lock()
		windowOpened = true
		mu.Unlock()
	})
	mgr.SetReadClipboardFunc(func() (string, error) {
		mu.Lock()
		clipReads++
		mu.Unlock()
		return "Error with key sk-testsecret1234567890 and email alice@example.com " + strings.Repeat("x", 1200), nil
	})
	mgr.SetEnvSummaryFunc(func() string {
		return "内网直连 · 正常"
	})

	// Simulate OS hotkey conflict.
	mgr.SetRegisterFuncs(func(mods, vk uint32) error {
		return errors.New("hotkey already registered")
	}, func() {})

	if err := mgr.Start(); err != nil {
		t.Fatalf("conflict must degrade gracefully without returning fatal error, got: %v", err)
	}
	st := mgr.Status()
	if !st.Conflict || st.Active {
		t.Fatalf("expected Conflict=true, Active=false on conflict, got %+v", st)
	}
	// ADR-043: Clipboard must NEVER be read before user triggers hotkey.
	if clipReads != 0 {
		t.Fatalf("ADR-043 violation: clipboard read %d times before hotkey trigger", clipReads)
	}

	// Switch to an available hotkey via UpdateConfig.
	unregCalled := false
	mgr.SetRegisterFuncs(func(mods, vk uint32) error { return nil }, func() { unregCalled = true })
	st2 := mgr.UpdateConfig(HotkeyConfig{Enabled: true, Combo: "Ctrl+Alt+K"})
	if !st2.Active || st2.Conflict || st2.Combo != "Ctrl+Alt+K" {
		t.Fatalf("expected active Ctrl+Alt+K after UpdateConfig, got %+v", st2)
	}

	// Trigger hotkey -> clipboard read once, DLP-sanitized, truncated <= 1024 runes, window opened.
	payload := mgr.SimulateTrigger()
	if clipReads != 1 {
		t.Fatalf("expected exactly 1 clipboard read on trigger, got %d", clipReads)
	}
	if !windowOpened {
		t.Fatalf("expected standalone window opener callback to fire on trigger")
	}
	if strings.Contains(payload.ClipboardSnippet, "sk-testsecret1234567890") || strings.Contains(payload.ClipboardSnippet, "alice@example.com") {
		t.Fatalf("expected clipboard snippet to be DLP-redacted, got: %q", payload.ClipboardSnippet)
	}
	if payload.DLPHits < 2 {
		t.Fatalf("expected DLPHits >= 2, got %d", payload.DLPHits)
	}
	if len([]rune(payload.ClipboardSnippet)) > 1024 {
		t.Fatalf("expected clipboard snippet truncated to <= 1024 runes, got %d", len([]rune(payload.ClipboardSnippet)))
	}
	if payload.EnvSummary != "内网直连 · 正常" {
		t.Fatalf("unexpected env summary: %q", payload.EnvSummary)
	}
	mu.Lock()
	gotLast := lastPayload
	mu.Unlock()
	if gotLast.TriggeredAt == "" {
		t.Fatalf("expected onTrigger callback to receive payload")
	}

	mgr.Stop()
	if !unregCalled {
		t.Fatalf("expected Stop() to invoke unregister callback")
	}

	// Concurrent UpdateConfig / Start / Stop stress test to ensure lifecycleMu prevents races.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				mgr.UpdateConfig(HotkeyConfig{Enabled: true, Combo: "Ctrl+Alt+K"})
			} else {
				mgr.UpdateConfig(HotkeyConfig{Enabled: false, Combo: "Alt+Shift+A"})
			}
		}(i)
	}
	wg.Wait()
	mgr.Stop()
}

func TestStage3ToolOnboarding(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "tool_onboarding.json")
	snapStore := NewSnapshotStore(filepath.Join(tmpDir, "snapshots"), 20, 1024*1024)

	cursorCfgPath := filepath.Join(tmpDir, "cursor_mcp.json")
	originalCfg := "{\n  \"mcpServers\": {\n    \"existing\": {\"url\": \"http://localhost:9000\"}\n  }\n}\n"
	if err := os.WriteFile(cursorCfgPath, []byte(originalCfg), 0o600); err != nil {
		t.Fatalf("write initial cursor config failed: %v", err)
	}

	// Initial scan has claude_code installed as baseline.
	currentTools := map[string]AIToolInfo{
		"claude_code": {Installed: true, ConfigPath: filepath.Join(tmpDir, ".claude.json"), CairnMcpConfigured: false},
		"cursor":      {Installed: false, ConfigPath: cursorCfgPath, CairnMcpConfigured: false},
		"workbuddy":   {Installed: false, ConfigPath: filepath.Join(tmpDir, "wb_mcp.json"), CairnMcpConfigured: false},
	}

	mgr := NewToolOnboardingManager(statePath, snapStore)
	mgr.SetScanFunc(func() ScanAIToolsReport {
		cp := make(map[string]AIToolInfo, len(currentTools))
		for k, v := range currentTools {
			cp[k] = v
		}
		return ScanAIToolsReport{Tools: cp}
	})
	mgr.SetMcpProvider(func() (string, string, string) {
		return "http://192.168.101.1/mcp", "tok-test-onboarding", "cairn"
	})
	mgr.SetProxyCheckFunc(func() []string { return nil })

	// 1. First scan learns baseline without disturbing existing tools.
	st1 := mgr.Scan()
	if st1.PendingCount != 0 || len(st1.NewTools) != 0 {
		t.Fatalf("first scan must learn baseline quietly, got %+v", st1)
	}
	if len(st1.KnownKeys) != 1 || st1.KnownKeys[0] != "claude_code" {
		t.Fatalf("expected baseline known key claude_code, got %v", st1.KnownKeys)
	}

	// 2. User installs Cursor and WorkBuddy -> next scan detects both.
	currentTools["cursor"] = AIToolInfo{Installed: true, ConfigPath: cursorCfgPath, CairnMcpConfigured: false}
	currentTools["workbuddy"] = AIToolInfo{Installed: true, ConfigPath: filepath.Join(tmpDir, "wb_mcp.json"), CairnMcpConfigured: false}

	st2 := mgr.Scan()
	if st2.PendingCount != 2 || len(st2.NewTools) != 2 {
		t.Fatalf("expected 2 newly detected tools, got %+v", st2)
	}

	// 3. One-click AlignTool on cursor creates snapshot, injects MCP, and emits Yellow receipt.
	receipt, err := mgr.AlignTool(context.Background(), "cursor")
	if err != nil {
		t.Fatalf("AlignTool(cursor) failed: %v", err)
	}
	if receipt.RiskLevel != RiskYellow || !receipt.CanRollback || receipt.SnapshotID == "" {
		t.Fatalf("expected Yellow rollbackable receipt with SnapshotID, got %+v", receipt)
	}
	updatedRaw, err := os.ReadFile(cursorCfgPath)
	if err != nil {
		t.Fatalf("read aligned cursor config failed: %v", err)
	}
	if !strings.Contains(string(updatedRaw), "cairn") || !strings.Contains(string(updatedRaw), "existing") {
		t.Fatalf("expected aligned config to merge cairn while preserving existing server, got: %s", string(updatedRaw))
	}

	// Verify snapshot rollback restores exact original config!
	if _, err := snapStore.Rollback(receipt.SnapshotID, nil); err != nil {
		t.Fatalf("Rollback(%s) failed: %v", receipt.SnapshotID, err)
	}
	restoredRaw, err := os.ReadFile(cursorCfgPath)
	if err != nil {
		t.Fatalf("read restored cursor config failed: %v", err)
	}
	if string(restoredRaw) != originalCfg {
		t.Fatalf("expected rollback to restore original config, got: %s", string(restoredRaw))
	}

	// 4. Dismiss workbuddy & verify pending count drops to 0.
	if !mgr.DismissTool("workbuddy") {
		t.Fatalf("expected DismissTool(workbuddy) to return true")
	}
	st3 := mgr.Status()
	if st3.PendingCount != 0 {
		t.Fatalf("expected PendingCount=0 after align+dismiss, got %d", st3.PendingCount)
	}
}

func TestStage3ValueStats(t *testing.T) {
	tmpDir := t.TempDir()
	statsPath := filepath.Join(tmpDir, "value_stats.json")

	// Use current local clock matching NewValueStatsTracker's default time.Now so initial load() stays in the same ISO week.
	clock := time.Now()
	curWeek := ISOWeekKey(clock)
	nextWeekClock := clock.AddDate(0, 0, 7)
	nextWeek := ISOWeekKey(nextWeekClock)

	tracker := NewValueStatsTracker(statsPath)
	tracker.nowFn = func() time.Time { return clock }
	tracker.current.WeekKey = curWeek

	tracker.AddGuardMinutes(45)
	tracker.AddGuardMinutes(15)
	tracker.RecordAutoHeal(true)
	tracker.RecordAutoHeal(false)
	tracker.RecordSharedCLICall()
	tracker.RecordSharedCLICall()
	tracker.SyncDLPInterceptions(5)
	tracker.SyncDLPInterceptions(9)

	snap := tracker.Snapshot()
	if snap.WeekKey != curWeek {
		t.Fatalf("expected WeekKey %s, got %q", curWeek, snap.WeekKey)
	}
	if snap.GuardMinutes != 60 || snap.AutoHeals != 2 || snap.FastFixHits != 1 || snap.SharedCLISavedCalls != 2 || snap.DLPInterceptions != 9 {
		t.Fatalf("unexpected stats snapshot: %+v", snap)
	}

	// Verify persistence across restarts within the same week.
	reloaded := NewValueStatsTracker(statsPath)
	reloaded.nowFn = func() time.Time { return clock }
	snap2 := reloaded.Snapshot()
	if snap2.GuardMinutes != 60 || snap2.AutoHeals != 2 || snap2.DLPInterceptions != 9 {
		t.Fatalf("expected persisted stats to survive reload, got %+v", snap2)
	}

	// Advance clock to next ISO week -> rollover resets current & archives previous.
	clock = nextWeekClock
	reloaded.AddGuardMinutes(10)
	snapNext := reloaded.Snapshot()
	if snapNext.WeekKey != nextWeek {
		t.Fatalf("expected WeekKey %s after rollover, got %q", nextWeek, snapNext.WeekKey)
	}
	if snapNext.GuardMinutes != 10 || snapNext.AutoHeals != 0 || snapNext.DLPInterceptions != 0 {
		t.Fatalf("expected rolled-over counters reset, got %+v", snapNext)
	}
	prev := reloaded.PreviousWeekSnapshot()
	if prev == nil || prev.WeekKey != curWeek || prev.GuardMinutes != 60 {
		t.Fatalf("expected previous week %s archived with GuardMinutes=60, got %+v", curWeek, prev)
	}
}

func TestStage3ProfileRoam(t *testing.T) {
	tmpDir := t.TempDir()
	distiller := NewFixDistiller(filepath.Join(tmpDir, "src_rules.json"))
	_, _ = distiller.DistillFromResult(
		AutopilotEnvSnapshot{Scene: SceneCompanyCairnLAN, SystemProxyConflict: true, EnvConsistent: true},
		AutopilotDiagResult{
			FixedCount:      1,
			RemainingIssues: 0,
			ExecutedActions: []AutopilotRepairAction{{Key: "clear_system_proxy", Applied: true, OK: true}},
		},
	)

	roamMgr := NewProfileRoamManager(distiller)
	srcSettings := HelperSettings{
		TargetRegion:                "JP",
		ComputeShareScope:           ComputeShareScopeTeamShared,
		PreferredComputeEngine:      "claude-cli",
		ComputeGatewayToken:         "sk-cairn-supersecret000111222",
		ComputeGatewayDisableTools:  true,
		ComputeGatewaySessionCache:  true,
		ComputeGatewayKeepAwake:     false,
		PreflightGuardEnabled:       true,
		ProcessTelemetryEnabled:     true,
		AutoPurityPatrolEnabled:     true,
		RoamingAutoTunnelEnabled:    true,
		RoamingTunMode:              true,
		RoamingSplitMode:            RoamingSplitModeAIFocus,
		RoamingFailClosedEnabled:    true,
		DesktopWorkspaces:           []string{`C:\Users\alice\Desktop`, `C:\Users\alice\Documents`},
		AIPoolHostFirstEnabled:      boolPtrVal(true),
		AIPoolDailyShareSoftLimit:   50,
		AIPoolFastTierProtectStrong: boolPtrVal(true),
		LocalDLPEnabled:             boolPtrVal(true),
		LocalDLPAlwaysMaskSecrets:   boolPtrVal(true),
		LocalDLPMaskPII:             boolPtrVal(true),
		LocalDLPMaskUserPaths:       boolPtrVal(true),
	}
	srcHotkey := HotkeyConfig{Enabled: true, Combo: "Ctrl+Alt+K"}
	srcRecipes := []RoamRecipeRef{{ID: "rec-1", Name: "晨间网络巡检", Schema: DesktopSkillSchemaV1}}

	// 1. Export must pass strict pure-white validation and contain zero secrets or raw paths.
	raw, err := roamMgr.ExportJSON(srcSettings, srcHotkey, srcRecipes)
	if err != nil {
		t.Fatalf("ExportJSON failed: %v", err)
	}
	if err := ValidateRoamBundlePure(raw); err != nil {
		t.Fatalf("exported bundle failed pure check: %v", err)
	}
	rawStr := string(raw)
	if strings.Contains(rawStr, "sk-cairn-") || strings.Contains(rawStr, "alice") || strings.Contains(rawStr, `C:\`) {
		t.Fatalf("exported bundle leaked secret or raw path: %s", rawStr)
	}

	// 2. ValidateRoamBundlePure MUST reject secrets, credential keys, and bare absolute paths.
	badPayloads := []struct {
		name string
		body string
	}{
		{"api_key_prefix", `{"schema":"cairn.profile.roam/v1","personal_recipes":[{"id":"1","name":"sk-live1234567890"}]}`},
		{"win_abs_path", `{"schema":"cairn.profile.roam/v1","workspace_templates":["C:\\Users\\alice\\work"]}`},
		{"mac_abs_path", `{"schema":"cairn.profile.roam/v1","workspace_templates":["/Users/alice/work"]}`},
		{"linux_abs_path", `{"schema":"cairn.profile.roam/v1","workspace_templates":["/home/bob/work"]}`},
		{"mcp_token_field", `{"schema":"cairn.profile.roam/v1","mcp_token":"abc"}`},
		{"bearer_token", `{"schema":"cairn.profile.roam/v1","personal_recipes":[{"id":"1","name":"Bearer abcdef1234567890"}]}`},
		{"wrong_schema", `{"schema":"other.schema/v1"}`},
	}
	for _, tc := range badPayloads {
		if err := ValidateRoamBundlePure([]byte(tc.body)); err == nil {
			t.Fatalf("ValidateRoamBundlePure(%s) expected error, got nil", tc.name)
		}
	}

	// 3. Round-trip import on a fresh device restores preferences & distilled rules while preserving local token.
	dstDistiller := NewFixDistiller(filepath.Join(tmpDir, "dst_rules.json"))
	dstRoam := NewProfileRoamManager(dstDistiller)
	localSettings := HelperSettings{
		TargetRegion:        "US",
		ComputeGatewayToken: "sk-cairn-local-device-token",
		DesktopWorkspaces:   []string{`D:\Work\Local`},
	}
	merged, importedHotkey, bundle, err := dstRoam.ImportJSON(raw, localSettings)
	if err != nil {
		t.Fatalf("ImportJSON failed: %v", err)
	}
	if merged.TargetRegion != "JP" || merged.PreferredComputeEngine != "claude-cli" || merged.AIPoolDailyShareSoftLimit != 50 {
		t.Fatalf("expected preferences restored from roam bundle, got %+v", merged)
	}
	if merged.ComputeGatewayToken != "sk-cairn-local-device-token" {
		t.Fatalf("local gateway token must never be clobbered during import")
	}
	if importedHotkey.Combo != "Ctrl+Alt+K" || !importedHotkey.Enabled {
		t.Fatalf("expected hotkey restored to Ctrl+Alt+K, got %+v", importedHotkey)
	}
	if len(bundle.WorkspaceTemplates) != 2 || bundle.WorkspaceTemplates[0] != "desktop" || bundle.WorkspaceTemplates[1] != "documents" {
		t.Fatalf("expected logical workspace aliases [desktop documents], got %v", bundle.WorkspaceTemplates)
	}
	if len(dstDistiller.ListRules()) != 1 {
		t.Fatalf("expected 1 distilled rule imported on destination device, got %d", len(dstDistiller.ListRules()))
	}

	// 4. Router backup & restore HTTP endpoint round-trip.
	var stored []byte
	var srvMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer router-tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == roamRouterBackupPath:
			b, _ := io.ReadAll(r.Body)
			srvMu.Lock()
			stored = b
			srvMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == roamRouterRestorePath:
			srvMu.Lock()
			b := stored
			srvMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(b)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var exportBundle RoamProfileBundle
	if err := json.Unmarshal(raw, &exportBundle); err != nil {
		t.Fatalf("unmarshal exported bundle failed: %v", err)
	}
	if err := roamMgr.BackupToRouter(context.Background(), srv.URL, "router-tok-1", exportBundle); err != nil {
		t.Fatalf("BackupToRouter failed: %v", err)
	}
	restoredBundle, _, err := dstRoam.RestoreFromRouter(context.Background(), srv.URL, "router-tok-1")
	if err != nil {
		t.Fatalf("RestoreFromRouter failed: %v", err)
	}
	if restoredBundle.Schema != RoamProfileSchemaV1 || restoredBundle.GuardPrefs.TargetRegion != "JP" {
		t.Fatalf("unexpected restored bundle from router: %+v", restoredBundle)
	}
}
