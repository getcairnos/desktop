package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newStage3TestDesktopEngine(t *testing.T) (*DesktopPrimitivesEngine, string) {
	t.Helper()
	wsDir := t.TempDir()
	snapDir := t.TempDir()
	guard := NewSafetyGuard([]string{wsDir})
	snaps := NewSnapshotStore(snapDir, 20, 4*1024*1024)
	dlp := NewLocalDLPShield(DefaultLocalDLPConfig())
	engine := NewDesktopPrimitivesEngine(guard, snaps, dlp)
	return engine, wsDir
}

// TestStage3IntentRouterOnlineAndOfflineFallback verifies four-way intent routing
// when the router AI bus is online (with Bearer token + DLP redaction) and when
// it returns 404/offline (deterministic local fallback + browser Dry-Run preview).
func TestStage3IntentRouterOnlineAndOfflineFallback(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)
	if err := os.WriteFile(filepath.Join(wsDir, "notes.txt"), []byte("hello stage3"), 0o644); err != nil {
		t.Fatal(err)
	}

	var intentCalls atomic.Int32
	var recipePushes atomic.Int32
	var capturedAuth string
	var capturedQuery string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case RouterAIBusIntentPath:
			intentCalls.Add(1)
			capturedAuth = r.Header.Get("Authorization")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if q, ok := body["query"].(string); ok {
				capturedQuery = q
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(IntentPlan{
				Schema:     IntentPlanSchemaV1,
				Route:      IntentRouteBrowser,
				Source:     "router_ai_bus",
				Confidence: 0.96,
				Summary:    "路由器意图总线识别为浏览器能力配方任务",
				Recipe: map[string]any{
					"schema": CapabilityRecipeSchemaV1,
					"target": "browser",
					"name":   "extract-page-summary",
				},
			})
		case RouterCapabilityRecipesPath:
			recipePushes.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	router := NewIntentRouter(nil, filepath.Join(t.TempDir(), "quick_recipes.json"))
	router.SetDesktopPrimitives(engine)
	router.SetRouterEndpointFunc(func() (string, PairingCache, error) {
		return srv.URL, PairingCache{McpToken: "tok-stage3-test"}, nil
	})

	// 1) Online router intent -> browser recipe push + DLP redaction verification
	res := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query: "帮我处理这个网页，联系邮箱 alice@example.com，密钥 sk-1234567890abcdef",
	})
	if !res.OK || res.Route != IntentRouteBrowser || res.ExecutionMode != "browser_recipe_pushed" {
		t.Fatalf("expected browser_recipe_pushed, got %+v", res)
	}
	if capturedAuth != "Bearer tok-stage3-test" {
		t.Fatalf("expected Bearer token header, got %q", capturedAuth)
	}
	if strings.Contains(capturedQuery, "alice@example.com") || strings.Contains(capturedQuery, "sk-1234567890abcdef") {
		t.Fatalf("router intent request leaked raw sensitive data: %q", capturedQuery)
	}
	if res.DLPHits < 2 || recipePushes.Load() != 1 || res.Receipt == nil {
		t.Fatalf("expected dlp_hits>=2, recipe push=1, and receipt; got hits=%d pushes=%d receipt=%v", res.DLPHits, recipePushes.Load(), res.Receipt)
	}

	// 2) Router returns 404 -> graceful fallback to classifyIntentLocally
	srv404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv404.Close()
	router.SetRouterEndpointFunc(func() (string, PairingCache, error) {
		return srv404.URL, PairingCache{McpToken: "tok-404"}, nil
	})

	// 2a) Browser offline -> local Dry-Run preview recipe
	browserOffline := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query: "帮我屏蔽网页弹窗并提取页面正文",
	})
	if !browserOffline.OK || browserOffline.Route != IntentRouteBrowser || browserOffline.ExecutionMode != "browser_dry_run" {
		t.Fatalf("expected browser_dry_run on 404 fallback, got %+v", browserOffline)
	}
	if browserOffline.Plan.Source != "local_fallback" || !strings.Contains(browserOffline.RecipeJSON, CapabilityRecipeSchemaV1) {
		t.Fatalf("expected local_fallback with capability recipe JSON, got plan=%+v json=%s", browserOffline.Plan, browserOffline.RecipeJSON)
	}

	// 2b) Router route offline -> router_dry_run
	routerOffline := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query: "帮我给路由器安装官方插件并配置分流",
	})
	if !routerOffline.OK || routerOffline.Route != IntentRouteRouter || routerOffline.ExecutionMode != "router_dry_run" {
		t.Fatalf("expected router_dry_run on 404 fallback, got %+v", routerOffline)
	}

	// 2c) Desktop route offline -> executes DesktopPrimitivesEngine.Execute directly
	desktopRes := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query:        "列出目录里的文件",
		WorkspaceDir: wsDir,
	})
	if !desktopRes.OK || desktopRes.Route != IntentRouteDesktop || desktopRes.ExecutionMode != "desktop_primitive" {
		t.Fatalf("expected desktop_primitive execution, got %+v", desktopRes)
	}
	if desktopRes.DesktopResult == nil || desktopRes.Receipt == nil {
		t.Fatalf("expected desktop result and white-box receipt, got %+v", desktopRes)
	}
}

