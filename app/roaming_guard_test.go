package main

import (
	"bytes"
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

func TestProbeRouterIdentityChallengeSendsHostIDHeaderAndHandles404(t *testing.T) {
	const token = "tok-test-identity-001"
	const routerID = "gw-home-abc"
	const hostID = "host-pc-workstation-01"

	var gotHostID atomic.Value
	var mode atomic.Int32 // 0=ok, 1=404, 2=401, 3=500

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/pairing/router-identity" {
			http.NotFound(w, r)
			return
		}
		gotHostID.Store(r.Header.Get("X-Cairn-Host-ID"))
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case 2:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		case 3:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"restarting"}`))
		default:
			nonce := r.URL.Query().Get("nonce")
			sig := ComputeRouterIdentityHMAC(token, routerID, nonce)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"router_id": routerID,
				"nonce":     nonce,
				"hmac":      sig,
			})
		}
	}))
	defer srv.Close()

	rc := &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}

	// 1. Valid HMAC + X-Cairn-Host-ID header sent
	att, ok, cid, reason := probeRouterIdentityChallenge(context.Background(), rc, token, routerID, hostID, 2*time.Second)
	if !att || !ok || cid != routerID || reason != "" {
		t.Fatalf("expected valid challenge, got att=%v ok=%v cid=%q reason=%q", att, ok, cid, reason)
	}
	if v, _ := gotHostID.Load().(string); v != hostID {
		t.Fatalf("expected X-Cairn-Host-ID=%q, got %q", hostID, v)
	}

	// 2. HTTP 404 -> router_identity_unsupported, attempted=false
	mode.Store(1)
	att, ok, cid, reason = probeRouterIdentityChallenge(context.Background(), rc, token, routerID, hostID, 2*time.Second)
	if att || ok || cid != "" || !strings.HasPrefix(reason, "router_identity_unsupported") {
		t.Fatalf("expected 404 router_identity_unsupported, got att=%v ok=%v cid=%q reason=%q", att, ok, cid, reason)
	}

	// 3. HTTP 401 -> hmac_challenge_unauthorized, attempted=true
	mode.Store(2)
	att, ok, _, reason = probeRouterIdentityChallenge(context.Background(), rc, token, routerID, hostID, 2*time.Second)
	if !att || ok || !strings.HasPrefix(reason, "hmac_challenge_unauthorized") {
		t.Fatalf("expected 401 hmac_challenge_unauthorized, got att=%v ok=%v reason=%q", att, ok, reason)
	}

	// 4. HTTP 500 -> hmac_challenge_error, attempted=true
	mode.Store(3)
	att, ok, _, reason = probeRouterIdentityChallenge(context.Background(), rc, token, routerID, hostID, 2*time.Second)
	if !att || ok || !strings.HasPrefix(reason, "hmac_challenge_error") {
		t.Fatalf("expected 500 hmac_challenge_error, got att=%v ok=%v reason=%q", att, ok, reason)
	}
}

func TestRoamingGuardTransientChallengeErrorSchedulesBoundedRetry(t *testing.T) {
	const token = "tok-retry-001"
	const routerID = "gw-home-retry"

	var identityCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/router-identity":
			n := identityCalls.Add(1)
			if n <= 2 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"router restarting"}`))
				return
			}
			nonce := r.URL.Query().Get("nonce")
			sig := ComputeRouterIdentityHMAC(token, routerID, nonce)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"router_id": routerID,
				"nonce":     nonce,
				"hmac":      sig,
			})
		case "/api/ai-butler/roaming-profile":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"gateway_id":  routerID,
				"home_lan_ip": "192.168.101.1",
				"lan_fingerprint": map[string]any{
					"gateway_ip":  "192.168.101.1",
					"gateway_mac": "aa:bb:cc:dd:ee:ff",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "roaming_profile.json")
	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: token}
	m := NewRoamingGuardManager(cachePath, func() (string, int, *PairingCache) {
		return "192.168.101.1", 80, creds
	}, nil, nil)
	m.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	m.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
	m.localIPsFn = func() []string { return []string{"192.168.101.50"} }
	m.arpLookupFn = func(ip string) string { return "aa:bb:cc:dd:ee:ff" }
	m.netWatcherFn = func(ctx context.Context, onChange func()) (bool, <-chan struct{}) {
		done := make(chan struct{})
		close(done)
		return true, done // native event-driven mode -> 10m keepalive ticker
	}
	m.keepaliveInterval = 10 * time.Minute
	m.transitionRetryDelay = 40 * time.Millisecond
	m.transitionRetryMax = 5
	_ = m.SetHomeProfile(RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  routerID,
	})

	m.Start()
	defer m.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := m.Status()
		if st.State == RoamingStateAtHomeLAN && st.LANVerified {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	st := m.Status()
	t.Fatalf("expected short retry to recover from transient challenge error without 10m stall; calls=%d state=%q verified=%v reason=%q",
		identityCalls.Load(), st.State, st.LANVerified, st.LANMismatchReason)
}

