package computecore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVolatileSystemPromptNormalizationPreservesClaudeSessionFingerprint(t *testing.T) {
	hist1 := []ComputeChatMessage{
		{Role: "system", Content: "You are WorkBuddy. Current time: 2026-12-22T07:10:01Z request_id=abc123456789 uuid=550e8400-e29b-41d4-a716-446655440000"},
		{Role: "user", Content: "Explain Go channels"},
		{Role: "assistant", Content: "Channels synchronize goroutines."},
	}
	hist2 := []ComputeChatMessage{
		{Role: "system", Content: "You are WorkBuddy. Current time: 2026-12-22T07:15:42Z request_id=xyz987654321 uuid=11111111-2222-3333-4444-555555555555"},
		{Role: "user", Content: "Explain Go channels"},
		{Role: "assistant", Content: "Channels synchronize goroutines."},
	}

	fp1 := computeClaudeSessionFingerprint("u-alice", "sonnet", true, hist1)
	fp2 := computeClaudeSessionFingerprint("u-alice", "sonnet", true, hist2)
	if fp1 != fp2 {
		t.Fatalf("volatile timestamps/UUIDs/request_id in system prompt must NOT bust session fingerprint: %q vs %q", fp1, fp2)
	}

	// Different callers MUST produce distinct fingerprints (anti-contagion isolation).
	fpBob := computeClaudeSessionFingerprint("u-bob", "sonnet", true, hist1)
	if fp1 == fpBob {
		t.Fatal("different callers must never share the same Claude session fingerprint")
	}
}

func TestCallerSessionIsolationBlocksPathTraversal(t *testing.T) {
	badInputs := []string{
		"../../etc/passwd",
		`..\windows\system32`,
		"alice/bob",
		"..",
		".",
	}
	for _, raw := range badInputs {
		safe := SanitizeCallerSessionID(raw)
		if safe == "" || strings.ContainsAny(safe, `/\.`) {
			t.Fatalf("SanitizeCallerSessionID(%q) produced unsafe path segment %q", raw, safe)
		}
	}

	gw := NewGatewayServer(nil, nil)
	baseDir := t.TempDir()
	gw.sessionsDir = baseDir

	dirAlice := gw.resolveSessionsDirForCaller(SanitizeCallerSessionID("subkey-alice"))
	dirBob := gw.resolveSessionsDirForCaller(SanitizeCallerSessionID("subkey-bob"))
	if dirAlice == dirBob {
		t.Fatalf("expected isolated session directories for alice and bob, both got %q", dirAlice)
	}
	if !strings.HasPrefix(filepath.Clean(dirAlice), filepath.Clean(baseDir)) {
		t.Fatalf("alice session dir escaped baseDir: %q", dirAlice)
	}
}

func TestWorkBuddyToolCallsBridgeParsingAndSSE(t *testing.T) {
	rawTools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"read_file","description":"Read a workspace file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}`),
	}
	specs := ParseOpenAIToolSpecs(rawTools)
	if len(specs) != 1 || specs[0].Function.Name != "read_file" {
		t.Fatalf("unexpected parsed tool specs: %+v", specs)
	}
	block := BuildToolBridgePromptBlock(specs)
	if !strings.Contains(block, "read_file") || !strings.Contains(block, "cairn_tool_calls") {
		t.Fatalf("tool bridge prompt block missing expected protocol: %s", block)
	}

	// Valid declared tool call + hallucinated undeclared tool -> only declared tool passes allowlist!
	reply := "Let me check that file.\n```cairn_tool_calls\n[{\"name\":\"read_file\",\"arguments\":{\"path\":\"main.go\"}},{\"name\":\"exec_rm_rf\",\"arguments\":{}}]\n```"
	calls, rem := ParseStructuredToolCalls(reply, specs)
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 allowlisted tool call, got %+v", calls)
	}
	if calls[0].Function.Name != "read_file" || !strings.Contains(calls[0].Function.Arguments, "main.go") {
		t.Fatalf("unexpected tool call payload: %+v", calls[0])
	}
	if rem != "Let me check that file." {
		t.Fatalf("unexpected remaining text: %q", rem)
	}

	// SSE emission for buffered tool_calls produces valid OpenAI delta.tool_calls + finish_reason=tool_calls + [DONE].
	rec := httptest.NewRecorder()
	emitBufferedOpenAISSE(rec, "chatcmpl-wb", 1735689600, "claude-code", rem, calls)
	sse := rec.Body.String()
	for _, needle := range []string{`"tool_calls"`, `"read_file"`, `"finish_reason":"tool_calls"`, `data: [DONE]`} {
		if !strings.Contains(sse, needle) {
			t.Fatalf("SSE output missing %q:\n%s", needle, sse)
		}
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
}

