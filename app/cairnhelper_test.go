package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPairingModeAWebApproval(t *testing.T) {
	var pollCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pairing/request":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode pair/request: %v", err)
			}
			if body["client_type"] != "host" {
				t.Errorf("expected client_type=host, got %v", body["client_type"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-12345",
				"status":     "pending",
			})
		case "/api/pairing/status":
			if r.URL.Query().Get("request_id") != "req-12345" {
				t.Errorf("unexpected request_id: %s", r.URL.Query().Get("request_id"))
			}
			n := atomic.AddInt32(&pollCount, 1)
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":    "approved",
				"mcp_token": "tok_modeA_secret999",
				"mcp_url":   "http://192.168.101.1/mcp",
				"bus_url":   "http://192.168.101.1/api/ai-butler/bus",
				"role":      "admin",
				"can_write": true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	creds, err := rc.RequestWebApproval(context.Background(), "host-test", "成蹊电脑助手 (TEST)", 20*time.Millisecond, 3*time.Second, nil)
	if err != nil {
		t.Fatalf("RequestWebApproval failed: %v", err)
	}
	if creds.McpToken != "tok_modeA_secret999" {
		t.Fatalf("unexpected token: %s", creds.McpToken)
	}
	if creds.McpURL != "http://192.168.101.1/mcp" || creds.BusURL != "http://192.168.101.1/api/ai-butler/bus" {
		t.Fatalf("unexpected urls: mcp=%s bus=%s", creds.McpURL, creds.BusURL)
	}
	if creds.Role != "admin" || !creds.EffectiveCanWrite() {
		t.Fatalf("expected role=admin can_write=true, got role=%q can_write=%v", creds.Role, creds.EffectiveCanWrite())
	}
}

func TestPairingModeBClaimCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/pairing/claim" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["pair_code"] != "ABCD-EFGH" || body["client_type"] != "host" || body["code"] != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid code"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"mcp_token": "tok_code_abc123",
				"mcp_url":   "http://192.168.101.1/mcp",
				"bus_url":   "http://192.168.101.1/api/ai-butler/bus",
				"role":      "member",
				"can_write": false,
			},
		})
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	creds, err := rc.ClaimPairCode(context.Background(), "abcdefgh", "host-test", "成蹊电脑助手 (TEST)")
	if err != nil {
		t.Fatalf("ClaimPairCode failed: %v", err)
	}
	if creds.McpToken != "tok_code_abc123" {
		t.Fatalf("unexpected token: %s", creds.McpToken)
	}
	if creds.Role != "member" || creds.EffectiveCanWrite() {
		t.Fatalf("expected role=member can_write=false, got role=%q can_write=%v", creds.Role, creds.EffectiveCanWrite())
	}

	// Verify persistence round-trip of role & can_write and legacy compatibility when omitted.
	cachePath := filepath.Join(t.TempDir(), "pairing.json")
	if err := SavePairingCacheAt(cachePath, creds); err != nil {
		t.Fatalf("SavePairingCacheAt failed: %v", err)
	}
	loaded, err := ReadPairingCacheAt(cachePath)
	if err != nil {
		t.Fatalf("ReadPairingCacheAt failed: %v", err)
	}
	if loaded.Role != "member" || loaded.CanWrite == nil || *loaded.CanWrite {
		t.Fatalf("round-trip mismatch: %+v", loaded)
	}
	legacy := ExtractPairingCredentials(map[string]any{"mcp_token": "tok_legacy"}, "192.168.101.1", 80, DefaultMcpPath)
	if !legacy.EffectiveCanWrite() || legacy.Role != "" {
		t.Fatalf("legacy compatibility broken: %+v", legacy)
	}
}

