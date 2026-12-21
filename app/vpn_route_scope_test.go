package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"
)

func TestMibIPForwardRow2SizeAndRoutePrefixClassification(t *testing.T) {
	if sz := unsafe.Sizeof(mibIPForwardRow2{}); sz != 104 {
		t.Fatalf("expected mibIPForwardRow2 size 104 bytes, got %d", sz)
	}

	makeV4Row := func(ip [4]byte, prefixLen uint8, ifIdx uint32) mibIPForwardRow2 {
		var row mibIPForwardRow2
		row.InterfaceIndex = ifIdx
		row.ValidLifetime = 0xFFFFFFFF
		row.Metric = 10
		binary.LittleEndian.PutUint16(row.DestinationPrefix[0:2], afInet)
		copy(row.DestinationPrefix[4:8], ip[:])
		row.DestinationPrefixLen = prefixLen
		return row
	}
	makeV6Row := func(ip [16]byte, prefixLen uint8, ifIdx uint32) mibIPForwardRow2 {
		var row mibIPForwardRow2
		row.InterfaceIndex = ifIdx
		row.ValidLifetime = 0xFFFFFFFF
		row.Metric = 10
		binary.LittleEndian.PutUint16(row.DestinationPrefix[0:2], afInet6)
		copy(row.DestinationPrefix[8:24], ip[:])
		row.DestinationPrefixLen = prefixLen
		return row
	}

	// IPv4 default & split-default routes MUST be detected as public default routes
	r0 := makeV4Row([4]byte{0, 0, 0, 0}, 0, 11)
	if !isRowPublicDefaultRoute(&r0) {
		t.Fatalf("expected 0.0.0.0/0 to be detected as public default route")
	}
	rSplit1 := makeV4Row([4]byte{0, 0, 0, 0}, 1, 12)
	if !isRowPublicDefaultRoute(&rSplit1) {
		t.Fatalf("expected 0.0.0.0/1 to be detected as public default route")
	}
	rSplit2 := makeV4Row([4]byte{128, 0, 0, 0}, 1, 13)
	if !isRowPublicDefaultRoute(&rSplit2) {
		t.Fatalf("expected 128.0.0.0/1 to be detected as public default route")
	}

	// Private / CGNAT routes MUST NOT be detected as public default routes
	rCGNAT := makeV4Row([4]byte{100, 64, 0, 0}, 10, 14)
	if isRowPublicDefaultRoute(&rCGNAT) {
		t.Fatalf("expected 100.64.0.0/10 NOT to be public default route")
	}
	rLAN := makeV4Row([4]byte{192, 168, 101, 0}, 24, 15)
	if isRowPublicDefaultRoute(&rLAN) {
		t.Fatalf("expected 192.168.101.0/24 NOT to be public default route")
	}

	// IPv6 default & split-default routes MUST be detected
	v6Zero := makeV6Row([16]byte{}, 0, 21)
	if !isRowPublicDefaultRoute(&v6Zero) {
		t.Fatalf("expected ::/0 to be detected as public default route")
	}
	v6Split1 := makeV6Row([16]byte{}, 1, 22)
	if !isRowPublicDefaultRoute(&v6Split1) {
		t.Fatalf("expected ::/1 to be detected as public default route")
	}
	var highHalf [16]byte
	highHalf[0] = 0x80
	v6Split2 := makeV6Row(highHalf, 1, 23)
	if !isRowPublicDefaultRoute(&v6Split2) {
		t.Fatalf("expected 8000::/1 to be detected as public default route")
	}
	var ula [16]byte
	ula[0] = 0xfd
	v6ULA := makeV6Row(ula, 8, 24)
	if isRowPublicDefaultRoute(&v6ULA) {
		t.Fatalf("expected fd00::/8 NOT to be public default route")
	}

	// Loopback / expired / unreachable rows MUST be ignored
	rLoop := makeV4Row([4]byte{0, 0, 0, 0}, 0, 11)
	rLoop.Loopback = 1
	if isRowPublicDefaultRoute(&rLoop) {
		t.Fatalf("expected loopback route to be excluded")
	}
	rExpired := makeV4Row([4]byte{0, 0, 0, 0}, 0, 11)
	rExpired.ValidLifetime = 0
	if isRowPublicDefaultRoute(&rExpired) {
		t.Fatalf("expected expired route (ValidLifetime=0) to be excluded")
	}
	rUnreach := makeV4Row([4]byte{0, 0, 0, 0}, 0, 11)
	rUnreach.Metric = routeMetricUnreachable
	if isRowPublicDefaultRoute(&rUnreach) {
		t.Fatalf("expected unreachable route (Metric=0xFFFFFFFF) to be excluded")
	}

	// Live Windows GetIpForwardTable2 call should succeed cleanly without error
	hijacks, ok := queryPublicDefaultRouteInterfaces()
	if !ok {
		t.Fatalf("expected live GetIpForwardTable2 to succeed on Windows")
	}
	if hijacks == nil {
		t.Fatalf("expected non-nil map from queryPublicDefaultRouteInterfaces")
	}
}