func TestAppControllerBusConnectedTriggersRoamingProbeNow(t *testing.T) {
	a := &AppController{
		roaming: NewRoamingGuardManager(filepath.Join(t.TempDir(), "roam.json"), nil, nil, nil),
	}
	// Drain any buffered signal first
	select {
	case <-a.roaming.probeCh:
	default:
	}

	a.onBusStateChanged(BusStateConnected, "connected")

	select {
	case <-a.roaming.probeCh:
		// expected
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("expected onBusStateChanged(BusStateConnected) to trigger roaming.ProbeNow()")
	}
}

func TestRoamingRebindHomeEndpointAndAntiRiskRefresh(t *testing.T) {
	const token = "tok-rebind-001"
	const oldRouterID = "gw-old-router"
	const newRouterID = "gw-new-router"
	const newMAC = "11:22:33:44:55:66"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/pairing/router-identity":
			nonce := r.URL.Query().Get("nonce")
			sig := ComputeRouterIdentityHMAC(token, newRouterID, nonce)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"router_id": newRouterID,
				"nonce":     nonce,
				"hmac":      sig,
			})
		case "/api/ai-butler/roaming-profile":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"gateway_id":  newRouterID,
				"router_name": "Cairn-New",
				"home_lan_ip": "192.168.101.1",
				"lan_fingerprint": map[string]any{
					"gateway_ip":  "192.168.101.1",
					"gateway_mac": newMAC,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	canWriteFalse := false
	canWriteTrue := true
	activeCreds := &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   token,
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}

	cachePath := filepath.Join(t.TempDir(), "roam_rebind.json")
	roam := NewRoamingGuardManager(cachePath, func() (string, int, *PairingCache) {
		return "192.168.101.1", 80, activeCreds
	}, nil, nil)
	roam.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	roam.networkSnapFn = func() ([]string, []string) { return []string{"192.168.101.1"}, nil }
	roam.localIPsFn = func() []string { return []string{"192.168.101.50"} }
	roam.arpLookupFn = func(ip string) string { return newMAC }
	_ = roam.SetHomeProfile(RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: newMAC,
		GatewayID:  oldRouterID,
	})

	app := &AppController{
		routerIP:   "192.168.101.1",
		routerPort: 80,
		creds:      activeCreds,
		roaming:    roam,
		antiRisk:   NewAntiRiskGuardManager(),
		aiGuard:    NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true),
	}
	app.preflight = NewPreflightGuardManager(nil, nil, nil, nil, nil)
	app.repair = NewRepairManager(filepath.Join(t.TempDir(), "repair_backup.json"), nil)
	app.feed = NewDesktopFeedManager(nil, nil)
	roam.onStateEvaluated = func(st RoamingStatus, _ *RoamingHomeProfile) {
		app.syncAIGuardFromRoamingState(st)
	}

	// Initial check fails with gateway_id_mismatch -> ROAMING_FAIL_CLOSED
	st0 := app.GetRoamingStatus(context.Background(), true)
	if st0.LANVerified || !strings.HasPrefix(st0.LANMismatchReason, "gateway_id_mismatch") {
		t.Fatalf("expected initial gateway_id_mismatch, got verified=%v reason=%q", st0.LANVerified, st0.LANMismatchReason)
	}
	if gs := app.GetRoamingGuardStatus().GuardState; gs != GuardStateRoamingFailClosed {
		t.Fatalf("expected GuardState=%q, got %q", GuardStateRoamingFailClosed, gs)
	}

	wp := &WebPanelServer{app: app}

	// 1. Member (can_write=false) must be blocked with 403
	reqMember := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/rebind-home", bytes.NewBufferString(`{"confirm":true}`))
	reqMember.RemoteAddr = "127.0.0.1:54321"
	reqMember.Host = "127.0.0.1:18618"
	recMember := httptest.NewRecorder()
	wp.handleRoamingRebindHome(recMember, reqMember)
	if recMember.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for member rebind-home, got %d body=%s", recMember.Code, recMember.Body.String())
	}

	// 2. Admin (can_write=true) succeeds, updates home_profile, clears FAIL_CLOSED & lan_mismatch
	activeCreds.Role = "admin"
	activeCreds.CanWrite = &canWriteTrue
	reqAdmin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/rebind-home", bytes.NewBufferString(`{"confirm":true}`))
	reqAdmin.RemoteAddr = "127.0.0.1:54321"
	reqAdmin.Host = "127.0.0.1:18618"
	recAdmin := httptest.NewRecorder()
	wp.handleRoamingRebindHome(recAdmin, reqAdmin)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin rebind-home, got %d body=%s", recAdmin.Code, recAdmin.Body.String())
	}
	stAfter := app.GetRoamingStatus(context.Background(), false)
	if !stAfter.LANVerified || stAfter.State != RoamingStateAtHomeLAN {
		t.Fatalf("expected at_home_lan + LANVerified=true after rebind, got state=%q verified=%v reason=%q",
			stAfter.State, stAfter.LANVerified, stAfter.LANMismatchReason)
	}
	if gs := app.GetRoamingGuardStatus().GuardState; gs != GuardStateLANGuard {
		t.Fatalf("expected GuardState=%q after rebind, got %q", GuardStateLANGuard, gs)
	}
	if stAfter.HomeProfile == nil || stAfter.HomeProfile.GatewayID != newRouterID {
		t.Fatalf("expected updated home_profile gateway_id=%q, got %+v", newRouterID, stAfter.HomeProfile)
	}

	// 3. GET /api/anti-risk/alerts?refresh=1 returns LANVerified=true and no local:lan_mismatch alert
	reqAlerts := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/anti-risk/alerts?refresh=1", nil)
	recAlerts := httptest.NewRecorder()
	wp.handleAntiRiskAlerts(recAlerts, reqAlerts)
	if recAlerts.Code != http.StatusOK {
		t.Fatalf("expected 200 for alerts refresh, got %d", recAlerts.Code)
	}
	var alertsResp AntiRiskAlertsResponse
	if err := json.Unmarshal(recAlerts.Body.Bytes(), &alertsResp); err != nil {
		t.Fatalf("decode alerts resp: %v", err)
	}
	if !alertsResp.LANVerified {
		t.Fatalf("expected alertsResp.LANVerified=true after refresh")
	}
	for _, al := range alertsResp.Alerts {
		if al.ID == "local:lan_mismatch" {
			t.Fatalf("expected local:lan_mismatch to be cleared, still present: %+v", al)
		}
	}
}

