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

type fakeOfflineNetOps struct {
	supported     bool
	readCfg       OnboardNICIPv4Config
	readErr       error
	applyErr      error
	restoreErr    error
	appliedCalls  [][4]string
	restoredCalls []string
}

func (f *fakeOfflineNetOps) Supported() bool { return f.supported }
func (f *fakeOfflineNetOps) ReadEthernetIPv4Config(_ context.Context, adapterName string) (OnboardNICIPv4Config, error) {
	if f.readErr != nil {
		return OnboardNICIPv4Config{}, f.readErr
	}
	cfg := f.readCfg
	if cfg.AdapterName == "" {
		cfg.AdapterName = adapterName
	}
	return cfg, nil
}
func (f *fakeOfflineNetOps) ApplyEthernetStaticIP(_ context.Context, adapterName, ipv4, mask, gateway string) error {
	f.appliedCalls = append(f.appliedCalls, [4]string{adapterName, ipv4, mask, gateway})
	return f.applyErr
}
func (f *fakeOfflineNetOps) RestoreEthernetDHCP(_ context.Context, adapterName string) error {
	f.restoredCalls = append(f.restoredCalls, adapterName)
	return f.restoreErr
}

type fakeRepairOpsV199 struct {
	sysProxy       SystemProxyBackup
	userEnv        map[string]string
	disabledSys    bool
	clearedEnvKeys []string
}

func (f *fakeRepairOpsV199) ReadSystemProxyRaw() SystemProxyBackup { return f.sysProxy }
func (f *fakeRepairOpsV199) DisableSystemProxy() error {
	f.disabledSys = true
	f.sysProxy.ProxyEnable = 0
	f.sysProxy.AutoConfigURL = ""
	f.sysProxy.HasAutoConfigURL = false
	return nil
}
func (f *fakeRepairOpsV199) RestoreSystemProxy(b SystemProxyBackup) error {
	f.sysProxy = b
	return nil
}
func (f *fakeRepairOpsV199) ReadUserEnvProxy() map[string]string {
	out := make(map[string]string, len(f.userEnv))
	for k, v := range f.userEnv {
		out[k] = v
	}
	return out
}
func (f *fakeRepairOpsV199) ClearUserEnvProxy() ([]string, error) {
	var keys []string
	for k := range f.userEnv {
		keys = append(keys, k)
	}
	f.clearedEnvKeys = append(f.clearedEnvKeys, keys...)
	f.userEnv = map[string]string{}
	return keys, nil
}
func (f *fakeRepairOpsV199) RestoreUserEnvProxy(vals map[string]string) error {
	f.userEnv = make(map[string]string, len(vals))
	for k, v := range vals {
		f.userEnv[k] = v
	}
	return nil
}
func (f *fakeRepairOpsV199) ReadStaticDNSConfig() []DNSAdapterBackup              { return nil }
func (f *fakeRepairOpsV199) ResetDNSToDHCPAndFlush([]string) ([]string, error)   { return nil, nil }
func (f *fakeRepairOpsV199) RestoreStaticDNSConfig([]DNSAdapterBackup) error     { return nil }
func (f *fakeRepairOpsV199) OpenNetworkConnectionsPanel() error                  { return nil }
func (f *fakeRepairOpsV199) OpenHostsDirectory() error                           { return nil }

