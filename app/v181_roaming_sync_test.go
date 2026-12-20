package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestAppForV181(t *testing.T) *AppController {
	t.Helper()
	tmp := t.TempDir()
	app := NewAppController("192.168.101.203", 80)
	app.cachePath = filepath.Join(tmp, "pairing.json")
	app.settingsPath = filepath.Join(tmp, "helper_settings.json")
	app.roaming.cachePath = filepath.Join(tmp, "roaming_profile.json")
	app.roaming.mu.Lock()
	app.roaming.homeProfile = nil
	app.roaming.mu.Unlock()
	app.roaming.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }
	app.roaming.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.203"}, nil }
	app.roaming.localIPsFn = func() []string { return []string{"192.168.101.88"} }
	t.Cleanup(func() {
		app.Shutdown()
	})
	return app
}

func TestRoamingSyncFromRouterSuccessAndNoSecretLeak(t *testing.T) {
	const meshSecret = "super-secret-mesh-key-999"
	const bearerTok = "tok-member-v181"

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/roaming-profile":
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"gateway_id":  "cairn-gw-tr3600",
				"router_name": "TR3600-LAB",
				"lan_fingerprint": map[string]any{
					"gateway_ip":  "192.168.101.203",
					"gateway_mac": "aa:bb:cc:dd:ee:ff",
					"lan_cidr":    "192.168.101.0/24",
				},
				"mesh_home_access": map[string]any{
					"mesh_ready":      true,
					"active_provider": "easytier",
					"mesh_tunnel_ip":  "10.144.0.1",
					"easytier_roaming": map[string]any{
						"enabled":        true,
						"network_name":   "cairn-office-mesh",
						"network_secret": meshSecret,
						"peers":          []string{"tcp://public.easytier.top:11010"},
						"enable_kcp":     true,
						"router_mesh_ip": "10.144.0.1",
					},
				},
			})
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "gateway_id": "cairn-gw-tr3600"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := newTestAppForV181(t)
	canWriteFalse := false
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.203",
		RouterPort: 80,
		McpToken:   bearerTok,
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}
	app.mu.Unlock()
	app.roaming.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL, RouterIP: "192.168.101.203", RouterPort: 80}

	wp := &WebPanelServer{app: app}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/sync-from-router", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", "http://127.0.0.1:18618")
	rec := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotAuth != "Bearer "+bearerTok {
		t.Fatalf("expected Authorization Bearer %s, got %q", bearerTok, gotAuth)
	}

	rawBody := rec.Body.String()
	if strings.Contains(rawBody, meshSecret) {
		t.Fatalf("SECURITY VIOLATION: network_secret leaked in HTTP response body: %s", rawBody)
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", resp)
	}
	if resp["network_name"] != "cairn-office-mesh" {
		t.Fatalf("unexpected network_name: %v", resp["network_name"])
	}
	if resp["router_mesh_ip"] != "10.144.0.1" {
		t.Fatalf("unexpected router_mesh_ip: %v", resp["router_mesh_ip"])
	}
	if autoOn, _ := resp["auto_tunnel_enabled"].(bool); !autoOn {
		t.Fatalf("expected auto_tunnel_enabled=true")
	}

	// Internal secret must be persisted in HomeProfileWithSecret() but redacted in Status().
	withSecret := app.roaming.HomeProfileWithSecret()
	if withSecret == nil || withSecret.EasyTierRoaming == nil || withSecret.EasyTierRoaming.NetworkSecret != meshSecret {
		t.Fatalf("expected persisted secret in HomeProfileWithSecret, got %+v", withSecret)
	}
	redacted := app.roaming.Status()
	if redacted.HomeProfile == nil || redacted.HomeProfile.EasyTierRoaming == nil || redacted.HomeProfile.EasyTierRoaming.NetworkSecret != "" {
		t.Fatalf("expected redacted secret in Status(), got %+v", redacted.HomeProfile)
	}
	ts := app.GetRoamingTunnelStatus()
	if !ts.EasyTierConfigured || ts.EasyTierNetworkName != "cairn-office-mesh" {
		t.Fatalf("expected tunnel status EasyTierConfigured=true, got %+v", ts)
	}
}

func TestRoamingSyncFromRouterMeshNotEnabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"gateway_id":  "cairn-gw-tr3600",
			"router_name": "TR3600-LAB",
			"mesh_home_access": map[string]any{
				"mesh_ready": false,
			},
		})
	}))
	defer srv.Close()

	app := newTestAppForV181(t)
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.101.203", RouterPort: 80, McpToken: "tok-admin"}
	app.mu.Unlock()
	app.roaming.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL, RouterIP: "192.168.101.203", RouterPort: 80}

	wp := &WebPanelServer{app: app}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/sync-from-router", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:18618"
	rec := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when mesh not enabled, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "路由器尚未开启异地组网") {
		t.Fatalf("expected plain-language mesh-not-enabled hint, got %s", rec.Body.String())
	}
}

