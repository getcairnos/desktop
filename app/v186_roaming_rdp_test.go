package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createTestZipWithFiles(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestV186WintunExtractFromZipRootSubdirArchAndMZValidation(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. Subdirectory + case-insensitive basename with valid MZ header
	subZipPath := filepath.Join(tmpDir, "sub.zip")
	wantSub := []byte("MZ-easytier-subdir-wintun-payload")
	if err := os.WriteFile(subZipPath, createTestZipWithFiles(t, map[string][]byte{
		"easytier-windows-x86_64/Wintun.DLL": wantSub,
	}), 0644); err != nil {
		t.Fatalf("write sub.zip: %v", err)
	}
	destSub := filepath.Join(tmpDir, "out_sub_wintun.dll")
	if err := extractNamedFileFromBundleZip(subZipPath, easyTierWintunDLLName, destSub, 8*1024*1024); err != nil {
		t.Fatalf("extract subdir wintun.dll failed: %v", err)
	}
	gotSub, _ := os.ReadFile(destSub)
	if !bytes.Equal(gotSub, wantSub) {
		t.Fatalf("subdir wintun content mismatch: got %q", string(gotSub))
	}

	// 2. Multi-arch zip prefers amd64 over x86/arm64 on amd64
	multiZipPath := filepath.Join(tmpDir, "multi.zip")
	wantAMD64 := []byte("MZ-amd64-wintun")
	if err := os.WriteFile(multiZipPath, createTestZipWithFiles(t, map[string][]byte{
		"wintun/bin/x86/wintun.dll":   []byte("MZ-x86-wintun"),
		"wintun/bin/amd64/wintun.dll": wantAMD64,
		"wintun/bin/arm64/wintun.dll": []byte("MZ-arm64-wintun"),
	}), 0644); err != nil {
		t.Fatalf("write multi.zip: %v", err)
	}
	destMulti := filepath.Join(tmpDir, "out_multi_wintun.dll")
	if err := extractNamedFileFromBundleZip(multiZipPath, easyTierWintunDLLName, destMulti, 8*1024*1024); err != nil {
		t.Fatalf("extract multi-arch wintun.dll failed: %v", err)
	}
	gotMulti, _ := os.ReadFile(destMulti)
	if !bytes.Equal(gotMulti, wantAMD64) {
		t.Fatalf("expected amd64 wintun.dll, got %q", string(gotMulti))
	}

	// 3. HTML poison payload inside zip is rejected by MZ PE check and cleaned up
	poisonZipPath := filepath.Join(tmpDir, "poison.zip")
	if err := os.WriteFile(poisonZipPath, createTestZipWithFiles(t, map[string][]byte{
		"wintun.dll": []byte("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>"),
	}), 0644); err != nil {
		t.Fatalf("write poison.zip: %v", err)
	}
	destPoison := filepath.Join(tmpDir, "out_poison_wintun.dll")
	if err := extractNamedFileFromBundleZip(poisonZipPath, easyTierWintunDLLName, destPoison, 8*1024*1024); err == nil {
		t.Fatalf("expected MZ PE validation error for HTML poison wintun.dll")
	}
	if _, statErr := os.Stat(destPoison); !os.IsNotExist(statErr) {
		t.Fatalf("poisoned wintun.dll must not be left on disk")
	}
}

func TestV186DownloadWintunDLLMirrorFallbackAndHTMLRejection(t *testing.T) {
	tmpDir := t.TempDir()
	wantDLL := []byte("MZ-official-mirror-wintun-v2.6.4")
	mirrorZip := createTestZipWithFiles(t, map[string][]byte{
		"easytier-windows-x86_64/wintun.dll": wantDLL,
	})

	// Router returns poisoned HTML 200 for direct wintun.dll and 404 for bundle zip.
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/client-downloads/wintun.dll" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>router portal error page</body></html>"))
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	// Upstream mirror serves valid EasyTier Windows zip containing wintun.dll.
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(mirrorZip)
	}))
	defer mirrorSrv.Close()

	destPath, err := downloadWintunDLLToDir(
		context.Background(),
		routerSrv.Client(),
		routerSrv.URL,
		"tok-test",
		tmpDir,
		"http://127.0.0.1:1/unreachable.zip",
		mirrorSrv.URL+"/easytier-windows-x86_64-v2.6.4.zip",
	)
	if err != nil {
		t.Fatalf("expected mirror fallback to succeed, got: %v", err)
	}
	got, err := os.ReadFile(destPath)
	if err != nil {
		t.Fatalf("read backfilled wintun.dll: %v", err)
	}
	if !bytes.Equal(got, wantDLL) {
		t.Fatalf("backfilled wintun.dll content mismatch: got %q", string(got))
	}
}

