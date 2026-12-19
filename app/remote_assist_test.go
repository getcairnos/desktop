package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestRemoteAssistCode(t *testing.T, payload RemoteAssistPayload) string {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return RemoteAssistScheme + RemoteAssistVersionPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

func TestParseRemoteAssistCode_ValidAndErrors(t *testing.T) {
	now := time.Unix(1797390000, 0)
	validPayload := RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		Scope:         "webui_only",
		NetworkName:   "cairn-assist-abc123",
		NetworkSecret: "super-secret-mesh-key-999",
		Peers:         []string{"wss://public.easytier.top:11012", "tcp://public.easytier.top:11010"},
		RouterLANIP:   "192.168.101.1",
		RouterPort:    80,
		RouterName:    "客户办公室路由器",
		AssistToken:   "tok-assist-xyz-777",
		ExpiresAt:     now.Unix() + 1800,
	}

	code := makeTestRemoteAssistCode(t, validPayload)
	// Inject accidental whitespace/newlines from chat copy-paste
	spaced := "  " + code[:24] + "\n  " + code[24:] + " \t"

	got, err := ParseRemoteAssistCode(spaced, now)
	if err != nil {
		t.Fatalf("expected valid code to parse, got err: %v", err)
	}
	if got.NetworkName != validPayload.NetworkName || got.NetworkSecret != validPayload.NetworkSecret ||
		got.RouterLANIP != validPayload.RouterLANIP || got.RouterPort != 80 ||
		got.RouterName != validPayload.RouterName || got.AssistToken != validPayload.AssistToken ||
		len(got.Peers) != 2 {
		t.Fatalf("parsed payload mismatch: %+v", got)
	}

	// Expired code must return exact clear Chinese message
	expiredPayload := validPayload
	expiredPayload.ExpiresAt = now.Unix() - 5
	_, err = ParseRemoteAssistCode(makeTestRemoteAssistCode(t, expiredPayload), now)
	if err == nil || !strings.Contains(err.Error(), "该远程协助码已过期，请让对方重新生成") {
		t.Fatalf("expected expired error message, got: %v", err)
	}

	// Wrong scheme / prefix / version / type / missing fields
	cases := []struct {
		name string
		code string
	}{
		{"empty", ""},
		{"wrong scheme", "cairn-roam://v1.abc"},
		{"missing v1 prefix", "cairn-assist://eyJ2IjoxfQ"},
		{"bad base64", "cairn-assist://v1.!!!not-base64!!!"},
		{"wrong version", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.Version = 2; return p }())},
		{"wrong type", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.Type = "roaming"; return p }())},
		{"missing network_name", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.NetworkName = ""; return p }())},
		{"missing network_secret", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.NetworkSecret = ""; return p }())},
		{"missing peers", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.Peers = nil; return p }())},
		{"missing router_lan_ip", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.RouterLANIP = ""; return p }())},
		{"missing assist_token", makeTestRemoteAssistCode(t, func() RemoteAssistPayload { p := validPayload; p.AssistToken = ""; return p }())},
	}
	for _, tc := range cases {
		if _, err := ParseRemoteAssistCode(tc.code, now); err == nil {
			t.Errorf("case %q: expected error, got nil", tc.name)
		}
	}
}

func TestBuildRemoteAssistEasyTierArgs_SecurityIsolation(t *testing.T) {
	payload := RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		Scope:         "webui_only",
		NetworkName:   "assist-net-42",
		NetworkSecret: "TOP-SECRET-VALUE-DO-NOT-PRINT",
		Peers:         []string{"wss://relay1.example:11012", "tcp://relay2.example:11010"},
		RouterLANIP:   "192.168.88.1",
		RouterPort:    8080,
		RouterName:    "远端路由器",
		AssistToken:   "ASSIST-TOKEN-DO-NOT-PRINT",
		ExpiresAt:     time.Now().Add(30 * time.Minute).Unix(),
	}

	args := buildRemoteAssistEasyTierArgs(payload, 54321, 54322)
	joined := strings.Join(args, " ")

	// Mandatory --no-tun
	if !strings.Contains(joined, "--no-tun") {
		t.Fatalf("args MUST include --no-tun, got: %s", joined)
	}
	// Mandatory P2P UDP listeners
	if !strings.Contains(joined, "-l udp://0.0.0.0:0") || !strings.Contains(joined, "-l udp://[::]:0") {
		t.Fatalf("args MUST include IPv4 & IPv6 P2P listeners, got: %s", joined)
	}
	// Dedicated RPC portal to avoid port conflict with user's own roaming easytier-core.exe
	if !strings.Contains(joined, "--rpc-portal 127.0.0.1:54322") {
		t.Fatalf("args MUST include dedicated --rpc-portal 127.0.0.1:54322, got: %s", joined)
	}
	// Single-port forward strictly locked to remote router WebUI
	if !strings.Contains(joined, "--port-forward tcp://127.0.0.1:54321/192.168.88.1:8080") {
		t.Fatalf("args MUST include exact single-port forward, got: %s", joined)
	}
	// Peers included
	if !strings.Contains(joined, "-p wss://relay1.example:11012") || !strings.Contains(joined, "-p tcp://relay2.example:11010") {
		t.Fatalf("args MUST include peers, got: %s", joined)
	}
	// Secrets must NEVER appear in CLI arguments
	if strings.Contains(joined, payload.NetworkSecret) || strings.Contains(joined, "--network-secret") {
		t.Fatalf("network_secret MUST NOT appear in CLI args: %s", joined)
	}
	if strings.Contains(joined, payload.AssistToken) {
		t.Fatalf("assist_token MUST NOT appear in CLI args: %s", joined)
	}
}

