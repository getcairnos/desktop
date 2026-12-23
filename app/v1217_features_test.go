package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRoamingTunnelSCMStateSmartBranching(t *testing.T) {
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

	t.Run("StoppedServiceFallsBackImmediatelyWithout4sStall", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		tm.svcReadyWaitTimeout = 4 * time.Second
		tm.svcReadyPollInterval = 200 * time.Millisecond
		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return true }
		tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
			return RoamingServiceSCMStatus{
				Installed:     true,
				State:         "stopped",
				StartType:     "auto",
				BinaryPath:    `C:\fake\CairnHelper.exe`,
				BinaryMatches: true,
			}
		}
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{}, context.DeadlineExceeded
		}
		tm.pickForwardPortFn = func() (int, error) { return 19601, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 10 }
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return nil, newLimitedBuffer(1024), nil
		}

		start := time.Now()
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
		elapsed := time.Since(start)
		if elapsed > 1*time.Second {
			t.Fatalf("STOPPED service must fall back immediately without stalling 4s, took %v", elapsed)
		}

		st := tm.Status()
		if st.ServiceSCMState != "stopped" || !st.ServiceNeedsRepair {
			t.Fatalf("expected ServiceSCMState=stopped and ServiceNeedsRepair=true, got %+v", st)
		}
		if !strings.Contains(st.TunFallbackError, "未运行") {
			t.Fatalf("expected clear stopped fallback reason, got %q", st.TunFallbackError)
		}
	})

	t.Run("BinaryPathMismatchFallsBackImmediatelyWithRepairHint", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		tm.svcReadyWaitTimeout = 4 * time.Second
		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return true }
		tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
			return RoamingServiceSCMStatus{
				Installed:     true,
				State:         "stopped",
				BinaryPath:    `D:\OldDir\CairnHelper.exe`,
				BinaryMatches: false,
			}
		}
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			return RoamingSvcStatusResp{}, context.DeadlineExceeded
		}
		tm.pickForwardPortFn = func() (int, error) { return 19602, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 10 }
		tm.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
			return nil, newLimitedBuffer(1024), nil
		}

		start := time.Now()
		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
		if elapsed := time.Since(start); elapsed > 1*time.Second {
			t.Fatalf("path mismatch must fall back immediately, took %v", elapsed)
		}

		st := tm.Status()
		if !st.ServicePathMismatch || !st.ServiceNeedsRepair {
			t.Fatalf("expected ServicePathMismatch=true and ServiceNeedsRepair=true, got %+v", st)
		}
		if !strings.Contains(st.TunFallbackError, "路径与当前程序不一致") {
			t.Fatalf("expected path mismatch reason, got %q", st.TunFallbackError)
		}
	})

	t.Run("StartPendingWaitsAndConnectsTun", func(t *testing.T) {
		tm := NewRoamingTunnelManager(true, 18080, nil)
		defer tm.Stop()

		tm.svcReadyWaitTimeout = 800 * time.Millisecond
		tm.svcReadyPollInterval = 25 * time.Millisecond
		tm.findBinaryFn = func() string { return `C:\fake\easytier-core.exe` }
		tm.hasWintunFn = func(string) bool { return true }
		tm.svcInstalledFn = func() bool { return true }
		tm.svcSCMStatusFn = func() RoamingServiceSCMStatus {
			return RoamingServiceSCMStatus{
				Installed:     true,
				State:         "start_pending",
				BinaryPath:    `C:\fake\CairnHelper.exe`,
				BinaryMatches: true,
			}
		}
		var calls atomic.Int32
		var tunActive atomic.Bool
		tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
			if calls.Add(1) <= 2 {
				return RoamingSvcStatusResp{}, context.DeadlineExceeded
			}
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: tunActive.Load()}, nil
		}
		tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
			tunActive.Store(true)
			return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true, RouterMeshIP: req.RouterMeshIP}, nil
		}
		tm.pickForwardPortFn = func() (int, error) { return 19603, nil }
		tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return true, 10 }

		tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, prof)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if tm.Status().Mode == RoamingTunnelModeEasyTierTun {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if st := tm.Status(); st.Mode != RoamingTunnelModeEasyTierTun || !st.TunActive {
			t.Fatalf("expected START_PENDING to wait and enter full TUN, got %+v", st)
		}
	})
}

