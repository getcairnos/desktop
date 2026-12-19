package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMcpStdioBridgeJSONRPCSessionAndNotifications(t *testing.T) {
	var seenSessionHeader atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok_stdio_999" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		method, _ := req["method"].(string)
		switch method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-cairn-777")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo":      map[string]any{"name": "cairn-mcp", "version": "1.0.0"},
				},
			})
		case "notifications/initialized":
			seenSessionHeader.Store(r.Header.Get("Mcp-Session-Id"))
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			seenSessionHeader.Store(r.Header.Get("Mcp-Session-Id"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req["id"],
				"result": map[string]any{
					"tools": []map[string]any{{"name": "get_gateway_status"}},
				},
			})
		}
	}))
	defer srv.Close()

	inputLines := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"

	var outBuf bytes.Buffer
	rc := RunMcpStdioBridge(context.Background(), strings.NewReader(inputLines), &outBuf, srv.URL+"/mcp", "tok_stdio_999", "127.0.0.1", 80)
	if rc != 0 {
		t.Fatalf("expected bridge exit 0, got %d", rc)
	}

	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected exactly 2 stdout lines (notification must produce 0 output), got %d: %q", len(lines), outBuf.String())
	}
	if gotSid, _ := seenSessionHeader.Load().(string); gotSid != "sess-cairn-777" {
		t.Fatalf("expected Mcp-Session-Id sess-cairn-777 propagated, got %q", gotSid)
	}

	// Verify Content-Length framing support as well
	clBody := `{"jsonrpc":"2.0","id":99,"method":"tools/list","params":{}}`
	clInput := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(clBody), clBody)
	var clOut bytes.Buffer
	_ = RunMcpStdioBridge(context.Background(), strings.NewReader(clInput), &clOut, srv.URL+"/mcp", "tok_stdio_999", "127.0.0.1", 80)
	if !strings.HasPrefix(clOut.String(), "Content-Length: ") || !strings.Contains(clOut.String(), `"id":99`) {
		t.Fatalf("unexpected Content-Length bridge output: %q", clOut.String())
	}
}

