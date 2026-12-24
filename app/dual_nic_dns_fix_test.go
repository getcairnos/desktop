package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type mockDualNICDNSOps struct {
	nics               []ActiveNICDNSInfo
	disconnectCalls    []string
	connectCalls       []DisconnectedWiFiBackup
	resetDHCPCalls     []string
	setStaticCalls     []DNSAdapterBackup
	flushCount         int
	disconnectErr      error
	connectErr         error
	resetDHCPErr       error
	setStaticErr       error
	onDisconnectMutate bool
	onResetDNSMutate   bool
}

func (m *mockDualNICDNSOps) ListActiveNICs(ctx context.Context) ([]ActiveNICDNSInfo, error) {
	out := make([]ActiveNICDNSInfo, len(m.nics))
	copy(out, m.nics)
	return out, nil
}

func (m *mockDualNICDNSOps) DisconnectWiFi(ctx context.Context, ifaceName string) error {
	m.disconnectCalls = append(m.disconnectCalls, ifaceName)
	if m.disconnectErr != nil {
		return m.disconnectErr
	}
	if m.onDisconnectMutate {
		var filtered []ActiveNICDNSInfo
		for _, n := range m.nics {
			if strings.EqualFold(n.Name, ifaceName) {
				continue
			}
			filtered = append(filtered, n)
		}
		m.nics = filtered
	}
	return nil
}

func (m *mockDualNICDNSOps) ConnectWiFi(ctx context.Context, ifaceName, profile, ssid string) error {
	m.connectCalls = append(m.connectCalls, DisconnectedWiFiBackup{
		InterfaceName: ifaceName,
		Profile:       profile,
		SSID:          ssid,
	})
	return m.connectErr
}

func (m *mockDualNICDNSOps) ResetNICDNSToDHCP(ctx context.Context, ifaceName string) error {
	m.resetDHCPCalls = append(m.resetDHCPCalls, ifaceName)
	if m.resetDHCPErr != nil {
		return m.resetDHCPErr
	}
	if m.onResetDNSMutate {
		for i := range m.nics {
			if strings.EqualFold(m.nics[i].Name, ifaceName) {
				m.nics[i].DNSIsStatic = false
				m.nics[i].DNSServers = []string{"192.168.123.1"}
			}
		}
	}
	return nil
}

func (m *mockDualNICDNSOps) SetNICStaticDNS(ctx context.Context, ifaceName string, servers []string) error {
	m.setStaticCalls = append(m.setStaticCalls, DNSAdapterBackup{
		AdapterName: ifaceName,
		StaticDNS:   append([]string(nil), servers...),
	})
	return m.setStaticErr
}

func (m *mockDualNICDNSOps) FlushDNS(ctx context.Context) FlushDNSResult {
	m.flushCount++
	return FlushDNSResult{OK: true, ExitCode: 0, Output: "Successfully flushed the DNS Resolver Cache."}
}