func TestRoamingServiceStartListenRetryAndTokenSafety(t *testing.T) {
	// 1. Port temporarily occupied -> retries and binds cleanly
	occLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	addr := occLn.Addr().String()
	go func() {
		time.Sleep(90 * time.Millisecond)
		_ = occLn.Close()
	}()

	tmpDir := t.TempDir()
	tokPath := filepath.Join(tmpDir, "roaming_svc_token")
	srv := NewRoamingServiceServer(addr, tokPath)
	srv.listenRetryAttempts = 10
	srv.listenRetryDelay = 30 * time.Millisecond

	if err := srv.Start(); err != nil {
		t.Fatalf("expected Start() to succeed after port release retry, got: %v", err)
	}
	defer srv.Stop()

	// 2. Port stays occupied -> Start() fails and MUST NOT overwrite existing valid token file
	occLn2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port 2: %v", err)
	}
	defer occLn2.Close()

	tokPath2 := filepath.Join(tmpDir, "existing_token")
	if err := os.WriteFile(tokPath2, []byte("original-valid-token\n"), 0644); err != nil {
		t.Fatalf("write original token: %v", err)
	}
	srv2 := NewRoamingServiceServer(occLn2.Addr().String(), tokPath2)
	srv2.listenRetryAttempts = 2
	srv2.listenRetryDelay = 15 * time.Millisecond
	if err := srv2.Start(); err == nil {
		srv2.Stop()
		t.Fatalf("expected Start() to fail when port remains occupied")
	}
	gotTok, err := os.ReadFile(tokPath2)
	if err != nil {
		t.Fatalf("read token after failed start: %v", err)
	}
	if strings.TrimSpace(string(gotTok)) != "original-valid-token" {
		t.Fatalf("failed Start() must not clobber existing token; got %q", string(gotTok))
	}
}

func TestSavedRoutersPersistenceSwitchDeleteAndClearStalePairError(t *testing.T) {
	tmpDir := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmpDir, "helper_settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	app.savedRouters = nil
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.procCatalog.cachePath = filepath.Join(tmpDir, "ai_process_catalog.json")
	app.roaming.networkSnapFn = func() ([]string, []string) { return []string{"172.20.10.1"}, nil }
	app.roaming.localIPsFn = func() []string { return []string{"172.20.10.5"} }
	app.computeShareUserToggled = true
	app.syncMcpClientsFn = func(mcpURL, token, serverName string) []McpClientSyncResult { return nil }
	defer app.Shutdown()

	// 1. Pair router A & router B
	app.finishPairing(PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-router-a-secret",
		PairedAt:   "2026-12-16T01:00:00Z",
	})
	app.finishPairing(PairingCache{
		RouterIP:   "192.168.50.1",
		RouterPort: 8080,
		McpToken:   "tok-router-b-secret",
		PairedAt:   "2026-12-16T02:00:00Z",
	})

	snap := app.StatusSnapshot()
	if !snap.Paired || !snap.HasCreds {
		t.Fatalf("expected Paired=true and HasCreds=true, got %+v", snap)
	}
	if len(snap.SavedRouters) != 2 {
		t.Fatalf("expected 2 saved routers, got %+v", snap.SavedRouters)
	}
	// Ensure summary JSON never leaks McpToken
	rawSnap, _ := json.Marshal(snap)
	if strings.Contains(string(rawSnap), "tok-router-a-secret") || strings.Contains(string(rawSnap), "tok-router-b-secret") {
		t.Fatalf("StatusSnapshot must never expose raw McpToken in saved_routers")
	}

	// 2. Deleting active router (192.168.50.1:8080) must be rejected
	if _, err := app.DeleteSavedRouter("192.168.50.1:8080"); err == nil {
		t.Fatalf("expected deleting active router to fail")
	}

	// 3. Switch back to router A
	swSnap, err := app.SwitchSavedRouter("192.168.101.1:80")
	if err != nil {
		t.Fatalf("SwitchSavedRouter failed: %v", err)
	}
	if swSnap.RouterIP != "192.168.101.1" || swSnap.RouterPort != 80 {
		t.Fatalf("expected switched router 192.168.101.1:80, got %s:%d", swSnap.RouterIP, swSnap.RouterPort)
	}

	// 4. Now deleting inactive router B succeeds
	rem, err := app.DeleteSavedRouter("192.168.50.1:8080")
	if err != nil {
		t.Fatalf("DeleteSavedRouter inactive failed: %v", err)
	}
	if len(rem) != 1 || rem[0].ID != "192.168.101.1:80" {
		t.Fatalf("unexpected remaining routers: %+v", rem)
	}

	// 5. Stale pairMessage is cleared once bus connects
	app.mu.Lock()
	app.pairMessage = "配对码校验失败 (HTTP 401)"
	app.pairing = false
	app.mu.Unlock()
	app.onBusStateChanged(BusStateConnected, "工具总线在线")
	if got := app.StatusSnapshot().PairMessage; got != "" {
		t.Fatalf("expected stale pair_message to be cleared on BusStateConnected, got %q", got)
	}
}

