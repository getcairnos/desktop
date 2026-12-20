package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestCustomLocalAIEndpointPersistenceAndProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-local-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			writeJSON(w, http.StatusOK, map[string]any{
				"data": []map[string]any{
					{"id": "qwen2.5-14b"},
					{"id": "deepseek-r1-7b"},
				},
			})
		case "/v1/chat/completions":
			writeJSON(w, http.StatusOK, map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"role": "assistant", "content": "local-api-ok"}},
				},
				"usage": map[string]any{
					"prompt_tokens":     12,
					"completion_tokens": 5,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	settingsPath := filepath.Join(t.TempDir(), "helper_settings.json")
	orig := ReadHelperSettingsAt(settingsPath)
	orig.CustomAIEndpoints = []CustomLocalAIEndpoint{
		{
			ID:      "vllm-local",
			Name:    "本地 vLLM",
			BaseURL: srv.URL + "/v1",
			APIKey:  "sk-local-secret",
			Model:   "qwen2.5-14b",
			Tier:    "strong",
			Enabled: true,
		},
		{
			Name:    "Invalid Scheme",
			BaseURL: "ftp://127.0.0.1:9999",
			Enabled: true,
		},
	}
	if err := SaveHelperSettingsAt(settingsPath, orig); err != nil {
		t.Fatalf("SaveHelperSettingsAt failed: %v", err)
	}
	loaded := ReadHelperSettingsAt(settingsPath)
	if len(loaded.CustomAIEndpoints) != 1 {
		t.Fatalf("expected 1 valid custom endpoint after reload, got %d", len(loaded.CustomAIEndpoints))
	}
	ep := loaded.CustomAIEndpoints[0]
	if ep.ID != "vllm-local" || ep.Tier != "strong" || ep.APIKey != "sk-local-secret" {
		t.Fatalf("unexpected reloaded endpoint: %+v", ep)
	}

	// Probe endpoint
	eng := probeCustomOpenAIHTTP(context.Background(), ep, srv.Client())
	if !eng.Ready || !eng.Installed || !eng.AuthReady {
		t.Fatalf("expected custom endpoint ready, got %+v", eng)
	}
	if eng.ID != "custom-vllm-local" || eng.Model != "qwen2.5-14b" || len(eng.Models) != 2 {
		t.Fatalf("unexpected probed custom engine: %+v", eng)
	}

	// Ensure APIKey is never serialized to JSON
	b, _ := json.Marshal(eng)
	if strings.Contains(string(b), "sk-local-secret") {
		t.Fatalf("ComputeEngineInfo must never serialize APIKey to JSON: %s", string(b))
	}

	// Execute chat via custom endpoint
	reply, usage, err := runCustomOpenAIChat(context.Background(), ep.BaseURL, ep.APIKey, ep.Model, []ComputeChatMessage{{Role: "user", Content: "hi"}}, srv.Client())
	if err != nil {
		t.Fatalf("runCustomOpenAIChat failed: %v", err)
	}
	if reply != "local-api-ok" || usage.InputTokens != 12 || usage.OutputTokens != 5 {
		t.Fatalf("unexpected reply/usage: %q %+v", reply, usage)
	}
}

