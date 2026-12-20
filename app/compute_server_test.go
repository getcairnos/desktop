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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHelperSettingsComputeGatewayDefaultsAndUpgrade(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "helper_settings.json")

	// Missing file -> safe defaults
	def := ReadHelperSettingsAt(p)
	if def.ComputeGatewayEnabled {
		t.Fatalf("expected ComputeGatewayEnabled default false")
	}
	if def.ComputeGatewayPort != DefaultComputeGatewayPort {
		t.Fatalf("expected ComputeGatewayPort %d, got %d", DefaultComputeGatewayPort, def.ComputeGatewayPort)
	}
	if !def.ComputeGatewayDisableTools {
		t.Fatalf("expected ComputeGatewayDisableTools default true (pure chat mode)")
	}
	if !def.ComputeGatewaySessionCache {
		t.Fatalf("expected ComputeGatewaySessionCache default true")
	}
	if !def.ComputeGatewayKeepAwake {
		t.Fatalf("expected ComputeGatewayKeepAwake default true")
	}

	// Upgrading from legacy JSON with only compute_share_authorized=true -> must auto-align ComputeGatewayEnabled=true
	// while preserving DisableTools=true, SessionCache=true & port 18787
	if err := os.WriteFile(p, []byte(`{"target_region":"US-West","compute_share_authorized":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	upg := ReadHelperSettingsAt(p)
	if !upg.ComputeShareAuthorized || !upg.ComputeGatewayEnabled {
		t.Fatalf("upgraded config must align both ComputeShareAuthorized & ComputeGatewayEnabled to true, got auth=%v gw=%v", upg.ComputeShareAuthorized, upg.ComputeGatewayEnabled)
	}
	if upg.ComputeGatewayPort != DefaultComputeGatewayPort {
		t.Fatalf("upgraded config must default ComputeGatewayPort=%d, got %d", DefaultComputeGatewayPort, upg.ComputeGatewayPort)
	}
	if !upg.ComputeGatewayDisableTools {
		t.Fatalf("upgraded config must default ComputeGatewayDisableTools=true")
	}
	if !upg.ComputeGatewaySessionCache {
		t.Fatalf("upgraded config must default ComputeGatewaySessionCache=true")
	}
	if !upg.ComputeGatewayKeepAwake {
		t.Fatalf("upgraded config must default ComputeGatewayKeepAwake=true")
	}

	// Upgrading from legacy JSON with only compute_gateway_enabled=true -> must auto-align ComputeShareAuthorized=true
	if err := os.WriteFile(p, []byte(`{"compute_gateway_enabled":true,"compute_share_authorized":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	upg2 := ReadHelperSettingsAt(p)
	if !upg2.ComputeShareAuthorized || !upg2.ComputeGatewayEnabled {
		t.Fatalf("legacy split config must align both flags to true, got auth=%v gw=%v", upg2.ComputeShareAuthorized, upg2.ComputeGatewayEnabled)
	}

	// Explicit false on DisableTools & SessionCache + custom port & token must persist
	upg.ComputeGatewayEnabled = true
	upg.ComputeGatewayPort = 19888
	upg.ComputeGatewayToken = "sk-cairn-testtoken123"
	upg.ComputeGatewayDisableTools = false
	upg.ComputeGatewaySessionCache = false
	upg.ComputeGatewayKeepAwake = false
	if err := SaveHelperSettingsAt(p, upg); err != nil {
		t.Fatal(err)
	}
	reloaded := ReadHelperSettingsAt(p)
	if !reloaded.ComputeGatewayEnabled || reloaded.ComputeGatewayPort != 19888 || reloaded.ComputeGatewayToken != "sk-cairn-testtoken123" || reloaded.ComputeGatewayDisableTools || reloaded.ComputeGatewaySessionCache || reloaded.ComputeGatewayKeepAwake {
		t.Fatalf("unexpected reloaded gateway settings: %+v", reloaded)
	}
}

func TestBuildClaudeCLIArgsDefaultAndFullMode(t *testing.T) {
	// 1. Stream + pure chat mode + sonnet
	args := buildClaudeCLIArgs(true, "sonnet", true)
	want := []string{"-p", "--no-session-persistence", "--output-format", "stream-json", "--verbose", "--tools", "", "--model", "sonnet"}
	if !slices.Equal(args, want) {
		t.Fatalf("unexpected stream pure-chat args:\ngot:  %#v\nwant: %#v", args, want)
	}

	// 2. Non-stream + pure chat mode + default model (claude-code / claude-cli)
	args2 := buildClaudeCLIArgs(false, "", true)
	want2 := []string{"-p", "--no-session-persistence", "--output-format", "text", "--tools", ""}
	if !slices.Equal(args2, want2) {
		t.Fatalf("unexpected non-stream pure-chat args:\ngot:  %#v\nwant: %#v", args2, want2)
	}

	// 3. Full Claude Code mode (disableTools=false): must NOT pass --tools, must still pass --no-session-persistence
	args3 := buildClaudeCLIArgs(true, "", false)
	if slices.Contains(args3, "--tools") {
		t.Fatalf("expected --tools to be omitted when disableTools=false, got %#v", args3)
	}
	if !slices.Contains(args3, "--no-session-persistence") {
		t.Fatalf("expected --no-session-persistence to always be set, got %#v", args3)
	}
}

func TestClaudeStreamParserIncrementalAndDedup(t *testing.T) {
	// Case 1: incremental deltas + trailing assistant + trailing result -> zero duplicate text
	p := &claudeStreamParser{}
	lines := []string{
		"not a json line at all",
		`{"type":"system","subtype":"init","session_id":"abc"}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hello "}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Cairn!"}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello Cairn!"}]}}`,
		`{"type":"result","subtype":"success","result":"Hello Cairn!"}`,
	}
	var got strings.Builder
	for _, l := range lines {
		delta, isErr, errMsg := p.FeedLine(l)
		if isErr {
			t.Fatalf("unexpected error: %s", errMsg)
		}
		got.WriteString(delta)
	}
	if got.String() != "Hello Cairn!" {
		t.Fatalf("expected deduplicated 'Hello Cairn!', got %q", got.String())
	}

	// Case 2: assistant-only event + trailing result -> emits once
	p2 := &claudeStreamParser{}
	var got2 strings.Builder
	for _, l := range []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Only assistant"}]}}`,
		`{"type":"result","subtype":"success","result":"Only assistant"}`,
	} {
		d, isErr, _ := p2.FeedLine(l)
		if isErr {
			t.Fatalf("unexpected error")
		}
		got2.WriteString(d)
	}
	if got2.String() != "Only assistant" {
		t.Fatalf("expected 'Only assistant', got %q", got2.String())
	}

	// Case 3: result-only fallback
	p3 := &claudeStreamParser{}
	d3, isErr3, _ := p3.FeedLine(`{"type":"result","subtype":"success","result":"Fallback result"}`)
	if isErr3 || d3 != "Fallback result" {
		t.Fatalf("expected 'Fallback result', got delta=%q isErr=%v", d3, isErr3)
	}

	// Case 4: error result
	p4 := &claudeStreamParser{}
	_, isErr4, errMsg4 := p4.FeedLine(`{"type":"result","is_error":true,"result":"quota exceeded"}`)
	if !isErr4 || !strings.Contains(errMsg4, "quota exceeded") {
		t.Fatalf("expected error result, got isErr=%v msg=%q", isErr4, errMsg4)
	}
}

func TestComputeGatewayAuthAndModels(t *testing.T) {
	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: "claude.cmd"},
		{ID: "ollama", Label: "Ollama", Kind: "local_http", Ready: true, Model: "qwen2.5:14b", Models: []string{"qwen2.5:14b"}, CommandPath: "http://127.0.0.1:11434"},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	srv.cfg.Token = "sk-cairn-secret"
	handler := srv.buildHandler()

	// 1. OPTIONS preflight -> 204 without auth
	reqOpt := httptest.NewRequest(http.MethodOptions, "/v1/models", nil)
	recOpt := httptest.NewRecorder()
	handler.ServeHTTP(recOpt, reqOpt)
	if recOpt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", recOpt.Code)
	}

	// 2. Missing auth -> 401
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	recNoAuth := httptest.NewRecorder()
	handler.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", recNoAuth.Code)
	}

	// 3. Wrong token -> 401
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqBad.Header.Set("Authorization", "Bearer wrong-key")
	recBad := httptest.NewRecorder()
	handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", recBad.Code)
	}

	// 4. Valid token -> 200 with claude-code, claude-cli, claude-sonnet, ollama:qwen2.5:14b, cairn-auto
	reqOK := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqOK.Header.Set("Authorization", "Bearer sk-cairn-secret")
	recOK := httptest.NewRecorder()
	handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var resp struct {
		Object string              `json:"object"`
		Data   []openAIModelObject `json:"data"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Object != "list" {
		t.Fatalf("expected object=list, got %q", resp.Object)
	}
	ids := make([]string, 0, len(resp.Data))
	for _, m := range resp.Data {
		ids = append(ids, m.ID)
	}
	for _, wantID := range []string{
		"🧠 Claude 最强 · Fable 5.2",
		"⭐ Claude 主力 · Opus 5.5",
		"💻 Claude 均衡 · Sonnet 5.5",
		"⚡ Claude 快速 · Haiku 5.5",
		"claude-fable", "claude-code", "claude-cli", "claude-sonnet", "claude-opus", "claude-haiku",
		"ollama", "ollama:qwen2.5:14b", "cairn-auto", "auto",
	} {
		if !slices.Contains(ids, wantID) {
			t.Fatalf("expected model %q in /v1/models, got %v", wantID, ids)
		}
	}
}

func TestComputeGatewayChatCompletionsNonStreamAndStream(t *testing.T) {
	tmp := t.TempDir()
	argsLog := filepath.Join(tmp, "claude_args.txt")
	fakeClaude := filepath.Join(tmp, "claude.cmd")

	// Mock claude.cmd: writes all args to argsLog, reads stdin, and outputs stream-json when --verbose is present or plain text otherwise.
	script := fmt.Sprintf(`@echo off
echo %%* > "%s"
set "IS_STREAM=0"
echo %%* | findstr /C:"stream-json" >nul
if %%errorlevel%%==0 set "IS_STREAM=1"
findstr /C:"HELLO_WORKBUDDY" >nul
if %%errorlevel%% neq 0 (
  echo STDIN_MISSING
  exit /b 1
)
if "%%IS_STREAM%%"=="1" (
  echo {"type":"system","subtype":"init"}
  echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Hi "}}
  echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"from Claude!"}}
  echo {"type":"result","subtype":"success","result":"Hi from Claude!"}
) else (
  echo Plain reply from Claude
)
`, argsLog)
	if err := os.WriteFile(fakeClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	// Mock local Ollama OpenAI endpoint
	var gotOllamaModel string
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotOllamaModel = firstString(body, "model")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chatcmpl-ollama","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Ollama proxied OK"},"finish_reason":"stop"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer ollamaSrv.Close()

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: fakeClaude},
		{ID: "ollama", Label: "Ollama", Kind: "local_http", Ready: true, Model: "qwen2.5:7b", Models: []string{"qwen2.5:7b", "qwen2.5:14b"}, CommandPath: ollamaSrv.URL},
	}

	var auditMu sync.Mutex
	var audits []ComputeAuditRecord
	srv := NewComputeGatewayServer(
		func(ctx context.Context) []ComputeEngineInfo { return engines },
		func(rec ComputeAuditRecord) {
			auditMu.Lock()
			audits = append(audits, rec)
			auditMu.Unlock()
		},
	)
	srv.cfg.Token = "sk-cairn-e2e"
	srv.cfg.DisableTools = true
	srv.cfg.SessionCache = false
	handler := srv.buildHandler()

	// 1. Non-streaming with claude-code alias & array content parts
	body1 := `{"model":"claude-code","stream":false,"messages":[{"role":"system","content":"You are concise."},{"role":"user","content":[{"type":"text","text":"HELLO_WORKBUDDY"}]}]}`
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body1))
	req1.Header.Set("Authorization", "Bearer sk-cairn-e2e")
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("non-stream failed (%d): %s", rec1.Code, rec1.Body.String())
	}
	var resp1 struct {
		Object  string `json:"object"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Object != "chat.completion" || resp1.Model != "claude-code" || len(resp1.Choices) != 1 || resp1.Choices[0].Message.Content != "Plain reply from Claude" {
		t.Fatalf("unexpected non-stream response: %+v", resp1)
	}
	loggedArgs1, _ := os.ReadFile(argsLog)
	argsStr1 := string(loggedArgs1)
	if !strings.Contains(argsStr1, "--no-session-persistence") || !strings.Contains(argsStr1, "--tools") {
		t.Fatalf("expected --no-session-persistence and --tools in pure chat mode, got args: %q", argsStr1)
	}

	// 2. Streaming SSE with claude-sonnet alias
	body2 := `{"model":"claude-sonnet","stream":true,"messages":[{"role":"user","content":"HELLO_WORKBUDDY"}]}`
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body2))
	req2.Header.Set("Authorization", "Bearer sk-cairn-e2e")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("stream failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(rec2.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", rec2.Header().Get("Content-Type"))
	}
	sseBody := rec2.Body.String()
	if !strings.Contains(sseBody, `"Hi "`) || !strings.Contains(sseBody, `"from Claude!"`) || !strings.Contains(sseBody, "data: [DONE]") {
		t.Fatalf("unexpected SSE stream body:\n%s", sseBody)
	}
	loggedArgs2, _ := os.ReadFile(argsLog)
	argsStr2 := string(loggedArgs2)
	if !strings.Contains(argsStr2, "--model sonnet") {
		t.Fatalf("expected --model sonnet for claude-sonnet, got args: %q", argsStr2)
	}

	// 3. Ollama <engine>:<model> reverse-proxy forwarding
	body3 := `{"model":"ollama:qwen2.5:14b","stream":false,"messages":[{"role":"user","content":"ping"}]}`
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body3))
	req3.Header.Set("Authorization", "Bearer sk-cairn-e2e")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || gotOllamaModel != "qwen2.5:14b" || !strings.Contains(rec3.Body.String(), "Ollama proxied OK") {
		t.Fatalf("unexpected ollama proxy result: code=%d model=%q body=%s", rec3.Code, gotOllamaModel, rec3.Body.String())
	}

	// 4. Verify shared white-box audit logs received all 3 calls
	auditMu.Lock()
	auditCount := len(audits)
	firstSrc := ""
	if auditCount > 0 {
		firstSrc = audits[0].Source
	}
	auditMu.Unlock()
	if auditCount != 3 || firstSrc != "openai_gateway" {
		t.Fatalf("expected 3 openai_gateway audit records, got count=%d firstSrc=%q", auditCount, firstSrc)
	}
}