func TestValidatePrivateLanIPv4AndFetchLanDevicesViaMCP(t *testing.T) {
	validCases := []string{"192.168.101.116", "10.0.0.5", "172.16.10.20", "100.64.1.2"}
	for _, ip := range validCases {
		got, err := ValidatePrivateLanIPv4(ip)
		if err != nil || got != ip {
			t.Fatalf("ValidatePrivateLanIPv4(%q) want %q, got %q err=%v", ip, ip, got, err)
		}
	}
	invalidCases := []string{
		"",
		"8.8.8.8",
		"127.0.0.1",
		"192.168.101.1:3389",
		"192.168.101.1 & calc.exe",
		"192.168.101.1;whoami",
		"192.168.101.1\" /admin",
		"example.com",
	}
	for _, raw := range invalidCases {
		if got, err := ValidatePrivateLanIPv4(raw); err == nil {
			t.Fatalf("ValidatePrivateLanIPv4(%q) should fail, but returned %q", raw, got)
		}
	}

	// Mock router /mcp list_devices JSON-RPC response
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-lan-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inner := `{"ok":true,"count":2,"devices":[{"ip":"192.168.101.120","name":"NAS","online":false},{"ip":"192.168.101.100","name":"OFFICE-PC","online":true}]}`
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result": map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": inner},
				},
			},
		})
	}))
	defer ts.Close()

	devs, err := fetchRouterDevicesViaMCP(context.Background(), ts.URL, "test-lan-tok")
	if err != nil {
		t.Fatalf("fetchRouterDevicesViaMCP failed: %v", err)
	}
	if len(devs) != 2 {
		t.Fatalf("expected 2 devices, got %+v", devs)
	}
	if devs[1].IP != "192.168.101.100" || devs[1].Name != "OFFICE-PC" || !devs[1].Online {
		t.Fatalf("unexpected parsed device: %+v", devs)
	}
}