func TestPerClientLosslessMcpInjectAndUninstall(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}

	claudeDesktopDir := filepath.Join(env.AppData, "Claude")
	cursorDir := filepath.Join(env.UserProfile, ".cursor")
	if err := os.MkdirAll(claudeDesktopDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cursorDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Pre-populate Claude Desktop config with user preferences & another MCP server
	cdCfg := filepath.Join(claudeDesktopDir, "claude_desktop_config.json")
	cdOrig := `{
  "globalShortcut": "Ctrl+Space",
  "mcpServers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem"]
    }
  }
}`
	if err := os.WriteFile(cdCfg, []byte(cdOrig), 0600); err != nil {
		t.Fatal(err)
	}

	// Pre-populate Claude Code CLI ~/.claude.json with rich user state
	ccCfg := filepath.Join(env.UserProfile, ".claude.json")
	if err := os.MkdirAll(filepath.Dir(ccCfg), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ccCfg, []byte(`{"numStartups":42,"mcpServers":{"other":{"type":"http","url":"http://127.0.0.1:8080/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Inject Claude Desktop -> must use zero-dependency stdio (--mcp-stdio) and write .cairn.bak
	resCD, err := InjectSingleClientWithEnv(env, "claude_desktop", "http://192.168.101.1/mcp", "tok_123", "cairn", `C:\Program Files\Cairn\CairnHelper.exe`)
	if err != nil || !resCD.Applied {
		t.Fatalf("Inject Claude Desktop failed: err=%v res=%+v", err, resCD)
	}
	if resCD.BackupPath != cdCfg+".cairn.bak" || !fileExists(resCD.BackupPath) {
		t.Fatalf("expected .cairn.bak at %s, got %s", cdCfg+".cairn.bak", resCD.BackupPath)
	}
	cdBytes, _ := os.ReadFile(cdCfg)
	var cdParsed map[string]any
	_ = json.Unmarshal(cdBytes, &cdParsed)
	if cdParsed["globalShortcut"] != "Ctrl+Space" {
		t.Fatalf("top-level globalShortcut was lost")
	}
	cdServers := cdParsed["mcpServers"].(map[string]any)
	if _, ok := cdServers["filesystem"]; !ok {
		t.Fatalf("existing filesystem server was lost")
	}
	cairnStdio := cdServers["cairn"].(map[string]any)
	if cairnStdio["command"] != `C:\Program Files\Cairn\CairnHelper.exe` {
		t.Fatalf("unexpected Claude Desktop command: %v", cairnStdio["command"])
	}

	// 2. Inject Claude Code CLI -> must include type=http and preserve numStartups
	resCC, err := InjectSingleClientWithEnv(env, "claude_code", "http://192.168.101.1/mcp", "tok_123", "cairn", "")
	if err != nil || !resCC.Applied {
		t.Fatalf("Inject Claude Code failed: err=%v res=%+v", err, resCC)
	}
	ccBytes, _ := os.ReadFile(ccCfg)
	var ccParsed map[string]any
	_ = json.Unmarshal(ccBytes, &ccParsed)
	if ccParsed["numStartups"] != float64(42) {
		t.Fatalf("Claude Code numStartups was lost: %v", ccParsed["numStartups"])
	}
	ccCairn := ccParsed["mcpServers"].(map[string]any)["cairn"].(map[string]any)
	if ccCairn["type"] != "http" {
		t.Fatalf("expected Claude Code entry type=http, got %v", ccCairn["type"])
	}

	// 3. Uninstall Claude Desktop cairn MCP -> removes ONLY cairn, keeps filesystem & globalShortcut
	remCD, err := RemoveSingleClientWithEnv(env, "claude_desktop", "cairn")
	if err != nil || !remCD.Applied || remCD.Action != "removed" {
		t.Fatalf("Remove Claude Desktop failed: err=%v res=%+v", err, remCD)
	}
	cdAfterBytes, _ := os.ReadFile(cdCfg)
	var cdAfter map[string]any
	_ = json.Unmarshal(cdAfterBytes, &cdAfter)
	afterServers := cdAfter["mcpServers"].(map[string]any)
	if _, hasCairn := afterServers["cairn"]; hasCairn {
		t.Fatalf("cairn should be removed after uninstall")
	}
	if _, hasFS := afterServers["filesystem"]; !hasFS || cdAfter["globalShortcut"] != "Ctrl+Space" {
		t.Fatalf("non-cairn fields should remain intact after uninstall: %+v", cdAfter)
	}
}

func TestLivePR251DesktopFeedContractAndActionDispatch(t *testing.T) {
	sampleFeedJSON := `{
  "ok": true,
  "generated_at_beijing": "2026-12-15 17:30:19",
  "alerts": [
    {
      "id": "alert:guardian:transit_probe:海外加速助手",
      "category": "guardian",
      "severity": "critical",
      "title": "前置中转节点 (海外加速助手) 探活抖动或失败",
      "summary": "前置中转节点探活失败: 海外加速助手 (127.0.0.1:10818)",
      "recommended_action": {
        "action": "apply_suggestion",
        "label": "立即探测中转池",
        "params": {
          "fix_action": "probe_transit_pool",
          "id": "guardian:transit_probe:海外加速助手"
        }
      },
      "jump_target": {
        "tab": "topology",
        "selector": "#transitProxyCard",
        "menu_path": "网络拓扑 → 第 1 层 · 中转加速与节点池"
      },
      "updated_at": "2026-12-15 11:32:31"
    }
  ],
  "pending_approvals": [
    {
      "id": "guardian:transit_probe:组网转发",
      "kind": "guardian_fix",
      "severity": "critical",
      "title": "前置中转节点 (组网转发) 探活抖动或失败",
      "summary": "中转节点池已自动标记异常节点并持续重试。",
      "menu_path": "网络拓扑 → 第 1 层 · 中转加速与节点池",
      "field_label": "前置中转节点探活",
      "before_value": "探活失败",
      "after_value": "立即探测中转池",
      "action": "apply_suggestion",
      "action_params": {
        "fix_action": "probe_transit_pool",
        "id": "guardian:transit_probe:组网转发"
      },
      "jump_target": {
        "tab": "topology",
        "selector": "#transitProxyCard"
      },
      "created_at": "2026-12-15 11:32:32"
    }
  ],
  "recent_receipts": [
    {
      "id": "snap-20261215-090110-c2aecebb2323262a.json",
      "snapshot_id": "snap-20261215-090110-c2aecebb2323262a.json",
      "created_at": "2026-12-15 17:01:10",
      "summary": "更新全局与分流策略",
      "menu_path": "设置 → 密码与升级 → 配置快照恢复",
      "field_label": "历史配置快照恢复",
      "before_value": "恢复前运行配置",
      "after_value": "更新全局与分流策略",
      "can_undo": true,
      "jump_target": {
        "tab": "settings",
        "sub": "system",
        "selector": "#localBackupCard",
        "menu_path": "设置 → 密码与升级 → 配置快照恢复"
      }
    }
  ]
}`

	var rawMap map[string]any
	if err := json.Unmarshal([]byte(sampleFeedJSON), &rawMap); err != nil {
		t.Fatal(err)
	}

	snap := ParseDesktopFeedPayload(rawMap, "http://192.168.101.1", false)
	if len(snap.Alerts) != 1 || len(snap.PendingApprovals) != 1 || len(snap.RecentReceipts) != 1 {
		t.Fatalf("unexpected parsed counts: alerts=%d approvals=%d receipts=%d", len(snap.Alerts), len(snap.PendingApprovals), len(snap.RecentReceipts))
	}
	if len(snap.Alerts[0].Actions) != 1 || snap.Alerts[0].Actions[0].Label != "立即探测中转池" {
		t.Fatalf("unexpected alert recommended_action: %+v", snap.Alerts[0].Actions)
	}
	if snap.Alerts[0].Jump.JumpURL != "http://192.168.101.1/#jump?selector=%23transitProxyCard&tab=topology" {
		t.Fatalf("unexpected alert spotlight JumpURL: %s", snap.Alerts[0].Jump.JumpURL)
	}
	if !snap.RecentReceipts[0].Reversible || snap.RecentReceipts[0].Jump.JumpURL != "http://192.168.101.1/#jump?selector=%23localBackupCard&sub=system&tab=settings" {
		t.Fatalf("unexpected receipt parse: %+v", snap.RecentReceipts[0])
	}

	// Test DesktopFeedManager deduplication, DND, and authenticated POST /api/ai-butler/desktop-action
	var lastActionBody map[string]any
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/desktop-feed":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(sampleFeedJSON))
		case "/api/ai-butler/desktop-action":
			if r.Header.Get("Authorization") != "Bearer tok_feed_auth" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&lastActionBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"message": "已成功撤回配置快照",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer routerSrv.Close()

	var balloonCalls int32
	muted := false
	mgr := NewDesktopFeedManager(func() bool { return muted }, func(title, body string) {
		atomic.AddInt32(&balloonCalls, 1)
	})
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = routerSrv.URL
	creds := PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok_feed_auth"}

	// First fetch fires 1 batched balloon
	_, err := mgr.FetchOnce(context.Background(), creds, rc, true)
	if err != nil || atomic.LoadInt32(&balloonCalls) != 1 {
		t.Fatalf("expected 1 balloon on first fetch, got calls=%d err=%v", atomic.LoadInt32(&balloonCalls), err)
	}
	// Second immediate fetch with identical IDs must be suppressed by cooldown deduplication
	_, _ = mgr.FetchOnce(context.Background(), creds, rc, true)
	if atomic.LoadInt32(&balloonCalls) != 1 {
		t.Fatalf("expected duplicate alert suppressed by cooldown, got calls=%d", atomic.LoadInt32(&balloonCalls))
	}

	// Execute undo_snapshot action with strict Bearer auth
	actRes := mgr.ExecuteAction(context.Background(), &creds, rc, "undo_snapshot", map[string]any{
		"snapshot_id": "snap-20261215-090110-c2aecebb2323262a.json",
	})
	if !actRes.OK || lastActionBody["action"] != "undo_snapshot" || lastActionBody["snapshot_id"] != "snap-20261215-090110-c2aecebb2323262a.json" {
		t.Fatalf("unexpected desktop-action dispatch: res=%+v body=%+v", actRes, lastActionBody)
	}

	// Verify dismiss_suggestion carries hours=24
	dismissBtn := snap.PendingApprovals[0].Actions[1]
	_ = mgr.ExecuteAction(context.Background(), &creds, rc, dismissBtn.Action, dismissBtn.Params)
	if lastActionBody["action"] != "dismiss_suggestion" || lastActionBody["hours"] != float64(24) {
		t.Fatalf("expected dismiss_suggestion with hours=24, got %+v", lastActionBody)
	}
}

func TestDesktopFeedNotifyDispatchHintArbiter(t *testing.T) {
	var currentHint atomic.Value
	currentHint.Store("badge_only")

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/desktop-feed" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hint, _ := currentHint.Load().(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                   true,
			"notify_dispatch_hint": hint,
			"peer_browser_online":  hint == "badge_only",
			"alerts": []map[string]any{
				{
					"id":       "alert:ai-slot-health:slot_12",
					"category": "ai_egress",
					"severity": "critical",
					"title":    "AI 出口线路异常",
					"summary":  "主用线路连接超时",
				},
			},
			"pending_approvals": []any{},
			"recent_receipts":   []any{},
		})
	}))
	defer routerSrv.Close()

	var balloonCalls int32
	mgr := NewDesktopFeedManager(func() bool { return false }, func(title, body string) {
		atomic.AddInt32(&balloonCalls, 1)
	})
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = routerSrv.URL
	creds := PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok_arbiter_test"}

	// 1. badge_only: snapshot updates normally, but tray balloon MUST be suppressed
	snap1, err := mgr.FetchOnce(context.Background(), creds, rc, true)
	if err != nil {
		t.Fatalf("FetchOnce badge_only failed: %v", err)
	}
	if snap1.NotifyDispatchHint != "badge_only" || !snap1.PeerBrowserOnline {
		t.Fatalf("expected badge_only + peer_browser_online=true, got %+v", snap1)
	}
	if len(snap1.Alerts) != 1 {
		t.Fatalf("expected snapshot to still contain 1 alert, got %d", len(snap1.Alerts))
	}
	if atomic.LoadInt32(&balloonCalls) != 0 {
		t.Fatalf("expected 0 balloons under badge_only, got %d", atomic.LoadInt32(&balloonCalls))
	}

	// 2. notify: browser closed -> desktop promotes to notify and emits balloon
	currentHint.Store("notify")
	snap2, err := mgr.FetchOnce(context.Background(), creds, rc, true)
	if err != nil {
		t.Fatalf("FetchOnce notify failed: %v", err)
	}
	if snap2.NotifyDispatchHint != "notify" || snap2.PeerBrowserOnline {
		t.Fatalf("expected notify + peer_browser_online=false, got %+v", snap2)
	}
	if atomic.LoadInt32(&balloonCalls) != 1 {
		t.Fatalf("expected 1 balloon when promoted to notify, got %d", atomic.LoadInt32(&balloonCalls))
	}

	// 3. Empty hint (legacy router firmware) -> emits balloon normally on a fresh manager
	currentHint.Store("")
	var legacyCalls int32
	legacyMgr := NewDesktopFeedManager(func() bool { return false }, func(title, body string) {
		atomic.AddInt32(&legacyCalls, 1)
	})
	snap3, err := legacyMgr.FetchOnce(context.Background(), creds, rc, true)
	if err != nil {
		t.Fatalf("FetchOnce empty hint failed: %v", err)
	}
	if snap3.NotifyDispatchHint != "" {
		t.Fatalf("expected empty notify_dispatch_hint, got %q", snap3.NotifyDispatchHint)
	}
	if atomic.LoadInt32(&legacyCalls) != 1 {
		t.Fatalf("expected 1 balloon for empty notify_dispatch_hint, got %d", atomic.LoadInt32(&legacyCalls))
	}
}

func TestDesktopFeedUsesRoamingActiveEntryResolver(t *testing.T) {
	var feedHits int32
	var actionHits int32
	roamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/desktop-feed":
			atomic.AddInt32(&feedHits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"ok": true,
				"router_status": {"enabled": true, "proxy_count": 3, "online_device_count": 5},
				"alerts": [],
				"pending_approvals": [],
				"recent_receipts": []
			}`))
		case "/api/ai-butler/desktop-action":
			atomic.AddInt32(&actionHits, 1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok": true, "message": "漫游动作执行成功"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer roamSrv.Close()

	// Credentials point to an unreachable LAN IP (paired at home), while roaming tunnel resolves to roamSrv.URL
	creds := PairingCache{
		RouterIP:   "198.51.100.1",
		RouterPort: 81,
		McpToken:   "tok_roaming_feed",
		BusURL:     "http://198.51.100.1:81/api/ai-butler/bus",
	}

	mgr := NewDesktopFeedManager(func() bool { return false }, nil)
	mgr.SetActiveEntryResolver(func() string { return roamSrv.URL })

	snap, err := mgr.FetchOnce(context.Background(), creds, nil, false)
	if err != nil {
		t.Fatalf("expected FetchOnce to succeed via roaming active entry resolver, got err: %v", err)
	}
	if !snap.Connected {
		t.Fatalf("expected snap.Connected=true via roaming proxy, got false (error=%q)", snap.Error)
	}
	if snap.RouterURL != roamSrv.URL {
		t.Fatalf("expected snap.RouterURL=%q, got %q", roamSrv.URL, snap.RouterURL)
	}
	if snap.RouterStatus.ProxyCount != 3 {
		t.Fatalf("expected proxy_count=3, got %d", snap.RouterStatus.ProxyCount)
	}
	if atomic.LoadInt32(&feedHits) != 1 {
		t.Fatalf("expected 1 feed hit on roaming proxy, got %d", atomic.LoadInt32(&feedHits))
	}

	actRes := mgr.ExecuteAction(context.Background(), &creds, nil, "probe_transit_pool", map[string]any{"id": "test"})
	if !actRes.OK {
		t.Fatalf("expected ExecuteAction to succeed via roaming active entry resolver, got err: %q", actRes.Error)
	}
	if atomic.LoadInt32(&actionHits) != 1 {
		t.Fatalf("expected 1 action hit on roaming proxy, got %d", atomic.LoadInt32(&actionHits))
	}
	if !actRes.Feed.Connected {
		t.Fatalf("expected post-action refreshed feed to remain connected")
	}

	// Verify TriggerRefresh wakes runLoop immediately without waiting for pollInterval
	mgr.pollInterval = 10 * time.Minute
	beforeHits := atomic.LoadInt32(&feedHits)
	mgr.Start(creds, nil)
	defer mgr.Stop()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&feedHits) <= beforeHits {
		time.Sleep(15 * time.Millisecond)
	}
	afterStartHits := atomic.LoadInt32(&feedHits)
	if afterStartHits <= beforeHits {
		t.Fatalf("expected initial Start fetch to hit roaming proxy")
	}
	mgr.TriggerRefresh()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && atomic.LoadInt32(&feedHits) <= afterStartHits {
		time.Sleep(15 * time.Millisecond)
	}
	if atomic.LoadInt32(&feedHits) <= afterStartHits {
		t.Fatalf("expected TriggerRefresh to immediately trigger an extra fetch")
	}
}