func TestComputeGatewayConcurrencyLimit429(t *testing.T) {
	tmp := t.TempDir()
	slowClaude := filepath.Join(tmp, "slow_claude.cmd")
	// Sleeps ~2s via ping before replying
	script := "@echo off\r\nping -n 3 127.0.0.1 >nul\r\necho SLOW_DONE\r\n"
	if err := os.WriteFile(slowClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Kind: "cli", Ready: true, CommandPath: slowClaude},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	srv.cfg.Token = "sk-cairn-limit"
	srv.cfg.MaxConcurrent = 1
	handler := srv.buildHandler()

	ts := httptest.NewServer(handler)
	defer ts.Close()

	body := `{"model":"claude-code","stream":false,"messages":[{"role":"user","content":"hi"}]}`
	started := make(chan struct{})
	done1 := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer sk-cairn-limit")
		close(started)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done1 <- 0
			return
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		done1 <- resp.StatusCode
	}()
	<-started
	time.Sleep(150 * time.Millisecond)

	// Second concurrent request must hit 429 immediately
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewBufferString(body))
	req2.Header.Set("Authorization", "Bearer sk-cairn-limit")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw2), "rate_limit_exceeded") {
		t.Fatalf("expected 429 rate_limit_exceeded, got %d: %s", resp2.StatusCode, string(raw2))
	}

	code1 := <-done1
	if code1 != http.StatusOK {
		t.Fatalf("expected first request to succeed (200), got %d", code1)
	}
}

func TestComputeGatewayLifecycleAndPortHotRestart(t *testing.T) {
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return nil }, nil)
	srv.listenHost = "127.0.0.1"
	defer srv.Stop()

	// Pick two free ephemeral ports
	getFreePort := func() int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		return port
	}
	portA := getFreePort()
	portB := getFreePort()
	if portA == portB {
		portB = getFreePort()
	}

	// 1. Enable on port A
	if err := srv.ApplyConfig(ComputeGatewayConfig{
		Enabled:      true,
		Port:         portA,
		Token:        "sk-cairn-life",
		DisableTools: true,
	}); err != nil {
		t.Fatalf("ApplyConfig portA failed: %v", err)
	}
	stA := srv.Status(context.Background())
	if !stA.Running || stA.Port != portA {
		t.Fatalf("expected running on %d, got %+v", portA, stA)
	}
	respA, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", portA))
	if err != nil || respA.StatusCode != http.StatusOK {
		t.Fatalf("expected portA /health 200, err=%v", err)
	}
	respA.Body.Close()

	// 2. Hot-restart to port B
	if err := srv.ApplyConfig(ComputeGatewayConfig{
		Enabled:      true,
		Port:         portB,
		Token:        "sk-cairn-life",
		DisableTools: false,
	}); err != nil {
		t.Fatalf("ApplyConfig portB failed: %v", err)
	}
	stB := srv.Status(context.Background())
	if !stB.Running || stB.Port != portB || stB.DisableTools {
		t.Fatalf("expected running on %d with DisableTools=false, got %+v", portB, stB)
	}
	respB, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", portB))
	if err != nil || respB.StatusCode != http.StatusOK {
		t.Fatalf("expected portB /health 200, err=%v", err)
	}
	respB.Body.Close()

	// 3. Disable -> gracefully stopped
	if err := srv.ApplyConfig(ComputeGatewayConfig{
		Enabled:      false,
		Port:         portB,
		Token:        "sk-cairn-life",
		DisableTools: true,
	}); err != nil {
		t.Fatalf("ApplyConfig disable failed: %v", err)
	}
	if srv.Status(context.Background()).Running {
		t.Fatalf("expected gateway stopped after disable")
	}
}

func TestDetectGatewayEndpoints(t *testing.T) {
	eps := DetectGatewayEndpoints(DefaultComputeGatewayPort)
	if len(eps) == 0 {
		t.Fatalf("expected at least loopback endpoint")
	}
	last := eps[len(eps)-1]
	if last.BaseURL != "http://127.0.0.1:18787/v1" || last.Kind != "loopback" {
		t.Fatalf("expected loopback fallback at end, got %+v", last)
	}

	kindMesh, _, prioMesh := classifyGatewayIPv4(net.ParseIP("100.88.1.2").To4(), "Tailscale", true)
	kindLAN, _, prioLAN := classifyGatewayIPv4(net.ParseIP("192.168.101.50").To4(), "Ethernet", false)
	if kindMesh != "mesh" || kindLAN != "lan" || prioMesh >= prioLAN {
		t.Fatalf("expected mesh (100.x) to have higher priority than lan (192.168.x): mesh=(%s,%d) lan=(%s,%d)", kindMesh, prioMesh, kindLAN, prioLAN)
	}
}