func TestNormalizePairCodeAcceptsCaseAndHyphenVariants(t *testing.T) {
	for _, in := range []string{"ABCD-EFGH", "abcd-efgh", "abcdefgh", " AbCd EfGh ", "ABCD－EFGH"} {
		got, err := NormalizePairCode(in)
		if err != nil {
			t.Fatalf("NormalizePairCode(%q) unexpected error: %v", in, err)
		}
		if got != "ABCD-EFGH" {
			t.Fatalf("NormalizePairCode(%q) = %q, want ABCD-EFGH", in, got)
		}
	}
	for _, in := range []string{"", "   ", "123456", "654-321", "ABCD-EFG", "ABCD-EFGHJ", "ABCD_EFGH", "配对码配对码配对"} {
		if got, err := NormalizePairCode(in); err == nil {
			t.Fatalf("NormalizePairCode(%q) expected error, got %q", in, got)
		}
	}
}

func TestPairingModeBClaimRejectsLegacySixDigitCodeLocally(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL
	if _, err := rc.ClaimPairCode(context.Background(), "654321", "host-test", "TEST"); err == nil || !strings.Contains(err.Error(), "8 位") {
		t.Fatalf("expected local 8-digit format error, got %v", err)
	}
	if atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("malformed code must not reach the router, hits=%d", hits)
	}
}

func TestPairingModeBClaimErrorMapping(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantMsg string
	}{
		{"invalid_or_expired_403", http.StatusForbidden, `{"ok":false,"error":"pair code rejected","code":"PAIR_CODE_INVALID"}`, PairCodeInvalidMsg},
		{"rate_limited_429", http.StatusTooManyRequests, `{"ok":false,"error":"too many attempts","code":"PAIR_RATE_LIMITED"}`, PairRateLimitedMsg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/pairing/claim" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			rc := NewRouterClient("192.168.101.1", 80)
			rc.BaseURL = srv.URL
			_, err := rc.ClaimPairCode(context.Background(), "ABCD-EFGH", "host-test", "TEST")
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if err.Error() != tc.wantMsg {
				t.Fatalf("unexpected message: got %q, want %q", err.Error(), tc.wantMsg)
			}
		})
	}
}

func TestPairingModeAStatusForbiddenStopsPolling(t *testing.T) {
	var polls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/pairing/request":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "request_id": "req-ip"})
		case "/api/pairing/status":
			atomic.AddInt32(&polls, 1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"ok":false,"error":"source ip mismatch"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL
	_, err := rc.RequestWebApproval(context.Background(), "host-test", "TEST", 10*time.Millisecond, 3*time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 stop error, got %v", err)
	}
	if n := atomic.LoadInt32(&polls); n != 1 {
		t.Fatalf("expected polling to stop after first 403, polls=%d", n)
	}
}

func TestPairingModeARequestRateLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"code":"PAIR_RATE_LIMITED"}`))
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL
	if _, _, err := rc.CreatePairRequest(context.Background(), "host-test", "TEST"); err == nil || err.Error() != PairRateLimitedMsg {
		t.Fatalf("expected rate-limit message, got %v", err)
	}
}

func TestMcpJSONSafeMergePreservesChromeDevtools(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "mcp_config.json")

	original := `{
  "theme": "dark",
  "mcpServers": {
    "chrome-devtools": {
      "command": "npx",
      "args": ["-y", "chrome-devtools-mcp@latest"]
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(original), 0600); err != nil {
		t.Fatalf("write original: %v", err)
	}

	res := MergeMcpJSONConfig("Antigravity", cfgPath, "cairn", "http://192.168.101.1/mcp?token=oldtok", "new_token_xyz")
	if !res.Applied || res.Action != "updated" {
		t.Fatalf("expected updated, got %+v", res)
	}
	if res.BackupPath == "" || !fileExists(res.BackupPath) {
		t.Fatalf("expected backup file to exist: %s", res.BackupPath)
	}

	mergedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read merged: %v", err)
	}
	var root map[string]any
	if err := json.Unmarshal(mergedBytes, &root); err != nil {
		t.Fatalf("unmarshal merged: %v", err)
	}
	if root["theme"] != "dark" {
		t.Fatalf("top-level key theme was lost")
	}
	servers := root["mcpServers"].(map[string]any)
	if _, ok := servers["chrome-devtools"]; !ok {
		t.Fatalf("existing chrome-devtools server was deleted!")
	}
	cairnEntry := servers["cairn"].(map[string]any)
	if cairnEntry["url"] != "http://192.168.101.1/mcp?token=new_token_xyz" {
		t.Fatalf("unexpected cairn url: %v", cairnEntry["url"])
	}
	headers := cairnEntry["headers"].(map[string]any)
	if headers["Authorization"] != "Bearer new_token_xyz" {
		t.Fatalf("unexpected Authorization header: %v", headers["Authorization"])
	}
}