func TestDualNICDNSFix_SecondaryWiFiDisconnectAndRestore(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	changedCount := 0
	mgr := NewDualNICDNSFixManager(snapPath, func() { changedCount++ })

	mock := &mockDualNICDNSOps{
		onDisconnectMutate: true,
		nics: []ActiveNICDNSInfo{
			{
				Name:        "以太网",
				IPv4Addrs:   []string{"192.168.123.42/24"},
				Gateways:    []string{"192.168.123.1"},
				DNSServers:  []string{"192.168.123.1"},
				DNSIsStatic: false,
			},
			{
				Name:        "WLAN",
				IsWiFi:      true,
				WiFiSSID:    "OldHome-5G",
				WiFiProfile: "OldHome-5G",
				IPv4Addrs:   []string{"192.168.101.88/24"},
				Gateways:    []string{"192.168.101.1"},
				DNSServers:  []string{"192.168.101.1"},
				DNSIsStatic: false,
			},
		},
	}
	mgr.SetOpsForTest(mock)

	ctx := context.Background()
	st := mgr.Inspect(ctx, "192.168.123.1")
	if !st.HasConflict || st.ConflictType != "secondary_wifi_dns" || !st.CanAutoFix || st.SafetyBlocked {
		t.Fatalf("unexpected inspect status: %+v", st)
	}
	if len(st.ConflictWiFiNICs) != 1 || st.ConflictWiFiNICs[0].Name != "WLAN" {
		t.Fatalf("expected WLAN in ConflictWiFiNICs, got %+v", st.ConflictWiFiNICs)
	}

	fixRes, err := mgr.Fix(ctx, "192.168.123.1")
	if err != nil || !fixRes.OK {
		t.Fatalf("expected Fix to succeed, got res=%+v err=%v", fixRes, err)
	}
	if len(mock.disconnectCalls) != 1 || mock.disconnectCalls[0] != "WLAN" {
		t.Fatalf("expected DisconnectWiFi(WLAN), got %+v", mock.disconnectCalls)
	}
	if mock.flushCount != 1 {
		t.Fatalf("expected FlushDNS called once, got %d", mock.flushCount)
	}
	if !fixRes.HasSnapshot {
		t.Fatalf("expected HasSnapshot=true after fix")
	}
	if _, statErr := os.Stat(snapPath); statErr != nil {
		t.Fatalf("expected snapshot persisted at %s: %v", snapPath, statErr)
	}
	if fixRes.Status == nil || fixRes.Status.HasConflict {
		t.Fatalf("expected post-fix status clean, got %+v", fixRes.Status)
	}

	// Simulate fresh manager reload from disk snapshot and restore.
	mgr2 := NewDualNICDNSFixManager(snapPath, nil)
	mgr2.SetOpsForTest(mock)
	restoreRes, err := mgr2.Restore(ctx)
	if err != nil || !restoreRes.OK {
		t.Fatalf("expected Restore to succeed, got res=%+v err=%v", restoreRes, err)
	}
	if len(mock.connectCalls) != 1 || mock.connectCalls[0].InterfaceName != "WLAN" || mock.connectCalls[0].Profile != "OldHome-5G" {
		t.Fatalf("expected ConnectWiFi(WLAN, OldHome-5G), got %+v", mock.connectCalls)
	}
	if restoreRes.HasSnapshot {
		t.Fatalf("expected HasSnapshot=false after restore")
	}
	if _, statErr := os.Stat(snapPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected snapshot file removed after restore, err=%v", statErr)
	}
	if changedCount != 1 {
		t.Fatalf("expected onChanged called once on mgr, got %d", changedCount)
	}
}

func TestDualNICDNSFix_NeverDisconnectSingleNIC(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		nics: []ActiveNICDNSInfo{
			{
				Name:        "WLAN",
				IsWiFi:      true,
				WiFiSSID:    "OldHome-5G",
				WiFiProfile: "OldHome-5G",
				IPv4Addrs:   []string{"192.168.101.88/24"},
				Gateways:    []string{"192.168.101.1"},
				DNSServers:  []string{"192.168.101.1"},
			},
		},
	}
	mgr.SetOpsForTest(mock)

	ctx := context.Background()
	st := mgr.Inspect(ctx, "192.168.123.1")
	if !st.HasConflict || !st.SafetyBlocked || st.CanAutoFix || st.ConflictType != "single_nic_foreign" {
		t.Fatalf("expected SafetyBlocked on single non-Cairn NIC, got %+v", st)
	}

	res, err := mgr.Fix(ctx, "192.168.123.1")
	if err == nil || res.OK || !res.SafetyBlocked {
		t.Fatalf("expected Fix blocked on single non-Cairn NIC, got res=%+v err=%v", res, err)
	}
	if len(mock.disconnectCalls) != 0 {
		t.Fatalf("SAFETY VIOLATION: must NEVER disconnect the only active NIC, got calls=%+v", mock.disconnectCalls)
	}
	if len(mock.resetDHCPCalls) != 0 {
		t.Fatalf("expected zero DHCP resets when safety blocked, got %+v", mock.resetDHCPCalls)
	}
}

