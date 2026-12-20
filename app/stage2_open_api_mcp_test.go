package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStage2AppAndPanel(t *testing.T) (*AppController, *WebPanelServer, string) {
	t.Helper()
	tmpDir := t.TempDir()
	settingsPath := filepath.Join(tmpDir, "helper_settings.json")
	snapDir := filepath.Join(tmpDir, "desktop_snapshots")

	app := NewAppController("192.168.101.1", 80)
	t.Cleanup(func() {
		app.Shutdown()
	})
	app.mu.Lock()
	app.settingsPath = settingsPath
	app.computeGwToken = "sk-cairn-test-gw-token-123456"
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "mcp-test-token-abcdef",
	}
	app.mu.Unlock()
	app.snapshotStore = NewSnapshotStore(snapDir, defaultSnapshotMaxEntries, defaultSnapshotMaxTotalBytes)
	app.safetyGuard = NewSafetyGuard(nil)
	app.dlpShield = NewLocalDLPShield(DefaultLocalDLPConfig())
	app.aiPool.SetDLPShield(app.dlpShield)
	app.desktopPrimitives = NewDesktopPrimitivesEngine(app.safetyGuard, app.snapshotStore, app.dlpShield)

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	t.Cleanup(func() {
		wp.Close()
	})
	return app, wp, tmpDir
}

func doPanelReq(t *testing.T, wp *WebPanelServer, method, path string, body any, headers map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:18618"+path, &buf)
	req.Host = "127.0.0.1:18618"
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	} else {
		req.RemoteAddr = "127.0.0.1:54321"
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	wp.server.Handler.ServeHTTP(rec, req)
	return rec
}