func TestOfflineStaticIPSafetyAndBackupRestore(t *testing.T) {
	tmpDir := t.TempDir()
	backupFile := filepath.Join(tmpDir, "onboard_nic_backup.json")

	ops := &fakeOfflineNetOps{
		supported: true,
		readCfg: OnboardNICIPv4Config{
			AdapterName: "以太网",
			DHCPEnabled: true,
			IPv4:        "192.168.101.88",
			SubnetMask:  "255.255.255.0",
			Gateway:     "192.168.101.1",
		},
	}
	deps := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{
					{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.101.88", Gateway: "192.168.101.1"},
					{Name: "WLAN", Type: "wifi", Status: "up", IPv4: "192.168.50.10", Gateway: "192.168.50.1", InternetOK: true},
				}
			},
		},
		netOps:      ops,
		backupPath:  func() string { return backupFile },
		platformStr: "windows",
	}

	// 1. Must reject Wi-Fi adapter to avoid disconnecting user hotspot
	resWifi := deps.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{
		AdapterName: "WLAN",
		Preset:      "uboot_1_2",
	})
	if resWifi.OK || !strings.Contains(resWifi.Error, "仅允许操作有线以太网网卡") {
		t.Fatalf("expected Wi-Fi rejection, got %+v", resWifi)
	}
	if len(ops.appliedCalls) != 0 {
		t.Fatalf("must not call ApplyEthernetStaticIP on Wi-Fi")
	}

	// 2. Must reject command-injection adapter names
	resInj := deps.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{
		AdapterName: `以太网"; calc.exe`,
		Preset:      "uboot_1_2",
	})
	if resInj.OK || !strings.Contains(resInj.Error, "非法字符") {
		t.Fatalf("expected injection rejection, got %+v", resInj)
	}

	// 3. Must reject public IP in custom mode
	resPub := deps.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{
		AdapterName: "以太网",
		Preset:      "custom",
		IPv4:        "8.8.8.8",
		SubnetMask:  "255.255.255.0",
	})
	if resPub.OK || !strings.Contains(resPub.Error, "RFC1918") {
		t.Fatalf("expected RFC1918 rejection, got %+v", resPub)
	}

	// 4. Valid preset uboot_1_2 backs up original DHCP config atomically before applying
	resOK := deps.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{
		AdapterName: "以太网",
		Preset:      "uboot_1_2",
	})
	if !resOK.OK || !resOK.BackupSaved || resOK.AppliedIPv4 != "192.168.1.2" || resOK.AppliedSubnetMask != "255.255.255.0" || resOK.AppliedGateway != "192.168.1.1" {
		t.Fatalf("expected valid static IP apply, got %+v", resOK)
	}
	store, err := loadOnboardNICBackupStore(backupFile)
	if err != nil {
		t.Fatalf("load backup store: %v", err)
	}
	orig, exists := store.Adapters["以太网"]
	if !exists || !orig.DHCPEnabled || orig.IPv4 != "192.168.101.88" {
		t.Fatalf("unexpected backup record: %+v", orig)
	}

	// 5. Second static IP change preserves earliest original DHCP backup (does not overwrite with 192.168.1.2)
	ops.readCfg = OnboardNICIPv4Config{AdapterName: "以太网", DHCPEnabled: false, IPv4: "192.168.1.2"}
	resSecond := deps.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{
		AdapterName: "以太网",
		Preset:      "cudy_10_2",
	})
	if !resSecond.OK || resSecond.AppliedIPv4 != "192.168.10.2" {
		t.Fatalf("expected second static IP apply, got %+v", resSecond)
	}
	store2, _ := loadOnboardNICBackupStore(backupFile)
	if !store2.Adapters["以太网"].DHCPEnabled || store2.Adapters["以太网"].IPv4 != "192.168.101.88" {
		t.Fatalf("earliest original backup should be preserved, got %+v", store2.Adapters["以太网"])
	}

	// 6. Restore DHCP succeeds and clears backup entry
	resRestore := deps.RestoreEthernetDHCP(context.Background(), OnboardRestoreDHCPRequest{AdapterName: "以太网"})
	if !resRestore.OK || len(ops.restoredCalls) != 1 || ops.restoredCalls[0] != "以太网" {
		t.Fatalf("expected restore DHCP success, got %+v", resRestore)
	}
	store3, _ := loadOnboardNICBackupStore(backupFile)
	if len(store3.Adapters) != 0 {
		t.Fatalf("expected backup cleared after restore, got %+v", store3.Adapters)
	}

	// 7. Non-Windows graceful degradation
	depsDarwin := &onboardOfflineDeps{
		onboard:     deps.onboard,
		netOps:      &fakeOfflineNetOps{supported: false},
		backupPath:  deps.backupPath,
		platformStr: "darwin",
	}
	resDarwin := depsDarwin.SetEthernetStaticIP(context.Background(), OnboardStaticIPRequest{AdapterName: "以太网", Preset: "uboot_1_2"})
	if resDarwin.OK || resDarwin.Supported || !strings.Contains(resDarwin.Error, "仅在 Windows 平台") {
		t.Fatalf("expected graceful non-Windows message, got %+v", resDarwin)
	}

	// 8. Verify netsh argument builders produce safe discrete tokens
	staticArgs := buildNetshStaticIPArgs("以太网", "192.168.1.2", "255.255.255.0", "192.168.1.1")
	if strings.Join(staticArgs, " ") != "interface ipv4 set address name=以太网 source=static address=192.168.1.2 mask=255.255.255.0 gateway=192.168.1.1" {
		t.Fatalf("unexpected netsh static args: %v", staticArgs)
	}
	addrArgs, dnsArgs := buildNetshRestoreDHCPArgs("以太网")
	if strings.Join(addrArgs, " ") != "interface ipv4 set address name=以太网 source=dhcp" ||
		strings.Join(dnsArgs, " ") != "interface ipv4 set dnsservers name=以太网 source=dhcp" {
		t.Fatalf("unexpected netsh dhcp args: %v | %v", addrArgs, dnsArgs)
	}
}

