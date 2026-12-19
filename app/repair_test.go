package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeRepairOps struct {
	sysProxy          SystemProxyBackup
	envVars           map[string]string
	staticDNS         []DNSAdapterBackup
	disableCalls      int
	restoreSysCalls   int
	clearEnvCalls     int
	restoreEnvCalls   int
	resetDNSCalls     int
	restoreDNSCalls   int
	openPanelCalls    int
	openHostsDirCalls int
}

func (f *fakeRepairOps) ReadSystemProxyRaw() SystemProxyBackup {
	return f.sysProxy
}

func (f *fakeRepairOps) DisableSystemProxy() error {
	f.disableCalls++
	f.sysProxy.HasProxyEnable = true
	f.sysProxy.ProxyEnable = 0
	f.sysProxy.HasAutoConfigURL = false
	f.sysProxy.AutoConfigURL = ""
	return nil
}

func (f *fakeRepairOps) RestoreSystemProxy(b SystemProxyBackup) error {
	f.restoreSysCalls++
	f.sysProxy = b
	return nil
}

func (f *fakeRepairOps) ReadUserEnvProxy() map[string]string {
	cp := make(map[string]string, len(f.envVars))
	for k, v := range f.envVars {
		cp[k] = v
	}
	return cp
}

func (f *fakeRepairOps) ClearUserEnvProxy() ([]string, error) {
	f.clearEnvCalls++
	cleared := make([]string, 0, len(f.envVars))
	for k := range f.envVars {
		cleared = append(cleared, k)
	}
	f.envVars = map[string]string{}
	return cleared, nil
}

func (f *fakeRepairOps) RestoreUserEnvProxy(vals map[string]string) error {
	f.restoreEnvCalls++
	if f.envVars == nil {
		f.envVars = map[string]string{}
	}
	for k, v := range vals {
		f.envVars[k] = v
	}
	return nil
}

func (f *fakeRepairOps) ReadStaticDNSConfig() []DNSAdapterBackup {
	out := make([]DNSAdapterBackup, len(f.staticDNS))
	for i, ad := range f.staticDNS {
		out[i] = DNSAdapterBackup{
			AdapterName: ad.AdapterName,
			StaticDNS:   append([]string(nil), ad.StaticDNS...),
		}
	}
	return out
}

func (f *fakeRepairOps) ResetDNSToDHCPAndFlush(adapters []string) ([]string, error) {
	f.resetDNSCalls++
	applied := make([]string, 0, len(adapters)+1)
	for _, n := range adapters {
		applied = append(applied, n+":DHCP")
	}
	applied = append(applied, "ipconfig /flushdns")
	f.staticDNS = nil
	return applied, nil
}

func (f *fakeRepairOps) RestoreStaticDNSConfig(adapters []DNSAdapterBackup) error {
	f.restoreDNSCalls++
	f.staticDNS = make([]DNSAdapterBackup, len(adapters))
	for i, ad := range adapters {
		f.staticDNS[i] = DNSAdapterBackup{
			AdapterName: ad.AdapterName,
			StaticDNS:   append([]string(nil), ad.StaticDNS...),
		}
	}
	return nil
}

func (f *fakeRepairOps) OpenNetworkConnectionsPanel() error {
	f.openPanelCalls++
	return nil
}

func (f *fakeRepairOps) OpenHostsDirectory() error {
	f.openHostsDirCalls++
	return nil
}