func TestDesktopOpenAPIAuthWorkspacesExecuteRollbackAndApprovals(t *testing.T) {
	app, wp, tmpDir := newTestStage2AppAndPanel(t)
	workDir := filepath.Join(tmpDir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workDir: %v", err)
	}

	// 1. Auth gate: reject cross-site Origin
	rec := doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/workspaces",
		map[string]any{"action": "add", "path": workDir},
		map[string]string{"Origin": "https://evil.example.com"}, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Auth gate: reject non-loopback RemoteAddr
	rec = doPanelReq(t, wp, http.MethodGet, "/api/desktop/v1/primitives", nil, nil, "192.168.101.99:55555")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback RemoteAddr, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Auth gate: reject invalid Bearer token
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/workspaces",
		map[string]any{"action": "add", "path": workDir},
		map[string]string{"Authorization": "Bearer wrong-token"}, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid Bearer token, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Auth gate: allow valid Bearer token (creds.McpToken) on loopback
	rec = doPanelReq(t, wp, http.MethodGet, "/api/desktop/v1/primitives", nil,
		map[string]string{"Authorization": "Bearer mcp-test-token-abcdef"}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid Bearer token, got %d: %s", rec.Code, rec.Body.String())
	}
	var primResp struct {
		OK         bool                   `json:"ok"`
		Primitives []DesktopPrimitiveSpec `json:"primitives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &primResp); err != nil || !primResp.OK || len(primResp.Primitives) != 4 {
		t.Fatalf("unexpected primitives response: %s", rec.Body.String())
	}

	// 5. Add workspace via same-origin WebPanel & verify persistence in helper_settings.json
	sameOrigin := map[string]string{"Origin": "http://127.0.0.1:18618"}
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/workspaces",
		map[string]any{"action": "add", "path": workDir}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("add workspace failed: %d %s", rec.Code, rec.Body.String())
	}
	persisted := ReadHelperSettingsAt(app.settingsPath)
	if len(persisted.DesktopWorkspaces) != 1 {
		t.Fatalf("expected 1 persisted desktop workspace, got %v", persisted.DesktopWorkspaces)
	}

	// 6. Yellow-tier write_file + one-click rollback
	targetFile := filepath.Join(workDir, "notes.txt")
	if err := os.WriteFile(targetFile, []byte("original-content"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/execute",
		DesktopPrimitiveRequest{
			Primitive: PrimitiveFSTable,
			Action:    "write_file",
			Args:      map[string]any{"path": targetFile, "content": "updated-content"},
		},
		map[string]string{"Authorization": "Bearer sk-cairn-test-gw-token-123456"}, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("execute write_file failed: %d %s", rec.Code, rec.Body.String())
	}
	var writeResp DesktopPrimitiveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &writeResp); err != nil || !writeResp.OK || writeResp.Receipt == nil || writeResp.Receipt.SnapshotID == "" {
		t.Fatalf("expected OK write_file with snapshot receipt, got: %s", rec.Body.String())
	}
	if got, _ := os.ReadFile(targetFile); string(got) != "updated-content" {
		t.Fatalf("expected updated-content, got %q", string(got))
	}

	// Verify /snapshots lists it and rollback restores original-content
	rec = doPanelReq(t, wp, http.MethodGet, "/api/desktop/v1/snapshots", nil, sameOrigin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), writeResp.Receipt.SnapshotID) {
		t.Fatalf("expected snapshot in /snapshots, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/snapshots/rollback",
		map[string]any{"snapshot_id": writeResp.Receipt.SnapshotID}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("rollback failed: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(targetFile); string(got) != "original-content" {
		t.Fatalf("expected original-content after rollback, got %q", string(got))
	}

	// 7. Red-tier delete_file -> pending_approval -> reject (file stays)
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/execute",
		DesktopPrimitiveRequest{
			Primitive: PrimitiveFSTable,
			Action:    "delete_file",
			Args:      map[string]any{"path": targetFile},
		}, sameOrigin, "")
	var delResp DesktopPrimitiveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &delResp); err != nil || delResp.Status != "pending_approval" || delResp.Approval == nil {
		t.Fatalf("expected pending_approval for delete_file, got: %s", rec.Body.String())
	}
	rec = doPanelReq(t, wp, http.MethodGet, "/api/desktop/v1/approvals", nil, sameOrigin, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), delResp.Approval.ID) {
		t.Fatalf("expected pending approval in /approvals, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/approvals/decide",
		map[string]any{"approval_id": delResp.Approval.ID, "approve": false}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("reject approval failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(targetFile); err != nil {
		t.Fatalf("file should still exist after rejection: %v", err)
	}

	// 8. Red-tier delete_file -> approve (file removed)
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/execute",
		DesktopPrimitiveRequest{
			Primitive: PrimitiveFSTable,
			Action:    "delete_file",
			Args:      map[string]any{"path": targetFile},
		}, sameOrigin, "")
	var delResp2 DesktopPrimitiveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &delResp2)
	if delResp2.Approval == nil {
		t.Fatalf("expected second pending approval, got: %s", rec.Body.String())
	}
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/approvals/decide",
		map[string]any{"approval_id": delResp2.Approval.ID, "approve": true}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve delete failed: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(targetFile); !os.IsNotExist(err) {
		t.Fatalf("file should be deleted after approval, stat err=%v", err)
	}

	// 9. Guard config update + persistence
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/guard/config",
		map[string]any{
			"host_first_enabled":     false,
			"daily_share_soft_limit": 25,
			"dlp_enabled":            false,
		}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("guard config update failed: %d %s", rec.Code, rec.Body.String())
	}
	reloaded := ReadHelperSettingsAt(app.settingsPath)
	if boolOrDefault(reloaded.AIPoolHostFirstEnabled, true) != false ||
		reloaded.AIPoolDailyShareSoftLimit != 25 ||
		boolOrDefault(reloaded.LocalDLPEnabled, true) != false {
		t.Fatalf("guard config not persisted accurately: %+v", reloaded)
	}

	// 10. Remove workspace + persistence
	rec = doPanelReq(t, wp, http.MethodPost, "/api/desktop/v1/workspaces",
		map[string]any{"action": "remove", "path": workDir}, sameOrigin, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("remove workspace failed: %d %s", rec.Code, rec.Body.String())
	}
	reloaded = ReadHelperSettingsAt(app.settingsPath)
	if len(reloaded.DesktopWorkspaces) != 0 {
		t.Fatalf("expected 0 desktop workspaces after remove, got %v", reloaded.DesktopWorkspaces)
	}
}

func TestLocalMCPHTTPAndStdio(t *testing.T) {
	app, wp, tmpDir := newTestStage2AppAndPanel(t)
	workDir := filepath.Join(tmpDir, "mcp-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir mcp-work: %v", err)
	}
	if _, err := app.AddDesktopWorkspace(workDir); err != nil {
		t.Fatalf("AddDesktopWorkspace: %v", err)
	}
	sampleFile := filepath.Join(workDir, "secret_note.txt")
	if err := os.WriteFile(sampleFile, []byte("contact test.user@example.com with sk-1234567890abcdef123456"), 0o644); err != nil {
		t.Fatalf("write sampleFile: %v", err)
	}

	authHdr := map[string]string{"Authorization": "Bearer mcp-test-token-abcdef"}

	// HTTP /mcp/local: initialize
	rec := doPanelReq(t, wp, http.MethodPost, "/mcp/local",
		map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, authHdr, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), localMCPServerName) {
		t.Fatalf("HTTP /mcp/local initialize failed: %d %s", rec.Code, rec.Body.String())
	}

	// HTTP /mcp/local: tools/list
	rec = doPanelReq(t, wp, http.MethodPost, "/mcp/local",
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, authHdr, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "desktop_fs_table") || !strings.Contains(rec.Body.String(), "desktop_rollback_snapshot") {
		t.Fatalf("HTTP /mcp/local tools/list failed: %d %s", rec.Code, rec.Body.String())
	}

	// HTTP /mcp/local: tools/call desktop_fs_table read_file (verify DLP redacts API key & email)
	rec = doPanelReq(t, wp, http.MethodPost, "/mcp/local",
		map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name": "desktop_fs_table",
				"arguments": map[string]any{
					"action": "read_file",
					"path":   sampleFile,
				},
			},
		}, authHdr, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP /mcp/local tools/call failed: %d %s", rec.Code, rec.Body.String())
	}
	bodyStr := rec.Body.String()
	if strings.Contains(bodyStr, "sk-1234567890abcdef123456") || strings.Contains(bodyStr, "test.user@example.com") {
		t.Fatalf("expected DLP redaction in MCP read_file output, got: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, "{{DLP_") {
		t.Fatalf("expected DLP placeholder in MCP output, got: %s", bodyStr)
	}

	// Stdio mode: runLocalMcpStdioAt reading persisted HelperSettings
	stdioInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":10,"method":"initialize"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"desktop_list_workspaces","arguments":{}}}`,
	}, "\n") + "\n"

	var outBuf bytes.Buffer
	exitCode := runLocalMcpStdioAt(context.Background(), strings.NewReader(stdioInput), &outBuf, app.settingsPath)
	if exitCode != 0 {
		t.Fatalf("runLocalMcpStdioAt exited with %d", exitCode)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC response lines (notification omitted), got %d: %s", len(lines), outBuf.String())
	}
	for i, ln := range lines {
		var msg localMCPResponse
		if err := json.Unmarshal([]byte(ln), &msg); err != nil {
			t.Fatalf("line %d is not valid JSON-RPC: %v (%s)", i, err, ln)
		}
		if msg.Error != nil {
			t.Fatalf("line %d returned unexpected error: %+v", i, msg.Error)
		}
	}
	if !strings.Contains(lines[2], "workspaces") {
		t.Fatalf("expected workspaces in stdio desktop_list_workspaces result, got: %s", lines[2])
	}
}