func TestOfflineProbeScenarios(t *testing.T) {
	tmpBackup := filepath.Join(t.TempDir(), "nic_backup.json")

	// Scenario A: No wired ethernet link
	depsNoLink := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "down"}}
			},
			lanTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, errors.New("dial timeout")
			}),
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return tmpBackup },
		probeQuick: func(_ context.Context) bool { return false },
	}
	rA := depsNoLink.RunOfflineRouterProbe(context.Background(), false)
	if rA.DiagnosisCode != "no_ethernet_link" || rA.ReadyForWorkBuddyHandoff {
		t.Fatalf("expected no_ethernet_link, got %+v", rA)
	}

	// Scenario B: Cudy stock router at 192.168.10.1
	depsStock := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.10.20", Gateway: "192.168.10.1"}}
			},
			lanTransport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "192.168.10.1" && req.URL.Path == "/" {
					return httpResp(200, `<title>Cudy TR3600</title><link href="/luci-static/cudy/style.css">`, nil), nil
				}
				return nil, errors.New("unreachable")
			}),
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return tmpBackup },
		probeQuick: func(_ context.Context) bool { return false },
	}
	rB := depsStock.RunOfflineRouterProbe(context.Background(), false)
	if rB.DiagnosisCode != "stock_router_found" || len(rB.ReachableRouters) != 1 || rB.ReachableRouters[0].GatewayIP != "192.168.10.1" {
		t.Fatalf("expected stock_router_found at 192.168.10.1, got %+v", rB)
	}

	// Scenario C: CairnOS online + public internet restored -> ReadyForWorkBuddyHandoff
	depsOnline := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.103.50", Gateway: "192.168.103.1", InternetOK: true}}
			},
			lanTransport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host == "192.168.103.1" && req.URL.Path == "/api/session" {
					return httpResp(200, `{"needs_onboarding":false,"auth_enabled":true,"version":"0.9.3","device_model":"cudy_tr3600_v1"}`, nil), nil
				}
				return nil, errors.New("unreachable")
			}),
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return tmpBackup },
		probeQuick: func(_ context.Context) bool { return true },
	}
	rC := depsOnline.RunOfflineRouterProbe(context.Background(), false)
	if rC.DiagnosisCode != "cairnos_online_handoff" || !rC.ReadyForWorkBuddyHandoff || !rC.CairnRouterFound || !rC.PublicInternetOK {
		t.Fatalf("expected cairnos_online_handoff, got %+v", rC)
	}
}

