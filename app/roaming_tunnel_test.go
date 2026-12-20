package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildEasyTierNoTunArgs(t *testing.T) {
	cfg := EasyTierRoamingConfig{
		Enabled:       true,
		NetworkName:   "cairn-office-mesh",
		NetworkSecret: "super-secret-mesh-key-999",
		Peers:         []string{"wss://38.190.226.177:8443", "udp://relay2.example.com:11010"},
		EnableKCP:     true,
		RouterMeshIP:  "10.126.126.1",
	}

	got := buildEasyTierNoTunArgs(cfg, "192.168.101.1", 28123, 80)
	want := []string{
		"--no-tun",
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--network-name", "cairn-office-mesh",
		"-p", "wss://38.190.226.177:8443",
		"-p", "udp://relay2.example.com:11010",
		"--enable-kcp-proxy",
		"--port-forward", "tcp://127.0.0.1:28123/10.126.126.1:80",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildEasyTierNoTunArgs mismatch:\n got: %#v\nwant: %#v", got, want)
	}
	gotJoined := strings.Join(got, " ")
	if strings.Contains(gotJoined, "--no-listener") || strings.Contains(gotJoined, "--disable-ipv6") {
		t.Fatalf("buildEasyTierNoTunArgs must allow IPv4/IPv6 P2P hole-punching without --no-listener or --disable-ipv6: %#v", got)
	}
	if strings.Contains(gotJoined, cfg.NetworkSecret) {
		t.Fatalf("SECURITY VIOLATION: buildEasyTierNoTunArgs must not expose NetworkSecret in CLI args: %#v", got)
	}

	// Empty RouterMeshIP -> fallback to homeLANIP; empty peers -> fallback to DefaultEasyTierPublicPeers; EnableKCP=false omitted; port <=0 defaults to 80
	cfgMinimal := EasyTierRoamingConfig{
		Enabled:      true,
		NetworkName:  "cairn-min",
		EnableKCP:    false,
		RouterMeshIP: "10.144.0.1",
	}
	gotMin := buildEasyTierNoTunArgs(cfgMinimal, "", 29000, 0)
	wantMin := []string{
		"--no-tun",
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--network-name", "cairn-min",
	}
	for _, p := range DefaultEasyTierPublicPeers {
		wantMin = append(wantMin, "-p", p)
	}
	wantMin = append(wantMin, "--port-forward", "tcp://127.0.0.1:29000/10.144.0.1:80")
	if !reflect.DeepEqual(gotMin, wantMin) {
		t.Fatalf("buildEasyTierNoTunArgs minimal mismatch:\n got: %#v\nwant: %#v", gotMin, wantMin)
	}
}

