package computecore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDefaultQueueWaitTimeoutRelaxedTo90s(t *testing.T) {
	if DefaultGatewayQueueWaitTimeout != 90*time.Second {
		t.Fatalf("expected DefaultGatewayQueueWaitTimeout=90s, got %v", DefaultGatewayQueueWaitTimeout)
	}
	if DefaultGatewayUsageLimitCooldown != 30*time.Minute {
		t.Fatalf("expected DefaultGatewayUsageLimitCooldown=30m, got %v", DefaultGatewayUsageLimitCooldown)
	}
	if DefaultClaudeCLIMaxConcurrent != 1 {
		t.Fatalf("expected DefaultClaudeCLIMaxConcurrent=1, got %d", DefaultClaudeCLIMaxConcurrent)
	}
}

func TestClaudeSingleConcurrencyAllowsOllamaParallel(t *testing.T) {
	gw := NewGatewayServer(nil, nil)
	if err := gw.ApplyConfig(GatewayConfig{
		Enabled:          false,
		MaxConcurrent:    2,
		QueueWaitTimeout: 5 * time.Second,
	}); err != nil {
		t.Fatalf("ApplyConfig failed: %v", err)
	}

	// 1. Acquire first claude-cli slot -> succeeds immediately.
	relClaude1, err := gw.acquireSlotForEngine(context.Background(), "claude-cli")
	if err != nil {
		t.Fatalf("claude-cli slot 1 failed: %v", err)
	}

	// 2. Start second claude-cli request -> MUST queue because claude-cli max_concurrent=1.
	var claude2Acquired atomic.Bool
	claude2Done := make(chan func(), 1)
	go func() {
		rel, aErr := gw.acquireSlotForEngine(context.Background(), "claude-cli")
		if aErr != nil {
			t.Errorf("claude-cli slot 2 failed: %v", aErr)
			return
		}
		claude2Acquired.Store(true)
		claude2Done <- rel
	}()

	// Wait briefly to ensure goroutine 2 is queued and NOT admitted concurrently.
	time.Sleep(40 * time.Millisecond)
	if claude2Acquired.Load() {
		t.Fatal("claude-cli slot 2 must NOT run concurrently with slot 1")
	}

	// 3. Meanwhile, an Ollama request MUST succeed immediately using global slot 2/2!
	relOllama, err := gw.acquireSlotForEngine(context.Background(), "ollama")
	if err != nil {
		t.Fatalf("ollama slot should succeed in parallel while claude-cli #2 is queued: %v", err)
	}
	relOllama()

	// 4. Release claude-cli slot 1 -> claude-cli slot 2 should acquire promptly.
	relClaude1()
	select {
	case rel2 := <-claude2Done:
		rel2()
	case <-time.After(2 * time.Second):
		t.Fatal("claude-cli slot 2 did not acquire after slot 1 released")
	}
}

func TestClaudeHumanRhythmPacingInjectableClock(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var sleeps []time.Duration

	gw := NewGatewayServer(nil, nil)
	gw.nowFn = func() time.Time { return now }
	gw.randFloatFn = func() float64 { return 0.5 } // 1500ms + 0.5*1500ms = 2250ms
	gw.sleepFn = func(ctx context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		now = now.Add(d)
		return nil
	}

	// First call: no previous finish -> no sleep.
	if err := gw.waitEnginePacing(context.Background(), "claude-cli"); err != nil {
		t.Fatalf("first pacing failed: %v", err)
	}
	if len(sleeps) != 0 {
		t.Fatalf("expected 0 sleeps on first call, got %v", sleeps)
	}

	// Mark finished at T0; next call arrives at T0 + 500ms -> must sleep 1750ms.
	gw.recordEngineFinished("claude-cli")
	now = now.Add(500 * time.Millisecond)
	if err := gw.waitEnginePacing(context.Background(), "claude-cli"); err != nil {
		t.Fatalf("second pacing failed: %v", err)
	}
	if len(sleeps) != 1 || sleeps[0] != 1750*time.Millisecond {
		t.Fatalf("expected 1 sleep of 1750ms, got %v", sleeps)
	}

	// Third call arrives after 3s -> already past 2250ms -> no sleep.
	gw.recordEngineFinished("claude-cli")
	now = now.Add(3 * time.Second)
	if err := gw.waitEnginePacing(context.Background(), "claude-cli"); err != nil {
		t.Fatalf("third pacing failed: %v", err)
	}
	if len(sleeps) != 1 {
		t.Fatalf("expected no additional sleep after 3s elapsed, got %v", sleeps)
	}

	// Non-claude engine (ollama) never sleeps.
	gw.recordEngineFinished("ollama")
	if err := gw.waitEnginePacing(context.Background(), "ollama"); err != nil {
		t.Fatalf("ollama pacing failed: %v", err)
	}
	if len(sleeps) != 1 {
		t.Fatalf("expected ollama to skip pacing, got %v", sleeps)
	}
}