func TestComputeOnboardProgressSixStages(t *testing.T) {
	// Stage 2 offline
	pOffline := ComputeOnboardProgress(OnboardProgressInput{
		WorkBuddyReady:   true,
		WorkBuddyFound:   true,
		PublicInternetOK: false,
	})
	if pOffline.CurrentStage != 2 || !pOffline.OfflineMode || pOffline.CompletedCount != 1 || pOffline.ReadyForWorkBuddyHandoff {
		t.Fatalf("unexpected offline stage 2 progress: %+v", pOffline)
	}

	// Stage 4 active (after WorkBuddy + online + exit ready)
	pStage4 := ComputeOnboardProgress(OnboardProgressInput{
		WorkBuddyReady:   true,
		WorkBuddyFound:   true,
		Paired:           true,
		CairnRouterFound: true,
		PublicInternetOK: true,
		ExitProfileReady: true,
		ExitProfileLabel: "US · Chicago",
		VaultCount:       0,
	})
	if pStage4.CurrentStage != 4 || pStage4.CompletedCount != 3 || !pStage4.ReadyForWorkBuddyHandoff || !strings.Contains(pStage4.RelayPrompt, "onboard_progress") {
		t.Fatalf("unexpected stage 4 progress: %+v", pStage4)
	}

	// All 6 stages done
	pDone := ComputeOnboardProgress(OnboardProgressInput{
		WorkBuddyReady:   true,
		WorkBuddyFound:   true,
		Paired:           true,
		CairnRouterFound: true,
		PublicInternetOK: true,
		ExitProfileReady: true,
		VaultCount:       1,
		VaultLaunched:    true,
		EnvAuditClean:    true,
	})
	if !pDone.AllDone || pDone.CompletedCount != 6 || pDone.CurrentStage != 6 {
		t.Fatalf("expected all 6 stages done, got %+v", pDone)
	}
}

func TestLocalAIEnvAuditAndConfirmedClean(t *testing.T) {
	// 1. Read-only audit detects env proxy, dead system proxy, virtual adapter, and unready exit
	rep := RunLocalAIEnvAudit(context.Background(), localAIEnvAuditDeps{
		readUserEnvProxy: func() map[string]string {
			return map[string]string{"HTTP_PROXY": "http://127.0.0.1:7890"}
		},
		readProcessEnv: func(k string) string {
			if k == "https_proxy" {
				return "http://127.0.0.1:7890"
			}
			return ""
		},
		readSystemProxyRaw: func() SystemProxyBackup {
			return SystemProxyBackup{HasProxyEnable: true, ProxyEnable: 1, HasProxyServer: true, ProxyServer: "127.0.0.1:7890"}
		},
		dialProxyPort: func(_ string) bool { return false },
		collectConflicts: func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{
				ConflictingAdapters: []DeviceEnvVPNAdapter{{Name: "Meta", Description: "ThirdParty TUN"}},
			}
		},
		fetchExitProfile: func(_ context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{OK: false, Paired: true, Message: "出口离线"}
		},
		roamingActivePort: func() (bool, int) { return false, 0 },
		readBackupStatus:  func() (bool, string) { return false, "" },
	})
	if rep.Clean || rep.IssueCount != 4 || rep.CleanableCount != 2 {
		t.Fatalf("expected 4 issues (2 cleanable), got %+v", rep)
	}

	// 2. Own Cairn roaming proxy is NOT flagged as conflict
	repClean := RunLocalAIEnvAudit(context.Background(), localAIEnvAuditDeps{
		readUserEnvProxy: func() map[string]string { return nil },
		readProcessEnv:   func(string) string { return "" },
		readSystemProxyRaw: func() SystemProxyBackup {
			return SystemProxyBackup{HasProxyEnable: true, ProxyEnable: 1, HasProxyServer: true, ProxyServer: "127.0.0.1:17890"}
		},
		dialProxyPort: func(_ string) bool { return true },
		collectConflicts: func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{}
		},
		fetchExitProfile: func(_ context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{OK: true, Paired: true, Profile: &ExitProfile{Ready: true, Online: true, CountryCode: "US"}}
		},
		roamingActivePort: func() (bool, int) { return true, 17890 },
		readBackupStatus:  func() (bool, string) { return false, "" },
	})
	if !repClean.Clean || repClean.IssueCount != 0 {
		t.Fatalf("expected clean report when own roaming proxy is active, got %+v", repClean)
	}

	// 3. CleanLocalAIEnv MUST reject confirmed=false, and succeed with confirmed=true using backup
	fakeOps := &fakeRepairOpsV199{
		sysProxy: SystemProxyBackup{HasProxyEnable: true, ProxyEnable: 1, HasProxyServer: true, ProxyServer: "127.0.0.1:7890"},
		userEnv:  map[string]string{"HTTP_PROXY": "http://127.0.0.1:7890"},
	}
	backupPath := filepath.Join(t.TempDir(), "repair_backup.json")
	rm := &RepairManager{
		backupPath: backupPath,
		ops:        fakeOps,
		collectFn:  func(string, bool, bool) LocalOSConflictSnapshot { return LocalOSConflictSnapshot{} },
	}
	app := &AppController{repair: rm}

	resNoConfirm := CleanLocalAIEnv(context.Background(), app, LocalAIEnvCleanRequest{
		Confirmed:        false,
		CleanEnvProxy:    true,
		CleanSystemProxy: true,
	})
	if resNoConfirm.OK || !strings.Contains(resNoConfirm.Error, "confirmed=true") {
		t.Fatalf("expected rejection without confirmed=true, got %+v", resNoConfirm)
	}
	if fakeOps.disabledSys || len(fakeOps.clearedEnvKeys) != 0 {
		t.Fatalf("must not mutate anything when confirmed=false")
	}

	resClean := CleanLocalAIEnv(context.Background(), app, LocalAIEnvCleanRequest{
		Confirmed:        true,
		CleanEnvProxy:    true,
		CleanSystemProxy: true,
	})
	if !resClean.OK || !fakeOps.disabledSys || len(fakeOps.clearedEnvKeys) != 1 {
		t.Fatalf("expected confirmed clean to succeed, got %+v", resClean)
	}
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("expected repair backup file to be written before clean: %v", err)
	}
}