func TestClaudeSessionCacheCaptureResumeAndIsolatedDir(t *testing.T) {
	tmp := t.TempDir()
	fakeLocalAppData := filepath.Join(tmp, "LocalAppData")
	t.Setenv("LOCALAPPDATA", fakeLocalAppData)

	wantSessionsDir := filepath.Join(fakeLocalAppData, "Cairn", "gateway-sessions")
	if gotDir := GetComputeGatewaySessionsDir(); !strings.EqualFold(filepath.Clean(gotDir), filepath.Clean(wantSessionsDir)) {
		t.Fatalf("expected isolated sessions dir %q, got %q", wantSessionsDir, gotDir)
	}

	argsLog := filepath.Join(tmp, "args.txt")
	cwdLog := filepath.Join(tmp, "cwd.txt")
	stdinLog := filepath.Join(tmp, "stdin.txt")
	fakeClaude := filepath.Join(tmp, "fake_claude_sess.cmd")

	// Mock claude.cmd: records args, working directory, and stdin; replies differently on turn 1 vs resumed turns.
	script := fmt.Sprintf(`@echo off
echo %%* > "%s"
cd > "%s"
more > "%s"
echo %%* | findstr /C:"--resume" >nul
if errorlevel 1 goto turn1
findstr /C:"TURN3_FINAL" "%s" >nul
if not errorlevel 1 goto turn3
echo {"type":"system","subtype":"init","session_id":"sess-alpha-001"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Reply2"}}
echo {"type":"result","subtype":"success","session_id":"sess-alpha-001","result":"Reply2"}
exit /b 0
:turn3
echo {"type":"system","subtype":"init","session_id":"sess-alpha-001"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Reply3"}}
echo {"type":"result","subtype":"success","session_id":"sess-alpha-001","result":"Reply3"}
exit /b 0
:turn1
echo {"type":"system","subtype":"init","session_id":"sess-alpha-001"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Reply1"}}
echo {"type":"result","subtype":"success","session_id":"sess-alpha-001","result":"Reply1"}
`, argsLog, cwdLog, stdinLog, stdinLog)
	if err := os.WriteFile(fakeClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: fakeClaude},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	srv.cfg.Token = "sk-cairn-sess"
	srv.cfg.DisableTools = true
	srv.cfg.SessionCache = true
	handler := srv.buildHandler()

	// Turn 1 (streaming): cache miss -> full context, captures session_id "sess-alpha-001"
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-sonnet","stream":true,"messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"TURN1_HELLO"}]}`,
	))
	req1.Header.Set("Authorization", "Bearer sk-cairn-sess")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"Reply1"`) {
		t.Fatalf("turn 1 failed (%d): %s", rec1.Code, rec1.Body.String())
	}

	args1, _ := os.ReadFile(argsLog)
	if strings.Contains(string(args1), "--no-session-persistence") || strings.Contains(string(args1), "--resume") {
		t.Fatalf("turn 1 should persist session without --resume or --no-session-persistence, got args: %q", string(args1))
	}
	cwd1Bytes, _ := os.ReadFile(cwdLog)
	cwd1 := strings.TrimSpace(string(cwd1Bytes))
	if !strings.EqualFold(filepath.Clean(cwd1), filepath.Clean(wantSessionsDir)) {
		t.Fatalf("expected claude cmd.Dir=%q, got %q", wantSessionsDir, cwd1)
	}
	st1 := srv.Status(context.Background())
	if st1.SessionCacheMisses != 1 || st1.SessionCacheHits != 0 || st1.ActiveSessions != 1 {
		t.Fatalf("unexpected turn 1 cache stats: hits=%d misses=%d active=%d", st1.SessionCacheHits, st1.SessionCacheMisses, st1.ActiveSessions)
	}

	// Turn 2 (streaming): history matches Turn 1 + Reply1 -> must hit --resume sess-alpha-001 & pass ONLY latest user message
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-sonnet","stream":true,"messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"TURN1_HELLO"},{"role":"assistant","content":"Reply1"},{"role":"user","content":"TURN2_FOLLOWUP"}]}`,
	))
	req2.Header.Set("Authorization", "Bearer sk-cairn-sess")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"Reply2"`) {
		t.Fatalf("turn 2 failed (%d): %s", rec2.Code, rec2.Body.String())
	}

	args2, _ := os.ReadFile(argsLog)
	if !strings.Contains(string(args2), "--resume sess-alpha-001") {
		t.Fatalf("turn 2 expected --resume sess-alpha-001, got args: %q", string(args2))
	}
	if strings.Contains(string(args2), "--no-session-persistence") {
		t.Fatalf("turn 2 must NOT pass --no-session-persistence, got args: %q", string(args2))
	}
	stdin2Bytes, _ := os.ReadFile(stdinLog)
	stdin2 := strings.TrimSpace(string(stdin2Bytes))
	if stdin2 != "TURN2_FOLLOWUP" {
		t.Fatalf("turn 2 resumed stdin must contain ONLY latest user message 'TURN2_FOLLOWUP', got %q", stdin2)
	}
	st2 := srv.Status(context.Background())
	if st2.SessionCacheHits != 1 || st2.SessionCacheMisses != 1 {
		t.Fatalf("expected turn 2 hits=1 misses=1, got hits=%d misses=%d", st2.SessionCacheHits, st2.SessionCacheMisses)
	}

	// Turn 3 (non-streaming): history matches Turn 2 + Reply2 -> must also hit --resume sess-alpha-001
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-sonnet","stream":false,"messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"TURN1_HELLO"},{"role":"assistant","content":"Reply1"},{"role":"user","content":"TURN2_FOLLOWUP"},{"role":"assistant","content":"Reply2"},{"role":"user","content":"TURN3_FINAL"}]}`,
	))
	req3.Header.Set("Authorization", "Bearer sk-cairn-sess")
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), `"Reply3"`) {
		t.Fatalf("turn 3 failed (%d): %s", rec3.Code, rec3.Body.String())
	}
	stdin3Bytes, _ := os.ReadFile(stdinLog)
	if strings.TrimSpace(string(stdin3Bytes)) != "TURN3_FINAL" {
		t.Fatalf("turn 3 resumed stdin must contain ONLY 'TURN3_FINAL', got %q", strings.TrimSpace(string(stdin3Bytes)))
	}
	st3 := srv.Status(context.Background())
	if st3.SessionCacheHits != 2 {
		t.Fatalf("expected SessionCacheHits=2 after turn 3, got %d", st3.SessionCacheHits)
	}
}

func TestClaudeSessionCacheResumeFailureAutoFallback(t *testing.T) {
	tmp := t.TempDir()
	stdinLog := filepath.Join(tmp, "fallback_stdin.txt")
	fakeClaude := filepath.Join(tmp, "fake_claude_fallback.cmd")

	// Mock claude.cmd: fails whenever --resume is passed (simulating expired session); succeeds on full-context retry.
	script := fmt.Sprintf(`@echo off
more > "%s"
echo %%* | findstr /C:"--resume" >nul
if %%errorlevel%%==0 (
  echo {"type":"result","is_error":true,"result":"No conversation found with session ID"}
  exit /b 1
)
findstr /C:"PRIOR_Q1" "%s" >nul
if %%errorlevel%% neq 0 (
  echo MISSING_FULL_CONTEXT
  exit /b 1
)
echo {"type":"system","subtype":"init","session_id":"sess-fresh-002"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Recovered answer"}}
echo {"type":"result","subtype":"success","session_id":"sess-fresh-002","result":"Recovered answer"}
`, stdinLog, stdinLog)
	if err := os.WriteFile(fakeClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: fakeClaude},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	srv.sessionsDir = filepath.Join(tmp, "gateway-sessions")
	srv.cfg.Token = "sk-cairn-fb"
	srv.cfg.DisableTools = true
	srv.cfg.SessionCache = true
	handler := srv.buildHandler()

	// Seed a stale session for prefix [user("PRIOR_Q1"), assistant("PRIOR_A1")]
	stalePrefix := []ComputeChatMessage{
		{Role: "user", Content: "PRIOR_Q1"},
		{Role: "assistant", Content: "PRIOR_A1"},
	}
	staleFP := computeClaudeSessionFingerprint("", true, stalePrefix)
	srv.sessionCache.Put(staleFP, "sess-expired-999")

	// 1. Streaming fallback
	reqStream := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-code","stream":true,"messages":[{"role":"user","content":"PRIOR_Q1"},{"role":"assistant","content":"PRIOR_A1"},{"role":"user","content":"NEXT_Q2"}]}`,
	))
	reqStream.Header.Set("Authorization", "Bearer sk-cairn-fb")
	recStream := httptest.NewRecorder()
	handler.ServeHTTP(recStream, reqStream)
	if recStream.Code != http.StatusOK || !strings.Contains(recStream.Body.String(), `"Recovered answer"`) || !strings.Contains(recStream.Body.String(), "data: [DONE]") {
		t.Fatalf("streaming fallback failed (%d): %s", recStream.Code, recStream.Body.String())
	}
	if _, stillCached := srv.sessionCache.Get(staleFP); stillCached {
		t.Fatalf("expected stale session fingerprint to be evicted after --resume failure")
	}

	// Re-seed stale session and verify non-streaming fallback too
	srv.sessionCache.Put(staleFP, "sess-expired-888")
	reqNonStream := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-code","stream":false,"messages":[{"role":"user","content":"PRIOR_Q1"},{"role":"assistant","content":"PRIOR_A1"},{"role":"user","content":"NEXT_Q2"}]}`,
	))
	reqNonStream.Header.Set("Authorization", "Bearer sk-cairn-fb")
	recNonStream := httptest.NewRecorder()
	handler.ServeHTTP(recNonStream, reqNonStream)
	if recNonStream.Code != http.StatusOK || !strings.Contains(recNonStream.Body.String(), `"Recovered answer"`) {
		t.Fatalf("non-streaming fallback failed (%d): %s", recNonStream.Code, recNonStream.Body.String())
	}
	if _, stillCached := srv.sessionCache.Get(staleFP); stillCached {
		t.Fatalf("expected stale session fingerprint to be evicted after non-streaming --resume failure")
	}
	st := srv.Status(context.Background())
	if st.SessionCacheHits != 0 || st.SessionCacheMisses != 2 {
		t.Fatalf("expected hits=0 misses=2 after two fallbacks, got hits=%d misses=%d", st.SessionCacheHits, st.SessionCacheMisses)
	}
}

func TestComputeBridgeHeartbeatIncludesGatewayMetadata(t *testing.T) {
	tmp := t.TempDir()
	fakeClaude := filepath.Join(tmp, "claude.cmd")
	if err := os.WriteFile(fakeClaude, []byte("@echo off\r\necho ok\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	credDir := filepath.Join(tmp, ".claude")
	_ = os.MkdirAll(credDir, 0755)
	_ = os.WriteFile(filepath.Join(credDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0600)

	var (
		mu       sync.Mutex
		lastAuth string
		lastBody map[string]any
	)
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/compute-node/heartbeat" {
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			mu.Lock()
			lastAuth = r.Header.Get("Authorization")
			lastBody = m
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "prefer_desktop_compute": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	mgr := NewComputeBridgeManager("node-gw-test", "TestHost", func() (bool, string) { return true, "auto" })
	mgr.scannerOpts = ComputeScannerOptions{
		Env: PathsEnv{
			UserProfile:  tmp,
			AppData:      tmp,
			LocalAppData: tmp,
		},
		LookPathFn: func(file string) (string, error) {
			if strings.HasPrefix(strings.ToLower(file), "claude") {
				return fakeClaude, nil
			}
			return "", os.ErrNotExist
		},
		OllamaBaseURL:   "http://127.0.0.1:1",
		LMStudioBaseURL: "http://127.0.0.1:1",
	}

	t.Setenv("LOCALAPPDATA", tmp)
	gw := NewComputeGatewayServer(mgr.EnginesSnapshot, nil)
	mgr.SetGatewayInfoProvider(gw.HeartbeatInfo)

	rc := &RouterClient{BaseURL: routerSrv.URL, HTTP: routerSrv.Client()}
	creds := PairingCache{McpToken: "mcp-router-secret-123"}

	// 1. Gateway disabled -> gateway_* fields must be omitted (backward compatible)
	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("heartbeat (disabled) failed: %v", err)
	}
	mu.Lock()
	for _, k := range []string{"gateway_enabled", "gateway_port", "gateway_endpoints", "gateway_token", "gateway_models"} {
		if _, exists := lastBody[k]; exists {
			mu.Unlock()
			t.Fatalf("expected %q to be omitted when gateway disabled, got body: %+v", k, lastBody)
		}
	}
	mu.Unlock()

	// 2. Gateway enabled -> heartbeat must include gateway_enabled, gateway_port, gateway_endpoints, gateway_token, gateway_models
	gw.mu.Lock()
	gw.cfg.Enabled = true
	gw.cfg.Port = 18787
	gw.cfg.Token = "sk-cairn-auto-router-key"
	gw.mu.Unlock()

	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("heartbeat (enabled) failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if lastAuth != "Bearer mcp-router-secret-123" {
		t.Fatalf("expected Bearer auth header on heartbeat, got %q", lastAuth)
	}
	if en, _ := lastBody["gateway_enabled"].(bool); !en {
		t.Fatalf("expected gateway_enabled=true, got %+v", lastBody)
	}
	if port, _ := lastBody["gateway_port"].(float64); int(port) != 18787 {
		t.Fatalf("expected gateway_port=18787, got %v", lastBody["gateway_port"])
	}
	if tok, _ := lastBody["gateway_token"].(string); tok != "sk-cairn-auto-router-key" {
		t.Fatalf("expected gateway_token='sk-cairn-auto-router-key', got %q", tok)
	}
	eps, _ := lastBody["gateway_endpoints"].([]any)
	if len(eps) == 0 {
		t.Fatalf("expected non-empty gateway_endpoints, got %+v", lastBody["gateway_endpoints"])
	}
	modelsRaw, _ := lastBody["gateway_models"].([]any)
	modelIDs := make([]string, 0, len(modelsRaw))
	for _, item := range modelsRaw {
		if s, ok := item.(string); ok {
			modelIDs = append(modelIDs, s)
		}
	}
	for _, wantModel := range []string{
		"🧠 Claude 最强 · Fable 5.2",
		"⭐ Claude 主力 · Opus 5.5",
		"💻 Claude 均衡 · Sonnet 5.5",
		"⚡ Claude 快速 · Haiku 5.5",
		"claude-fable",
		"claude-opus",
		"claude-sonnet",
		"claude-haiku",
		"claude-code",
		"cairn-auto",
	} {
		if !slices.Contains(modelIDs, wantModel) {
			t.Fatalf("expected %q in gateway_models, got %v", wantModel, modelIDs)
		}
	}

	// 3. With cumulative usage recorded, heartbeat also reports gateway_cache_hit_rate & gateway_cache_read_tokens
	gw.recordClaudeUsage(ClaudeTokenUsage{
		InputTokens:              200,
		CacheReadInputTokens:     1800,
		CacheCreationInputTokens: 0,
		OutputTokens:             120,
	})
	mu.Unlock()
	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("heartbeat (with usage) failed: %v", err)
	}
	mu.Lock()
	if rate, _ := lastBody["gateway_cache_hit_rate"].(float64); rate != 90.0 {
		t.Fatalf("expected gateway_cache_hit_rate=90.0, got %v", lastBody["gateway_cache_hit_rate"])
	}
	if readTok, _ := lastBody["gateway_cache_read_tokens"].(float64); int64(readTok) != 1800 {
		t.Fatalf("expected gateway_cache_read_tokens=1800, got %v", lastBody["gateway_cache_read_tokens"])
	}
}

func TestClaudeUsageParsingHeadersOpenAIUsageAndMissAlert(t *testing.T) {
	// 1. Parser extracts official token usage across message_start, message_delta, and result
	p := &claudeStreamParser{}
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"sess-usage-1"}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":50,"cache_read_input_tokens":900,"cache_creation_input_tokens":50,"output_tokens":1}}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"OK"}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","usage":{"output_tokens":42}}}`,
		`{"type":"result","subtype":"success","session_id":"sess-usage-1","result":"OK","usage":{"input_tokens":50,"cache_read_input_tokens":900,"cache_creation_input_tokens":50,"output_tokens":42}}`,
	} {
		if _, isErr, msg := p.FeedLine(line); isErr {
			t.Fatalf("unexpected parser error: %s", msg)
		}
	}
	u := p.Usage()
	if u.InputTokens != 50 || u.CacheReadInputTokens != 900 || u.CacheCreationInputTokens != 50 || u.OutputTokens != 42 {
		t.Fatalf("unexpected parsed usage: %+v", u)
	}
	if rate := u.CacheHitRatePercent(); rate != 90.0 {
		t.Fatalf("expected cache hit rate 90.0%%, got %.1f%%", rate)
	}

	// 2. End-to-end non-stream & stream OpenAI usage + X-Cairn-* headers + consecutive 3 multi-turn miss alert
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	fakeClaude := filepath.Join(tmp, "fake_claude_usage.cmd")
	script := `@echo off