func TestClassifyCLIErrorAccountRestrictedVsUsageLimit(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	restrictedSamples := []string{
		"Error: Please visit https://claude.ai/restricted for details",
		"Your account has been restricted due to unusual activity",
		"account disabled by administrator",
		"oauth error: invalid_grant (token revoked)",
		"401 Unauthorized: please run /login",
	}
	for _, s := range restrictedSamples {
		cls := ClassifyCLIError(s, now, DefaultGatewayUsageLimitCooldown)
		if cls.Kind != CLIErrorAccountRestricted || cls.HTTPStatus != http.StatusForbidden || cls.Code != ErrCodeAccountRestricted {
			t.Errorf("sample %q -> got %+v, want account_restricted/403", s, cls)
		}
	}

	// Usage limit with relative duration
	clsRel := ClassifyCLIError("You've reached your 5-hour usage limit. Try again in 2 hours 15 minutes.", now, DefaultGatewayUsageLimitCooldown)
	if clsRel.Kind != CLIErrorUsageLimit || clsRel.HTTPStatus != http.StatusTooManyRequests || clsRel.Code != ErrCodeCLIUsageLimit {
		t.Fatalf("relative usage limit mismatch: %+v", clsRel)
	}
	if clsRel.RetryAfter != 135*time.Minute {
		t.Fatalf("expected RetryAfter=135m, got %v", clsRel.RetryAfter)
	}

	// Usage limit with RFC3339 timestamp
	clsISO := ClassifyCLIError("5-hour limit reached. Resets at 2026-12-22T12:00:00Z", now, DefaultGatewayUsageLimitCooldown)
	if clsISO.Kind != CLIErrorUsageLimit || clsISO.RetryAfter != 2*time.Hour {
		t.Fatalf("ISO usage limit mismatch: %+v", clsISO)
	}

	// Usage limit with clock time
	clsClock := ClassifyCLIError("Usage limit reached. Resets at 11:30 AM", now, DefaultGatewayUsageLimitCooldown)
	if clsClock.Kind != CLIErrorUsageLimit || clsClock.RetryAfter != 90*time.Minute {
		t.Fatalf("clock usage limit mismatch: %+v", clsClock)
	}

	// Usage limit without parseable reset time -> default 30m (NOT 60s)
	clsDefault := ClassifyCLIError("Claude 5-hour usage limit reached", now, DefaultGatewayUsageLimitCooldown)
	if clsDefault.Kind != CLIErrorUsageLimit || clsDefault.RetryAfter != 30*time.Minute {
		t.Fatalf("default usage limit cooldown mismatch: %+v", clsDefault)
	}

	// Non-rate-limit ordinary errors must NOT be misclassified as cli_usage_limit.
	benignSamples := []string{
		"connection reset by peer, please try again",
		"syntax error at line 429 in main.go",
		"failed to dial port 14290",
		"network glitch, try again 5 times",
	}
	for _, s := range benignSamples {
		if cls := ClassifyCLIError(s, now, DefaultGatewayUsageLimitCooldown); cls.Kind != CLIErrorNone {
			t.Errorf("benign error %q must NOT trigger circuit/cooldown, got %+v", s, cls)
		}
	}
}

