package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func encodeTestRoamingInvite(t *testing.T, payload any, withPadding bool) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal invite payload failed: %v", err)
	}
	if withPadding {
		return RoamingInviteScheme + base64.URLEncoding.EncodeToString(b)
	}
	return RoamingInviteScheme + base64.RawURLEncoding.EncodeToString(b)
}

func TestParseRoamingInviteCode(t *testing.T) {
	validPayload := RoamingInvitePayload{
		Version:      1,
		RouterName:   "公司研发部成蹊网关",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     "ab7k-m2pq",
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName:   "cairn-office-mesh",
			NetworkSecret: "sec-invite-9988",
			Peers:         []string{"tcp://public.easytier.top:11010", "udp://relay.example.com:11010"},
			EnableKCP:     true,
		},
	}

	// 1. Valid RawURLEncoding (no padding) with surrounding spaces & uppercase scheme
	rawNoPad := encodeTestRoamingInvite(t, validPayload, false)
	withSpaces := "  CAIRN-ROAM://" + strings.TrimPrefix(rawNoPad, RoamingInviteScheme) + "\r\n "
	got, err := ParseRoamingInviteCode(withSpaces)
	if err != nil {
		t.Fatalf("ParseRoamingInviteCode valid failed: %v", err)
	}
	if got.Version != 1 || got.RouterName != "公司研发部成蹊网关" || got.HomeLanIP != "192.168.101.1" ||
		got.HomePort != 80 || got.PairCode != "AB7K-M2PQ" || got.RouterMeshIP != "10.126.126.1" ||
		got.EasyTier == nil || got.EasyTier.NetworkName != "cairn-office-mesh" ||
		got.EasyTier.NetworkSecret != "sec-invite-9988" || !got.EasyTier.EnableKCP ||
		len(got.EasyTier.Peers) != 2 {
		t.Fatalf("unexpected parsed invite payload: %+v, et=%+v", got, got.EasyTier)
	}

	// 2. Valid standard URLEncoding (with '=' padding)
	rawWithPad := encodeTestRoamingInvite(t, validPayload, true)
	gotPad, err := ParseRoamingInviteCode(rawWithPad)
	if err != nil {
		t.Fatalf("ParseRoamingInviteCode padded failed: %v", err)
	}
	if gotPad.PairCode != "AB7K-M2PQ" || gotPad.EasyTier.NetworkName != "cairn-office-mesh" {
		t.Fatalf("unexpected padded invite payload: %+v", gotPad)
	}

	// 3. Invalid cases: empty, wrong prefix, malformed base64, invalid JSON, missing required fields
	cases := []struct {
		name string
		raw  string
	}{
		{"empty", "   "},
		{"wrong_scheme", "https://example.com/abc"},
		{"empty_body", "cairn-roam://   "},
		{"bad_base64", "cairn-roam://!!!not-base64!!!"},
		{"bad_json", RoamingInviteScheme + base64.RawURLEncoding.EncodeToString([]byte(`{broken`))},
		{"version_zero", encodeTestRoamingInvite(t, map[string]any{"v": 0, "pc": "ABCD-EFGH", "mip": "10.0.0.1", "et": map[string]any{"n": "net"}}, false)},
		{"missing_pair_code", encodeTestRoamingInvite(t, map[string]any{"v": 1, "mip": "10.0.0.1", "et": map[string]any{"n": "net"}}, false)},
		{"missing_mesh_ip", encodeTestRoamingInvite(t, map[string]any{"v": 1, "pc": "ABCD-EFGH", "et": map[string]any{"n": "net"}}, false)},
		{"missing_easytier", encodeTestRoamingInvite(t, map[string]any{"v": 1, "pc": "ABCD-EFGH", "mip": "10.0.0.1"}, false)},
		{"missing_easytier_name", encodeTestRoamingInvite(t, map[string]any{"v": 1, "pc": "ABCD-EFGH", "mip": "10.0.0.1", "et": map[string]any{"n": "  "}}, false)},
		{"legacy_6_digit_pc", encodeTestRoamingInvite(t, map[string]any{"v": 1, "pc": "123456", "mip": "10.0.0.1", "et": map[string]any{"n": "net"}}, false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseRoamingInviteCode(tc.raw); err == nil {
				t.Fatalf("expected error for case %s, got nil", tc.name)
			}
		})
	}
}

