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
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCodeBuddyCLIProbeAndArgs(t *testing.T) {
	tmp := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(tmp, "user"),
		AppData:      filepath.Join(tmp, "roaming"),
		LocalAppData: filepath.Join(tmp, "local"),
	}
	noLookPath := func(file string) (string, error) {
		return "", os.ErrNotExist
	}
	baseOpts := func() ComputeScannerOptions {
		return ComputeScannerOptions{
			Env:        env,
			LookPathFn: noLookPath,
			ExtraEnv: map[string]string{
				"CODEBUDDY_API_KEY":    "",
				"CODEBUDDY_AUTH_TOKEN": "",
				"CODEBUDDY_CONFIG_DIR": "",
				"NVM_SYMLINK":          "",
				"ProgramFiles":         "",
			},
		}
	}

	// 1. Empty diagnostics/logs dir under ~/.codebuddy must NOT mark authReady.
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".codebuddy", "diagnostics"), 0755)
	_ = os.MkdirAll(filepath.Join(env.UserProfile, ".codebuddy", "logs"), 0755)
	npmDir := filepath.Join(env.AppData, "npm")
	_ = os.MkdirAll(npmDir, 0755)
	cbCmd := filepath.Join(npmDir, "codebuddy.cmd")
	_ = os.WriteFile(cbCmd, []byte("@echo off\r\n"), 0644)

	info := probeCodeBuddyCLI(baseOpts())
	if !info.Installed || info.AuthReady || info.Ready {
		t.Fatalf("expected installed=true authReady=false ready=false without credentials, got %+v", info)
	}

	// 2. CODEBUDDY_API_KEY marks authReady & Ready.
	optsKey := baseOpts()
	optsKey.ExtraEnv["CODEBUDDY_API_KEY"] = "cb-test-key"
	infoKey := probeCodeBuddyCLI(optsKey)
	if !infoKey.Ready || !infoKey.AuthReady || !strings.EqualFold(infoKey.CommandPath, cbCmd) {
		t.Fatalf("expected ready=true with CODEBUDDY_API_KEY, got %+v", infoKey)
	}

	// 2b. Official Windows native installer path %LOCALAPPDATA%\codebuddy\bin\codebuddy.exe
	// must be detected with higher priority than %APPDATA%\npm\codebuddy.cmd.
	nativeBinDir := filepath.Join(env.LocalAppData, "codebuddy", "bin")
	_ = os.MkdirAll(nativeBinDir, 0755)
	nativeExe := filepath.Join(nativeBinDir, "codebuddy.exe")
	_ = os.WriteFile(nativeExe, []byte("MZ"), 0644)
	infoNative := probeCodeBuddyCLI(optsKey)
	if !infoNative.Ready || !strings.EqualFold(infoNative.CommandPath, nativeExe) {
		t.Fatalf("expected native %q to win over npm shim, got %+v", nativeExe, infoNative)
	}
	_ = os.Remove(nativeExe)

	// 3. Fallback to cbc.cmd + custom CODEBUDDY_CONFIG_DIR/models.json.
	_ = os.Remove(cbCmd)
	cbcCmd := filepath.Join(npmDir, "cbc.cmd")
	_ = os.WriteFile(cbcCmd, []byte("@echo off\r\n"), 0644)
	customCfg := filepath.Join(tmp, "custom-cb")
	_ = os.MkdirAll(customCfg, 0755)
	_ = os.WriteFile(filepath.Join(customCfg, "models.json"), []byte(`{"availableModels":["deepseek-v3"]}`), 0600)

	optsCustom := baseOpts()
	optsCustom.ExtraEnv["CODEBUDDY_CONFIG_DIR"] = customCfg
	infoCustom := probeCodeBuddyCLI(optsCustom)
	if !infoCustom.Ready || !strings.EqualFold(infoCustom.CommandPath, cbcCmd) {
		t.Fatalf("expected cbc.cmd + CODEBUDDY_CONFIG_DIR/models.json to be ready, got %+v", infoCustom)
	}

	// 4. Verify NormalizePreferredComputeEngine aliases.
	for _, alias := range []string{"codebuddy-cli", "codebuddy", "codebuddy-auto", "cbc", "CodeBuddy"} {
		if got := NormalizePreferredComputeEngine(alias); got != "codebuddy-cli" {
			t.Fatalf("NormalizePreferredComputeEngine(%q) = %q, want codebuddy-cli", alias, got)
		}
	}

	// 5. Verify buildCodeBuddyCLIArgs.
	if got := buildCodeBuddyCLIArgs(""); !reflect.DeepEqual(got, []string{"-p", "--output-format", "text"}) {
		t.Fatalf("unexpected default args: %v", got)
	}
	if got := buildCodeBuddyCLIArgs("codebuddy-auto"); !reflect.DeepEqual(got, []string{"-p", "--output-format", "text"}) {
		t.Fatalf("unexpected auto args: %v", got)
	}
	if got := buildCodeBuddyCLIArgs("deepseek-v3"); !reflect.DeepEqual(got, []string{"-p", "--output-format", "text", "--model", "deepseek-v3"}) {
		t.Fatalf("unexpected model args: %v", got)
	}
}

