package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestV183_PortForwardPrimaryHomeLANIPAndADR014Separation(t *testing.T) {
	cfg := EasyTierRoamingConfig{
		Enabled:            true,
		NetworkName:        "cairn-v183-mesh",
		NetworkSecret:      "sec-v183",
		RouterMeshIP:       "10.144.144.20",
		RoamingForwardAddr: "100.64.0.1",
		RoamingForwardPort: 10868,
		Peers:              []string{"tcp://relay.example.net:11010"},
	}

	// Both --no-tun and TUN args MUST forward WebUI :80 to homeLANIP:80, NOT 100.64.0.1:10868 or 10.144.144.20:80.
	noTunArgs := strings.Join(buildEasyTierNoTunArgs(cfg, "192.168.101.1", 28100, 80), " ")
	if !strings.Contains(noTunArgs, "--port-forward tcp://127.0.0.1:28100/192.168.101.1:80") {
		t.Fatalf("--no-tun must forward to homeLANIP:80, got: %s", noTunArgs)
	}
	if strings.Contains(noTunArgs, "100.64.0.1") || strings.Contains(noTunArgs, "10868") || strings.Contains(noTunArgs, "10.144.144.20") {
		t.Fatalf("--no-tun WebUI forward must not be hijacked by ADR-014 forwarder or RouterMeshIP: %s", noTunArgs)
	}

	tunArgs := strings.Join(buildEasyTierTunArgs(cfg, "192.168.101.1", 28101, 80), " ")
	if !strings.Contains(tunArgs, "--port-forward tcp://127.0.0.1:28101/192.168.101.1:80") {
		t.Fatalf("TUN args must forward to homeLANIP:80, got: %s", tunArgs)
	}
	if strings.Contains(tunArgs, "100.64.0.1") || strings.Contains(tunArgs, "10868") || strings.Contains(tunArgs, "10.144.144.20") {
		t.Fatalf("TUN WebUI forward must not be hijacked by ADR-014 forwarder or RouterMeshIP: %s", tunArgs)
	}

	// Fallback to RouterMeshIP:routerPort ONLY when homeLANIP is empty or unusable (0.0.0.0 / 127.0.0.1)
	for _, badHome := range []string{"", "   ", "0.0.0.0", "127.0.0.1"} {
		ntFallback := strings.Join(buildEasyTierNoTunArgs(cfg, badHome, 28102, 80), " ")
		if !strings.Contains(ntFallback, "--port-forward tcp://127.0.0.1:28102/10.144.144.20:80") {
			t.Fatalf("--no-tun fallback for homeLANIP=%q expected RouterMeshIP:80, got: %s", badHome, ntFallback)
		}
		tFallback := strings.Join(buildEasyTierTunArgs(cfg, badHome, 28103, 80), " ")
		if !strings.Contains(tFallback, "--port-forward tcp://127.0.0.1:28103/10.144.144.20:80") {
			t.Fatalf("TUN fallback for homeLANIP=%q expected RouterMeshIP:80, got: %s", badHome, tFallback)
		}
	}

	// Verify ensureEasyTierTunnelStarted passes homeLANIP:80 (not 100.64.0.1:10868) to CairnRoamingSvc StartTun
	tm := NewRoamingTunnelManager(true, 0, nil)
	defer tm.Stop()
	var capturedReq RoamingSvcStartTunReq
	var called atomic.Bool
	tm.hasWintunFn = func(string) bool { return true }
	tm.svcInstalledFn = func() bool { return true }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{OK: true, Running: true}, nil
	}
	tm.svcStartTunFn = func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
		capturedReq = req
		called.Store(true)
		return RoamingSvcStatusResp{OK: true, Running: true, TunActive: true}, nil
	}
	tm.svcStopTunFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{OK: true, Running: true}, nil
	}
	tm.probePortFn = func(ctx context.Context, port int) (bool, int64) { return false, 0 }
	tm.SetRoamingForwardResolver(func() (string, int) { return "100.64.0.1", 10868 })

	tm.ensureEasyTierTunnelStarted(`C:\ProgramData\Cairn\bin\easytier-core.exe`, cfg, "192.168.101.1", 80, "gw-fp")
	if !called.Load() {
		t.Fatalf("expected svcStartTunFn to be invoked")
	}
	if capturedReq.HomeLANIP != "192.168.101.1" || capturedReq.HomeRouterPort != 80 {
		t.Fatalf("expected svcReq to preserve HomeLANIP=192.168.101.1:80, got %s:%d", capturedReq.HomeLANIP, capturedReq.HomeRouterPort)
	}
}

