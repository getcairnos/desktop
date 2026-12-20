package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type stubTextSanitizer struct {
	count atomic.Int64
}

func (s *stubTextSanitizer) SanitizeText(text string) (string, int) {
	n := 0
	out := text
	for _, secret := range []string{"sk-live-secret-9999", "AKIAIOSFODNN7EXAMPLE"} {
		if strings.Contains(out, secret) {
			out = strings.ReplaceAll(out, secret, "[REDACTED_SECRET]")
			n++
		}
	}
	if n > 0 {
		s.count.Add(int64(n))
	}
	return out, n
}

func (s *stubTextSanitizer) InterceptedCount() int64 {
	return s.count.Load()
}

func TestStage2LocalAIPoolQuotaGuardAndDailyRollover(t *testing.T) {
	engines := []ComputeEngineInfo{
		{ID: "claude-cli", Label: "Claude", Kind: "cli", Tier: "strong", Ready: true},
		{ID: "codex-cli", Label: "Codex", Kind: "cli", Tier: "strong", Ready: true},
		{ID: "gemini-cli", Label: "Gemini", Kind: "cli", Tier: "fast", Ready: true},
		{ID: "ollama", Label: "Ollama", Kind: "local_http", Tier: "fast", Ready: true, Model: "qwen2.5:7b"},
	}

	curTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	pool.nowFn = func() time.Time { return curTime }
	pool.SetQuotaConfig(LocalAIQuotaConfig{
		HostFirstEnabled:      true,
		DailyShareSoftLimit:   2,
		FastTierProtectStrong: true,
	})

	// 1. Fast tier + ExternalShare must protect claude-cli/codex-cli by placing ollama & gemini-cli first
	ordered := pool.OrderPoolCandidatesForRequest(engines, LocalAITierFast, "", true)
	if len(ordered) != 4 {
		t.Fatalf("expected 4 candidates, got %d", len(ordered))
	}
	if ordered[0].ID != "ollama" || ordered[1].ID != "gemini-cli" {
		t.Fatalf("expected ollama -> gemini-cli ahead of claude-cli/codex-cli, got %v, %v", ordered[0].ID, ordered[1].ID)
	}
	if ordered[2].ID != "claude-cli" || ordered[3].ID != "codex-cli" {
		t.Fatalf("expected claude-cli/codex-cli last, got %v, %v", ordered[2].ID, ordered[3].ID)
	}

	var usedEngines []string
	pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		usedEngines = append(usedEngines, engine.ID)
		return "ok-" + engine.ID, engine.ID, ClaudeTokenUsage{}, nil
	}
	pool.routerFallbackFn = func(ctx context.Context, req LocalAIPoolRequest) (string, error) {
		return "router-light-fallback", nil
	}

	// 2. First 2 external share calls succeed (using ollama first)
	for i := 0; i < 2; i++ {
		res := pool.Infer(context.Background(), LocalAIPoolRequest{
			Tier:          LocalAITierFast,
			Prompt:        "quick summary",
			ExternalShare: true,
		})
		if !res.OK || res.QuotaYielded || res.EngineUsed != "ollama" {
			t.Fatalf("call %d expected ok via ollama, got %+v", i+1, res)
		}
	}

	snap := pool.QuotaSnapshot()
	if snap.TodayExternalShares != 2 || !snap.SoftLimitReached {
		t.Fatalf("expected TodayExternalShares=2 and SoftLimitReached=true, got %+v", snap)
	}

	// 3. 3rd external share call without router fallback must yield cleanly
	res3 := pool.Infer(context.Background(), LocalAIPoolRequest{
		Tier:                LocalAITierFast,
		Prompt:              "over soft limit",
		ExternalShare:       true,
		AllowRouterFallback: false,
	})
	if res3.OK || !res3.QuotaYielded || res3.Source != "quota_yielded" {
		t.Fatalf("expected quota_yielded without fallback, got %+v", res3)
	}

	// 4. 4th external share call WITH router fallback must yield to router lightweight API
	res4 := pool.Infer(context.Background(), LocalAIPoolRequest{
		Tier:                LocalAITierFast,
		Prompt:              "over soft limit with fallback",
		ExternalShare:       true,
		AllowRouterFallback: true,
	})
	if !res4.OK || !res4.QuotaYielded || res4.Source != "router_fallback" || res4.Content != "router-light-fallback" {
		t.Fatalf("expected router_fallback with QuotaYielded=true, got %+v", res4)
	}

	// 5. Local owner request (ExternalShare=false) must NOT be blocked by external share soft limit
	resLocal := pool.Infer(context.Background(), LocalAIPoolRequest{
		Tier:          LocalAITierStrong,
		Prompt:        "owner local request",
		ExternalShare: false,
	})
	if !resLocal.OK || resLocal.QuotaYielded || resLocal.EngineUsed != "claude-cli" {
		t.Fatalf("owner local request should succeed via claude-cli, got %+v", resLocal)
	}

	// 6. Calendar day rollover automatically resets counter
	curTime = curTime.Add(24 * time.Hour)
	snapNext := pool.QuotaSnapshot()
	if snapNext.TodayExternalShares != 0 || snapNext.SoftLimitReached || snapNext.Date != "2026-12-21" {
		t.Fatalf("expected daily rollover reset, got %+v", snapNext)
	}
	if allowed, _ := pool.CheckExternalShareAllowed(); !allowed {
		t.Fatalf("expected external share allowed after daily rollover")
	}
}

