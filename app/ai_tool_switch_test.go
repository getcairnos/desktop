package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func setupIsolatedToolSwitchEnv(t *testing.T) (*LocalAIFacadeServer, *AIToolSwitchManager, string, string) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"cairn-auto"}]}`))
	}))
	t.Cleanup(upstream.Close)

	facade := NewLocalAIFacadeServer(0, LocalAIFacadeResolvers{
		GetLANBaseURL: func() string { return upstream.URL },
		GetAuthToken:  func() string { return "router-test-token" },
	})
	if err := facade.StartOnPort(0); err != nil {
		t.Fatalf("start test facade: %v", err)
	}
	t.Cleanup(facade.Stop)
	facade.ProbeNow(context.Background())

	homeDir := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "tool-switches")

	mgr := NewAIToolSwitchManager(
		func() *LocalAIFacadeServer { return facade },
		func() string { return "router-test-token" },
	)
	mgr.homeDirFn = func() string { return homeDir }
	mgr.stateDirFn = func() string { return stateDir }
	mgr.exePathFn = func() string { return filepath.Join(homeDir, "CairnHelper.exe") }
	return facade, mgr, homeDir, stateDir
}

func TestAIToolSwitch_ClaudeDualModeAndSnapshotAntiOverwrite(t *testing.T) {
	facade, mgr, homeDir, _ := setupIsolatedToolSwitchEnv(t)

	// Prepare an existing official ~/.claude/settings.json with custom keys
	claudeDir := filepath.Join(homeDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	origContent := `{
  "model": "claude-sonnet-4-5",
  "permissions": {
    "allow": ["Read"]
  },
  "env": {
    "CUSTOM_KEEP": "keep-me",
    "ANTHROPIC_BASE_URL": "https://api.anthropic.com"
  }
}
`
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(origContent), 0o600); err != nil {
		t.Fatalf("write original settings.json: %v", err)
	}

	// Initial state should be official
	ov0 := mgr.GetOverview()
	if ov0.Claude.Mode != ClaudeSwitchModeOfficial {
		t.Fatalf("expected official initially, got %s", ov0.Claude.Mode)
	}

	// 1. Switch to cairn_bus
	res1 := mgr.SwitchClaudeMode(context.Background(), ClaudeModeSwitchRequest{
		Mode:   ClaudeSwitchModeCairnBus,
		APIKey: "ck-first-key",
	})
	if !res1.OK || res1.Status.Mode != ClaudeSwitchModeCairnBus {
		t.Fatalf("switch to cairn_bus failed: %+v", res1)
	}
	if res1.Probe == nil || !res1.Probe.OK {
		t.Fatalf("expected probe OK, got %+v", res1.Probe)
	}
	if res1.Receipt.TargetPath != settingsPath || res1.Receipt.SnapshotID == "" || !res1.Receipt.CanRollback {
		t.Fatalf("unexpected receipt: %+v", res1.Receipt)
	}
	firstSnapID := res1.Receipt.SnapshotID

	// Verify merged JSON preserved user keys
	parsed, err := readJSONObjectFile(settingsPath)
	if err != nil {
		t.Fatalf("read switched settings.json: %v", err)
	}
	if parsed["model"] != "claude-sonnet-4-5" {
		t.Fatalf("lost user model key: %+v", parsed)
	}
	envMap := parsed["env"].(map[string]any)
	if envMap["CUSTOM_KEEP"] != "keep-me" {
		t.Fatalf("lost user env.CUSTOM_KEEP: %+v", envMap)
	}
	if envMap["ANTHROPIC_BASE_URL"] != facade.BaseURL() {
		t.Fatalf("expected ANTHROPIC_BASE_URL=%s, got %v", facade.BaseURL(), envMap["ANTHROPIC_BASE_URL"])
	}
	if envMap["ANTHROPIC_AUTH_TOKEN"] != "ck-first-key" || envMap["ANTHROPIC_API_KEY"] != "ck-first-key" {
		t.Fatalf("unexpected token fields: %+v", envMap)
	}

	// 2. Re-save while ALREADY in cairn_bus mode -> MUST NOT overwrite original official baseline snapshot!
	res2 := mgr.SwitchClaudeMode(context.Background(), ClaudeModeSwitchRequest{
		Mode:   ClaudeSwitchModeCairnBus,
		APIKey: "ck-second-key",
	})
	if !res2.OK || res2.Receipt.SnapshotID != firstSnapID {
		t.Fatalf("baseline snapshot was overwritten! first=%q second=%q res=%+v", firstSnapID, res2.Receipt.SnapshotID, res2)
	}

	// 3. Restore to official -> must restore exact original bytes!
	res3 := mgr.RestoreClaudeConfig(context.Background())
	if !res3.OK || res3.Status.Mode != ClaudeSwitchModeOfficial || !res3.Receipt.RolledBack {
		t.Fatalf("restore failed: %+v", res3)
	}
	restoredRaw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read restored settings.json: %v", err)
	}
	if string(restoredRaw) != origContent {
		t.Fatalf("restored content mismatch:\ngot:\n%s\nwant:\n%s", string(restoredRaw), origContent)
	}
}

func TestAIToolSwitch_ClaudeNonExistentInitialAndCorruptProtection(t *testing.T) {
	_, mgr, homeDir, _ := setupIsolatedToolSwitchEnv(t)
	settingsPath := filepath.Join(homeDir, ".claude", "settings.json")

	// Switch when settings.json does not exist -> creates it; restore removes it!
	res := mgr.SwitchClaudeMode(context.Background(), ClaudeModeSwitchRequest{Mode: ClaudeSwitchModeCairnBus})
	if !res.OK || !fileExists(settingsPath) {
		t.Fatalf("expected settings.json created: %+v", res)
	}
	rest := mgr.RestoreClaudeConfig(context.Background())
	if !rest.OK || fileExists(settingsPath) {
		t.Fatalf("expected newly created settings.json removed on restore: %+v", rest)
	}

	// Corrupt JSON protection: must abort cleanly without overwriting
	_ = os.MkdirAll(filepath.Dir(settingsPath), 0o755)
	corrupt := "{ broken json"
	_ = os.WriteFile(settingsPath, []byte(corrupt), 0o600)
	badRes := mgr.SwitchClaudeMode(context.Background(), ClaudeModeSwitchRequest{Mode: ClaudeSwitchModeCairnBus})
	if badRes.OK {
		t.Fatalf("expected error on corrupt JSON")
	}
	afterRaw, _ := os.ReadFile(settingsPath)
	if string(afterRaw) != corrupt {
		t.Fatalf("corrupt file was modified")
	}

	// Already in cairn_bus mode without prior baseline snapshot -> re-saving must NOT create a bogus cairn_bus baseline!
	facadeURL := mgr.resolveFacadeBaseURL()
	manualBusCfg := `{"env":{"ANTHROPIC_BASE_URL":"` + facadeURL + `","ANTHROPIC_AUTH_TOKEN":"manual-tok"},"model":"opus"}` + "\n"
	_ = os.WriteFile(settingsPath, []byte(manualBusCfg), 0o600)
	reSave := mgr.SwitchClaudeMode(context.Background(), ClaudeModeSwitchRequest{Mode: ClaudeSwitchModeCairnBus, APIKey: "updated-tok"})
	if !reSave.OK {
		t.Fatalf("re-save in cairn_bus mode failed: %+v", reSave)
	}
	if _, hasBaseline := mgr.readBaselineMeta("claude", "settings"); hasBaseline {
		t.Fatalf("expected NO baseline snapshot created when already in cairn_bus mode")
	}
	// Single restore must strip facade keys and return to official immediately
	singleRest := mgr.RestoreClaudeConfig(context.Background())
	if !singleRest.OK || singleRest.Status.Mode != ClaudeSwitchModeOfficial {
		t.Fatalf("expected single restore to return official mode, got %+v", singleRest)
	}
}

func TestAIToolSwitch_WorkBuddyAtomicAbortOnCorruptModels(t *testing.T) {
	_, mgr, homeDir, _ := setupIsolatedToolSwitchEnv(t)
	wbDir := filepath.Join(homeDir, ".workbuddy")
	_ = os.MkdirAll(wbDir, 0o755)
	mcpPath := filepath.Join(wbDir, "mcp.json")
	modelsPath := filepath.Join(wbDir, "models.json")
	origMcp := `{"mcpServers":{"keep":{"command":"node"}}}` + "\n"
	_ = os.WriteFile(mcpPath, []byte(origMcp), 0o600)
	_ = os.WriteFile(modelsPath, []byte("{corrupt-models"), 0o600)

	res := mgr.ConnectWorkBuddy(context.Background(), WorkBuddyConnectRequest{})
	if res.OK {
		t.Fatalf("expected ConnectWorkBuddy to fail on corrupt models.json")
	}
	gotMcp, _ := os.ReadFile(mcpPath)
	if string(gotMcp) != origMcp {
		t.Fatalf("mcp.json was partially mutated despite models.json validation error:\ngot:\n%s", string(gotMcp))
	}
	if _, hasMeta := mgr.readBaselineMeta("workbuddy", "mcp"); hasMeta {
		t.Fatalf("expected no baseline snapshot created on pre-validation failure")
	}
}

func TestAIToolSwitch_WorkBuddyConnectAndRestore(t *testing.T) {
	facade, mgr, homeDir, _ := setupIsolatedToolSwitchEnv(t)

	wbDir := filepath.Join(homeDir, ".workbuddy")
	if err := os.MkdirAll(wbDir, 0o755); err != nil {
		t.Fatalf("mkdir .workbuddy: %v", err)
	}
	origMcp := `{
  "mcpServers": {
    "my-existing-mcp": {
      "command": "node",
      "args": ["server.js"]
    }
  }
}
`
	origModels := `[
  {
    "id": "my-custom-model",
    "name": "My Custom Model",
    "url": "https://example.com/v1/chat/completions",
    "apiKey": "sk-custom"
  }
]
`
	mcpPath := filepath.Join(wbDir, "mcp.json")
	modelsPath := filepath.Join(wbDir, "models.json")
	_ = os.WriteFile(mcpPath, []byte(origMcp), 0o600)
	_ = os.WriteFile(modelsPath, []byte(origModels), 0o600)

	// 1. Connect WorkBuddy
	conn1 := mgr.ConnectWorkBuddy(context.Background(), WorkBuddyConnectRequest{APIKey: "ck-wb-1"})
	if !conn1.OK || !conn1.Status.Connected || !conn1.Status.McpConnected || !conn1.Status.ModelsConnected {
		t.Fatalf("ConnectWorkBuddy failed: %+v", conn1)
	}
	if conn1.Probe == nil || !conn1.Probe.OK {
		t.Fatalf("expected probe OK, got %+v", conn1.Probe)
	}
	firstSnap := conn1.Receipt.SnapshotID

	// Verify existing MCP server & custom model preserved + facade model injected
	mcpObj, err := readJSONObjectFile(mcpPath)
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}
	servers := mcpObj["mcpServers"].(map[string]any)
	if _, ok := servers["my-existing-mcp"]; !ok {
		t.Fatalf("existing mcp server was lost: %+v", servers)
	}
	if _, ok := servers[WorkBuddyDesktopMcpServerName]; !ok {
		t.Fatalf("cairn-desktop mcp server missing: %+v", servers)
	}
	modelsArr, err := readWorkBuddyModelsArray(modelsPath)
	if err != nil || len(modelsArr) != 2 {
		t.Fatalf("expected 2 models (custom + facade), got %d err=%v", len(modelsArr), err)
	}
	foundFacade := false
	for _, m := range modelsArr {
		if m["url"] == facade.BaseURL()+"/v1/chat/completions" {
			foundFacade = true
		}
	}
	if !foundFacade {
		t.Fatalf("facade provider entry not found in models.json: %+v", modelsArr)
	}

	// 2. Connect again -> anti-overwrite baseline snapshot must stay intact
	conn2 := mgr.ConnectWorkBuddy(context.Background(), WorkBuddyConnectRequest{APIKey: "ck-wb-2"})
	if !conn2.OK || conn2.Receipt.SnapshotID != firstSnap {
		t.Fatalf("workbuddy baseline snapshot overwritten: first=%q second=%q", firstSnap, conn2.Receipt.SnapshotID)
	}

	// 3. Restore -> both mcp.json and models.json must match exact original bytes
	rest := mgr.RestoreWorkBuddy(context.Background())
	if !rest.OK || rest.Status.Connected || !rest.Receipt.RolledBack {
		t.Fatalf("RestoreWorkBuddy failed: %+v", rest)
	}
	gotMcp, _ := os.ReadFile(mcpPath)
	gotModels, _ := os.ReadFile(modelsPath)
	if string(gotMcp) != origMcp {
		t.Fatalf("mcp.json not restored exactly:\ngot:\n%s\nwant:\n%s", string(gotMcp), origMcp)
	}
	if string(gotModels) != origModels {
		t.Fatalf("models.json not restored exactly:\ngot:\n%s\nwant:\n%s", string(gotModels), origModels)
	}
}

func TestWebPanel_AIFacadeAndToolSwitchHandlers(t *testing.T) {
	facade, mgr, _, _ := setupIsolatedToolSwitchEnv(t)
	app := NewAppController("127.0.0.1", 80)
	app.aiFacade = facade
	app.aiToolSwitch = mgr

	wp, err := StartWebPanelServerOnPort(app, 0)
	if err != nil {
		t.Fatalf("StartWebPanelServerOnPort failed: %v", err)
	}
	defer wp.Close()

	// GET /api/ai-tools-switch/status
	resp, err := http.Get(wp.URL() + "/api/ai-tools-switch/status")
	if err != nil {
		t.Fatalf("GET status failed: %v", err)
	}
	var ov AIToolsSwitchOverview
	_ = json.NewDecoder(resp.Body).Decode(&ov)
	resp.Body.Close()
	if !ov.OK || !ov.Facade.Listening || ov.Claude.Mode != ClaudeSwitchModeOfficial {
		t.Fatalf("unexpected overview: %+v", ov)
	}

	// POST /api/ai-tools-switch/claude/mode with foreign Origin must be rejected (CSRF)
	badReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/ai-tools-switch/claude/mode", bytes.NewBufferString(`{"mode":"cairn_bus"}`))
	badReq.Header.Set("Origin", "https://evil.example.com")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("CSRF test req failed: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", badResp.StatusCode)
	}

	// POST /api/ai-tools-switch/claude/mode with same-origin succeeds
	okReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/ai-tools-switch/claude/mode", bytes.NewBufferString(`{"mode":"cairn_bus"}`))
	okReq.Header.Set("Origin", wp.URL())
	okReq.Header.Set("Content-Type", "application/json")
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("same-origin POST failed: %v", err)
	}
	var swResp ClaudeModeSwitchResponse
	_ = json.NewDecoder(okResp.Body).Decode(&swResp)
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || !swResp.OK || swResp.Status.Mode != ClaudeSwitchModeCairnBus {
		t.Fatalf("unexpected switch response: status=%d body=%+v", okResp.StatusCode, swResp)
	}
}