func TestV186NoTunLoopbackSocks5ConfigAndArgs(t *testing.T) {
	cfgPath, err := writeEasyTierLoopbackSocks5Config(19888)
	if err != nil {
		t.Fatalf("writeEasyTierLoopbackSocks5Config failed: %v", err)
	}
	defer os.Remove(cfgPath)

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read socks5 toml: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, `socks5_proxy = "socks5://127.0.0.1:19888"`) {
		t.Fatalf("expected strict loopback socks5_proxy in TOML, got: %q", content)
	}
	if strings.Contains(content, "0.0.0.0") || strings.Contains(content, "secret") {
		t.Fatalf("socks5 TOML must never bind 0.0.0.0 or contain secrets: %q", content)
	}

	args := buildEasyTierNoTunArgsWithSocks5(EasyTierRoamingConfig{
		Enabled:      true,
		NetworkName:  "cairn-v186",
		RouterMeshIP: "10.144.144.20",
		Peers:        []string{"tcp://easytier.weiai.org.cn:11010"},
	}, "192.168.101.1", 19001, 80, cfgPath)
	if len(args) < 4 || args[0] != "--no-tun" || args[len(args)-2] != "-c" || args[len(args)-1] != cfgPath {
		t.Fatalf("unexpected args with socks5 config: %v", args)
	}
}