func TestLayer1RouteScope_EaseTunPrivateOnlyNoCriticalAlert(t *testing.T) {
	adapters := []AdapterItem{
		{Name: "Ethernet", Description: "Intel I225-V", Status: "Up", InterfaceIndex: 1, HijacksPublicRoute: true, RouteScope: RouteScopePublicDefault},
		{Name: "easetun0", Description: "EaseTun NAS Virtual Adapter", Status: "Up", InterfaceIndex: 20, HijacksPublicRoute: false, RouteScope: RouteScopePrivateOnly},
	}

	vpnCheck := DetectVpnAdapters(adapters)
	if vpnCheck.HasConflict {
		t.Fatalf("expected pure private_only easetun0 NOT to set HasConflict=true, got %+v", vpnCheck)
	}
	if len(vpnCheck.PrivateOnlyAdapters) != 1 || vpnCheck.PrivateOnlyAdapters[0].Name != "easetun0" {
		t.Fatalf("expected easetun0 in PrivateOnlyAdapters, got %+v", vpnCheck.PrivateOnlyAdapters)
	}
	if !strings.Contains(vpnCheck.PrivateOnlySummary, "私网虚拟网卡") || !strings.Contains(vpnCheck.PrivateOnlySummary, "easetun0") {
		t.Fatalf("expected white-box private summary mentioning easetun0, got %q", vpnCheck.PrivateOnlySummary)
	}

	conflicting, priv := FilterConflictingVPNAdaptersWithTrusted(adapters, false, nil)
	if len(conflicting) != 0 {
		t.Fatalf("expected 0 conflicting adapters for private_only easetun0, got %+v", conflicting)
	}
	if len(priv) != 1 || priv[0].Name != "easetun0" || priv[0].RouteScope != RouteScopePrivateOnly {
		t.Fatalf("expected easetun0 in privateOnly list, got %+v", priv)
	}

	mgr := NewAntiRiskGuardManager()
	resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			VpnTun:              vpnCheck,
			ConflictingAdapters: conflicting,
			PrivateVPNAdapters:  priv,
		},
	})
	for _, card := range resp.Alerts {
		if card.ID == "local:vpn_tun" {
			t.Fatalf("did NOT expect local:vpn_tun critical card for private_only easetun0, got %+v", card)
		}
	}
}

func TestLayer1RouteScope_PublicDefaultTriggersCriticalAlert(t *testing.T) {
	adapters := []AdapterItem{
		{Name: "WireGuard", Description: "WireGuard Tunnel", Status: "Up", InterfaceIndex: 30, HijacksPublicRoute: true, RouteScope: RouteScopePublicDefault},
		{Name: "easetun0", Description: "EaseTun NAS", Status: "Up", InterfaceIndex: 20, HijacksPublicRoute: false, RouteScope: RouteScopePrivateOnly},
	}

	conflicting, priv := FilterConflictingVPNAdaptersWithTrusted(adapters, false, nil)
	if len(conflicting) != 1 || conflicting[0].Name != "WireGuard" || !conflicting[0].HijacksPublicRoute {
		t.Fatalf("expected only WireGuard in conflicting adapters, got %+v", conflicting)
	}
	if len(priv) != 1 || priv[0].Name != "easetun0" {
		t.Fatalf("expected easetun0 in privateOnly, got %+v", priv)
	}

	mgr := NewAntiRiskGuardManager()
	resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			ConflictingAdapters: conflicting,
			PrivateVPNAdapters:  priv,
		},
	})
	if len(resp.Alerts) != 1 || resp.Alerts[0].ID != "local:vpn_tun" || resp.Alerts[0].Severity != "critical" {
		t.Fatalf("expected 1 critical local:vpn_tun alert, got %+v", resp.Alerts)
	}
	hasTrustBtn := false
	for _, act := range resp.Alerts[0].Actions {
		if act.Kind == "trust_adapter" {
			hasTrustBtn = true
		}
	}
	if !hasTrustBtn {
		t.Fatalf("expected untrusted adapter card to include trust_adapter action, got %+v", resp.Alerts[0].Actions)
	}
}