func TestExtractSanitizedRemoteAssistDiagLines_NoSecretLeak(t *testing.T) {
	sec := "sec-ultra-12345"
	tok := "tok-assist-67890"
	raw := "\x1b[32mINFO\x1b[0m connecting peer wss://public.easytier.top:11012\n" +
		"DEBUG ET_NETWORK_SECRET=" + sec + " --network-secret " + sec + "\n" +
		"WARN redeem?token=" + tok + " assist_token=" + tok + "\n"

	lines := extractSanitizedRemoteAssistDiagLines(raw, sec, tok, 4)
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, sec) {
		t.Fatalf("network_secret leaked in diag lines: %s", joined)
	}
	if strings.Contains(joined, tok) {
		t.Fatalf("assist_token leaked in diag lines: %s", joined)
	}
	if strings.Contains(joined, "\x1b[") {
		t.Fatalf("ANSI escape leaked in diag lines: %s", joined)
	}
	if !strings.Contains(joined, "connecting peer wss://public.easytier.top:11012") {
		t.Fatalf("expected non-secret log line preserved, got: %s", joined)
	}
}

func TestRemoteAssistManager_StateMachineAndAutoExpire(t *testing.T) {
	mgr := NewRemoteAssistManager()
	mgr.readyWindow = 5 * time.Second
	mgr.stepTimeout = 500 * time.Millisecond
	mgr.probeInterval = 30 * time.Millisecond

	var (
		mu             sync.Mutex
		capturedArgs   []string
		capturedEnv    []string
		openedURLs     []string
		probeReady     bool
		portCursor     int
		allocatedPorts = []int{45101, 45102}
	)

	mgr.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	mgr.pickPortFn = func() (int, error) {
		mu.Lock()
		defer mu.Unlock()
		p := allocatedPorts[portCursor%len(allocatedPorts)]
		portCursor++
		return p, nil
	}
	mgr.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		mu.Lock()
		capturedArgs = append([]string(nil), args...)
		capturedEnv = append([]string(nil), extraEnv...)
		mu.Unlock()
		buf := newLimitedBuffer(4096)
		_, _ = buf.Write([]byte("INFO peer connected\n"))
		return nil, buf, nil
	}
	mgr.probeSessionFn = func(ctx context.Context, localPort int) bool {
		mu.Lock()
		defer mu.Unlock()
		return probeReady && localPort == 45101
	}
	mgr.openBrowserFn = func(targetURL string) {
		mu.Lock()
		openedURLs = append(openedURLs, targetURL)
		mu.Unlock()
	}

	payload := RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		Scope:         "webui_only",
		NetworkName:   "assist-unit-net",
		NetworkSecret: "unit-mesh-secret-xyz",
		Peers:         []string{"wss://public.easytier.top:11012"},
		RouterLANIP:   "192.168.101.1",
		RouterPort:    80,
		RouterName:    "测试对方路由器",
		AssistToken:   "unit-assist-tok-999",
		ExpiresAt:     time.Now().Add(10 * time.Minute).Unix(),
	}
	code := makeTestRemoteAssistCode(t, payload)

	st, err := mgr.Connect(code)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if !st.Active || st.State != RemoteAssistStateConnecting {
		t.Fatalf("expected connecting state, got: %+v", st)
	}

	mu.Lock()
	envCopy := append([]string(nil), capturedEnv...)
	argsCopy := append([]string(nil), capturedArgs...)
	mu.Unlock()

	if len(envCopy) != 1 || envCopy[0] != "ET_NETWORK_SECRET=unit-mesh-secret-xyz" {
		t.Fatalf("expected ET_NETWORK_SECRET in extraEnv, got: %v", envCopy)
	}
	if !strings.Contains(strings.Join(argsCopy, " "), "--no-tun") {
		t.Fatalf("expected --no-tun in args, got: %v", argsCopy)
	}

	// Mark remote /api/session ready
	mu.Lock()
	probeReady = true
	mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st = mgr.Status()
		if st.State == RemoteAssistStateConnected {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if st.State != RemoteAssistStateConnected {
		t.Fatalf("expected connected state, got: %+v", st)
	}
	expectedURL := "http://127.0.0.1:45101/api/remote-assist/redeem?token=unit-assist-tok-999"
	if st.OpenURL != expectedURL {
		t.Fatalf("expected open_url %q, got %q", expectedURL, st.OpenURL)
	}

	// Wait briefly for async browser open callback
	deadline = time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(openedURLs)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if len(openedURLs) != 1 || openedURLs[0] != expectedURL {
		mu.Unlock()
		t.Fatalf("expected browser opened once with %q, got %v", expectedURL, openedURLs)
	}
	mu.Unlock()

	// Disconnect must wipe all in-memory secrets and return to idle
	after := mgr.Disconnect()
	if after.Active || after.State != RemoteAssistStateIdle || after.OpenURL != "" || after.LocalPort != 0 {
		t.Fatalf("expected clean idle state after Disconnect, got: %+v", after)
	}
	mgr.mu.RLock()
	if mgr.networkSecret != "" || mgr.assistToken != "" {
		mgr.mu.RUnlock()
		t.Fatalf("expected in-memory secrets wiped after Disconnect")
	}
	mgr.mu.RUnlock()

	// Auto-expiry test: expires in 1 second -> automatically clears back to idle
	expPayload := payload
	expPayload.ExpiresAt = time.Now().Add(1 * time.Second).Unix()
	if _, err := mgr.Connect(makeTestRemoteAssistCode(t, expPayload)); err != nil {
		t.Fatalf("Connect short-TTL failed: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st = mgr.Status()
		if st.State == RemoteAssistStateIdle {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st.State != RemoteAssistStateIdle || st.Active {
		t.Fatalf("expected auto-expired session to return to idle, got: %+v", st)
	}
}

func TestRemoteAssist_DoesNotPolluteMainConfigAndHTTPAPI(t *testing.T) {
	tmpDir := t.TempDir()
	settingsPath := filepath.Join(tmpDir, "helper_settings.json")
	cachePath := filepath.Join(tmpDir, "pairing.json")

	origSettings := HelperSettings{
		TargetRegion:             "US-West",
		RoamingAutoTunnelEnabled: true,
		RoamingLocalProxyPort:    18080,
	}
	if err := SaveHelperSettingsAt(settingsPath, origSettings); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	origCache := PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "owner-own-mcp-token",
		McpURL:     "http://192.168.101.1/mcp",
		BusURL:     "http://192.168.101.1/api/ai-butler/bus",
	}
	if err := SavePairingCacheAt(cachePath, origCache); err != nil {
		t.Fatalf("save pairing cache: %v", err)
	}
	settingsBefore, _ := os.ReadFile(settingsPath)
	cacheBefore, _ := os.ReadFile(cachePath)

	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	app.mu.Lock()
	app.settingsPath = settingsPath
	app.cachePath = cachePath
	app.creds = &origCache
	app.mu.Unlock()

	app.remoteAssist.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	app.remoteAssist.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(1024), nil
	}
	app.remoteAssist.probeSessionFn = func(ctx context.Context, localPort int) bool { return true }
	app.remoteAssist.openBrowserFn = func(string) {}
	app.remoteAssist.probeInterval = 20 * time.Millisecond

	wp := &WebPanelServer{app: app}

	// 1. GET /api/remote-assist/status -> idle
	rec := httptest.NewRecorder()
	wp.handleRemoteAssistStatus(rec, httptest.NewRequest(http.MethodGet, "/api/remote-assist/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status HTTP %d", rec.Code)
	}
	var st RemoteAssistStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st.State != RemoteAssistStateIdle {
		t.Fatalf("expected idle status, got: %s (err=%v)", rec.Body.String(), err)
	}

	// 2. POST /api/remote-assist/connect
	code := makeTestRemoteAssistCode(t, RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		Scope:         "webui_only",
		NetworkName:   "other-user-router",
		NetworkSecret: "other-user-secret",
		Peers:         []string{"wss://public.easytier.top:11012"},
		RouterLANIP:   "192.168.50.1",
		RouterPort:    80,
		RouterName:    "别人的路由器",
		AssistToken:   "other-user-token",
		ExpiresAt:     time.Now().Add(15 * time.Minute).Unix(),
	})
	body, _ := json.Marshal(map[string]string{"code": code})
	rec = httptest.NewRecorder()
	wp.handleRemoteAssistConnect(rec, httptest.NewRequest(http.MethodPost, "/api/remote-assist/connect", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("connect HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// 3. POST /api/remote-assist/disconnect
	rec = httptest.NewRecorder()
	wp.handleRemoteAssistDisconnect(rec, httptest.NewRequest(http.MethodPost, "/api/remote-assist/disconnect", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("disconnect HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// Verify owner's Config, PairingCache files and in-memory creds are 100% untouched!
	settingsAfter, _ := os.ReadFile(settingsPath)
	cacheAfter, _ := os.ReadFile(cachePath)
	if !bytes.Equal(settingsBefore, settingsAfter) {
		t.Fatalf("helper_settings.json was mutated by remote assist!")
	}
	if !bytes.Equal(cacheBefore, cacheAfter) {
		t.Fatalf("pairing.json was mutated by remote assist!")
	}
	ip, port, creds := app.getRouterConnSnapshot()
	if ip != "192.168.101.1" || port != 80 || creds == nil || creds.McpToken != "owner-own-mcp-token" {
		t.Fatalf("owner router connection snapshot was polluted: ip=%s port=%d creds=%+v", ip, port, creds)
	}
}