func TestMcpJSONSafeMergeAbortsOnCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(cfgPath, []byte("{not-valid-json"), 0600); err != nil {
		t.Fatal(err)
	}
	res := MergeMcpJSONConfig("Cursor", cfgPath, "cairn", "http://192.168.101.1/mcp", "tok123")
	if res.Applied || res.Action != "failed_invalid_json" {
		t.Fatalf("expected failed_invalid_json, got %+v", res)
	}
	raw, _ := os.ReadFile(cfgPath)
	if string(raw) != "{not-valid-json" {
		t.Fatalf("corrupt file should not be overwritten")
	}
}

func TestToolBusRegisterPollDispatchAndResult(t *testing.T) {
	var (
		mu             sync.Mutex
		gotRegister    bool
		gotResult      map[string]any
		pollCount      int
		resultReceived = make(chan struct{})
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bus_tok_123" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/ai-butler/bus/register":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			tools, _ := body["tools"].([]any)
			if len(tools) != len(GetToolBusDefinitions()) {
				t.Errorf("expected %d tools registered, got %d", len(GetToolBusDefinitions()), len(tools))
			}
			mu.Lock()
			gotRegister = true
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/ai-butler/bus/poll":
			mu.Lock()
			pollCount++
			cur := pollCount
			mu.Unlock()
			if cur == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok": true,
					"invocations": []map[string]any{
						{
							"invocation_id": "inv-001",
							"tool":          "check_proxy_conflict",
							"args":          map[string]any{},
						},
					},
				})
				return
			}
			time.Sleep(50 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "invocations": []any{}})
		case "/api/ai-butler/bus/result":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			gotResult = body
			mu.Unlock()
			select {
			case <-resultReceived:
			default:
				close(resultReceived)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var connected int32
	sentinel := NewToolBusSentinel("host-ut", "成蹊电脑助手 (UT)", func(st BusState, _ string) {
		if st == BusStateConnected {
			atomic.StoreInt32(&connected, 1)
		}
	}, nil)
	sentinel.pollTimeout = 1

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	creds := PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "bus_tok_123",
		BusURL:     srv.URL + "/api/ai-butler/bus",
	}
	sentinel.Start(creds, rc)
	defer sentinel.Stop()

	select {
	case <-resultReceived:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for bus/result")
	}

	mu.Lock()
	defer mu.Unlock()
	if !gotRegister {
		t.Fatalf("expected register call")
	}
	if atomic.LoadInt32(&connected) != 1 {
		t.Fatalf("expected BusStateConnected callback")
	}
	if gotResult["invocation_id"] != "inv-001" || gotResult["ok"] != true {
		t.Fatalf("unexpected bus result: %+v", gotResult)
	}
}

func TestToolBus401SelfHealingState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
	}))
	defer srv.Close()

	expiredCh := make(chan struct{}, 1)
	sentinel := NewToolBusSentinel("host-ut", "成蹊电脑助手 (UT)", func(st BusState, _ string) {
		if st == BusStateAuthExpired {
			select {
			case expiredCh <- struct{}{}:
			default:
			}
		}
	}, nil)

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	sentinel.Start(PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "stale_token",
		BusURL:     srv.URL + "/api/ai-butler/bus",
	}, rc)
	defer sentinel.Stop()

	select {
	case <-expiredCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected BusStateAuthExpired on HTTP 401")
	}
}