func TestLayer2TrustedAdapters_PersistenceAndGuardrail(t *testing.T) {
	tmpDir := t.TempDir()
	settingsPath := filepath.Join(tmpDir, "helper_settings.json")

	// Normalization: case-insensitive dedup + trim + max cap
	raw := []string{"  Tailscale ", "tailscale", "easetun0", "", strings.Repeat("x", 200)}
	norm := NormalizeTrustedVirtualAdapters(raw)
	if len(norm) != 3 || norm[0] != "Tailscale" || norm[1] != "easetun0" || len(norm[2]) != MaxTrustedVirtualAdapterLen {
		t.Fatalf("unexpected normalized trusted adapters: %+v", norm)
	}

	// Round-trip persistence in HelperSettings
	s := ReadHelperSettingsAt(settingsPath)
	s.TrustedVirtualAdapters = []string{"Tailscale", "easetun0", "TAILSCALE"}
	if err := SaveHelperSettingsAt(settingsPath, s); err != nil {
		t.Fatalf("SaveHelperSettingsAt failed: %v", err)
	}
	reloaded := ReadHelperSettingsAt(settingsPath)
	if len(reloaded.TrustedVirtualAdapters) != 2 || reloaded.TrustedVirtualAdapters[0] != "Tailscale" || reloaded.TrustedVirtualAdapters[1] != "easetun0" {
		t.Fatalf("unexpected reloaded trusted_virtual_adapters: %+v", reloaded.TrustedVirtualAdapters)
	}

	// 1) Trusted adapter in "unknown" state (e.g. route table failed) is silently ignored
	unknownAdapters := []AdapterItem{
		{Name: "Tailscale", Description: "Tailscale Tunnel", Status: "Up", RouteScope: RouteScopeUnknown, HijacksPublicRoute: false},
	}
	conflicting, _ := FilterConflictingVPNAdaptersWithTrusted(unknownAdapters, false, reloaded.TrustedVirtualAdapters)
	if len(conflicting) != 0 {
		t.Fatalf("expected trusted unknown-scope adapter to be suppressed, got %+v", conflicting)
	}

	// 2) SAFETY GUARDRAIL: Trusted adapter later enables Exit Node (HijacksPublicRoute == true) -> MUST re-alert!
	exitNodeAdapters := []AdapterItem{
		{Name: "Tailscale", Description: "Tailscale Tunnel", Status: "Up", InterfaceIndex: 42, HijacksPublicRoute: true, RouteScope: RouteScopePublicDefault},
	}
	conflicting2, _ := FilterConflictingVPNAdaptersWithTrusted(exitNodeAdapters, false, reloaded.TrustedVirtualAdapters)
	if len(conflicting2) != 1 || !conflicting2[0].Trusted || !conflicting2[0].HijacksPublicRoute {
		t.Fatalf("expected trusted adapter hijacking public default route to trigger guardrail, got %+v", conflicting2)
	}

	mgr := NewAntiRiskGuardManager()
	resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
		LocalConflicts: LocalOSConflictSnapshot{
			ConflictingAdapters: conflicting2,
		},
	})
	if len(resp.Alerts) != 1 || resp.Alerts[0].ID != "local:vpn_tun" || resp.Alerts[0].Severity != "critical" {
		t.Fatalf("expected guardrail critical alert for trusted hijacking adapter, got %+v", resp.Alerts)
	}
	card := resp.Alerts[0]
	if !strings.Contains(card.RiskExplanation, "已信任的虚拟网卡") || !strings.Contains(card.RiskExplanation, "公网默认路由") {
		t.Fatalf("expected guardrail explanation, got %q", card.RiskExplanation)
	}
	for _, act := range card.Actions {
		if act.Kind == "trust_adapter" {
			t.Fatalf("guardrail alert for already-trusted adapter MUST NOT show trust_adapter button again, got %+v", card.Actions)
		}
	}
}

