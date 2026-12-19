package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHelperSettingsP2DefaultsAndUpgrade(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "helper_settings.json")

	// Missing file -> safe defaults: ComputeShareAuthorized=false, PreflightGuardEnabled=true
	def := ReadHelperSettingsAt(p)
	if def.ComputeShareAuthorized {
		t.Fatalf("expected ComputeShareAuthorized default false")
	}
	if !def.PreflightGuardEnabled {
		t.Fatalf("expected PreflightGuardEnabled default true")
	}
	if def.PreferredComputeEngine != "auto" {
		t.Fatalf("expected PreferredComputeEngine auto, got %q", def.PreferredComputeEngine)
	}

	// Upgrading from P1 JSON without P2 fields -> PreflightGuardEnabled must still default to true!
	if err := os.WriteFile(p, []byte(`{"target_region":"US-West","mute_notifications":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	upg := ReadHelperSettingsAt(p)
	if upg.TargetRegion != "US-West" || !upg.MuteNotifications {
		t.Fatalf("unexpected upgraded P1 fields: %+v", upg)
	}
	if !upg.PreflightGuardEnabled {
		t.Fatalf("upgrading from P1 config must keep PreflightGuardEnabled=true by default")
	}
	if upg.ComputeShareAuthorized {
		t.Fatalf("upgrading from P1 config must keep ComputeShareAuthorized=false")
	}

	// Explicit false on PreflightGuardEnabled and true on ComputeShareAuthorized must persist
	upg.PreflightGuardEnabled = false
	upg.ComputeShareAuthorized = true
	upg.PreferredComputeEngine = "claude-cli"
	if err := SaveHelperSettingsAt(p, upg); err != nil {
		t.Fatal(err)
	}
	reloaded := ReadHelperSettingsAt(p)
	if reloaded.PreflightGuardEnabled {
		t.Fatalf("expected PreflightGuardEnabled=false after explicit save")
	}
	if !reloaded.ComputeShareAuthorized || reloaded.PreferredComputeEngine != "claude-cli" {
		t.Fatalf("unexpected reloaded settings: %+v", reloaded)
	}
}

func TestScanComputeEnginesAllFiveAndDesktopExclusion(t *testing.T) {
	tmp := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(tmp, "user"),
		AppData:      filepath.Join(tmp, "appdata"),
		LocalAppData: filepath.Join(tmp, "localappdata"),
	}

	// 1. Ensure AnthropicClaude\claude.exe (Desktop GUI) and MCP-only .claude.json are NOT mistaken for ready claude-cli
	desktopGUI := filepath.Join(env.LocalAppData, "AnthropicClaude", "claude.exe")
	_ = os.MkdirAll(filepath.Dir(desktopGUI), 0755)
	_ = os.WriteFile(desktopGUI, []byte("gui"), 0644)
	_ = os.MkdirAll(env.UserProfile, 0755)
	_ = os.WriteFile(filepath.Join(env.UserProfile, ".claude.json"), []byte(`{"mcpServers":{"cairn":{"url":"http://192.168.101.1/mcp"}}}`), 0600)

	noLookPath := func(file string) (string, error) {
		if strings.HasPrefix(file, "claude") {
			return desktopGUI, nil // Even if PATH had AnthropicClaude, it must be excluded!
		}
		return "", os.ErrNotExist
	}

	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:7b"},{"name":"llama3.2:3b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ollamaSrv.Close()

	lmsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-r1-distill-qwen-7b"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer lmsSrv.Close()

	opts := ComputeScannerOptions{
		Env:             env,
		OllamaBaseURL:   ollamaSrv.URL,
		LMStudioBaseURL: lmsSrv.URL,
		LookPathFn:      noLookPath,
		ExtraEnv: map[string]string{
			"ANTHROPIC_API_KEY":    "",
			"OPENAI_API_KEY":       "",
			"GEMINI_API_KEY":       "",
			"GOOGLE_API_KEY":       "",
			"CODEBUDDY_API_KEY":    "",
			"CODEBUDDY_AUTH_TOKEN": "",
			"CODEBUDDY_CONFIG_DIR": "",
		},
	}

	engines := ScanComputeEnginesWithOptions(context.Background(), opts)
	if len(engines) != 6 {
		t.Fatalf("expected 6 engines, got %d", len(engines))
	}
	if engines[0].Installed || engines[0].AuthReady || engines[0].Ready {
		t.Fatalf("expected AnthropicClaude GUI & MCP-only .claude.json NOT to mark claude-cli installed/authReady: %+v", engines[0])
	}
	if engines[3].ID != "codebuddy-cli" || engines[3].Installed || engines[3].Ready {
		t.Fatalf("expected codebuddy-cli not installed/ready initially, got %+v", engines[3])
	}
	if !engines[4].Ready || engines[4].Model != "qwen2.5:7b" {
		t.Fatalf("expected ollama ready with qwen2.5:7b, got %+v", engines[4])
	}
	if !engines[5].Ready || engines[5].Model != "deepseek-r1-distill-qwen-7b" {
		t.Fatalf("expected lm-studio ready, got %+v", engines[5])
	}

	// 2. Now populate real CLI files + official auth files for claude-cli, codex-cli, gemini-cli, codebuddy-cli
	npmDir := filepath.Join(env.AppData, "npm")
	_ = os.MkdirAll(npmDir, 0755)
	for _, name := range []string{"claude.cmd", "codex.cmd", "gemini.cmd", "codebuddy.cmd"} {
		_ = os.WriteFile(filepath.Join(npmDir, name), []byte("@echo off\r\n"), 0644)
	}
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".claude"), 0755)
	_ = os.WriteFile(filepath.Join(env.UserProfile, ".claude", ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0600)
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".codex"), 0755)
	_ = os.WriteFile(filepath.Join(env.UserProfile, ".codex", "auth.json"), []byte(`{"tokens":{"access_token":"tok"}}`), 0600)
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".gemini"), 0755)
	_ = os.WriteFile(filepath.Join(env.UserProfile, ".gemini", "oauth_creds.json"), []byte(`{"refresh_token":"tok"}`), 0600)
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".codebuddy"), 0755)
	_ = os.WriteFile(filepath.Join(env.UserProfile, ".codebuddy", "settings.json"), []byte(`{"language":"Simplified Chinese"}`), 0600)

	engines2 := ScanComputeEnginesWithOptions(context.Background(), opts)
	for i, wantID := range []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"} {
		if engines2[i].ID != wantID || !engines2[i].Ready {
			t.Fatalf("expected engine[%d] (%s) ready=true, got %+v", i, wantID, engines2[i])
		}
	}
}

func TestExecuteComputeJobCLIStdinAndLocalHTTP(t *testing.T) {
	tmp := t.TempDir()
	// Create a mock claude.cmd on Windows that reads stdin and echoes a marker proving stdin delivery
	fakeClaudeCmd := filepath.Join(tmp, "claude.cmd")
	script := "@echo off\r\nfindstr /C:\"DNS\" >nul\r\nif %errorlevel%==0 (\r\n  echo CLI_STDIN_OK: DNS latency analyzed\r\n) else (\r\n  echo CLI_STDIN_MISS\r\n)\r\n"
	if err := os.WriteFile(fakeClaudeCmd, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/chat" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"OLLAMA_OK model=` + firstString(body, "model") + `"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ollamaSrv.Close()

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, Installed: true, AuthReady: true, CommandPath: fakeClaudeCmd},
		{ID: "ollama", Label: "Ollama", Kind: "local_http", Model: "qwen2.5:7b", Ready: true, Installed: true, AuthReady: true, CommandPath: ollamaSrv.URL},
	}

	// 1. Default auto priority picks claude-cli and pipes prompt strictly via stdin
	resCLI := ExecuteComputeJob(context.Background(), "host-test", ComputeJobPayload{
		JobID:  "job-cli-1",
		Prompt: "请诊断路由器 DNS 解析抖动原因",
	}, "auto", engines, ollamaSrv.Client())
	if !resCLI.OK || resCLI.EngineUsed != "claude-cli" || !strings.Contains(resCLI.Content, "CLI_STDIN_OK") {
		t.Fatalf("unexpected CLI job result: %+v", resCLI)
	}

	// 2. Explicit requested_model "ollama:llama3.2" routes to Ollama with sub-model override
	resOllama := ExecuteComputeJob(context.Background(), "host-test", ComputeJobPayload{
		JobID:          "job-ollama-2",
		RequestedModel: "ollama:llama3.2",
		Prompt:         "ping test",
	}, "auto", engines, ollamaSrv.Client())
	if !resOllama.OK || resOllama.EngineUsed != "ollama" || !strings.Contains(resOllama.Content, "OLLAMA_OK model=llama3.2") {
		t.Fatalf("unexpected Ollama job result: %+v", resOllama)
	}
}

func TestComputeBridgeOutboundHeartbeatPollResultAndAuthGate(t *testing.T) {
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen2.5:7b"}]}`))
		case "/api/chat":
			_, _ = w.Write([]byte(`{"message":{"content":"诊断结论：上游线路抖动，建议切备用线"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ollamaSrv.Close()

	var hbCount atomic.Int32
	var pollCount atomic.Int32
	var gotResult ComputeJobResult
	var lastAuthFlag atomic.Bool

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk5_test_token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error":"unauthorized"}`))
			return
		}
		switch r.URL.Path {
		case "/api/ai-butler/compute-node/heartbeat":
			hbCount.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if b, ok := body["authorized"].(bool); ok {
				lastAuthFlag.Store(b)
			}
			_, _ = w.Write([]byte(`{"ok":true,"ttl_sec":60,"prefer_desktop_compute":true}`))
		case "/api/ai-butler/compute-node/poll":
			n := pollCount.Add(1)
			if n == 1 {
				_, _ = w.Write([]byte(`{"ok":true,"has_job":true,"job":{"job_id":"job_99","timeout_ms":10000,"preferred_engine":"ollama","prompt":"分析丢包"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"has_job":false}`))
		case "/api/ai-butler/compute-node/result":
			_ = json.NewDecoder(r.Body).Decode(&gotResult)
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	authorized := false
	mgr := NewComputeBridgeManager("host-unit", "成蹊测试机", func() (bool, string) {
		return authorized, "ollama"
	})
	mgr.scannerOpts = ComputeScannerOptions{
		Env:             PathsEnv{UserProfile: t.TempDir()},
		OllamaBaseURL:   ollamaSrv.URL,
		LMStudioBaseURL: "http://127.0.0.1:1", // closed
		LookPathFn:      func(string) (string, error) { return "", os.ErrNotExist },
	}

	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	creds := PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_test_token"}

	// Gate check: when authorized == false, heartbeat reports authorized=false and PollAndExecuteOnce refuses to poll!
	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("heartbeat failed: %v", err)
	}
	if lastAuthFlag.Load() {
		t.Fatalf("expected heartbeat authorized=false")
	}
	ran, err := mgr.PollAndExecuteOnce(context.Background(), creds, rc)
	if err != nil || ran || pollCount.Load() != 0 {
		t.Fatalf("expected zero poll requests when authorized=false, ran=%v pollCount=%d err=%v", ran, pollCount.Load(), err)
	}

	// Turn ON authorization -> heartbeat reports authorized=true and PollAndExecuteOnce executes job_99 & submits result!
	authorized = true
	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("heartbeat 2 failed: %v", err)
	}
	if !lastAuthFlag.Load() {
		t.Fatalf("expected heartbeat authorized=true")
	}
	ran, err = mgr.PollAndExecuteOnce(context.Background(), creds, rc)
	if err != nil || !ran {
		t.Fatalf("expected job execution when authorized=true, ran=%v err=%v", ran, err)
	}
	if !gotResult.OK || gotResult.JobID != "job_99" || gotResult.EngineUsed != "ollama" || !strings.Contains(gotResult.Content, "建议切备用线") {
		t.Fatalf("unexpected submitted ComputeJobResult: %+v", gotResult)
	}
	st := mgr.Status(context.Background(), false)
	if st.CompletedJobs != 1 || len(st.AuditLogs) != 1 || st.AuditLogs[0].JobID != "job_99" {
		t.Fatalf("expected 1 white-box audit log for job_99, got %+v", st)
	}
}