func TestToolBusSentinelDesktopFSTableDispatch(t *testing.T) {
	app, _, tmpDir := newTestStage2AppAndPanel(t)
	workDir := filepath.Join(tmpDir, "bus-work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir bus-work: %v", err)
	}
	if _, err := app.AddDesktopWorkspace(workDir); err != nil {
		t.Fatalf("AddDesktopWorkspace: %v", err)
	}

	// Verify GetToolBusDefinitions includes all 4 desktop tools
	defs := GetToolBusDefinitions()
	found := map[string]bool{}
	for _, d := range defs {
		found[d.Name] = true
	}
	for _, want := range []string{"desktop_fs_table", "desktop_tool_exec", "desktop_synergy", "desktop_recipe_run"} {
		if !found[want] {
			t.Fatalf("missing ToolBus definition: %s", want)
		}
	}

	// Yellow write_file returns WhiteBoxActionReceipt
	fPath := filepath.Join(workDir, "bus_demo.txt")
	res := app.dispatchBusTool(context.Background(), "desktop_fs_table", map[string]any{
		"action":  "write_file",
		"path":    fPath,
		"content": "hello-from-bus",
	}, "192.168.101.1", 80)
	if !res.OK {
		t.Fatalf("expected ToolBus write_file OK, got err=%s", res.Error)
	}
	primResp, ok := res.Result.(DesktopPrimitiveResponse)
	if !ok || primResp.Receipt == nil || primResp.Receipt.SnapshotID == "" {
		t.Fatalf("expected WhiteBoxActionReceipt with snapshot_id, got: %#v", res.Result)
	}

	// Red delete_file returns pending_approval
	delRes := app.dispatchBusTool(context.Background(), "desktop_fs_table", map[string]any{
		"action": "delete_file",
		"path":   fPath,
	}, "192.168.101.1", 80)
	if !delRes.OK {
		t.Fatalf("expected ToolBus pending_approval to report OK=true, got err=%s", delRes.Error)
	}
	delPrim, ok := delRes.Result.(DesktopPrimitiveResponse)
	if !ok || delPrim.Status != "pending_approval" || delPrim.Approval == nil {
		t.Fatalf("expected pending_approval response, got: %#v", delRes.Result)
	}
}