func TestRoamingSyncFromRouterGuards(t *testing.T) {
	app := newTestAppForV181(t)
	wp := &WebPanelServer{app: app}

	// 1. GET rejected with 405
	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/roaming/sync-from-router", nil)
	reqGet.RemoteAddr = "127.0.0.1:12345"
	recGet := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d", recGet.Code)
	}

	// 2. Cross-origin rejected with 403
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/sync-from-router", strings.NewReader("{}"))
	reqCross.RemoteAddr = "127.0.0.1:12345"
	reqCross.Host = "127.0.0.1:18618"
	reqCross.Header.Set("Origin", "https://evil.example")
	recCross := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d", recCross.Code)
	}

	// 3. Unpaired rejected with 401
	reqUnpaired := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/sync-from-router", strings.NewReader("{}"))
	reqUnpaired.RemoteAddr = "127.0.0.1:12345"
	reqUnpaired.Host = "127.0.0.1:18618"
	recUnpaired := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(recUnpaired, reqUnpaired)
	if recUnpaired.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unpaired, got %d: %s", recUnpaired.Code, recUnpaired.Body.String())
	}

	// 4. Router 403 propagates 403 AUTH_FAILED
	srv403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
	}))
	defer srv403.Close()
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.101.203", RouterPort: 80, McpToken: "tok-bad"}
	app.mu.Unlock()
	app.roaming.clientOverride = &RouterClient{HTTP: srv403.Client(), BaseURL: srv403.URL, RouterIP: "192.168.101.203", RouterPort: 80}

	req403 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/sync-from-router", strings.NewReader("{}"))
	req403.RemoteAddr = "127.0.0.1:12345"
	req403.Host = "127.0.0.1:18618"
	rec403 := httptest.NewRecorder()
	wp.handleRoamingSyncFromRouter(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when router rejects auth, got %d: %s", rec403.Code, rec403.Body.String())
	}
}

func TestOfflineStateFlipAndAIPoolDegrade(t *testing.T) {
	// 1. Keepalive interval shortened to 45s
	if DefaultRoamingEventKeepaliveInterval != 45*time.Second {
		t.Fatalf("expected DefaultRoamingEventKeepaliveInterval=45s, got %v", DefaultRoamingEventKeepaliveInterval)
	}

	// 2. RoamingSentinel: RouterConnected=true without LANVerified=true MUST NOT be protected_lan
	sentinel := NewRoamingSentinel(nil)
	st := sentinel.Evaluate(RoamingSentinelInput{
		RouterPaired:        true,
		RouterConnected:     true,
		LANVerified:         false,
		RoamingTunnelActive: false,
		NetworkLabel:        "PhoneHotspot",
	})
	if st.State != RoamingSentinelStateUnprotectedAway {
		t.Fatalf("expected unprotected_away when LANVerified=false even if RouterConnected=true, got %s", st.State)
	}

	// 3. RoamingTunnelManager: RoamingStateRoamingTunnelHome without own tunnel must use external_tunnel, not direct_lan
	tm := NewRoamingTunnelManager(true, 0, nil)
	tm.OnRoamingStateChanged(RoamingStatus{
		State:          RoamingStateRoamingTunnelHome,
		ActiveEndpoint: "10.144.0.1",
	}, &RoamingHomeProfile{HomeLANIP: "192.168.101.203", HomeRouterPort: 80})
	tSt := tm.Status()
	if tSt.Mode != RoamingTunnelModeExternalTunnel {
		t.Fatalf("expected mode=%s for external tunnel, got %s", RoamingTunnelModeExternalTunnel, tSt.Mode)
	}

	// 4. GetLocalAIPoolStatus: offline bus must degrade to local_ready instead of pc_cli_sharing
	app := newTestAppForV181(t)
	app.mu.Lock()
	app.computeAuth = true
	app.busState = BusStateDisconnected
	app.mu.Unlock()
	app.compute.mu.Lock()
	app.compute.connected = false
	app.compute.engines = []ComputeEngineInfo{{ID: "claude-cli", Label: "Claude", Ready: true, Installed: true, AuthReady: true}}
	app.compute.mu.Unlock()
	if err := app.computeGateway.ApplyConfig(ComputeGatewayConfig{Enabled: true, Port: 0}); err == nil {
		defer app.computeGateway.Stop()
	}
	poolSt := app.GetLocalAIPoolStatus(context.Background(), false)
	if poolSt.Mode == "pc_cli_sharing" {
		t.Fatalf("expected offline AI pool to NOT report pc_cli_sharing, got %+v", poolSt)
	}
	if poolSt.Mode != "local_ready" || !strings.Contains(poolSt.ModeLabel, "已离网") {
		t.Fatalf("expected local_ready with offline hint, got mode=%q label=%q", poolSt.Mode, poolSt.ModeLabel)
	}
}