func TestDualNICDNSFix_PrimaryStaticDNSToDHCPAndRestore(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		onResetDNSMutate: true,
		nics: []ActiveNICDNSInfo{
			{
				Name:        "以太网",
				IPv4Addrs:   []string{"192.168.123.50/24"},
				Gateways:    []string{"192.168.123.1"},
				DNSServers:  []string{"8.8.8.8", "1.1.1.1"},
				DNSIsStatic: true,
			},
		},
	}
	mgr.SetOpsForTest(mock)

	ctx := context.Background()
	st := mgr.Inspect(ctx, "192.168.123.1")
	if !st.HasConflict || st.ConflictType != "primary_static_dns" || !st.CanAutoFix || st.SafetyBlocked {
		t.Fatalf("expected primary_static_dns fixable, got %+v", st)
	}

	fixRes, err := mgr.Fix(ctx, "192.168.123.1")
	if err != nil || !fixRes.OK {
		t.Fatalf("expected Fix to succeed, got res=%+v err=%v", fixRes, err)
	}
	if len(mock.resetDHCPCalls) != 1 || mock.resetDHCPCalls[0] != "以太网" {
		t.Fatalf("expected ResetNICDNSToDHCP(以太网), got %+v", mock.resetDHCPCalls)
	}
	if len(mock.disconnectCalls) != 0 {
		t.Fatalf("expected zero Wi-Fi disconnects, got %+v", mock.disconnectCalls)
	}

	restoreRes, err := mgr.Restore(ctx)
	if err != nil || !restoreRes.OK {
		t.Fatalf("expected Restore to succeed, got res=%+v err=%v", restoreRes, err)
	}
	if len(mock.setStaticCalls) != 1 || mock.setStaticCalls[0].AdapterName != "以太网" || len(mock.setStaticCalls[0].StaticDNS) != 2 || mock.setStaticCalls[0].StaticDNS[0] != "8.8.8.8" {
		t.Fatalf("expected SetNICStaticDNS(以太网, [8.8.8.8 1.1.1.1]), got %+v", mock.setStaticCalls)
	}
}

func TestDualNICDNSFix_PermissionDeniedFriendlyHint(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		resetDHCPErr: errors.New("The requested operation requires elevation (Run as administrator)."),
		nics: []ActiveNICDNSInfo{
			{
				Name:        "以太网",
				IPv4Addrs:   []string{"192.168.123.50/24"},
				Gateways:    []string{"192.168.123.1"},
				DNSServers:  []string{"223.5.5.5"},
				DNSIsStatic: true,
			},
		},
	}
	mgr.SetOpsForTest(mock)

	res, err := mgr.Fix(context.Background(), "192.168.123.1")
	if err == nil || res.OK {
		t.Fatalf("expected elevation error, got res=%+v err=%v", res, err)
	}
	if !res.NeedsAdmin || strings.TrimSpace(res.AdminHint) == "" {
		t.Fatalf("expected NeedsAdmin=true with friendly AdminHint, got %+v", res)
	}
	if _, statErr := os.Stat(snapPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed no-op fix to clean up snapshot, err=%v", statErr)
	}
}

func TestDualNICDNSFix_CommandInjectionValidation(t *testing.T) {
	badArgs := []string{
		"",
		"   ",
		`WLAN" & calc.exe`,
		"WLAN; whoami",
		"WLAN | dir",
		"WLAN$(id)",
		"WLAN\ncalc.exe",
		"WLAN=foo",
		"WLAN`ls`",
		`WLAN\..\evil`,
		strings.Repeat("a", 129),
	}
	for _, bad := range badArgs {
		if err := validateNetshArg("网卡名称", bad); err == nil {
			t.Errorf("expected validateNetshArg to reject %q", bad)
		}
	}

	goodArgs := []string{
		"以太网",
		"以太网 2",
		"WLAN",
		"Wi-Fi (5G)",
		"本地连接* 1",
		"Office_Guest-5G",
	}
	for _, good := range goodArgs {
		if err := validateNetshArg("网卡名称", good); err != nil {
			t.Errorf("expected validateNetshArg to allow %q, got %v", good, err)
		}
	}

	// Ensure Windows ops reject injected interface names/IPs BEFORE spawning any command.
	ops := windowsDualNICDNSFixOps{}
	ctx := context.Background()
	if err := ops.DisconnectWiFi(ctx, `WLAN" & calc.exe`); err == nil {
		t.Fatalf("expected DisconnectWiFi to reject injected interface name")
	}
	if err := ops.ConnectWiFi(ctx, "WLAN", `MyWifi" & calc.exe`, ""); err == nil {
		t.Fatalf("expected ConnectWiFi to reject injected profile name")
	}
	if err := ops.ResetNICDNSToDHCP(ctx, "以太网; calc.exe"); err == nil {
		t.Fatalf("expected ResetNICDNSToDHCP to reject injected interface name")
	}
	if err := ops.SetNICStaticDNS(ctx, "以太网", []string{"8.8.8.8 & calc.exe"}); err == nil {
		t.Fatalf("expected SetNICStaticDNS to reject injected DNS IP")
	}
}