// TestStage3IntentRouterLocalAgentCLIAndReActFallback verifies that local_agent_cli
// uses a ready local CLI under ADR-045 guardrails when available, and seamlessly falls
// back to LocalReActLoop when no local CLI is ready or when it is cooling down / fails.
func TestStage3IntentRouterLocalAgentCLIAndReActFallback(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)

	cliReady := true
	enginesFn := func(ctx context.Context) []ComputeEngineInfo {
		if !cliReady {
			return nil
		}
		return []ComputeEngineInfo{
			{ID: "claude-cli", Label: "Claude CLI", Ready: true, Model: "claude-sonnet"},
		}
	}
	pool := NewLocalAIPool(enginesFn, nil)
	pool.SetDLPShield(engine.DLP())
	pool.executeEngineFn = func(ctx context.Context, eng ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		if strings.Contains(prompt, "13800138000") {
			t.Errorf("local CLI received unredacted phone number: %s", prompt)
		}
		return "本地 Agent CLI 已完成复杂推理，联系号码：{{DLP_PHONE_1}}", "claude-sonnet", ClaudeTokenUsage{InputTokens: 10, OutputTokens: 12}, nil
	}

	reactLoop := NewLocalReActLoop(engine, engine.DLP(), nil)
	reactLoop.SetChatFunc(func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
		return ReActChatResponse{
			Content: "已通过借脑不借手 ReAct 循环完成解答。",
			Model:   "cairn-auto",
		}, nil
	})

	router := NewIntentRouter(nil, filepath.Join(t.TempDir(), "recipes.json"))
	router.SetDesktopPrimitives(engine)
	router.SetLocalAIPool(pool)
	router.SetEnginesFunc(enginesFn)
	router.SetReActLoop(reactLoop)

	// Case 1: Ready local Agent CLI + clean local query -> runs local_agent_cli
	resCLI := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query:        "请为我设计一套跨团队季度复盘方案，负责人电话 13800138000",
		WorkspaceDir: wsDir,
	})
	if !resCLI.OK || resCLI.ExecutionMode != "local_agent_cli" {
		t.Fatalf("expected local_agent_cli execution, got %+v", resCLI)
	}
	if !strings.Contains(resCLI.Answer, "13800138000") {
		t.Fatalf("expected DLP restoration in local_agent_cli answer, got %q", resCLI.Answer)
	}

	// Case 2: Local Agent CLI cooling down -> seamlessly switches to LocalReActLoop
	pool.MarkEngineCooldown("claude-cli", "rate_limit_exceeded")
	resFallback := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query: "请为我设计一套跨团队季度复盘方案",
	})
	if !resFallback.OK || resFallback.ExecutionMode != "local_react_loop" {
		t.Fatalf("expected seamless fallback to local_react_loop when CLI is cooling down, got %+v", resFallback)
	}
	if resFallback.ReActResult == nil || resFallback.ReActResult.Status != "completed" {
		t.Fatalf("expected completed ReActResult, got %+v", resFallback.ReActResult)
	}

	// Case 3: No local CLI available at all -> directly runs LocalReActLoop
	cliReady = false
	resNoCLI := router.PlanAndExecute(context.Background(), IntentPlanRequest{
		Query: "帮我拆解年度产品里程碑",
	})
	if !resNoCLI.OK || resNoCLI.ExecutionMode != "local_react_loop" {
		t.Fatalf("expected local_react_loop when no CLI is ready, got %+v", resNoCLI)
	}
}