func TestStartWebApprovalPairingDeduplicatesPendingRequest(t *testing.T) {
	var createCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case PairingRequestPath:
			n := createCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-dedup-001",
				"seq":        n,
			})
		case PairingStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"status": "pending",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := newTestAppForV181(t)
	app.pairClientOvr = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL, RouterIP: "192.168.101.203", RouterPort: 80}

	if err := app.StartWebApprovalPairing("192.168.101.203"); err != nil {
		t.Fatalf("first StartWebApprovalPairing failed: %v", err)
	}
	if err := app.StartWebApprovalPairing("192.168.101.203"); err != nil {
		t.Fatalf("second StartWebApprovalPairing failed: %v", err)
	}
	if got := createCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 POST /api/pairing/request call (deduplicated), got %d", got)
	}
	snap := app.StatusSnapshot()
	if !snap.Pairing || !strings.Contains(snap.PairMessage, "req-dedup-001") {
		t.Fatalf("expected waiting message referencing req-dedup-001, got pairing=%v msg=%q", snap.Pairing, snap.PairMessage)
	}
}

func TestRoamingSyncPreservesExistingSameRouterAnchorFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/ai-butler/roaming-profile" {
			// Minimal response omitting gateway_id and dedicated_egress
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"mesh_home_access": map[string]any{
					"mesh_ready": true,
					"easytier_roaming": map[string]any{
						"enabled":        true,
						"network_name":   "cairn-minimal-mesh",
						"network_secret": "sec-minimal",
						"router_mesh_ip": "10.144.0.9",
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer srv.Close()

	app := newTestAppForV181(t)
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.101.203", RouterPort: 80, McpToken: "tok-admin"}
	app.mu.Unlock()
	app.roaming.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL, RouterIP: "192.168.101.203", RouterPort: 80}
	_ = app.roaming.SetHomeProfile(RoamingHomeProfile{
		HomeLANIP:      "192.168.101.203",
		HomeRouterPort: 80,
		GatewayID:      "cairn-gw-preserved",
		AnchorSlotID:   "slot_us_1",
		AnchorSlotName: "US-Res",
		AnchorExitIP:   "38.135.116.106",
		AnchorCountry:  "美国",
		IsResidential:  true,
	})

	res, err := app.roaming.SyncEasyTierConfigFromRouter(context.Background())
	if err != nil {
		t.Fatalf("SyncEasyTierConfigFromRouter failed: %v", err)
	}
	if res.NetworkName != "cairn-minimal-mesh" {
		t.Fatalf("unexpected network name: %q", res.NetworkName)
	}
	prof := app.roaming.HomeProfileWithSecret()
	if prof == nil || prof.GatewayID != "cairn-gw-preserved" || prof.AnchorExitIP != "38.135.116.106" || !prof.IsResidential {
		t.Fatalf("expected existing same-router identity/anchor fields to be preserved, got %+v", prof)
	}
}

func TestStartWebApprovalPairingInFlightConcurrentDedup(t *testing.T) {
	var createCalls atomic.Int32
	inFlight := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case PairingRequestPath:
			n := createCalls.Add(1)
			if n == 1 {
				close(inFlight)
				<-release
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": "req-inflight-001",
			})
		case PairingStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "pending"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	app := newTestAppForV181(t)
	app.pairClientOvr = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL, RouterIP: "192.168.101.203", RouterPort: 80}

	errCh := make(chan error, 1)
	go func() {
		errCh <- app.StartWebApprovalPairing("192.168.101.203")
	}()
	<-inFlight
	// Second concurrent call while first CreatePairRequest is still in-flight must reuse and not send a second POST.
	if err := app.StartWebApprovalPairing("192.168.101.203"); err != nil {
		t.Fatalf("concurrent StartWebApprovalPairing failed: %v", err)
	}
	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("first StartWebApprovalPairing failed: %v", err)
	}
	if got := createCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 in-flight POST /api/pairing/request call, got %d", got)
	}
}

func TestV181WebPanelContainsSyncRoamingControls(t *testing.T) {
	for _, needle := range []string{
		`id="btnSyncRoamingFromRouter"`,
		`id="roamingSyncHint"`,
		`/api/roaming/sync-from-router`,
		`一键同步配置`,
	} {
		if !strings.Contains(panelBodyHTML, needle) && !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("expected WebPanel HTML/JS to contain %q", needle)
		}
	}
}
