package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestV182_ParseRouterRoamingProfileForwardAddrAndPort(t *testing.T) {
	prev := &RoamingHomeProfile{
		GatewayID:      "gw-anchor-01",
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		AnchorExitIP:   "38.190.226.177",
		AnchorSlotName: "US-Res-01",
	}
	raw := map[string]any{
		"ok": true,
		"data": map[string]any{
			"router_name": "Cairn-Office",
			"home_lan_ip": "192.168.101.1",
			"mesh_home_access": map[string]any{
				"mesh_enabled":         true,
				"roaming_forward_addr": "10.144.144.1",
				"roaming_forward_port": float64(18088),
				"easytier_roaming": map[string]any{
					"enabled":        true,
					"network_name":   "cairn-mesh-v182",
					"network_secret": "sec-v182",
					"router_mesh_ip": "10.144.144.1",
					"peers":          []any{"tcp://relay.example.com:11010"},
					"enable_kcp":     true,
				},
			},
		},
	}

	prof := ParseRouterRoamingProfile(raw, "192.168.101.1", 80, prev)
	if prof.EasyTierRoaming == nil {
		t.Fatalf("expected EasyTierRoaming to be parsed")
	}
	if prof.EasyTierRoaming.RoamingForwardAddr != "10.144.144.1" {
		t.Fatalf("expected RoamingForwardAddr=10.144.144.1, got %q", prof.EasyTierRoaming.RoamingForwardAddr)
	}
	if prof.EasyTierRoaming.RoamingForwardPort != 18088 {
		t.Fatalf("expected RoamingForwardPort=18088, got %d", prof.EasyTierRoaming.RoamingForwardPort)
	}
	if prof.AnchorExitIP != "38.190.226.177" || prof.AnchorSlotName != "US-Res-01" {
		t.Fatalf("expected existing anchor fields to be preserved, got %+v", prof)
	}

	// Reject public IP in roaming_forward_addr and out-of-range port
	badRaw := map[string]any{
		"easytier_roaming": map[string]any{
			"enabled":              true,
			"network_name":         "cairn-mesh-bad",
			"router_mesh_ip":       "10.144.144.1",
			"roaming_forward_addr": "8.8.8.8",
			"roaming_forward_port": float64(70000),
		},
	}
	badProf := ParseRouterRoamingProfile(badRaw, "192.168.101.1", 80, nil)
	if badProf.EasyTierRoaming.RoamingForwardAddr != "" || badProf.EasyTierRoaming.RoamingForwardPort != 0 {
		t.Fatalf("expected invalid forward addr/port to be rejected, got %+v", badProf.EasyTierRoaming)
	}
}

func TestV182_AutoSyncRoamingConfigOnLANThrottleAndPreserve(t *testing.T) {
	var hits atomic.Int32
	var returnError atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/roaming-profile" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if returnError.Load() {
			http.Error(w, "upstream error", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"router_name": "Cairn-LAN-Sync",
				"home_lan_ip": "192.168.103.1",
				"mesh_home_access": map[string]any{
					"mesh_enabled": true,
					"easytier_roaming": map[string]any{
						"enabled":              true,
						"network_name":         "cairn-auto-mesh",
						"network_secret":       "auto-secret-xyz",
						"router_mesh_ip":       "10.144.10.1",
						"roaming_forward_addr": "10.144.10.1",
						"roaming_forward_port": 8080,
					},
				},
			},
		})
	}))
	defer srv.Close()

	app := NewAppController("192.168.103.1", 80)
	defer app.Shutdown()
	tmpDir := t.TempDir()
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.roaming.clientOverride = &RouterClient{RouterIP: "192.168.103.1", RouterPort: 80, BaseURL: srv.URL}
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.103.1", RouterPort: 80, McpToken: "tok-test"}
	app.mu.Unlock()
	app.roamingAutoSyncCooldown = 10 * time.Minute

	// 1. First LAN sync succeeds and persists config
	if ok := app.maybeAutoSyncRoamingConfigOnLAN(context.Background(), false); !ok {
		t.Fatalf("expected initial LAN auto-sync to succeed")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 sync request, got %d", hits.Load())
	}
	prof := app.roaming.HomeProfileWithSecret()
	if prof == nil || prof.EasyTierRoaming == nil || prof.EasyTierRoaming.NetworkName != "cairn-auto-mesh" || prof.EasyTierRoaming.RoamingForwardPort != 8080 {
		t.Fatalf("unexpected persisted profile: %+v", prof)
	}

	// 2. Second non-forced sync within 10m cooldown is throttled
	if ok := app.maybeAutoSyncRoamingConfigOnLAN(context.Background(), false); ok {
		t.Fatalf("expected second sync within cooldown to be throttled")
	}
	if hits.Load() != 1 {
		t.Fatalf("expected throttled call not to hit router, got %d", hits.Load())
	}

	// 3. Forced sync when router returns error NEVER overwrites valid persisted config
	returnError.Store(true)
	if ok := app.maybeAutoSyncRoamingConfigOnLAN(context.Background(), true); ok {
		t.Fatalf("expected forced sync on error to return false")
	}
	if hits.Load() != 2 {
		t.Fatalf("expected forced sync to hit router, got %d", hits.Load())
	}
	profAfterErr := app.roaming.HomeProfileWithSecret()
	if profAfterErr == nil || profAfterErr.EasyTierRoaming == nil || profAfterErr.EasyTierRoaming.NetworkName != "cairn-auto-mesh" {
		t.Fatalf("valid roaming config must NEVER be overwritten on error, got %+v", profAfterErr)
	}
}