func TestDualNICDNSFix_ParsersAndEvaluateDNSBypass(t *testing.T) {
	// EvaluateDNSBypass must detect foreign DNS even when router IP is ALSO present!
	if !EvaluateDNSBypass(true, "192.168.123.1", []string{"192.168.123.1", "192.168.101.1"}) {
		t.Fatalf("expected EvaluateDNSBypass=true when secondary foreign DNS 192.168.101.1 coexists with router DNS")
	}
	if EvaluateDNSBypass(true, "192.168.123.1", []string{"192.168.123.1"}) {
		t.Fatalf("expected EvaluateDNSBypass=false when only router DNS is present")
	}

	// English DHCP output
	dhcpOut := `Configuration for interface "WLAN"
    DNS servers configured through DHCP:  192.168.101.1
    Register with which suffix:           Primary only`
	srvs, isStatic := parseNetshInterfaceDNS(dhcpOut)
	if isStatic || len(srvs) != 1 || srvs[0] != "192.168.101.1" {
		t.Fatalf("unexpected DHCP parse: srvs=%v isStatic=%v", srvs, isStatic)
	}

	// Chinese Static output
	staticOut := `接口 "以太网" 的配置
    静态配置的 DNS 服务器:    8.8.8.8
                              1.1.1.1`
	srvs2, isStatic2 := parseNetshInterfaceDNS(staticOut)
	if !isStatic2 || len(srvs2) != 2 || srvs2[0] != "8.8.8.8" || srvs2[1] != "1.1.1.1" {
		t.Fatalf("unexpected static DNS parse: srvs=%v isStatic=%v", srvs2, isStatic2)
	}

	// Chinese WLAN output (verify BSSID does not overwrite SSID)
	wlanOut := `系统上有 1 个接口:

    名称                   : WLAN
    描述                   : Intel(R) Wi-Fi 6 AX201 160MHz
    状态                   : 已连接
    SSID                   : OldHome-5G
    BSSID                  : aa:bb:cc:dd:ee:ff
    配置文件               : OldHome-5G`
	wm := parseNetshWlanInterfaces(wlanOut)
	w, ok := wm["wlan"]
	if !ok || !w.Connected || w.SSID != "OldHome-5G" || w.Profile != "OldHome-5G" {
		t.Fatalf("unexpected Chinese wlan parse: %+v", wm)
	}
}