func TestWebPanelV1217UIElementsAndAPIs(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	app.cachePath = filepath.Join(t.TempDir(), "p.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(raw)

	for _, must := range []string{
		`id="savedRoutersList"`,
		`id="roamingServiceActionRow"`,
		`id="btnInstallRoamingSvc"`,
		`id="popoverLanDevicesCard"`,
		`id="lanDevicesList"`,
		`id="btnRefreshLanDevices"`,
		`/api/routers/switch`,
		`/api/routers/delete`,
		`/api/lan/devices`,
		`/api/tools/launch-rdp`,
		`state.updatePhase === 'ready'`,
		`更新已就绪，正在平滑重启到新版...`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.2.17 panel HTML/JS missing %q", must)
		}
	}
	if strings.Contains(html, `btn.onclick =`) {
		t.Fatalf("btnCheckUpdate must use single addEventListener state machine, never mix btn.onclick")
	}

	// Verify /api/tools/launch-rdp rejects non-private/injection IP
	badResp, err := http.Post(wp.URL()+"/api/tools/launch-rdp", "application/json", strings.NewReader(`{"ip":"8.8.8.8"}`))
	if err != nil {
		t.Fatalf("POST /api/tools/launch-rdp failed: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for public IP RDP launch, got %d", badResp.StatusCode)
	}
}

func TestUnifiedProxySameOriginRewriteAndCSRFProtection(t *testing.T) {
	var gotHost, gotOrigin, gotReferer, gotSecFetch string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotSecFetch = r.Header.Get("Sec-Fetch-Site")
		if r.URL.Path == "/redirect-test" {
			http.Redirect(w, r, "http://"+r.Host+"/dashboard", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	freePort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	tm := NewRoamingTunnelManager(true, freePort, nil)
	if err := tm.Start(); err != nil {
		t.Fatalf("tm.Start() failed: %v", err)
	}
	defer tm.Stop()

	tm.mu.Lock()
	tm.activeMode = RoamingTunnelModeEasyTierTun
	tm.activeTargetURL = upstream.URL
	proxyPort := tm.localProxyPort
	tm.mu.Unlock()

	proxyBase := "http://127.0.0.1:" + strings.TrimPrefix(tm.Status().LocalEntryURL, "http://127.0.0.1:")
	upstreamHost := strings.TrimPrefix(upstream.URL, "http://")
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Same-origin request from local proxy (127.0.0.1:<proxyPort>) -> Origin & Referer rewritten to upstream
	req1, _ := http.NewRequest(http.MethodPost, proxyBase+"/api/login", strings.NewReader(`{}`))
	req1.Header.Set("Origin", proxyBase)
	req1.Header.Set("Referer", proxyBase+"/login")
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("same-origin proxy POST failed: %v", err)
	}
	resp1.Body.Close()
	if gotHost != upstreamHost {
		t.Fatalf("expected upstream Host=%q, got %q", upstreamHost, gotHost)
	}
	if gotOrigin != upstream.URL {
		t.Fatalf("expected rewritten Origin=%q, got %q", upstream.URL, gotOrigin)
	}
	if gotReferer != upstream.URL+"/login" {
		t.Fatalf("expected rewritten Referer=%q, got %q", upstream.URL+"/login", gotReferer)
	}

	// 2. External cross-site Origin (https://evil.com) -> MUST NOT be rewritten (preserves router CSRF block)
	req2, _ := http.NewRequest(http.MethodPost, proxyBase+"/api/login", strings.NewReader(`{}`))
	req2.Header.Set("Origin", "https://evil.com")
	req2.Header.Set("Referer", "https://evil.com/phish")
	req2.Header.Set("Sec-Fetch-Site", "cross-site")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("cross-site proxy POST failed: %v", err)
	}
	resp2.Body.Close()
	if gotOrigin != "https://evil.com" {
		t.Fatalf("malicious Origin must NOT be rewritten; got %q", gotOrigin)
	}
	if gotReferer != "https://evil.com/phish" {
		t.Fatalf("malicious Referer must NOT be rewritten; got %q", gotReferer)
	}
	if gotSecFetch != "cross-site" {
		t.Fatalf("Sec-Fetch-Site must NOT be stripped; got %q", gotSecFetch)
	}

	// 3. Different local port (e.g. 127.0.0.1:9999 != proxyPort) -> MUST NOT be rewritten
	otherLocal := "http://127.0.0.1:9999"
	if proxyPort == 9999 {
		otherLocal = "http://127.0.0.1:9998"
	}
	req3, _ := http.NewRequest(http.MethodPost, proxyBase+"/api/login", strings.NewReader(`{}`))
	req3.Header.Set("Origin", otherLocal)
	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatalf("other-port proxy POST failed: %v", err)
	}
	resp3.Body.Close()
	if gotOrigin != otherLocal {
		t.Fatalf("non-proxy local port Origin must NOT be rewritten; got %q", gotOrigin)
	}

	// 4. Upstream Location redirect pointing to upstream host -> rewritten back to local proxy host
	req4, _ := http.NewRequest(http.MethodGet, proxyBase+"/redirect-test", nil)
	resp4, err := client.Do(req4)
	if err != nil {
		t.Fatalf("redirect proxy GET failed: %v", err)
	}
	resp4.Body.Close()
	if loc := resp4.Header.Get("Location"); loc != proxyBase+"/dashboard" {
		t.Fatalf("expected rewritten Location=%q, got %q", proxyBase+"/dashboard", loc)
	}
}