func TestRoamingProfileEasyTierPersistenceAndSecretRedaction(t *testing.T) {
	const testSecret = "et-top-secret-do-not-leak-ui-8848"

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			_, _ = w.Write([]byte(`{"ok":true,"gateway_id":"cairn-gw-roam01"}`))
		case "/api/ai-butler/roaming-profile":
			_, _ = w.Write([]byte(fmt.Sprintf(`{
				"ok": true,
				"gateway_id": "cairn-gw-roam01",
				"router_name": "公司成蹊网关",
				"lan_fingerprint": {"gateway_ip": "192.168.101.1", "gateway_mac": "aa:bb:cc:dd:ee:01", "lan_cidr": "192.168.101.0/24"},
				"dedicated_egress": {"slot_id": "slot_1", "slot_name": "us-res", "exit_ip": "38.135.116.106", "country_code": "US", "country": "美国", "iana_tz": "America/Chicago", "is_residential": true},
				"mesh_home_access": {
					"mesh_ready": true,
					"active_provider": "easytier",
					"mesh_tunnel_ip": "10.126.126.1",
					"easytier_roaming": {
						"enabled": true,
						"network_name": "cairn-corp-net",
						"network_secret": "%s",
						"peers": ["tcp://public.easytier.top:11010"],
						"enable_kcp": true,
						"router_mesh_ip": "10.126.126.1"
					}
				}
			}`, testSecret)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	tmpDir := t.TempDir()
	cachePath := filepath.Join(tmpDir, "roaming_profile.json")
	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "sk5_tok_roam"}

	rm := NewRoamingGuardManager(
		cachePath,
		func() (string, int, *PairingCache) { return "192.168.101.1", 80, creds },
		func() bool { return false },
		nil,
	)
	defer rm.Stop()
	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = routerSrv.URL
	rm.clientOverride = rc
	rm.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
	rm.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:01" }

	st := rm.CheckOnce(context.Background())
	if st.State != RoamingStateAtHomeLAN {
		t.Fatalf("expected at_home_lan, got %s", st.State)
	}

	// 1. UI status JSON must NEVER leak network_secret!
	stJSON, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal RoamingStatus failed: %v", err)
	}
	if strings.Contains(string(stJSON), testSecret) {
		t.Fatalf("SECURITY VIOLATION: RoamingStatus JSON leaked network_secret: %s", string(stJSON))
	}
	st2JSON, _ := json.Marshal(rm.Status())
	if strings.Contains(string(st2JSON), testSecret) {
		t.Fatalf("SECURITY VIOLATION: rm.Status() JSON leaked network_secret: %s", string(st2JSON))
	}

	// 2. Disk cache must persist full EasyTierRoamingConfig including NetworkSecret
	reloaded := ReadRoamingProfileAt(cachePath)
	if reloaded == nil || reloaded.EasyTierRoaming == nil {
		t.Fatalf("expected EasyTierRoaming persisted to disk, got %+v", reloaded)
	}
	if !reloaded.EasyTierRoaming.Enabled ||
		reloaded.EasyTierRoaming.NetworkName != "cairn-corp-net" ||
		reloaded.EasyTierRoaming.NetworkSecret != testSecret ||
		reloaded.EasyTierRoaming.RouterMeshIP != "10.126.126.1" ||
		!reloaded.EasyTierRoaming.EnableKCP ||
		len(reloaded.EasyTierRoaming.Peers) != 1 {
		t.Fatalf("unexpected reloaded EasyTierRoaming: %+v", reloaded.EasyTierRoaming)
	}

	// 3. Tunnel status JSON must also NEVER leak network_secret
	tm := NewRoamingTunnelManager(true, 18080, func() (string, int, *PairingCache) { return "192.168.101.1", 80, creds })
	tm.installPathFn = func() string { return filepath.Join(tmpDir, "bin", easyTierBinaryName) }
	tm.findBinaryFn = func() string { return filepath.Join(tmpDir, "mock-complete", easyTierBinaryName) }
	tm.downloadBaseURLOvr = routerSrv.URL
	defer tm.Stop()
	tm.OnRoamingStateChanged(st, rm.HomeProfileWithSecret())
	tsJSON, _ := json.Marshal(tm.Status())
	if strings.Contains(string(tsJSON), testSecret) {
		t.Fatalf("SECURITY VIOLATION: RoamingTunnelStatus JSON leaked network_secret: %s", string(tsJSON))
	}

	// 4. Legacy HelperSettings upgrade preserves RoamingAutoTunnelEnabled=true and default port 18080
	legacySettingsPath := filepath.Join(tmpDir, "helper_settings.json")
	if err := os.WriteFile(legacySettingsPath, []byte(`{"target_region":"auto","mute_notifications":false}`), 0600); err != nil {
		t.Fatalf("write legacy settings failed: %v", err)
	}
	upgraded := ReadHelperSettingsAt(legacySettingsPath)
	if !upgraded.RoamingAutoTunnelEnabled {
		t.Fatalf("expected legacy HelperSettings upgrade to default RoamingAutoTunnelEnabled=true")
	}
	if upgraded.RoamingLocalProxyPort != DefaultRoamingLocalProxyPort {
		t.Fatalf("expected default RoamingLocalProxyPort=%d, got %d", DefaultRoamingLocalProxyPort, upgraded.RoamingLocalProxyPort)
	}
}