func newIsolatedAppForInviteTest(t *testing.T, proxyPort int) (*AppController, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmpDir)

	app := NewAppController("192.168.101.1", 80)
	app.cachePath = filepath.Join(tmpDir, "Cairn", "pairing.json")
	app.settingsPath = filepath.Join(tmpDir, "Cairn", "helper_settings.json")
	app.roaming.cachePath = filepath.Join(tmpDir, "Cairn", "roaming_profile.json")
	app.roaming.networkSnapFn = func() ([]string, []string) { return []string{"192.168.50.1"}, nil }
	app.roamingProxyPort = proxyPort
	app.roamingTunnel.localProxyPort = proxyPort
	app.roamingInviteWaitTimeout = 5 * time.Second
	app.syncMcpClientsFn = func(mcpURL, token, serverName string) []McpClientSyncResult {
		return []McpClientSyncResult{{Applied: true}}
	}
	// Prevent background auto-compute-share scan from touching host tools during test
	app.computeShareUserToggled = true
	return app, tmpDir
}

func TestApplyRoamingInviteCodeEndToEndViaMockEasyTierTunnel(t *testing.T) {
	const (
		meshSecret = "super-secret-roam-key-7788"
		pairCode   = "WXYZ-2345"
		issuedTok  = "sk5_remote_invite_tok_999"
	)

	// Mock remote company router reachable ONLY through the EasyTier --no-tun forwarded port
	var claimedCode atomic.Value
	remoteRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/claim":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if c, ok := body["pair_code"].(string); ok && body["client_type"] == "host" {
				claimedCode.Store(c)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fmt.Sprintf(`{
				"ok": true,
				"mcp_token": "%s",
				"mcp_url": "http://192.168.101.1/mcp",
				"bus_url": "http://192.168.101.1/api/ai-butler/bus"
			}`, issuedTok)))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer remoteRouterSrv.Close()
	remoteRouterPort := remoteRouterSrv.Listener.Addr().(*net.TCPAddr).Port

	// Unreachable local LAN server (immediately closed so 2s probe fails fast)
	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadURL := deadSrv.URL
	deadSrv.Close()

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}

	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	unreachableDirectRC := NewRouterClient("192.168.101.1", 80)
	unreachableDirectRC.BaseURL = deadURL
	app.roamingInviteDirectClientOvr = unreachableDirectRC

	// Mock complete EasyTier engine + --no-tun tunnel forwarding to remoteRouterSrv
	var capturedArgs []string
	var capturedEnv []string
	app.roamingTunnel.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	app.roamingTunnel.pickForwardPortFn = func() (int, error) { return remoteRouterPort, nil }
	app.roamingTunnel.probePortFn = func(ctx context.Context, port int) (bool, int64) {
		return port == remoteRouterPort, 15
	}
	app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		capturedArgs = append([]string(nil), args...)
		capturedEnv = append([]string(nil), extraEnv...)
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}

	inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
		Version:      1,
		RouterName:   "公司总部成蹊路由器",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     pairCode,
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName:   "cairn-hq-mesh",
			NetworkSecret: meshSecret,
			Peers:         []string{"tcp://public.easytier.top:11010"},
			EnableKCP:     true,
		},
	}, false)

	// Invoke through WebPanelServer POST /api/roaming/invite/apply to test full HTTP + controller path
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	reqBody, _ := json.Marshal(map[string]string{"invite_code": inviteCode})
	resp, err := http.Post(wp.URL()+"/api/roaming/invite/apply", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST /api/roaming/invite/apply failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var errResp map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&errResp)
		t.Fatalf("expected HTTP 200, got %d: %+v", resp.StatusCode, errResp)
	}

	var respRaw bytes.Buffer
	_, _ = respRaw.ReadFrom(resp.Body)
	if strings.Contains(respRaw.String(), meshSecret) {
		t.Fatalf("SECURITY VIOLATION: /api/roaming/invite/apply response leaked network_secret")
	}

	var apiResp struct {
		OK           bool   `json:"ok"`
		ConnectedVia string `json:"connected_via"`
		RouterName   string `json:"router_name"`
		ProxyBaseURL string `json:"proxy_base_url"`
		Message      string `json:"message"`
	}
	if err := json.Unmarshal(respRaw.Bytes(), &apiResp); err != nil {
		t.Fatalf("decode apiResp failed: %v", err)
	}
	wantProxyBase := fmt.Sprintf("http://127.0.0.1:%d/v1", proxyPort)
	if !apiResp.OK || apiResp.ConnectedVia != "easytier_no_tun" || apiResp.RouterName != "公司总部成蹊路由器" || apiResp.ProxyBaseURL != wantProxyBase {
		t.Fatalf("unexpected apiResp: %+v", apiResp)
	}

	// Verify EasyTier was invoked with --no-tun, IPv4/IPv6 UDP P2P listeners, LAN port-forward, and ET_NETWORK_SECRET in env
	argsJoined := strings.Join(capturedArgs, " ")
	wantFwd := fmt.Sprintf("--port-forward tcp://127.0.0.1:%d/192.168.101.1:80", remoteRouterPort)
	if strings.Contains(argsJoined, "--no-listener") || strings.Contains(argsJoined, "--disable-ipv6") {
		t.Fatalf("EasyTier args must allow IPv4/IPv6 P2P without --no-listener/--disable-ipv6: %v", capturedArgs)
	}
	if !strings.Contains(argsJoined, "--no-tun") ||
		!strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv4) ||
		!strings.Contains(argsJoined, "-l "+easyTierP2PListenerIPv6) ||
		!strings.Contains(argsJoined, "--network-name cairn-hq-mesh") ||
		!strings.Contains(argsJoined, "--enable-kcp-proxy") ||
		!strings.Contains(argsJoined, wantFwd) {
		t.Fatalf("unexpected EasyTier args: %v", capturedArgs)
	}
	if strings.Contains(argsJoined, meshSecret) {
		t.Fatalf("SECURITY VIOLATION: EasyTier CLI args leaked meshSecret: %v", capturedArgs)
	}
	if len(capturedEnv) != 1 || capturedEnv[0] != "ET_NETWORK_SECRET="+meshSecret {
		t.Fatalf("expected ET_NETWORK_SECRET in extraEnv, got: %v", capturedEnv)
	}

	// Verify the 8-character pairing code was claimed via /api/pairing/claim over the mock tunnel
	if gotCode, _ := claimedCode.Load().(string); gotCode != pairCode {
		t.Fatalf("expected claimed code %q, got %q", pairCode, gotCode)
	}

	// Verify pairing.json persisted with McpToken, company HomeLanIP, and loopback unified URLs
	savedCreds, err := ReadPairingCacheAt(app.cachePath)
	if err != nil {
		t.Fatalf("ReadPairingCacheAt failed: %v", err)
	}
	if savedCreds.McpToken != issuedTok || savedCreds.RouterIP != "192.168.101.1" || savedCreds.RouterPort != 80 {
		t.Fatalf("unexpected persisted pairing.json: %+v", savedCreds)
	}
	wantEntry := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	if savedCreds.McpURL != wantEntry+"/mcp" || savedCreds.BusURL != wantEntry+"/api/ai-butler/bus" {
		t.Fatalf("expected loopback unified McpURL/BusURL for roaming, got mcp=%q bus=%q", savedCreds.McpURL, savedCreds.BusURL)
	}

	// Verify roaming_profile.json persisted with EasyTier config & secret
	savedProf := ReadRoamingProfileAt(app.roaming.cachePath)
	if savedProf == nil || savedProf.EasyTierRoaming == nil {
		t.Fatalf("expected roaming_profile.json persisted, got %+v", savedProf)
	}
	if savedProf.HomeLANIP != "192.168.101.1" || savedProf.MeshTunnelIP != "10.126.126.1" ||
		savedProf.MeshProvider != "native-easytier" || savedProf.EasyTierRoaming.NetworkName != "cairn-hq-mesh" ||
		savedProf.EasyTierRoaming.NetworkSecret != meshSecret {
		t.Fatalf("unexpected persisted roaming_profile.json: %+v, et=%+v", savedProf, savedProf.EasyTierRoaming)
	}

	// Verify helper_settings.json has RoamingAutoTunnelEnabled=true
	savedSettings := ReadHelperSettingsAt(app.settingsPath)
	if !savedSettings.RoamingAutoTunnelEnabled {
		t.Fatalf("expected helper_settings.json RoamingAutoTunnelEnabled=true")
	}
}