func TestV183_RouterDataPlaneLivenessGate(t *testing.T) {
	cases := []struct {
		name           string
		payload        map[string]any
		wantErr        bool
		wantCode       string
		wantReasonPart string
	}{
		{
			name: "explicit_data_plane_ready_false_nested_easytier",
			payload: map[string]any{
				"ok": true,
				"mesh_home_access": map[string]any{
					"mesh_enabled": true,
					"easytier_roaming": map[string]any{
						"enabled":          true,
						"network_name":     "cairn-net",
						"router_mesh_ip":   "10.144.144.20",
						"data_plane_ready": false,
						"degraded_reason":  "missing easytier-core binary on router",
					},
				},
			},
			wantErr:        true,
			wantCode:       "ROUTER_MESH_DAEMON_DOWN",
			wantReasonPart: "missing easytier-core binary on router",
		},
		{
			name: "explicit_child_running_false_top_level",
			payload: map[string]any{
				"ok":            true,
				"child_running": false,
				"easytier_roaming": map[string]any{
					"enabled":        true,
					"network_name":   "cairn-net",
					"router_mesh_ip": "10.144.144.20",
				},
			},
			wantErr:  true,
			wantCode: "ROUTER_MESH_DAEMON_DOWN",
		},
		{
			name: "explicit_mesh_ready_false_in_mesh_home_access",
			payload: map[string]any{
				"ok": true,
				"mesh_home_access": map[string]any{
					"mesh_ready": false,
					"easytier_roaming": map[string]any{
						"enabled":        true,
						"network_name":   "cairn-net",
						"router_mesh_ip": "10.144.144.20",
					},
				},
			},
			wantErr:  true,
			wantCode: "ROUTER_MESH_DAEMON_DOWN",
		},
		{
			name: "explicit_true_liveness_succeeds",
			payload: map[string]any{
				"ok": true,
				"mesh_home_access": map[string]any{
					"mesh_ready": true,
					"easytier_roaming": map[string]any{
						"enabled":          true,
						"network_name":     "cairn-net",
						"router_mesh_ip":   "10.144.144.20",
						"data_plane_ready": true,
						"child_running":    true,
						"peers":            []string{"tcp://relay.example.net:11010"},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "omitted_nil_liveness_backward_compatible",
			payload: map[string]any{
				"ok": true,
				"mesh_home_access": map[string]any{
					"easytier_roaming": map[string]any{
						"enabled":        true,
						"network_name":   "cairn-net",
						"router_mesh_ip": "10.144.144.20",
						"peers":          []string{"tcp://relay.example.net:11010"},
					},
				},
			},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/ai-butler/roaming-profile" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			defer srv.Close()

			creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-v183"}
			rm := NewRoamingGuardManager(
				filepath.Join(t.TempDir(), "roaming_profile.json"),
				func() (string, int, *PairingCache) { return "192.168.101.1", 80, creds },
				nil,
				nil,
			)
			rm.clientOverride = &RouterClient{RouterIP: "192.168.101.1", RouterPort: 80, BaseURL: srv.URL}
			rm.arpLookupFn = func(string) string { return "aa:bb:cc:dd:ee:ff" }

			res, err := rm.SyncEasyTierConfigFromRouter(context.Background())
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error %q, got success: %+v", tc.wantCode, res)
				}
				var syncErr *RoamingSyncError
				if !errors.As(err, &syncErr) {
					t.Fatalf("expected *RoamingSyncError, got %T: %v", err, err)
				}
				if syncErr.Code != tc.wantCode {
					t.Fatalf("expected code %q, got %q (%s)", tc.wantCode, syncErr.Code, syncErr.Message)
				}
				if !strings.Contains(syncErr.Message, "底层隧道内核未运行") {
					t.Fatalf("expected clear user-facing copy, got %q", syncErr.Message)
				}
				if strings.Contains(syncErr.Message, "无感自动漫游已就绪") {
					t.Fatalf("must not claim roaming ready when daemon is down: %q", syncErr.Message)
				}
				if tc.wantReasonPart != "" && !strings.Contains(syncErr.Message, tc.wantReasonPart) {
					t.Fatalf("expected degraded_reason %q in message, got %q", tc.wantReasonPart, syncErr.Message)
				}
			} else {
				if err != nil {
					t.Fatalf("expected success, got err: %v", err)
				}
				if res == nil || !strings.Contains(res.Message, "无感自动漫游已就绪") {
					t.Fatalf("expected ready message on healthy sync, got %+v", res)
				}
			}
		})
	}
}