func TestRepairManager_ProxyAndEnvBackupAndRestore(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "repair_backup.json")
	changedCount := 0
	mgr := NewRepairManager(backupPath, func() { changedCount++ })
	ops := &fakeRepairOps{
		sysProxy: SystemProxyBackup{
			HasProxyEnable:   true,
			ProxyEnable:      1,
			HasProxyServer:   true,
			ProxyServer:      "127.0.0.1:7890",
			HasProxyOverride: true,
			ProxyOverride:    "localhost;<local>",
			HasAutoConfigURL: true,
			AutoConfigURL:    "http://127.0.0.1:7890/pac",
		},
		envVars: map[string]string{
			"HTTP_PROXY":  "http://127.0.0.1:7890",
			"HTTPS_PROXY": "http://127.0.0.1:7890",
			"NO_PROXY":    "localhost,127.0.0.1",
		},
		staticDNS: []DNSAdapterBackup{
			{AdapterName: "Ethernet", StaticDNS: []string{"8.8.8.8", "1.1.1.1"}},
		},
	}
	mgr.ops = ops
	mgr.collectFn = func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{
			SystemProxy: SystemProxyCheck{
				ProxyEnable: ops.sysProxy.ProxyEnable != 0,
				ProxyServer: ops.sysProxy.ProxyServer,
				HasConflict: ops.sysProxy.ProxyEnable != 0 || ops.sysProxy.AutoConfigURL != "",
			},
			EnvProxy: EnvProxyCheck{
				HasConflict: len(ops.envVars) > 0,
			},
		}
	}

	// 1. Repair system proxy -> creates backup and disables proxy
	res1, err := mgr.RepairSystemProxy()
	if err != nil {
		t.Fatalf("RepairSystemProxy failed: %v", err)
	}
	if !res1.OK || !res1.HasBackup || ops.sysProxy.ProxyEnable != 0 || ops.sysProxy.AutoConfigURL != "" {
		t.Fatalf("unexpected proxy repair result: res=%+v sysProxy=%+v", res1, ops.sysProxy)
	}
	if changedCount != 1 {
		t.Fatalf("expected onChanged triggered once, got %d", changedCount)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("expected backup file at %s: %v", backupPath, err)
	}

	// 2. Repair env proxy -> merges into same backup and clears env vars (including NO_PROXY)
	res2, err := mgr.RepairEnvProxy()
	if err != nil {
		t.Fatalf("RepairEnvProxy failed: %v", err)
	}
	if !res2.OK || !res2.HasBackup || len(ops.envVars) != 0 {
		t.Fatalf("unexpected env repair result: res=%+v envVars=%+v", res2, ops.envVars)
	}
	if !strings.Contains(res2.BackupSummary, "系统代理") || !strings.Contains(res2.BackupSummary, "HTTP_PROXY") || !strings.Contains(res2.BackupSummary, "NO_PROXY") {
		t.Fatalf("expected merged backup summary with NO_PROXY, got %q", res2.BackupSummary)
	}

	// 2b. Repair DNS -> backs up static DNS, switches to DHCP + flushes DNS cache
	resDNS, err := mgr.RepairDNSAuto()
	if err != nil {
		t.Fatalf("RepairDNSAuto failed: %v", err)
	}
	if !resDNS.OK || !resDNS.HasBackup || len(ops.staticDNS) != 0 || ops.resetDNSCalls != 1 {
		t.Fatalf("unexpected DNS repair result: res=%+v staticDNS=%+v", resDNS, ops.staticDNS)
	}
	if !strings.Contains(resDNS.BackupSummary, "网卡DNS(Ethernet)") {
		t.Fatalf("expected DNS adapter in backup summary, got %q", resDNS.BackupSummary)
	}

	// 3. Status reports backup available
	st := mgr.Status("192.168.101.1", true, false)
	if !st.HasBackup || st.BackupAt == "" {
		t.Fatalf("expected HasBackup=true in Status, got %+v", st)
	}

	// 4. Restore -> brings back system proxy, env vars (incl NO_PROXY), and static DNS, deletes backup file
	res3, err := mgr.RestoreBackup()
	if err != nil {
		t.Fatalf("RestoreBackup failed: %v", err)
	}
	if !res3.OK || res3.HasBackup {
		t.Fatalf("unexpected restore result: %+v", res3)
	}
	if ops.sysProxy.ProxyEnable != 1 || ops.sysProxy.ProxyServer != "127.0.0.1:7890" || ops.sysProxy.AutoConfigURL != "http://127.0.0.1:7890/pac" {
		t.Fatalf("system proxy not restored losslessly: %+v", ops.sysProxy)
	}
	if ops.envVars["HTTP_PROXY"] != "http://127.0.0.1:7890" || ops.envVars["HTTPS_PROXY"] != "http://127.0.0.1:7890" || ops.envVars["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Fatalf("env proxy not restored losslessly: %+v", ops.envVars)
	}
	if len(ops.staticDNS) != 1 || ops.staticDNS[0].AdapterName != "Ethernet" || len(ops.staticDNS[0].StaticDNS) != 2 || ops.staticDNS[0].StaticDNS[0] != "8.8.8.8" {
		t.Fatalf("static DNS not restored losslessly: %+v", ops.staticDNS)
	}
	if changedCount != 4 {
		t.Fatalf("expected onChanged triggered 4 times, got %d", changedCount)
	}

	// 5. OpenNetPanel invokes ncpa.cpl handler
	if err := mgr.OpenNetPanel(); err != nil {
		t.Fatalf("OpenNetPanel failed: %v", err)
	}
	if ops.openPanelCalls != 1 {
		t.Fatalf("expected openPanelCalls=1, got %d", ops.openPanelCalls)
	}

	// 6. OpenHostsDirectory invokes explorer /select handler
	if err := mgr.OpenHostsDirectory(); err != nil {
		t.Fatalf("OpenHostsDirectory failed: %v", err)
	}
	if ops.openHostsDirCalls != 1 {
		t.Fatalf("expected openHostsDirCalls=1, got %d", ops.openHostsDirCalls)
	}
}