func TestUnifiedOnlineDevicesCapabilityClassificationAndRDPProbe(t *testing.T) {
	rawDevices := []LanDeviceItem{
		{Name: "OFFICE-PC", IP: "192.168.101.100", Online: true},
		{Name: "Office-Win11", IP: "192.168.101.20", Online: true},
		{Name: "Unknown-IoT-Box", IP: "192.168.101.66", Online: true}, // tests smoltcp synthetic SYN-ACK false-positive immunity
		{Name: "iPhoneXR13", IP: "192.168.101.55", Online: true},
		{Name: "华硕AC86U", IP: "192.168.101.2", Online: true},
		{Name: "Offline-PC", IP: "192.168.101.88", Online: false},
	}
	busClients := []routerBusClientItem{
		{
			ClientID:   "host-office-pc",
			ClientType: "windows",
			ClientName: "成蹊电脑助手 (OFFICE-PC)",
			Online:     true,
		},
		{
			ClientID:   "mobile-pixel9",
			ClientType: "android",
			ClientName: "Pixel 9 移动热点",
			Online:     true,
		},
	}

	// Fake TCP dialer simulating EasyTier TUN smoltcp:
	//   - 192.168.101.20:3389 returns a real RDP X.224 Connection Confirm (03 00 00 0b 06 d0 ...) -> true
	//   - 192.168.101.66:3389 accepts TCP (synthetic SYN-ACK) but sends no X.224 Confirm -> MUST be false!
	var dialCalls atomic.Int32
	fakeDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCalls.Add(1)
		clientConn, serverConn := net.Pipe()
		if addr == "192.168.101.20:3389" {
			go func() {
				defer serverConn.Close()
				var reqBuf [32]byte
				_, _ = serverConn.Read(reqBuf[:])
				_, _ = serverConn.Write([]byte{0x03, 0x00, 0x00, 0x0b, 0x06, 0xd0, 0x00, 0x00, 0x12, 0x34, 0x00})
			}()
			return clientConn, nil
		}
		// Simulate smoltcp synthetic SYN-ACK followed by EOF/RST without X.224 Confirm.
		go func() {
			defer serverConn.Close()
			var reqBuf [32]byte
			_, _ = serverConn.Read(reqBuf[:])
		}()
		return clientConn, nil
	}

	primary, others := classifyAndPartitionOnlineDevices(
		context.Background(),
		rawDevices,
		busClients,
		map[string]bool{"192.168.101.100": true},
		"host-office-pc",
		true,
		fakeDial,
	)

	// Primary should have 3 items: self (OFFICE-PC, first), Office-Win11 (rdp), Pixel 9 (mobile_exit)
	if len(primary) != 3 {
		t.Fatalf("expected 3 primary devices, got %d: %+v", len(primary), primary)
	}
	if !primary[0].IsSelf || primary[0].IP != "192.168.101.100" || !primary[0].IsCairnNode {
		t.Fatalf("expected self Cairn node first in primary, got %+v", primary[0])
	}
	if primary[0].HasRDP || hasCapability(primary[0].Capabilities, DeviceCapRDP) {
		t.Fatalf("self node must NOT be probed or marked with rdp capability: %+v", primary[0])
	}

	var foundWinPC, foundMobileExit bool
	for _, d := range primary {
		if d.IP == "192.168.101.20" {
			foundWinPC = true
			if d.DeviceType != DeviceTypePC || !d.HasRDP || d.Source != DeviceSourceLanRDP || !hasCapability(d.Capabilities, DeviceCapRDP) {
				t.Fatalf("expected Office-Win11 to be classified as lan_rdp pc with rdp cap, got %+v", d)
			}
		}
		if d.Name == "Pixel 9 移动热点" {
			foundMobileExit = true
			if d.DeviceType != DeviceTypeMobile || !d.IsCairnNode || !hasCapability(d.Capabilities, DeviceCapMobileExit) || hasCapability(d.Capabilities, DeviceCapRDP) {
				t.Fatalf("expected mobile_exit node in primary without rdp cap, got %+v", d)
			}
		}
	}
	if !foundWinPC || !foundMobileExit {
		t.Fatalf("missing expected primary nodes: foundWinPC=%v foundMobileExit=%v primary=%+v", foundWinPC, foundMobileExit, primary)
	}

	// Others should have 3 items: Unknown-IoT-Box (synthetic SYN-ACK rejected), iPhoneXR13 (mobile), 华硕AC86U (router)
	if len(others) != 3 {
		t.Fatalf("expected 3 other LAN devices (offline excluded), got %d: %+v", len(others), others)
	}
	for _, o := range others {
		if o.HasRDP || hasCapability(o.Capabilities, DeviceCapRDP) {
			t.Fatalf("other LAN device must not have rdp capability: %+v", o)
		}
		if o.IP == "192.168.101.55" && o.DeviceType != DeviceTypeMobile {
			t.Fatalf("expected iPhoneXR13 device_type=mobile, got %q", o.DeviceType)
		}
		if o.IP == "192.168.101.2" && o.DeviceType != DeviceTypeRouter {
			t.Fatalf("expected 华硕AC86U device_type=router, got %q", o.DeviceType)
		}
	}
	// Mobile & router devices must be skipped before even dialing 3389 (only Office-Win11 and Unknown-IoT-Box dialed = 2)
	if got := dialCalls.Load(); got != 2 {
		t.Fatalf("expected exactly 2 X.224 dials (skipping self, mobile, router), got %d", got)
	}

	// Degraded --no-tun mode (canProbeRDP=false) MUST skip 3389 probing completely
	dialCalls.Store(0)
	primaryNoProbe, othersNoProbe := classifyAndPartitionOnlineDevices(
		context.Background(),
		rawDevices,
		busClients,
		map[string]bool{"192.168.101.116": true},
		"host-i712700",
		false,
		fakeDial,
	)
	if dialCalls.Load() != 0 {
		t.Fatalf("expected 0 TCP 3389 dials when canProbeRDP=false, got %d", dialCalls.Load())
	}
	if len(primaryNoProbe) != 2 || len(othersNoProbe) != 4 {
		t.Fatalf("unexpected partition without 3389 probe: primary=%d others=%d", len(primaryNoProbe), len(othersNoProbe))
	}

	// Frontend HTML/JS capability-driven rendering assertions
	for _, want := range []string{
		`>在线设备<`,
		`id="otherDevicesToggle"`,
		`id="otherDevicesList"`,
		`其他局域网终端`,
		`hasCap(d, 'mobile_exit')`,
		`可共享网络`,
		`hasCap(d, 'rdp')`,
	} {
		if !strings.Contains(panelBodyHTML+panelScriptHTML, want) {
			t.Fatalf("v1.2.20 UI missing capability-driven element %q", want)
		}
	}
}