echo %* | findstr /C:"--resume" >nul
if %errorlevel%==0 (
  echo {"type":"system","subtype":"init","session_id":"sess-u-1"}
  echo {"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":900,"cache_creation_input_tokens":0,"output_tokens":1}}}}
  echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Cached reply"}}
  echo {"type":"result","subtype":"success","session_id":"sess-u-1","result":"Cached reply","usage":{"input_tokens":100,"cache_read_input_tokens":900,"cache_creation_input_tokens":0,"output_tokens":30}}
  exit /b 0
)
echo {"type":"system","subtype":"init","session_id":"sess-u-1"}
echo {"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":400,"cache_read_input_tokens":0,"cache_creation_input_tokens":600,"output_tokens":1}}}}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Fresh reply"}}
echo {"type":"result","subtype":"success","session_id":"sess-u-1","result":"Fresh reply","usage":{"input_tokens":400,"cache_read_input_tokens":0,"cache_creation_input_tokens":600,"output_tokens":20}}
`
	if err := os.WriteFile(fakeClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: fakeClaude},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	srv.sessionsDir = filepath.Join(tmp, "gateway-sessions")
	srv.cfg.Token = "sk-cairn-usage"
	srv.cfg.DisableTools = true
	srv.cfg.SessionCache = true
	handler := srv.buildHandler()

	// Turn 1 (non-stream, miss): populates usage & X-Cairn-Session-Cache: miss
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-code","stream":false,"messages":[{"role":"user","content":"Hello"}]}`,
	))
	req1.Header.Set("Authorization", "Bearer sk-cairn-usage")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("turn 1 failed (%d): %s", rec1.Code, rec1.Body.String())
	}
	if rec1.Header().Get("X-Cairn-Session-Cache") != "miss" || rec1.Header().Get("X-Cairn-Cache-Read-Tokens") != "0" {
		t.Fatalf("unexpected turn 1 headers: cache=%q read=%q", rec1.Header().Get("X-Cairn-Session-Cache"), rec1.Header().Get("X-Cairn-Cache-Read-Tokens"))
	}
	var resp1 struct {
		Usage struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			TotalTokens         int64 `json:"total_tokens"`
			PromptTokensDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Usage.PromptTokens != 1000 || resp1.Usage.CompletionTokens != 20 || resp1.Usage.TotalTokens != 1020 || resp1.Usage.PromptTokensDetails.CachedTokens != 0 {
		t.Fatalf("unexpected turn 1 OpenAI usage: %+v", resp1.Usage)
	}

	// Turn 2 (streaming with stream_options.include_usage=true, HIT): must return X-Cairn-Session-Cache: hit, X-Cairn-Cache-Read-Tokens: 900, and cached_tokens: 900 in final SSE chunk
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"claude-code","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"Hello"},{"role":"assistant","content":"Fresh reply"},{"role":"user","content":"Follow up"}]}`,
	))
	req2.Header.Set("Authorization", "Bearer sk-cairn-usage")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("turn 2 failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	if rec2.Header().Get("X-Cairn-Session-Cache") != "hit" || rec2.Header().Get("X-Cairn-Cache-Read-Tokens") != "900" {
		t.Fatalf("unexpected turn 2 headers: cache=%q read=%q", rec2.Header().Get("X-Cairn-Session-Cache"), rec2.Header().Get("X-Cairn-Cache-Read-Tokens"))
	}
	if !strings.Contains(rec2.Body.String(), `"cached_tokens":900`) || !strings.Contains(rec2.Body.String(), `"prompt_tokens":1000`) {
		t.Fatalf("expected standard OpenAI usage chunk with cached_tokens:900 in SSE stream:\n%s", rec2.Body.String())
	}

	// Cumulative status: total cache_read=900, input=500, cache_creation=600 -> 900/2000 = 45.0%
	stMid := srv.Status(context.Background())
	if stMid.TotalCacheReadTokens != 900 || stMid.TotalInputTokens != 500 || stMid.TotalOutputTokens != 50 || stMid.CacheHitRate != 45.0 {
		t.Fatalf("unexpected cumulative status: %+v", stMid)
	}
	if stMid.CacheMissAlert {
		t.Fatalf("expected CacheMissAlert=false after hit")
	}

	// Trigger 3 consecutive multi-turn misses (changed system prompt each time) -> CacheMissAlert must become true
	for i := 1; i <= 3; i++ {
		body := fmt.Sprintf(`{"model":"claude-code","stream":false,"messages":[{"role":"system","content":"Mutated prompt %d"},{"role":"user","content":"Q%d"}]}`, i, i)
		reqM := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		reqM.Header.Set("Authorization", "Bearer sk-cairn-usage")
		recM := httptest.NewRecorder()
		handler.ServeHTTP(recM, reqM)
		if recM.Code != http.StatusOK {
			t.Fatalf("multi-turn miss %d failed (%d)", i, recM.Code)
		}
	}
	stAlert := srv.Status(context.Background())
	if !stAlert.CacheMissAlert || stAlert.ConsecutiveMultiTurnMisses != 3 {
		t.Fatalf("expected CacheMissAlert=true with ConsecutiveMultiTurnMisses=3, got alert=%v count=%d", stAlert.CacheMissAlert, stAlert.ConsecutiveMultiTurnMisses)
	}
}

func TestUnifiedComputeMasterSwitchAtomicity(t *testing.T) {
	tmp := t.TempDir()
	settingsPath := filepath.Join(tmp, "helper_settings.json")

	ctrl := NewAppController("127.0.0.1", 80)
	defer ctrl.Shutdown()
	ctrl.mu.Lock()
	ctrl.settingsPath = settingsPath
	ctrl.computeAuth = false
	ctrl.computeGwEnabled = false
	ctrl.computeGwPort = 0
	ctrl.mu.Unlock()

	ctrl.computeGateway.mu.Lock()
	ctrl.computeGateway.listenHost = "127.0.0.1"
	ctrl.computeGateway.mu.Unlock()
	defer ctrl.Shutdown()

	ctx := context.Background()

	// 1. Turning ON via SetComputeGatewayConfig must atomically enable both ComputeShareAuthorized and ComputeGatewayEnabled
	on := true
	gwSt, err := ctrl.SetComputeGatewayConfig(ctx, &on, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("SetComputeGatewayConfig(true) failed: %v", err)
	}
	auth, _ := ctrl.GetComputeConfig()
	if !auth || !gwSt.Enabled || !gwSt.Running {
		t.Fatalf("expected master ON to enable both auth & running gateway, got auth=%v enabled=%v running=%v", auth, gwSt.Enabled, gwSt.Running)
	}
	savedOn := ReadHelperSettingsAt(settingsPath)
	if !savedOn.ComputeShareAuthorized || !savedOn.ComputeGatewayEnabled {
		t.Fatalf("persisted settings must have both flags true: %+v", savedOn)
	}

	// 2. Turning OFF via SetComputeGatewayConfig must atomically disable both and stop gateway
	off := false
	gwStOff, err := ctrl.SetComputeGatewayConfig(ctx, &off, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("SetComputeGatewayConfig(false) failed: %v", err)
	}
	authOff, _ := ctrl.GetComputeConfig()
	if authOff || gwStOff.Enabled || gwStOff.Running {
		t.Fatalf("expected master OFF to disable both auth & gateway, got auth=%v enabled=%v running=%v", authOff, gwStOff.Enabled, gwStOff.Running)
	}
	savedOff := ReadHelperSettingsAt(settingsPath)
	if savedOff.ComputeShareAuthorized || savedOff.ComputeGatewayEnabled {
		t.Fatalf("persisted settings must have both flags false: %+v", savedOff)
	}

	// 3. Turning ON via SetComputeConfig must also atomically start gateway & enable both
	bridgeOn := ctrl.SetComputeConfig(ctx, &on, nil)
	gwSt2 := ctrl.GetComputeGatewayStatus(ctx)
	if !bridgeOn.Authorized || !gwSt2.Enabled || !gwSt2.Running {
		t.Fatalf("SetComputeConfig(true) must atomically enable & start gateway, got auth=%v enabled=%v running=%v", bridgeOn.Authorized, gwSt2.Enabled, gwSt2.Running)
	}

	// 4. Turning OFF via SetComputeConfig must atomically stop gateway & disable both
	bridgeOff := ctrl.SetComputeConfig(ctx, &off, nil)
	gwSt3 := ctrl.GetComputeGatewayStatus(ctx)
	if bridgeOff.Authorized || gwSt3.Enabled || gwSt3.Running {
		t.Fatalf("SetComputeConfig(false) must atomically disable & stop gateway, got auth=%v enabled=%v running=%v", bridgeOff.Authorized, gwSt3.Enabled, gwSt3.Running)
	}
}