func TestRoamingUnifiedProxySeamlessSwitchAndSSE(t *testing.T) {
	// Mock 1: Office LAN router server (supports normal HTTP + SSE streaming)
	officeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, _ := w.(http.Flusher)
			for i := 1; i <= 2; i++ {
				_, _ = fmt.Fprintf(w, "data: {\"source\":\"office-lan\",\"chunk\":%d}\n\n", i)
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(15 * time.Millisecond)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"source":"office-lan"}`))
	}))
	defer officeSrv.Close()

	// Mock 2: Simulated EasyTier --port-forward loopback server (supports normal HTTP + SSE streaming)
	tunnelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			flusher, _ := w.(http.Flusher)
			for i := 1; i <= 2; i++ {
				_, _ = fmt.Fprintf(w, "data: {\"source\":\"easytier-tunnel\",\"chunk\":%d}\n\n", i)
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(15 * time.Millisecond)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"source":"easytier-tunnel"}`))
	}))
	defer tunnelSrv.Close()
	tunnelPort := tunnelSrv.Listener.Addr().(*net.TCPAddr).Port

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}

	tm := NewRoamingTunnelManager(true, proxyPort, nil)
	tm.directTargetOvr = officeSrv.URL
	tm.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }

	var startedArgs []string
	var startedEnv []string
	var tunnelConnectedNotified atomic.Bool
	tm.SetOnTunnelConnected(func(endpoint string, latencyMs int64) {
		tunnelConnectedNotified.Store(true)
	})
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		startedArgs = append([]string(nil), args...)
		startedEnv = append([]string(nil), extraEnv...)
		// Return a nil-Process dummy cmd; monitorEasyTierTunnel waits on ctx.Done() and polls probePortFn
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}
	tm.pickForwardPortFn = func() (int, error) {
		return tunnelPort, nil
	}
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) {
		return port == tunnelPort, 12
	}

	if err := tm.Start(); err != nil {
		t.Fatalf("RoamingTunnelManager.Start failed: %v", err)
	}
	defer tm.Stop()

	entryBase := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	httpClient := &http.Client{Timeout: 5 * time.Second}

	// Phase 1: Unavailable -> clean Chinese 503 JSON
	resp503, err := httpClient.Get(entryBase + "/v1/models")
	if err != nil {
		t.Fatalf("GET 503 failed: %v", err)
	}
	body503, _ := io.ReadAll(resp503.Body)
	resp503.Body.Close()
	if resp503.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body503), "roaming_target_unavailable") {
		t.Fatalf("expected 503 roaming_target_unavailable JSON, got status=%d body=%s", resp503.StatusCode, string(body503))
	}

	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-mesh",
			NetworkSecret: "secret-123",
			Peers:         []string{"tcp://public.easytier.top:11010"},
			EnableKCP:     true,
			RouterMeshIP:  "10.126.126.1",
		},
	}

	// Phase 2: At office LAN -> direct reverse proxy + SSE streaming
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	if st := tm.Status(); st.Mode != RoamingTunnelModeDirectLAN {
		t.Fatalf("expected mode=%s, got %+v", RoamingTunnelModeDirectLAN, st)
	}
	sseOffice := readSSEStream(t, httpClient, entryBase+"/v1/chat/completions")
	if !strings.Contains(sseOffice, `"source":"office-lan"`) || !strings.Contains(sseOffice, "[DONE]") {
		t.Fatalf("expected office-lan SSE stream, got: %s", sseOffice)
	}

	// Phase 3: Roaming exposed -> EasyTier --no-tun tunnel starts, probes, switches seamlessly + SSE streaming
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if tm.Status().Mode == RoamingTunnelModeTunnel && tunnelConnectedNotified.Load() {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if st := tm.Status(); st.Mode != RoamingTunnelModeTunnel || !st.TunnelConnected {
		t.Fatalf("expected tunnel connected mode, got %+v", st)
	}
	if len(startedArgs) == 0 || startedArgs[0] != "--no-tun" {
		t.Fatalf("expected easytier started with --no-tun, got args=%#v", startedArgs)
	}
	wantFwd := fmt.Sprintf("tcp://127.0.0.1:%d/10.126.126.1:80", tunnelPort)
	argsJoined := strings.Join(startedArgs, " ")
	if strings.Contains(argsJoined, "--no-listener") || strings.Contains(argsJoined, "--disable-ipv6") {
		t.Fatalf("expected P2P listeners without --no-listener/--disable-ipv6, got args=%#v", startedArgs)
	}
	if !strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv4) || !strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv6) || !strings.Contains(argsJoined, "--port-forward "+wantFwd) {
		t.Fatalf("expected IPv4/IPv6 UDP listeners and --port-forward %s, got args=%#v", wantFwd, startedArgs)
	}
	if strings.Contains(argsJoined, "secret-123") {
		t.Fatalf("SECURITY VIOLATION: network secret leaked into CLI args: %#v", startedArgs)
	}
	if !reflect.DeepEqual(startedEnv, []string{"ET_NETWORK_SECRET=secret-123"}) {
		t.Fatalf("expected ET_NETWORK_SECRET=secret-123 in extraEnv, got %#v", startedEnv)
	}

	sseTunnel := readSSEStream(t, httpClient, entryBase+"/v1/chat/completions")
	if !strings.Contains(sseTunnel, `"source":"easytier-tunnel"`) || !strings.Contains(sseTunnel, "[DONE]") {
		t.Fatalf("expected easytier-tunnel SSE stream, got: %s", sseTunnel)
	}

	// Phase 4: Return to office LAN -> tunnel stops and switches back to office direct LAN
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	if st := tm.Status(); st.Mode != RoamingTunnelModeDirectLAN || st.TunnelRunning {
		t.Fatalf("expected direct_lan with tunnel stopped, got %+v", st)
	}
	respBack, err := httpClient.Get(entryBase + "/")
	if err != nil {
		t.Fatalf("GET back at office failed: %v", err)
	}
	bodyBack, _ := io.ReadAll(respBack.Body)
	respBack.Body.Close()
	if !strings.Contains(string(bodyBack), `"source":"office-lan"`) {
		t.Fatalf("expected office-lan after return, got %s", string(bodyBack))
	}
}