func TestStage2ComputeServerQuotaYieldedHTTP429(t *testing.T) {
	// Mock local Ollama OpenAI-compatible backend
	ollamaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      "chatcmpl-local",
			"object":  "chat.completion",
			"model":   "qwen2.5:7b",
			"choices": []map[string]any{{"index": 0, "message": map[string]any{"role": "assistant", "content": "local-ok"}, "finish_reason": "stop"}},
		})
	}))
	defer ollamaSrv.Close()

	engines := []ComputeEngineInfo{
		{ID: "ollama", Label: "Ollama", Kind: "local_http", Tier: "fast", Ready: true, Model: "qwen2.5:7b", CommandPath: ollamaSrv.URL},
	}

	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	pool.SetQuotaConfig(LocalAIQuotaConfig{
		HostFirstEnabled:      true,
		DailyShareSoftLimit:   1,
		FastTierProtectStrong: true,
	})

	gw := NewComputeGatewayServer(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	gw.statsPath = filepath.Join(t.TempDir(), "gw_stats.json")
	gw.SetQuotaPool(pool)
	gw.mu.Lock()
	gw.cfg.Token = "test-gw-token"
	gw.mu.Unlock()

	handler := gw.buildHandler()
	makeReq := func() *httptest.ResponseRecorder {
		body := `{"model":"ollama","messages":[{"role":"user","content":"hello"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer test-gw-token")
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 1st request passes and consumes the 1 daily share slot
	rr1 := makeReq()
	if rr1.Code != http.StatusOK {
		t.Fatalf("expected 1st request HTTP 200, got %d body=%s", rr1.Code, rr1.Body.String())
	}

	// 2nd request hits soft limit -> HTTP 429 + X-Cairn-Quota-Yielded: 1 + JSON hints
	rr2 := makeReq()
	if rr2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 2nd request HTTP 429, got %d body=%s", rr2.Code, rr2.Body.String())
	}
	if rr2.Header().Get("X-Cairn-Quota-Yielded") != "1" {
		t.Fatalf("expected X-Cairn-Quota-Yielded: 1 header, got %q", rr2.Header().Get("X-Cairn-Quota-Yielded"))
	}
	var payload map[string]any
	if err := json.Unmarshal(rr2.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid 429 JSON: %v", err)
	}
	if payload["quota_yielded"] != true || payload["fallback_hint"] != "router_lightweight_api" {
		t.Fatalf("unexpected 429 payload: %+v", payload)
	}
}

func TestStage2LocalAIPoolDLPSanitizerHook(t *testing.T) {
	engines := []ComputeEngineInfo{
		{ID: "gemini-cli", Label: "Gemini", Kind: "cli", Tier: "fast", Ready: true},
	}
	pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo { return engines }, nil)
	dlp := &stubTextSanitizer{}
	pool.SetDLPShield(dlp)

	var seenPrompt string
	pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
		seenPrompt = prompt
		return "sanitized-ok", engine.ID, ClaudeTokenUsage{}, nil
	}

	res := pool.Infer(context.Background(), LocalAIPoolRequest{
		Tier:         LocalAITierFast,
		SystemPrompt: "key is AKIAIOSFODNN7EXAMPLE",
		Prompt:       "please debug token sk-live-secret-9999",
	})
	if !res.OK {
		t.Fatalf("expected OK result, got %+v", res)
	}
	if strings.Contains(seenPrompt, "sk-live-secret-9999") || strings.Contains(seenPrompt, "AKIAIOSFODNN7EXAMPLE") {
		t.Fatalf("raw secret leaked to engine prompt: %q", seenPrompt)
	}
	if res.DLPIntercepted != 2 {
		t.Fatalf("expected DLPIntercepted=2, got %d", res.DLPIntercepted)
	}
	if snap := pool.QuotaSnapshot(); snap.DLPInterceptedCount != 2 {
		t.Fatalf("expected QuotaSnapshot DLPInterceptedCount=2, got %d", snap.DLPInterceptedCount)
	}
}

func TestStage2EnvAutopilotOfflineRescueLadder(t *testing.T) {
	// 1. Offline + NO pure local model -> L0 deterministic quick-fix & fallback
	t.Run("L0_offline_deterministic", func(t *testing.T) {
		pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo {
			return []ComputeEngineInfo{{ID: "claude-cli", Kind: "cli", Tier: "strong", Ready: true}}
		}, nil)
		cloudCalled := false
		pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
			cloudCalled = true
			return "should-not-run", engine.ID, ClaudeTokenUsage{}, nil
		}

		ap := NewEnvAutopilotManager(nil, pool)
		ap.isOfflineFn = func() bool { return true }
		conflictFixed := false
		ap.collectConflicts = func(routerIP string, connected, ownRoaming bool) LocalOSConflictSnapshot {
			if conflictFixed {
				return LocalOSConflictSnapshot{}
			}
			return LocalOSConflictSnapshot{SystemProxy: SystemProxyCheck{HasConflict: true}}
		}
		ap.scanDevProxies = func() DevProxyReport { return DevProxyReport{} }
		ap.flushDNS = func(ctx context.Context) FlushDNSResult {
			conflictFixed = true
			return FlushDNSResult{OK: true, Output: "ok"}
		}

		res := ap.DiagnoseAndFix(context.Background(), "offline_test")
		if cloudCalled {
			t.Fatalf("offline L0 path must not call cloud CLI")
		}
		if res.LadderLevel != LadderL0OfflineDeterministic || !res.OfflineRescued {
			t.Fatalf("expected L0_offline_deterministic & OfflineRescued=true, got %+v", res)
		}
		if len(res.LadderTrail) < 3 || res.LadderTrail[0] != "L0:deterministic_scan" {
			t.Fatalf("unexpected ladder trail: %v", res.LadderTrail)
		}
	})

	// 2. Offline + local Ollama ready -> L1 offline local model rescue
	t.Run("L1_offline_local_model", func(t *testing.T) {
		pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo {
			return []ComputeEngineInfo{
				{ID: "claude-cli", Kind: "cli", Tier: "strong", Ready: true},
				{ID: "ollama", Kind: "local_http", Tier: "fast", Ready: true, Model: "qwen2.5:7b"},
			}
		}, nil)
		pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
			if engine.ID != "ollama" {
				t.Fatalf("offline L1 must only invoke pure local model, got %s", engine.ID)
			}
			return `{"diagnosis":"离线本地模型诊断：检测到 hosts 冲突，建议立即清理并刷新 DNS。","root_cause":"hosts 冲突","actions":["clean_hosts","flush_dns"]}`, "qwen2.5:7b", ClaudeTokenUsage{}, nil
		}

		ap := NewEnvAutopilotManager(nil, pool)
		ap.isOfflineFn = func() bool { return true }
		ap.collectConflicts = func(routerIP string, connected, ownRoaming bool) LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{}
		}
		ap.scanDevProxies = func() DevProxyReport { return DevProxyReport{} }

		res := ap.Diagnose(context.Background(), "offline_ollama")
		if !res.OK || res.LadderLevel != LadderL1OfflineLocalModel || !res.OfflineRescued || res.EngineUsed != "ollama" {
			t.Fatalf("expected L1_offline_local_model via ollama, got %+v", res)
		}
	})

	// 3. Online + cloud AI ready -> L2 cloud AI pool
	t.Run("L2_cloud_ai_pool", func(t *testing.T) {
		pool := NewLocalAIPool(func(ctx context.Context) []ComputeEngineInfo {
			return []ComputeEngineInfo{{ID: "gemini-cli", Kind: "cli", Tier: "fast", Ready: true}}
		}, nil)
		pool.executeEngineFn = func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error) {
			return `{"diagnosis":"网络与代理配置均正常。","root_cause":"无异常","actions":[]}`, "gemini-cli", ClaudeTokenUsage{}, nil
		}

		ap := NewEnvAutopilotManager(nil, pool)
		ap.isOfflineFn = func() bool { return false }
		ap.collectConflicts = func(routerIP string, connected, ownRoaming bool) LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{}
		}
		ap.scanDevProxies = func() DevProxyReport { return DevProxyReport{} }

		res := ap.Diagnose(context.Background(), "online_test")
		if !res.OK || res.LadderLevel != LadderL2CloudAIPool || res.OfflineRescued || res.EngineUsed != "gemini-cli" {
			t.Fatalf("expected L2_cloud_ai_pool via gemini-cli, got %+v", res)
		}
	})
}

func TestStage2RoamingSentinelFixedExitGuard(t *testing.T) {
	now := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	triggerCount := 0
	sentinel := NewRoamingSentinel(func() error {
		triggerCount++
		return nil
	})
	sentinel.nowFn = func() time.Time { return now }

	// 1. Inside company/home Cairn router LAN -> protected_lan, no alert
	stLAN := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:    true,
		RouterConnected: true,
		LANVerified:     true,
	})
	if stLAN.State != RoamingSentinelStateProtectedLAN || stLAN.AlertActive || !stLAN.ExitConsistent || stLAN.LeftHomeRouter {
		t.Fatalf("unexpected LAN sentinel status: %+v", stLAN)
	}

	// 2. Left router LAN without Roaming AI Guard (auto-guard OFF) -> high severity alert
	stAway := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:        true,
		RouterConnected:     false,
		LANVerified:         false,
		RoamingTunnelActive: false,
		NetworkLabel:        "咖啡馆 Wi-Fi",
	})
	if stAway.State != RoamingSentinelStateUnprotectedAway || !stAway.AlertActive || stAway.Severity != "high" ||
		!stAway.LeftHomeRouter || stAway.ExitConsistent || stAway.RecommendedAction != "enable_roaming_guard" {
		t.Fatalf("unexpected away unprotected status: %+v", stAway)
	}
	if sentinel.ActiveAlert() == nil || !sentinel.ActiveAlert().Active {
		t.Fatalf("expected active risk alert")
	}

	// Strict fixed-exit-IP compliance check: NEVER suggest switching/rotating landing exit IP
	forbidden := []string{"换节点", "切换落地", "轮换出口", "换一个美国", "切换出口 IP", "更换节点"}
	for _, bad := range forbidden {
		if strings.Contains(stAway.Message, bad) || strings.Contains(stAway.Title, bad) {
			t.Fatalf("sentinel copy violated fixed-exit-IP rule with %q: %+v", bad, stAway)
		}
	}

	// 3. Auto-guard enabled -> auto-starts Roaming AI Guard once, debounces within cooldown
	sentinel.SetAutoGuardEnabled(true)
	stAuto1 := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:        true,
		RouterConnected:     false,
		LANVerified:         false,
		RoamingTunnelActive: false,
	})
	if !stAuto1.AutoTriggered || triggerCount != 1 {
		t.Fatalf("expected auto-trigger count=1, got %+v count=%d", stAuto1, triggerCount)
	}
	// Immediate second evaluation within 60s cooldown must NOT re-trigger
	now = now.Add(15 * time.Second)
	stAuto2 := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:        true,
		RouterConnected:     false,
		LANVerified:         false,
		RoamingTunnelActive: false,
	})
	if stAuto2.AutoTriggered || triggerCount != 1 {
		t.Fatalf("expected cooldown debounce to suppress repeat trigger, got %+v count=%d", stAuto2, triggerCount)
	}

	// 4. Once Roaming AI Guard tunnel is active -> protected_roaming, exit consistent
	stRoam := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:        true,
		RouterConnected:     false,
		LANVerified:         false,
		RoamingTunnelActive: true,
	})
	if stRoam.State != RoamingSentinelStateProtectedRoaming || stRoam.AlertActive || !stRoam.ExitConsistent {
		t.Fatalf("unexpected protected_roaming status: %+v", stRoam)
	}
	if sentinel.ActiveAlert() != nil {
		t.Fatalf("expected active alert cleared when roaming guard active")
	}
}