func TestLocalMCPOnboardProgressAndEnvAuditTools(t *testing.T) {
	names := OnboardMCPToolNames()
	if len(names) != 11 {
		t.Fatalf("expected 11 onboard MCP tools, got %d: %v", len(names), names)
	}
	srv := NewLocalMCPServer(nil)
	srv.onboard = &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.103.20", InternetOK: true}}
		},
		lanTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return nil, errors.New("unreachable")
		}),
		pathsEnv: func() PathsEnv { return PathsEnv{UserProfile: t.TempDir()} },
	}
	srv.offline = &onboardOfflineDeps{
		onboard:    srv.onboard,
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return filepath.Join(t.TempDir(), "b.json") },
		probeQuick: func(_ context.Context) bool { return true },
	}
	srv.envAudit = func(_ context.Context) LocalAIEnvAuditReport {
		return LocalAIEnvAuditReport{OK: true, Clean: true, Summary: "ok"}
	}

	callTool := func(toolName string) map[string]any {
		reqBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": toolName, "arguments": map[string]any{}},
		})
		resp, ok := srv.HandleRPC(context.Background(), reqBody)
		if !ok || resp.Error != nil {
			t.Fatalf("MCP tool %s failed: %+v", toolName, resp)
		}
		resMap := resp.Result.(map[string]any)
		content := resMap["content"].([]map[string]any)
		var decoded map[string]any
		if err := json.Unmarshal([]byte(content[0]["text"].(string)), &decoded); err != nil {
			t.Fatalf("decode tool %s output: %v", toolName, err)
		}
		return decoded
	}

	prog := callTool("onboard_progress")
	if prog["ok"] != true || prog["total_stages"].(float64) != 6 {
		t.Fatalf("unexpected onboard_progress MCP result: %+v", prog)
	}
	aud := callTool("onboard_env_audit")
	if aud["ok"] != true || aud["clean"] != true {
		t.Fatalf("unexpected onboard_env_audit MCP result: %+v", aud)
	}

	// Verify embedded SKILL.md references onboard_progress, onboard_env_audit, and offline rescue guidance
	skill := string(embeddedCairnOnboardSkill)
	for _, want := range []string{"onboard_progress", "onboard_env_audit", "断网期离线急救"} {
		if !strings.Contains(skill, want) {
			t.Fatalf("embedded SKILL.md missing %q", want)
		}
	}
}