func TestComputeGatewayCodeBuddyModelsRoutingAndChat(t *testing.T) {
	tmp := t.TempDir()
	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	// Echoes received CLI args + stdin marker so we can verify flags and stdin delivery.
	script := "@echo off\r\nsetlocal\r\necho ARGS=%*\r\nfindstr /C:\"PING_CB\" >nul\r\nif %errorlevel%==0 (\r\n  echo CB_REPLY_OK\r\n) else (\r\n  echo CB_STDIN_MISS\r\n)\r\n"
	if err := os.WriteFile(fakeCB, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{
			ID:          "codebuddy-cli",
			Label:       "CodeBuddy (官方 CLI)",
			Kind:        "cli",
			Ready:       true,
			Installed:   true,
			AuthReady:   true,
			CommandPath: fakeCB,
			BinaryPath:  fakeCB,
		},
	}

	// 1. Verify /v1/models exposes codebuddy-cli, codebuddy-auto, codebuddy, cairn-auto.
	models := buildOpenAIModelList(engines)
	modelSet := map[string]string{}
	for _, m := range models {
		modelSet[m.ID] = m.OwnedBy
	}
	for _, want := range []string{"codebuddy-cli", "codebuddy-auto", "codebuddy"} {
		if modelSet[want] != "tencent-cli" {
			t.Fatalf("expected model %q owned_by tencent-cli, got %q (all=%+v)", want, modelSet[want], modelSet)
		}
	}
	if modelSet["cairn-auto"] == "" {
		t.Fatalf("expected cairn-auto in model list, got %+v", modelSet)
	}

	// 2. Verify resolveGatewayModelRoute for all codebuddy aliases & sub-model syntaxes.
	cases := []struct {
		reqModel     string
		wantCLIModel string
	}{
		{"codebuddy", ""},
		{"codebuddy-cli", ""},
		{"codebuddy-auto", ""},
		{"cbc", ""},
		{"codebuddy:deepseek-v3", "deepseek-v3"},
		{"codebuddy-cli:glm-4.5", "glm-4.5"},
		{"codebuddy-deepseek-v3", "deepseek-v3"},
		{"cairn-auto", ""},
	}
	for _, tc := range cases {
		r, err := resolveGatewayModelRoute(tc.reqModel, engines)
		if err != nil {
			t.Fatalf("resolveGatewayModelRoute(%q) error: %v", tc.reqModel, err)
		}
		if r.Engine.ID != "codebuddy-cli" || r.CLIModelArg != tc.wantCLIModel {
			t.Fatalf("resolveGatewayModelRoute(%q) = engine=%q cliModel=%q, want codebuddy-cli / %q",
				tc.reqModel, r.Engine.ID, r.CLIModelArg, tc.wantCLIModel)
		}
	}

	// 3. End-to-end non-streaming & streaming /v1/chat/completions through ComputeGatewayServer.
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo {
		return engines
	}, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Token = "sk-cairn-cb-test"
	handler := gw.buildHandler()

	// Non-streaming with explicit sub-model
	nonStreamBody := `{"model":"codebuddy:deepseek-v3","messages":[{"role":"user","content":"PING_CB hello"}],"stream":false}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(nonStreamBody))
	req.Header.Set("Authorization", "Bearer sk-cairn-cb-test")
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("non-streaming status=%d body=%s", rr.Code, rr.Body.String())
	}
	var resp struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode non-streaming resp: %v", err)
	}
	if resp.Model != "codebuddy:deepseek-v3" || len(resp.Choices) == 0 {
		t.Fatalf("unexpected non-streaming resp: %+v", resp)
	}
	content := resp.Choices[0].Message.Content
	if !strings.Contains(content, "-p --output-format json --max-turns 1") || !strings.Contains(content, "--model deepseek-v3") || !strings.Contains(content, "CB_REPLY_OK") {
		t.Fatalf("unexpected non-streaming content: %q", content)
	}

	// Streaming with codebuddy-auto
	streamBody := `{"model":"codebuddy-auto","messages":[{"role":"user","content":"PING_CB stream"}],"stream":true}`
	reqS := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(streamBody))
	reqS.Header.Set("Authorization", "Bearer sk-cairn-cb-test")
	reqS.Header.Set("Content-Type", "application/json")
	rrS := httptest.NewRecorder()
	handler.ServeHTTP(rrS, reqS)
	if rrS.Code != http.StatusOK {
		t.Fatalf("streaming status=%d body=%s", rrS.Code, rrS.Body.String())
	}
	sseBytes, _ := io.ReadAll(rrS.Body)
	sseText := string(sseBytes)
	if !strings.Contains(sseText, "CB_REPLY_OK") || !strings.Contains(sseText, "data: [DONE]") {
		t.Fatalf("unexpected SSE output: %s", sseText)
	}

	// 4. ExecuteComputeJob via router co-processor path
	jobRes := ExecuteComputeJob(context.Background(), "node-cb", ComputeJobPayload{
		JobID:          "job-cb-1",
		RequestedModel: "codebuddy:deepseek-v3",
		Prompt:         "PING_CB router job",
	}, "auto", engines, nil)
	if !jobRes.OK || jobRes.EngineUsed != "codebuddy-cli" || !strings.Contains(jobRes.Content, "CB_REPLY_OK") {
		t.Fatalf("unexpected ExecuteComputeJob result: %+v", jobRes)
	}
}

func TestCodeBuddyStreamJSONTrueStreamingAndUsage(t *testing.T) {
	// 1. Verify buildCodeBuddyCLIGatewayArgs (with --max-turns 1 and optional --tools "")
	if got := buildCodeBuddyCLIGatewayArgs(true, "", true); !reflect.DeepEqual(got, []string{"-p", "--output-format", "stream-json", "--include-partial-messages", "--max-turns", "1", "--tools", ""}) {
		t.Fatalf("unexpected streaming args: %v", got)
	}
	if got := buildCodeBuddyCLIGatewayArgs(true, "deepseek-v3", false); !reflect.DeepEqual(got, []string{"-p", "--output-format", "stream-json", "--include-partial-messages", "--max-turns", "1", "--model", "deepseek-v3"}) {
		t.Fatalf("unexpected streaming model args: %v", got)
	}
	if got := buildCodeBuddyCLIGatewayArgs(false, "glm-4.5", true); !reflect.DeepEqual(got, []string{"-p", "--output-format", "json", "--max-turns", "1", "--tools", "", "--model", "glm-4.5"}) {
		t.Fatalf("unexpected non-streaming model args: %v", got)
	}

	tmp := t.TempDir()
	streamOut := filepath.Join(tmp, "stream.ndjson")
	jsonOut := filepath.Join(tmp, "result.json")
	_ = os.WriteFile(streamOut, []byte(strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"cb-sess-1"}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"你好，"}}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"成蹊路由器！"}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"你好，成蹊路由器！"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"你好，成蹊路由器！","usage":{"input_tokens":120,"cache_read_input_tokens":80,"output_tokens":45},"total_cost_usd":0.0042}`,
	}, "\n")+"\n"), 0644)
	_ = os.WriteFile(jsonOut, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"非流式真实回复","usage":{"input_tokens":50,"cache_read_input_tokens":10,"output_tokens":20},"total_cost_usd":0.0018}`+"\n"), 0644)

	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	script := "@echo off\r\n" +
		"echo %* | findstr /C:\"stream-json\" >nul\r\n" +
		"if %errorlevel%==0 (\r\n" +
		"  type \"" + streamOut + "\"\r\n" +
		"  exit /b 0\r\n" +
		")\r\n" +
		"type \"" + jsonOut + "\"\r\n"
	if err := os.WriteFile(fakeCB, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{
		{
			ID:          "codebuddy-cli",
			Label:       "CodeBuddy (官方 CLI)",
			Kind:        "cli",
			Ready:       true,
			Installed:   true,
			AuthReady:   true,
			CommandPath: fakeCB,
			BinaryPath:  fakeCB,
		},
	}

	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Enabled = true
	gw.cfg.Token = "sk-cb-stream"
	handler := gw.buildHandler()

	// 2. Streaming request: verify incremental deltas, no duplicate text, and real usage SSE chunk
	reqS := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`))
	reqS.Header.Set("Authorization", "Bearer sk-cb-stream")
	reqS.Header.Set("Content-Type", "application/json")
	rrS := httptest.NewRecorder()
	handler.ServeHTTP(rrS, reqS)
	if rrS.Code != http.StatusOK {
		t.Fatalf("streaming status=%d body=%s", rrS.Code, rrS.Body.String())
	}

	var deltaParts []string
	var sawUsageChunk bool
	var gotPromptTokens, gotCompletionTokens, gotCachedTokens int64
	for _, line := range strings.Split(rrS.Body.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int64 `json:"prompt_tokens"`
				CompletionTokens    int64 `json:"completion_tokens"`
				PromptTokensDetails struct {
					CachedTokens int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err == nil {
			if len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != "" {
				deltaParts = append(deltaParts, chunk.Choices[0].Delta.Content)
			}
			if chunk.Usage != nil {
				sawUsageChunk = true
				gotPromptTokens = chunk.Usage.PromptTokens
				gotCompletionTokens = chunk.Usage.CompletionTokens
				gotCachedTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			}
		}
	}
	if len(deltaParts) != 2 || strings.Join(deltaParts, "") != "你好，成蹊路由器！" {
		t.Fatalf("expected 2 deduplicated incremental deltas totaling 你好，成蹊路由器！, got %q", deltaParts)
	}
	if !sawUsageChunk || gotPromptTokens != 200 || gotCompletionTokens != 45 || gotCachedTokens != 80 {
		t.Fatalf("unexpected SSE usage: saw=%v prompt=%d completion=%d cached=%d", sawUsageChunk, gotPromptTokens, gotCompletionTokens, gotCachedTokens)
	}

	// 3. Non-streaming request: verify JSON output + real usage extraction
	reqN := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy:glm-4.5","messages":[{"role":"user","content":"hello"}],"stream":false}`))
	reqN.Header.Set("Authorization", "Bearer sk-cb-stream")
	reqN.Header.Set("Content-Type", "application/json")
	rrN := httptest.NewRecorder()
	handler.ServeHTTP(rrN, reqN)
	if rrN.Code != http.StatusOK {
		t.Fatalf("non-streaming status=%d body=%s", rrN.Code, rrN.Body.String())
	}
	var respN struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(rrN.Body.Bytes(), &respN); err != nil {
		t.Fatalf("decode non-streaming resp: %v", err)
	}
	if len(respN.Choices) == 0 || respN.Choices[0].Message.Content != "非流式真实回复" {
		t.Fatalf("unexpected non-streaming content: %+v", respN)
	}
	if respN.Usage.PromptTokens != 60 || respN.Usage.CompletionTokens != 20 {
		t.Fatalf("unexpected non-streaming usage: %+v", respN.Usage)
	}

	// 4. Verify accumulated gateway stats & heartbeat metrics include both CodeBuddy calls
	st := gw.Status(context.Background())
	if st.TotalInputTokens != 170 || st.TotalCacheReadTokens != 90 || st.TotalOutputTokens != 65 || st.TodayRequests != 2 {
		t.Fatalf("unexpected gateway stats: in=%d cacheRead=%d out=%d todayReqs=%d",
			st.TotalInputTokens, st.TotalCacheReadTokens, st.TotalOutputTokens, st.TodayRequests)
	}
	hb := gw.HeartbeatInfo(engines)
	if hb.TotalInputTokens != 170 || hb.TotalOutputTokens != 65 || hb.CacheReadTokens != 90 {
		t.Fatalf("unexpected heartbeat usage: %+v", hb)
	}
}