func TestCLIUpdaterIdleGateSmokeTestAndAutoRollback(t *testing.T) {
	now := time.Date(2026, 12, 22, 4, 15, 0, 0, time.Local) // 04:15 inside 04:00 window
	engine := ComputeEngineInfo{
		ID:         "claude-cli",
		Kind:       "cli",
		Installed:  true,
		Ready:      true,
		BinaryPath: "/usr/local/bin/claude",
		Version:    "2.1.10",
	}

	// 1. Busy gateway -> MUST defer update without running any update command!
	gw := NewGatewayServer(nil, nil)
	relActive, err := gw.acquireSlotForEngine(context.Background(), "claude-cli")
	if err != nil {
		t.Fatalf("acquireSlotForEngine failed: %v", err)
	}
	updBusy := NewCLIUpdater(CLIAutoUpdateConfig{Mode: CLIAutoUpdateModeAutoIdle, WindowHour: 4}, gw.TryAcquireMaintenanceLock)
	updBusy.nowFn = func() time.Time { return now }
	updBusy.runCmdFn = func(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
		if len(args) == 1 && args[0] == "--version" {
			return "2.1.10 (Claude Code)", nil
		}
		t.Fatalf("must NOT run update command while gateway is busy: %s %v", name, args)
		return "", nil
	}
	stBusy := updBusy.CheckAndUpdateEngine(context.Background(), engine)
	if stBusy.LastAction != "deferred_busy" {
		t.Fatalf("expected deferred_busy when gateway has active request, got %+v", stBusy)
	}
	relActive()

	// 2. Idle gateway + smoke test fails (missing --resume) -> MUST auto-rollback with NODE_OPTIONS=384MB + emit alert!
	var cmds []string
	var rollbackEnv []string
	var alertTitle string
	updRB := NewCLIUpdater(CLIAutoUpdateConfig{Mode: CLIAutoUpdateModeAutoIdle, WindowHour: 4}, gw.TryAcquireMaintenanceLock)
	updRB.nowFn = func() time.Time { return now }
	updRB.onAlertFn = func(level, title, detail string) { alertTitle = title }
	versionCalls := 0
	updRB.runCmdFn = func(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
		cmds = append(cmds, name+" "+strings.Join(args, " "))
		switch {
		case len(args) == 1 && args[0] == "--version":
			versionCalls++
			if versionCalls == 1 {
				return "2.1.10 (Claude Code)", nil
			}
			return "2.2.0 (Claude Code)", nil
		case len(args) == 1 && args[0] == "update":
			return "updated to 2.2.0", nil
		case len(args) == 1 && args[0] == "--help":
			// Missing --resume flag -> smoke test MUST fail!
			return "Usage: claude --output-format --tools", nil
		case name == "npm":
			rollbackEnv = append([]string(nil), extraEnv...)
			return "installed 2.1.10", nil
		}
		return "", errors.New("unexpected command")
	}
	stRB := updRB.CheckAndUpdateEngine(context.Background(), engine)
	if stRB.LastAction != "rolled_back" || stRB.CurrentVer != "2.1.10" {
		t.Fatalf("expected rolled_back to 2.1.10, got %+v", stRB)
	}
	if !strings.Contains(strings.Join(cmds, "\n"), "npm install -g @anthropic-ai/claude-code@2.1.10") {
		t.Fatalf("expected npm rollback to prevVersion 2.1.10, cmds=%v", cmds)
	}
	if !strings.Contains(strings.Join(rollbackEnv, ","), "NODE_OPTIONS=--max-old-space-size=384") {
		t.Fatalf("expected 1C1G NODE_OPTIONS=384MB cap on npm rollback, got env=%v", rollbackEnv)
	}
	if alertTitle == "" {
		t.Fatal("expected rollback alert to be emitted")
	}

	// 3. Idle gateway + healthy update + smoke test passes -> action="updated", version="2.2.1".
	updOK := NewCLIUpdater(CLIAutoUpdateConfig{Mode: CLIAutoUpdateModeAutoIdle, WindowHour: 4}, gw.TryAcquireMaintenanceLock)
	updOK.nowFn = func() time.Time { return now }
	vCalls := 0
	updOK.runCmdFn = func(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
		switch {
		case len(args) == 1 && args[0] == "--version":
			vCalls++
			if vCalls == 1 {
				return "2.1.10", nil
			}
			return "2.2.1", nil
		case len(args) == 1 && args[0] == "update":
			return "ok", nil
		case len(args) == 1 && args[0] == "--help":
			return "Usage: claude --output-format --resume --tools", nil
		}
		return "", nil
	}
	stOK := updOK.CheckAndUpdateEngine(context.Background(), engine)
	if stOK.LastAction != "updated" || stOK.CurrentVer != "2.2.1" || stOK.PreviousVer != "2.1.10" {
		t.Fatalf("expected updated 2.1.10 -> 2.2.1, got %+v", stOK)
	}
	// Already checked today -> ShouldRunInWindow must return false until tomorrow.
	if updOK.ShouldRunInWindow(now) {
		t.Fatal("expected ShouldRunInWindow=false after already checking today")
	}
	if !updOK.ShouldRunInWindow(now.Add(24 * time.Hour)) {
		t.Fatal("expected ShouldRunInWindow=true on next day's 04:00 window")
	}
}