func TestV183_AutoSyncSurfacesDaemonDownAndClearsOnRecovery(t *testing.T) {
	var daemonUp atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/roaming-profile" {
			http.NotFound(w, r)
			return
		}
		ready := daemonUp.Load()
		reason := ""
		if !ready {
			reason = "easytier-core not installed"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"mesh_home_access": map[string]any{
				"easytier_roaming": map[string]any{
					"enabled":          true,
					"network_name":     "cairn-auto",
					"router_mesh_ip":   "10.144.144.20",
					"peers":            []string{"tcp://relay.example.net:11010"},
					"data_plane_ready": ready,
					"degraded_reason":  reason,
				},
			},
		})
	}))
	defer srv.Close()

	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()
	app.roaming.cachePath = filepath.Join(t.TempDir(), "roaming_profile.json")
	app.roaming.clientOverride = &RouterClient{RouterIP: "192.168.101.1", RouterPort: 80, BaseURL: srv.URL}
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-auto"}
	app.mu.Unlock()
	app.roamingTunnel.svcInstalledFn = func() bool { return false }
	app.roamingTunnel.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, context.DeadlineExceeded
	}

	// 1. Auto-sync while router daemon is down surfaces RouterDataPlaneDown truthfully
	if ok := app.maybeAutoSyncRoamingConfigOnLAN(context.Background(), true); ok {
		t.Fatalf("expected auto-sync to return false when router daemon is down")
	}
	stDown := app.roamingTunnel.Status()
	if !stDown.RouterDataPlaneDown {
		t.Fatalf("expected RouterDataPlaneDown=true in tunnel status")
	}
	if stDown.EasyTierConfigured {
		t.Fatalf("expected EasyTierConfigured=false when router daemon is down")
	}
	if !strings.Contains(stDown.DiagnosticHint, "底层隧道内核未运行") || !strings.Contains(stDown.DiagnosticHint, "easytier-core not installed") {
		t.Fatalf("expected daemon down DiagnosticHint, got %q", stDown.DiagnosticHint)
	}

	// 2. Router daemon recovers -> auto-sync succeeds and clears warning
	daemonUp.Store(true)
	if ok := app.maybeAutoSyncRoamingConfigOnLAN(context.Background(), true); !ok {
		t.Fatalf("expected auto-sync to succeed after router daemon recovers")
	}
	stUp := app.roamingTunnel.Status()
	if stUp.RouterDataPlaneDown {
		t.Fatalf("expected RouterDataPlaneDown=false after recovery")
	}
	if !stUp.EasyTierConfigured {
		t.Fatalf("expected EasyTierConfigured=true after recovery")
	}
}

func TestV183_DeadFallbackPeersRemovedAndHonestConnectingHints(t *testing.T) {
	// 1. resolveEasyTierPeers(nil) must return empty (no dead public.easytier.top / .cn)
	if got := resolveEasyTierPeers(nil); len(got) != 0 {
		t.Fatalf("expected empty peers when none configured, got %v", got)
	}

	tm := NewRoamingTunnelManager(true, 0, nil)
	defer tm.Stop()
	tm.svcInstalledFn = func() bool { return false }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, context.DeadlineExceeded
	}

	// 2. No configured peers surfaces clear hint
	tm.mu.Lock()
	tm.lastHomeProfile = &RoamingHomeProfile{
		HomeLANIP: "192.168.101.1",
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:      true,
			NetworkName:  "cairn-no-peers",
			RouterMeshIP: "10.144.144.20",
			Peers:        nil,
		},
	}
	tm.activeMode = RoamingTunnelModeConnecting
	tm.lastRoamingState = RoamingStateRoamingExposed
	tm.connectingSince = time.Now().Add(-15 * time.Second)
	tm.mu.Unlock()
	stNoPeers := tm.Status()
	if stNoPeers.DiagnosticHint != "未配置有效中转节点，请先在局域网内同步路由器异地组网配置" {
		t.Fatalf("expected no-peers hint, got %q", stNoPeers.DiagnosticHint)
	}

	// 3. >10s connecting with reachable TCP relay (real loopback listener) -> honest peer-timeout hint
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	livePeer := "tcp://" + ln.Addr().String()
	if !defaultProbeEasyTierRelayReachable(context.Background(), []string{livePeer}) {
		t.Fatalf("expected defaultProbeEasyTierRelayReachable=true for live loopback listener %s", livePeer)
	}

	tm.mu.Lock()
	tm.lastHomeProfile.EasyTierRoaming.Peers = []string{livePeer}
	tm.relayProbeAt = time.Time{}
	tm.mu.Unlock()
	stRelayOK := tm.Status()
	if !strings.Contains(stRelayOK.DiagnosticHint, "已连上中转节点，等待路由器对端响应超时") ||
		!strings.Contains(stRelayOK.DiagnosticHint, "请确认路由器侧异地组网内核已运行") {
		t.Fatalf("expected honest relay-reachable peer-timeout hint, got %q", stRelayOK.DiagnosticHint)
	}
	if strings.Contains(stRelayOK.DiagnosticHint, "中转节点连接超时") {
		t.Fatalf("must not falsely report relay timeout when relay is reachable: %q", stRelayOK.DiagnosticHint)
	}

	// 4. >10s connecting with unreachable relay -> relay timeout hint
	tm.probeRelayFn = func(ctx context.Context, peers []string) bool { return false }
	tm.mu.Lock()
	tm.lastHomeProfile.EasyTierRoaming.Peers = []string{"tcp://198.51.100.20:11010"}
	tm.relayProbeAt = time.Time{}
	tm.mu.Unlock()
	stRelayDown := tm.Status()
	if !strings.Contains(stRelayDown.DiagnosticHint, "中转节点连接超时") {
		t.Fatalf("expected relay-unreachable timeout hint, got %q", stRelayDown.DiagnosticHint)
	}
}