func TestCodeBuddyStreamJSONFlagFallback(t *testing.T) {
	tmp := t.TempDir()
	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	// Simulate an older CLI that rejects --include-partial-messages and --output-format json,
	// succeeding only when retried with --output-format text.
	script := "@echo off\r\n" +
		"echo %* | findstr /C:\"include-partial-messages\" >nul\r\n" +
		"if %errorlevel%==0 (\r\n" +
		"  echo error: unknown option '--include-partial-messages' 1>&2\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"echo %* | findstr /C:\"--output-format json\" >nul\r\n" +
		"if %errorlevel%==0 (\r\n" +
		"  echo error: invalid output-format 'json' 1>&2\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"echo FALLBACK_TEXT_OK\r\n"
	if err := os.WriteFile(fakeCB, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{{
		ID: "codebuddy-cli", Kind: "cli", Ready: true, Installed: true, AuthReady: true,
		CommandPath: fakeCB, BinaryPath: fakeCB,
	}}
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Token = "sk-cb-fb"
	handler := gw.buildHandler()

	// 1. P1-3 fail-closed: when DisableTools=true (default), MUST NOT fall back to unprotected text args without --tools "".
	reqFailS := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	reqFailS.Header.Set("Authorization", "Bearer sk-cb-fb")
	rrFailS := httptest.NewRecorder()
	handler.ServeHTTP(rrFailS, reqFailS)
	if rrFailS.Code == http.StatusOK || strings.Contains(rrFailS.Body.String(), "FALLBACK_TEXT_OK") {
		t.Fatalf("expected fail-closed error when DisableTools=true (streaming), got status=%d body=%s", rrFailS.Code, rrFailS.Body.String())
	}

	reqFailN := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	reqFailN.Header.Set("Authorization", "Bearer sk-cb-fb")
	rrFailN := httptest.NewRecorder()
	handler.ServeHTTP(rrFailN, reqFailN)
	if rrFailN.Code == http.StatusOK || strings.Contains(rrFailN.Body.String(), "FALLBACK_TEXT_OK") {
		t.Fatalf("expected fail-closed error when DisableTools=true (non-streaming), got status=%d body=%s", rrFailN.Code, rrFailN.Body.String())
	}

	// 1b. LocalAIPool fail-closed when inference_only (disableTools=true).
	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	poolRes := pool.Execute(context.Background(), LocalAIPoolRequest{
		PreferredEngine: "codebuddy-cli",
		Prompt:          "hi",
		CLIMode:         CLIModeInferenceOnly,
	})
	if poolRes.OK || strings.Contains(poolRes.Content, "FALLBACK_TEXT_OK") {
		t.Fatalf("expected LocalAIPool fail-closed when disableTools=true, got %+v", poolRes)
	}

	// 1c. ExecuteComputeJob (compute_bridge) fail-closed when CLI rejects --tools "".
	fakeCBRejectTools := filepath.Join(tmp, "codebuddy_notools.cmd")
	rejectToolsScript := "@echo off\r\n" +
		"echo %* | findstr /C:\"--tools\" >nul\r\n" +
		"if %errorlevel%==0 (\r\n" +
		"  echo error: unknown option '--tools' 1>&2\r\n" +
		"  exit /b 1\r\n" +
		")\r\n" +
		"echo UNSAFE_FALLBACK_RAN\r\n"
	if err := os.WriteFile(fakeCBRejectTools, []byte(rejectToolsScript), 0644); err != nil {
		t.Fatal(err)
	}
	bridgeRes := ExecuteComputeJob(context.Background(), "node-fc", ComputeJobPayload{
		JobID:          "job-fc-1",
		RequestedModel: "codebuddy-auto",
		Prompt:         "hello",
	}, "codebuddy-cli", []ComputeEngineInfo{{
		ID: "codebuddy-cli", Kind: "cli", Ready: true, Installed: true, AuthReady: true,
		CommandPath: fakeCBRejectTools, BinaryPath: fakeCBRejectTools,
	}}, nil)
	if bridgeRes.OK || strings.Contains(bridgeRes.Content, "UNSAFE_FALLBACK_RAN") {
		t.Fatalf("expected ExecuteComputeJob fail-closed when --tools is unsupported, got %+v", bridgeRes)
	}

	// 2. When DisableTools=false and explicitly running in loopback agentic_action mode,
	// structured-flag fallback to text mode still works.
	gw.cfg.DisableTools = false

	// Streaming fallback
	reqS := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	reqS.RemoteAddr = "127.0.0.1:12345"
	reqS.Header.Set("Authorization", "Bearer sk-cb-fb")
	reqS.Header.Set("X-Cairn-CLI-Mode", CLIModeAgenticAction)
	reqS.Header.Set("X-Cairn-Runner-Mode", RunnerModeLocalAgentCLI)
	rrS := httptest.NewRecorder()
	handler.ServeHTTP(rrS, reqS)
	if rrS.Code != http.StatusOK || !strings.Contains(rrS.Body.String(), "FALLBACK_TEXT_OK") {
		t.Fatalf("streaming fallback failed: status=%d body=%s", rrS.Code, rrS.Body.String())
	}

	// Non-streaming fallback
	reqN := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	reqN.RemoteAddr = "127.0.0.1:12345"
	reqN.Header.Set("Authorization", "Bearer sk-cb-fb")
	reqN.Header.Set("X-Cairn-CLI-Mode", CLIModeAgenticAction)
	reqN.Header.Set("X-Cairn-Runner-Mode", RunnerModeLocalAgentCLI)
	rrN := httptest.NewRecorder()
	handler.ServeHTTP(rrN, reqN)
	if rrN.Code != http.StatusOK || !strings.Contains(rrN.Body.String(), "FALLBACK_TEXT_OK") {
		t.Fatalf("non-streaming fallback failed: status=%d body=%s", rrN.Code, rrN.Body.String())
	}
}

func TestCodeBuddyDynamicModelDiscoveryAndGatewayExposure(t *testing.T) {
	tmp := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(tmp, "user"),
		AppData:      filepath.Join(tmp, "roaming"),
		LocalAppData: filepath.Join(tmp, "local"),
	}
	cbDir := filepath.Join(env.UserProfile, ".codebuddy")
	_ = os.MkdirAll(cbDir, 0755)
	nativeBinDir := filepath.Join(env.LocalAppData, "codebuddy", "bin")
	_ = os.MkdirAll(nativeBinDir, 0755)
	fakeCB := filepath.Join(nativeBinDir, "codebuddy.cmd")
	_ = os.WriteFile(fakeCB, []byte("@echo off\r\necho ARGS=%*\r\n"), 0644)

	// Write models.json (with object array + availableModels + illegal chars + duplicates) and settings.json
	modelsJSON := `{
		"models": [
			{"id": "deepseek-v3.2", "name": "DeepSeek V3.2"},
			{"id": "glm-4.6", "name": "GLM 4.6"},
			{"id": "bad model; rm -rf", "name": "Bad"},
			{"id": "../evil", "name": "Evil"}
		],
		"availableModels": ["deepseek-v3.2", "GLM-4.6", "deepseek-v3.2", "auto", "bad;cmd"]
	}`
	_ = os.WriteFile(filepath.Join(cbDir, "models.json"), []byte(modelsJSON), 0600)
	_ = os.WriteFile(filepath.Join(cbDir, "settings.json"), []byte(`{"defaultModel":"hunyuan-turbos"}`), 0600)

	opts := ComputeScannerOptions{
		Env:        env,
		LookPathFn: func(string) (string, error) { return "", os.ErrNotExist },
		ExtraEnv: map[string]string{
			"CODEBUDDY_API_KEY":    "cb-key",
			"CODEBUDDY_AUTH_TOKEN": "",
			"CODEBUDDY_CONFIG_DIR": "",
			"NVM_SYMLINK":          "",
			"ProgramFiles":         "",
		},
	}

	info := probeCodeBuddyCLI(opts)
	if !info.Ready {
		t.Fatalf("expected ready=true, got %+v", info)
	}
	wantModels := []string{"deepseek-v3.2", "GLM-4.6", "hunyuan-turbos"}
	if !reflect.DeepEqual(info.Models, wantModels) {
		t.Fatalf("discovered models = %v, want %v", info.Models, wantModels)
	}
	if info.Model != "hunyuan-turbos" {
		t.Fatalf("default model = %q, want hunyuan-turbos", info.Model)
	}

	// Verify GET /v1/models and HeartbeatInfo expose codebuddy:<model_id> alongside safe fallbacks
	engines := []ComputeEngineInfo{info}
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Enabled = true
	gw.cfg.Token = "sk-cb-models"
	handler := gw.buildHandler()

	reqM := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqM.Header.Set("Authorization", "Bearer sk-cb-models")
	rrM := httptest.NewRecorder()
	handler.ServeHTTP(rrM, reqM)
	if rrM.Code != http.StatusOK {
		t.Fatalf("/v1/models status=%d body=%s", rrM.Code, rrM.Body.String())
	}
	var modelsResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rrM.Body.Bytes(), &modelsResp); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	gotIDs := map[string]bool{}
	for _, m := range modelsResp.Data {
		gotIDs[m.ID] = true
	}
	for _, want := range []string{
		"codebuddy-cli", "codebuddy-auto", "codebuddy",
		"codebuddy:deepseek-v3.2", "codebuddy:GLM-4.6", "codebuddy:hunyuan-turbos",
	} {
		if !gotIDs[want] {
			t.Fatalf("missing expected model %q in /v1/models: %+v", want, gotIDs)
		}
	}
	for id := range gotIDs {
		if strings.Contains(id, "bad") || strings.Contains(id, "evil") {
			t.Fatalf("illegal model leaked into /v1/models: %q", id)
		}
	}

	hb := gw.HeartbeatInfo(engines)
	hbHasSub := false
	for _, m := range hb.Models {
		if m == "codebuddy:deepseek-v3.2" {
			hbHasSub = true
		}
	}
	if !hbHasSub {
		t.Fatalf("HeartbeatInfo missing codebuddy:deepseek-v3.2: %v", hb.Models)
	}

	// Verify POST /v1/chat/completions passes --model deepseek-v3.2
	reqC := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy:deepseek-v3.2","messages":[{"role":"user","content":"ping"}],"stream":false}`))
	reqC.Header.Set("Authorization", "Bearer sk-cb-models")
	rrC := httptest.NewRecorder()
	handler.ServeHTTP(rrC, reqC)
	if rrC.Code != http.StatusOK || !strings.Contains(rrC.Body.String(), "--model deepseek-v3.2") {
		t.Fatalf("chat completions did not pass --model deepseek-v3.2: status=%d body=%s", rrC.Code, rrC.Body.String())
	}
}