func TestWebPanel_RepairAndAntiRiskEndpoints(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()

	backupPath := filepath.Join(t.TempDir(), "repair_backup.json")
	ops := &fakeRepairOps{
		sysProxy: SystemProxyBackup{HasProxyEnable: true, ProxyEnable: 1, HasProxyServer: true, ProxyServer: "127.0.0.1:10809"},
		envVars:  map[string]string{"ALL_PROXY": "socks5://127.0.0.1:10808"},
	}
	app.repair = NewRepairManager(backupPath, nil)
	app.repair.ops = ops
	app.repair.collectFn = func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{
			SystemProxy: SystemProxyCheck{ProxyEnable: ops.sysProxy.ProxyEnable != 0, ProxyServer: ops.sysProxy.ProxyServer, HasConflict: ops.sysProxy.ProxyEnable != 0},
			EnvProxy:    EnvProxyCheck{HasConflict: len(ops.envVars) > 0},
			AnyConflict: ops.sysProxy.ProxyEnable != 0 || len(ops.envVars) > 0,
		}
	}

	wp := &WebPanelServer{app: app}

	// GET /api/repair/status
	rr := httptest.NewRecorder()
	wp.handleRepairStatus(rr, httptest.NewRequest(http.MethodGet, "/api/repair/status", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("repair/status code=%d body=%s", rr.Code, rr.Body.String())
	}
	var repSt RepairStatusResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &repSt); err != nil {
		t.Fatalf("decode repair status: %v", err)
	}
	if !repSt.Conflicts.SystemProxy.HasConflict {
		t.Fatalf("expected system proxy conflict in repair/status")
	}

	// GET /api/anti-risk/alerts
	rrAlerts := httptest.NewRecorder()
	wp.handleAntiRiskAlerts(rrAlerts, httptest.NewRequest(http.MethodGet, "/api/anti-risk/alerts", nil))
	if rrAlerts.Code != http.StatusOK {
		t.Fatalf("anti-risk/alerts code=%d", rrAlerts.Code)
	}
	var arResp AntiRiskAlertsResponse
	if err := json.Unmarshal(rrAlerts.Body.Bytes(), &arResp); err != nil {
		t.Fatalf("decode anti-risk alerts: %v", err)
	}
	if len(arResp.Alerts) < 2 {
		t.Fatalf("expected >=2 anti-risk alerts (system_proxy + env_proxy), got %d", len(arResp.Alerts))
	}

	// POST /api/anti-risk/snooze
	rrSnooze := httptest.NewRecorder()
	wp.handleAntiRiskSnooze(rrSnooze, httptest.NewRequest(http.MethodPost, "/api/anti-risk/snooze", strings.NewReader(`{"id":"local:system_proxy","minutes":30}`)))
	if rrSnooze.Code != http.StatusOK {
		t.Fatalf("snooze code=%d body=%s", rrSnooze.Code, rrSnooze.Body.String())
	}

	// POST /api/anti-risk/dismiss
	rrDismiss := httptest.NewRecorder()
	wp.handleAntiRiskDismiss(rrDismiss, httptest.NewRequest(http.MethodPost, "/api/anti-risk/dismiss", strings.NewReader(`{"id":"local:env_proxy"}`)))
	if rrDismiss.Code != http.StatusOK {
		t.Fatalf("dismiss code=%d body=%s", rrDismiss.Code, rrDismiss.Body.String())
	}

	// Verify both alerts are now suppressed
	rrAlerts2 := httptest.NewRecorder()
	wp.handleAntiRiskAlerts(rrAlerts2, httptest.NewRequest(http.MethodGet, "/api/anti-risk/alerts", nil))
	var arResp2 AntiRiskAlertsResponse
	_ = json.Unmarshal(rrAlerts2.Body.Bytes(), &arResp2)
	if arResp2.SnoozedCount != 1 || arResp2.DismissedCount != 1 || len(arResp2.Alerts) != 0 {
		t.Fatalf("expected snoozed=1 dismissed=1 visible=0, got %+v", arResp2)
	}

	// POST /api/repair/open-net-panel
	rrPanel := httptest.NewRecorder()
	wp.handleRepairOpenNetPanel(rrPanel, httptest.NewRequest(http.MethodPost, "/api/repair/open-net-panel", nil))
	if rrPanel.Code != http.StatusOK || ops.openPanelCalls != 1 {
		t.Fatalf("open-net-panel failed: code=%d calls=%d", rrPanel.Code, ops.openPanelCalls)
	}

	// POST /api/repair/open-hosts-dir
	rrHostsDir := httptest.NewRecorder()
	wp.handleRepairOpenHostsDir(rrHostsDir, httptest.NewRequest(http.MethodPost, "/api/repair/open-hosts-dir", nil))
	if rrHostsDir.Code != http.StatusOK || ops.openHostsDirCalls != 1 {
		t.Fatalf("open-hosts-dir failed: code=%d calls=%d", rrHostsDir.Code, ops.openHostsDirCalls)
	}

	// POST /api/repair/dns
	rrDNS := httptest.NewRecorder()
	wp.handleRepairDNS(rrDNS, httptest.NewRequest(http.MethodPost, "/api/repair/dns", nil))
	if rrDNS.Code != http.StatusOK || ops.resetDNSCalls != 1 {
		t.Fatalf("repair/dns failed: code=%d calls=%d body=%s", rrDNS.Code, ops.resetDNSCalls, rrDNS.Body.String())
	}
}