func TestDoctorParsersAndReadOnlyLiveCheck(t *testing.T) {
	hostsSample := `
# comment line
127.0.0.1 localhost
1.2.3.4 api.openai.com chatgpt.com # inline comment
192.168.1.10 mynas.local
`
	hc := ParseHostsContent("test-hosts", hostsSample)
	if !hc.HasAIOverride || hc.ActiveEntryCount != 3 || len(hc.AIDomainOverrides) != 2 {
		t.Fatalf("unexpected hosts parse: %+v", hc)
	}

	vpn := DetectVpnAdapters([]AdapterItem{
		{Name: "Ethernet", Description: "Realtek PCIe GbE Family Controller", Status: "Up"},
		{Name: "Wintun-Test", Description: "Wintun Userspace Tunnel", Status: "Up"},
	})
	if !vpn.HasConflict || len(vpn.VpnTunAdapters) != 1 || vpn.VpnTunAdapters[0].Name != "Wintun-Test" {
		t.Fatalf("unexpected vpn check: %+v", vpn)
	}

	// Read-only live smoke test (unreachable port to avoid slow wait, exercises Win32 registry & IP helper)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rep := RunNetworkDoctor(ctx, "127.0.0.1", 1)
	if rep.Tool != AppNameEN || rep.Version != AppVersion {
		t.Fatalf("unexpected doctor metadata: %+v", rep)
	}
	if !strings.HasPrefix(rep.RouterNetwork.SessionURL, "http://127.0.0.1:1") {
		t.Fatalf("unexpected session url: %s", rep.RouterNetwork.SessionURL)
	}
}

func TestPairingCacheRoundTripAndIconCreation(t *testing.T) {
	cacheFile := filepath.Join(t.TempDir(), "Cairn", "pairing.json")
	in := PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok_roundtrip_888",
		McpURL:     "http://192.168.101.1/mcp",
		BusURL:     "http://192.168.101.1/api/ai-butler/bus",
	}
	if err := SavePairingCacheAt(cacheFile, in); err != nil {
		t.Fatalf("save cache: %v", err)
	}
	out, err := ReadPairingCacheAt(cacheFile)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if out.McpToken != in.McpToken || out.BusURL != in.BusURL {
		t.Fatalf("cache mismatch: %+v", out)
	}

	h := createStatusIcon(16, 185, 129, 5, 150, 105)
	if h == 0 {
		t.Fatalf("createStatusIcon returned 0")
	}
	destroyIcon(h)

	// Verify tray icon composites the official Cairn OS v2 black-gold (A2) brand mark
	// (gold top bar present) plus bottom-right status badge dot.
	bgra := renderTrayIconBGRA(16, 185, 129, 5, 150, 105)
	if len(bgra) != 32*32*4 {
		t.Fatalf("renderTrayIconBGRA unexpected length %d", len(bgra))
	}
	goldPixels := 0
	for y := 6; y <= 12; y++ {
		for x := 6; x <= 25; x++ {
			idx := (y*32 + x) * 4
			b, g, r, a := bgra[idx], bgra[idx+1], bgra[idx+2], bgra[idx+3]
			if a > 200 && r > 200 && g > 140 && b < 120 {
				goldPixels++
			}
		}
	}
	if goldPixels < 20 {
		t.Fatalf("expected A2 gold bar pixels in tray icon, got only %d", goldPixels)
	}
	dotIdx := (25*32 + 25) * 4
	if bgra[dotIdx+3] < 240 || bgra[dotIdx+1] < 160 {
		t.Fatalf("expected green status badge dot at (25,25), got BGRA=%v", bgra[dotIdx:dotIdx+4])
	}
}