func TestApplyRoamingInviteCodeMissingEngineGuidance(t *testing.T) {
	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadURL := deadSrv.URL
	deadSrv.Close()

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	unreachableDirectRC := NewRouterClient("192.168.101.1", 80)
	unreachableDirectRC.BaseURL = deadURL
	app.roamingInviteDirectClientOvr = unreachableDirectRC

	var spawnCalled atomic.Bool
	app.roamingTunnel.findBinaryFn = func() string { return "" } // Missing easytier-core.exe / Packet.dll
	app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		spawnCalled.Store(true)
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}

	inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
		Version:      1,
		RouterName:   "公司网关",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     "QRST-UV23",
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName: "cairn-office",
		},
	}, false)

	_, err = app.ApplyRoamingInviteCode(context.Background(), inviteCode)
	if err == nil {
		t.Fatalf("expected error when easytier-core.exe / Packet.dll missing")
	}
	if !strings.Contains(err.Error(), "easytier-core.exe") ||
		!strings.Contains(err.Error(), "Packet.dll") ||
		!strings.Contains(err.Error(), "CairnHelper-Windows-完整绿色包.zip") {
		t.Fatalf("expected clear Chinese bundle guidance, got: %v", err)
	}
	if spawnCalled.Load() {
		t.Fatalf("must not attempt to spawn EasyTier process when engine files are missing")
	}
}