func TestPreflightEdgeTrackerAndWin32Snapshot(t *testing.T) {
	// 1. Live Win32 CreateToolhelp32Snapshot smoke test
	realProcs, err := snapshotRunningProcesses()
	if err != nil || len(realProcs) < 5 {
		t.Fatalf("expected Win32 CreateToolhelp32Snapshot to list running processes, count=%d err=%v", len(realProcs), err)
	}

	// 2. Edge deduplication test (Electron multi-process safe)
	tracker := NewPreflightEdgeTracker(DefaultWatchedAIApps, 10*time.Second)
	t0 := time.Now()

	// Seed snapshot: Cursor.exe already running at startup -> must NOT trigger launch alert
	launched, running := tracker.Update([]RunningProcessInfo{
		{PID: 100, ExeName: "explorer.exe"},
		{PID: 200, ExeName: "Cursor.exe"},
	}, t0)
	if len(launched) != 0 || len(running) != 1 || running[0] != "Cursor.exe" {
		t.Fatalf("seed should not trigger launch: launched=%v running=%v", launched, running)
	}

	// User launches Claude.exe (spawning 3 Electron processes simultaneously) -> must trigger ONCE
	launched, running = tracker.Update([]RunningProcessInfo{
		{PID: 100, ExeName: "explorer.exe"},
		{PID: 200, ExeName: "Cursor.exe"},
		{PID: 301, ExeName: "claude.exe"},
		{PID: 302, ExeName: "Claude.exe"},
		{PID: 303, ExeName: "Claude.exe"},
	}, t0.Add(3*time.Second))
	if len(launched) != 1 || launched[0] != "Claude.exe" || len(running) != 2 {
		t.Fatalf("expected single Claude.exe launch edge, got launched=%v running=%v", launched, running)
	}

	// Claude.exe spawns another renderer PID 30s later while still open -> must NOT re-trigger!
	launched, _ = tracker.Update([]RunningProcessInfo{
		{PID: 301, ExeName: "Claude.exe"},
		{PID: 399, ExeName: "Claude.exe"},
	}, t0.Add(35*time.Second))
	if len(launched) != 0 {
		t.Fatalf("expected zero triggers while Claude.exe remained open, got %v", launched)
	}

	// Claude.exe closes completely, then user launches it again after cooldown -> triggers again!
	_, _ = tracker.Update([]RunningProcessInfo{{PID: 100, ExeName: "explorer.exe"}}, t0.Add(40*time.Second))
	launched, _ = tracker.Update([]RunningProcessInfo{
		{PID: 100, ExeName: "explorer.exe"},
		{PID: 500, ExeName: "Claude.exe"},
	}, t0.Add(45*time.Second))
	if len(launched) != 1 || launched[0] != "Claude.exe" {
		t.Fatalf("expected relaunch after close to trigger again, got %v", launched)
	}
}