func TestRepairManager_NeverTouchesIMEOrKeyboardLayoutRegistry(t *testing.T) {
	// Hard safety boundary: repair.go code (excluding comments) must NEVER access or modify
	// any Windows IME / Keyboard Layout registry paths.
	raw, err := os.ReadFile("repair.go")
	if err != nil {
		t.Fatalf("read repair.go: %v", err)
	}
	forbiddenRegPaths := []string{
		`keyboard layout`,
		`\preload`,
		`inputmethod`,
		`textservices`,
		`\ctf\`,
		`\tip\`,
		`msime`,
		`substitutes`,
	}
	for lineNo, line := range strings.Split(string(raw), "\n") {
		code := line
		if idx := strings.Index(code, "//"); idx >= 0 {
			code = code[:idx]
		}
		low := strings.ToLower(code)
		for _, bad := range forbiddenRegPaths {
			if strings.Contains(low, bad) {
				t.Fatalf("IME HARD BOUNDARY VIOLATION: repair.go:%d references forbidden IME/Keyboard Layout path %q", lineNo+1, bad)
			}
		}
	}
	for _, subkey := range []string{winInetSettingsSubkey, winUserEnvSubkey} {
		low := strings.ToLower(subkey)
		for _, bad := range forbiddenRegPaths {
			if strings.Contains(low, bad) {
				t.Fatalf("IME HARD BOUNDARY VIOLATION: registry subkey %q matches forbidden %q", subkey, bad)
			}
		}
	}

	// Also verify static DNS parser handles DHCP vs static cleanly.
	dhcpOut := "Configuration for interface \"Ethernet\"\n    DNS servers configured through DHCP:  192.168.101.1\n"
	if got := parseNetshStaticDNSServers(dhcpOut); len(got) != 0 {
		t.Fatalf("expected nil for DHCP DNS output, got %v", got)
	}
	staticOut := "Configuration for interface \"Ethernet\"\n    Statically Configured DNS Servers:    8.8.8.8\n                                          1.1.1.1\n"
	gotStatic := parseNetshStaticDNSServers(staticOut)
	if len(gotStatic) != 2 || gotStatic[0] != "8.8.8.8" || gotStatic[1] != "1.1.1.1" {
		t.Fatalf("expected [8.8.8.8 1.1.1.1], got %v", gotStatic)
	}
}