func TestApplyRoamingInviteCodeDirectLANFastPath(t *testing.T) {
	lanRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/claim":
			_, _ = w.Write([]byte(`{"ok":true,"mcp_token":"sk5_lan_fast_tok"}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer lanRouterSrv.Close()

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	lanRC := NewRouterClient("192.168.101.1", 80)
	lanRC.BaseURL = lanRouterSrv.URL
	app.roamingInviteDirectClientOvr = lanRC

	var spawnCalled atomic.Bool
	app.roamingTunnel.findBinaryFn = func() string { return "" } // Should not even need EasyTier when LAN is reachable!
	app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		spawnCalled.Store(true)
		return &exec.Cmd{}, newLimitedBuffer(8192), nil
	}

	inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
		Version:      1,
		RouterName:   "公司网关",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     "HJKM-NP45",
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName: "cairn-office",
		},
	}, false)

	res, err := app.ApplyRoamingInviteCode(context.Background(), inviteCode)
	if err != nil {
		t.Fatalf("ApplyRoamingInviteCode LAN fast path failed: %v", err)
	}
	if !res.OK || res.ConnectedVia != "lan" {
		t.Fatalf("expected connected_via=lan, got %+v", res)
	}
	if spawnCalled.Load() {
		t.Fatalf("must not spawn EasyTier when office LAN is directly reachable")
	}
}

func TestApplyRoamingInviteCodeRetriesTransient502AndSucceeds(t *testing.T) {
	const (
		pairCode  = "R3TY-5028"
		issuedTok = "sk5_retry_ok_tok_888"
	)

	var claimAttempts atomic.Int32
	remoteRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/claim":
			n := claimAttempts.Add(1)
			if n <= 2 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"tunnel warming up"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fmt.Sprintf(`{"ok":true,"mcp_token":"%s"}`, issuedTok)))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer remoteRouterSrv.Close()
	remoteRouterPort := remoteRouterSrv.Listener.Addr().(*net.TCPAddr).Port

	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadURL := deadSrv.URL
	deadSrv.Close()

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	unreachableDirectRC := NewRouterClient("192.168.101.1", 80)
	unreachableDirectRC.BaseURL = deadURL
	app.roamingInviteDirectClientOvr = unreachableDirectRC
	app.roamingClaimRetryDelays = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}

	app.roamingTunnel.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	app.roamingTunnel.pickForwardPortFn = func() (int, error) { return remoteRouterPort, nil }
	app.roamingTunnel.probePortFn = func(ctx context.Context, port int) (bool, int64) {
		return port == remoteRouterPort, 12
	}
	app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return &exec.Cmd{}, newLimitedBuffer(4096), nil
	}

	inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
		Version:      1,
		RouterName:   "研发中心成蹊路由",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     pairCode,
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName: "cairn-retry-mesh",
			Peers:       []string{"tcp://183.230.36.171:11010"},
		},
	}, false)

	res, err := app.ApplyRoamingInviteCode(context.Background(), inviteCode)
	if err != nil {
		t.Fatalf("expected transient 502 retry to succeed, got error: %v", err)
	}
	if !res.OK || res.ConnectedVia != "easytier_no_tun" || res.TunnelReadyUnpaired {
		t.Fatalf("unexpected retry success result: %+v", res)
	}
	if got := claimAttempts.Load(); got != 3 {
		t.Fatalf("expected 3 claim attempts (1 initial + 2 retries), got %d", got)
	}
	snap := app.StatusSnapshot()
	if !snap.Paired || snap.TunnelReadyUnpaired || snap.RoamingPairingStage != "paired" {
		t.Fatalf("expected paired snapshot after retry, got paired=%v tunnel_ready_unpaired=%v stage=%q",
			snap.Paired, snap.TunnelReadyUnpaired, snap.RoamingPairingStage)
	}
}

func TestApplyRoamingInviteCodeStopsImmediatelyOnExpiredCodeAndKeepsTunnel(t *testing.T) {
	statusCodes := []struct {
		name   string
		status int
		body   string
	}{
		{"400_bad_request", http.StatusBadRequest, `{"error":"pair code expired"}`},
		{"403_invalid_code", http.StatusForbidden, `{"code":"PAIR_CODE_INVALID","error":"invalid or expired"}`},
		{"404_not_found", http.StatusNotFound, `{"error":"not found"}`},
		{"410_gone", http.StatusGone, `{"error":"pair code already used"}`},
	}

	for _, tc := range statusCodes {
		t.Run(tc.name, func(t *testing.T) {
			var claimAttempts atomic.Int32
			remoteRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/session":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"ok":true}`))
				case "/api/pairing/claim":
					claimAttempts.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				default:
					_, _ = w.Write([]byte(`{"ok":true}`))
				}
			}))
			defer remoteRouterSrv.Close()
			remoteRouterPort := remoteRouterSrv.Listener.Addr().(*net.TCPAddr).Port

			deadSrv := httptest.NewServer(http.NotFoundHandler())
			deadURL := deadSrv.URL
			deadSrv.Close()

			proxyPort, err := pickFreeLoopbackPort()
			if err != nil {
				t.Fatalf("pickFreeLoopbackPort failed: %v", err)
			}
			app, _ := newIsolatedAppForInviteTest(t, proxyPort)
			defer app.Shutdown()

			unreachableDirectRC := NewRouterClient("192.168.101.1", 80)
			unreachableDirectRC.BaseURL = deadURL
			app.roamingInviteDirectClientOvr = unreachableDirectRC
			app.roamingClaimRetryDelays = []time.Duration{50 * time.Millisecond, 50 * time.Millisecond}

			app.roamingTunnel.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
			app.roamingTunnel.pickForwardPortFn = func() (int, error) { return remoteRouterPort, nil }
			app.roamingTunnel.probePortFn = func(ctx context.Context, port int) (bool, int64) {
				return port == remoteRouterPort, 10
			}
			app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
				return &exec.Cmd{}, newLimitedBuffer(4096), nil
			}

			inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
				Version:      1,
				RouterName:   "总部网关",
				HomeLanIP:    "192.168.101.1",
				HomePort:     80,
				PairCode:     "DEAD-BEEF",
				RouterMeshIP: "10.126.126.1",
				EasyTier: &RoamingInviteEasyTier{
					NetworkName: "cairn-expired-mesh",
					Peers:       []string{"tcp://183.230.36.171:11010"},
				},
			}, false)

			res, err := app.ApplyRoamingInviteCode(context.Background(), inviteCode)
			if err == nil {
				t.Fatalf("expected error on HTTP %d, got nil", tc.status)
			}
			if got := claimAttempts.Load(); got != 1 {
				t.Fatalf("must NOT retry business failure HTTP %d; got %d attempts", tc.status, got)
			}
			if !strings.Contains(err.Error(), "异地隧道已连通") || !strings.Contains(err.Error(), "无需重连隧道") {
				t.Fatalf("expected actionable Chinese tunnel-ready guidance, got: %v", err)
			}
			if res == nil || !res.TunnelReadyUnpaired || res.ConnectedVia != "easytier_no_tun" {
				t.Fatalf("expected result to preserve TunnelReadyUnpaired=true, got %+v", res)
			}
			if !app.roamingTunnel.IsRoamingTunnelConnected() {
				t.Fatalf("tunnel MUST remain connected after expired pair code failure")
			}
			snap := app.StatusSnapshot()
			if snap.Paired || !snap.TunnelReadyUnpaired || snap.RoamingPairingStage != "awaiting_pair_code" {
				t.Fatalf("expected tunnel_ready_unpaired snapshot, got paired=%v tunnel_ready_unpaired=%v stage=%q",
					snap.Paired, snap.TunnelReadyUnpaired, snap.RoamingPairingStage)
			}
			wantEntry := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
			if snap.TunnelProxyURL != wantEntry {
				t.Fatalf("expected tunnel_proxy_url=%q, got %q", wantEntry, snap.TunnelProxyURL)
			}
		})
	}
}

