package main

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestStage3ExtTrustBridge_OfficialOriginFlow(t *testing.T) {
	var (
		mu             sync.Mutex
		routerAuthHdr  string
		routerReqBody  map[string]any
		pendingNotified ExtTrustApproval
	)

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/pairing/inherit-ext" {
			mu.Lock()
			routerAuthHdr = r.Header.Get("Authorization")
			_ = json.NewDecoder(r.Body).Decode(&routerReqBody)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":          true,
				"ext_token":   "ext-tok-scoped-998877",
				"router_ip":   "192.168.103.1",
				"router_port": 80,
				"expires_at":  "2027-01-01T00:00:00Z",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("192.168.103.1", 80)
	rc.BaseURL = routerSrv.URL

	app := &AppController{}
	wp := &WebPanelServer{app: app}

	bridge := NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		return rc, "host-mcp-token-abc", "192.168.103.1", 80, nil
	})
	bridge.SetOnPendingNotify(func(a ExtTrustApproval) {
		mu.Lock()
		pendingNotified = a
		mu.Unlock()
	})
	SetExtTrustBridge(app, bridge)
	defer SetExtTrustBridge(app, nil)

	// Step 1: Extension initiates trust inheritance from loopback with exact official origin.
	reqBody := bytes.NewBufferString(`{"source_label":"Chrome 扩展","extension_version":"1.8.0"}`)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/ext/inherit-trust", reqBody)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	rec := httptest.NewRecorder()
	wp.handleExtInheritTrust(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d: %s", rec.Code, rec.Body.String())
	}
	var createResp struct {
		OK        bool   `json:"ok"`
		Status    string `json:"status"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("decode createResp: %v", err)
	}
	if !createResp.OK || createResp.Status != "pending_approval" || createResp.RequestID == "" {
		t.Fatalf("unexpected createResp: %+v", createResp)
	}
	mu.Lock()
	notifiedID := pendingNotified.RequestID
	mu.Unlock()
	if notifiedID != createResp.RequestID {
		t.Fatalf("expected onPendingNotify for %s, got %s", createResp.RequestID, notifiedID)
	}

	// Step 2: Local panel lists pending approvals.
	pendReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/ext/trust/pending", nil)
	pendReq.RemoteAddr = "127.0.0.1:54322"
	pendReq.Host = "127.0.0.1:18618"
	pendReq.Header.Set("Origin", "http://127.0.0.1:18618")
	pendRec := httptest.NewRecorder()
	wp.handleExtTrustPending(pendRec, pendReq)
	if pendRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on pending list, got %d: %s", pendRec.Code, pendRec.Body.String())
	}

	// Step 3: User approves in local control panel -> calls router /api/pairing/inherit-ext.
	decBody := bytes.NewBufferString(`{"request_id":"` + createResp.RequestID + `","approve":true}`)
	decReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/ext/trust/decide", decBody)
	decReq.RemoteAddr = "127.0.0.1:54323"
	decReq.Host = "127.0.0.1:18618"
	decReq.Header.Set("Origin", "http://127.0.0.1:18618")
	decRec := httptest.NewRecorder()
	wp.handleExtTrustDecide(decRec, decReq)
	if decRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on decide, got %d: %s", decRec.Code, decRec.Body.String())
	}

	mu.Lock()
	authGot := routerAuthHdr
	mu.Unlock()
	if authGot != "Bearer host-mcp-token-abc" {
		t.Fatalf("expected router Bearer auth, got %q", authGot)
	}

	// Step 4: Extension polls GET /api/ext/inherit-trust?request_id=... -> receives one-time X-Ext-Token.
	claimReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/ext/inherit-trust?request_id="+createResp.RequestID, nil)
	claimReq.RemoteAddr = "127.0.0.1:54324"
	claimReq.Host = "127.0.0.1:18618"
	claimReq.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	claimRec := httptest.NewRecorder()
	wp.handleExtInheritTrust(claimRec, claimReq)
	if claimRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on first claim, got %d: %s", claimRec.Code, claimRec.Body.String())
	}
	var claimResp struct {
		OK         bool   `json:"ok"`
		Status     string `json:"status"`
		ExtToken   string `json:"ext_token"`
		RouterIP   string `json:"router_ip"`
		RouterPort int    `json:"router_port"`
	}
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil {
		t.Fatalf("decode claimResp: %v", err)
	}
	if !claimResp.OK || claimResp.ExtToken != "ext-tok-scoped-998877" || claimResp.RouterIP != "192.168.103.1" || claimResp.RouterPort != 80 {
		t.Fatalf("unexpected claimResp: %+v", claimResp)
	}

	// Replay pickup must fail (token destroyed from memory immediately after first claim).
	replayReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/ext/inherit-trust?request_id="+createResp.RequestID, nil)
	replayReq.RemoteAddr = "127.0.0.1:54325"
	replayReq.Host = "127.0.0.1:18618"
	replayReq.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	replayRec := httptest.NewRecorder()
	wp.handleExtInheritTrust(replayRec, replayReq)
	if replayRec.Code != http.StatusGone {
		t.Fatalf("expected 410 Gone on replay claim, got %d: %s", replayRec.Code, replayRec.Body.String())
	}

	// Verify 2-minute TTL expiration.
	now := time.Now().UTC()
	bridge.SetNowFunc(func() time.Time { return now })
	expReq := bridge.CreateRequest(ExtTrustRequest{SourceLabel: "ExpiryTest"})
	bridge.SetNowFunc(func() time.Time { return now.Add(3 * time.Minute) })
	if _, _, err := bridge.ClaimResult(expReq.RequestID); err == nil {
		t.Fatal("expected expired trust request to fail ClaimResult")
	}
}

func TestStage3ExtTrustBridge_RejectUnauthorizedOriginsAndNonLoopback(t *testing.T) {
	wp := &WebPanelServer{app: &AppController{}}

	cases := []struct {
		name       string
		remoteAddr string
		host       string
		origin     string
	}{
		{
			name:       "web_page_origin",
			remoteAddr: "127.0.0.1:12345",
			host:       "127.0.0.1:18618",
			origin:     "https://evil.example.com",
		},
		{
			name:       "forged_extension_id",
			remoteAddr: "127.0.0.1:12345",
			host:       "127.0.0.1:18618",
			origin:     "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		{
			name:       "subpath_bypass",
			remoteAddr: "127.0.0.1:12345",
			host:       "127.0.0.1:18618",
			origin:     OfficialBrowserExtensionOrigin + "/popup.html",
		},
		{
			name:       "uppercase_variant",
			remoteAddr: "127.0.0.1:12345",
			host:       "127.0.0.1:18618",
			origin:     strings.ToUpper(OfficialBrowserExtensionOrigin),
		},
		{
			name:       "missing_origin",
			remoteAddr: "127.0.0.1:12345",
			host:       "127.0.0.1:18618",
			origin:     "",
		},
		{
			name:       "non_loopback_ip",
			remoteAddr: "192.168.101.88:54321",
			host:       "127.0.0.1:18618",
			origin:     OfficialBrowserExtensionOrigin,
		},
		{
			name:       "dns_rebinding_host",
			remoteAddr: "127.0.0.1:12345",
			host:       "attacker.local:18618",
			origin:     OfficialBrowserExtensionOrigin,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/ext/inherit-trust", bytes.NewBufferString(`{}`))
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			rec := httptest.NewRecorder()
			wp.handleExtInheritTrust(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s: expected 403 Forbidden, got %d: %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestStage3HandoffReceiver_LocalLargePayloadAndLightweightReceipt(t *testing.T) {
	wsDir := t.TempDir()
	snapDir := t.TempDir()
	guard := NewSafetyGuard([]string{wsDir})
	snaps := NewSnapshotStore(snapDir, 20, 5*1024*1024)
	dlp := NewLocalDLPShield(DefaultLocalDLPConfig())
	engine := NewDesktopPrimitivesEngine(guard, snaps, dlp)

	var (
		mu               sync.Mutex
		routerReceiptRaw string
		routerReceipt    HandoffReceipt
	)
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/handoff/receipts" {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			routerReceiptRaw = string(b)
			_ = json.Unmarshal(b, &routerReceipt)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("192.168.103.1", 80)
	rc.BaseURL = routerSrv.URL

	app := &AppController{
		desktopPrimitives: engine,
		computeGwToken:    "local-bearer-secret-xyz",
	}
	wp := &WebPanelServer{app: app}
	hr := NewHandoffReceiver(engine, func() (*RouterClient, string, error) {
		return rc, "host-mcp-token-abc", nil
	})
	SetHandoffReceiver(app, hr)
	defer SetHandoffReceiver(app, nil)

	// Build a >256 KiB payload (300 KiB) with a unique sentinel marker that must NOT leak to router.
	sentinel := "LARGE_PAYLOAD_SENTINEL_DO_NOT_UPLOAD_"
	largePayload := sentinel + strings.Repeat("row,100,ok\n", 28000)
	if len(largePayload) <= HandoffLocalPayloadThresholdBytes {
		t.Fatalf("expected payload > %d bytes, got %d", HandoffLocalPayloadThresholdBytes, len(largePayload))
	}

	targetFile := filepath.Join(wsDir, "large_handoff.csv")
	task := HandoffTask{
		TaskID:     "task-local-large-1",
		RunnerMode: RunnerModeDesktopPrimitive,
		Primitive:  PrimitiveFSTable,
		Action:     "write_file",
		Args:       map[string]any{"path": targetFile},
		Payload:    largePayload,
	}
	bodyBytes, _ := json.Marshal(task)

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/handoff/local", bytes.NewReader(bodyBytes))
	req.RemoteAddr = "127.0.0.1:55501"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	rec := httptest.NewRecorder()
	wp.handleHandoffLocal(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for local large handoff, got %d: %s", rec.Code, rec.Body.String())
	}

	written, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("expected target file written: %v", err)
	}
	if len(written) != len(largePayload) {
		t.Fatalf("expected %d bytes written, got %d", len(largePayload), len(written))
	}

	mu.Lock()
	gotRaw := routerReceiptRaw
	gotRec := routerReceipt
	mu.Unlock()
	if gotRec.TaskID != "task-local-large-1" || gotRec.Status != handoffStatusCompleted {
		t.Fatalf("unexpected router receipt: %+v", gotRec)
	}
	if gotRec.PayloadBytes != len(largePayload) {
		t.Fatalf("expected payload_bytes=%d, got %d", len(largePayload), gotRec.PayloadBytes)
	}
	if strings.Contains(gotRaw, sentinel) || len(gotRaw) > 8192 {
		t.Fatalf("router receipt leaked large payload content (len=%d)", len(gotRaw))
	}

	// Verify Bearer token auth works without Origin, and rejects invalid Bearer token.
	smallTask := HandoffTask{
		TaskID:     "task-local-bearer-1",
		RunnerMode: RunnerModeDesktopPrimitive,
		Primitive:  PrimitiveFSTable,
		Action:     "list_dir",
		Args:       map[string]any{"path": wsDir},
	}
	sb, _ := json.Marshal(smallTask)

	badTokReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/handoff/local", bytes.NewReader(sb))
	badTokReq.RemoteAddr = "127.0.0.1:55502"
	badTokReq.Host = "127.0.0.1:18618"
	badTokReq.Header.Set("Authorization", "Bearer wrong-token")
	badTokRec := httptest.NewRecorder()
	wp.handleHandoffLocal(badTokRec, badTokReq)
	if badTokRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong bearer token, got %d", badTokRec.Code)
	}

	okTokReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/handoff/local", bytes.NewReader(sb))
	okTokReq.RemoteAddr = "127.0.0.1:55503"
	okTokReq.Host = "127.0.0.1:18618"
	okTokReq.Header.Set("Authorization", "Bearer local-bearer-secret-xyz")
	okTokRec := httptest.NewRecorder()
	wp.handleHandoffLocal(okTokRec, okTokReq)
	if okTokRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid bearer token, got %d: %s", okTokRec.Code, okTokRec.Body.String())
	}
}

func TestStage3HandoffReceiver_RemotePollPendingApprovalAndCrossIPBlock(t *testing.T) {
	wsDir := t.TempDir()
	snapDir := t.TempDir()
	delTarget := filepath.Join(wsDir, "to_delete.txt")
	if err := os.WriteFile(delTarget, []byte("delete me after approval"), 0o600); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	guard := NewSafetyGuard([]string{wsDir})
	snaps := NewSnapshotStore(snapDir, 20, 5*1024*1024)
	dlp := NewLocalDLPShield(DefaultLocalDLPConfig())
	engine := NewDesktopPrimitivesEngine(guard, snaps, dlp)

	var (
		mu      sync.Mutex
		updates []HandoffReceipt
	)
	polledTasks := []HandoffTask{
		{
			TaskID:     "remote-red-delete",
			Source:     "router_poll",
			SourceIP:   "192.168.101.66",
			RunnerMode: RunnerModeDesktopPrimitive,
			Primitive:  PrimitiveFSTable,
			Action:     "delete_file",
			Args:       map[string]any{"path": delTarget},
		},
		{
			TaskID:     "remote-evil-cli",
			Source:     "router_poll",
			SourceIP:   "192.168.101.66",
			RunnerMode: RunnerModeLocalAgentCLI,
			CLIMode:    CLIModeAgenticAction,
		},
		{
			TaskID:     "remote-evil-agentic-mode",
			Source:     "router_poll",
			SourceIP:   "127.0.0.1", // Even if SourceIP claims loopback, router_poll is strictly blocked from agentic_action!
			RunnerMode: RunnerModeDesktopPrimitive,
			CLIMode:    CLIModeAgenticAction,
		},
	}

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/handoff/tasks/poll":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":    true,
				"tasks": polledTasks,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/handoff/tasks/update":
			var u HandoffReceipt
			_ = json.NewDecoder(r.Body).Decode(&u)
			mu.Lock()
			updates = append(updates, u)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("192.168.103.1", 80)
	rc.BaseURL = routerSrv.URL

	cliInvoked := false
	hr := NewHandoffReceiver(engine, func() (*RouterClient, string, error) {
		return rc, "host-mcp-token-abc", nil
	})
	hr.SetLocalCLIFunc(func(ctx context.Context, task HandoffTask) (WhiteBoxActionReceipt, error) {
		cliInvoked = true
		return WhiteBoxActionReceipt{Status: "executed"}, nil
	})

	results, err := hr.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	if cliInvoked {
		t.Fatal("local_agent_cli must NEVER be invoked for router-polled cross-machine tasks")
	}

	// Task 1: Red-tier delete must enter pending_approval.
	if results[0].Status != handoffStatusPendingApproval || results[0].ApprovalID == "" {
		t.Fatalf("expected remote-red-delete pending_approval, got %+v", results[0])
	}
	// Task 2 & 3: Cross-machine / remote-poll attempts to run local_agent_cli or agentic_action must be rejected.
	if results[1].Status != handoffStatusRejected {
		t.Fatalf("expected remote-evil-cli rejected, got %+v", results[1])
	}
	if results[2].Status != handoffStatusRejected {
		t.Fatalf("expected remote-evil-agentic-mode rejected, got %+v", results[2])
	}

	// Local task with non-loopback SourceIP requesting local_agent_cli must also be rejected.
	crossIPLocalRec := hr.ExecuteLocalTask(context.Background(), HandoffTask{
		TaskID:     "cross-ip-local-attempt",
		SourceIP:   "192.168.101.99",
		RunnerMode: RunnerModeLocalAgentCLI,
		CLIMode:    CLIModeAgenticAction,
	}, "127.0.0.1:50000")
	if crossIPLocalRec.Status != handoffStatusRejected {
		t.Fatalf("expected cross-IP local_agent_cli rejected, got %+v", crossIPLocalRec)
	}

	// Local task with untrusted web data requesting local_agent_cli must be rejected.
	untrustedRec := hr.ExecuteLocalTask(context.Background(), HandoffTask{
		TaskID:              "local-untrusted-cli",
		RunnerMode:          RunnerModeLocalAgentCLI,
		CLIMode:             CLIModeAgenticAction,
		HasUntrustedWebData: true,
	}, "127.0.0.1:50001")
	if untrustedRec.Status != handoffStatusRejected {
		t.Fatalf("expected untrusted web data local_agent_cli rejected, got %+v", untrustedRec)
	}

	// Now human approves the Red-tier remote delete -> file deleted & completed reported to router.
	finalRec, err := hr.CompletePendingApproval(context.Background(), results[0].ApprovalID, true)
	if err != nil {
		t.Fatalf("CompletePendingApproval failed: %v", err)
	}
	if finalRec.Status != handoffStatusCompleted {
		t.Fatalf("expected completed after approval, got %+v", finalRec)
	}
	if _, statErr := os.Stat(delTarget); !os.IsNotExist(statErr) {
		t.Fatalf("expected %s to be deleted after approval", delTarget)
	}

	mu.Lock()
	updateCount := len(updates)
	lastUpdate := updates[len(updates)-1]
	mu.Unlock()
	if updateCount < 4 || lastUpdate.TaskID != "remote-red-delete" || lastUpdate.Status != handoffStatusCompleted {
		t.Fatalf("expected final completed update to router, got count=%d last=%+v", updateCount, lastUpdate)
	}
}

func TestStage3CapabilitySync_SanitizeBindAndSecurityGate(t *testing.T) {
	aliceBase := t.TempDir()
	aliceDocs := filepath.Join(aliceBase, "Documents")
	aliceDesk := filepath.Join(aliceBase, "Desktop")
	_ = os.MkdirAll(aliceDocs, 0o700)
	_ = os.MkdirAll(aliceDesk, 0o700)

	recipe := CapabilityRecipe{
		ID:          "rcp-monthly-1",
		Name:        "月度报表汇总",
		Description: "从文档目录读取 CSV 并导出到桌面",
		Target:      CapabilityTargetDesktop,
		Visibility:  CapabilityVisibilityTeam,
		Steps: []map[string]any{
			{
				"id":        "s1",
				"primitive": PrimitiveFSTable,
				"action":    "read_file",
				"args": map[string]any{
					"path": filepath.Join(aliceDocs, "sales", "q1.csv"),
				},
			},
			{
				"id":        "s2",
				"primitive": PrimitiveFSTable,
				"action":    "export_xlsx",
				"args": map[string]any{
					"path": filepath.Join(aliceDesk, "q1_summary.xlsx"),
				},
			},
		},
	}

	sanitized, err := SanitizeRecipeForUpload(recipe, []string{aliceDocs, aliceDesk})
	if err != nil {
		t.Fatalf("SanitizeRecipeForUpload failed: %v", err)
	}
	if sanitized.Schema != CapabilityRecipeSchemaV1 {
		t.Fatalf("expected schema %s, got %s", CapabilityRecipeSchemaV1, sanitized.Schema)
	}
	s1Path := sanitized.Steps[0]["args"].(map[string]any)["path"].(string)
	s2Path := sanitized.Steps[1]["args"].(map[string]any)["path"].(string)
	if s1Path != "{{workspace:documents}}/sales/q1.csv" {
		t.Fatalf("unexpected s1 sanitized path: %q", s1Path)
	}
	if s2Path != "{{workspace:desktop}}/q1_summary.xlsx" {
		t.Fatalf("unexpected s2 sanitized path: %q", s2Path)
	}

	// Colleague Bob binds the sanitized recipe to his own local workspaces.
	bobBase := t.TempDir()
	bobDocs := filepath.Join(bobBase, "Documents")
	bobDesk := filepath.Join(bobBase, "Desktop")
	_ = os.MkdirAll(bobDocs, 0o700)
	_ = os.MkdirAll(bobDesk, 0o700)

	bound, unbound, err := BindRecipeWorkspaces(sanitized, []string{bobDocs, bobDesk})
	if err != nil {
		t.Fatalf("BindRecipeWorkspaces failed: %v", err)
	}
	if len(unbound) != 0 {
		t.Fatalf("expected 0 unbound placeholders, got %v", unbound)
	}
	b1Path := bound.Steps[0]["args"].(map[string]any)["path"].(string)
	b2Path := bound.Steps[1]["args"].(map[string]any)["path"].(string)
	if b1Path != filepath.Join(bobDocs, "sales", "q1.csv") {
		t.Fatalf("unexpected bob s1 bound path: %q", b1Path)
	}
	if b2Path != filepath.Join(bobDesk, "q1_summary.xlsx") {
		t.Fatalf("unexpected bob s2 bound path: %q", b2Path)
	}

	// Colleague Charlie only authorized Documents -> desktop placeholder stays unbound.
	partialBound, partialUnbound, err := BindRecipeWorkspaces(sanitized, []string{bobDocs})
	if err != nil {
		t.Fatalf("partial BindRecipeWorkspaces failed: %v", err)
	}
	if len(partialUnbound) != 1 || partialUnbound[0] != "desktop" {
		t.Fatalf("expected unbound=[desktop], got %v", partialUnbound)
	}
	if partialBound.Steps[1]["args"].(map[string]any)["path"].(string) != "{{workspace:desktop}}/q1_summary.xlsx" {
		t.Fatalf("expected unbound placeholder preserved untouched")
	}

	// Security gate: residual raw absolute path must be rejected.
	badAbsRecipe := CapabilityRecipe{
		Name: "泄露绝对路径",
		Steps: []map[string]any{
			{"args": map[string]any{"path": `E:\UnlistedFolder\secret.csv`}},
		},
	}
	if _, err := SanitizeRecipeForUpload(badAbsRecipe, []string{aliceDocs}); err == nil {
		t.Fatal("expected residual Windows absolute path to be rejected")
	}

	badUnixAbsRecipe := CapabilityRecipe{
		Name: "泄露 Unix 路径",
		Steps: []map[string]any{
			{"args": map[string]any{"path": "/Users/alice/private/keys.txt"}},
		},
	}
	if _, err := SanitizeRecipeForUpload(badUnixAbsRecipe, []string{aliceDocs}); err == nil {
		t.Fatal("expected residual Unix absolute path to be rejected")
	}

	// Security gate: embedded sk- API key must be rejected.
	badSecretRecipe := CapabilityRecipe{
		Name:        "含密钥配方",
		Description: "Authorization token sk-proj-1234567890abcdef",
		Steps:       []map[string]any{{"action": "noop"}},
	}
	if _, err := SanitizeRecipeForUpload(badSecretRecipe, []string{aliceDocs}); err == nil {
		t.Fatal("expected sk- secret in recipe to be rejected")
	}
}

func TestStage3CapabilitySync_RouterCRUDHealthAndSamplesFallback(t *testing.T) {
	var (
		mu             sync.Mutex
		stored         = map[string]CapabilityRecipe{}
		healthReported map[string]any
	)

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/capabilities/recipes":
			var rec CapabilityRecipe
			_ = json.NewDecoder(r.Body).Decode(&rec)
			mu.Lock()
			stored[rec.ID] = rec
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recipe": rec})
		case r.Method == http.MethodGet && r.URL.Path == "/api/capabilities/recipes":
			mu.Lock()
			list := make([]CapabilityRecipe, 0, len(stored))
			for _, v := range stored {
				list = append(list, v)
			}
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recipes": list})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/capabilities/recipes":
			id := r.URL.Query().Get("id")
			mu.Lock()
			delete(stored, id)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/api/capabilities/recipes/samples":
			// Simulate router returning 404 to test local 4-sample pure-white fallback.
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "not found"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/capabilities/recipes/health":
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&healthReported)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("192.168.103.1", 80)
	rc.BaseURL = routerSrv.URL

	cacheFile := filepath.Join(t.TempDir(), "capabilities_cache.json")
	mgr := NewCapabilitySyncManager(cacheFile, func() (*RouterClient, string, error) {
		return rc, "host-mcp-token-abc", nil
	})

	wsDir := filepath.Join(t.TempDir(), "Documents")
	_ = os.MkdirAll(wsDir, 0o700)

	uploaded, err := mgr.UploadRecipe(context.Background(), CapabilityRecipe{
		ID:         "rcp-team-1",
		Name:       "团队日报导出",
		Target:     CapabilityTargetDesktop,
		Visibility: CapabilityVisibilityTeam,
		Steps: []map[string]any{
			{"action": "read_file", "args": map[string]any{"path": filepath.Join(wsDir, "daily.csv")}},
		},
	}, []string{wsDir})
	if err != nil {
		t.Fatalf("UploadRecipe failed: %v", err)
	}
	if uploaded.ID != "rcp-team-1" {
		t.Fatalf("unexpected uploaded ID: %s", uploaded.ID)
	}

	// Verify local cache persisted to capabilities_cache.json.
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("expected cache file created: %v", err)
	}

	// List recipes from router.
	list, err := mgr.ListRecipes(context.Background(), CapabilityVisibilityTeam)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 recipe, got len=%d err=%v", len(list), err)
	}

	// Report selector_broken health status.
	if err := mgr.ReportHealth(context.Background(), "rcp-team-1", CapabilityHealthSelectorBroken, "table.data-grid not found"); err != nil {
		t.Fatalf("ReportHealth failed: %v", err)
	}
	mu.Lock()
	gotHealthStatus, _ := healthReported["health_status"].(string)
	mu.Unlock()
	if gotHealthStatus != CapabilityHealthSelectorBroken {
		t.Fatalf("expected health_status=%s, got %q", CapabilityHealthSelectorBroken, gotHealthStatus)
	}

	// Verify 4 pure-white starter samples fallback on 404.
	samples, err := mgr.ListSamples(context.Background())
	if err != nil {
		t.Fatalf("ListSamples failed: %v", err)
	}
	if len(samples) != 4 {
		t.Fatalf("expected 4 pure-white starter samples, got %d", len(samples))
	}

	// Delete recipe and verify removal from cache.
	if err := mgr.DeleteRecipe(context.Background(), "rcp-team-1"); err != nil {
		t.Fatalf("DeleteRecipe failed: %v", err)
	}
	if len(mgr.CachedRecipes()) != 0 {
		t.Fatalf("expected cache empty after delete, got %d", len(mgr.CachedRecipes()))
	}
}