func TestGatewayHardCircuitCooldownAndWarmupQuota(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var audits []ComputeAuditRecord

	gw := NewGatewayServer(func(ctx context.Context) []ComputeEngineInfo {
		return []ComputeEngineInfo{
			{ID: "claude-cli", Kind: "cli", Ready: true, BinaryPath: "/bin/false"},
		}
	}, func(rec ComputeAuditRecord) {
		mu.Lock()
		audits = append(audits, rec)
		mu.Unlock()
	})
	gw.nowFn = func() time.Time { return now }

	token := "sk-cairn-guard-test-token-1234567890"
	if err := gw.ApplyConfig(GatewayConfig{
		Enabled:            false,
		Token:              token,
		ForceInferenceOnly: true,
		StrictPrivateBind:  true,
		WarmupQuota:        Warmup7DayPresetConfig(),
	}); err != nil {
		t.Fatalf("ApplyConfig failed: %v", err)
	}

	postChat := func() *httptest.ResponseRecorder {
		body := `{"model":"claude-code","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		gw.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Trigger 5-hour usage limit via handleCLIFailure -> HTTP 429 + Retry-After + cli_usage_limit.
	w1 := httptest.NewRecorder()
	gw.handleCLIFailure(w1, "claude-cli", errors.New("exit status 1: 5-hour usage limit reached, try again in 45 minutes"), context.Background())
	if w1.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", w1.Code)
	}
	if ra, _ := strconv.Atoi(w1.Header().Get("Retry-After")); ra != 2700 {
		t.Fatalf("expected Retry-After=2700, got %q", w1.Header().Get("Retry-After"))
	}
	if !strings.Contains(w1.Body.String(), ErrCodeCLIUsageLimit) {
		t.Fatalf("expected %s in body, got %s", ErrCodeCLIUsageLimit, w1.Body.String())
	}

	// Subsequent request while cooling fails fast with 429 + cli_usage_limit + Retry-After.
	recCool := postChat()
	if recCool.Code != http.StatusTooManyRequests || !strings.Contains(recCool.Body.String(), ErrCodeCLIUsageLimit) {
		t.Fatalf("expected fast-fail 429 cli_usage_limit, got %d: %s", recCool.Code, recCool.Body.String())
	}
	if recCool.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header during cooldown")
	}

	// Advance 46 minutes -> cooldown expires.
	now = now.Add(46 * time.Minute)

	// 2. Trigger account_restricted hard circuit -> HTTP 403 + account_restricted.
	w2 := httptest.NewRecorder()
	gw.handleCLIFailure(w2, "claude-cli", errors.New("exit status 1: visit claude.ai/restricted"), context.Background())
	if w2.Code != http.StatusForbidden || !strings.Contains(w2.Body.String(), ErrCodeAccountRestricted) {
		t.Fatalf("expected 403 account_restricted, got %d: %s", w2.Code, w2.Body.String())
	}

	// Even 48 hours later, hard circuit MUST remain locked until explicit ClearEngineHardCircuit!
	now = now.Add(48 * time.Hour)
	recHard := postChat()
	if recHard.Code != http.StatusForbidden || !strings.Contains(recHard.Body.String(), ErrCodeAccountRestricted) {
		t.Fatalf("hard circuit must remain locked after 48h, got %d: %s", recHard.Code, recHard.Body.String())
	}

	// /health must expose account_restricted state.
	healthReq := httptest.NewRequest(http.MethodGet, "/health", nil)
	healthRec := httptest.NewRecorder()
	gw.Handler().ServeHTTP(healthRec, healthReq)
	var healthBody map[string]any
	if err := json.Unmarshal(healthRec.Body.Bytes(), &healthBody); err != nil {
		t.Fatalf("decode /health failed: %v", err)
	}
	if !strings.Contains(healthRec.Body.String(), ErrCodeAccountRestricted) {
		t.Fatalf("expected /health to expose account_restricted, got: %s", healthRec.Body.String())
	}

	// Clear hard circuit -> now test Warm-up 7-day soft quota (10/hour, 40/day).
	gw.ClearEngineHardCircuit("claude-cli")
	tracker := gw.warmupTracker
	cfg := Warmup7DayPresetConfig()

	// Admit 10 requests in hour 1 -> 11th must be rejected with warmup_quota_reached.
	for i := 0; i < 10; i++ {
		ok, _, _ := tracker.CheckAndAdmit("claude-cli", cfg, now)
		if !ok {
			t.Fatalf("request %d should be admitted under hourly cap 10", i+1)
		}
	}
	recWarmup := postChat()
	if recWarmup.Code != http.StatusTooManyRequests || !strings.Contains(recWarmup.Body.String(), ErrCodeWarmupQuotaReached) {
		t.Fatalf("expected 429 warmup_quota_reached on 11th hourly req, got %d: %s", recWarmup.Code, recWarmup.Body.String())
	}
	if recWarmup.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on warmup_quota_reached")
	}

	// Advance 4 more hours (10 reqs each = 30 more -> total 40/day).
	for h := 0; h < 3; h++ {
		now = now.Add(61 * time.Minute)
		for i := 0; i < 10; i++ {
			if ok, _, _ := tracker.CheckAndAdmit("claude-cli", cfg, now); !ok {
				t.Fatalf("daily req %d should be admitted", (h+1)*10+i+1)
			}
		}
	}
	// Advance 61m (new hour, same day) -> 41st daily request must be rejected!
	now = now.Add(61 * time.Minute)
	if ok, retryAfter, _ := tracker.CheckAndAdmit("claude-cli", cfg, now); ok || retryAfter <= 0 {
		t.Fatalf("expected 41st daily request to hit daily cap 40, got ok=%v retryAfter=%v", ok, retryAfter)
	}

	// Next calendar day -> counter resets!
	now = now.Add(24 * time.Hour)
	if ok, _, _ := tracker.CheckAndAdmit("claude-cli", cfg, now); !ok {
		t.Fatal("expected warmup daily counter to reset on next day")
	}

	mu.Lock()
	auditCount := len(audits)
	mu.Unlock()
	if auditCount == 0 {
		t.Fatal("expected audit records to be emitted for circuit/cooldown/warmup rejections")
	}
}
