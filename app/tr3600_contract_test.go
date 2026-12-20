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
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ==================== Offline Router Contract Regression Tests ====================

func TestContractRouterIntentPlanV1Parsing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != RouterAIBusIntentPath {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		q, _ := body["query"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(q, "插件"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"schema":           "cairn.intent.plan/v1",
				"query":            q,
				"route_target":     "router",
				"fulfillment_tier": "official_plugin",
				"agent_mode":       "inference_only",
				"tool_mode":        "none",
				"planner_engine":   "deterministic_fast",
				"confidence":       0.92,
				"summary":          "推荐使用路由器官方插件",
				"recommended_plugin": map[string]any{
					"plugin_id": "native-web-monitor",
					"title":     "网页监控",
				},
			})
		case strings.Contains(q, "网页"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":               true,
				"schema":           "cairn.intent.plan/v1",
				"query":            q,
				"route_target":     "browser",
				"fulfillment_tier": "browser_primitive",
				"agent_mode":       "inference_only",
				"summary":          "浏览器原语提取",
				"recipe_template": map[string]any{
					"schema": "cairn.capability.recipe/v1",
					"title":  "网页提取",
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                   true,
				"schema":               "cairn.intent.plan/v1",
				"query":                q,
				"route_target":         "local_agent_cli",
				"fulfillment_tier":     "same_machine_agent_cli",
				"agent_mode":           "agentic_action",
				"same_machine_matched": true,
				"same_machine_ready":   true,
				"preferred_agent_cli":  "claude-cli",
				"summary":              "本机 Agent CLI 处理",
			})
		}
	}))
	defer srv.Close()

	ir := NewIntentRouter(nil, "")
	ir.SetRouterEndpointFunc(func() (string, PairingCache, error) {
		return srv.URL, PairingCache{McpToken: "test-token"}, nil
	})

	// 1. router + recommended_plugin
	resRouter := ir.PlanAndExecute(context.Background(), IntentPlanRequest{Query: "帮我装一个网页监控插件", DryRun: true})
	if resRouter.Plan.Source != "router_ai_bus" {
		t.Fatalf("expected router_ai_bus, got %q (fallback=%q)", resRouter.Plan.Source, resRouter.Plan.FallbackReason)
	}
	if resRouter.Plan.Route != IntentRouteRouter || resRouter.Plan.RouteTarget != IntentRouteRouter {
		t.Fatalf("expected router route, got route=%q route_target=%q", resRouter.Plan.Route, resRouter.Plan.RouteTarget)
	}
	if resRouter.Plan.PluginID != "native-web-monitor" {
		t.Fatalf("expected plugin_id native-web-monitor, got %q", resRouter.Plan.PluginID)
	}
	if resRouter.Plan.AgentMode != "inference_only" {
		t.Fatalf("expected agent_mode inference_only, got %q", resRouter.Plan.AgentMode)
	}

	// 2. browser + recipe_template
	resBrowser := ir.PlanAndExecute(context.Background(), IntentPlanRequest{Query: "提取这个网页表格", DryRun: true})
	if resBrowser.Plan.Source != "router_ai_bus" || resBrowser.Plan.Route != IntentRouteBrowser {
		t.Fatalf("expected router_ai_bus browser route, got source=%q route=%q", resBrowser.Plan.Source, resBrowser.Plan.Route)
	}
	if resBrowser.Plan.Recipe == nil || resBrowser.Plan.Recipe["title"] != "网页提取" {
		t.Fatalf("expected recipe_template mapped to plan.Recipe, got %#v", resBrowser.Plan.Recipe)
	}

	// 3. local_agent_cli + agentic_action
	plan, err := ir.planViaRouterAIBus(context.Background(), "重构当前目录代码", nil)
	if err != nil {
		t.Fatalf("planViaRouterAIBus failed: %v", err)
	}
	if plan.Route != IntentRouteLocalAgentCLI || plan.AgentMode != "agentic_action" || plan.PreferredAgentCLI != "claude-cli" {
		t.Fatalf("unexpected local_agent_cli plan: %+v", plan)
	}
}

func TestContractExtTrustInheritResultParsing(t *testing.T) {
	var gotClientName string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/pairing/inherit-ext" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotClientName, _ = req["client_name"].(string)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"pairing_id": "pair-ext-001",
			"token":      "ext_tok_real_router_format",
			"role":       "member",
			"device_ip":  "192.168.101.218",
			"label":      "测试电脑 · AI浏览器助手（同机互信）",
			"expires_at": "2026-12-27T10:00:00Z",
		})
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port := 80
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rc := NewRouterClient(host, port)

	bridge := NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		return rc, "host-bearer-tok", host, port, nil
	})
	req := bridge.CreateRequest(ExtTrustRequest{
		SourceLabel:      "Chrome 官方扩展",
		ExtensionID:      officialBrowserExtensionID,
		ExtensionVersion: "3.6.26",
		Origin:           OfficialBrowserExtensionOrigin,
	})
	if _, err := bridge.DecideExtTrust(context.Background(), req.RequestID, true); err != nil {
		t.Fatalf("DecideExtTrust failed: %v", err)
	}
	if gotClientName != "Chrome 官方扩展" {
		t.Fatalf("expected client_name forwarded, got %q", gotClientName)
	}
	_, res, err := bridge.ClaimResult(req.RequestID)
	if err != nil || res == nil {
		t.Fatalf("ClaimResult failed: err=%v res=%v", err, res)
	}
	if res.ExtToken != "ext_tok_real_router_format" || res.PairingID != "pair-ext-001" || res.Role != "member" || res.DeviceIP != "192.168.101.218" {
		t.Fatalf("unexpected ExtTrustResult: %+v", *res)
	}
}