func TestVSCodeServersTopLevelSafeMergeAndBackup(t *testing.T) {
	dir := t.TempDir()
	codeUserDir := filepath.Join(dir, "AppData", "Code", "User")
	if err := os.MkdirAll(codeUserDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(codeUserDir, "mcp.json")
	original := `{
  "inputs": [{"id": "gh_pat", "type": "promptString"}],
  "servers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"]
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}

	res := MergeMcpJSONConfigWithKey("VSCode", cfgPath, "servers", "cairn", "http://192.168.101.1/mcp", "tok_vscode_777")
	if !res.Applied || res.Action != "updated" {
		t.Fatalf("expected updated, got %+v", res)
	}
	if res.BackupPath == "" || !fileExists(res.BackupPath) {
		t.Fatalf("expected .bak backup file to exist, got %q", res.BackupPath)
	}

	mergedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(mergedBytes, &root); err != nil {
		t.Fatal(err)
	}
	if _, ok := root["inputs"]; !ok {
		t.Fatalf("existing top-level inputs key was lost")
	}
	servers, ok := root["servers"].(map[string]any)
	if !ok {
		t.Fatalf("expected servers object in VSCode mcp.json")
	}
	if _, ok := servers["github"]; !ok {
		t.Fatalf("existing github server was deleted")
	}
	cairnEntry, ok := servers["cairn"].(map[string]any)
	if !ok {
		t.Fatalf("cairn entry missing in servers")
	}
	if cairnEntry["type"] != "http" {
		t.Fatalf("expected VSCode cairn entry type=http, got %v", cairnEntry["type"])
	}
	if cairnEntry["url"] != "http://192.168.101.1/mcp?token=tok_vscode_777" {
		t.Fatalf("unexpected VSCode cairn url: %v", cairnEntry["url"])
	}
	if !hasMcpConfigured(cfgPath) {
		t.Fatalf("hasMcpConfigured should recognize servers.cairn")
	}
}

func TestExpandedClientsDetectionAndZeroJunkDirs(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}

	// Only create directories for Windsurf, Trae (fallback ~/.trae), VSCode, and WorkBuddy (%APPDATA%\WorkBuddy)
	windsurfDir := filepath.Join(env.UserProfile, ".codeium", "windsurf")
	traeFallbackDir := filepath.Join(env.UserProfile, ".trae")
	codeUserDir := filepath.Join(env.AppData, "Code", "User")
	workbuddyDir := filepath.Join(env.AppData, "WorkBuddy")
	for _, d := range []string{windsurfDir, traeFallbackDir, codeUserDir, workbuddyDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-populate WorkBuddy mcp.json with an existing server to verify backup & non-destructive merge
	wbCfg := filepath.Join(workbuddyDir, "mcp.json")
	if err := os.WriteFile(wbCfg, []byte(`{"mcpServers":{"existing-tool":{"url":"http://127.0.0.1:9999/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}

	results := SyncAllDetectedClientsWithEnv(env, "http://192.168.101.1/mcp", "tok_multi_555", "cairn")
	byClient := map[string]McpClientSyncResult{}
	for _, r := range results {
		byClient[r.Client] = r
	}

	for _, name := range []string{"Windsurf", "Trae", "VSCode", "WorkBuddy / CodeBuddy"} {
		r, ok := byClient[name]
		if !ok || !r.Applied || r.Action != "updated" {
			t.Fatalf("expected %s to be updated, got %+v", name, r)
		}
	}

	// Verify WorkBuddy preserved existing server and created backup
	wbRes := byClient["WorkBuddy / CodeBuddy"]
	if wbRes.BackupPath == "" || !fileExists(wbRes.BackupPath) {
		t.Fatalf("expected WorkBuddy backup file, got %+v", wbRes)
	}
	wbRaw, err := os.ReadFile(wbCfg)
	if err != nil {
		t.Fatal(err)
	}
	var wbRoot map[string]any
	if err := json.Unmarshal(wbRaw, &wbRoot); err != nil {
		t.Fatal(err)
	}
	wbServers := wbRoot["mcpServers"].(map[string]any)
	if _, ok := wbServers["existing-tool"]; !ok {
		t.Fatalf("WorkBuddy existing-tool was deleted")
	}
	if _, ok := wbServers["cairn"]; !ok {
		t.Fatalf("WorkBuddy cairn entry missing")
	}

	// Verify Cherry Studio was skipped and NO junk directories were created
	csRes := byClient["Cherry Studio"]
	if csRes.Applied || csRes.Action != "skipped_not_installed" {
		t.Fatalf("expected Cherry Studio skipped_not_installed, got %+v", csRes)
	}
	for _, forbiddenDir := range []string{
		filepath.Join(env.AppData, "CherryStudio"),
		filepath.Join(env.AppData, "cherry-studio"),
		filepath.Join(env.AppData, "Trae"),
		filepath.Join(env.UserProfile, ".codebuddy"),
		filepath.Join(env.UserProfile, ".workbuddy"),
	} {
		if pathExists(forbiddenDir) {
			t.Fatalf("uninstalled client directory should not be created: %s", forbiddenDir)
		}
	}

	// Verify post-sync scan reports configured=true for synced clients and installed=false for Cherry Studio
	scan := ScanAIToolsWithEnv(env)
	for _, key := range []string{"windsurf", "trae", "vscode", "workbuddy"} {
		info := scan.Tools[key]
		if !info.Installed || !info.CairnMcpConfigured {
			t.Fatalf("expected %s installed & configured after sync, got %+v", key, info)
		}
	}
	if scan.Tools["cherry_studio"].Installed {
		t.Fatalf("expected cherry_studio not installed")
	}
}

func TestCandidatePriorityTraeAndCherryStudio(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}

	// Primary Trae dir (%APPDATA%\Trae\User) and secondary Cherry Studio dir (%APPDATA%\cherry-studio)
	traePrimaryDir := filepath.Join(env.AppData, "Trae", "User")
	cherryAltDir := filepath.Join(env.AppData, "cherry-studio")
	if err := os.MkdirAll(traePrimaryDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cherryAltDir, 0755); err != nil {
		t.Fatal(err)
	}

	scan := ScanAIToolsWithEnv(env)
	if !scan.Tools["trae"].Installed || scan.Tools["trae"].ConfigPath != filepath.Join(traePrimaryDir, "mcp.json") {
		t.Fatalf("unexpected trae detection: %+v", scan.Tools["trae"])
	}
	if !scan.Tools["cherry_studio"].Installed || scan.Tools["cherry_studio"].ConfigPath != filepath.Join(cherryAltDir, "mcp_config.json") {
		t.Fatalf("unexpected cherry_studio detection: %+v", scan.Tools["cherry_studio"])
	}
}

func TestUniversalMcpSnippetEndpoint(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatal(err)
	}
	defer wp.Close()

	// Unpaired should return 400
	resp, err := http.Get(wp.URL() + "/api/mcp/snippet")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when unpaired, got %d", resp.StatusCode)
	}

	// Paired should return 200 with mcp_url and standard mcp_json
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok_snip_abc",
		McpURL:     "http://192.168.101.1/mcp",
	}
	app.mu.Unlock()

	resp2, err := http.Get(wp.URL() + "/api/mcp/snippet")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 when paired, got %d", resp2.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp2.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["mcp_url"] != "http://192.168.101.1/mcp?token=tok_snip_abc" {
		t.Fatalf("unexpected mcp_url: %v", body["mcp_url"])
	}
	mcpJSON, _ := body["mcp_json"].(string)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(mcpJSON), &parsed); err != nil {
		t.Fatalf("mcp_json is not valid JSON: %v", err)
	}
	cairn := parsed["mcpServers"].(map[string]any)["cairn"].(map[string]any)
	if cairn["url"] != "http://192.168.101.1/mcp?token=tok_snip_abc" {
		t.Fatalf("unexpected mcp_json url: %v", cairn["url"])
	}
}

func TestFormatAutoStartCommand(t *testing.T) {
	got := formatAutoStartCommand(`C:\Program Files\Cairn\CairnHelper.exe`)
	want := `"C:\Program Files\Cairn\CairnHelper.exe" --silent`
	if got != want {
		t.Fatalf("formatAutoStartCommand = %q, want %q", got, want)
	}
}