func TestOnboardV199EndpointsSameOriginGuard(t *testing.T) {
	wp := &WebPanelServer{}
	// Cross-origin POST to /api/onboard/offline/static-ip MUST be 403
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/offline/static-ip", bytes.NewBufferString(`{"adapter_name":"以太网","preset":"uboot_1_2"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	wp.handleOnboardOfflineStaticIP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin static-ip POST, got %d", rec.Code)
	}

	// Non-JSON POST to /api/onboard/env-audit/clean MUST be 403
	req2 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/env-audit/clean", bytes.NewBufferString(`confirmed=true`))
	req2.RemoteAddr = "127.0.0.1:54321"
	req2.Host = "127.0.0.1:18618"
	req2.Header.Set("Origin", "http://127.0.0.1:18618")
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec2 := httptest.NewRecorder()
	wp.handleOnboardEnvAuditClean(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-JSON env-audit clean POST, got %d", rec2.Code)
	}
}

func TestStdioModeNilAppReadsPairingAndTrustedWhitelist(t *testing.T) {
	tmpDir := t.TempDir()
	pairingPath := filepath.Join(tmpDir, "pairing.json")
	settingsPath := filepath.Join(tmpDir, "settings.json")

	if err := SavePairingCacheAt(pairingPath, PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-stdio-test-1234",
	}); err != nil {
		t.Fatalf("save pairing cache: %v", err)
	}
	if err := SaveHelperSettingsAt(settingsPath, HelperSettings{
		TrustedVirtualAdapters: []string{"CorpZeroTrustTUN"},
	}); err != nil {
		t.Fatalf("save helper settings: %v", err)
	}

	var fetchedURL, fetchedToken string
	fakeFetch := func(_ context.Context, baseURL, token string) ExitProfileFetchResult {
		fetchedURL = baseURL
		fetchedToken = token
		return ExitProfileFetchResult{
			OK:     true,
			Paired: true,
			Profile: &ExitProfile{
				Ready:       true,
				Online:      true,
				CountryCode: "US",
				City:        "Chicago",
			},
		}
	}

	// 1. Standalone app==nil progress must reach Stage 3 done using pairing.json
	offline := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.101.20", InternetOK: true}}
			},
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return filepath.Join(tmpDir, "nic.json") },
		probeQuick: func(_ context.Context) bool { return true },
	}
	prog := collectOnboardProgressLiveWithHooks(context.Background(), PathsEnv{UserProfile: tmpDir}, nil, offline, pairingPath, settingsPath, fakeFetch)
	if !prog.Paired || fetchedURL != "http://192.168.101.1" || fetchedToken != "tok-stdio-test-1234" {
		t.Fatalf("expected stdio mode to fetch exit profile from pairing.json, got paired=%v url=%q tok=%q", prog.Paired, fetchedURL, fetchedToken)
	}
	if len(prog.Stages) != 6 || prog.Stages[2].Status != "done" {
		t.Fatalf("expected Stage 3 (exit_ready) done in stdio mode, got %+v", prog.Stages)
	}

	// 2. Standalone app==nil env audit deps must fetch exit profile from pairing.json
	deps := buildLocalAIEnvAuditDepsWithPaths(nil, pairingPath, settingsPath, fakeFetch)
	ep := deps.fetchExitProfile(context.Background())
	if !ep.OK || !ep.Paired || ep.Profile == nil || !ep.Profile.Ready {
		t.Fatalf("expected env audit fetchExitProfile ready in stdio mode, got %+v", ep)
	}

	// 3. Unpaired collectOnboardProgressLiveWithHooks must call collectNICs only once (no duplicate scan)
	scanCalls := 0
	offlineUnpaired := &onboardOfflineDeps{
		onboard: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				scanCalls++
				return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "down"}}
			},
			lanTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, errors.New("unreachable")
			}),
		},
		netOps:     &fakeOfflineNetOps{supported: true},
		backupPath: func() string { return filepath.Join(tmpDir, "nic2.json") },
		probeQuick: func(_ context.Context) bool { return false },
	}
	_ = collectOnboardProgressLiveWithHooks(context.Background(), PathsEnv{UserProfile: tmpDir}, nil, offlineUnpaired, filepath.Join(tmpDir, "missing.json"), settingsPath, fakeFetch)
	if scanCalls != 1 {
		t.Fatalf("expected collectNICs to be called once when unpaired, got %d", scanCalls)
	}
}
