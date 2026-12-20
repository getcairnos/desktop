package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockRemoteLanRouter struct {
	mu            sync.Mutex
	routerID      string
	routerName    string
	virtualIP     string
	validCode     string
	expiredCode   string
	token         string
	deviceID      string
	configVersion int
	allowExitNode bool
	revoked       bool
	disabled      bool
	quickServices []RemoteLanQuickService
	bootstrapHits int32
	heartbeatHits int32
	lastHeartbeat map[string]any
	server        *httptest.Server
}

func newMockRemoteLanRouter(routerID, routerName, virtualIP string) *mockRemoteLanRouter {
	mr := &mockRemoteLanRouter{
		routerID:      routerID,
		routerName:    routerName,
		virtualIP:     virtualIP,
		validCode:     "839204",
		expiredCode:   "000000",
		token:         "crn_rl_live_" + routerID,
		deviceID:      "peer_pc_" + routerID,
		configVersion: 1,
		allowExitNode: true,
		quickServices: []RemoteLanQuickService{
			{ID: "svc_webui", Name: "打开路由器后台", Protocol: "http", Target: "http://" + virtualIP, Builtin: true},
			{ID: "svc_nas", Name: "工作室 NAS", Protocol: "https", Target: "https://192.168.101.50:5001"},
			{ID: "svc_rdp", Name: "主力机 RDP", Protocol: "rdp", Target: "192.168.101.88:3389"},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/remote-lan/client/pair", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			PairCode      string `json:"pair_code"`
			DeviceName    string `json:"device_name"`
			OS            string `json:"os"`
			ClientVersion string `json:"client_version"`
			PublicKey     string `json:"public_key"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mr.mu.Lock()
		defer mr.mu.Unlock()
		if req.PairCode == mr.expiredCode {
			writeJSON(w, http.StatusGone, map[string]any{"ok": false, "code": "PAIR_CODE_EXPIRED", "error": "配对码已过期"})
			return
		}
		if req.PairCode != mr.validCode {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "PAIR_CODE_INVALID", "error": "配对码无效"})
			return
		}
		if raw, err := base64.StdEncoding.DecodeString(req.PublicKey); err != nil || len(raw) != 32 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "PAIR_CODE_INVALID", "error": "invalid public_key"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"device_id":    mr.deviceID,
			"device_token": mr.token,
			"router": map[string]any{
				"router_id":   mr.routerID,
				"router_name": mr.routerName,
				"virtual_ip":  mr.virtualIP,
				"webui_url":   "http://" + mr.virtualIP,
			},
		})
	})

	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		mr.mu.Lock()
		revoked := mr.revoked
		disabled := mr.disabled
		wantTok := mr.token
		mr.mu.Unlock()
		if revoked || r.Header.Get("Authorization") != "Bearer "+wantTok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "code": "DEVICE_REVOKED", "error": "device revoked"})
			return false
		}
		if disabled {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "DEVICE_DISABLED", "error": "device disabled"})
			return false
		}
		return true
	}

	mux.HandleFunc("/api/remote-lan/client/bootstrap", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		atomic.AddInt32(&mr.bootstrapHits, 1)
		mr.mu.Lock()
		defer mr.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"router": map[string]any{
				"router_id":   mr.routerID,
				"router_name": mr.routerName,
				"virtual_ip":  mr.virtualIP,
				"webui_url":   "http://" + mr.virtualIP,
			},
			"tunnel": map[string]any{
				"assigned_ip":       "100.64.0.12/32",
				"router_public_key": "router-pubkey-base64",
				"endpoints":         []string{"192.168.101.1:51820"},
				"relay_endpoint":    "relay.example.net:443",
				"allowed_lan_cidrs": []string{"192.168.101.0/24"},
				"allow_exit_node":   mr.allowExitNode,
				"dns_servers":       []string{mr.virtualIP},
			},
			"quick_services": mr.quickServices,
			"config_version": mr.configVersion,
		})
	})

	mux.HandleFunc("/api/remote-lan/client/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		atomic.AddInt32(&mr.heartbeatHits, 1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mr.mu.Lock()
		mr.lastHeartbeat = body
		allowExit := mr.allowExitNode
		cfgVer := mr.configVersion
		mr.mu.Unlock()

		if tm, _ := body["traffic_mode"].(string); tm == "exit" && !allowExit {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "code": "EXIT_NODE_DENIED", "error": "出口权限未开启"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":              true,
			"config_version":  cfgVer,
			"allow_exit_node": allowExit,
		})
	})

	mr.server = httptest.NewServer(mux)
	return mr
}

func TestRemoteLanKeyPairPersistence(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "remote_lan_state.json")
	m1 := NewRemoteLanManager(statePath, "Test-PC", nil)
	defer m1.Stop()

	pub1 := m1.StatusSnapshot().PublicKey
	raw, err := base64.StdEncoding.DecodeString(pub1)
	if err != nil || len(raw) != 32 {
		t.Fatalf("expected valid 32-byte base64 Curve25519 pubkey, got %q (err=%v)", pub1, err)
	}

	m2 := NewRemoteLanManager(statePath, "Test-PC", nil)
	defer m2.Stop()
	if pub2 := m2.StatusSnapshot().PublicKey; pub2 != pub1 {
		t.Fatalf("expected persisted pubkey %q to survive restart, got %q", pub1, pub2)
	}
}

func TestRemoteLanPairBootstrapHeartbeatAndErrorHandling(t *testing.T) {
	mr := newMockRemoteLanRouter("rt_studio_01", "工作室-成蹊R1", "100.64.0.1")
	defer mr.server.Close()

	statePath := filepath.Join(t.TempDir(), "remote_lan_state.json")
	mgr := NewRemoteLanManager(statePath, "Work-Laptop", nil)
	mgr.heartbeatInterval = 40 * time.Millisecond
	defer mgr.Stop()

	ctx := context.Background()

	// 1. Invalid pair code -> 400 PAIR_CODE_INVALID
	_, err := mgr.Pair(ctx, mr.server.URL, "999999")
	var apiErr *RemoteLanAPIError
	if !errors.As(err, &apiErr) || apiErr.Code != "PAIR_CODE_INVALID" {
		t.Fatalf("expected PAIR_CODE_INVALID, got %v", err)
	}

	// 2. Expired pair code -> 410 PAIR_CODE_EXPIRED
	_, err = mgr.Pair(ctx, mr.server.URL, mr.expiredCode)
	if !errors.As(err, &apiErr) || apiErr.Code != "PAIR_CODE_EXPIRED" {
		t.Fatalf("expected PAIR_CODE_EXPIRED, got %v", err)
	}

	// 3. Valid pair -> auto bootstrap + connected + quick_services
	snap, err := mgr.Pair(ctx, mr.server.URL, mr.validCode)
	if err != nil {
		t.Fatalf("Pair failed: %v", err)
	}
	if snap.ActiveRouterID != "rt_studio_01" || snap.ActiveRouter == nil || snap.ActiveRouter.Status != RemoteLanStatusConnected {
		t.Fatalf("expected active connected router, got %+v", snap)
	}
	if len(snap.QuickServices) != 3 || snap.QuickServices[0].ID != "svc_webui" {
		t.Fatalf("expected 3 quick services with svc_webui first, got %+v", snap.QuickServices)
	}
	// Ensure DeviceToken is never serialized in StatusSnapshot
	snapBytes, _ := json.Marshal(snap)
	if strings.Contains(string(snapBytes), mr.token) {
		t.Fatalf("StatusSnapshot must not leak device_token")
	}

	// 4. ConfigVersion bump on router -> heartbeat automatically re-pulls bootstrap
	beforeHits := atomic.LoadInt32(&mr.bootstrapHits)
	mr.mu.Lock()
	mr.configVersion = 2
	mr.quickServices = append(mr.quickServices, RemoteLanQuickService{
		ID: "svc_ssh", Name: "开发机 SSH", Protocol: "ssh", Target: "root@192.168.101.99:22",
	})
	mr.mu.Unlock()

	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&mr.bootstrapHits) > beforeHits {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if atomic.LoadInt32(&mr.bootstrapHits) <= beforeHits {
		t.Fatalf("expected heartbeat config_version change to trigger automatic bootstrap")
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouter.ConfigVersion != 2 || len(snap.QuickServices) != 4 {
		t.Fatalf("expected synced config_version=2 and 4 quick_services, got %+v", snap.ActiveRouter)
	}

	// 5. Switch to exit mode succeeds while allow_exit_node=true
	snap, err = mgr.SetTrafficMode(ctx, RemoteLanTrafficExit)
	if err != nil || snap.TrafficMode != RemoteLanTrafficExit {
		t.Fatalf("expected traffic_mode=exit, got mode=%q err=%v", snap.TrafficMode, err)
	}

	// 6. Router disables exit permission -> SendHeartbeat gets 403 EXIT_NODE_DENIED -> auto fallback to "lan"
	mr.mu.Lock()
	mr.allowExitNode = false
	mr.mu.Unlock()

	hbErr := mgr.SendHeartbeat(ctx, "rt_studio_01")
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "EXIT_NODE_DENIED" {
		t.Fatalf("expected EXIT_NODE_DENIED, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.TrafficMode != RemoteLanTrafficLAN || snap.ActiveRouter.AllowExitNode {
		t.Fatalf("expected auto fallback to lan and allow_exit_node=false, got mode=%q allow=%v", snap.TrafficMode, snap.ActiveRouter.AllowExitNode)
	}

	// 7. Router disables device -> 403 DEVICE_DISABLED -> auto disconnect & mark disabled
	mr.mu.Lock()
	mr.disabled = true
	mr.mu.Unlock()
	hbErr = mgr.SendHeartbeat(ctx, "rt_studio_01")
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "DEVICE_DISABLED" {
		t.Fatalf("expected DEVICE_DISABLED, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.Routers[0].Status != RemoteLanStatusDisabled {
		t.Fatalf("expected disconnected + disabled status, got active=%q status=%q", snap.ActiveRouterID, snap.Routers[0].Status)
	}

	// Re-enable & reconnect, then revoke -> 401 DEVICE_REVOKED -> auto disconnect & mark revoked
	mr.mu.Lock()
	mr.disabled = false
	mr.mu.Unlock()
	if _, err := mgr.Connect(ctx, "rt_studio_01"); err != nil {
		t.Fatalf("reconnect after re-enable failed: %v", err)
	}
	mr.mu.Lock()
	mr.revoked = true
	mr.mu.Unlock()
	hbErr = mgr.SendHeartbeat(ctx, "rt_studio_01")
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "DEVICE_REVOKED" {
		t.Fatalf("expected DEVICE_REVOKED, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.Routers[0].Status != RemoteLanStatusRevoked {
		t.Fatalf("expected disconnected + revoked status, got active=%q status=%q", snap.ActiveRouterID, snap.Routers[0].Status)
	}
}

func TestRemoteLanMultiRouterSingleActiveSwitchAndUnbind(t *testing.T) {
	r1 := newMockRemoteLanRouter("rt_studio", "工作室-成蹊R1", "100.64.0.1")
	defer r1.server.Close()
	r2 := newMockRemoteLanRouter("rt_home", "家里-成蹊TR3000", "100.64.0.2")
	defer r2.server.Close()

	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "state.json"), "Laptop", nil)
	mgr.heartbeatInterval = 10 * time.Second
	defer mgr.Stop()

	ctx := context.Background()
	if _, err := mgr.Pair(ctx, r1.server.URL, r1.validCode); err != nil {
		t.Fatalf("pair r1 failed: %v", err)
	}
	if _, err := mgr.Pair(ctx, r2.server.URL, r2.validCode); err != nil {
		t.Fatalf("pair r2 failed: %v", err)
	}

	snap := mgr.StatusSnapshot()
	if len(snap.Routers) != 2 || snap.ActiveRouterID != "rt_home" {
		t.Fatalf("expected 2 routers with rt_home active, got %+v", snap)
	}
	connectedCount := 0
	for _, r := range snap.Routers {
		if r.Status == RemoteLanStatusConnected {
			connectedCount++
		}
	}
	if connectedCount != 1 {
		t.Fatalf("expected strictly 1 active connection, got %d", connectedCount)
	}

	// Switch back to r1
	snap, err := mgr.Connect(ctx, "rt_studio")
	if err != nil {
		t.Fatalf("switch to r1 failed: %v", err)
	}
	if snap.ActiveRouterID != "rt_studio" {
		t.Fatalf("expected rt_studio active, got %q", snap.ActiveRouterID)
	}

	// Unbind r1
	snap, err = mgr.Unbind("rt_studio")
	if err != nil {
		t.Fatalf("unbind r1 failed: %v", err)
	}
	if len(snap.Routers) != 1 || snap.ActiveRouterID != "" {
		t.Fatalf("expected 1 remaining router and no active connection, got %+v", snap)
	}
}

func TestRemoteLanQuickServiceProtocolDispatchAndSecurity(t *testing.T) {
	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "state.json"), "Laptop", nil)
	defer mgr.Stop()

	var capturedName string
	var capturedArgs []string
	mgr.launchCmdFn = func(name string, args ...string) error {
		capturedName = name
		capturedArgs = append([]string(nil), args...)
		return nil
	}

	cases := []struct {
		proto    string
		target   string
		wantCmd  string
		wantPart string
	}{
		{"http", "http://100.64.0.1", "rundll32.exe", "http://100.64.0.1"},
		{"https", "https://192.168.101.50:5001", "rundll32.exe", "https://192.168.101.50:5001"},
		{"rdp", "192.168.101.88:3389", "mstsc.exe", "/v:192.168.101.88:3389"},
		{"ssh", "root@192.168.101.99:2222", "", "root@192.168.101.99"},
		{"smb", "smb://192.168.101.50/share", "explorer.exe", `\\192.168.101.50\share`},
	}

	for _, tc := range cases {
		capturedName = ""
		capturedArgs = nil
		if _, err := mgr.LaunchQuickService("", tc.proto, tc.target); err != nil {
			t.Fatalf("LaunchQuickService(%s, %s) failed: %v", tc.proto, tc.target, err)
		}
		if tc.wantCmd != "" && capturedName != tc.wantCmd {
			t.Fatalf("proto=%s expected cmd %q, got %q (args=%v)", tc.proto, tc.wantCmd, capturedName, capturedArgs)
		}
		joined := strings.Join(capturedArgs, " ")
		if !strings.Contains(joined, tc.wantPart) {
			t.Fatalf("proto=%s expected args containing %q, got %v", tc.proto, tc.wantPart, capturedArgs)
		}
	}

	// Shell injection attempts must be rejected
	if _, err := mgr.LaunchQuickService("", "rdp", "192.168.101.88 & calc.exe"); err == nil {
		t.Fatalf("expected shell injection target to be rejected")
	}
	if _, err := mgr.LaunchQuickService("", "ftp", "ftp://192.168.101.1"); err == nil {
		t.Fatalf("expected unsupported protocol to be rejected")
	}
}

func TestWebPanelRemoteLanHTTPHandlersAndUI(t *testing.T) {
	mr := newMockRemoteLanRouter("rt_panel_01", "办公室-成蹊R1", "100.64.0.1")
	defer mr.server.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	app.remoteLan = NewRemoteLanManager(filepath.Join(t.TempDir(), "rl.json"), "Panel-PC", nil)
	app.remoteLan.heartbeatInterval = 10 * time.Second
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// Verify UI contains new Remote LAN section elements alongside existing elements
	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, must := range []string{
		`id="popoverRemoteLanCard"`,
		`id="roamingAdvancedDrawer"`,
		`id="btnRlModeLan"`,
		`id="btnRlModeExit"`,
		`id="rlQuickServicesList"`,
		`id="btnToggleRlPair"`,
		`id="rlPairRouterUrlInput"`,
		`id="rlPairCodeInput"`,
		`id="chkRemoteLanAutoConnect"`,
		`width: 436px`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("WebPanel HTML missing expected Remote LAN element %s", must)
		}
	}
	for _, forbidden := range []string{`id="rlRoutersList"`, `id="rlStatusPill"`, `id="rlHintText"`} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("WebPanel HTML must not render duplicate fake-green Remote LAN element %s", forbidden)
		}
	}

	// Pair via local API
	pairReq, _ := json.Marshal(map[string]string{
		"router_url": mr.server.URL,
		"pair_code":  mr.validCode,
	})
	pResp, err := http.Post(wp.URL()+"/api/remote-lan/pair", "application/json", bytes.NewReader(pairReq))
	if err != nil {
		t.Fatalf("POST /api/remote-lan/pair failed: %v", err)
	}
	defer pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(pResp.Body)
		t.Fatalf("expected 200 OK from pair, got %d: %s", pResp.StatusCode, string(raw))
	}

	// Status via local API
	sResp, err := http.Get(wp.URL() + "/api/remote-lan/status")
	if err != nil {
		t.Fatalf("GET /api/remote-lan/status failed: %v", err)
	}
	defer sResp.Body.Close()
	var snap RemoteLanStatusSnapshot
	if err := json.NewDecoder(sResp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode status failed: %v", err)
	}
	if snap.ActiveRouterID != "rt_panel_01" || len(snap.QuickServices) != 3 {
		t.Fatalf("unexpected local API status snapshot: %+v", snap)
	}
}

func TestRemoteLanLiveRouterE2E(t *testing.T) {
	if os.Getenv("CAIRN_LIVE_E2E") != "1" {
		t.Skip("set CAIRN_LIVE_E2E=1 to run live E2E against http://192.168.101.1")
	}
	routerURL := "http://192.168.101.1"
	httpClient := &http.Client{Timeout: 8 * time.Second}

	// 1. Generate 6-digit pair_code from live router
	pcResp, err := httpClient.Post(routerURL+"/api/remote-lan/pair-code", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST /api/remote-lan/pair-code failed: %v", err)
	}
	defer pcResp.Body.Close()
	var pcBody struct {
		OK       bool   `json:"ok"`
		PairCode string `json:"pair_code"`
	}
	if err := json.NewDecoder(pcResp.Body).Decode(&pcBody); err != nil || !pcBody.OK || pcBody.PairCode == "" {
		t.Fatalf("unexpected pair-code response: status=%d body=%+v err=%v", pcResp.StatusCode, pcBody, err)
	}
	t.Logf("Live router generated pair_code=%s", pcBody.PairCode)

	// 2. Pair using real RemoteLanManager (triggers pair -> bootstrap -> initial heartbeat)
	mgr := NewRemoteLanManager(filepath.Join(t.TempDir(), "live_rl.json"), "CairnHelper-E2E-Test", nil)
	mgr.heartbeatInterval = 25 * time.Second
	defer mgr.Stop()

	ctx := context.Background()
	snap, err := mgr.Pair(ctx, routerURL, pcBody.PairCode)
	if err != nil {
		t.Fatalf("live Pair failed: %v", err)
	}
	if snap.ActiveRouter == nil || snap.ActiveRouter.Status != RemoteLanStatusConnected {
		t.Fatalf("expected active connected live router, got %+v", snap)
	}
	deviceID := snap.ActiveRouter.DeviceID
	routerID := snap.ActiveRouterID
	t.Logf("Paired device_id=%s router_id=%s name=%s quick_services=%d", deviceID, routerID, snap.ActiveRouter.RouterName, len(snap.QuickServices))

	// Always clean up peer on router even if assertions fail
	cleaned := false
	cleanupPeer := func() {
		if cleaned || deviceID == "" {
			return
		}
		req, _ := http.NewRequest(http.MethodDelete, routerURL+"/api/remote-lan/peers/"+deviceID, nil)
		req.Header.Set("Origin", routerURL)
		if resp, dErr := httpClient.Do(req); dErr == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				cleaned = true
			}
		}
	}
	defer cleanupPeer()

	if len(snap.QuickServices) == 0 || snap.QuickServices[0].ID != "svc_webui" {
		t.Fatalf("expected quick_services starting with svc_webui, got %+v", snap.QuickServices)
	}

	// 3. Verify peer appears as online client in GET /api/remote-lan/peers
	peersResp, err := httpClient.Get(routerURL + "/api/remote-lan/peers")
	if err != nil {
		t.Fatalf("GET /api/remote-lan/peers failed: %v", err)
	}
	defer peersResp.Body.Close()
	var peersBody struct {
		OK    bool `json:"ok"`
		Peers []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			Type          string `json:"type"`
			Online        bool   `json:"online"`
			AllowExitNode bool   `json:"allow_exit_node"`
		} `json:"peers"`
	}
	if err := json.NewDecoder(peersResp.Body).Decode(&peersBody); err != nil {
		t.Fatalf("decode peers failed: %v", err)
	}
	foundOnline := false
	for _, p := range peersBody.Peers {
		if p.ID == deviceID && p.Type == "client" && p.Online {
			foundOnline = true
			t.Logf("Verified peer in router table: id=%s type=%s online=%v allow_exit_node=%v", p.ID, p.Type, p.Online, p.AllowExitNode)
			break
		}
	}
	if !foundOnline {
		t.Fatalf("expected peer %s (client, online=true) in live router peers: %+v", deviceID, peersBody.Peers)
	}

	// 4. Verify EXIT_NODE_DENIED fallback:
	// First enable exit on router, switch client to exit, then disable exit on router and verify heartbeat triggers EXIT_NODE_DENIED fallback to lan.
	patchPeer := func(payload string) {
		req, _ := http.NewRequest(http.MethodPatch, routerURL+"/api/remote-lan/peers/"+deviceID, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", routerURL)
		resp, pErr := httpClient.Do(req)
		if pErr != nil {
			t.Fatalf("PATCH peer failed: %v", pErr)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("PATCH peer returned status %d", resp.StatusCode)
		}
	}
	patchPeer(`{"allow_exit_node":true}`)
	if err := mgr.Bootstrap(ctx, routerID); err != nil {
		t.Fatalf("bootstrap after enabling exit failed: %v", err)
	}
	if snap, err = mgr.SetTrafficMode(ctx, RemoteLanTrafficExit); err != nil || snap.TrafficMode != RemoteLanTrafficExit {
		t.Fatalf("expected traffic_mode=exit after enabling permission, got mode=%q err=%v", snap.TrafficMode, err)
	}
	patchPeer(`{"allow_exit_node":false}`)
	hbErr := mgr.SendHeartbeat(ctx, routerID)
	var apiErr *RemoteLanAPIError
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "EXIT_NODE_DENIED" {
		t.Fatalf("expected EXIT_NODE_DENIED from live router, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.TrafficMode != RemoteLanTrafficLAN {
		t.Fatalf("expected auto fallback to lan after EXIT_NODE_DENIED, got %q", snap.TrafficMode)
	}
	t.Logf("Verified EXIT_NODE_DENIED auto fallback to traffic_mode=%s", snap.TrafficMode)

	// 4.5 Verify DEVICE_DISABLED auto disconnect after PATCH disabled=true
	patchPeer(`{"disabled":true}`)
	hbErr = mgr.SendHeartbeat(ctx, routerID)
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "DEVICE_DISABLED" {
		t.Fatalf("expected DEVICE_DISABLED after disabling peer, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.Routers[0].Status != RemoteLanStatusDisabled {
		t.Fatalf("expected auto disconnect + status=disabled, got active=%q status=%q", snap.ActiveRouterID, snap.Routers[0].Status)
	}
	t.Logf("Verified DEVICE_DISABLED auto disconnect (status=%s)", snap.Routers[0].Status)

	// 5. Verify DEVICE_REVOKED auto disconnect after DELETE peer on router
	cleanupPeer()
	hbErr = mgr.SendHeartbeat(ctx, routerID)
	if !errors.As(hbErr, &apiErr) || apiErr.Code != "DEVICE_REVOKED" {
		t.Fatalf("expected DEVICE_REVOKED after peer removal, got %v", hbErr)
	}
	snap = mgr.StatusSnapshot()
	if snap.ActiveRouterID != "" || snap.Routers[0].Status != RemoteLanStatusRevoked {
		t.Fatalf("expected auto disconnect + status=revoked, got active=%q status=%q", snap.ActiveRouterID, snap.Routers[0].Status)
	}
	t.Logf("Verified DEVICE_REVOKED auto disconnect (status=%s)", snap.Routers[0].Status)
}