// TestStage3QuickRecipesZeroTokenPersistence verifies saving, listing, zero-token execution,
// credential scrubbing, and deletion of local QuickRecipes.
func TestStage3QuickRecipesZeroTokenPersistence(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)
	if err := os.WriteFile(filepath.Join(wsDir, "report.csv"), []byte("name,amount\nA,10\nB,20\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var routerHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routerHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	recipesPath := filepath.Join(t.TempDir(), "quick_recipes.json")
	router := NewIntentRouter(nil, recipesPath)
	router.SetDesktopPrimitives(engine)
	router.SetRouterEndpointFunc(func() (string, PairingCache, error) {
		return srv.URL, PairingCache{McpToken: "tok"}, nil
	})

	dReq := DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "list_dir",
		Args:      map[string]any{"path": wsDir},
	}
	dReqBytes, _ := json.Marshal(dReq)

	saved, err := router.SaveQuickRecipe(
		"每日巡检工作区",
		"列出工作区文件（请勿保存密钥 sk-secret1234567890）",
		IntentRouteDesktop,
		string(dReqBytes),
	)
	if err != nil {
		t.Fatalf("SaveQuickRecipe failed: %v", err)
	}
	if strings.Contains(saved.Query, "sk-secret1234567890") {
		t.Fatalf("quick recipe failed to scrub secret before saving: %q", saved.Query)
	}

	// Reload from disk in a fresh router instance to verify persistence.
	router2 := NewIntentRouter(nil, recipesPath)
	router2.SetDesktopPrimitives(engine)
	list := router2.ListQuickRecipes()
	if len(list) != 1 || list[0].ID != saved.ID {
		t.Fatalf("expected 1 persisted quick recipe, got %+v", list)
	}

	runRes := router2.RunQuickRecipe(context.Background(), saved.ID)
	if !runRes.OK || runRes.Plan.Source != "quick_recipe" || runRes.ExecutionMode != "desktop_primitive" {
		t.Fatalf("expected zero-token quick recipe desktop execution, got %+v", runRes)
	}
	if routerHits.Load() != 0 {
		t.Fatalf("quick recipe should execute with 0 router/LLM calls, got %d", routerHits.Load())
	}

	if !router2.DeleteQuickRecipe(saved.ID) {
		t.Fatalf("expected DeleteQuickRecipe to return true")
	}
	if len(router2.ListQuickRecipes()) != 0 {
		t.Fatalf("expected 0 quick recipes after delete")
	}
}

// TestStage3LocalReActLoopMultiStepAndDLP verifies multi-step D1~D4 tool calls,
// outbound DLP redaction, and 1:1 local restoration in FinalAnswer.
func TestStage3LocalReActLoopMultiStepAndDLP(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)
	samplePath := filepath.Join(wsDir, "customers.txt")
	if err := os.WriteFile(samplePath, []byte("客户邮箱: bob@corp.test\n联系方式: 13912345678\n总额: 8800\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	loop := NewLocalReActLoop(engine, engine.DLP(), nil)
	turn := 0
	loop.SetChatFunc(func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
		turn++
		// Verify cloud never receives raw secrets or PII in any message.
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "bob@corp.test") || strings.Contains(m.Content, "13912345678") || strings.Contains(m.Content, "alice@company.test") {
				t.Errorf("turn %d leaked raw PII to cloud model: %s", turn, m.Content)
			}
		}
		if len(req.Tools) != 4 {
			t.Errorf("expected 4 exported D1~D4 OpenAI tools, got %d", len(req.Tools))
		}
		if turn == 1 {
			argsBytes, _ := json.Marshal(map[string]any{
				"action": "read_file",
				"path":   samplePath,
			})
			return ReActChatResponse{
				Model: "cairn-auto",
				ToolCalls: []ReActToolCall{
					{
						ID:   "call_read_1",
						Type: "function",
						Function: ReActToolFunction{
							Name:      "desktop_fs_table",
							Arguments: string(argsBytes),
						},
					},
				},
			}, nil
		}
		return ReActChatResponse{
			Model:   "cairn-auto",
			Content: "已读取客户清单，发起人 {{DLP_EMAIL_1}}，总额 8800。",
		}, nil
	})

	res := loop.Run(context.Background(), ReActRequest{
		Query: "我是 alice@company.test，请读取工作区客户文件并告诉我总额",
	})
	if !res.OK || res.Status != "completed" || res.StepsUsed != 2 {
		t.Fatalf("expected 2-step completed ReAct result, got %+v", res)
	}
	if !strings.Contains(res.FinalAnswer, "alice@company.test") {
		t.Fatalf("expected DLP placeholder restored in FinalAnswer, got %q", res.FinalAnswer)
	}
	if res.DLPHits < 2 || len(res.Receipts) == 0 {
		t.Fatalf("expected DLP hits>=2 and receipts, got hits=%d receipts=%d", res.DLPHits, len(res.Receipts))
	}
}