func readSSEStream(t *testing.T, client *http.Client, targetURL string) string {
	t.Helper()
	resp, err := client.Post(targetURL, "application/json", strings.NewReader(`{"stream":true}`))
	if err != nil {
		t.Fatalf("POST SSE %s failed: %v", targetURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 for SSE, got %d: %s", resp.StatusCode, string(b))
	}
	var out strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		out.WriteString(scanner.Text())
		out.WriteByte('\n')
	}
	return out.String()
}

func TestRoamingTunnelMissingBinaryAndDownloadFromMockRouter(t *testing.T) {
	tmpDir := t.TempDir()
	installPath := filepath.Join(tmpDir, "bin", easyTierBinaryName)
	dllPath := filepath.Join(tmpDir, "bin", easyTierPacketDLLName)

	var gotExeAuth, gotDLLAuth string
	mockBinaryContent := []byte("MZ-mock-easytier-core-binary-payload-v1")
	mockDLLContent := []byte("MZ-mock-packet-dll-payload-v1")
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/" + easyTierBinaryName:
			gotExeAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(mockBinaryContent)
		case "/api/client-downloads/" + easyTierPacketDLLName:
			gotDLLAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(mockDLLContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "sk5_dl_tok"}
	tm := NewRoamingTunnelManager(true, 18080, func() (string, int, *PairingCache) {
		return "192.168.101.1", 80, creds
	})
	tm.installPathFn = func() string { return installPath }
	tm.findBinaryFn = func() string {
		return findEasyTierCoreBinaryIn(installPath, "", nil)
	}
	tm.downloadBaseURLOvr = routerSrv.URL

	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-mesh",
			NetworkSecret: "sec-abc",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	// 1. Missing binary -> graceful error state, no panic/crash
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
	stMissing := tm.Status()
	if stMissing.BinaryFound || stMissing.Mode != RoamingTunnelModeMissingBinary {
		t.Fatalf("expected missing_binary state, got %+v", stMissing)
	}
	if !strings.Contains(stMissing.ModeLabel, "easytier-core.exe") || stMissing.LastError == "" {
		t.Fatalf("expected friendly missing binary message, got label=%q err=%q", stMissing.ModeLabel, stMissing.LastError)
	}

	// 2. Download from mock router -> atomic write of both easytier-core.exe & Packet.dll, BinaryFound becomes true
	// Avoid spawning mock binary as a real process after download
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	defer tm.Stop()

	savedPath, err := tm.DownloadEasyTierCoreFromRouter(context.Background())
	if err != nil {
		t.Fatalf("DownloadEasyTierCoreFromRouter failed: %v", err)
	}
	if savedPath != installPath {
		t.Fatalf("expected savedPath=%s, got %s", installPath, savedPath)
	}
	data, err := os.ReadFile(installPath)
	if err != nil {
		t.Fatalf("ReadFile downloaded binary failed: %v", err)
	}
	if !bytes.Equal(data, mockBinaryContent) {
		t.Fatalf("downloaded binary content mismatch: got %q", string(data))
	}
	dllData, err := os.ReadFile(dllPath)
	if err != nil {
		t.Fatalf("ReadFile downloaded Packet.dll failed: %v", err)
	}
	if !bytes.Equal(dllData, mockDLLContent) {
		t.Fatalf("downloaded Packet.dll content mismatch: got %q", string(dllData))
	}
	if !tm.Status().BinaryFound {
		t.Fatalf("expected BinaryFound=true after downloading exe + Packet.dll")
	}
	if gotExeAuth != "Bearer sk5_dl_tok" || gotDLLAuth != "Bearer sk5_dl_tok" {
		t.Fatalf("expected Authorization Bearer sk5_dl_tok on both downloads, got exe=%q dll=%q", gotExeAuth, gotDLLAuth)
	}
}