func TestClaimPairCodeAndUniversalCodeReuseActiveTunnelWhenUnpaired(t *testing.T) {
	const (
		expiredCode = "OLD1-CODE"
		freshCode   = "NEW2-PAIR"
		issuedTok   = "sk5_reused_tunnel_tok_777"
	)

	var lastClaimedCode atomic.Value
	remoteRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/claim":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			c, _ := body["pair_code"].(string)
			lastClaimedCode.Store(c)
			w.Header().Set("Content-Type", "application/json")
			if c == expiredCode {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"code":"PAIR_CODE_INVALID","error":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"ok":true,"mcp_token":"%s"}`, issuedTok)))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer remoteRouterSrv.Close()
	remoteRouterPort := remoteRouterSrv.Listener.Addr().(*net.TCPAddr).Port

	deadSrv := httptest.NewServer(http.NotFoundHandler())
	deadURL := deadSrv.URL
	deadSrv.Close()

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	unreachableDirectRC := NewRouterClient("192.168.101.1", 80)
	unreachableDirectRC.BaseURL = deadURL
	app.roamingInviteDirectClientOvr = unreachableDirectRC
	app.roamingClaimRetryDelays = []time.Duration{10 * time.Millisecond}

	app.roamingTunnel.findBinaryFn = func() string { return `C:\mock\easytier-core.exe` }
	app.roamingTunnel.pickForwardPortFn = func() (int, error) { return remoteRouterPort, nil }
	app.roamingTunnel.probePortFn = func(ctx context.Context, port int) (bool, int64) {
		return port == remoteRouterPort, 11
	}
	app.roamingTunnel.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return &exec.Cmd{}, newLimitedBuffer(4096), nil
	}

	inviteCode := encodeTestRoamingInvite(t, RoamingInvitePayload{
		Version:      1,
		RouterName:   "异地研发路由",
		HomeLanIP:    "192.168.101.1",
		HomePort:     80,
		PairCode:     expiredCode,
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName: "cairn-reuse-mesh",
			Peers:       []string{"tcp://183.230.36.171:11010"},
		},
	}, false)

	// Step 1: Invite opens tunnel, but expired pair code leaves app in tunnel_ready_unpaired state.
	if _, err := app.ApplyRoamingInviteCode(context.Background(), inviteCode); err == nil {
		t.Fatalf("expected expired code to fail initial claim")
	}
	snapBefore := app.StatusSnapshot()
	if !snapBefore.TunnelReadyUnpaired || snapBefore.Paired {
		t.Fatalf("expected tunnel_ready_unpaired=true paired=false before bare code claim, got %+v", snapBefore)
	}

	// Step 2: User enters a fresh bare 8-char pair code with NO router IP via ApplyUniversalCode.
	uRes := app.ApplyUniversalCode(context.Background(), freshCode)
	if !uRes.OK {
		t.Fatalf("expected bare 8-char code to succeed via active tunnel, got error: %s", uRes.Error)
	}
	if gotCode, _ := lastClaimedCode.Load().(string); gotCode != freshCode {
		t.Fatalf("expected router to receive fresh code %q, got %q", freshCode, gotCode)
	}
	if uRes.Status == nil || !uRes.Status.Paired || uRes.Status.TunnelReadyUnpaired || uRes.Status.RoamingPairingStage != "paired" {
		t.Fatalf("expected paired status after reusing tunnel, got %+v", uRes.Status)
	}

	savedCreds, err := ReadPairingCacheAt(app.cachePath)
	if err != nil {
		t.Fatalf("ReadPairingCacheAt failed: %v", err)
	}
	wantEntry := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	if savedCreds.McpToken != issuedTok || savedCreds.RouterIP != "192.168.101.1" ||
		savedCreds.McpURL != wantEntry+"/mcp" || savedCreds.BusURL != wantEntry+"/api/ai-butler/bus" {
		t.Fatalf("unexpected persisted credentials after tunnel reuse: %+v", savedCreds)
	}
}

func TestStatusSnapshotThreeStates(t *testing.T) {
	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	// State 1: Unpaired & disconnected
	s1 := app.StatusSnapshot()
	if s1.Paired || s1.TunnelReadyUnpaired || s1.RoamingPairingStage != "" || s1.TunnelProxyURL != "" {
		t.Fatalf("unexpected unpaired/disconnected snapshot: paired=%v tru=%v stage=%q url=%q",
			s1.Paired, s1.TunnelReadyUnpaired, s1.RoamingPairingStage, s1.TunnelProxyURL)
	}

	// State 2a: Tunnel connected & unpaired, claiming in progress
	if err := app.roamingTunnel.Start(); err != nil {
		t.Fatalf("roamingTunnel.Start failed: %v", err)
	}
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.activeMode = RoamingTunnelModeTunnel
	app.roamingTunnel.tunnelConnected = true
	app.roamingTunnel.mu.Unlock()

	app.mu.Lock()
	app.pairing = true
	app.mu.Unlock()

	s2a := app.StatusSnapshot()
	if s2a.Paired || !s2a.TunnelReadyUnpaired || s2a.RoamingPairingStage != "claiming" || s2a.TunnelProxyURL == "" {
		t.Fatalf("unexpected tunnel-claiming snapshot: paired=%v tru=%v stage=%q url=%q",
			s2a.Paired, s2a.TunnelReadyUnpaired, s2a.RoamingPairingStage, s2a.TunnelProxyURL)
	}

	// State 2b: Tunnel connected & unpaired, awaiting pair code
	app.mu.Lock()
	app.pairing = false
	app.mu.Unlock()

	s2b := app.StatusSnapshot()
	if s2b.Paired || !s2b.TunnelReadyUnpaired || s2b.RoamingPairingStage != "awaiting_pair_code" {
		t.Fatalf("unexpected tunnel-awaiting snapshot: paired=%v tru=%v stage=%q",
			s2b.Paired, s2b.TunnelReadyUnpaired, s2b.RoamingPairingStage)
	}

	// State 3: Paired & tunnel connected
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "sk5_ok_tok"}
	app.mu.Unlock()

	s3 := app.StatusSnapshot()
	if !s3.Paired || s3.TunnelReadyUnpaired || s3.RoamingPairingStage != "paired" {
		t.Fatalf("unexpected paired snapshot: paired=%v tru=%v stage=%q",
			s3.Paired, s3.TunnelReadyUnpaired, s3.RoamingPairingStage)
	}
}

func TestClaimPairCodeExplicitDifferentRouterIPDoesNotFallbackToOldTunnel(t *testing.T) {
	var tunnelClaimHits atomic.Int32
	remoteRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/pairing/claim" {
			tunnelClaimHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"mcp_token":"sk5_wrong_router_tok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer remoteRouterSrv.Close()
	remoteRouterPort := remoteRouterSrv.Listener.Addr().(*net.TCPAddr).Port

	proxyPort, err := pickFreeLoopbackPort()
	if err != nil {
		t.Fatalf("pickFreeLoopbackPort failed: %v", err)
	}
	app, _ := newIsolatedAppForInviteTest(t, proxyPort)
	defer app.Shutdown()

	if err := app.roaming.SetHomeProfile(RoamingHomeProfile{
		RouterName:     "路由器A",
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		MeshEnabled:    true,
		MeshTunnelIP:   "10.126.126.1",
	}); err != nil {
		t.Fatalf("SetHomeProfile failed: %v", err)
	}
	if err := app.roamingTunnel.Start(); err != nil {
		t.Fatalf("roamingTunnel.Start failed: %v", err)
	}
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.activeMode = RoamingTunnelModeTunnel
	app.roamingTunnel.tunnelConnected = true
	app.roamingTunnel.tunnelForwardPort = remoteRouterPort
	app.roamingTunnel.mu.Unlock()

	// Explicitly target a different unreachable router B IP with a short timeout context.
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	res := app.ApplyUniversalCodeWithRouter(ctx, "ABCD-EFGH", "127.0.0.1")
	if res.OK {
		t.Fatalf("expected unreachable explicit router B to fail, not silently claim via router A tunnel")
	}
	if got := tunnelClaimHits.Load(); got != 0 {
		t.Fatalf("router A tunnel must NOT be called when explicit targetIP differs from HomeLANIP; got %d hits", got)
	}
	if res.TypeLabel == "异地隧道配对码" {
		t.Fatalf("expected non-tunnel type label when targeting explicit different router IP, got %q", res.TypeLabel)
	}
}