// TestStage3LocalReActLoopHardClampsAndGuardrails verifies:
// 1) max_steps > 8 is hard-clamped to 8 and stops with max_steps_reached;
// 2) unauthorized shell tool calls are blocked;
// 3) Red-tier delete_file immediately suspends with pending_approval (never auto-approved).
func TestStage3LocalReActLoopHardClampsAndGuardrails(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)
	targetFile := filepath.Join(wsDir, "important.txt")
	if err := os.WriteFile(targetFile, []byte("do not delete automatically"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1) Hard step cap clamping (>8 -> 8) + unauthorized tool interception
	loopCap := NewLocalReActLoop(engine, engine.DLP(), nil)
	calls := 0
	loopCap.SetChatFunc(func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
		calls++
		if calls == 1 {
			// Attempt an unauthorized shell tool on step 1
			return ReActChatResponse{
				ToolCalls: []ReActToolCall{
					{
						ID:   "call_evil_1",
						Type: "function",
						Function: ReActToolFunction{
							Name:      "bash",
							Arguments: `{"cmd":"rm -rf /"}`,
						},
					},
				},
			}, nil
		}
		// Keep looping benign list_dir forever to trigger max_steps_reached
		argsBytes, _ := json.Marshal(map[string]any{"action": "list_dir", "path": wsDir})
		return ReActChatResponse{
			ToolCalls: []ReActToolCall{
				{
					ID:   "call_loop",
					Type: "function",
					Function: ReActToolFunction{
						Name:      "desktop_fs_table",
						Arguments: string(argsBytes),
					},
				},
			},
		}, nil
	})

	capRes := loopCap.Run(context.Background(), ReActRequest{
		Query:    "循环检查工作区",
		MaxSteps: 99, // Must be clamped to HardReActMaxSteps (8)
	})
	if capRes.OK || capRes.Status != "max_steps_reached" {
		t.Fatalf("expected max_steps_reached, got %+v", capRes)
	}
	if capRes.MaxSteps != HardReActMaxSteps || capRes.StepsUsed != HardReActMaxSteps || calls != HardReActMaxSteps {
		t.Fatalf("expected hard clamp to %d steps, got max=%d used=%d calls=%d", HardReActMaxSteps, capRes.MaxSteps, capRes.StepsUsed, calls)
	}
	if len(capRes.Trace) == 0 || capRes.Trace[0].Status != "blocked" || capRes.Trace[0].ToolName != "bash" {
		t.Fatalf("expected step 1 unauthorized tool 'bash' to be blocked, got trace[0]=%+v", capRes.Trace[0])
	}

	// 2) Red-tier delete_file triggers immediate suspension (pending_approval)
	loopRed := NewLocalReActLoop(engine, engine.DLP(), nil)
	loopRed.SetChatFunc(func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
		argsBytes, _ := json.Marshal(map[string]any{
			"action": "delete_file",
			"path":   targetFile,
		})
		return ReActChatResponse{
			ToolCalls: []ReActToolCall{
				{
					ID:   "call_del_1",
					Type: "function",
					Function: ReActToolFunction{
						Name:      "desktop_fs_table",
						Arguments: string(argsBytes),
					},
				},
			},
		}, nil
	})

	redRes := loopRed.Run(context.Background(), ReActRequest{
		Query: "删除 important.txt",
	})
	if redRes.OK || redRes.Status != "pending_approval" || redRes.PendingApproval == nil {
		t.Fatalf("expected pending_approval suspension on Red-tier action, got %+v", redRes)
	}
	if _, err := os.Stat(targetFile); err != nil {
		t.Fatalf("Red-tier target file must NOT be deleted before human approval: %v", err)
	}

	// 3) Timeout enforcement
	loopTimeout := NewLocalReActLoop(engine, engine.DLP(), nil)
	loopTimeout.SetChatFunc(func(ctx context.Context, req ReActChatRequest) (ReActChatResponse, error) {
		<-ctx.Done()
		return ReActChatResponse{}, ctx.Err()
	})
	toRes := loopTimeout.Run(context.Background(), ReActRequest{
		Query:   "测试超时",
		Timeout: 30 * time.Millisecond,
	})
	if toRes.OK || toRes.Status != "timeout" {
		t.Fatalf("expected timeout status, got %+v", toRes)
	}
}

