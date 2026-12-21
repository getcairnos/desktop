package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildEasyTierTunArgs(t *testing.T) {
	cfg := EasyTierRoamingConfig{
		Enabled:       true,
		NetworkName:   "cairn-office-net",
		NetworkSecret: "super-secret-do-not-leak-123",
		RouterMeshIP:  "10.144.144.1",
		Peers:         []string{"tcp://peer1.example.com:11010", "udp://peer2.example.com:11010"},
		EnableKCP:     true,
	}

	args := buildEasyTierTunArgs(cfg, "192.168.101.1", 19123, 80)
	joined := strings.Join(args, " ")

	if strings.Contains(joined, "--no-tun") {
		t.Fatalf("TUN args must NOT contain --no-tun, got: %v", args)
	}
	if strings.Contains(joined, "--no-listener") || strings.Contains(joined, "--disable-ipv6") {
		t.Fatalf("TUN args must NOT disable P2P listeners or IPv6, got: %v", args)
	}
	if strings.Contains(joined, cfg.NetworkSecret) || strings.Contains(joined, "--network-secret") {
		t.Fatalf("TUN args must NOT contain plaintext network_secret, got: %v", args)
	}

	mustHave := []string{
		"-l " + easyTierP2PListenerIPv4,
		"-l " + easyTierP2PListenerIPv6,
		"-d",
		"--dev-name " + easyTierTunDevName,
		"--network-name cairn-office-net",
		"-p tcp://peer1.example.com:11010",
		"-p udp://peer2.example.com:11010",
		"--compression zstd",
		"--mtu 1360",
		"--enable-kcp-proxy",
		"--port-forward tcp://127.0.0.1:19123/192.168.101.1:80",
	}
	for _, want := range mustHave {
		if !strings.Contains(joined, want) {
			t.Fatalf("TUN args missing %q; full args: %v", want, args)
		}
	}
}