func TestResolveCLIBinaryPathWindowsCandidates(t *testing.T) {
	tmp := t.TempDir()
	userProfile := filepath.Join(tmp, "user")
	appData := filepath.Join(tmp, "roaming")
	localAppData := filepath.Join(tmp, "local")
	nvmDir := filepath.Join(tmp, "nvm")
	progFiles := filepath.Join(tmp, "progfiles")

	// Mock environment with empty PATH so exec.LookPath fails and fallback dirs are exercised
	t.Setenv("PATH", "")
	t.Setenv("USERPROFILE", userProfile)
	t.Setenv("APPDATA", appData)
	t.Setenv("LOCALAPPDATA", localAppData)
	t.Setenv("NVM_SYMLINK", nvmDir)
	t.Setenv("ProgramFiles", progFiles)

	// Case 1: %USERPROFILE%\.local\bin\claude.exe (official Claude Code native installer)
	localBinClaude := filepath.Join(userProfile, ".local", "bin", "claude.exe")
	if err := os.MkdirAll(filepath.Dir(localBinClaude), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localBinClaude, []byte("mock-exe"), 0644); err != nil {
		t.Fatal(err)
	}

	got1 := resolveCLIBinaryPath("claude")
	if !strings.EqualFold(got1, localBinClaude) {
		t.Fatalf("expected %q from .local\\bin, got %q", localBinClaude, got1)
	}

	// Verify probeClaudeCLI populates both BinaryPath and CommandPath
	info1 := probeClaudeCLI(ComputeScannerOptions{
		Env: PathsEnv{
			UserProfile:  userProfile,
			AppData:      appData,
			LocalAppData: localAppData,
		},
		LookPathFn: func(string) (string, error) { return "", os.ErrNotExist },
		ExtraEnv:   map[string]string{"NVM_SYMLINK": nvmDir, "ProgramFiles": progFiles, "ANTHROPIC_API_KEY": "sk-test"},
	})
	if !info1.Ready || !strings.EqualFold(info1.BinaryPath, localBinClaude) || !strings.EqualFold(info1.CommandPath, localBinClaude) {
		t.Fatalf("expected probeClaudeCLI ready with BinaryPath=%q, got %+v", localBinClaude, info1)
	}

	// Case 2: Remove .local\bin\claude.exe, place %APPDATA%\npm\claude.cmd -> must detect npm global shim
	if err := os.Remove(localBinClaude); err != nil {
		t.Fatal(err)
	}
	npmClaude := filepath.Join(appData, "npm", "claude.cmd")
	if err := os.MkdirAll(filepath.Dir(npmClaude), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(npmClaude, []byte("@echo off\r\n"), 0644); err != nil {
		t.Fatal(err)
	}

	got2 := resolveCLIBinaryPath("claude")
	if !strings.EqualFold(got2, npmClaude) {
		t.Fatalf("expected %q from APPDATA\\npm, got %q", npmClaude, got2)
	}

	// Case 3: Remove npm shim, place %USERPROFILE%\.claude\local\claude.exe -> must detect
	if err := os.Remove(npmClaude); err != nil {
		t.Fatal(err)
	}
	claudeLocal := filepath.Join(userProfile, ".claude", "local", "claude.exe")
	if err := os.MkdirAll(filepath.Dir(claudeLocal), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeLocal, []byte("mock-exe"), 0644); err != nil {
		t.Fatal(err)
	}
	got3 := resolveCLIBinaryPath("claude")
	if !strings.EqualFold(got3, claudeLocal) {
		t.Fatalf("expected %q from .claude\\local, got %q", claudeLocal, got3)
	}
}

func TestClaudeCostExtractionSavingsAndHeartbeatSync(t *testing.T) {
	const eps = 1e-6
	almostEq := func(a, b float64) bool {
		d := a - b
		if d < 0 {
			d = -d
		}
		return d <= eps
	}

	// 1. Parser extracts official total_cost_usd from result event
	p := &claudeStreamParser{}
	for _, line := range []string{
		`{"type":"system","subtype":"init","session_id":"sess-cost-1"}`,
		`{"type":"content_block_delta","delta":{"type":"text_delta","text":"Cost test"}}`,
		`{"type":"result","subtype":"success","session_id":"sess-cost-1","result":"Cost test","total_cost_usd":0.1234,"usage":{"input_tokens":10000,"cache_read_input_tokens":100000,"cache_creation_input_tokens":2000,"output_tokens":500}}`,
	} {
		if _, isErr, msg := p.FeedLine(line); isErr {
			t.Fatalf("unexpected parser error: %s", msg)
		}
	}
	u := p.Usage()
	if !almostEq(u.TotalCostUSD, 0.1234) {
		t.Fatalf("expected parsed TotalCostUSD=0.1234, got %v", u.TotalCostUSD)
	}

	// Official total_cost_usd takes precedence over fallback list pricing; savedUSD uses Sonnet cache discount (3.0 - 0.30 = 2.70 / 1M)
	equiv1, saved1 := estimateClaudeCostAndSavings("claude-sonnet", u)
	if !almostEq(equiv1, 0.1234) {
		t.Fatalf("expected official equivUSD=0.1234, got %v", equiv1)
	}
	wantSaved1 := 100000.0 * (3.0 - 0.30) / 1e6 // 0.27
	if !almostEq(saved1, wantSaved1) {
		t.Fatalf("expected sonnet savedUSD=%.6f, got %.6f", wantSaved1, saved1)
	}

	// 2. Fallback estimation when total_cost_usd is missing (Sonnet / Opus / Haiku)
	uNoCost := ClaudeTokenUsage{
		InputTokens:              1_000_000,
		OutputTokens:             1_000_000,
		CacheReadInputTokens:     1_000_000,
		CacheCreationInputTokens: 1_000_000,
	}
	eqSonnet, svSonnet := estimateClaudeCostAndSavings("sonnet", uNoCost)
	if !almostEq(eqSonnet, 3.0+15.0+0.30+3.75) || !almostEq(svSonnet, 3.0-0.30) {
		t.Fatalf("unexpected sonnet fallback: eq=%v sv=%v", eqSonnet, svSonnet)
	}
	eqOpus, svOpus := estimateClaudeCostAndSavings("claude-opus", uNoCost)
	if !almostEq(eqOpus, 15.0+75.0+1.50+18.75) || !almostEq(svOpus, 15.0-1.50) {
		t.Fatalf("unexpected opus fallback: eq=%v sv=%v", eqOpus, svOpus)
	}
	eqHaiku, svHaiku := estimateClaudeCostAndSavings("claude-haiku", uNoCost)
	if !almostEq(eqHaiku, 0.80+4.0+0.08+1.00) || !almostEq(svHaiku, 0.80-0.08) {
		t.Fatalf("unexpected haiku fallback: eq=%v sv=%v", eqHaiku, svHaiku)
	}

	// 3. Cumulative server stats, throttled onStatsUpdated callback, HeartbeatInfo & heartbeat JSON payload
	tmp := t.TempDir()
	fakeClaude := filepath.Join(tmp, "claude.cmd")
	if err := os.WriteFile(fakeClaude, []byte("@echo off\r\necho ok\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	credDir := filepath.Join(tmp, ".claude")
	_ = os.MkdirAll(credDir, 0755)
	_ = os.WriteFile(filepath.Join(credDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0600)

	var (
		mu       sync.Mutex
		lastBody map[string]any
	)
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/compute-node/heartbeat" {
			var m map[string]any
			_ = json.NewDecoder(r.Body).Decode(&m)
			mu.Lock()
			lastBody = m
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	mgr := NewComputeBridgeManager("node-cost-test", "CostHost", func() (bool, string) { return true, "auto" })
	mgr.scannerOpts = ComputeScannerOptions{
		Env: PathsEnv{UserProfile: tmp, AppData: tmp, LocalAppData: tmp},
		LookPathFn: func(file string) (string, error) {
			if strings.HasPrefix(strings.ToLower(file), "claude") {
				return fakeClaude, nil
			}
			return "", os.ErrNotExist
		},
		OllamaBaseURL:   "http://127.0.0.1:1",
		LMStudioBaseURL: "http://127.0.0.1:1",
	}

	t.Setenv("LOCALAPPDATA", tmp)
	gw := NewComputeGatewayServer(mgr.EnginesSnapshot, nil)
	gw.mu.Lock()
	gw.cfg.Enabled = true
	gw.cfg.Port = 18787
	gw.cfg.Token = "sk-cairn-cost-key"
	gw.mu.Unlock()
	mgr.SetGatewayInfoProvider(gw.HeartbeatInfo)

	// Verify onStatsUpdated fires asynchronously and throttles rapid calls within 2s
	notifyCh := make(chan struct{}, 5)
	gw.SetOnStatsUpdated(func() {
		notifyCh <- struct{}{}
	})

	gw.recordSessionCacheOutcome(true, true)
	gw.recordSessionCacheOutcome(true, true)
	gw.recordSessionCacheOutcome(false, true)
	gw.recordSessionCacheOutcome(false, true)
	gw.recordSessionCacheOutcome(false, true) // 3 consecutive multi-turn misses -> alert true

	gw.recordClaudeUsageForModel("claude-sonnet", u)
	gw.recordClaudeUsageForModel("claude-opus", ClaudeTokenUsage{
		InputTokens:          2000,
		CacheReadInputTokens: 10000,
		OutputTokens:         500,
	})

	select {
	case <-notifyCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected onStatsUpdated callback to fire asynchronously")
	}
	// Second immediate record within 2s must be throttled
	select {
	case <-notifyCh:
		t.Fatalf("expected second rapid onStatsUpdated call to be throttled")
	case <-time.After(150 * time.Millisecond):
	}

	// Expected totals:
	// equiv = 0.1234 + (2000*15 + 500*75 + 10000*1.5)/1e6 = 0.1234 + 0.0825 = 0.2059
	// saved = 100000*(3-0.3)/1e6 + 10000*(15-1.5)/1e6 = 0.27 + 0.135 = 0.405
	st := gw.Status(context.Background())
	if !almostEq(st.TotalEquivCostUSD, 0.2059) || !almostEq(st.TotalCacheSavedUSD, 0.405) {
		t.Fatalf("unexpected gateway status costs: equiv=%v saved=%v", st.TotalEquivCostUSD, st.TotalCacheSavedUSD)
	}

	hbInfo := gw.HeartbeatInfo(mgr.EnginesSnapshot(context.Background()))
	if hbInfo.TotalInputTokens != 12000 || hbInfo.TotalOutputTokens != 1000 ||
		hbInfo.SessionHits != 2 || hbInfo.SessionMisses != 3 || !hbInfo.CacheMissAlert ||
		!almostEq(hbInfo.EquivCostUSD, 0.2059) || !almostEq(hbInfo.CacheSavedUSD, 0.405) {
		t.Fatalf("unexpected HeartbeatInfo: %+v", hbInfo)
	}

	rc := &RouterClient{BaseURL: routerSrv.URL, HTTP: routerSrv.Client()}
	creds := PairingCache{McpToken: "mcp-cost-secret"}
	if err := mgr.SendHeartbeatOnce(context.Background(), creds, rc); err != nil {
		t.Fatalf("SendHeartbeatOnce failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if v, _ := lastBody["gateway_total_input_tokens"].(float64); int64(v) != 12000 {
		t.Fatalf("expected gateway_total_input_tokens=12000, got %v", lastBody["gateway_total_input_tokens"])
	}
	if v, _ := lastBody["gateway_total_output_tokens"].(float64); int64(v) != 1000 {
		t.Fatalf("expected gateway_total_output_tokens=1000, got %v", lastBody["gateway_total_output_tokens"])
	}
	if v, _ := lastBody["gateway_session_hits"].(float64); int64(v) != 2 {
		t.Fatalf("expected gateway_session_hits=2, got %v", lastBody["gateway_session_hits"])
	}
	if v, _ := lastBody["gateway_session_misses"].(float64); int64(v) != 3 {
		t.Fatalf("expected gateway_session_misses=3, got %v", lastBody["gateway_session_misses"])
	}
	if v, _ := lastBody["gateway_cache_miss_alert"].(bool); !v {
		t.Fatalf("expected gateway_cache_miss_alert=true, got %v", lastBody["gateway_cache_miss_alert"])
	}
	if v, _ := lastBody["gateway_equiv_cost_usd"].(float64); !almostEq(v, 0.2059) {
		t.Fatalf("expected gateway_equiv_cost_usd=0.2059, got %v", lastBody["gateway_equiv_cost_usd"])
	}
	if v, _ := lastBody["gateway_cache_saved_usd"].(float64); !almostEq(v, 0.405) {
		t.Fatalf("expected gateway_cache_saved_usd=0.405, got %v", lastBody["gateway_cache_saved_usd"])
	}
}

func TestClaudeFableChineseDisplayNamesAndReasoningEffortPreservesResume(t *testing.T) {
	// 1. Verify 55-minute session cache TTL matches Anthropic 1-hour Prompt Cache window
	if DefaultClaudeSessionCacheTTL != 55*time.Minute {
		t.Fatalf("expected DefaultClaudeSessionCacheTTL=55m, got %v", DefaultClaudeSessionCacheTTL)
	}

	// 2. Verify Fable 5.2 pricing fallback & official total_cost_usd precedence
	const eps = 1e-6
	almostEq := func(a, b float64) bool {
		d := a - b
		if d < 0 {
			d = -d
		}
		return d <= eps
	}
	uFable := ClaudeTokenUsage{
		InputTokens:              1_000_000,
		OutputTokens:             1_000_000,
		CacheReadInputTokens:     1_000_000,
		CacheCreationInputTokens: 1_000_000,
	}
	eqFable, svFable := estimateClaudeCostAndSavings("🧠 Claude 最强 · Fable 5.2", uFable)
	if !almostEq(eqFable, 15.0+75.0+1.50+18.75) || !almostEq(svFable, 15.0-1.50) {
		t.Fatalf("unexpected Fable fallback pricing: eq=%v sv=%v", eqFable, svFable)
	}
	uFableOfficial := uFable
	uFableOfficial.TotalCostUSD = 0.42
	eqFableOff, _ := estimateClaudeCostAndSavings("claude-fable", uFableOfficial)
	if !almostEq(eqFableOff, 0.42) {
		t.Fatalf("expected official total_cost_usd=0.42 to take precedence, got %v", eqFableOff)
	}

	// 3. Verify normalizeClaudeEffort mapping
	effortCases := map[string]string{
		"":        "",
		"minimal": "low",
		"low":     "low",
		"MEDIUM":  "medium",
		"high":    "high",
		"xhigh":   "high",
		"max":     "high",
		"invalid": "",
	}
	for in, want := range effortCases {
		if got := normalizeClaudeEffort(in); got != want {
			t.Fatalf("normalizeClaudeEffort(%q) = %q, want %q", in, got, want)
		}
	}

	// 4. Verify Chinese display names & claude-fable route to claude-cli with exact --model
	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: "claude.cmd"},
	}
	routeCases := []struct {
		reqModel  string
		wantModel string
	}{
		{"🧠 Claude 最强 · Fable 5.2", "fable"},
		{"claude-fable", "fable"},
		{"⭐ Claude 主力 · Opus 5.5", "opus"},
		{"💻 Claude 均衡 · Sonnet 5.5", "sonnet"},
		{"⚡ Claude 快速 · Haiku 5.5", "haiku"},
	}
	for _, tc := range routeCases {
		r, err := resolveGatewayModelRoute(tc.reqModel, engines)
		if err != nil {
			t.Fatalf("resolveGatewayModelRoute(%q) failed: %v", tc.reqModel, err)
		}
		if r.Engine.ID != "claude-cli" || r.CLIModelArg != tc.wantModel || r.ResponseModel != tc.reqModel {
			t.Fatalf("resolveGatewayModelRoute(%q) = %+v, want engine=claude-cli cliModel=%q", tc.reqModel, r, tc.wantModel)
		}
	}

	// 5. End-to-end: Chinese Fable 5.2 model + changing reasoning_effort mid-session keeps 100% --resume cache hit
	tmp := t.TempDir()
	argsLog := filepath.Join(tmp, "fable_effort_args.txt")
	stdinLog := filepath.Join(tmp, "fable_effort_stdin.txt")
	fakeClaude := filepath.Join(tmp, "fake_claude_fable.cmd")

	script := fmt.Sprintf(`@echo off
echo %%* > "%s"
more > "%s"
echo %%* | findstr /C:"--resume" >nul
if errorlevel 1 goto turn1
echo {"type":"system","subtype":"init","session_id":"sess-fable-777"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Fable Turn2"}}
echo {"type":"result","subtype":"success","session_id":"sess-fable-777","result":"Fable Turn2"}
exit /b 0
:turn1
echo {"type":"system","subtype":"init","session_id":"sess-fable-777"}
echo {"type":"content_block_delta","delta":{"type":"text_delta","text":"Fable Turn1"}}
echo {"type":"result","subtype":"success","session_id":"sess-fable-777","result":"Fable Turn1"}
`, argsLog, stdinLog)
	if err := os.WriteFile(fakeClaude, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	e2eEngines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude Code", Kind: "cli", Ready: true, CommandPath: fakeClaude},
	}
	srv := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return e2eEngines }, nil)
	srv.sessionsDir = filepath.Join(tmp, "gateway-sessions")
	srv.cfg.Token = "sk-cairn-fable"
	srv.cfg.DisableTools = true
	srv.cfg.SessionCache = true
	handler := srv.buildHandler()

	// Turn 1: Chinese Fable 5.2 + reasoning_effort="low" -> passes --model fable --effort low, stores session
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"🧠 Claude 最强 · Fable 5.2","stream":false,"reasoning_effort":"low","messages":[{"role":"user","content":"FABLE_Q1"}]}`,
	))
	req1.Header.Set("Authorization", "Bearer sk-cairn-fable")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), "Fable Turn1") {
		t.Fatalf("turn 1 failed (%d): %s", rec1.Code, rec1.Body.String())
	}
	args1Bytes, _ := os.ReadFile(argsLog)
	args1 := string(args1Bytes)
	if !strings.Contains(args1, "--model fable") || !strings.Contains(args1, "--effort low") {
		t.Fatalf("turn 1 expected --model fable and --effort low, got args: %q", args1)
	}

	// Turn 2: Switch reasoning_effort to "high" mid-session (even using alias claude-fable which maps to same cliModelArg "fable")
	// Must STILL hit --resume sess-fable-777 AND pass --effort high!
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"🧠 Claude 最强 · Fable 5.2","stream":true,"reasoning_effort":"high","messages":[{"role":"user","content":"FABLE_Q1"},{"role":"assistant","content":"Fable Turn1"},{"role":"user","content":"FABLE_Q2"}]}`,
	))
	req2.Header.Set("Authorization", "Bearer sk-cairn-fable")
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "Fable Turn2") {
		t.Fatalf("turn 2 failed (%d): %s", rec2.Code, rec2.Body.String())
	}
	if rec2.Header().Get("X-Cairn-Session-Cache") != "hit" {
		t.Fatalf("expected X-Cairn-Session-Cache=hit when changing reasoning_effort mid-session, got %q", rec2.Header().Get("X-Cairn-Session-Cache"))
	}
	args2Bytes, _ := os.ReadFile(argsLog)
	args2 := string(args2Bytes)
	if !strings.Contains(args2, "--resume sess-fable-777") || !strings.Contains(args2, "--model fable") || !strings.Contains(args2, "--effort high") {
		t.Fatalf("turn 2 expected --resume sess-fable-777 --model fable --effort high, got args: %q", args2)
	}
	stdin2Bytes, _ := os.ReadFile(stdinLog)
	if strings.TrimSpace(string(stdin2Bytes)) != "FABLE_Q2" {
		t.Fatalf("turn 2 resumed stdin must contain only FABLE_Q2, got %q", strings.TrimSpace(string(stdin2Bytes)))
	}

	// Verify HeartbeatInfo exposes all 4 Chinese display names
	srv.mu.Lock()
	srv.cfg.Enabled = true
	srv.mu.Unlock()
	hb := srv.HeartbeatInfo(e2eEngines)
	for _, wantName := range []string{
		"🧠 Claude 最强 · Fable 5.2",
		"⭐ Claude 主力 · Opus 5.5",
		"💻 Claude 均衡 · Sonnet 5.5",
		"⚡ Claude 快速 · Haiku 5.5",
	} {
		if !slices.Contains(hb.Models, wantName) {
			t.Fatalf("HeartbeatInfo.Models missing %q, got %v", wantName, hb.Models)
		}
	}
}

