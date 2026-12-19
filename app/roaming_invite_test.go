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