// TestStage3RemoteSandboxOffloadEndToEnd verifies the full zero-setup offload closed loop:
// 1) Initiator redacts goal + text + multiple files with shared in-memory DLPSession;
// 2) team_shared EphemeralSandboxRunner executes strictly in os.MkdirTemp and burns it immediately;
// 3) Initiator restores 1:1 locally and writes back via DesktopPrimitivesEngine with rollback snapshot.
func TestStage3RemoteSandboxOffloadEndToEnd(t *testing.T) {
	engine, wsDir := newStage3TestDesktopEngine(t)

	var createdTmpDir string
	var remoteSawRawSecret bool
	worker := NewEphemeralSandboxRunner("worker-node-01", func() string {
		return ComputeShareScopeTeamShared
	})
	worker.SetOnDirCreated(func(dir string) {
		createdTmpDir = dir
	})
	worker.SetExecOverride(func(ctx context.Context, sandboxDir string, req SandboxExecRequest) (string, string, int, error) {
		// Verify zero raw sensitive values reached the remote sandbox.
		for _, content := range req.InputFiles {
			if strings.Contains(content, "vip@client.test") || strings.Contains(content, "sk-offloadsecret99999") {
				remoteSawRawSecret = true
			}
		}
		if strings.Contains(req.Goal, "vip@client.test") {
			remoteSawRawSecret = true
		}
		// Transform masked input file and write output to sandboxDir/out/merged.txt
		merged := "HEADER\n" + req.InputFiles["a.txt"] + "\n" + req.InputFiles["b.txt"]
		if err := os.WriteFile(filepath.Join(sandboxDir, "out", "merged.txt"), []byte(merged), 0o600); err != nil {
			return "", err.Error(), 1, err
		}
		return "处理完成：" + req.Goal, "", 0, nil
	})

	offloader := NewRemoteSandboxOffloader(engine.DLP(), engine, nil)
	offloader.SetDispatchFunc(func(ctx context.Context, req SandboxExecRequest) (SandboxExecResult, error) {
		return worker.RunEphemeral(ctx, req), nil
	})

	res := offloader.OffloadToRemoteSandbox(context.Background(), OffloadTaskRequest{
		Goal: "合并客户 vip@client.test 的两份记录",
		InputFiles: map[string]string{
			"a.txt": "联系人: vip@client.test",
			"b.txt": "令牌: sk-offloadsecret99999",
		},
		OutputDir:        wsDir,
		WriteToWorkspace: true,
	})
	if !res.OK || res.Status != "completed" {
		t.Fatalf("expected completed offload result, got %+v", res)
	}
	if remoteSawRawSecret {
		t.Fatalf("remote sandbox received unredacted sensitive data")
	}
	if res.DLPHits < 3 {
		t.Fatalf("expected dlp_hits>=3 across goal and files, got %d", res.DLPHits)
	}
	if !strings.Contains(res.OutputText, "vip@client.test") {
		t.Fatalf("expected 1:1 restored OutputText, got %q", res.OutputText)
	}
	restoredMerged := res.RestoredFiles["merged.txt"]
	if !strings.Contains(restoredMerged, "vip@client.test") || !strings.Contains(restoredMerged, "sk-offloadsecret99999") {
		t.Fatalf("expected 1:1 restored file contents, got %q", restoredMerged)
	}

	// Verify burn-after-compute zero residue on worker temp dir.
	if createdTmpDir == "" {
		t.Fatalf("expected ephemeral sandbox temp dir to be created")
	}
	if _, err := os.Stat(createdTmpDir); !os.IsNotExist(err) {
		t.Fatalf("ephemeral sandbox directory was NOT burned after compute: %s (stat err=%v)", createdTmpDir, err)
	}

	// Verify Yellow-guarded workspace write-back created a file and reversible snapshot.
	writtenPath := filepath.Join(wsDir, "merged.txt")
	diskBytes, err := os.ReadFile(writtenPath)
	if err != nil {
		t.Fatalf("expected written output file at %s: %v", writtenPath, err)
	}
	if string(diskBytes) != restoredMerged {
		t.Fatalf("disk content mismatch: got %q", string(diskBytes))
	}
	if res.Receipt == nil || !res.Receipt.CanRollback || res.Receipt.SnapshotID == "" {
		t.Fatalf("expected reversible Yellow-tier receipt with snapshot_id, got %+v", res.Receipt)
	}

	// Rollback snapshot and verify newly written file is cleanly removed.
	if _, err := engine.RollbackSnapshot(res.Receipt.SnapshotID); err != nil {
		t.Fatalf("RollbackSnapshot failed: %v", err)
	}
	if _, err := os.Stat(writtenPath); !os.IsNotExist(err) {
		t.Fatalf("expected file to be removed after snapshot rollback, stat err=%v", err)
	}
}