func TestV182_BuildEasyTierNoTunArgsPriority(t *testing.T) {
	// v1.8.3: homeLANIP:routerPort is ALWAYS primary for WebUI :80 management --port-forward,
	// even when ADR-014 RoamingForwardAddr/Port and RouterMeshIP are present.
	cfg1 := EasyTierRoamingConfig{
		Enabled:            true,
		NetworkName:        "net-1",
		RouterMeshIP:       "10.144.1.1",
		RoamingForwardAddr: "100.64.0.1",
		RoamingForwardPort: 10868,
		Peers:              []string{"tcp://custom.peer:11010"},
	}
	args1 := strings.Join(buildEasyTierNoTunArgs(cfg1, "192.168.101.1", 28001, 80), " ")
	if !strings.Contains(args1, "--port-forward tcp://127.0.0.1:28001/192.168.101.1:80") {
		t.Fatalf("expected homeLANIP:80 primary target, got: %s", args1)
	}

	// Fallback to RouterMeshIP:routerPort only when homeLANIP is empty/unusable
	cfg2 := EasyTierRoamingConfig{
		Enabled:      true,
		NetworkName:  "net-2",
		RouterMeshIP: "10.144.1.1",
		Peers:        []string{"tcp://custom.peer:11010"},
	}
	args2 := strings.Join(buildEasyTierNoTunArgs(cfg2, "", 28002, 80), " ")
	if !strings.Contains(args2, "--port-forward tcp://127.0.0.1:28002/10.144.1.1:80") {
		t.Fatalf("expected RouterMeshIP fallback when homeLANIP empty, got: %s", args2)
	}

	// Empty peers must NOT inject dead public.easytier.top / public.easytier.cn domains
	cfg3 := EasyTierRoamingConfig{
		Enabled:     true,
		NetworkName: "net-3",
	}
	args3 := strings.Join(buildEasyTierNoTunArgs(cfg3, "192.168.101.1", 28003, 80), " ")
	if !strings.Contains(args3, "--port-forward tcp://127.0.0.1:28003/192.168.101.1:80") {
		t.Fatalf("expected homeLANIP:80 when RouterMeshIP empty, got: %s", args3)
	}
	if strings.Contains(args3, "public.easytier.top") || strings.Contains(args3, "public.easytier.cn") || strings.Contains(args3, "-p ") {
		t.Fatalf("empty peers must not inject dead fallback peers, got: %s", args3)
	}
}