func TestDualNICDNSFix_HTTPEndpointsSameOriginAndFlow(t *testing.T) {
	app := NewAppController("192.168.123.1", 80)
	defer app.Shutdown()

	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)
	mock := &mockDualNICDNSOps{
		onDisconnectMutate: true,
		nics: []ActiveNICDNSInfo{
			{Name: "以太网", IPv4Addrs: []string{"192.168.123.10/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
			{Name: "WLAN", IsWiFi: true, WiFiSSID: "Guest-WiFi", WiFiProfile: "Guest-WiFi", IPv4Addrs: []string{"192.168.101.20/24"}, Gateways: []string{"192.168.101.1"}, DNSServers: []string{"192.168.101.1"}},
		},
	}
	mgr.SetOpsForTest(mock)
	app.dualNICDNS = mgr

	wp := &WebPanelServer{app: app}

	// 0. Unpaired app MUST safety-block Fix and never disconnect any NIC.
	unpairedReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/fix/dns-conflict", bytes.NewBufferString(`{}`))
	unpairedReq.RemoteAddr = "127.0.0.1:54321"
	unpairedReq.Host = "127.0.0.1:18618"
	unpairedReq.Header.Set("Origin", "http://127.0.0.1:18618")
	unpairedReq.Header.Set("Content-Type", "application/json")
	unpairedRec := httptest.NewRecorder()
	wp.handleFixDNSConflict(unpairedRec, unpairedReq)
	if unpairedRec.Code != http.StatusBadRequest || len(mock.disconnectCalls) != 0 {
		t.Fatalf("expected unpaired fix blocked with 0 disconnects, got code=%d calls=%v", unpairedRec.Code, mock.disconnectCalls)
	}

	// Now simulate paired Cairn router session.
	app.mu.Lock()
	app.creds = &PairingCache{RouterIP: "192.168.123.1", RouterPort: 80, McpToken: "tok_test_p01"}
	app.mu.Unlock()

	// 1. Cross-origin POST must be rejected (403).
	badReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/fix/dns-conflict", bytes.NewBufferString(`{}`))
	badReq.RemoteAddr = "127.0.0.1:54321"
	badReq.Host = "127.0.0.1:18618"
	badReq.Header.Set("Origin", "https://evil.example.com")
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	wp.handleFixDNSConflict(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin POST, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// 2. Non-loopback RemoteAddr must be rejected (403).
	extReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/fix/dns-conflict", bytes.NewBufferString(`{}`))
	extReq.RemoteAddr = "192.168.123.99:54321"
	extReq.Host = "127.0.0.1:18618"
	extReq.Header.Set("Origin", "http://127.0.0.1:18618")
	extReq.Header.Set("Content-Type", "application/json")
	extRec := httptest.NewRecorder()
	wp.handleFixDNSConflict(extRec, extReq)
	if extRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback POST, got %d", extRec.Code)
	}

	// 3. Valid same-origin GET status -> POST fix -> POST restore.
	stReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/fix/dns-conflict/status", nil)
	stReq.RemoteAddr = "127.0.0.1:54321"
	stReq.Host = "127.0.0.1:18618"
	stRec := httptest.NewRecorder()
	wp.handleFixDNSConflictStatus(stRec, stReq)
	if stRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on status, got %d: %s", stRec.Code, stRec.Body.String())
	}

	fixReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/fix/dns-conflict", bytes.NewBufferString(`{}`))
	fixReq.RemoteAddr = "127.0.0.1:54321"
	fixReq.Host = "127.0.0.1:18618"
	fixReq.Header.Set("Origin", "http://127.0.0.1:18618")
	fixReq.Header.Set("Content-Type", "application/json")
	fixRec := httptest.NewRecorder()
	wp.handleFixDNSConflict(fixRec, fixReq)
	if fixRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on fix, got %d: %s", fixRec.Code, fixRec.Body.String())
	}
	var fixResp DualNICDNSFixResult
	if err := json.Unmarshal(fixRec.Body.Bytes(), &fixResp); err != nil || !fixResp.OK || !fixResp.HasSnapshot {
		t.Fatalf("unexpected fix response: %+v err=%v", fixResp, err)
	}

	restReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/fix/dns-conflict/restore", bytes.NewBufferString(`{}`))
	restReq.RemoteAddr = "127.0.0.1:54321"
	restReq.Host = "127.0.0.1:18618"
	restReq.Header.Set("Origin", "http://127.0.0.1:18618")
	restReq.Header.Set("Content-Type", "application/json")
	restRec := httptest.NewRecorder()
	wp.handleFixDNSConflictRestore(restRec, restReq)
	if restRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on restore, got %d: %s", restRec.Code, restRec.Body.String())
	}
}