func startMockSocks5Server(t *testing.T, redirectToAddr string) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock socks5: %v", err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				// 1. Greeting
				var g [3]byte
				if _, err := io.ReadFull(conn, g[:]); err != nil || g[0] != 0x05 {
					return
				}
				_, _ = conn.Write([]byte{0x05, 0x00})
				// 2. CONNECT IPv4 request (10 bytes)
				var req [10]byte
				if _, err := io.ReadFull(conn, req[:]); err != nil || req[0] != 0x05 || req[1] != 0x01 || req[3] != 0x01 {
					return
				}
				_ = binary.BigEndian.Uint16(req[8:10])
				// Dial local echo backend
				up, err := net.DialTimeout("tcp", redirectToAddr, 2*time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestV186RDPSocks5BridgeEndToEndAndIdleReclaim(t *testing.T) {
	// 1. Strict RFC1918 validation
	validCases := []string{"192.168.101.50", "10.0.0.8:3390", "172.16.5.9"}
	for _, tc := range validCases {
		if _, _, err := ValidateStrictRFC1918RDPTarget(tc); err != nil {
			t.Fatalf("expected RFC1918 target %q to pass, got: %v", tc, err)
		}
	}
	invalidCases := []string{"127.0.0.1", "8.8.8.8", "169.254.1.2", "100.64.0.1", "OFFICE-PC", "192.168.1.1;calc", "172.32.0.1"}
	for _, tc := range invalidCases {
		if _, _, err := ValidateStrictRFC1918RDPTarget(tc); err == nil {
			t.Fatalf("expected non-RFC1918/unsafe target %q to be rejected", tc)
		}
	}

	// 2. Start echo server + mock SOCKS5 server
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	socks5Addr, stopSocks5 := startMockSocks5Server(t, echoLn.Addr().String())
	defer stopSocks5()

	mgr := NewRDPSocks5BridgeManager()
	mgr.idleTimeout = 150 * time.Millisecond
	defer mgr.CloseAll()

	localAddr, err := mgr.EnsureBridge(socks5Addr, "192.168.101.88:3389")
	if err != nil {
		t.Fatalf("EnsureBridge failed: %v", err)
	}
	if !strings.HasPrefix(localAddr, "127.0.0.1:") {
		t.Fatalf("expected 127.0.0.1 loopback bridge, got %q", localAddr)
	}
	if mgr.ActiveBridgeCount() != 1 {
		t.Fatalf("expected 1 active bridge, got %d", mgr.ActiveBridgeCount())
	}

	// Reuse same bridge
	localAddr2, err := mgr.EnsureBridge(socks5Addr, "192.168.101.88")
	if err != nil || localAddr2 != localAddr {
		t.Fatalf("expected bridge reuse %q, got %q (err=%v)", localAddr, localAddr2, err)
	}

	// Bidirectional data transfer through bridge -> mock SOCKS5 -> echo server
	clientConn, err := net.DialTimeout("tcp", localAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial bridge failed: %v", err)
	}
	payload := []byte("CairnRDP-Bridge-Test-Payload-v186")
	if _, err := clientConn.Write(payload); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	resp := make([]byte, len(payload))
	if _, err := io.ReadFull(clientConn, resp); err != nil {
		t.Fatalf("read echoed payload: %v", err)
	}
	if !bytes.Equal(resp, payload) {
		t.Fatalf("echo mismatch: want %q got %q", string(payload), string(resp))
	}
	_ = clientConn.Close()

	// Wait for idle timeout auto-reclaim
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.ActiveBridgeCount() == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if mgr.ActiveBridgeCount() != 0 {
		t.Fatalf("expected bridge to be auto-reclaimed after idle timeout, still %d", mgr.ActiveBridgeCount())
	}
}

func TestV186HandleToolsRDPBridgedVsNative(t *testing.T) {
	origLaunch := launchRDPCmdFn
	origRoamingLaunch := launchRoamingRDPCmdFn
	defer func() {
		launchRDPCmdFn = origLaunch
		launchRoamingRDPCmdFn = origRoamingLaunch
	}()

	var launchedTarget string
	var launchedRoamingTarget string
	launchRDPCmdFn = func(target string) error {
		launchedTarget = target
		return nil
	}
	launchRoamingRDPCmdFn = func(target string) error {
		launchedRoamingTarget = target
		return nil
	}

	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	// 1. Direct LAN (no active --no-tun tunnel) -> native mstsc /v:192.168.101.50
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/tools/rdp", strings.NewReader(`{"target":"192.168.101.50"}`))
	rec1 := httptest.NewRecorder()
	wp.handleToolsRDP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 on direct LAN RDP, got %d: %s", rec1.Code, rec1.Body.String())
	}
	if launchedTarget != "192.168.101.50" || launchedRoamingTarget != "" {
		t.Fatalf("expected native target 192.168.101.50 (no roaming profile), got native=%q roaming=%q", launchedTarget, launchedRoamingTarget)
	}

	// 2. Simulate connected --no-tun roaming mode with loopback SOCKS5 port -> bridged 127.0.0.1:<ephemeral> with roaming profile
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.tunnelRunning = true
	app.roamingTunnel.tunnelConnected = true
	app.roamingTunnel.tunActive = false
	app.roamingTunnel.activeMode = RoamingTunnelModeTunnel
	app.roamingTunnel.tunnelSocks5Port = 19890
	app.roamingTunnel.mu.Unlock()

	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/tools/rdp", strings.NewReader(`{"target":"192.168.101.50"}`))
	rec2 := httptest.NewRecorder()
	wp.handleToolsRDP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on bridged RDP, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var body2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatalf("decode bridged RDP response: %v", err)
	}
	if bridged, _ := body2["bridged"].(bool); !bridged {
		t.Fatalf("expected bridged=true in --no-tun mode, got %+v", body2)
	}
	if !strings.HasPrefix(launchedRoamingTarget, "127.0.0.1:") {
		t.Fatalf("expected roaming mstsc launched against 127.0.0.1:<ephemeral>, got %q", launchedRoamingTarget)
	}

	// 3. Simulate full TUN roaming mode -> direct target with roaming low-bandwidth profile
	launchedRoamingTarget = ""
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.tunActive = true
	app.roamingTunnel.activeMode = RoamingTunnelModeEasyTierTun
	app.roamingTunnel.tunnelSocks5Port = 0
	app.roamingTunnel.mu.Unlock()

	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/tools/rdp", strings.NewReader(`{"target":"192.168.101.50"}`))
	rec3 := httptest.NewRecorder()
	wp.handleToolsRDP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 on full TUN roaming RDP, got %d: %s", rec3.Code, rec3.Body.String())
	}
	if launchedRoamingTarget != "192.168.101.50" {
		t.Fatalf("expected full TUN roaming RDP profile for 192.168.101.50, got %q", launchedRoamingTarget)
	}

	// 4. Stopping tunnel must close all RDP bridges
	app.roamingTunnel.stopEasyTierTunnel()
	if app.rdpBridge.ActiveBridgeCount() != 0 {
		t.Fatalf("expected RDP bridges closed on tunnel stop, got %d", app.rdpBridge.ActiveBridgeCount())
	}
}