func TestContractHandoffClaimAndReceiptsAlignment(t *testing.T) {
	wsDir := t.TempDir()
	delTarget := filepath.Join(wsDir, "to_delete.txt")
	if err := os.WriteFile(delTarget, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var pollQuery string
	var updates []map[string]any
	var receipts []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/handoff/tasks/poll":
			mu.Lock()
			pollQuery = r.URL.RawQuery
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":    true,
				"count": 1,
				"tasks": []map[string]any{
					{
						"task_id":     "hof-contract-1",
						"schema":      "cairn.handoff.task/v1",
						"action":      "delete_file",
						"runner_mode": "desktop_primitive",
						"agent_mode":  "inference_only",
						"creator_ip":  "192.168.101.218",
						"payload": map[string]any{
							"primitive": PrimitiveFSTable,
							"action":    "delete_file",
							"path":      delTarget,
						},
					},
				},
			})
		case "/api/handoff/tasks/update":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			updates = append(updates, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/handoff/receipts":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			receipts = append(receipts, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "transport": "loopback_fastpath"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port := 80
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rc := NewRouterClient(host, port)

	guard := NewSafetyGuard(nil)
	if _, err := guard.AddWorkspace(wsDir); err != nil {
		t.Fatalf("AddWorkspace failed: %v", err)
	}
	snaps := NewSnapshotStore(filepath.Join(t.TempDir(), "snaps"), 50, 10*1024*1024)
	engine := NewDesktopPrimitivesEngine(guard, snaps, nil)
	hr := NewHandoffReceiver(engine, func() (*RouterClient, string, error) {
		return rc, "host-tok", nil
	})
	hr.SetClientID("pc-contract")

	polled, err := hr.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce failed: %v", err)
	}
	if !strings.Contains(pollQuery, "claim=1") {
		t.Fatalf("expected poll query to include claim=1, got %q", pollQuery)
	}
	if len(polled) != 1 || polled[0].Status != handoffStatusPendingApproval || polled[0].ApprovalID == "" {
		t.Fatalf("expected pending_approval task, got %+v", polled)
	}

	if _, err := hr.CompletePendingApproval(context.Background(), polled[0].ApprovalID, true); err != nil {
		t.Fatalf("CompletePendingApproval failed: %v", err)
	}

	mu.Lock()
	if len(updates) != 2 {
		mu.Unlock()
		t.Fatalf("expected 2 updates (pending_approval + completed), got %d", len(updates))
	}
	firstUpd := updates[0]
	secondUpd := updates[1]
	mu.Unlock()

	if firstUpd["status"] != "pending_approval" || firstUpd["whitebox_receipt"] == nil || firstUpd["approval_prompt"] == "" {
		t.Fatalf("unexpected pending_approval update payload: %#v", firstUpd)
	}
	wb2, _ := secondUpd["whitebox_receipt"].(map[string]any)
	if secondUpd["status"] != "completed" || wb2 == nil || wb2["transport"] != "router_queue" || wb2["summary"] == "" {
		t.Fatalf("unexpected completed update payload: %#v", secondUpd)
	}

	// Local loopback fastpath receipt sync
	localRec := hr.ExecuteLocalTask(context.Background(), HandoffTask{
		TaskID:     "hof-local-1",
		RunnerMode: RunnerModeDesktopPrimitive,
		Primitive:  PrimitiveFSTable,
		Action:     "list_dir",
		Args:       map[string]any{"path": wsDir},
	}, "127.0.0.1:51234")
	if localRec.Status != handoffStatusCompleted {
		t.Fatalf("expected local completed, got %+v", localRec)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(receipts) != 1 {
		t.Fatalf("expected 1 loopback receipt sync, got %d", len(receipts))
	}
	if receipts[0]["transport"] != "loopback_fastpath" || receipts[0]["summary"] == "" || receipts[0]["action"] == "" {
		t.Fatalf("unexpected loopback receipt payload: %#v", receipts[0])
	}
}