func TestHelperSettingsRoamingTunModeDefaultAndUpgrade(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Missing settings file -> RoamingTunMode defaults to true
	fresh := ReadHelperSettingsAt(filepath.Join(tmpDir, "missing.json"))
	if !fresh.RoamingTunMode {
		t.Fatalf("expected default RoamingTunMode=true, got false")
	}

	// 2. Legacy settings JSON without roaming_tun_mode -> upgrades to true
	legacyPath := filepath.Join(tmpDir, "legacy.json")
	legacyJSON := `{"target_region":"US","roaming_auto_tunnel_enabled":true,"roaming_local_proxy_port":18080}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0600); err != nil {
		t.Fatalf("write legacy settings: %v", err)
	}
	upgraded := ReadHelperSettingsAt(legacyPath)
	if !upgraded.RoamingTunMode {
		t.Fatalf("expected legacy upgrade RoamingTunMode=true, got false")
	}

	// 3. Explicit false persists cleanly
	upgraded.RoamingTunMode = false
	if err := SaveHelperSettingsAt(legacyPath, upgraded); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	reloaded := ReadHelperSettingsAt(legacyPath)
	if reloaded.RoamingTunMode {
		t.Fatalf("expected persisted RoamingTunMode=false, got true")
	}
}

func minimalValidPEBytes(payload []byte) []byte {
	buf := make([]byte, 0x44+len(payload))
	buf[0] = 'M'
	buf[1] = 'Z'
	buf[60] = 0x40 // e_lfanew = 0x40
	buf[0x40] = 'P'
	buf[0x41] = 'E'
	buf[0x42] = 0
	buf[0x43] = 0
	copy(buf[0x44:], payload)
	return buf
}

func TestRoamingServiceIPCAuthAndStateMachine(t *testing.T) {
	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "roaming_svc_token")
	fakeBin := filepath.Join(tmpDir, easyTierBinaryName)
	if err := os.WriteFile(fakeBin, minimalValidPEBytes([]byte("fake-bin")), 0755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierPacketDLLName), []byte("fake-pkt"), 0644); err != nil {
		t.Fatalf("write fake Packet.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierWintunDLLName), []byte("fake-wintun"), 0644); err != nil {
		t.Fatalf("write fake wintun.dll: %v", err)
	}

	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	srv.allowedBinDirs = []string{tmpDir}

	var mu sync.Mutex
	var capturedArgs []string
	var capturedEnv []string
	var ctxCancelled atomic.Bool

	srv.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		mu.Lock()
		capturedArgs = append([]string(nil), args...)
		capturedEnv = append([]string(nil), extraEnv...)
		mu.Unlock()
		go func() {
			<-ctx.Done()
			ctxCancelled.Store(true)
		}()
		buf := newLimitedBuffer(4096)
		_, _ = buf.Write([]byte("tun interface ready\n"))
		return nil, buf, nil
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start() failed: %v", err)
	}
	defer srv.Stop()

	baseURL := "http://" + srv.Addr()
	httpClient := &http.Client{Timeout: 3 * time.Second}

	// 1. Missing auth -> 401 on all 3 endpoints
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/svc/status"},
		{http.MethodPost, "/svc/start-tun"},
		{http.MethodPost, "/svc/stop-tun"},
	} {
		req, _ := http.NewRequest(tc.method, baseURL+tc.path, bytes.NewReader([]byte("{}")))
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s request error: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s without token: want 401, got %d", tc.method, tc.path, resp.StatusCode)
		}

		reqBad, _ := http.NewRequest(tc.method, baseURL+tc.path, bytes.NewReader([]byte("{}")))
		reqBad.Header.Set("Authorization", "Bearer wrong-token")
		respBad, err := httpClient.Do(reqBad)
		if err != nil {
			t.Fatalf("%s %s wrong token error: %v", tc.method, tc.path, err)
		}
		respBad.Body.Close()
		if respBad.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s wrong token: want 401, got %d", tc.method, tc.path, respBad.StatusCode)
		}
	}

	// 2. Valid token via RoamingServiceClient
	client := NewRoamingServiceClient(baseURL, tokenPath)
	ctx := context.Background()

	st0, err := client.Status(ctx)
	if err != nil {
		t.Fatalf("Status() failed: %v", err)
	}
	if !st0.Running || st0.TunActive {
		t.Fatalf("unexpected initial status: %+v", st0)
	}

	st1, err := client.StartTun(ctx, RoamingSvcStartTunReq{
		BinPath:          fakeBin,
		NetworkName:      "cairn-office",
		NetworkSecret:    "top-secret-xyz",
		RouterMeshIP:     "10.144.144.1",
		Peers:            []string{"tcp://public.easytier.top:11010"},
		EnableKCP:        true,
		HomeLANIP:        "192.168.101.1",
		HomeRouterPort:   80,
		LocalForwardPort: 19001,
	})
	if err != nil {
		t.Fatalf("StartTun() failed: %v", err)
	}
	if !st1.Running || !st1.TunActive || st1.RouterMeshIP != "10.144.144.1" {
		t.Fatalf("unexpected status after StartTun: %+v", st1)
	}

	mu.Lock()
	argsJoined := strings.Join(capturedArgs, " ")
	envJoined := strings.Join(capturedEnv, " ")
	mu.Unlock()
	if strings.Contains(argsJoined, "--no-tun") {
		t.Fatalf("service StartTun must not pass --no-tun: %s", argsJoined)
	}
	if strings.Contains(argsJoined, "--no-listener") || strings.Contains(argsJoined, "--disable-ipv6") {
		t.Fatalf("service StartTun must not pass --no-listener or --disable-ipv6: %s", argsJoined)
	}
	if !strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv4) || !strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv6) {
		t.Fatalf("service StartTun must pass IPv4/IPv6 UDP P2P listeners: %s", argsJoined)
	}
	if !strings.Contains(argsJoined, "--dev-name "+easyTierTunDevName) {
		t.Fatalf("service StartTun must pass --dev-name %s: %s", easyTierTunDevName, argsJoined)
	}
	if strings.Contains(argsJoined, "top-secret-xyz") {
		t.Fatalf("service StartTun must not leak secret in args: %s", argsJoined)
	}
	if !strings.Contains(envJoined, "ET_NETWORK_SECRET=top-secret-xyz") {
		t.Fatalf("service StartTun must pass ET_NETWORK_SECRET via env, got: %s", envJoined)
	}

	st2, err := client.StopTun(ctx)
	if err != nil {
		t.Fatalf("StopTun() failed: %v", err)
	}
	if st2.TunActive {
		t.Fatalf("expected TunActive=false after StopTun, got %+v", st2)
	}
	deadline := time.Now().Add(1 * time.Second)
	for !ctxCancelled.Load() && time.Now().Before(deadline) {
		time.Sleep(15 * time.Millisecond)
	}
	if !ctxCancelled.Load() {
		t.Fatalf("expected managed TUN process context to be cancelled on StopTun")
	}
}

func TestRoamingTunnelManagerTunPriorityFallbackAndStopOnReturn(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-corp",
			NetworkSecret: "corp-secret",
			RouterMeshIP:  "10.144.144.1",
			Peers:         []string{"tcp://public.easytier.top:11010"},
		},
	}

	t.Run("ServiceOnlinePrefersTunAndStopsOnReturn", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		var startTunCalls atomic.Int32
		var stopTunCalls atomic.Int32
		var noTunCalls atomic.Int32
		var svcTunActive atomic.Bool

		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19456, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 12 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: svcTunActive.Load()}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			startTunCalls.Add(1)
			svcTunActive.Store(true)
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, RouterMeshIP: req.RouterMeshIP}, nil
		}
		tm.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			stopTunCalls.Add(1)
			svcTunActive.Store(false)
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			noTunCalls.Add(1)
			return nil, newLimitedBuffer(1024), nil
		}

		// Leave office -> should use CairnRoamingSvc TUN mode
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if tm.Status().Mode == RoamingTunnelModeEasyTierTun {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}

		st := tm.Status()
		if st.Mode != RoamingTunnelModeEasyTierTun {
			t.Fatalf("expected activeMode=%q, got %q (lastErr=%q)", RoamingTunnelModeEasyTierTun, st.Mode, st.LastError)
		}
		if !st.TunActive || !st.ServiceRunning {
			t.Fatalf("expected TunActive=true and ServiceRunning=true, got %+v", st)
		}
		if startTunCalls.Load() != 1 || noTunCalls.Load() != 0 {
			t.Fatalf("expected startTunCalls=1, noTunCalls=0; got %d, %d", startTunCalls.Load(), noTunCalls.Load())
		}

		// Return to office LAN -> must call /svc/stop-tun and switch to direct_lan
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, prof)
		if stopTunCalls.Load() < 1 {
			t.Fatalf("expected /svc/stop-tun to be called on return to office LAN, got %d calls", stopTunCalls.Load())
		}
		stHome := tm.Status()
		if stHome.Mode != RoamingTunnelModeDirectLAN || stHome.TunActive {
			t.Fatalf("expected direct_lan with TunActive=false on return, got %+v", stHome)
		}
	})

	t.Run("ServiceNotInstalledSmoothFallbackToNoTun", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		var noTunCalls atomic.Int32
		var noTunArgs []string
		var argsMu sync.Mutex

		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return false }
		tm.pickForwardPortFn = func() (int, error) { return 19457, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 15 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{}, os.ErrNotExist
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			noTunCalls.Add(1)
			argsMu.Lock()
			noTunArgs = append([]string(nil), args...)
			argsMu.Unlock()
			return nil, newLimitedBuffer(1024), nil
		}

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if tm.Status().Mode == RoamingTunnelModeTunnel {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}

		st := tm.Status()
		if st.Mode != RoamingTunnelModeTunnel {
			t.Fatalf("expected smooth fallback to %q, got %q", RoamingTunnelModeTunnel, st.Mode)
		}
		if st.TunActive || st.ServiceRunning {
			t.Fatalf("expected TunActive=false and ServiceRunning=false in fallback mode, got %+v", st)
		}
		if noTunCalls.Load() != 1 {
			t.Fatalf("expected noTunCalls=1, got %d", noTunCalls.Load())
		}
		argsMu.Lock()
		joined := strings.Join(noTunArgs, " ")
		argsMu.Unlock()
		if !strings.Contains(joined, "--no-tun") {
			t.Fatalf("fallback args must include --no-tun, got: %s", joined)
		}
	})
}

func TestSyncCompanionFilesIncludesWintunDLL(t *testing.T) {
	tmpDir := t.TempDir()
	zipPath := filepath.Join(tmpDir, "bundle.zip")
	targetDir := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)
	files := map[string]string{
		"使用说明.html":         "<html>v1.2.0</html>",
		"easytier-core.exe": "et-bin",
		"Packet.dll":        "pkt-dll",
		"wintun.dll":        "wintun-dll-v2.6.4",
	}
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	_ = zf.Close()

	if err := syncCompanionFilesFromBundleZip(zipPath, targetDir); err != nil {
		t.Fatalf("syncCompanionFilesFromBundleZip failed: %v", err)
	}

	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(targetDir, name))
		if err != nil {
			t.Fatalf("expected synced file %s: %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("file %s content mismatch: want %q, got %q", name, want, string(got))
		}
	}
}

// Sanity check that JSON marshalling of RoamingTunnelStatus exposes the expected white-box keys.
func TestRoamingTunnelStatusJSONFields(t *testing.T) {
	st := RoamingTunnelStatus{
		AutoTunnelEnabled: true,
		TunModeEnabled:    true,
		TunActive:         true,
		WintunDLLFound:    true,
		ServiceRunning:    true,
		ServiceStatusText: "系统服务运行中",
		Mode:              RoamingTunnelModeEasyTierTun,
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"tun_mode_enabled", "tun_active", "wintun_dll_found", "service_running", "service_status_text"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing expected JSON key %q in %s", key, string(b))
		}
	}
}

func TestRoamingServiceStartTunValidatesDLLs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("DLL checks only apply on Windows")
	}
	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "token")
	fakeBin := filepath.Join(tmpDir, easyTierBinaryName)
	if err := os.WriteFile(fakeBin, minimalValidPEBytes([]byte("fake-bin")), 0755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	srv.allowedBinDirs = []string{tmpDir}
	srv.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(1024), nil
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start() failed: %v", err)
	}
	defer srv.Stop()

	client := NewRoamingServiceClient("http://"+srv.Addr(), tokenPath)
	ctx := context.Background()

	// Missing Packet.dll -> clear error
	if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{
		BinPath:     fakeBin,
		NetworkName: "cairn-test",
	}); err == nil || !strings.Contains(err.Error(), "Packet.dll") {
		t.Fatalf("expected missing Packet.dll error, got: %v", err)
	}

	// Add Packet.dll, still missing wintun.dll -> clear error
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierPacketDLLName), []byte("pkt"), 0644); err != nil {
		t.Fatalf("write Packet.dll: %v", err)
	}
	if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{
		BinPath:     fakeBin,
		NetworkName: "cairn-test",
	}); err == nil || !strings.Contains(err.Error(), "wintun.dll") {
		t.Fatalf("expected missing wintun.dll error, got: %v", err)
	}

	// Add wintun.dll -> succeeds
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierWintunDLLName), []byte("wintun"), 0644); err != nil {
		t.Fatalf("write wintun.dll: %v", err)
	}
	st, err := client.StartTun(ctx, RoamingSvcStartTunReq{
		BinPath:     fakeBin,
		NetworkName: "cairn-test",
	})
	if err != nil || !st.TunActive {
		t.Fatalf("expected StartTun to succeed once both DLLs exist, got st=%+v err=%v", st, err)
	}
}

func TestWebPanelRoamingTunCardAndAPI(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "helper_settings.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. HTML contains prominent uncollapsed TUN card right above roamingCard
	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET panel failed: %v", err)
	}
	rawHTML, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	htmlStr := string(rawHTML)

	for _, want := range []string{
		`id="popoverRoamingCard"`,
		`id="chkSettingsRoamingAuto"`,
		`id="roamingAutoStatusPill"`,
		`id="btnJumpSettingsRoamingAuto"`,
		"CairnRoamingSvc",
		"/api/roaming/tunnel/config",
		"/api/universal-code/apply",
	} {
		if !strings.Contains(htmlStr, want) {
			t.Fatalf("panel HTML missing %q", want)
		}
	}

	// 2. GET /api/roaming-service/status
	stResp, err := http.Get(wp.URL() + "/api/roaming-service/status")
	if err != nil {
		t.Fatalf("GET /api/roaming-service/status failed: %v", err)
	}
	var st RoamingTunnelStatus
	if err := json.NewDecoder(stResp.Body).Decode(&st); err != nil {
		stResp.Body.Close()
		t.Fatalf("decode status: %v", err)
	}
	stResp.Body.Close()
	if st.ProxySubnet != "192.168.101.0/24" {
		t.Fatalf("expected proxy_subnet=192.168.101.0/24, got %q", st.ProxySubnet)
	}
	if !st.TunModeEnabled {
		t.Fatalf("expected default tun_mode_enabled=true")
	}

	// 3. POST /api/roaming-service/toggle
	tgResp, err := http.Post(wp.URL()+"/api/roaming-service/toggle", "application/json", strings.NewReader(`{"enabled":false}`))
	if err != nil {
		t.Fatalf("POST /api/roaming-service/toggle failed: %v", err)
	}
	var tgBody struct {
		OK     bool                `json:"ok"`
		Status RoamingTunnelStatus `json:"status"`
	}
	if err := json.NewDecoder(tgResp.Body).Decode(&tgBody); err != nil {
		tgResp.Body.Close()
		t.Fatalf("decode toggle response: %v", err)
	}
	tgResp.Body.Close()
	if !tgBody.OK || tgBody.Status.TunModeEnabled {
		t.Fatalf("expected toggle false to succeed, got %+v", tgBody)
	}
}

func TestRoamingServiceInstalledSurvivesTransientIPCTimeout(t *testing.T) {
	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()

	tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
	tm.hasWintunFn = func(string) bool { return true }
	// Simulate CairnRoamingSvc registered in Windows SCM, while HTTP 127.0.0.1:18089 momentarily times out
	// during hotspot -> ethernet -> Wi-Fi network switch.
	tm.svcInstalledFn = func() bool { return true }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, context.DeadlineExceeded
	}

	st := tm.Status()
	if !st.ServiceInstalled {
		t.Fatalf("expected ServiceInstalled=true even when IPC times out, got false")
	}
	if st.ServiceRunning {
		t.Fatalf("expected ServiceRunning=false when IPC times out, got true")
	}
	if !strings.Contains(st.ServiceStatusText, "已安装") || strings.Contains(st.ServiceStatusText, "未安装") {
		t.Fatalf("installed service must never report 未安装 on transient IPC timeout, got %q", st.ServiceStatusText)
	}

	// Verify RDP diagnose also treats installed-but-reconnecting service as warn, not uninstalled.
	rdpRes, err := DiagnoseRDPWithDeps(
		context.Background(),
		"192.168.101.116",
		3389,
		RoamingStatus{State: RoamingStateRoamingExposed},
		st,
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, context.DeadlineExceeded
		},
	)
	if err != nil {
		t.Fatalf("DiagnoseRDPWithDeps error: %v", err)
	}
	if rdpRes.Checks[1].Status != "warn" || !strings.Contains(rdpRes.Checks[1].Detail, "无需重复安装") {
		t.Fatalf("expected warn with 无需重复安装, got %+v", rdpRes.Checks[1])
	}

	// When SCM confirms not installed and IPC unreachable -> ServiceInstalled=false
	tm.svcInstalledFn = func() bool { return false }
	stUninstalled := tm.Status()
	if stUninstalled.ServiceInstalled || stUninstalled.ServiceRunning {
		t.Fatalf("expected ServiceInstalled=false ServiceRunning=false, got %+v", stUninstalled)
	}
}

func TestDetectEasyTierTunVirtualIPMatchesCustomDevName(t *testing.T) {
	if len(easyTierTunDevName) == 0 || len(easyTierTunDevName) > 15 {
		t.Fatalf("easyTierTunDevName %q must be 1..15 bytes (IFNAMSIZ safe), got %d", easyTierTunDevName, len(easyTierTunDevName))
	}
	for _, r := range easyTierTunDevName {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			t.Fatalf("easyTierTunDevName %q must be pure alphanumeric, found %q", easyTierTunDevName, r)
		}
	}
	for _, matchName := range []string{
		"CairnGateway",
		"cairngateway",
		"CairnTunnel0",
		"成蹊AI虚拟网关",
		"EasyTier",
		"Wintun Userspace Tunnel",
		"et_6_euyn",
		"et-0",
	} {
		if !isEasyTierTunInterfaceName(matchName) {
			t.Fatalf("expected isEasyTierTunInterfaceName(%q)=true", matchName)
		}
	}
	for _, nonMatch := range []string{"", "WLAN", "以太网", "Ethernet", "vEthernet (WSL)"} {
		if isEasyTierTunInterfaceName(nonMatch) {
			t.Fatalf("expected isEasyTierTunInterfaceName(%q)=false", nonMatch)
		}
	}

	// 1. Custom adapter name matched even when routerMeshIP is empty
	snaps := []tunIfaceSnapshot{
		{Name: "WLAN", Addrs: []string{"192.168.1.50"}},
		{Name: "CairnGateway", Addrs: []string{"10.144.144.9"}},
	}
	if got := detectEasyTierTunVirtualIPFromSnapshots("", "", snaps); got != "10.144.144.9" {
		t.Fatalf("expected 10.144.144.9 for CairnGateway, got %q", got)
	}

	// 2. Chinese adapter name also matched
	snapsCN := []tunIfaceSnapshot{
		{Name: "以太网", Addrs: []string{"192.168.101.20"}},
		{Name: "成蹊AI虚拟网关", Addrs: []string{"10.144.144.12"}},
	}
	if got := detectEasyTierTunVirtualIPFromSnapshots("", "", snapsCN); got != "10.144.144.12" {
		t.Fatalf("expected 10.144.144.12 for 成蹊AI虚拟网关, got %q", got)
	}

	// 3. RouterMeshIP /24 prefix match still works and skips routerMeshIP itself
	snapsMesh := []tunIfaceSnapshot{
		{Name: "CairnGateway", Addrs: []string{"10.144.144.1", "10.144.144.23"}},
	}
	if got := detectEasyTierTunVirtualIPFromSnapshots("10.144.144.1", "", snapsMesh); got != "10.144.144.23" {
		t.Fatalf("expected 10.144.144.23, got %q", got)
	}
}

func TestRoamingServiceReloadSelfAuthAndCallback(t *testing.T) {
	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "roaming_svc_token")
	fakeBin := filepath.Join(tmpDir, easyTierBinaryName)
	if err := os.WriteFile(fakeBin, minimalValidPEBytes([]byte("fake-bin")), 0755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierPacketDLLName), []byte("fake-pkt"), 0644); err != nil {
		t.Fatalf("write fake Packet.dll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, easyTierWintunDLLName), []byte("fake-wintun"), 0644); err != nil {
		t.Fatalf("write fake wintun.dll: %v", err)
	}

	srv := NewRoamingServiceServer("127.0.0.1:0", tokenPath)
	srv.allowedBinDirs = []string{tmpDir}
	srv.reloadDelay = 25 * time.Millisecond

	var tunStopped atomic.Bool
	srv.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		go func() {
			<-ctx.Done()
			tunStopped.Store(true)
		}()
		return nil, newLimitedBuffer(1024), nil
	}

	exitCh := make(chan int, 1)
	srv.reloadExitFn = func(code int) {
		exitCh <- code
	}

	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start() failed: %v", err)
	}
	defer srv.Stop()

	baseURL := "http://" + srv.Addr()
	httpClient := &http.Client{Timeout: 3 * time.Second}

	// 1. Missing or invalid token -> 401
	reqNoAuth, _ := http.NewRequest(http.MethodPost, baseURL+"/svc/reload-self", nil)
	respNoAuth, err := httpClient.Do(reqNoAuth)
	if err != nil {
		t.Fatalf("reload-self no-auth request error: %v", err)
	}
	respNoAuth.Body.Close()
	if respNoAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reload-self without token: want 401, got %d", respNoAuth.StatusCode)
	}

	reqBadAuth, _ := http.NewRequest(http.MethodPost, baseURL+"/svc/reload-self", nil)
	reqBadAuth.Header.Set("Authorization", "Bearer wrong-token")
	respBadAuth, err := httpClient.Do(reqBadAuth)
	if err != nil {
		t.Fatalf("reload-self bad-auth request error: %v", err)
	}
	respBadAuth.Body.Close()
	if respBadAuth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reload-self with bad token: want 401, got %d", respBadAuth.StatusCode)
	}

	// 2. Wrong HTTP method with valid token -> 405
	reqGet, _ := http.NewRequest(http.MethodGet, baseURL+"/svc/reload-self", nil)
	reqGet.Header.Set("Authorization", "Bearer "+srv.Token())
	respGet, err := httpClient.Do(reqGet)
	if err != nil {
		t.Fatalf("reload-self GET request error: %v", err)
	}
	respGet.Body.Close()
	if respGet.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("reload-self GET: want 405, got %d", respGet.StatusCode)
	}

	// 3. Start a managed TUN process, then trigger ReloadSelf via client -> 200 OK, stops TUN, invokes exit(1)
	client := NewRoamingServiceClient(baseURL, tokenPath)
	ctx := context.Background()
	if _, err := client.StartTun(ctx, RoamingSvcStartTunReq{
		BinPath:     fakeBin,
		NetworkName: "cairn-reload-test",
	}); err != nil {
		t.Fatalf("StartTun failed: %v", err)
	}

	if err := client.ReloadSelf(ctx); err != nil {
		t.Fatalf("ReloadSelf failed: %v", err)
	}

	select {
	case code := <-exitCh:
		if code != 1 {
			t.Fatalf("expected reload exit code 1 (to trigger SCM restart), got %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for reloadExitFn to be invoked")
	}

	if !tunStopped.Load() {
		t.Fatalf("expected managed TUN child process to be stopped before reload exit")
	}
}

func TestRoamingTunnelWaitsForServiceReadyInsteadOfDegrading(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-corp",
			NetworkSecret: "corp-secret",
			RouterMeshIP:  "10.144.144.1",
			Peers:         []string{"tcp://public.easytier.top:11010"},
		},
	}

	tm := NewRoamingTunnelManager(true, 18080, nil)
	defer tm.Stop()

	tm.svcReadyWaitTimeout = 1 * time.Second
	tm.svcReadyPollInterval = 25 * time.Millisecond

	var statusCalls atomic.Int32
	var startTunCalls atomic.Int32
	var noTunCalls atomic.Int32
	var svcTunActive atomic.Bool

	tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
	tm.hasWintunFn = func(string) bool { return true }
	tm.svcInstalledFn = func() bool { return true }
	tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
		return RoamingServiceSCMStatus{Installed: true, State: "running", BinaryMatches: true}
	}
	tm.pickForwardPortFn = func() (int, error) { return 19501, nil }
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 10 }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		n := statusCalls.Add(1)
		// First 2 probes simulate SCM 1s restart window after self-update
		if n <= 2 {
			return RoamingSvcStatusResp{}, context.DeadlineExceeded
		}
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: svcTunActive.Load(), TunVirtualIP: "10.144.144.12"}, nil
	}
	tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
		startTunCalls.Add(1)
		svcTunActive.Store(true)
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, TunVirtualIP: "10.144.144.12", RouterMeshIP: req.RouterMeshIP}, nil
	}
	tm.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		svcTunActive.Store(false)
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
	}
	tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		noTunCalls.Add(1)
		return nil, newLimitedBuffer(1024), nil
	}

	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if tm.Status().Mode == RoamingTunnelModeEasyTierTun {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	st := tm.Status()
	if st.Mode != RoamingTunnelModeEasyTierTun {
		t.Fatalf("expected TUN mode %q after transient service offline, got %q (fallbackErr=%q)", RoamingTunnelModeEasyTierTun, st.Mode, st.TunFallbackError)
	}
	if !st.TunActive || st.TunDegraded {
		t.Fatalf("expected TunActive=true and TunDegraded=false, got %+v", st)
	}
	if startTunCalls.Load() != 1 || noTunCalls.Load() != 0 {
		t.Fatalf("must NOT degrade to --no-tun during short SCM restart window: startTunCalls=%d noTunCalls=%d", startTunCalls.Load(), noTunCalls.Load())
	}
	if statusCalls.Load() < 3 {
		t.Fatalf("expected at least 3 service status polls, got %d", statusCalls.Load())
	}
}

func TestRoamingTunnelAutoUpgradesFromDegradedNoTunToTun(t *testing.T) {
	prof := &RoamingHomeProfile{
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:       true,
			NetworkName:   "cairn-corp",
			NetworkSecret: "corp-secret",
			RouterMeshIP:  "10.144.144.1",
			Peers:         []string{"tcp://public.easytier.top:11010"},
		},
	}

	t.Run("UpgradesSmoothlyWhenServiceRecovers", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		tm.svcReadyWaitTimeout = 80 * time.Millisecond
		tm.svcReadyPollInterval = 20 * time.Millisecond
		tm.tunUpgradePollInterval = 60 * time.Millisecond
		tm.tunUpgradeBaseBackoff = 50 * time.Millisecond
		tm.tunUpgradeCheckCooldown = 20 * time.Millisecond

		var svcOnline atomic.Bool
		var svcTunActive atomic.Bool
		var startTunCalls atomic.Int32
		var noTunCalls atomic.Int32
		var noTunCancelled atomic.Bool

		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19502, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 11 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			if !svcOnline.Load() {
				return RoamingSvcStatusResp{}, context.DeadlineExceeded
			}
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: svcTunActive.Load(), TunVirtualIP: "10.144.144.22"}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			startTunCalls.Add(1)
			svcTunActive.Store(true)
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, TunVirtualIP: "10.144.144.22", RouterMeshIP: req.RouterMeshIP}, nil
		}
		tm.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			svcTunActive.Store(false)
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			noTunCalls.Add(1)
			go func() {
				<-ctx.Done()
				noTunCancelled.Store(true)
			}()
			return nil, newLimitedBuffer(1024), nil
		}

		// 1. Service is offline longer than wait timeout -> falls back to --no-tun degraded state
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if tm.Status().Mode == RoamingTunnelModeTunnel {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		stDegraded := tm.Status()
		if stDegraded.Mode != RoamingTunnelModeTunnel || stDegraded.TunActive || !stDegraded.TunDegraded {
			t.Fatalf("expected degraded --no-tun state (Mode=tunnel, TunActive=false, TunDegraded=true), got %+v", stDegraded)
		}
		if noTunCalls.Load() != 1 || startTunCalls.Load() != 0 {
			t.Fatalf("expected noTunCalls=1 startTunCalls=0, got %d / %d", noTunCalls.Load(), startTunCalls.Load())
		}

		// 2. CairnRoamingSvc comes back online -> periodic monitor / status refresh must auto-upgrade to TUN
		svcOnline.Store(true)

		upgradeDeadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(upgradeDeadline) {
			stNow := tm.Status()
			if stNow.Mode == RoamingTunnelModeEasyTierTun && stNow.TunActive {
				break
			}
			time.Sleep(30 * time.Millisecond)
		}

		stUpgraded := tm.Status()
		if stUpgraded.Mode != RoamingTunnelModeEasyTierTun || !stUpgraded.TunActive || stUpgraded.TunDegraded {
			t.Fatalf("expected automatic upgrade to full TUN mode, got %+v", stUpgraded)
		}
		if startTunCalls.Load() != 1 {
			t.Fatalf("expected startTunCalls=1 after upgrade, got %d", startTunCalls.Load())
		}
		if !noTunCancelled.Load() {
			t.Fatalf("expected degraded --no-tun child process to be stopped on TUN upgrade")
		}
	})

	t.Run("BackoffPreventsThrashingOnStartTunFailure", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		tm.svcReadyWaitTimeout = 40 * time.Millisecond
		tm.svcReadyPollInterval = 15 * time.Millisecond
		tm.tunUpgradePollInterval = 40 * time.Millisecond
		tm.tunUpgradeBaseBackoff = 5 * time.Second
		tm.tunUpgradeCheckCooldown = 20 * time.Millisecond

		var startTunCalls atomic.Int32
		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return true }
		tm.pickForwardPortFn = func() (int, error) { return 19503, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 12 }
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: false}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			startTunCalls.Add(1)
			return RoamingSvcStatusResp{OK: false, Running: true, LastError: "wintun driver busy"}, nil
		}
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return nil, newLimitedBuffer(1024), nil
		}

		// Initial start fails TUN -> falls back to --no-tun (1st startTun call)
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
		time.Sleep(250 * time.Millisecond)

		// Trigger multiple status refreshes & state updates within backoff window
		for i := 0; i < 5; i++ {
			_ = tm.Status()
			time.Sleep(30 * time.Millisecond)
		}
		// At most 2 calls total (1 initial + 1 upgrade attempt before 5s backoff kicks in)
		if got := startTunCalls.Load(); got > 2 {
			t.Fatalf("expected exponential backoff to prevent TUN upgrade thrashing (<=2 calls), got %d", got)
		}
	})
}

func TestRoamingStatusAndWebPanelDistinguishFullTunVsDegradedNoTun(t *testing.T) {
	// 1. Backend mode labels clearly separate full TUN vs degraded --no-tun
	fullLabel := modeLabelForRoamingTunnel(RoamingTunnelModeEasyTierTun, true, false, true)
	degradedLabel := modeLabelForRoamingTunnel(RoamingTunnelModeTunnel, true, false, true)
	if !strings.Contains(fullLabel, "原 IP") {
		t.Fatalf("full TUN mode label should mention 原 IP, got %q", fullLabel)
	}
	if !strings.Contains(degradedLabel, "仅后台隧道已通") || !strings.Contains(degradedLabel, "暂不可用") {
		t.Fatalf("degraded --no-tun mode label must clearly indicate degraded status, got %q", degradedLabel)
	}

	// 2. Frontend renderRoaming script distinguishes full TUN (green ok) vs degraded --no-tun (warn)
	for _, want := range []string{
		`st.tun_active || st.mode === 'easytier_tun'`,
		`setPill(pill, '漫游隧道已通', 'ok')`,
		`支持原 IP / 远程桌面`,
		`setPill(pill, '仅后台隧道已通', 'warn')`,
		`原 IP 透传 / 远程桌面暂不可用`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Fatalf("webpanel_script_core.go missing required white-box TUN/degraded distinction %q", want)
		}
	}
}