func TestV182_ProgramDataStagingAndSystemServiceValidation(t *testing.T) {
	// 1. selectServiceTunBinPath strips per-user %LOCALAPPDATA%\Cairn\bin so SYSTEM service auto-selects trusted dir
	userBin := GetEasyTierCoreInstallPath()
	if got := selectServiceTunBinPath(userBin); got != "" {
		t.Fatalf("expected per-user LOCALAPPDATA bin %q to map to empty BinPath for SYSTEM service, got %q", userBin, got)
	}
	otherBin := filepath.Join(t.TempDir(), easyTierBinaryName)
	if got := selectServiceTunBinPath(otherBin); got != otherBin {
		t.Fatalf("expected non-LOCALAPPDATA bin to pass through, got %q", got)
	}

	// 2. resolveAndValidateTunBinary("") selects a complete TUN bundle from allowed dirs,
	//    while explicitly passing an untrusted user-writable dir is strictly rejected with 403.
	allowedPartial := t.TempDir()
	allowedComplete := t.TempDir()
	untrustedDir := t.TempDir()

	writeFile := func(dir, name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("stub"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	writeFile(allowedPartial, easyTierBinaryName) // missing Packet.dll & wintun.dll
	completeExe := writeFile(allowedComplete, easyTierBinaryName)
	if runtime.GOOS == "windows" {
		writeFile(allowedComplete, easyTierPacketDLLName)
		writeFile(allowedComplete, easyTierWintunDLLName)
	}
	untrustedExe := writeFile(untrustedDir, easyTierBinaryName)
	if runtime.GOOS == "windows" {
		writeFile(untrustedDir, easyTierPacketDLLName)
		writeFile(untrustedDir, easyTierWintunDLLName)
	}

	srv := NewRoamingServiceServer("127.0.0.1:0", filepath.Join(t.TempDir(), "tok"))
	srv.allowedBinDirs = []string{allowedPartial, allowedComplete}
	srv.skipPEHeaderCheck = true

	resolved, code, err := srv.resolveAndValidateTunBinary("")
	if err != nil || code != http.StatusOK {
		t.Fatalf("expected auto-resolution to pick complete allowed dir, got code=%d err=%v", code, err)
	}
	if !strings.EqualFold(filepath.Clean(resolved), filepath.Clean(completeExe)) {
		t.Fatalf("expected %q, got %q", completeExe, resolved)
	}

	// Untrusted path must still be rejected with 403 Forbidden
	_, code, err = srv.resolveAndValidateTunBinary(untrustedExe)
	if err == nil || code != http.StatusForbidden {
		t.Fatalf("expected untrusted bin_path to be rejected with 403, got code=%d err=%v", code, err)
	}
}

func TestV182_RelaxedProbeTimeoutsAndConnectingDiagnosticHint(t *testing.T) {
	// Verify relaxed HTTP probe timeouts for cellular + relay latency
	if loopbackProbeHTTPClient.Timeout < 8*time.Second {
		t.Fatalf("expected loopbackProbeHTTPClient.Timeout >= 8s, got %v", loopbackProbeHTTPClient.Timeout)
	}
	tr, ok := loopbackProbeHTTPClient.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout < 6*time.Second {
		t.Fatalf("expected ResponseHeaderTimeout >= 6s, got %+v", tr)
	}

	// Verify DiagnosticHint surfaces actionable messages for missing config & >10s connecting
	tm := NewRoamingTunnelManager(true, 0, nil)
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, context.DeadlineExceeded
	}
	tm.svcInstalledFn = func() bool { return false }

	tm.mu.Lock()
	tm.activeMode = RoamingTunnelModeNotConfigured
	tm.lastRoamingState = RoamingStateRoamingExposed
	tm.mu.Unlock()
	stNotCfg := tm.Status()
	if !strings.Contains(stNotCfg.DiagnosticHint, "尚未同步路由器漫游配置") {
		t.Fatalf("expected missing config diagnostic hint, got %q", stNotCfg.DiagnosticHint)
	}

	tm.probeRelayFn = func(ctx context.Context, peers []string) bool { return false }
	tm.mu.Lock()
	tm.lastHomeProfile = &RoamingHomeProfile{
		HomeLANIP: "192.168.101.1",
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:      true,
			NetworkName:  "cairn-net",
			RouterMeshIP: "10.144.1.1",
			Peers:        []string{"tcp://198.51.100.10:11010"},
		},
	}
	tm.activeMode = RoamingTunnelModeConnecting
	tm.connectingSince = time.Now().Add(-15 * time.Second)
	tm.mu.Unlock()
	stTimeout := tm.Status()
	if !strings.Contains(stTimeout.DiagnosticHint, "中转节点连接超时") {
		t.Fatalf("expected >10s connecting timeout diagnostic hint, got %q", stTimeout.DiagnosticHint)
	}
}

func TestV182_StartWebApprovalPairingUsesUnifiedTunnelEntry(t *testing.T) {
	var pairReqReceived atomic.Bool
	tunnelEntrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == PairingRequestPath {
			pairReqReceived.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-tunnel-v182",
			})
			return
		}
		if r.URL.Path == PairingStatusPath {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"status": "pending",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer tunnelEntrySrv.Close()

	app := NewAppController("192.0.2.99", 80) // unreachable direct IP
	defer app.Shutdown()
	app.syncMcpClientsFn = func(mcpURL, token, serverName string) []McpClientSyncResult { return nil }

	// Point roamingTunnel's unified proxy listener at an ephemeral loopback port (never collide with 18080)
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.localProxyPort = 0
	app.roamingTunnel.mu.Unlock()
	if err := app.roamingTunnel.Start(); err != nil {
		t.Fatalf("start roamingTunnel failed: %v", err)
	}
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.activeMode = RoamingTunnelModeTunnel
	app.roamingTunnel.tunnelRunning = true
	app.roamingTunnel.tunnelConnected = true
	app.roamingTunnel.activeTargetURL = tunnelEntrySrv.URL
	app.roamingTunnel.mu.Unlock()

	if entry := app.roamingTunnel.ActiveUnifiedEntryURL(); entry == "" {
		t.Fatalf("expected ActiveUnifiedEntryURL to be non-empty when tunnel connected")
	}

	if err := app.StartWebApprovalPairing(""); err != nil {
		t.Fatalf("expected StartWebApprovalPairing to succeed via unified tunnel entry, got: %v", err)
	}
	if !pairReqReceived.Load() {
		t.Fatalf("expected pairing request to route through ActiveUnifiedEntryURL")
	}
}