func TestDownloadEasyTierCoreFailsAtomicallyWhenPacketDLLMissing(t *testing.T) {
	tmpDir := t.TempDir()
	installPath := filepath.Join(tmpDir, "bin", easyTierBinaryName)

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/client-downloads/"+easyTierBinaryName {
			_, _ = w.Write([]byte("MZ-mock-exe"))
			return
		}
		// Simulate missing Packet.dll on router
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	tm := NewRoamingTunnelManager(true, 18080, nil)
	tm.installPathFn = func() string { return installPath }
	tm.findBinaryFn = func() string { return findEasyTierCoreBinaryIn(installPath, "", nil) }
	tm.downloadBaseURLOvr = routerSrv.URL
	defer tm.Stop()

	_, err := tm.DownloadEasyTierCoreFromRouter(context.Background())
	if err == nil {
		t.Fatalf("expected error when Packet.dll download returns 404")
	}
	if !strings.Contains(err.Error(), "Packet.dll") {
		t.Fatalf("expected clear Chinese error mentioning Packet.dll, got: %v", err)
	}
	if _, statErr := os.Stat(installPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected easytier-core.exe NOT to be committed when Packet.dll download fails")
	}
}

func TestFindEasyTierCoreBinaryRequiresPacketDLL(t *testing.T) {
	tmpDir := t.TempDir()
	installDir := filepath.Join(tmpDir, "install")
	exeDir := filepath.Join(tmpDir, "exedir")
	if err := os.MkdirAll(installDir, 0755); err != nil {
		t.Fatalf("mkdir installDir failed: %v", err)
	}
	if err := os.MkdirAll(exeDir, 0755); err != nil {
		t.Fatalf("mkdir exeDir failed: %v", err)
	}

	installExe := filepath.Join(installDir, easyTierBinaryName)
	if err := os.WriteFile(installExe, []byte("MZ-exe-only"), 0755); err != nil {
		t.Fatalf("write installExe failed: %v", err)
	}

	// 1. easytier-core.exe without Packet.dll -> treated as NOT ready
	if got := findEasyTierCoreBinaryIn(installExe, "", nil); got != "" {
		t.Fatalf("expected empty path when Packet.dll is missing, got %q", got)
	}

	// Verify RoamingTunnelManager refuses to spawn incomplete engine and reports Packet.dll missing
	var spawnAttempted atomic.Bool
	tm := NewRoamingTunnelManager(true, 18080, nil)
	tm.installPathFn = func() string { return installExe }
	tm.findBinaryFn = func() string { return findEasyTierCoreBinaryIn(installExe, "", nil) }
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		spawnAttempted.Store(true)
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}
	defer tm.Stop()

	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-mesh",
			NetworkSecret: "sec-123",
			RouterMeshIP:  "10.126.126.1",
		},
	}
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
	if spawnAttempted.Load() {
		t.Fatalf("must NOT spawn easytier-core.exe when Packet.dll is missing")
	}
	st := tm.Status()
	if st.BinaryFound || !st.PacketDLLMissing || st.Mode != RoamingTunnelModeMissingBinary {
		t.Fatalf("expected missing_binary + PacketDLLMissing=true, got %+v", st)
	}
	if !strings.Contains(st.LastError, "Packet.dll") || !strings.Contains(st.ModeLabel, "Packet.dll") {
		t.Fatalf("expected status message to mention Packet.dll, got label=%q err=%q", st.ModeLabel, st.LastError)
	}

	// 2. exeDir complete (with case-insensitive packet.dll) is chosen when installDir lacks Packet.dll
	bundleExe := filepath.Join(exeDir, easyTierBinaryName)
	if err := os.WriteFile(bundleExe, []byte("MZ-exe-bundle"), 0755); err != nil {
		t.Fatalf("write bundleExe failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(exeDir, "packet.dll"), []byte("MZ-lower-dll"), 0644); err != nil {
		t.Fatalf("write lowercase packet.dll failed: %v", err)
	}
	if got := findEasyTierCoreBinaryIn(installExe, exeDir, nil); got != bundleExe {
		t.Fatalf("expected portable bundle binary %q, got %q", bundleExe, got)
	}

	// 3. Even when installDir also has Packet.dll, exeDir (CairnHelper.exe same directory) takes priority
	if err := os.WriteFile(filepath.Join(installDir, easyTierPacketDLLName), []byte("MZ-dll"), 0644); err != nil {
		t.Fatalf("write install Packet.dll failed: %v", err)
	}
	if got := findEasyTierCoreBinaryIn(installExe, exeDir, nil); got != bundleExe {
		t.Fatalf("expected exeDir %q to take priority over installExe %q, got %q", bundleExe, installExe, got)
	}

	// 4. When exeDir lacks Packet.dll, fallback to complete installExe
	if err := os.Remove(filepath.Join(exeDir, "packet.dll")); err != nil {
		t.Fatalf("remove exeDir packet.dll failed: %v", err)
	}
	if got := findEasyTierCoreBinaryIn(installExe, exeDir, nil); got != installExe {
		t.Fatalf("expected fallback to complete installExe %q when exeDir lacks Packet.dll, got %q", installExe, got)
	}
}