func TestLocalAIPoolTieringFailoverAndRouterFallback(t *testing.T) {
	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude", Kind: "cli", Tier: "strong", Ready: true},
		{ID: "gemini-cli", Label: "Gemini", Kind: "cli", Tier: "fast", Ready: true},
		{ID: "codebuddy-cli", Label: "CodeBuddy", Kind: "cli", Tier: "fast", Ready: true},
	}

	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)

	// 1. Verify tier ordering: fast prefers codebuddy-cli -> gemini-cli -> claude-cli
	fastOrder := pool.OrderPoolCandidates(engines, LocalAITierFast, "")
	if len(fastOrder) != 3 || fastOrder[0].ID != "codebuddy-cli" || fastOrder[1].ID != "gemini-cli" {
		t.Fatalf("unexpected fast tier order: %+v", fastOrder)
	}
	// strong prefers claude-cli first
	strongOrder := pool.OrderPoolCandidates(engines, LocalAITierStrong, "")
	if len(strongOrder) != 3 || strongOrder[0].ID != "claude-cli" {
		t.Fatalf("unexpected strong tier order: %+v", strongOrder)
	}

	// 2. Verify 429 rate-limit triggers cooldown and seamlessly fails over to next engine
	var tried []string
	pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		tried = append(tried, engine.ID)
		if engine.ID == "codebuddy-cli" {
			return "", "", ClaudeTokenUsage{}, errors.New("HTTP 429: rate_limit_exceeded")
		}
		return "answered-by-" + engine.ID, engine.ID, ClaudeTokenUsage{InputTokens: 10, OutputTokens: 5}, nil
	}

	res := pool.Execute(context.Background(), LocalAIPoolRequest{
		Tier:   LocalAITierFast,
		Prompt: "diagnose network",
	})
	if !res.OK || res.EngineUsed != "gemini-cli" || res.Source != "local_pool" {
		t.Fatalf("expected failover to gemini-cli, got %+v (tried=%v)", res, tried)
	}
	if cooling, _, _ := pool.EngineCooldownState("codebuddy-cli"); !cooling {
		t.Fatalf("expected codebuddy-cli to be in cooldown after 429")
	}

	// 3. Verify seamless fallback to paired Cairn Router lightweight API when all local engines fail
	pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		return "", "", ClaudeTokenUsage{}, errors.New("transient failure")
	}
	pool.routerFallbackFn = func(ctx context.Context, req LocalAIPoolRequest) (string, error) {
		return "router-light-api-reply", nil
	}
	fbRes := pool.Execute(context.Background(), LocalAIPoolRequest{
		Tier:                LocalAITierStrong,
		Prompt:              "help me",
		AllowRouterFallback: true,
	})
	if !fbRes.OK || fbRes.Source != "router_fallback" || fbRes.Content != "router-light-api-reply" {
		t.Fatalf("expected router_fallback, got %+v", fbRes)
	}
}

func TestStructuredCLIOutputParsers(t *testing.T) {
	gemJSON := `{"response":"Gemini diagnosis ok","stats":{"models":{"gemini-2.5-flash":{"tokens":{"prompt":100,"candidates":40,"cached":20}}}}}`
	txt, usage, err := parseGeminiStructuredOutput(gemJSON)
	if err != nil || txt != "Gemini diagnosis ok" || usage.InputTokens != 100 || usage.OutputTokens != 40 || usage.CacheReadInputTokens != 20 {
		t.Fatalf("unexpected gemini parse: txt=%q usage=%+v err=%v", txt, usage, err)
	}

	codexJSONL := strings.Join([]string{
		`{"type":"thread.started","thread_id":"t1"}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"Codex diagnosis ok"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":80,"cached_input_tokens":10,"output_tokens":25}}`,
	}, "\n")
	cTxt, cUsage, cErr := parseCodexStructuredOutput(codexJSONL)
	if cErr != nil || cTxt != "Codex diagnosis ok" || cUsage.InputTokens != 80 || cUsage.OutputTokens != 25 || cUsage.CacheReadInputTokens != 10 {
		t.Fatalf("unexpected codex parse: txt=%q usage=%+v err=%v", cTxt, cUsage, cErr)
	}
}