func TestV183_DisabledRoamingNoFalseDaemonDownAndStaleWarningClears(t *testing.T) {
	// 1. Router has roaming disabled (enabled: false) + data_plane_ready: false + child_running: false -> MUST NOT trigger IsRouterDataPlaneDown
	falseVal := false
	trueVal := true
	disabledCfg := &EasyTierRoamingConfig{
		Enabled:        false,
		DataPlaneReady: &falseVal,
		ChildRunning:   &falseVal,
		MeshReady:      &falseVal,
	}
	if disabledCfg.IsRouterDataPlaneDown() {
		t.Fatalf("disabled EasyTier roaming must never report IsRouterDataPlaneDown=true")
	}

	tm := NewRoamingTunnelManager(true, 0, nil)
	defer tm.Stop()
	tm.svcInstalledFn = func() bool { return false }
	tm.svcStatusFn = func(ctx context.Context) (RoamingSvcStatusResp, error) {
		return RoamingSvcStatusResp{}, context.DeadlineExceeded
	}

	// 2. Stale routerDataPlaneDownMsg clears when OnRoamingStateChanged receives disabled profile
	tm.SetRouterDataPlaneDown("路由器异地组网配置已开启，但底层隧道内核未运行")
	if !tm.Status().RouterDataPlaneDown {
		t.Fatalf("expected RouterDataPlaneDown=true before clear")
	}
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, &RoamingHomeProfile{
		HomeLANIP:       "192.168.101.1",
		EasyTierRoaming: disabledCfg,
	})
	stAfterDisable := tm.Status()
	if stAfterDisable.RouterDataPlaneDown || stAfterDisable.DiagnosticHint != "" {
		t.Fatalf("expected disabled profile to clear RouterDataPlaneDown, got %+v", stAfterDisable)
	}

	// 3. Stale routerDataPlaneDownMsg clears when OnRoamingStateChanged receives explicitly healthy profile
	tm.SetRouterDataPlaneDown("路由器异地组网配置已开启，但底层隧道内核未运行")
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateAtHomeLAN}, &RoamingHomeProfile{
		HomeLANIP: "192.168.101.1",
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:        true,
			NetworkName:    "cairn-healthy",
			RouterMeshIP:   "10.144.144.20",
			Peers:          []string{"tcp://relay.example.net:11010"},
			DataPlaneReady: &trueVal,
			ChildRunning:   &trueVal,
		},
	})
	stAfterHealthy := tm.Status()
	if stAfterHealthy.RouterDataPlaneDown || !stAfterHealthy.EasyTierConfigured {
		t.Fatalf("expected healthy profile to clear RouterDataPlaneDown and mark configured, got %+v", stAfterHealthy)
	}

	// 4. Stale routerDataPlaneDownMsg clears when entering RoamingStateRoamingTunnelHome
	tm.SetRouterDataPlaneDown("路由器异地组网配置已开启，但底层隧道内核未运行")
	tm.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingTunnelHome, ActiveEndpoint: "10.144.144.20"}, nil)
	stAfterConn := tm.Status()
	if stAfterConn.RouterDataPlaneDown || strings.Contains(stAfterConn.DiagnosticHint, "底层隧道内核未运行") {
		t.Fatalf("expected connected roaming tunnel to clear RouterDataPlaneDown, got %+v", stAfterConn)
	}
}