func TestPreflightGuardRouterVerdictsAndFallback(t *testing.T) {
	mode := "safe"
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/preflight-check" {
			http.NotFound(w, r)
			return
		}
		switch mode {
		case "safe":
			_, _ = w.Write([]byte(`{"ok":true,"app":"Claude.exe","target_domain":"claude.ai","verdict":"safe","device_managed":true,"ai_egress_ok":true,"slot_id":"slot_12","slot_name":"kk","exit_country_code":"US","exit_country":"美国","iana_tz":"America/Chicago","latency_ms":95,"risks":[]}`))
		case "block":
			_, _ = w.Write([]byte(`{"ok":true,"app":"Claude.exe","target_domain":"claude.ai","verdict":"block_recommended","device_managed":false,"ai_egress_ok":false,"risks":["本机尚未加入路由器代理纳管，海外 AI 请求可能直接裸连暴露真实 IP"],"quick_fix":{"action":"manage_device_access","label":"一键纳管本机并走安全线路","params":{"device_ip":"192.168.101.218","policy":"allow"}},"jump_target":{"tab":"devices","selector":"#devicesTable"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_tok"}

	var balloons []string
	localTZ := "Central Standard Time"
	mgr := NewPreflightGuardManager(
		func() bool { return true },
		func() bool { return false },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
		func(ctx context.Context) EnvSyncStatus {
			return EnvSyncStatus{
				CurrentTimezone: localTZ,
				ExitGeo:         ExitGeoInfo{Detected: true, CountryCode: "CN", IP: "114.114.114.114"},
			}
		},
		func(title, body string) {
			balloons = append(balloons, title+": "+body)
		},
	)
	mgr.clientOverride = rc
	mgr.localTZFn = func() string { return localTZ }

	// 1. Safe verdict + aligned timezone -> silent green log, zero balloon!
	r1 := mgr.RunCheck(context.Background(), "Claude.exe", "auto")
	if r1.Verdict != "safe" || len(balloons) != 0 || mgr.Status().ActiveAlert != nil {
		t.Fatalf("expected silent safe check, got res=%+v balloons=%v", r1, balloons)
	}

	// 2. Router safe + local China Standard Time -> automatically upgrades to warning with TimezoneMismatch=true!
	localTZ = "China Standard Time"
	r2 := mgr.RunCheck(context.Background(), "Claude.exe", "auto")
	if r2.Verdict != "warning" || !r2.TimezoneMismatch || len(balloons) != 1 {
		t.Fatalf("expected timezone mismatch warning + 1 balloon, got res=%+v balloons=%v", r2, balloons)
	}

	// 3. Router block_recommended -> sets ActiveAlert with QuickFix & spotlight JumpURL
	mode = "block"
	r3 := mgr.RunCheck(context.Background(), "Claude.exe", "auto")
	if r3.Verdict != "block_recommended" || r3.QuickFix == nil || r3.QuickFix.Action != "manage_device_access" {
		t.Fatalf("expected block_recommended with quick_fix, got %+v", r3)
	}
	if !strings.Contains(r3.Jump.JumpURL, "#jump?") {
		t.Fatalf("expected spotlight jump URL, got %q", r3.Jump.JumpURL)
	}

	// 4. Router 404 -> graceful local fallback catches CN bare connection!
	mode = "404"
	r4 := mgr.RunCheck(context.Background(), "Cursor.exe", "manual")
	if r4.Source != "local_fallback" || r4.Verdict != "block_recommended" {
		t.Fatalf("expected local_fallback block_recommended on CN exit, got %+v", r4)
	}
}