func TestPowerSuspendZeroSecondDrainingAndResume(t *testing.T) {
	var mu sync.Mutex
	var received []ComputeNodeHeartbeatPayload

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/compute-node/heartbeat" || r.URL.Path == "/api/ai-butler/compute-node/offline" {
			var p ComputeNodeHeartbeatPayload
			_ = json.NewDecoder(r.Body).Decode(&p)
			mu.Lock()
			received = append(received, p)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	defer srv.Close()

	mgr := NewComputeBridgeManager("host-power-test", "AI 电脑助手 (TEST)", func() (bool, string) {
		return true, "auto"
	})
	creds := PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-power-test",
	}
	rc := &RouterClient{BaseURL: srv.URL, HTTP: srv.Client()}
	mgr.mu.Lock()
	mgr.creds = &creds
	mgr.clientOverride = rc
	mgr.mu.Unlock()

	// Suspend -> 0s draining/offline heartbeat
	if err := mgr.NotifyPowerDraining(context.Background(), "suspend"); err != nil {
		t.Fatalf("NotifyPowerDraining failed: %v", err)
	}
	st := mgr.Status(context.Background(), false)
	if !st.Draining || st.DrainingReason != "suspend" {
		t.Fatalf("expected draining=true reason=suspend, got %+v", st)
	}

	// Normal SendHeartbeatOnce must be suppressed while draining
	_ = mgr.SendHeartbeatOnce(context.Background(), creds, rc)

	mu.Lock()
	if len(received) != 1 {
		mu.Unlock()
		t.Fatalf("expected exactly 1 draining heartbeat, got %d", len(received))
	}
	if !received[0].Draining || !received[0].Offline || received[0].OfflineReason != "suspend" || received[0].Authorized {
		p := received[0]
		mu.Unlock()
		t.Fatalf("unexpected draining payload: %+v", p)
	}
	mu.Unlock()

	// Resume clears draining flag and allows normal heartbeat again
	mgr.NotifyPowerResumed()
	st2 := mgr.Status(context.Background(), false)
	if st2.Draining {
		t.Fatalf("expected draining=false after NotifyPowerResumed")
	}
}

func TestEnvAutopilotSceneDiagnosisAndSafeFix(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	// Scene detection
	s1, _, _ := DetectEnvironmentScene(true, true, true, false, false, "CN")
	if s1 != SceneCompanyCairnLAN {
		t.Fatalf("expected company_cairn_lan, got %s", s1)
	}
	s2, _, _ := DetectEnvironmentScene(true, false, false, true, false, "CN")
	if s2 != SceneRoamingGuard {
		t.Fatalf("expected roaming_guard, got %s", s2)
	}
	s3, _, _ := DetectEnvironmentScene(false, false, false, false, false, "US")
	if s3 != SceneOverseasNetwork {
		t.Fatalf("expected overseas_network, got %s", s3)
	}

	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo {
		return []ComputeEngineInfo{{ID: "gemini-cli", Ready: true, Tier: "fast"}}
	}, nil)
	pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		if strings.Contains(prompt, "mcp_token") || strings.Contains(prompt, "api_key") {
			t.Fatalf("autopilot snapshot must not contain credentials")
		}
		return `{"diagnosis":"检测到系统代理残留导致访问异常，建议一键清理并刷新 DNS。","root_cause":"系统代理残留","actions":["clean_system_proxy","flush_dns","rm_rf_evil"]}`, "gemini-cli", ClaudeTokenUsage{}, nil
	}

	ap := NewEnvAutopilotManager(app, pool)
	ap.collectConflicts = func(routerIP string, connected, ownRoaming bool) LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{
			SystemProxy: SystemProxyCheck{HasConflict: true},
		}
	}
	ap.scanDevProxies = func() DevProxyReport { return DevProxyReport{} }
	dnsFlushed := false
	ap.flushDNS = func(ctx context.Context) FlushDNSResult {
		dnsFlushed = true
		return FlushDNSResult{OK: true, Output: "flushed"}
	}

	diag := ap.RunDiagnosis(context.Background(), "manual", false)
	if !diag.OK || diag.AISource != "local_pool" || !strings.Contains(diag.Diagnosis, "系统代理残留") {
		t.Fatalf("unexpected autopilot diagnosis: %+v", diag)
	}
	// Non-whitelisted action "rm_rf_evil" must be stripped
	for _, act := range diag.RecommendedActions {
		if act.Key == "rm_rf_evil" {
			t.Fatalf("non-whitelisted action must never appear in recommended actions")
		}
	}

	fixRes := ap.ExecuteSafeActions(context.Background(), []string{"flush_dns", "rm_rf_evil"})
	if !fixRes.OK || !dnsFlushed || len(fixRes.ExecutedActions) != 1 || fixRes.ExecutedActions[0].Key != "flush_dns" {
		t.Fatalf("unexpected ExecuteSafeActions result: %+v", fixRes)
	}
}