func TestCodeBuddyConcurrencyQueueAndTimeout429(t *testing.T) {
	tmp := t.TempDir()
	slowCB := filepath.Join(tmp, "codebuddy.cmd")
	// Sleeps ~1s then outputs valid JSON result
	script := "@echo off\r\nping -n 2 127.0.0.1 >nul\r\necho {\"type\":\"result\",\"is_error\":false,\"result\":\"QUEUED_OK\"}\r\n"
	if err := os.WriteFile(slowCB, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{{
		ID: "codebuddy-cli", Kind: "cli", Ready: true, Installed: true, AuthReady: true,
		CommandPath: slowCB, BinaryPath: slowCB,
	}}

	// 1. With QueueWaitTimeout=5s and MaxConcurrent=1, 2 concurrent requests both succeed via queueing
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats1.json")
	gw.cfg.Token = "sk-q-ok"
	gw.cfg.MaxConcurrent = 1
	gw.cfg.QueueWaitTimeout = 5 * time.Second
	ts := httptest.NewServer(gw.buildHandler())
	defer ts.Close()

	body := `{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":false}`
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer sk-q-ok")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				codes[idx] = 0
				return
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			codes[idx] = resp.StatusCode
		}(i)
	}
	wg.Wait()
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("expected both queued requests to return 200, got %v", codes)
	}

	// 2. With short QueueWaitTimeout=120ms and MaxConcurrent=1, second concurrent request times out with HTTP 429
	gw2 := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw2.statsPath = filepath.Join(tmp, "stats2.json")
	gw2.cfg.Token = "sk-q-429"
	gw2.cfg.MaxConcurrent = 1
	gw2.cfg.QueueWaitTimeout = 120 * time.Millisecond
	ts2 := httptest.NewServer(gw2.buildHandler())
	defer ts2.Close()

	done1 := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts2.URL+"/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer sk-q-429")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done1 <- 0
			return
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		done1 <- resp.StatusCode
	}()
	time.Sleep(100 * time.Millisecond)

	req2, _ := http.NewRequest(http.MethodPost, ts2.URL+"/v1/chat/completions", bytes.NewBufferString(body))
	req2.Header.Set("Authorization", "Bearer sk-q-429")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(raw2), "rate_limit_exceeded") {
		t.Fatalf("expected queued timeout 429, got status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	if code1 := <-done1; code1 != http.StatusOK {
		t.Fatalf("first request expected 200, got %d", code1)
	}
}