func TestRebindHomeProfileRejectsSpoofedGatewayAndEmptyProfile(t *testing.T) {
	const token = "tok-rebind-sec-001"
	const legitID = "gw-legit-001"
	const legitMAC = "aa:bb:cc:dd:ee:01"

	var mode atomic.Int32 // 0=spoofed bad HMAC, 1=empty {} + 404
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/roaming-profile":
			w.Header().Set("Content-Type", "application/json")
			if mode.Load() == 0 {
				_, _ = w.Write([]byte(`{"gateway_id":"gw-evil-spoof","router_name":"Hotel-GW"}`))
			} else {
				_, _ = w.Write([]byte(`{}`))
			}
		case "/api/pairing/router-identity":
			if mode.Load() == 0 {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"router_id": "gw-evil-spoof",
					"nonce":     r.URL.Query().Get("nonce"),
					"hmac":      "0000000000000000000000000000000000000000000000000000000000000000",
				})
			} else {
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "roam_sec.json")
	creds := &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: token}
	m := NewRoamingGuardManager(cachePath, func() (string, int, *PairingCache) {
		return "192.168.101.1", 80, creds
	}, nil, nil)
	m.clientOverride = &RouterClient{HTTP: srv.Client(), BaseURL: srv.URL}
	m.arpLookupFn = func(ip string) string { return "ff:ee:dd:cc:bb:aa" }
	_ = m.SetHomeProfile(RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: legitMAC,
		GatewayID:  legitID,
	})

	// 1. Spoofed gateway with invalid HMAC must be rejected without modifying saved home_profile
	mode.Store(0)
	if err := m.RebindHomeProfile(context.Background()); err == nil {
		t.Fatalf("expected RebindHomeProfile to reject spoofed gateway with invalid HMAC")
	}
	m.mu.Lock()
	prof := cloneRoamingHomeProfile(m.homeProfile, false)
	m.mu.Unlock()
	if prof == nil || prof.GatewayID != legitID || prof.GatewayMAC != legitMAC {
		t.Fatalf("home_profile was corrupted by spoofed gateway: %+v", prof)
	}

	// 2. Empty {} response + 404 router-identity must be rejected without wiping GatewayID
	mode.Store(1)
	if err := m.RebindHomeProfile(context.Background()); err == nil {
		t.Fatalf("expected RebindHomeProfile to reject empty profile on legacy 404")
	}
	m.mu.Lock()
	prof2 := cloneRoamingHomeProfile(m.homeProfile, false)
	m.mu.Unlock()
	if prof2 == nil || prof2.GatewayID != legitID {
		t.Fatalf("home_profile GatewayID was wiped by empty response: %+v", prof2)
	}

	// 3. gateway_mac_unresolved is treated as transient so bounded short retry runs
	if !isTransientLANChallengeReason("gateway_mac_unresolved: ARP 未解析") {
		t.Fatalf("expected gateway_mac_unresolved to be classified as transient")
	}
}