func TestDualNICDNSFix_WebPanelUIHooks(t *testing.T) {
	if !strings.Contains(panelBodyHTML, `id="dualNicDnsBanner"`) {
		t.Fatalf("panelBodyHTML missing dualNicDnsBanner")
	}
	for _, hook := range []string{
		`/api/fix/dns-conflict`,
		`/api/fix/dns-conflict/restore`,
		`renderDualNicDnsBanner`,
		`一键修复本机 DNS 冲突`,
	} {
		if !strings.Contains(panelScriptHTML, hook) {
			t.Errorf("panelScriptHTML missing hook %q", hook)
		}
	}
}

func TestDualNICDNSFix_CombinedABAndPartialFailureReconcilesSnapshot(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		onDisconnectMutate: true,
		resetDHCPErr:       errors.New("The requested operation requires elevation"),
		nics: []ActiveNICDNSInfo{
			{
				Name:        "以太网",
				IPv4Addrs:   []string{"192.168.123.42/24"},
				Gateways:    []string{"192.168.123.1"},
				DNSServers:  []string{"8.8.8.8"},
				DNSIsStatic: true,
			},
			{
				Name:        "WLAN",
				IsWiFi:      true,
				WiFiSSID:    "OldHome-5G",
				WiFiProfile: "OldHome-5G",
				IPv4Addrs:   []string{"192.168.101.88/24"},
				Gateways:    []string{"192.168.101.1"},
				DNSServers:  []string{"192.168.101.1"},
			},
		},
	}
	mgr.SetOpsForTest(mock)

	ctx := context.Background()
	st := mgr.Inspect(ctx, "192.168.123.1")
	if !st.HasConflict || st.ConflictType != "both" || !st.CanAutoFix {
		t.Fatalf("expected conflict_type=both, got %+v", st)
	}

	// Wi-Fi disconnect succeeds, static DNS reset fails with elevation error.
	res, err := mgr.Fix(ctx, "192.168.123.1")
	if err == nil || res.OK || !res.NeedsAdmin || !res.HasSnapshot {
		t.Fatalf("expected partial failure with NeedsAdmin=true and HasSnapshot=true, got res=%+v err=%v", res, err)
	}

	// Snapshot on disk must ONLY contain WiFiBackups (NOT untouched StaticDNSBackups).
	saved, readErr := readDNSConflictSnapshotAt(snapPath)
	if readErr != nil || saved == nil {
		t.Fatalf("expected reconciled snapshot on disk, err=%v", readErr)
	}
	if len(saved.WiFiBackups) != 1 || len(saved.StaticDNSBackups) != 0 {
		t.Fatalf("expected only WiFiBackups in reconciled snapshot, got %+v", saved)
	}

	// Restore must cleanly reconnect Wi-Fi without touching static DNS or hitting elevation error.
	restRes, restErr := mgr.Restore(ctx)
	if restErr != nil || !restRes.OK || restRes.HasSnapshot {
		t.Fatalf("expected clean restore of Wi-Fi only, got res=%+v err=%v", restRes, restErr)
	}
	if len(mock.connectCalls) != 1 || len(mock.setStaticCalls) != 0 {
		t.Fatalf("expected 1 ConnectWiFi and 0 SetNICStaticDNS, got connect=%+v static=%+v", mock.connectCalls, mock.setStaticCalls)
	}
}