func TestWebPanelTrustedAdaptersAPI_OriginGuardAndRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmpDir, "helper_settings.json")
	app.trustedVirtualAdapters = nil

	// Wire a deterministic conflict collector simulating an unknown-scope virtual adapter
	app.repair.collectFn = func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
		ads := []AdapterItem{
			{Name: "ZeroTier One", Description: "ZeroTier Virtual Port", Status: "Up", RouteScope: RouteScopeUnknown, HijacksPublicRoute: false},
		}
		conf, priv := FilterConflictingVPNAdaptersWithTrusted(ads, ownRoamingActive, app.GetTrustedVirtualAdapters())
		return LocalOSConflictSnapshot{
			VpnTun:              DetectVpnAdapters(ads),
			ConflictingAdapters: conf,
			PrivateVPNAdapters:  priv,
			AnyConflict:         len(conf) > 0,
		}
	}

	wp := &WebPanelServer{
		app:  app,
		port: 19991,
		url:  "http://127.0.0.1:19991",
	}

	// Initially alert should be present
	initialAlerts := app.GetAntiRiskAlerts()
	if len(initialAlerts.Alerts) == 0 || initialAlerts.Alerts[0].ID != "local:vpn_tun" {
		t.Fatalf("expected initial local:vpn_tun alert, got %+v", initialAlerts.Alerts)
	}

	// 1. Cross-site Origin MUST be rejected with 403
	reqBad := httptest.NewRequest(http.MethodPost, "/api/settings/trusted-adapters", bytes.NewBufferString(`{"action":"add","adapter":"ZeroTier One"}`))
	reqBad.RemoteAddr = "127.0.0.1:54321"
	reqBad.Host = "127.0.0.1:19991"
	reqBad.Header.Set("Origin", "https://evil.example.com")
	recBad := httptest.NewRecorder()
	wp.handleTrustedVirtualAdapters(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site Origin, got %d: %s", recBad.Code, recBad.Body.String())
	}

	// 2. Valid same-origin POST add
	reqAdd := httptest.NewRequest(http.MethodPost, "/api/settings/trusted-adapters", bytes.NewBufferString(`{"action":"add","adapter":"ZeroTier One"}`))
	reqAdd.RemoteAddr = "127.0.0.1:54321"
	reqAdd.Host = "127.0.0.1:19991"
	reqAdd.Header.Set("Origin", "http://127.0.0.1:19991")
	recAdd := httptest.NewRecorder()
	wp.handleTrustedVirtualAdapters(recAdd, reqAdd)
	if recAdd.Code != http.StatusOK {
		t.Fatalf("expected 200 on add, got %d: %s", recAdd.Code, recAdd.Body.String())
	}
	var addResp struct {
		OK                     bool                   `json:"ok"`
		TrustedVirtualAdapters []string               `json:"trusted_virtual_adapters"`
		Alerts                 AntiRiskAlertsResponse `json:"alerts"`
		Status                 StatusSnapshot         `json:"status"`
	}
	if err := json.Unmarshal(recAdd.Body.Bytes(), &addResp); err != nil {
		t.Fatalf("unmarshal addResp: %v", err)
	}
	if !addResp.OK || len(addResp.TrustedVirtualAdapters) != 1 || addResp.TrustedVirtualAdapters[0] != "ZeroTier One" {
		t.Fatalf("unexpected addResp trusted list: %+v", addResp)
	}
	if len(addResp.Alerts.Alerts) != 0 {
		t.Fatalf("expected local:vpn_tun alert to clear after trusting unknown-scope adapter, got %+v", addResp.Alerts.Alerts)
	}
	if len(addResp.Status.TrustedVirtualAdapters) != 1 || addResp.Status.TrustedVirtualAdapters[0] != "ZeroTier One" {
		t.Fatalf("expected status snapshot to include trusted_virtual_adapters, got %+v", addResp.Status.TrustedVirtualAdapters)
	}

	// Verify disk persistence
	persisted := ReadHelperSettingsAt(app.settingsPath)
	if len(persisted.TrustedVirtualAdapters) != 1 || persisted.TrustedVirtualAdapters[0] != "ZeroTier One" {
		t.Fatalf("expected persisted trusted_virtual_adapters on disk, got %+v", persisted.TrustedVirtualAdapters)
	}

	// 3. Valid same-origin POST remove -> restores detection
	reqRem := httptest.NewRequest(http.MethodPost, "/api/settings/trusted-adapters", bytes.NewBufferString(`{"action":"remove","adapter":"zerotier one"}`))
	reqRem.RemoteAddr = "127.0.0.1:54321"
	reqRem.Host = "127.0.0.1:19991"
	reqRem.Header.Set("Origin", "http://127.0.0.1:19991")
	recRem := httptest.NewRecorder()
	wp.handleTrustedVirtualAdapters(recRem, reqRem)
	if recRem.Code != http.StatusOK {
		t.Fatalf("expected 200 on remove, got %d: %s", recRem.Code, recRem.Body.String())
	}
	var remResp struct {
		OK                     bool                   `json:"ok"`
		TrustedVirtualAdapters []string               `json:"trusted_virtual_adapters"`
		Alerts                 AntiRiskAlertsResponse `json:"alerts"`
	}
	if err := json.Unmarshal(recRem.Body.Bytes(), &remResp); err != nil {
		t.Fatalf("unmarshal remResp: %v", err)
	}
	if !remResp.OK || len(remResp.TrustedVirtualAdapters) != 0 {
		t.Fatalf("expected empty trusted list after remove, got %+v", remResp)
	}
	if len(remResp.Alerts.Alerts) != 1 || remResp.Alerts.Alerts[0].ID != "local:vpn_tun" {
		t.Fatalf("expected local:vpn_tun alert to reappear after remove, got %+v", remResp.Alerts.Alerts)
	}
}