func TestV186UpgradeToFullTunnelAndUACCancel(t *testing.T) {
	origInstall := installRoamingServiceElevatedFn
	defer func() { installRoamingServiceElevatedFn = origInstall }()

	tmpDir := t.TempDir()
	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	binPath := filepath.Join(binDir, easyTierBinaryName)
	_ = os.WriteFile(binPath, []byte("MZ-mock-easytier"), 0755)
	_ = os.WriteFile(filepath.Join(binDir, easyTierPacketDLLName), []byte("MZ-mock-packet"), 0644)

	mirrorZip := createTestZipWithFiles(t, map[string][]byte{
		"easytier-windows-x86_64/wintun.dll": []byte("MZ-backfilled-wintun"),
	})
	mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(mirrorZip)
	}))
	defer mirrorSrv.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmpDir, "settings.json")
	defer app.Shutdown()

	app.roamingTunnel.findBinaryFn = func() string { return binPath }
	app.roamingTunnel.installPathFn = func() string { return binPath }
	app.roamingTunnel.downloadBaseURLOvr = "http://127.0.0.1:1"
	app.roamingTunnel.wintunMirrorZipURLs = []string{mirrorSrv.URL + "/et.zip"}
	app.roamingTunnel.svcInstalledFn = func() bool { return false }
	app.roamingTunnel.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, os.ErrNotExist
	}

	// 1. User cancels UAC -> wintun.dll IS backfilled, returns cancelled=true with friendly error
	installRoamingServiceElevatedFn = func() error {
		return ErrRoamingServiceElevationCancelled
	}
	wp := &WebPanelServer{app: app}
	req1 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/upgrade-full-tunnel", nil)
	req1.RemoteAddr = "127.0.0.1:51234"
	rec1 := httptest.NewRecorder()
	wp.handleRoamingUpgradeFullTunnel(rec1, req1)
	if rec1.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on UAC cancel, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var r1 RoamingUpgradeResult
	if err := json.Unmarshal(rec1.Body.Bytes(), &r1); err != nil {
		t.Fatalf("decode r1: %v", err)
	}
	if !r1.Cancelled || !r1.WintunBackfilled {
		t.Fatalf("expected Cancelled=true and WintunBackfilled=true, got %+v", r1)
	}
	if !hasEasyTierWintunDLL(binPath) {
		t.Fatalf("expected wintun.dll to be backfilled alongside easytier-core.exe")
	}

	// 2. User accepts UAC -> succeeds
	installCalled := false
	installRoamingServiceElevatedFn = func() error {
		installCalled = true
		return nil
	}
	app.roamingTunnel.svcInstalledFn = func() bool { return installCalled }
	app.roamingTunnel.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		if installCalled {
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true}, nil
		}
		return RoamingSvcStatusResp{}, os.ErrNotExist
	}

	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/upgrade-full-tunnel", nil)
	req2.RemoteAddr = "127.0.0.1:51235"
	rec2 := httptest.NewRecorder()
	wp.handleRoamingUpgradeFullTunnel(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on full tunnel upgrade, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var r2 RoamingUpgradeResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &r2); err != nil {
		t.Fatalf("decode r2: %v", err)
	}
	if !r2.OK || !installCalled || !r2.TunActive {
		t.Fatalf("expected OK=true, installCalled=true, TunActive=true, got %+v", r2)
	}
}

func TestV186WebPanelUpgradeButtonRendering(t *testing.T) {
	normHTML := strings.ReplaceAll(panelBodyHTML, "\r\n", "\n")
	normJS := strings.ReplaceAll(panelScriptHTML, "\r\n", "\n")
	normCSS := strings.ReplaceAll(panelHeadCSS, "\r\n", "\n")

	for _, mustHTML := range []string{
		`id="roamingUpgradeBar"`,
		`id="btnUpgradeFullTunnel"`,
		`一键开启完整通道`,
	} {
		if !strings.Contains(normHTML, mustHTML) {
			t.Fatalf("panelBodyHTML missing %q", mustHTML)
		}
	}
	for _, mustJS := range []string{
		`/api/roaming/upgrade-full-tunnel`,
		`btnUpgradeFullTunnel`,
		`needFullTunnelUpgrade`,
	} {
		if !strings.Contains(normJS, mustJS) {
			t.Fatalf("panelScriptHTML missing %q", mustJS)
		}
	}
	if !strings.Contains(normCSS, `.roaming-upgrade-bar`) {
		t.Fatalf("panelStyleCSS missing .roaming-upgrade-bar")
	}
}