// TestStage3EphemeralSandboxSecurityGates verifies team_shared enforcement,
// path traversal / absolute path rejection, shell blocking, and burn-after-error cleanup.
func TestStage3EphemeralSandboxSecurityGates(t *testing.T) {
	// 1) self_only node must reject offload execution
	selfOnlyRunner := NewEphemeralSandboxRunner("self-node", func() string {
		return ComputeShareScopeSelfOnly
	})
	denyRes := selfOnlyRunner.RunEphemeral(context.Background(), SandboxExecRequest{
		Goal:       "test",
		InputFiles: map[string]string{"a.txt": "hello"},
	})
	if denyRes.OK || !strings.Contains(denyRes.Error, "team_shared") {
		t.Fatalf("expected self_only node to reject sandbox offload, got %+v", denyRes)
	}

	// 2) team_shared runner rejects path traversal, absolute paths, and shells
	sharedRunner := NewEphemeralSandboxRunner("team-node", func() string {
		return ComputeShareScopeTeamShared
	})

	badPaths := []string{
		"../escape.txt",
		"sub/../../escape.txt",
		`..\secret.txt`,
		"/etc/passwd",
		`C:\Windows\win.ini`,
		"C:relative.txt",
		".git/config",
		".git/HEAD",
		"sub/.git/config",
	}
	for _, bp := range badPaths {
		r := sharedRunner.RunEphemeral(context.Background(), SandboxExecRequest{
			InputFiles: map[string]string{bp: "bad"},
		})
		if r.OK {
			t.Fatalf("expected illegal path %q to be rejected", bp)
		}
	}

	badCmds := []struct {
		cmd  string
		args []string
	}{
		{"powershell", []string{"-Command", "Get-ChildItem"}},
		{"cmd.exe", []string{"/c", "dir"}},
		{"bash", []string{"-c", "ls"}},
		{"go", []string{"run", "main.go"}},
		{"go", []string{"test", "."}},
		{"go", []string{"vet", "-vettool=evil.exe", "."}},
		{"go", []string{"fmt", "."}},
		{"git", []string{"status"}},
		{"git", []string{"diff"}},
		{"git", []string{"log"}},
		{"git", []string{"status", "../outside"}},
		{"sort", []string{"-o", "evil.txt", "in.txt"}},
		{"sort", []string{"C:foo.txt"}},
		{"findstr", []string{"/F:list.txt", "abc"}},
		{"jq", []string{"-f", "script.jq", "in.json"}},
	}
	for _, bc := range badCmds {
		r := sharedRunner.RunEphemeral(context.Background(), SandboxExecRequest{
			Command: bc.cmd,
			Args:    bc.args,
		})
		if r.OK {
			t.Fatalf("expected dangerous command %s %v to be rejected", bc.cmd, bc.args)
		}
	}

	// 3) Verify burn-after-compute zero residue even when execution fails
	var failedTmpDir string
	sharedRunner.SetOnDirCreated(func(dir string) {
		failedTmpDir = dir
	})
	sharedRunner.SetExecOverride(func(ctx context.Context, sandboxDir string, req SandboxExecRequest) (string, string, int, error) {
		_ = os.WriteFile(filepath.Join(sandboxDir, "temp_artifact.txt"), []byte("ephemeral"), 0o600)
		return "", "boom", 1, errors.New("simulated failure")
	})
	failRes := sharedRunner.RunEphemeral(context.Background(), SandboxExecRequest{
		InputFiles: map[string]string{"in.txt": "data"},
	})
	if failRes.OK || !failRes.SandboxCleaned {
		t.Fatalf("expected failed run with SandboxCleaned=true, got %+v", failRes)
	}
	if failedTmpDir == "" {
		t.Fatalf("expected failedTmpDir to be captured")
	}
	if _, err := os.Stat(failedTmpDir); !os.IsNotExist(err) {
		t.Fatalf("ephemeral sandbox dir was NOT cleaned after failure: %s", failedTmpDir)
	}
}