func TestDualNICDNSFix_BothNICsOnCairnOrWiFiOnlyOnCairnNoFalsePositive(t *testing.T) {
	// 1. Both Ethernet and Wi-Fi connected to Cairn router -> no conflict, 0 disconnects.
	stBoth := AnalyzeDualNICDNSConflict("192.168.123.1", []ActiveNICDNSInfo{
		{Name: "以太网", IPv4Addrs: []string{"192.168.123.10/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
		{Name: "WLAN", IsWiFi: true, WiFiSSID: "OpenWrt-5G", WiFiProfile: "OpenWrt-5G", IPv4Addrs: []string{"192.168.123.11/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
	})
	if stBoth.HasConflict || len(stBoth.ConflictWiFiNICs) != 0 {
		t.Fatalf("expected no conflict when both NICs are on Cairn router, got %+v", stBoth)
	}

	// 2. Wi-Fi only connected to Cairn router -> no conflict, 0 disconnects.
	stWiFiOnly := AnalyzeDualNICDNSConflict("192.168.123.1", []ActiveNICDNSInfo{
		{Name: "WLAN", IsWiFi: true, WiFiSSID: "OpenWrt-5G", WiFiProfile: "OpenWrt-5G", IPv4Addrs: []string{"192.168.123.11/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
	})
	if stWiFiOnly.HasConflict || len(stWiFiOnly.ConflictWiFiNICs) != 0 {
		t.Fatalf("expected no conflict when Wi-Fi-only is on Cairn router, got %+v", stWiFiOnly)
	}
}

func TestDualNICDNSFix_GatewaylessSameSubnetNICNeverBacksWiFiDisconnect(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		nics: []ActiveNICDNSInfo{
			// Static LAN port on 192.168.123.0/24 with NO default gateway (cannot route internet!)
			{Name: "以太网", IPv4Addrs: []string{"192.168.123.99/24"}, Gateways: nil, DNSServers: nil},
			// Active Wi-Fi hotspot providing actual internet access
			{Name: "WLAN", IsWiFi: true, WiFiSSID: "PhoneHotspot", WiFiProfile: "PhoneHotspot", IPv4Addrs: []string{"172.20.10.3/28"}, Gateways: []string{"172.20.10.1"}, DNSServers: []string{"172.20.10.1"}},
		},
	}
	mgr.SetOpsForTest(mock)

	st := mgr.Inspect(context.Background(), "192.168.123.1")
	if !st.SafetyBlocked || st.CanAutoFix {
		t.Fatalf("expected SafetyBlocked when same-subnet Ethernet has NO gateway, got %+v", st)
	}
	res, err := mgr.Fix(context.Background(), "192.168.123.1")
	if err == nil || res.OK || !res.SafetyBlocked || len(mock.disconnectCalls) != 0 {
		t.Fatalf("SAFETY VIOLATION: must NOT disconnect Wi-Fi backed by gateway-less NIC, res=%+v calls=%+v", res, mock.disconnectCalls)
	}
}

func TestDualNICDNSFix_MultiNICNoCairnPrimaryBlocked(t *testing.T) {
	st := AnalyzeDualNICDNSConflict("192.168.123.1", []ActiveNICDNSInfo{
		{Name: "以太网", IPv4Addrs: []string{"10.0.0.12/24"}, Gateways: []string{"10.0.0.1"}, DNSServers: []string{"10.0.0.1"}},
		{Name: "WLAN", IsWiFi: true, WiFiSSID: "Office-5G", WiFiProfile: "Office-5G", IPv4Addrs: []string{"192.168.101.22/24"}, Gateways: []string{"192.168.101.1"}, DNSServers: []string{"192.168.101.1"}},
	})
	if !st.SafetyBlocked || st.CanAutoFix || len(st.ConflictWiFiNICs) != 0 {
		t.Fatalf("expected SafetyBlocked when multiple NICs have no Cairn primary, got %+v", st)
	}
}

func TestDualNICDNSFix_RepeatedFixAndFailedSecondFixPreserveOriginalSnapshot(t *testing.T) {
	snapPath := filepath.Join(t.TempDir(), "dns_conflict_snapshot.json")
	mgr := NewDualNICDNSFixManager(snapPath, nil)

	mock := &mockDualNICDNSOps{
		onDisconnectMutate: true,
		nics: []ActiveNICDNSInfo{
			{Name: "以太网", IPv4Addrs: []string{"192.168.123.10/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
			{Name: "WLAN", IsWiFi: true, WiFiSSID: "OldHome-5G", WiFiProfile: "OldHome-5G", IPv4Addrs: []string{"192.168.101.88/24"}, Gateways: []string{"192.168.101.1"}, DNSServers: []string{"192.168.101.1"}},
		},
	}
	mgr.SetOpsForTest(mock)

	ctx := context.Background()
	if res, err := mgr.Fix(ctx, "192.168.123.1"); err != nil || !res.OK {
		t.Fatalf("first fix failed: %+v %v", res, err)
	}

	// Now suppose Ethernet later gets a static DNS and a second Fix fails due to elevation.
	mock.nics = []ActiveNICDNSInfo{
		{Name: "以太网", IPv4Addrs: []string{"192.168.123.10/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"8.8.8.8"}, DNSIsStatic: true},
	}
	mock.resetDHCPErr = errors.New("requires elevation")
	res2, err2 := mgr.Fix(ctx, "192.168.123.1")
	if err2 == nil || res2.OK || !res2.HasSnapshot {
		t.Fatalf("expected second fix failure preserving prior snapshot, got res=%+v err=%v", res2, err2)
	}

	// Prior Wi-Fi snapshot MUST remain intact and unpolluted by failed static DNS!
	saved, err := readDNSConflictSnapshotAt(snapPath)
	if err != nil || len(saved.WiFiBackups) != 1 || len(saved.StaticDNSBackups) != 0 {
		t.Fatalf("expected original Wi-Fi snapshot preserved without failed static DNS pollution, got %+v err=%v", saved, err)
	}
}

func TestDualNICDNSFix_NonReversibleSSIDNotAutoDisconnected(t *testing.T) {
	st := AnalyzeDualNICDNSConflict("192.168.123.1", []ActiveNICDNSInfo{
		{Name: "以太网", IPv4Addrs: []string{"192.168.123.10/24"}, Gateways: []string{"192.168.123.1"}, DNSServers: []string{"192.168.123.1"}},
		{Name: "WLAN", IsWiFi: true, WiFiSSID: "John's iPhone", WiFiProfile: "John's iPhone", IPv4Addrs: []string{"172.20.10.2/28"}, Gateways: []string{"172.20.10.1"}, DNSServers: []string{"172.20.10.1"}},
	})
	if !st.HasConflict || st.CanAutoFix || len(st.ConflictWiFiNICs) != 0 {
		t.Fatalf("expected non-reversible SSID not auto-disconnected, got %+v", st)
	}
}

func TestDualNICDNSFix_GBKOutputDecoding(t *testing.T) {
	// GBK-encoded Simplified Chinese `netsh wlan show interfaces` snippet:
	// "名称 : WLAN\n状态 : 已连接\nSSID : OldHome-5G\n配置文件 : OldHome-5G\n"
	gbkWlan := []byte{
		0xc3, 0xfb, 0xb3, 0xc6, ' ', ':', ' ', 'W', 'L', 'A', 'N', '\n',
		0xd7, 0xb4, 0xcc, 0xac, ' ', ':', ' ', 0xd2, 0xd1, 0xc1, 0xac, 0xbd, 0xd3, '\n',
		'S', 'S', 'I', 'D', ' ', ':', ' ', 'O', 'l', 'd', 'H', 'o', 'm', 'e', '-', '5', 'G', '\n',
		0xc5, 0xe4, 0xd6, 0xc3, 0xce, 0xc4, 0xbc, 0xfe, ' ', ':', ' ', 'O', 'l', 'd', 'H', 'o', 'm', 'e', '-', '5', 'G', '\n',
	}
	decoded := decodeWindowsOEMOutput(gbkWlan)
	// On non-CP936 systems, decoded might differ, so only assert strict Chinese match if CP936 decoded "名称".
	if strings.Contains(decoded, "名称") {
		wm := parseNetshWlanInterfaces(decoded)
		w, ok := wm["wlan"]
		if !ok || !w.Connected || w.SSID != "OldHome-5G" || w.Profile != "OldHome-5G" {
			t.Fatalf("expected GBK-decoded Chinese netsh wlan output to parse, got %+v (decoded=%q)", wm, decoded)
		}
	}

	// GBK-encoded "请求的操作需要提升" ("需要提升" = d0 e8 d2 aa cc e1 c9 fd)
	gbkElev := []byte{0xd0, 0xe8, 0xd2, 0xaa, 0xcc, 0xe1, 0xc9, 0xfd}
	decElev := decodeWindowsOEMOutput(gbkElev)
	if strings.Contains(decElev, "需要提升") && !isElevationRequiredError(decElev, nil) {
		t.Fatalf("expected GBK-decoded elevation error to be detected, decoded=%q", decElev)
	}
}