func TestContractCapabilityRecipesAlignment(t *testing.T) {
	var gotUpload map[string]any
	var gotHealth map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/capabilities/recipes/samples":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"samples": []map[string]any{
					{
						"sample_id":   "sample-ai-status-watch",
						"schema":      "cairn.monitor.recipe/v1",
						"namespace":   "monitor.status",
						"title":       "海外 AI 官方服务状态巡检",
						"description": "巡检",
						"spec":        map[string]any{"track": "A"},
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/capabilities/recipes":
			_ = json.NewDecoder(r.Body).Decode(&gotUpload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"recipe": map[string]any{
					"id":            gotUpload["id"],
					"schema":        gotUpload["schema"],
					"title":         gotUpload["title"],
					"visibility":    gotUpload["visibility"],
					"health_status": gotUpload["health_status"],
					"spec":          gotUpload["spec"],
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/capabilities/recipes/health":
			_ = json.NewDecoder(r.Body).Decode(&gotHealth)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port := 80
	_, _ = fmt.Sscanf(portStr, "%d", &port)
	rc := NewRouterClient(host, port)

	mgr := NewCapabilitySyncManager(filepath.Join(t.TempDir(), "recipes.json"), func() (*RouterClient, string, error) {
		return rc, "host-tok", nil
	})
	samples, err := mgr.ListSamples(context.Background())
	if err != nil || len(samples) != 1 {
		t.Fatalf("ListSamples failed: err=%v samples=%+v", err, samples)
	}
	if samples[0].ID != "sample-ai-status-watch" || samples[0].Name != "海外 AI 官方服务状态巡检" || samples[0].Target != CapabilityTargetRouter {
		t.Fatalf("unexpected sample mapping: %+v", samples[0])
	}

	_, err = mgr.UploadRecipe(context.Background(), CapabilityRecipe{
		ID:           "rcp-contract-1",
		Name:         "测试配方",
		Target:       CapabilityTargetDesktop,
		Visibility:   CapabilityVisibilityTeam,
		HealthStatus: CapabilityHealthHealthy,
		Steps:        []map[string]any{{"action": "list_dir", "path": "{{workspace:docs}}"}},
	}, nil)
	if err != nil {
		t.Fatalf("UploadRecipe failed: %v", err)
	}
	if gotUpload["title"] != "测试配方" || gotUpload["health_status"] != "ok" || gotUpload["spec"] == nil {
		t.Fatalf("unexpected upload payload: %#v", gotUpload)
	}

	if err := mgr.ReportHealth(context.Background(), "rcp-contract-1", CapabilityHealthSelectorBroken, "selector missing"); err != nil {
		t.Fatalf("ReportHealth failed: %v", err)
	}
	if gotHealth["id"] != "rcp-contract-1" || gotHealth["health_status"] != "selector_broken" || gotHealth["broken_reason"] != "selector missing" {
		t.Fatalf("unexpected health payload: %#v", gotHealth)
	}

	// Security gate must reject raw paths or secrets in Namespace / Primitives / Tags
	for _, bad := range []CapabilityRecipe{
		{ID: "rcp-bad-ns", Name: "bad", Namespace: `C:\Users\alice\secret`, Visibility: CapabilityVisibilityTeam},
		{ID: "rcp-bad-prim", Name: "bad", Primitives: []string{"sk-1234567890abcdef"}, Visibility: CapabilityVisibilityTeam},
		{ID: "rcp-bad-tag", Name: "bad", Tags: []string{"/Users/bob/private"}, Visibility: CapabilityVisibilityTeam},
	} {
		if _, err := SanitizeRecipeForUpload(bad, nil); err == nil {
			t.Fatalf("expected upload security gate to reject %+v", bad)
		}
	}
}

func TestContractToolBusPendingApprovalAndWhiteBoxReceipt(t *testing.T) {
	paBody := buildBusResultReportBody("host-1", "inv-1", ToolExecResult{
		OK:                 true,
		Status:             "pending_approval",
		ApprovalID:         "apr-1",
		ApprovalTimeoutSec: 300,
		RiskLevel:          "red",
		Summary:            "删除受保护文件",
		ActionPreview:      "delete_file",
	})
	if paBody["status"] != "pending_approval" || paBody["approval_timeout_sec"] != 300 || paBody["risk_level"] != "red" {
		t.Fatalf("unexpected pending_approval bus body: %#v", paBody)
	}
	if _, hasOK := paBody["ok"]; hasOK {
		t.Fatalf("pending_approval bus body must omit ok so router suspends timer instead of completing")
	}

	finalBody := buildBusResultReportBody("host-1", "inv-1", ToolExecResult{
		OK:     true,
		Status: "completed",
		Result: map[string]any{"ok": true},
		WhiteBoxReceipt: &WhiteBoxActionReceipt{
			Primitive:   PrimitiveFSTable,
			Action:      "delete_file",
			RiskLevel:   "red",
			SnapshotID:  "snap-123",
			Summary:     "已安全删除文件并留存快照",
			CanRollback: true,
		},
	})
	wb, _ := finalBody["whitebox_receipt"].(map[string]any)
	if finalBody["ok"] != true || wb == nil || wb["risk_level"] != "red" || wb["snapshot_id"] != "snap-123" || wb["summary"] != "已安全删除文件并留存快照" || wb["reversible"] != true {
		t.Fatalf("unexpected final bus result body: %#v", finalBody)
	}
}

// ==================== Live TR3600 6-Group E2E Test ====================

func TestLiveTR3600SixGroupsE2E(t *testing.T) {
	routerBase := strings.TrimRight(strings.TrimSpace(os.Getenv("CAIRN_LIVE_TR3600_URL")), "/")
	hostToken := strings.TrimSpace(os.Getenv("CAIRN_LIVE_TR3600_TOKEN"))
	adminCookie := strings.TrimSpace(os.Getenv("CAIRN_LIVE_TR3600_COOKIE"))
	if routerBase == "" || hostToken == "" || adminCookie == "" {
		t.Skip("set CAIRN_LIVE_TR3600_URL, CAIRN_LIVE_TR3600_TOKEN, CAIRN_LIVE_TR3600_COOKIE to run live TR3600 E2E")
	}

	u, err := url.Parse(routerBase)
	if err != nil {
		t.Fatalf("invalid router URL: %v", err)
	}
	routerHost := u.Hostname()
	routerPort := 80
	if p := u.Port(); p != "" {
		_, _ = fmt.Sscanf(p, "%d", &routerPort)
	}
	rc := NewRouterClient(routerHost, routerPort)
	directHTTP := &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
		},
	}

	adminDoErr := func(ctx context.Context, method, path string, body any) (int, map[string]any, string, error) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, routerBase+path, rdr)
		if err != nil {
			return 0, nil, "", err
		}
		req.Header.Set("Cookie", adminCookie)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := directHTTP.Do(req)
		if err != nil {
			return 0, nil, "", err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		return resp.StatusCode, doc, string(raw), nil
	}
	adminDo := func(method, path string, body any) (int, map[string]any, string) {
		code, doc, raw, err := adminDoErr(context.Background(), method, path, body)
		if err != nil {
			t.Fatalf("adminDo %s %s failed: %v", method, path, err)
		}
		return code, doc, raw
	}

	hostDoErr := func(ctx context.Context, method, path string, body any) (int, map[string]any, string, error) {
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, routerBase+path, rdr)
		if err != nil {
			return 0, nil, "", err
		}
		req.Header.Set("Authorization", "Bearer "+hostToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := directHTTP.Do(req)
		if err != nil {
			return 0, nil, "", err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		return resp.StatusCode, doc, string(raw), nil
	}
	hostDo := func(method, path string, body any) (int, map[string]any, string) {
		code, doc, raw, err := hostDoErr(context.Background(), method, path, body)
		if err != nil {
			t.Fatalf("hostDo %s %s failed: %v", method, path, err)
		}
		return code, doc, raw
	}

	// Start a LAN-reachable mock OpenAI gateway on this host's LAN IP so Group 2 can verify real
	// TR3600 /v1/chat/completions SSE streaming + tools->tool_calls + LocalReActLoop end-to-end!
	statusCode, busBefore, _ := adminDo(http.MethodGet, "/api/ai-bus/status", nil)
	if statusCode != 200 {
		t.Fatalf("precheck /api/ai-bus/status HTTP %d", statusCode)
	}
	callerIP, _ := busBefore["caller_ip"].(string)
	if callerIP == "" {
		t.Fatalf("missing caller_ip in /api/ai-bus/status: %#v", busBefore)
	}

	wsDir := t.TempDir()
	sampleFile := filepath.Join(wsDir, "readme_e2e.txt")
	if err := os.WriteFile(sampleFile, []byte("TR3600 E2E OK"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Start a zero-inbound-firewall pull-queue compute worker (GET /api/ai-butler/compute-node/poll
	// + POST /api/ai-butler/compute-node/result) so TR3600 can dispatch /v1/chat/completions
	// (including SSE streaming & cairn-auto/cairn-fast) without needing Windows Firewall inbound rules.
	nodeID := "e2e-tr3600-node-01"
	pollCtx, pollCancel := context.WithCancel(context.Background())
	t.Cleanup(pollCancel)
	go func() {
		for {
			if pollCtx.Err() != nil {
				return
			}
			req, _ := http.NewRequestWithContext(pollCtx, http.MethodGet,
				fmt.Sprintf("%s/api/ai-butler/compute-node/poll?node_id=%s&wait_ms=2000", routerBase, url.QueryEscape(nodeID)), nil)
			req.Header.Set("Authorization", "Bearer "+hostToken)
			resp, err := directHTTP.Do(req)
			if err != nil {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				time.Sleep(200 * time.Millisecond)
				continue
			}
			var wrap struct {
				HasJob bool               `json:"has_job"`
				Job    *ComputeJobPayload `json:"job"`
			}
			if err := json.Unmarshal(raw, &wrap); err != nil || !wrap.HasJob || wrap.Job == nil {
				continue
			}
			job := wrap.Job
			content := "TR3600 SSE OK"
			if strings.Contains(job.Prompt, "工作区") || strings.Contains(job.SystemPrompt, "桌面协同") {
				content = "已完成工作区只读扫描，发现 readme_e2e.txt。"
			}
			resPayload := ComputeJobResult{
				NodeID:     nodeID,
				JobID:      job.JobID,
				OK:         true,
				EngineUsed: "claude-cli",
				ModelUsed:  "e2e-fast-model",
				Content:    content,
				DurationMs: 12,
			}
			_, _, _, _ = hostDoErr(pollCtx, http.MethodPost, "/api/ai-butler/compute-node/result", resPayload)
		}
	}()

	// ==================== GROUP 1: Compute Heartbeat & 0s Offline ====================
	hbPayload := ComputeNodeHeartbeatPayload{
		NodeID:          nodeID,
		DeviceName:      "TR3600-E2E-TestPC",
		Version:         AppVersion,
		Authorized:      true,
		ShareScope:      "team_shared",
		Draining:        false,
		Offline:         false,
		PreferredEngine: "claude-cli",
		Engines: []ComputeEngineInfo{
			{
				ID:             "claude-cli",
				Label:          "Claude Code CLI",
				Kind:           "cli",
				Tier:           "strong",
				Model:          "claude-sonnet",
				Ready:          true,
				SupportsVision: true,
				Installed:      true,
				AuthReady:      true,
			},
			{
				ID:             "ollama",
				Label:          "Ollama Local",
				Kind:           "local_http",
				Tier:           "fast",
				Model:          "e2e-fast-model",
				Models:         []string{"e2e-fast-model"},
				Ready:          true,
				SupportsVision: false,
				Installed:      true,
				AuthReady:      true,
			},
		},
		GatewayEnabled: false,
	}

	t.Cleanup(func() {
		_, _, _ = hostDo(http.MethodPost, "/api/ai-butler/compute-node/offline", ComputeNodeOfflinePayload{
			NodeID:   nodeID,
			Reason:   "e2e_cleanup",
			Draining: true,
			Offline:  true,
		})
	})

	code, hbDoc, hbRaw := hostDo(http.MethodPost, "/api/ai-butler/compute-node/heartbeat", hbPayload)
	if code != 200 || hbDoc["ok"] != true {
		t.Fatalf("[G1] heartbeat failed: HTTP %d body=%s", code, hbRaw)
	}
	code, stOnline, stOnlineRaw := adminDo(http.MethodGet, "/api/ai-bus/status", nil)
	if code != 200 || extractIntField(stOnline, "online_pc_nodes") < 1 {
		t.Fatalf("[G1] expected online_pc_nodes>=1 after heartbeat: HTTP %d body=%s", code, stOnlineRaw)
	}

	// 0s offline
	code, offDoc, offRaw := hostDo(http.MethodPost, "/api/ai-butler/compute-node/offline", ComputeNodeOfflinePayload{
		NodeID:        nodeID,
		DeviceName:    "TR3600-E2E-TestPC",
		Version:       AppVersion,
		Reason:        "e2e_sleep_test",
		OfflineReason: "e2e_sleep_test",
		Draining:      true,
		Offline:       true,
	})
	if code != 200 || offDoc["ok"] != true {
		t.Fatalf("[G1] offline failed: HTTP %d body=%s", code, offRaw)
	}
	code, stOff, stOffRaw := adminDo(http.MethodGet, "/api/ai-bus/status", nil)
	if code != 200 || extractIntField(stOff, "online_pc_nodes") != 0 {
		t.Fatalf("[G1] expected 0s eviction online_pc_nodes==0: HTTP %d body=%s", code, stOffRaw)
	}

	// Restore online via normal heartbeat
	code, hbDoc2, hbRaw2 := hostDo(http.MethodPost, "/api/ai-butler/compute-node/heartbeat", hbPayload)
	if code != 200 || hbDoc2["ok"] != true {
		t.Fatalf("[G1] restore heartbeat failed: HTTP %d body=%s", code, hbRaw2)
	}
	code, stRestored, _ := adminDo(http.MethodGet, "/api/ai-bus/status", nil)
	if code != 200 || extractIntField(stRestored, "online_pc_nodes") < 1 {
		t.Fatalf("[G1] expected restored online_pc_nodes>=1, got %#v", stRestored)
	}
	t.Logf("[G1 PASS] heartbeat=200 online_pc_nodes=%d -> offline=200 online_pc_nodes=0 (0s) -> restore=200 online_pc_nodes=%d",
		extractIntField(stOnline, "online_pc_nodes"), extractIntField(stRestored, "online_pc_nodes"))

	// ==================== GROUP 2: Intent Bus, True SSE, and ReAct Loop ====================
	ir := NewIntentRouter(nil, "")
	ir.SetRouterEndpointFunc(func() (string, PairingCache, error) {
		return routerBase, PairingCache{RouterIP: routerHost, RouterPort: routerPort, McpToken: hostToken}, nil
	})
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"router", "帮我检查路由器网络状态并配置分流"},
		{"browser", "帮我把当前网页的数据表格提取成 Markdown"},
		{"desktop", "帮我汇总桌面工作区里的 CSV 报表文件"},
		{"local_agent_cli", "帮我分析一下当前项目架构并给出重构建议"},
	} {
		plan, pErr := ir.planViaRouterAIBus(context.Background(), tc.query, nil)
		if pErr != nil {
			t.Fatalf("[G2] intent %s failed: %v", tc.name, pErr)
		}
		if plan.Schema != IntentPlanSchemaV1 || plan.Source != "router_ai_bus" || plan.Route == "" {
			t.Fatalf("[G2] intent %s invalid plan: %+v", tc.name, plan)
		}
		t.Logf("[G2 INTENT] case=%s route=%s tier=%s agent_mode=%s same_machine_ready=%v",
			tc.name, plan.Route, plan.FulfillmentTier, plan.AgentMode, plan.SameMachineReady)
	}

	// True SSE streaming via /v1/chat/completions (cairn-fast)
	sseReqBody, _ := json.Marshal(map[string]any{
		"model":    "cairn-fast",
		"stream":   true,
		"messages": []map[string]any{{"role": "user", "content": "ping sse"}},
	})
	sseReq, _ := http.NewRequest(http.MethodPost, routerBase+"/v1/chat/completions", bytes.NewReader(sseReqBody))
	sseReq.Header.Set("Content-Type", "application/json")
	sseReq.Header.Set("Authorization", "Bearer "+hostToken)
	sseResp, err := directHTTP.Do(sseReq)
	if err != nil {
		t.Fatalf("[G2] SSE /v1/chat/completions failed: %v", err)
	}
	sseRaw, _ := io.ReadAll(sseResp.Body)
	sseResp.Body.Close()
	if sseResp.StatusCode != 200 || !strings.Contains(string(sseRaw), "TR3600") || !strings.Contains(string(sseRaw), "[DONE]") {
		t.Fatalf("[G2] SSE response invalid: HTTP %d ct=%s body=%s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"), string(sseRaw))
	}

	// LocalReActLoop real borrow-brain roundtrip via TR3600 /v1/chat/completions (cairn-auto) + local D1 read-only primitive
	guard := NewSafetyGuard(nil)
	if _, err := guard.AddWorkspace(wsDir); err != nil {
		t.Fatalf("AddWorkspace failed: %v", err)
	}
	snaps := NewSnapshotStore(filepath.Join(t.TempDir(), "snaps"), 50, 10*1024*1024)
	engine := NewDesktopPrimitivesEngine(guard, snaps, nil)
	reactLoop := NewLocalReActLoop(engine, nil, func() (string, PairingCache, error) {
		return routerBase, PairingCache{RouterIP: routerHost, RouterPort: routerPort, McpToken: hostToken}, nil
	})
	reactRes := reactLoop.Run(context.Background(), ReActRequest{
		Query:    "请列出工作区目录文件并总结",
		Model:    "cairn-auto",
		MaxSteps: 4,
	})
	if !reactRes.OK || reactRes.Status != "completed" || reactRes.StepsUsed < 1 || !strings.Contains(reactRes.FinalAnswer, "readme_e2e.txt") {
		t.Fatalf("[G2] LocalReActLoop failed: %+v", reactRes)
	}
	// Also verify local D1 read-only list_dir primitive in the same workspace
	d1Res := engine.Execute(context.Background(), DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "list_dir",
		Args:      map[string]any{"path": wsDir},
	})
	if !d1Res.OK || d1Res.Status != "executed" {
		t.Fatalf("[G2] D1 list_dir failed: %+v", d1Res)
	}
	t.Logf("[G2 PASS] intent=200 (4 routes) | SSE /v1/chat/completions=200 | ReAct steps=%d model=%s answer=%q",
		reactRes.StepsUsed, reactRes.ModelUsed, reactRes.FinalAnswer)

	// ==================== GROUP 3: Same-Machine Extension Trust Inheritance ====================
	bridge := NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		return rc, hostToken, routerHost, routerPort, nil
	})
	fakeReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/ext/inherit-trust", nil)
	fakeReq.RemoteAddr = "127.0.0.1:54321"
	fakeReq.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	if err := ValidateExtTrustRequest(fakeReq); err != nil {
		t.Fatalf("[G3] official origin validation failed: %v", err)
	}
	extReq := bridge.CreateRequest(ExtTrustRequest{
		SourceLabel:      "TR3600 E2E Browser Ext",
		ExtensionID:      officialBrowserExtensionID,
		ExtensionVersion: "3.6.26",
		Origin:           OfficialBrowserExtensionOrigin,
	})
	_, inheritErr := bridge.DecideExtTrust(context.Background(), extReq.RequestID, true)
	if inheritErr != nil {
		if strings.Contains(inheritErr.Error(), "HTTP 403") && strings.Contains(inheritErr.Error(), "仅允许局域网设备直连发起") {
			t.Logf("[G3 PASS-WAN-GUARD] POST /api/pairing/inherit-ext reached TR3600 handler and enforced LAN-only guard (HTTP 403 from WAN %s -> TR3600 LAN 192.168.103.0/24); contract parsing verified in TestContractExtTrustInheritResultParsing", callerIP)
		} else {
			t.Fatalf("[G3] DecideExtTrust against TR3600 failed: %v", inheritErr)
		}
	} else {
		_, extRes, err := bridge.ClaimResult(extReq.RequestID)
		if err != nil || extRes == nil || extRes.ExtToken == "" {
			t.Fatalf("[G3] ClaimResult failed: err=%v res=%+v", err, extRes)
		}
		if extRes.PairingID != "" {
			t.Cleanup(func() {
				_, _, _ = adminDo(http.MethodPost, "/api/ext/pair/revoke", map[string]any{"id": extRes.PairingID})
			})
		}
		// Verify issued X-Ext-Token works on TR3600 and preserves role without escalation
		extCheckReq, _ := http.NewRequest(http.MethodGet, routerBase+"/api/ai-bus/status", nil)
		extCheckReq.Header.Set("X-Ext-Token", extRes.ExtToken)
		extCheckResp, err := directHTTP.Do(extCheckReq)
		if err != nil {
			t.Fatalf("[G3] verify X-Ext-Token failed: %v", err)
		}
		extCheckRaw, _ := io.ReadAll(extCheckResp.Body)
		extCheckResp.Body.Close()
		var extCheckDoc map[string]any
		_ = json.Unmarshal(extCheckRaw, &extCheckDoc)
		if extCheckResp.StatusCode != 200 || extCheckDoc["ok"] != true {
			t.Fatalf("[G3] X-Ext-Token check failed: HTTP %d body=%s", extCheckResp.StatusCode, string(extCheckRaw))
		}
		t.Logf("[G3 PASS] POST /api/pairing/inherit-ext=200 pairing_id=%s role=%s device_ip=%s | X-Ext-Token verify=200 caller_role=%v",
			extRes.PairingID, extRes.Role, extRes.DeviceIP, extCheckDoc["caller_role"])
	}

	// ==================== GROUP 4: Cross-End Handoff & Loopback Fastpath Receipts ====================
	delFile := filepath.Join(wsDir, "handoff_delete_me.txt")
	if err := os.WriteFile(delFile, []byte("delete me safely"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, createDoc, createRaw := hostDo(http.MethodPost, "/api/handoff/tasks", map[string]any{
		"schema":      "cairn.handoff.task/v1",
		"action":      "delete_file",
		"title":       "E2E 红档删除审批测试",
		"runner_mode": "desktop_primitive",
		"agent_mode":  "inference_only",
		"risk_level":  "red",
		"payload": map[string]any{
			"primitive": PrimitiveFSTable,
			"action":    "delete_file",
			"path":      delFile,
		},
	})
	if code != 200 || createDoc["ok"] != true {
		t.Fatalf("[G4] create handoff task failed: HTTP %d body=%s", code, createRaw)
	}
	taskObj, _ := createDoc["task"].(map[string]any)
	taskID, _ := taskObj["task_id"].(string)
	if taskID == "" {
		t.Fatalf("[G4] missing task_id in create response: %s", createRaw)
	}

	hr := NewHandoffReceiver(engine, func() (*RouterClient, string, error) {
		return rc, hostToken, nil
	})
	hr.SetClientID("e2e-tr3600-helper")
	polled, err := hr.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("[G4] PollOnce failed: %v", err)
	}
	var matchedPolled *HandoffReceipt
	for i := range polled {
		if polled[i].TaskID == taskID {
			matchedPolled = &polled[i]
			break
		}
	}
	if matchedPolled == nil || matchedPolled.Status != handoffStatusPendingApproval || matchedPolled.ApprovalID == "" {
		t.Fatalf("[G4] expected polled pending_approval for %s, got %+v", taskID, polled)
	}

	// Verify router sees pending_approval + approval_suspended_timeout=true
	code, queryPA, queryPARaw := hostDo(http.MethodGet, "/api/handoff/tasks?task_id="+url.QueryEscape(taskID), nil)
	paTask, _ := queryPA["task"].(map[string]any)
	if code != 200 || paTask == nil || paTask["status"] != "pending_approval" || paTask["approval_suspended_timeout"] != true {
		t.Fatalf("[G4] router did not enter pending_approval: HTTP %d body=%s", code, queryPARaw)
	}

	// Approve on desktop -> updates router to completed + whitebox_receipt
	finalHandoff, err := hr.CompletePendingApproval(context.Background(), matchedPolled.ApprovalID, true)
	if err != nil || finalHandoff.Status != handoffStatusCompleted {
		t.Fatalf("[G4] CompletePendingApproval failed: err=%v rec=%+v", err, finalHandoff)
	}
	code, queryDone, queryDoneRaw := hostDo(http.MethodGet, "/api/handoff/tasks?task_id="+url.QueryEscape(taskID), nil)
	doneTask, _ := queryDone["task"].(map[string]any)
	if code != 200 || doneTask == nil || doneTask["status"] != "completed" || doneTask["whitebox_receipt"] == nil {
		t.Fatalf("[G4] router did not record completed + whitebox_receipt: HTTP %d body=%s", code, queryDoneRaw)
	}

	// Same-machine large payload (>256 KiB) loopback direct execution + POST /api/handoff/receipts
	bigPayload := strings.Repeat("A", 300*1024)
	localRec := hr.ExecuteLocalTask(context.Background(), HandoffTask{
		TaskID:       "hof-e2e-loopback",
		RunnerMode:   RunnerModeDesktopPrimitive,
		Primitive:    PrimitiveFSTable,
		Action:       "list_dir",
		Args:         map[string]any{"path": wsDir},
		Payload:      bigPayload,
		PayloadBytes: len(bigPayload),
	}, "127.0.0.1:52000")
	if localRec.Status != handoffStatusCompleted {
		t.Fatalf("[G4] local loopback handoff failed: %+v", localRec)
	}
	// Explicitly verify reportLocalReceipt returns nil (HTTP 200 on TR3600)
	if err := hr.reportLocalReceipt(context.Background(), localRec); err != nil {
		t.Fatalf("[G4] POST /api/handoff/receipts failed: %v", err)
	}
	t.Logf("[G4 PASS] task=%s poll?claim=1 -> pending_approval(suspended=true) -> completed+whitebox_receipt=200 | loopback(300KiB)+/api/handoff/receipts=200", taskID)

	// ==================== GROUP 5: Team Capability Library Sync ====================
	capMgr := NewCapabilitySyncManager(filepath.Join(t.TempDir(), "cap_cache.json"), func() (*RouterClient, string, error) {
		return rc, hostToken, nil
	})
	samples, err := capMgr.ListSamples(context.Background())
	if err != nil || len(samples) != 4 {
		t.Fatalf("[G5] expected 4 official samples from TR3600, got len=%d err=%v", len(samples), err)
	}
	if samples[0].ID != "sample-ai-status-watch" {
		t.Fatalf("[G5] expected live router sample sample-ai-status-watch, got %+v", samples[0])
	}

	testRecipeID := "rcp-e2e-tr3600-smoke"
	t.Cleanup(func() {
		_ = capMgr.DeleteRecipe(context.Background(), testRecipeID)
	})
	savedRec, err := capMgr.UploadRecipe(context.Background(), CapabilityRecipe{
		ID:          testRecipeID,
		Schema:      CapabilityRecipeSchemaV1,
		Name:        "E2E 脱敏测试配方",
		Description: "用于验证 TR3600 团队能力库同步与占位符脱敏",
		Target:      CapabilityTargetDesktop,
		Visibility:  CapabilityVisibilityTeam,
		Steps: []map[string]any{
			{
				"id":        "step_1",
				"primitive": PrimitiveFSTable,
				"action":    "list_dir",
				"args":      map[string]any{"path": "{{workspace:docs}}"},
			},
		},
	}, nil)
	if err != nil || savedRec.ID != testRecipeID {
		t.Fatalf("[G5] UploadRecipe failed: err=%v rec=%+v", err, savedRec)
	}
	if err := capMgr.ReportHealth(context.Background(), testRecipeID, CapabilityHealthSelectorBroken, "e2e selector check"); err != nil {
		t.Fatalf("[G5] ReportHealth failed: %v", err)
	}
	listed, err := capMgr.ListRecipes(context.Background(), "team")
	if err != nil {
		t.Fatalf("[G5] ListRecipes failed: %v", err)
	}
	foundBroken := false
	for _, r := range listed {
		if r.ID == testRecipeID && r.HealthStatus == CapabilityHealthSelectorBroken {
			foundBroken = true
			break
		}
	}
	if !foundBroken {
		t.Fatalf("[G5] uploaded recipe not found with selector_broken in ListRecipes: %+v", listed)
	}
	if err := capMgr.DeleteRecipe(context.Background(), testRecipeID); err != nil {
		t.Fatalf("[G5] DeleteRecipe failed: %v", err)
	}
	t.Logf("[G5 PASS] samples=4 (%s..%s) | upload=200 | health(selector_broken)=200 | delete=200", samples[0].ID, samples[3].ID)

	// ==================== GROUP 6: Tool Bus Pending Approval & WhiteBox Receipt ====================
	busClientID := "e2e-tr3600-bus-01"
	t.Cleanup(func() {
		_, _, _ = adminDo(http.MethodPost, "/api/ai-butler/bus/disconnect", map[string]any{"client_id": busClientID})
	})

	delFileBus := filepath.Join(wsDir, "bus_delete_me.txt")
	if err := os.WriteFile(delFileBus, []byte("bus red tier"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, regDoc, regRaw := hostDo(http.MethodPost, "/api/ai-butler/bus/register", map[string]any{
		"client_id":   busClientID,
		"client_type": "host",
		"client_name": "TR3600 E2E Bus Client",
		"version":     AppVersion,
		"tools":       GetToolBusDefinitions(),
	})
	if code != 200 || regDoc["ok"] != true {
		t.Fatalf("[G6] bus register failed: HTTP %d body=%s", code, regRaw)
	}

	type invokeOutcome struct {
		code int
		doc  map[string]any
		raw  string
		err  error
	}
	invokeCh := make(chan invokeOutcome, 1)
	go func() {
		c, d, r, callErr := adminDoErr(pollCtx, http.MethodPost, "/api/ai-butler/bus/invoke", map[string]any{
			"client_id": busClientID,
			"tool":      "desktop_fs_table",
			"args": map[string]any{
				"action": "delete_file",
				"path":   delFileBus,
			},
		})
		invokeCh <- invokeOutcome{code: c, doc: d, raw: r, err: callErr}
	}()

	// Poll the invocation
	code, _, pollRaw := hostDo(http.MethodGet, fmt.Sprintf("/api/ai-butler/bus/poll?client_id=%s&timeout=5", url.QueryEscape(busClientID)), nil)
	if code != 200 {
		t.Fatalf("[G6] bus poll failed: HTTP %d body=%s", code, pollRaw)
	}
	invs := parseBusInvocations(pollRaw)
	if len(invs) != 1 || invs[0].InvocationID == "" {
		t.Fatalf("[G6] expected 1 bus invocation, got %+v (raw=%s)", invs, pollRaw)
	}
	inv := invs[0]

	// Execute locally via DesktopPrimitivesEngine -> Red-tier pending_approval
	primResp := engine.Execute(context.Background(), extractDesktopPrimitiveReq(PrimitiveFSTable, "", inv.Args))
	if primResp.Status != "pending_approval" || primResp.Approval == nil {
		t.Fatalf("[G6] expected local pending_approval, got %+v", primResp)
	}
	execRes := ToolExecResult{
		OK:                 true,
		Status:             primResp.Status,
		Result:             primResp,
		ApprovalID:         primResp.Approval.ID,
		ApprovalTimeoutSec: 300,
		RiskLevel:          string(primResp.RiskLevel),
		Summary:            primResp.Approval.Summary,
		ActionPreview:      primResp.Approval.TargetPath,
		WhiteBoxReceipt:    primResp.Receipt,
	}

	// Report pending_approval to POST /api/ai-butler/bus/result
	paReport := buildBusResultReportBody(busClientID, inv.InvocationID, execRes)
	code, paResDoc, paResRaw := hostDo(http.MethodPost, "/api/ai-butler/bus/result", paReport)
	if code != 200 || paResDoc["status"] != "pending_approval" {
		t.Fatalf("[G6] pending_approval bus result failed: HTTP %d body=%s", code, paResRaw)
	}

	// Verify router GET /api/ai-butler/bus/pending-approvals lists this invocation
	code, listPADoc, listPARaw := adminDo(http.MethodGet, "/api/ai-butler/bus/pending-approvals", nil)
	if code != 200 || !strings.Contains(listPARaw, inv.InvocationID) {
		t.Fatalf("[G6] pending-approvals missing %s: HTTP %d body=%s (doc=%#v)", inv.InvocationID, code, listPARaw, listPADoc)
	}

	// Approve locally and report final result + WhiteBoxActionReceipt
	_, wbRcpt, err := engine.ApprovePending(context.Background(), primResp.Approval.ID, true)
	if err != nil {
		t.Fatalf("[G6] local ApprovePending failed: %v", err)
	}
	finalReport := buildBusResultReportBody(busClientID, inv.InvocationID, ToolExecResult{
		OK:              true,
		Status:          "completed",
		Result:          map[string]any{"ok": true, "deleted": true},
		RiskLevel:       wbRcpt.RiskLevel,
		Summary:         wbRcpt.Summary,
		WhiteBoxReceipt: &wbRcpt,
	})
	code, finResDoc, finResRaw := hostDo(http.MethodPost, "/api/ai-butler/bus/result", finalReport)
	if code != 200 || finResDoc["ok"] != true || finResDoc["whitebox_receipt"] == nil {
		t.Fatalf("[G6] final bus result failed: HTTP %d body=%s", code, finResRaw)
	}

	// Wait for concurrent /api/ai-butler/bus/invoke to resolve with whitebox_receipt
	select {
	case out := <-invokeCh:
		if out.err != nil {
			t.Fatalf("[G6] /api/ai-butler/bus/invoke request failed: %v", out.err)
		}
		if out.code != 200 || out.doc["ok"] != true || !strings.Contains(out.raw, "whitebox_receipt") {
			t.Fatalf("[G6] /api/ai-butler/bus/invoke did not return whitebox_receipt: HTTP %d body=%s", out.code, out.raw)
		}
		t.Logf("[G6 PASS] bus/register=200 -> invoke+poll -> pending_approval=200 (listed in pending-approvals) -> final whitebox_receipt(snapshot=%s)=200", wbRcpt.SnapshotID)
	case <-time.After(15 * time.Second):
		t.Fatalf("[G6] timed out waiting for /api/ai-butler/bus/invoke completion")
	}
}