func TestEasyTierLimitedBufferAndSanitizedDiagLogs(t *testing.T) {
	// 1. limitedBuffer retains the latest 8192 bytes cleanly
	lb := newLimitedBuffer(64)
	_, _ = lb.Write([]byte(strings.Repeat("A", 50) + "\n"))
	_, _ = lb.Write([]byte("line-2: peer dial timeout\nline-3: firewall blocked\n"))
	gotBuf := lb.String()
	if len(gotBuf) > 64 {
		t.Fatalf("expected limitedBuffer len <= 64, got %d", len(gotBuf))
	}
	if !strings.Contains(gotBuf, "line-3: firewall blocked") {
		t.Fatalf("expected latest line preserved in limitedBuffer, got %q", gotBuf)
	}

	// 2. extractSanitizedEasyTierDiagLines returns last 2 non-empty lines with ANSI stripped and secret redacted
	const secret = "s3cr3t-hotspot-key-9988"
	raw := "\x1b[32mINFO\x1b[0m starting easytier network_secret=" + secret + "\r\n" +
		"\r\n" +
		"\x1b[33mWARN\x1b[0m connecting peer tcp://public.easytier.top:11010 with --network-secret " + secret + "\n" +
		"\x1b[31mERROR\x1b[0m dial failed: ET_NETWORK_SECRET=" + secret + " connection timed out\n\n"

	diag := extractSanitizedEasyTierDiagLines(raw, secret, 2)
	if strings.Contains(diag, secret) {
		t.Fatalf("SECURITY VIOLATION: diag leaked network_secret: %q", diag)
	}
	if strings.Contains(diag, "\x1b[") {
		t.Fatalf("expected ANSI escape sequences stripped, got %q", diag)
	}
	if !strings.Contains(diag, "connecting peer") || !strings.Contains(diag, "dial failed") {
		t.Fatalf("expected last 2 diagnostic lines, got %q", diag)
	}
	if strings.Contains(diag, "starting easytier") {
		t.Fatalf("expected only last 2 lines, not first line: %q", diag)
	}

	// 3. ConnectWithProfile timeout includes sanitized last 2 lines from STDOUT+STDERR buffer
	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	tm := NewRoamingTunnelManager(true, proxyPort, nil)
	tm.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	tm.pickForwardPortFn = func() (int, error) { return 29999, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		b := newLimitedBuffer(8192)
		_, _ = b.Write([]byte("INFO init\nWARN relay handshake retrying network_secret=" + secret + "\nERROR udp hole punch blocked by carrier NAT\n"))
		return &exec.Cmd{}, b, nil
	}
	defer tm.Stop()

	prof := RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-hotspot",
			NetworkSecret: secret,
			RouterMeshIP:  "10.126.126.1",
		},
	}
	_, connErr := tm.ConnectWithProfile(context.Background(), prof, 400*time.Millisecond)
	if connErr == nil {
		t.Fatalf("expected timeout error from ConnectWithProfile")
	}
	if strings.Contains(connErr.Error(), secret) {
		t.Fatalf("SECURITY VIOLATION: ConnectWithProfile error leaked secret: %v", connErr)
	}
	if !strings.Contains(connErr.Error(), "carrier NAT") || !strings.Contains(connErr.Error(), "relay handshake retrying") {
		t.Fatalf("expected timeout error to include last 2 diagnostic lines, got: %v", connErr)
	}
	if DefaultRoamingInviteWaitWindow != 45*time.Second {
		t.Fatalf("expected DefaultRoamingInviteWaitWindow=45s, got %v", DefaultRoamingInviteWaitWindow)
	}
}

