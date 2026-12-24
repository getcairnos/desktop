package main

import (
	"bytes"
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

	"cairnhelper/internal/computecore"
)

func TestInitRejectsWildcardAndPublicBind(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	var out, errBuf bytes.Buffer

	if err := runCLI([]string{
		"init",
		"--router", "http://10.126.126.1",
		"--token", "host-secret-token-1234567890",
		"--bind", "0.0.0.0",
		"--config", cfgPath,
	}, &out, &errBuf); err == nil {
		t.Fatal("expected init with --bind 0.0.0.0 to fail")
	}

	if err := runCLI([]string{
		"init",
		"--router", "http://10.126.126.1",
		"--token", "host-secret-token-1234567890",
		"--bind", "8.8.8.8",
		"--config", cfgPath,
	}, &out, &errBuf); err == nil {
		t.Fatal("expected init with public --bind 8.8.8.8 to fail")
	}
}

func TestInitDoctorRedactsSecretsAndAtomicWrite(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session" {
			computecore.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer ts.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	secretHostTok := "cairn-host-super-secret-9988776655"
	var out, errBuf bytes.Buffer

	if err := runCLI([]string{
		"init",
		"--router", ts.URL,
		"--token", secretHostTok,
		"--node-name", "us-vps-test",
		"--bind", "127.0.0.1",
		"--config", cfgPath,
	}, &out, &errBuf); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	if strings.Contains(out.String(), secretHostTok) {
		t.Fatalf("init output leaked plaintext host_token: %s", out.String())
	}

	cfg, err := loadConfig(cfgPath)
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if cfg.HostToken != secretHostTok || cfg.GatewayToken == "" {
		t.Fatalf("unexpected loaded config: %+v", cfg)
	}

	var docOut bytes.Buffer
	if err := runCLI([]string{"doctor", "--config", cfgPath}, &docOut, &errBuf); err != nil {
		t.Fatalf("doctor failed: %v", err)
	}
	if strings.Contains(docOut.String(), secretHostTok) || strings.Contains(docOut.String(), cfg.GatewayToken) {
		t.Fatalf("doctor output leaked plaintext secrets: %s", docOut.String())
	}
	if !strings.Contains(docOut.String(), "[OK]") {
		t.Fatalf("expected doctor output to show [OK], got: %s", docOut.String())
	}
}

func TestAgentRunnerGracefulShutdownSendsZeroSecondOffline(t *testing.T) {
	var hbCount atomic.Int32
	var offlineCount atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/compute-node/heartbeat":
			hbCount.Add(1)
			computecore.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		case "/api/ai-butler/compute-node/offline":
			var p computecore.ComputeNodeOfflinePayload
			if err := json.NewDecoder(r.Body).Decode(&p); err == nil && p.NodeID == "vps-graceful" && p.Offline && p.Draining {
				offlineCount.Add(1)
			}
			computecore.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "found": true})
		default:
			computecore.WriteJSON(w, http.StatusOK, map[string]any{"has_job": false})
		}
	}))
	defer ts.Close()

	cfg := AgentConfig{
		NodeID:               "vps-graceful",
		NodeName:             "vps-graceful",
		RouterURL:            ts.URL,
		HostToken:            "host-tok-test",
		GatewayToken:         "sk-cairn-test-gateway-token-00000000000000",
		BindIP:               "127.0.0.1",
		GatewayPort:          0,
		ShareScope:           computecore.ComputeShareScopeTeamShared,
		HeartbeatIntervalSec: 10,
	}

	var out, errBuf bytes.Buffer
	runner := newAgentRunner(cfg, &out, &errBuf)
	runner.ScannerOpts = computecore.ComputeScannerOptions{
		Env:        computecore.PathsEnv{UserProfile: t.TempDir()},
		LookPathFn: func(string) (string, error) { return "", os.ErrNotExist },
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, make(chan os.Signal, 1))
	}()

	deadline := time.Now().Add(3 * time.Second)
	for hbCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(30 * time.Millisecond)
	}
	if hbCount.Load() == 0 {
		cancel()
		t.Fatal("expected initial heartbeat before shutdown")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runner returned error on graceful shutdown: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("runner did not shut down within 4s")
	}
	if offlineCount.Load() != 1 {
		t.Fatalf("expected exactly 1 synchronous /offline drain call, got %d", offlineCount.Load())
	}
}