func TestStage1WebPanelEndpointsAndUI(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "stage1_settings.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Check HTML branding and Stage 1 cards
	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, must := range []string{
		`<title>AI 电脑助手</title>`,
		`<span class="brand-title">AI 电脑助手</span>`,
		`id="popoverAutopilotCard"`,
		`id="btnAutopilotDiagnose"`,
		`id="aiShareHubToggle"`,
		`id="popoverAIShareHubCard"`,
		`id="btnAddCustomApi"`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("Stage 1 HTML missing %q", must)
		}
	}

	// 2. POST /api/ai-pool/custom-endpoints upsert + persistence + delete
	postJSON := func(path string, payload any) (*http.Response, map[string]any) {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, wp.URL()+path, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", wp.URL())
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s failed: %v", path, err)
		}
		var out map[string]any
		_ = json.NewDecoder(r.Body).Decode(&out)
		r.Body.Close()
		return r, out
	}

	r1, out1 := postJSON("/api/ai-pool/custom-endpoints", map[string]any{
		"action": "upsert",
		"endpoint": map[string]any{
			"name":     "测试本地 vLLM",
			"base_url": "http://127.0.0.1:18999/v1",
			"model":    "qwen2.5-7b",
			"tier":     "fast",
			"enabled":  true,
		},
	})
	if r1.StatusCode != http.StatusOK || out1["ok"] != true {
		t.Fatalf("upsert custom endpoint failed: status=%d body=%+v", r1.StatusCode, out1)
	}

	// Verify persisted on disk
	persisted := ReadHelperSettingsAt(app.settingsPath)
	if len(persisted.CustomAIEndpoints) != 1 || persisted.CustomAIEndpoints[0].BaseURL != "http://127.0.0.1:18999/v1" {
		t.Fatalf("expected custom endpoint persisted on disk, got %+v", persisted.CustomAIEndpoints)
	}

	// Verify GET /api/autopilot/status
	apResp, err := http.Get(wp.URL() + "/api/autopilot/status")
	if err != nil || apResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/autopilot/status failed: %v", err)
	}
	apResp.Body.Close()

	// Cross-origin POST must be blocked by requireLocalControlOrigin
	badReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/autopilot/diagnose", strings.NewReader(`{}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("Origin", "https://evil.example.com")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("bad origin request failed: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d", badResp.StatusCode)
	}

	// SSRF / link-local / public host / self-loopback must be rejected
	for _, badURL := range []string{
		"http://169.254.169.254/latest/meta-data",
		"https://api.example.com/v1",
		"http://127.0.0.1:18787/v1",
	} {
		rBad, _ := postJSON("/api/ai-pool/custom-endpoints", map[string]any{
			"action": "upsert",
			"endpoint": map[string]any{
				"name":     "Blocked",
				"base_url": badURL,
				"model":    "m1",
			},
		})
		if rBad.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for blocked URL %q, got %d", badURL, rBad.StatusCode)
		}
	}

	// Explicit enabled=false must be preserved on upsert
	rDis, outDis := postJSON("/api/ai-pool/custom-endpoints", map[string]any{
		"action": "upsert",
		"endpoint": map[string]any{
			"id":       "disabled-local",
			"name":     "Disabled Local",
			"base_url": "http://127.0.0.1:19001/v1",
			"model":    "m1",
			"enabled":  false,
		},
	})
	if rDis.StatusCode != http.StatusOK || outDis["ok"] != true {
		t.Fatalf("expected 200 for disabled upsert, got %d %+v", rDis.StatusCode, outDis)
	}
	persisted2 := ReadHelperSettingsAt(app.settingsPath)
	foundDisabled := false
	for _, ep := range persisted2.CustomAIEndpoints {
		if ep.ID == "disabled-local" && !ep.Enabled {
			foundDisabled = true
		}
	}
	if !foundDisabled {
		t.Fatalf("expected disabled-local endpoint to persist with Enabled=false, got %+v", persisted2.CustomAIEndpoints)
	}
}