func TestCodeBuddyRateLimitAndQuotaCooldown429(t *testing.T) {
	tmp := t.TempDir()
	marker := filepath.Join(tmp, "invoked.txt")
	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	// Fails with Chinese quota exhausted / 429 message and writes a marker line per invocation
	script := "@echo off\r\necho hit >> \"" + marker + "\"\r\necho Error 429: 积分不足，请充值或稍后重试 1>&2\r\nexit /b 1\r\n"
	if err := os.WriteFile(fakeCB, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	engines := []ComputeEngineInfo{{
		ID: "codebuddy-cli", Kind: "cli", Ready: true, Installed: true, AuthReady: true,
		CommandPath: fakeCB, BinaryPath: fakeCB,
	}}

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Token = "sk-rl-test"
	gw.rateLimitCooldown = 30 * time.Second
	gw.nowFn = func() time.Time { return now }
	handler := gw.buildHandler()

	// 1st call triggers CLI -> classified as insufficient_quota -> HTTP 429 + local cooldown
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	req1.Header.Set("Authorization", "Bearer sk-rl-test")
	rr1 := httptest.NewRecorder()
	handler.ServeHTTP(rr1, req1)
	if rr1.Code != http.StatusTooManyRequests || !strings.Contains(rr1.Body.String(), "insufficient_quota") {
		t.Fatalf("expected 429 insufficient_quota, got status=%d body=%s", rr1.Code, rr1.Body.String())
	}

	// 2nd call during cooldown returns HTTP 429 engine_cooldown WITHOUT invoking CLI again
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	req2.Header.Set("Authorization", "Bearer sk-rl-test")
	rr2 := httptest.NewRecorder()
	handler.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusTooManyRequests || !strings.Contains(rr2.Body.String(), "engine_cooldown") {
		t.Fatalf("expected 429 engine_cooldown, got status=%d body=%s", rr2.Code, rr2.Body.String())
	}
	invocations, _ := os.ReadFile(marker)
	if lines := strings.Split(strings.TrimSpace(string(invocations)), "\n"); len(lines) != 1 {
		t.Fatalf("expected CLI invoked only once before cooldown, got %d invocations", len(lines))
	}

	// Status exposes active cooldown
	st := gw.Status(context.Background())
	if st.EngineCooldowns["codebuddy-cli"] == "" {
		t.Fatalf("expected codebuddy-cli in EngineCooldowns, got %+v", st.EngineCooldowns)
	}

	// Advance clock past cooldown -> cooldown clears automatically
	now = now.Add(35 * time.Second)
	stAfter := gw.Status(context.Background())
	if len(stAfter.EngineCooldowns) != 0 {
		t.Fatalf("expected cooldown cleared after expiry, got %+v", stAfter.EngineCooldowns)
	}
}

func TestComputeGatewayMultiRouterConcurrentTokensAndStats(t *testing.T) {
	// Verify UpsertSavedRouter auto-generates independent GatewayToken per router
	var routers []SavedRouterProfile
	routers = UpsertSavedRouter(routers, SavedRouterProfile{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "mcp-a"})
	routers = UpsertSavedRouter(routers, SavedRouterProfile{RouterIP: "192.168.50.1", RouterPort: 80, McpToken: "mcp-b"})
	if len(routers) != 2 || routers[0].GatewayToken == "" || routers[1].GatewayToken == "" || routers[0].GatewayToken == routers[1].GatewayToken {
		t.Fatalf("expected 2 distinct router gateway tokens, got %+v", routers)
	}

	tmp := t.TempDir()
	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	_ = os.WriteFile(fakeCB, []byte("@echo off\r\necho {\"type\":\"result\",\"is_error\":false,\"result\":\"MULTI_OK\"}\r\n"), 0644)

	engines := []ComputeEngineInfo{{
		ID: "codebuddy-cli", Kind: "cli", Ready: true, Installed: true, AuthReady: true,
		CommandPath: fakeCB, BinaryPath: fakeCB,
	}}
	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(tmp, "stats.json")
	gw.cfg.Token = "sk-primary"
	gw.cfg.MaxConcurrent = 2
	gw.SetRouterTokens(map[string]string{
		routers[0].ID: routers[0].GatewayToken,
		routers[1].ID: routers[1].GatewayToken,
	})
	handler := gw.buildHandler()

	// Both routers access concurrently using their own dedicated tokens
	var wg sync.WaitGroup
	for _, r := range routers {
		wg.Add(1)
		go func(prof SavedRouterProfile) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"codebuddy-auto","messages":[{"role":"user","content":"ping"}],"stream":false}`))
			req.Header.Set("Authorization", "Bearer "+prof.GatewayToken)
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "MULTI_OK") {
				t.Errorf("router %s failed: status=%d body=%s", prof.ID, rr.Code, rr.Body.String())
			}
		}(r)
	}
	wg.Wait()

	// Unknown token still rejected with 401
	reqBad := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqBad.Header.Set("Authorization", "Bearer sk-unknown")
	rrBad := httptest.NewRecorder()
	handler.ServeHTTP(rrBad, reqBad)
	if rrBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unknown token, got %d", rrBad.Code)
	}

	// Verify per-router stats recorded cleanly
	st := gw.Status(context.Background())
	if len(st.RouterStats) != 2 {
		t.Fatalf("expected 2 router stats entries, got %+v", st.RouterStats)
	}
	for _, rs := range st.RouterStats {
		if rs.TotalRequests != 1 || rs.SuccessCount != 1 {
			t.Fatalf("unexpected router stat for %s: %+v", rs.RouterID, rs)
		}
	}
}

func TestWebPanelCLIOnboardingCardAndLaunchLoginAPI(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	tmp := t.TempDir()
	fakeCB := filepath.Join(tmp, "codebuddy.cmd")
	_ = os.WriteFile(fakeCB, []byte("@echo off\r\n"), 0644)

	// Inject deterministic engine states (codebuddy installed but not logged in; claude not installed)
	app.compute.mu.Lock()
	app.compute.scannedAt = "2026-12-16T12:00:00Z"
	app.compute.engines = []ComputeEngineInfo{
		{
			ID:         "claude-cli",
			Label:      "Claude Code (官方 CLI)",
			Kind:       "cli",
			Installed:  false,
			AuthReady:  false,
			Ready:      false,
			InstallCmd: "irm https://claude.ai/install.ps1 | iex",
			LoginCmd:   "claude",
		},
		{
			ID:          "codebuddy-cli",
			Label:       "CodeBuddy (官方 CLI)",
			Kind:        "cli",
			Installed:   true,
			AuthReady:   false,
			Ready:       false,
			CommandPath: fakeCB,
			BinaryPath:  fakeCB,
			InstallCmd:  "irm https://www.codebuddy.cn/cli/install.ps1 | iex",
			LoginCmd:    "codebuddy",
		},
	}
	app.compute.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Verify panel HTML includes the official CLI onboarding card and commands
	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(htmlBytes)
	for _, must := range []string{
		`id="popoverComputeEnginesCard"`,
		`id="computeEnginesList"`,
		`id="btnRefreshComputeEngines"`,
		`irm https://www.codebuddy.cn/cli/install.ps1 | iex`,
		`复制安装命令`,
		`打开登录终端`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("webpanel HTML missing CLI onboarding element %q", must)
		}
	}

	// 2. Verify /api/compute/launch-login rejects invalid & uninstalled engines, and launches installed CLI via hook
	var launchedTitle, launchedBin string
	prevHook := launchCLILoginTerminalHook
	launchCLILoginTerminalHook = func(title, binPath string) error {
		launchedTitle = title
		launchedBin = binPath
		return nil
	}
	defer func() { launchCLILoginTerminalHook = prevHook }()

	// Invalid engine ID -> 400
	respBad, err := http.Post(wp.URL()+"/api/compute/launch-login", "application/json", bytes.NewBufferString(`{"engine_id":"evil;calc"}`))
	if err != nil {
		t.Fatal(err)
	}
	respBad.Body.Close()
	if respBad.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid engine_id, got %d", respBad.StatusCode)
	}

	// Uninstalled CLI -> 400
	respUninst, err := http.Post(wp.URL()+"/api/compute/launch-login", "application/json", bytes.NewBufferString(`{"engine_id":"claude-cli"}`))
	if err != nil {
		t.Fatal(err)
	}
	respUninst.Body.Close()
	if respUninst.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for uninstalled claude-cli, got %d", respUninst.StatusCode)
	}

	// Installed CodeBuddy CLI -> 200 and hook called with exact binary path
	respOK, err := http.Post(wp.URL()+"/api/compute/launch-login", "application/json", bytes.NewBufferString(`{"engine_id":"codebuddy-cli"}`))
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(respOK.Body)
	respOK.Body.Close()
	if respOK.StatusCode != http.StatusOK || !strings.Contains(string(okBody), `"login_cmd":"codebuddy"`) {
		t.Fatalf("expected 200 launch-login for codebuddy-cli, got status=%d body=%s", respOK.StatusCode, string(okBody))
	}
	if !strings.Contains(launchedTitle, "CodeBuddy") || !strings.EqualFold(launchedBin, fakeCB) {
		t.Fatalf("unexpected launch hook args: title=%q bin=%q", launchedTitle, launchedBin)
	}
}
