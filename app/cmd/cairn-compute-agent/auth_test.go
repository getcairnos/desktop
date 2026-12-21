package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cairnhelper/internal/computecore"
)

// TestAuthSubprocessHelper is invoked as a mock CLI subprocess by TestCmdAuthReportsAndClearsPendingOAuth.
func TestAuthSubprocessHelper(t *testing.T) {
	mode := os.Getenv("CAIRN_CMD_AUTH_TEST_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "emit_url_and_exit":
		fmt.Println("Please open: https://claude.ai/oauth/authorize?client_id=test&state=super-secret-state-xyz&code_challenge=secret-challenge")
		time.Sleep(50 * time.Millisecond)
		os.Exit(0)
	case "emit_url_and_fail":
		fmt.Println("Please open: https://accounts.google.com/o/oauth2/v2/auth?state=secret-google-state")
		time.Sleep(50 * time.Millisecond)
		os.Exit(2)
	}
}

type oauthPendingRecord struct {
	NodeID       string `json:"node_id"`
	Engine       string `json:"engine"`
	AuthorizeURL string `json:"authorize_url"`
	Clear        bool   `json:"clear"`
}

func TestCmdAuthReportsAndClearsPendingOAuth(t *testing.T) {
	var (
		mu      sync.Mutex
		records []oauthPendingRecord
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/compute-node/oauth-pending" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer host-auth-token-9999999999" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var rec oauthPendingRecord
		if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		records = append(records, rec)
		mu.Unlock()
		computecore.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := AgentConfig{
		NodeID:       "vps-auth-node-1",
		NodeName:     "vps-auth-node-1",
		RouterURL:    ts.URL,
		HostToken:    "host-auth-token-9999999999",
		GatewayToken: "sk-cairn-auth-test-0000000000000000",
		BindIP:       "127.0.0.1",
		GatewayPort:  computecore.DefaultHeadlessGatewayPort,
		ShareScope:   computecore.ComputeShareScopeTeamShared,
	}
	if err := saveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("saveConfig failed: %v", err)
	}

	origBuild := authBuildCommandFn
	t.Cleanup(func() { authBuildCommandFn = origBuild })

	// Case 1: Successful CLI exit -> reports URL (clear: false) and clears on exit (clear: true).
	authBuildCommandFn = func(ctx context.Context, target string) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestAuthSubprocessHelper")
		cmd.Env = append(os.Environ(), "CAIRN_CMD_AUTH_TEST_MODE=emit_url_and_exit")
		return cmd, nil
	}

	var out, errBuf bytes.Buffer
	if err := cmdAuth([]string{"claude", "--config", cfgPath, "--timeout", "10"}, &out, &errBuf); err != nil {
		t.Fatalf("cmdAuth failed: %v (stderr=%s)", err, errBuf.String())
	}
	if !strings.Contains(out.String(), "已同步至路由器管理后台，可直接点击授权") {
		t.Fatalf("expected sync confirmation in stdout, got: %s", out.String())
	}

	mu.Lock()
	gotRecords := append([]oauthPendingRecord(nil), records...)
	records = nil
	mu.Unlock()

	if len(gotRecords) != 2 {
		t.Fatalf("expected 2 oauth-pending calls (report + clear), got %d: %+v", len(gotRecords), gotRecords)
	}
	if gotRecords[0].Clear || gotRecords[0].NodeID != "vps-auth-node-1" || gotRecords[0].Engine != "claude" || !strings.HasPrefix(gotRecords[0].AuthorizeURL, "https://claude.ai/oauth/authorize") {
		t.Fatalf("unexpected report record: %+v", gotRecords[0])
	}
	if !gotRecords[1].Clear || gotRecords[1].NodeID != "vps-auth-node-1" || gotRecords[1].Engine != "claude" {
		t.Fatalf("unexpected clear record: %+v", gotRecords[1])
	}

	// Case 2: CLI exits with error -> defer still clears pending OAuth on router.
	authBuildCommandFn = func(ctx context.Context, target string) (*exec.Cmd, error) {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestAuthSubprocessHelper")
		cmd.Env = append(os.Environ(), "CAIRN_CMD_AUTH_TEST_MODE=emit_url_and_fail")
		return cmd, nil
	}
	out.Reset()
	errBuf.Reset()
	if err := cmdAuth([]string{"gemini", "--config", cfgPath, "--timeout", "10"}, &out, &errBuf); err == nil {
		t.Fatal("expected cmdAuth to return error on non-zero CLI exit")
	}

	mu.Lock()
	failRecords := append([]oauthPendingRecord(nil), records...)
	mu.Unlock()

	if len(failRecords) != 2 {
		t.Fatalf("expected 2 oauth-pending calls on failure exit (report + defer clear), got %d: %+v", len(failRecords), failRecords)
	}
	if !failRecords[1].Clear || failRecords[1].Engine != "gemini" {
		t.Fatalf("expected defer clear for gemini, got: %+v", failRecords[1])
	}
}