func TestRenderSystemdUnitHardening(t *testing.T) {
	unit := RenderSystemdUnit("/usr/local/bin/cairn-compute-agent", "/etc/cairn-compute-agent/config.json", true)
	for _, needle := range []string{
		"User=root",
		"Environment=HOME=/root",
		"Restart=always",
		"RestartSec=3",
		"LimitNOFILE=65536",
		"MemoryMax=1536M",
		"ExecReload=/bin/kill -HUP $MAINPID",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(unit, needle) {
			t.Fatalf("systemd unit missing %q:\n%s", needle, unit)
		}
	}

	userUnit := RenderSystemdUnit("/usr/local/bin/cairn-compute-agent\nUser=evil", "/home/u/config.json", false)
	if strings.Contains(userUnit, "\nUser=") {
		t.Fatalf("user-level systemd unit must not emit User= directive:\n%s", userUnit)
	}
	if !strings.Contains(userUnit, `ExecStart="/usr/local/bin/cairn-compute-agentUser=evil"`) {
		t.Fatalf("expected newline injection to be stripped from ExecStart:\n%s", userUnit)
	}
	if !strings.Contains(userUnit, "WantedBy=default.target") {
		t.Fatalf("user-level systemd unit missing WantedBy=default.target:\n%s", userUnit)
	}
}

func TestAuthSubcommandRejectsInvalidTargetBindAndTimeout(t *testing.T) {
	var out, errBuf bytes.Buffer

	if err := runCLI([]string{"auth", "bash", "--bind", "127.0.0.1"}, &out, &errBuf); err == nil {
		t.Fatal("expected auth with non-whitelisted target to fail")
	}
	if err := runCLI([]string{"auth", "claude;whoami", "--bind", "127.0.0.1"}, &out, &errBuf); err == nil {
		t.Fatal("expected auth with shell injection target to fail")
	}
	if err := runCLI([]string{"auth", "claude", "--bind", "0.0.0.0"}, &out, &errBuf); err == nil {
		t.Fatal("expected auth with --bind 0.0.0.0 to fail")
	}
	if err := runCLI([]string{"auth", "gemini", "--bind", "8.8.8.8"}, &out, &errBuf); err == nil {
		t.Fatal("expected auth with public --bind 8.8.8.8 to fail")
	}
	if err := runCLI([]string{"auth", "codex", "--bind", "127.0.0.1", "--timeout", "9999"}, &out, &errBuf); err == nil {
		t.Fatal("expected auth with excessive --timeout to fail")
	}
}

func TestPrintBareMetalCLIGuidancePureWhite(t *testing.T) {
	engines := []computecore.ComputeEngineInfo{
		{ID: "claude-cli", Installed: false, AuthReady: false, Ready: false},
		{ID: "gemini-cli", Installed: true, AuthReady: false, Ready: false},
		{ID: "codex-cli", Installed: false, AuthReady: false, Ready: false},
	}

	var buf bytes.Buffer
	printBareMetalCLIGuidanceWithLookPath(&buf, engines, func(name string) (string, error) {
		if name == "node" {
			return "/usr/bin/node", nil
		}
		return "", os.ErrNotExist
	})
	out := buf.String()

	required := []string{
		"Node.js 20+",
		"[OK] /usr/bin/node",
		"npm  : [未检测到]",
		"Claude Code CLI",
		"[未安装]",
		"Gemini CLI",
		"[已安装但未登录]",
		"Codex CLI",
		"cairn-compute-agent auth claude",
		"cairn-compute-agent auth gemini",
		"cairn-compute-agent auth codex",
		"systemctl reload cairn-compute-agent",
		"kill -HUP",
		"BYOA",
		"不内置",
	}
	for _, needle := range required {
		if !strings.Contains(out, needle) {
			t.Fatalf("bare-metal CLI guidance missing %q:\n%s", needle, out)
		}
	}
}