func TestAutoEnableComputeShareAfterPairing(t *testing.T) {
	getFreePort := func() int {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		return port
	}

	makeMockReadyScannerOpts := func(tmp string) ComputeScannerOptions {
		fakeClaude := filepath.Join(tmp, "claude.cmd")
		if err := os.WriteFile(fakeClaude, []byte("@echo off\r\necho ok\r\n"), 0644); err != nil {
			t.Fatal(err)
		}
		credDir := filepath.Join(tmp, ".claude")
		_ = os.MkdirAll(credDir, 0755)
		_ = os.WriteFile(filepath.Join(credDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"tok"}}`), 0600)
		return ComputeScannerOptions{
			Env: PathsEnv{
				UserProfile:  tmp,
				AppData:      tmp,
				LocalAppData: tmp,
			},
			LookPathFn: func(file string) (string, error) {
				if strings.HasPrefix(strings.ToLower(file), "claude") {
					return fakeClaude, nil
				}
				return "", os.ErrNotExist
			},
			OllamaBaseURL:   "http://127.0.0.1:1",
			LMStudioBaseURL: "http://127.0.0.1:1",
		}
	}

	makeEmptyScannerOpts := func(tmp string) ComputeScannerOptions {
		return ComputeScannerOptions{
			Env: PathsEnv{
				UserProfile:  tmp,
				AppData:      tmp,
				LocalAppData: tmp,
			},
			LookPathFn:      func(string) (string, error) { return "", os.ErrNotExist },
			OllamaBaseURL:   "http://127.0.0.1:1",
			LMStudioBaseURL: "http://127.0.0.1:1",
		}
	}

	// Case 1: Never manually toggled + ready engine present -> auto-enables auth & gateway, starts listening, sends heartbeat.
	t.Run("AutoEnableWhenReadyEnginePresent", func(t *testing.T) {
		tmp := t.TempDir()
		settingsPath := filepath.Join(tmp, "helper_settings.json")
		freePort := getFreePort()

		hbCh := make(chan map[string]any, 4)
		routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/ai-butler/compute-node/heartbeat" {
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				select {
				case hbCh <- body:
				default:
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
			http.NotFound(w, r)
		}))
		defer routerSrv.Close()

		routerAddr := routerSrv.Listener.Addr().(*net.TCPAddr)

		ctrl := NewAppController("127.0.0.1", routerAddr.Port)
		ctrl.mu.Lock()
		ctrl.settingsPath = settingsPath
		ctrl.computeAuth = false
		ctrl.computeGwEnabled = false
		ctrl.computeShareUserToggled = false
		ctrl.computeGwPort = freePort
		ctrl.computeGwDisableTools = true
		ctrl.computeGwSessionCache = true
		ctrl.creds = &PairingCache{
			RouterIP:   "127.0.0.1",
			RouterPort: routerAddr.Port,
			McpToken:   "mcp-auto-share-token",
		}
		ctrl.mu.Unlock()

		ctrl.compute.mu.Lock()
		ctrl.compute.scannerOpts = makeMockReadyScannerOpts(tmp)
		ctrl.compute.mu.Unlock()

		ctrl.computeGateway.mu.Lock()
		ctrl.computeGateway.listenHost = "127.0.0.1"
		ctrl.computeGateway.mu.Unlock()
		defer ctrl.Shutdown()

		if ok := ctrl.maybeAutoEnableComputeShareAfterPairing(); !ok {
			t.Fatalf("expected maybeAutoEnableComputeShareAfterPairing() to return true when ready engine exists")
		}

		ctx := context.Background()
		auth, _ := ctrl.GetComputeConfig()
		gwSt := ctrl.GetComputeGatewayStatus(ctx)
		if !auth || !gwSt.Enabled || !gwSt.Running || !gwSt.AutoEnabled {
			t.Fatalf("expected auto-enabled running gateway, got auth=%v enabled=%v running=%v auto=%v",
				auth, gwSt.Enabled, gwSt.Running, gwSt.AutoEnabled)
		}
		if !gwSt.DisableTools || !gwSt.SessionCache || gwSt.Port != freePort {
			t.Fatalf("expected pure-chat & session-cache preserved on port %d, got %+v", freePort, gwSt)
		}

		// Verify listener is actually serving /health
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", freePort))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("expected auto-started gateway /health 200, err=%v", err)
		}
		resp.Body.Close()

		// Verify persisted settings keep ComputeShareUserToggled=false while enabling both flags
		saved := ReadHelperSettingsAt(settingsPath)
		if !saved.ComputeShareAuthorized || !saved.ComputeGatewayEnabled || saved.ComputeShareUserToggled {
			t.Fatalf("unexpected persisted settings after auto-enable: %+v", saved)
		}

		// Verify immediate heartbeat to router reports gateway_enabled=true
		select {
		case body := <-hbCh:
			if v, _ := body["gateway_enabled"].(bool); !v {
				t.Fatalf("expected heartbeat gateway_enabled=true, got %+v", body)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("expected immediate heartbeat to router after auto-enabling compute share")
		}
	})

	// Case 2: No ready engine -> stays OFF, does not open gateway port.
	t.Run("StayOffWhenNoReadyEngine", func(t *testing.T) {
		tmp := t.TempDir()
		settingsPath := filepath.Join(tmp, "helper_settings.json")
		freePort := getFreePort()

		ctrl := NewAppController("127.0.0.1", 80)
		ctrl.mu.Lock()
		ctrl.settingsPath = settingsPath
		ctrl.computeAuth = false
		ctrl.computeGwEnabled = false
		ctrl.computeShareUserToggled = false
		ctrl.computeGwPort = freePort
		ctrl.mu.Unlock()

		ctrl.compute.mu.Lock()
		ctrl.compute.scannerOpts = makeEmptyScannerOpts(tmp)
		ctrl.compute.mu.Unlock()

		ctrl.computeGateway.mu.Lock()
		ctrl.computeGateway.listenHost = "127.0.0.1"
		ctrl.computeGateway.mu.Unlock()
		defer ctrl.Shutdown()

		if ok := ctrl.maybeAutoEnableComputeShareAfterPairing(); ok {
			t.Fatalf("expected maybeAutoEnableComputeShareAfterPairing() to return false when no ready engine exists")
		}

		auth, _ := ctrl.GetComputeConfig()
		gwSt := ctrl.GetComputeGatewayStatus(context.Background())
		if auth || gwSt.Enabled || gwSt.Running {
			t.Fatalf("expected compute share to stay OFF without ready engines, got auth=%v enabled=%v running=%v",
				auth, gwSt.Enabled, gwSt.Running)
		}
	})

	// Case 3: User manually toggled switch OFF -> ComputeShareUserToggled=true persisted; re-pairing must NOT re-enable.
	t.Run("RespectManualTurnOffOnSubsequentPairing", func(t *testing.T) {
		tmp := t.TempDir()
		settingsPath := filepath.Join(tmp, "helper_settings.json")
		freePort := getFreePort()

		ctrl := NewAppController("127.0.0.1", 80)
		ctrl.mu.Lock()
		ctrl.settingsPath = settingsPath
		ctrl.computeAuth = false
		ctrl.computeGwEnabled = false
		ctrl.computeShareUserToggled = false
		ctrl.computeGwPort = freePort
		ctrl.mu.Unlock()

		ctrl.compute.mu.Lock()
		ctrl.compute.scannerOpts = makeMockReadyScannerOpts(tmp)
		ctrl.compute.mu.Unlock()

		ctrl.computeGateway.mu.Lock()
		ctrl.computeGateway.listenHost = "127.0.0.1"
		ctrl.computeGateway.mu.Unlock()
		defer ctrl.Shutdown()

		ctx := context.Background()

		// First pairing auto-enables
		if !ctrl.maybeAutoEnableComputeShareAfterPairing() {
			t.Fatalf("expected initial pairing auto-enable to succeed")
		}

		// User manually turns OFF via SetComputeGatewayConfig
		off := false
		gwStOff, err := ctrl.SetComputeGatewayConfig(ctx, &off, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("SetComputeGatewayConfig(false) failed: %v", err)
		}
		if gwStOff.Enabled || gwStOff.Running || gwStOff.AutoEnabled {
			t.Fatalf("expected gateway OFF after manual toggle, got %+v", gwStOff)
		}

		saved := ReadHelperSettingsAt(settingsPath)
		if !saved.ComputeShareUserToggled || saved.ComputeShareAuthorized || saved.ComputeGatewayEnabled {
			t.Fatalf("expected ComputeShareUserToggled=true and share OFF in persisted settings, got %+v", saved)
		}

		// Re-pairing must NOT re-enable sharing
		if ctrl.maybeAutoEnableComputeShareAfterPairing() {
			t.Fatalf("expected maybeAutoEnableComputeShareAfterPairing() to skip after user manually disabled share")
		}
		auth, _ := ctrl.GetComputeConfig()
		gwStAfter := ctrl.GetComputeGatewayStatus(ctx)
		if auth || gwStAfter.Enabled || gwStAfter.Running {
			t.Fatalf("expected compute share to remain OFF after re-pairing, got auth=%v enabled=%v running=%v",
				auth, gwStAfter.Enabled, gwStAfter.Running)
		}

		// Also verify manual toggle via SetComputeConfig persists ComputeShareUserToggled=true
		ctrl.mu.Lock()
		ctrl.computeShareUserToggled = false
		ctrl.mu.Unlock()
		_ = ctrl.SetComputeConfig(ctx, &off, nil)
		saved2 := ReadHelperSettingsAt(settingsPath)
		if !saved2.ComputeShareUserToggled {
			t.Fatalf("expected SetComputeConfig manual toggle to persist ComputeShareUserToggled=true")
		}
	})
}

func TestKeepAwakeGuardLifecycleAndControllerIntegration(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	// 1. Direct KeepAwakeGuard hook assertions:
	//    enable -> 0x80000001 (ES_CONTINUOUS | ES_SYSTEM_REQUIRED, NO ES_DISPLAY_REQUIRED 0x2)
	//    release -> 0x80000000 (ES_CONTINUOUS)
	var mu sync.Mutex
	var calls []uintptr
	guard := NewKeepAwakeGuard(func(flags uintptr) error {
		mu.Lock()
		calls = append(calls, flags)
		mu.Unlock()
		return nil
	})

	if err := guard.SetActive(true); err != nil {
		t.Fatalf("SetActive(true) failed: %v", err)
	}
	if !guard.Active() {
		t.Fatalf("expected guard.Active() == true")
	}
	// Idempotent second enable must not re-invoke syscall
	if err := guard.SetActive(true); err != nil {
		t.Fatalf("second SetActive(true) failed: %v", err)
	}
	if err := guard.SetActive(false); err != nil {
		t.Fatalf("SetActive(false) failed: %v", err)
	}
	if guard.Active() {
		t.Fatalf("expected guard.Active() == false")
	}

	mu.Lock()
	gotCalls := append([]uintptr(nil), calls...)
	mu.Unlock()
	wantCalls := []uintptr{0x80000001, 0x80000000}
	if !slices.Equal(gotCalls, wantCalls) {
		t.Fatalf("unexpected KeepAwakeGuard flags sequence: got=%#x want=%#x", gotCalls, wantCalls)
	}
	for _, f := range gotCalls {
		if f&0x00000002 != 0 {
			t.Fatalf("ES_DISPLAY_REQUIRED (0x2) must never be set so screen can sleep: got 0x%x", f)
		}
	}

	// 2. AppController + WebPanel API integration:
	//    enable share -> activate keep-awake;
	//    uncheck keep_awake -> release keep-awake while gateway stays running;
	//    re-check keep_awake -> re-activate keep-awake;
	//    Shutdown() -> immediately release keep-awake.
	settingsPath := filepath.Join(tmp, "helper_settings.json")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	ctrl := NewAppController("127.0.0.1", 80)
	defer ctrl.Shutdown()
	ctrl.mu.Lock()
	ctrl.settingsPath = settingsPath
	ctrl.computeGwPort = freePort
	ctrl.computeGwKeepAwake = true
	ctrl.mu.Unlock()

	ctrl.computeGateway.mu.Lock()
	ctrl.computeGateway.listenHost = "127.0.0.1"
	ctrl.computeGateway.mu.Unlock()

	var ctrlCalls []uintptr
	ctrl.keepAwake.SetHook(func(flags uintptr) error {
		mu.Lock()
		ctrlCalls = append(ctrlCalls, flags)
		mu.Unlock()
		return nil
	})

	ctx := context.Background()
	on := true
	off := false

	// Turn ON sharing -> keep-awake activates
	st1, err := ctrl.SetComputeGatewayConfig(ctx, &on, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("enable gateway failed: %v", err)
	}
	if !st1.Enabled || !st1.KeepAwake || !st1.KeepAwakeActive {
		t.Fatalf("expected enabled=true keep_awake=true keep_awake_active=true, got %+v", st1)
	}

	// Uncheck keep_awake -> releases lock immediately while gateway keeps running
	st2, err := ctrl.SetComputeGatewayConfig(ctx, nil, nil, nil, nil, &off)
	if err != nil {
		t.Fatalf("disable keep_awake failed: %v", err)
	}
	if !st2.Running || st2.KeepAwake || st2.KeepAwakeActive {
		t.Fatalf("expected running=true keep_awake=false keep_awake_active=false, got %+v", st2)
	}

	// Re-check keep_awake -> re-activates lock
	st3, err := ctrl.SetComputeGatewayConfig(ctx, nil, nil, nil, nil, &on)
	if err != nil {
		t.Fatalf("re-enable keep_awake failed: %v", err)
	}
	if !st3.KeepAwake || !st3.KeepAwakeActive {
		t.Fatalf("expected keep_awake=true keep_awake_active=true, got %+v", st3)
	}

	// Graceful Shutdown() -> releases lock
	ctrl.Shutdown()
	if ctrl.keepAwake.Active() {
		t.Fatalf("expected keepAwake lock released after Shutdown()")
	}

	mu.Lock()
	gotCtrlCalls := append([]uintptr(nil), ctrlCalls...)
	mu.Unlock()
	wantCtrlCalls := []uintptr{0x80000001, 0x80000000, 0x80000001, 0x80000000}
	if !slices.Equal(gotCtrlCalls, wantCtrlCalls) {
		t.Fatalf("unexpected controller keepAwake sequence: got=%#x want=%#x", gotCtrlCalls, wantCtrlCalls)
	}
}

func TestComputeGatewaySliding5hWindowTodayPersistenceAndHeartbeat(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	almostEq := func(a, b float64) bool {
		d := a - b
		if d < 0 {
			d = -d
		}
		return d < 1e-6
	}

	// Fixed reference time: 15:00:00 today (local time), always within 24h of wall clock for restart restore
	loc := time.Local
	realNow := time.Now().In(loc)
	baseNow := time.Date(realNow.Year(), realNow.Month(), realNow.Day(), 15, 0, 0, 0, loc)
	curNow := baseNow

	gw := NewComputeGatewayServer(nil, nil)
	gw.mu.Lock()
	gw.nowFn = func() time.Time { return curNow }
	gw.cfg.Enabled = true
	gw.cfg.Port = 18787
	gw.cfg.Token = "sk-cairn-window-test"
	gw.mu.Unlock()

	// Record 1: 6 hours ago (09:00 today) -> OUTSIDE 5h window, INSIDE today
	curNow = baseNow.Add(-6 * time.Hour)
	gw.recordClaudeUsageForModelWithHit("claude-sonnet", ClaudeTokenUsage{
		InputTokens:          1000,
		CacheReadInputTokens: 9000,
		OutputTokens:         100,
		TotalCostUSD:         0.10,
	}, true)

	// Record 2: 2 hours ago (13:00 today) -> INSIDE 5h window, INSIDE today
	curNow = baseNow.Add(-2 * time.Hour)
	gw.recordClaudeUsageForModelWithHit("claude-sonnet", ClaudeTokenUsage{
		InputTokens:          2000,
		CacheReadInputTokens: 8000,
		OutputTokens:         200,
		TotalCostUSD:         0.25,
	}, true)

	// Record 3: 30 minutes ago (14:30 today) -> INSIDE 5h window, INSIDE today
	curNow = baseNow.Add(-30 * time.Minute)
	gw.recordClaudeUsageForModelWithHit("claude-sonnet", ClaudeTokenUsage{
		InputTokens:          5000,
		CacheReadInputTokens: 5000,
		OutputTokens:         300,
		TotalCostUSD:         0.15,
	}, false)

	// Record 4: 26 hours ago (yesterday 13:00) -> should be pruned (>24h retention)
	gw.mu.Lock()
	gw.usageRecords = append(gw.usageRecords, GatewayUsageRecord{
		TS:           baseNow.Add(-26 * time.Hour).Unix(),
		EquivCostUSD: 9.99,
	})
	gw.mu.Unlock()

	// Evaluate at baseNow (15:00):
	// - 5h window [10:00..15:00]: Record 2 + Record 3 -> cost=0.40, reqs=2
	//   saved = (8000+5000)*(3.0-0.3)/1e6 = 13000 * 2.7 / 1e6 = 0.0351
	//   hit rate = 13000 / (2000+8000+5000+5000) = 13000 / 20000 = 65.0%
	// - Today [00:00..15:00]: Record 1 + Record 2 + Record 3 -> cost=0.50, reqs=3
	//   saved = (9000+8000+5000)*2.7/1e6 = 22000 * 2.7 / 1e6 = 0.0594
	curNow = baseNow
	st := gw.Status(context.Background())
	if !almostEq(st.Window5hCostUSD, 0.40) || !almostEq(st.Window5hSavedUSD, 0.0351) || st.Window5hRequests != 2 || st.Window5hCacheHitRate != 65.0 {
		t.Fatalf("unexpected 5h window stats: cost=%v saved=%v reqs=%d hitRate=%v",
			st.Window5hCostUSD, st.Window5hSavedUSD, st.Window5hRequests, st.Window5hCacheHitRate)
	}
	if !almostEq(st.TodayCostUSD, 0.50) || !almostEq(st.TodaySavedUSD, 0.0594) || st.TodayRequests != 3 {
		t.Fatalf("unexpected today stats: cost=%v saved=%v reqs=%d",
			st.TodayCostUSD, st.TodaySavedUSD, st.TodayRequests)
	}

	// Advance clock by 3.5 hours to 18:30 -> Record 2 (13:00, now 5.5h ago) slides OUT of 5h window!
	// Only Record 3 (14:30, 4h ago) remains in 5h window; Today still has all 3 records.
	curNow = baseNow.Add(3*time.Hour + 30*time.Minute)
	stSlid := gw.Status(context.Background())
	if !almostEq(stSlid.Window5hCostUSD, 0.15) || stSlid.Window5hRequests != 1 {
		t.Fatalf("expected Record 2 to slide out of 5h window: got cost=%v reqs=%d", stSlid.Window5hCostUSD, stSlid.Window5hRequests)
	}
	if !almostEq(stSlid.TodayCostUSD, 0.50) || stSlid.TodayRequests != 3 {
		t.Fatalf("expected Today totals to retain all 3 records: got cost=%v reqs=%d", stSlid.TodayCostUSD, stSlid.TodayRequests)
	}

	// Verify gateway_stats.json exists at %LOCALAPPDATA%\Cairn\gateway_stats.json
	statsFile := GetComputeGatewayStatsPath()
	if _, err := os.Stat(statsFile); err != nil {
		t.Fatalf("expected persisted stats file at %s, got err=%v", statsFile, err)
	}

	// Simulate helper restart: construct a brand-new ComputeGatewayServer (must auto-restore from gateway_stats.json)
	gwRestored := NewComputeGatewayServer(nil, nil)
	gwRestored.mu.Lock()
	gwRestored.nowFn = func() time.Time { return baseNow }
	gwRestored.cfg.Enabled = true
	gwRestored.cfg.Port = 18787
	gwRestored.cfg.Token = "sk-cairn-window-test"
	gwRestored.mu.Unlock()

	stRestored := gwRestored.Status(context.Background())
	if !almostEq(stRestored.Window5hCostUSD, 0.40) || stRestored.Window5hRequests != 2 {
		t.Fatalf("restored server lost 5h window stats: cost=%v reqs=%d", stRestored.Window5hCostUSD, stRestored.Window5hRequests)
	}
	if !almostEq(stRestored.TodayCostUSD, 0.50) || stRestored.TodayRequests != 3 {
		t.Fatalf("restored server lost today stats: cost=%v reqs=%d", stRestored.TodayCostUSD, stRestored.TodayRequests)
	}
	if !almostEq(stRestored.TotalEquivCostUSD, 0.50) {
		t.Fatalf("restored server lost cumulative cost: got %v want 0.50", stRestored.TotalEquivCostUSD)
	}

	// Verify heartbeat payload carries gateway_window_5h_cost_usd & gateway_today_cost_usd (+ saved/requests)
	var hbMu sync.Mutex
	var lastHB map[string]any
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/compute-node/heartbeat" {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			hbMu.Lock()
			lastHB = body
			hbMu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	mgr := NewComputeBridgeManager("node-win-test", "WindowHost", func() (bool, string) { return true, "auto" })
	mgr.scannerOpts = ComputeScannerOptions{
		Env:             PathsEnv{UserProfile: tmp, AppData: tmp, LocalAppData: tmp},
		LookPathFn:      func(string) (string, error) { return "", os.ErrNotExist },
		OllamaBaseURL:   "http://127.0.0.1:1",
		LMStudioBaseURL: "http://127.0.0.1:1",
	}
	mgr.SetGatewayInfoProvider(gwRestored.HeartbeatInfo)

	rc := &RouterClient{BaseURL: routerSrv.URL, HTTP: routerSrv.Client()}
	if err := mgr.SendHeartbeatOnce(context.Background(), PairingCache{McpToken: "mcp-win-secret"}, rc); err != nil {
		t.Fatalf("SendHeartbeatOnce failed: %v", err)
	}

	hbMu.Lock()
	defer hbMu.Unlock()
	if v, _ := lastHB["gateway_window_5h_cost_usd"].(float64); !almostEq(v, 0.40) {
		t.Fatalf("expected gateway_window_5h_cost_usd=0.40, got %v", lastHB["gateway_window_5h_cost_usd"])
	}
	if v, _ := lastHB["gateway_window_5h_saved_usd"].(float64); !almostEq(v, 0.0351) {
		t.Fatalf("expected gateway_window_5h_saved_usd=0.0351, got %v", lastHB["gateway_window_5h_saved_usd"])
	}
	if v, _ := lastHB["gateway_window_5h_requests"].(float64); int64(v) != 2 {
		t.Fatalf("expected gateway_window_5h_requests=2, got %v", lastHB["gateway_window_5h_requests"])
	}
	if v, _ := lastHB["gateway_today_cost_usd"].(float64); !almostEq(v, 0.50) {
		t.Fatalf("expected gateway_today_cost_usd=0.50, got %v", lastHB["gateway_today_cost_usd"])
	}
	if v, _ := lastHB["gateway_today_saved_usd"].(float64); !almostEq(v, 0.0594) {
		t.Fatalf("expected gateway_today_saved_usd=0.0594, got %v", lastHB["gateway_today_saved_usd"])
	}
	if v, _ := lastHB["gateway_today_requests"].(float64); int64(v) != 3 {
		t.Fatalf("expected gateway_today_requests=3, got %v", lastHB["gateway_today_requests"])
	}
}