func TestAutoPredownloadEngineAtOfficeLAN(t *testing.T) {
	tmpDir := t.TempDir()
	installPath := filepath.Join(tmpDir, "bin", easyTierBinaryName)
	dllPath := filepath.Join(tmpDir, "bin", easyTierPacketDLLName)

	var exeHits, dllHits atomic.Int32
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client-downloads/" + easyTierBinaryName:
			exeHits.Add(1)
			_, _ = w.Write([]byte("MZ-auto-predownload-exe"))
		case "/api/client-downloads/" + easyTierPacketDLLName:
			dllHits.Add(1)
			_, _ = w.Write([]byte("MZ-auto-predownload-dll"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	tm := NewRoamingTunnelManager(true, 18080, nil)
	tm.installPathFn = func() string { return installPath }
	tm.findBinaryFn = func() string { return findEasyTierCoreBinaryIn(installPath, "", nil) }
	tm.downloadBaseURLOvr = routerSrv.URL
	tm.directTargetOvr = routerSrv.URL
	defer tm.Stop()

	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-office",
			NetworkSecret: "sec-auto",
			RouterMeshIP:  "10.126.126.1",
		},
	}

	// At office LAN with engine missing -> automatically triggers silent background pre-download
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	// Immediate second callback should be deduplicated (in-flight / cooldown)
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if tm.Status().BinaryFound {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	st := tm.Status()
	if !st.BinaryFound || st.Mode != RoamingTunnelModeDirectLAN || st.LastError != "" {
		t.Fatalf("expected BinaryFound=true and clean direct_lan mode after auto pre-download, got %+v", st)
	}
	if _, err := os.Stat(installPath); err != nil {
		t.Fatalf("expected auto-predownloaded easytier-core.exe to exist: %v", err)
	}
	if _, err := os.Stat(dllPath); err != nil {
		t.Fatalf("expected auto-predownloaded Packet.dll to exist: %v", err)
	}
	if exeHits.Load() != 1 || dllHits.Load() != 1 {
		t.Fatalf("expected exactly 1 silent download of exe & dll, got exe=%d dll=%d", exeHits.Load(), dllHits.Load())
	}

	// Subsequent office LAN checks must NOT re-download once complete
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	time.Sleep(80 * time.Millisecond)
	if exeHits.Load() != 1 || dllHits.Load() != 1 {
		t.Fatalf("expected no extra downloads once binary complete, got exe=%d dll=%d", exeHits.Load(), dllHits.Load())
	}

	// Failure silence & cooldown check on a separate manager
	failDir := t.TempDir()
	failInstall := filepath.Join(failDir, "bin", easyTierBinaryName)
	var failHits atomic.Int32
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failHits.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()

	tmFail := NewRoamingTunnelManager(true, 18080, nil)
	tmFail.installPathFn = func() string { return failInstall }
	tmFail.findBinaryFn = func() string { return findEasyTierCoreBinaryIn(failInstall, "", nil) }
	tmFail.downloadBaseURLOvr = failSrv.URL
	tmFail.directTargetOvr = failSrv.URL
	tmFail.autoPredownloadCooldown = 1 * time.Hour
	defer tmFail.Stop()

	tmFail.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	waitDone := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDone) {
		if failHits.Load() >= 1 && !tmFail.Status().AutoDownloading {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Trigger again within cooldown -> must NOT hammer router
	tmFail.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
	time.Sleep(80 * time.Millisecond)
	if failHits.Load() != 1 {
		t.Fatalf("expected cooldown to prevent repeated failed pre-downloads, got %d hits", failHits.Load())
	}
	stFail := tmFail.Status()
	if stFail.Mode != RoamingTunnelModeDirectLAN || stFail.LastError != "" {
		t.Fatalf("expected silent failure not to disturb direct_lan mode, got %+v", stFail)
	}
}
