package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPhase1PairingRequestAndExpiresAtPersistenceAndSnapshot(t *testing.T) {
	expTime := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	var gotDeviceName string
	var gotClientType string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case PairingRequestPath:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotClientType, _ = body["client_type"].(string)
			gotDeviceName, _ = body["device_name"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"request_id": "req-phase1-01",
				"expires_in": 300,
			})
		case PairingStatusPath:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "approved",
				"mcp_token":  "tok-phase1-temp",
				"mcp_url":    "http://192.168.101.1/mcp",
				"bus_url":    "http://192.168.101.1/api/host-bus",
				"role":       "member",
				"can_write":  false,
				"expires_at": expTime,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rc := NewRouterClient("192.168.101.1", 80)
	rc.BaseURL = srv.URL

	creds, err := rc.RequestWebApproval(context.Background(), "cid-1", "OFFICE-LAPTOP", 10*time.Millisecond, 2*time.Second, nil)
	if err != nil {
		t.Fatalf("RequestWebApproval failed: %v", err)
	}
	if gotClientType != "host" || gotDeviceName != "OFFICE-LAPTOP" {
		t.Fatalf("unexpected pair request payload: client_type=%q device_name=%q", gotClientType, gotDeviceName)
	}
	if creds.ExpiresAt != expTime {
		t.Fatalf("expected creds.ExpiresAt=%q, got %q", expTime, creds.ExpiresAt)
	}
	if creds.EffectiveRole() != "member" || creds.EffectiveCanWrite() {
		t.Fatalf("expected member read-only creds, got role=%q can_write=%v", creds.EffectiveRole(), creds.EffectiveCanWrite())
	}

	// Verify PairingCache persistence roundtrip.
	tmpDir := t.TempDir()
	cachePath := filepath.Join(tmpDir, "pairing.json")
	if err := SavePairingCacheAt(cachePath, creds); err != nil {
		t.Fatalf("SavePairingCacheAt failed: %v", err)
	}
	loaded, err := ReadPairingCacheAt(cachePath)
	if err != nil || loaded == nil {
		t.Fatalf("ReadPairingCacheAt failed: %v", err)
	}
	if loaded.ExpiresAt != expTime {
		t.Fatalf("expected persisted ExpiresAt=%q, got %q", expTime, loaded.ExpiresAt)
	}

	// Verify StatusSnapshot exposes expires_at.
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmpDir, "settings.json")
	app.cachePath = cachePath
	defer app.Shutdown()

	app.mu.Lock()
	app.creds = loaded
	app.mu.Unlock()

	snap := app.StatusSnapshot()
	if snap.ExpiresAt != expTime {
		t.Fatalf("expected StatusSnapshot.ExpiresAt=%q, got %q", expTime, snap.ExpiresAt)
	}
	if snap.Role != "member" || snap.CanWrite {
		t.Fatalf("expected member snapshot, got role=%q can_write=%v", snap.Role, snap.CanWrite)
	}
}

func TestPhase1LanToolsAPI_AuthzAndValidation(t *testing.T) {
	var wolForwardedMAC string
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-tools-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/host/lan-tools":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{
						"hostname":    "WORK-PC",
						"ip":          "192.168.101.20",
						"mac":         "aa:bb:cc:dd:ee:ff",
						"online":      false,
						"device_type": "pc",
						"note":        "办公室台式机",
						"wol_capable": true,
					},
				},
				"quick_services": []map[string]any{
					{
						"id":       "nas-1",
						"name":     "群晖 NAS",
						"protocol": "http",
						"target":   "192.168.101.10:5000",
						"builtin":  false,
					},
				},
				"installed_tools": map[string]any{
					"wol":            true,
					"quick_drop":     true,
					"clip_board":     false,
					"quick_drop_url": "http://192.168.101.1/plugins/quickdrop",
					"clip_board_url": "",
				},
			})
		case "/api/host/wol":
			var body struct {
				MAC string `json:"mac"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			wolForwardedMAC = body.MAC
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"message": "已唤醒 " + body.MAC,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer routerSrv.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	canWriteFalse := false
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-tools-1",
		BusURL:     routerSrv.URL + "/api/host-bus",
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. GET /api/tools/lan
	resp, err := http.Get(wp.URL() + "/api/tools/lan")
	if err != nil {
		t.Fatalf("GET /api/tools/lan failed: %v", err)
	}
	var lanRes HostLANToolsResponse
	_ = json.NewDecoder(resp.Body).Decode(&lanRes)
	resp.Body.Close()
	if !lanRes.OK || len(lanRes.Devices) != 1 || len(lanRes.QuickServices) != 1 || !lanRes.InstalledTools.QuickDrop {
		t.Fatalf("unexpected /api/tools/lan response: %+v", lanRes)
	}

	// 2. POST /api/tools/wol as member -> 403 Forbidden
	wolReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/wol", bytes.NewBufferString(`{"mac":"aa:bb:cc:dd:ee:ff"}`))
	wolReq.Header.Set("Content-Type", "application/json")
	wolReq.Header.Set("Origin", wp.URL())
	wolResp, err := http.DefaultClient.Do(wolReq)
	if err != nil {
		t.Fatalf("POST /api/tools/wol (member) failed: %v", err)
	}
	wolResp.Body.Close()
	if wolResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for member WOL, got %d", wolResp.StatusCode)
	}

	// 3. Switch to admin -> invalid MAC returns 400, valid MAC returns 200 and forwards
	canWriteTrue := true
	app.mu.Lock()
	app.creds.Role = "admin"
	app.creds.CanWrite = &canWriteTrue
	app.mu.Unlock()

	badWolReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/wol", bytes.NewBufferString(`{"mac":"not-a-mac;rm -rf"}`))
	badWolReq.Header.Set("Content-Type", "application/json")
	badWolReq.Header.Set("Origin", wp.URL())
	badWolResp, _ := http.DefaultClient.Do(badWolReq)
	badWolResp.Body.Close()
	if badWolResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MAC, got %d", badWolResp.StatusCode)
	}

	okWolReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/wol", bytes.NewBufferString(`{"mac":"AA-BB-CC-DD-EE-FF"}`))
	okWolReq.Header.Set("Content-Type", "application/json")
	okWolReq.Header.Set("Origin", wp.URL())
	okWolResp, _ := http.DefaultClient.Do(okWolReq)
	okWolResp.Body.Close()
	if okWolResp.StatusCode != http.StatusOK || wolForwardedMAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("expected 200 and normalized MAC, got status=%d mac=%q", okWolResp.StatusCode, wolForwardedMAC)
	}

	// 4. POST /api/tools/rdp & /api/tools/open-service injection / public IP blocking + valid launch
	origRDP := launchRDPCmdFn
	origBrowser := openBrowserServiceFn
	origSMB := openSMBServiceFn
	defer func() {
		launchRDPCmdFn = origRDP
		openBrowserServiceFn = origBrowser
		openSMBServiceFn = origSMB
	}()

	var launchedRDP, openedBrowser, openedSMB string
	launchRDPCmdFn = func(target string) error { launchedRDP = target; return nil }
	openBrowserServiceFn = func(u string) error { openedBrowser = u; return nil }
	openSMBServiceFn = func(u string) error { openedSMB = u; return nil }

	for _, badTarget := range []string{
		"192.168.1.10 & calc.exe",
		"192.168.1.10;whoami",
		"8.8.8.8",
		"-badhost",
		"evil.example.com",
		"0x08080808",
		"0x7f000001:3389",
		"0177.0.0.1",
		"2130706433",
		"host.arpa",
	} {
		if _, err := LaunchSafeRDPTarget(badTarget); err == nil {
			t.Fatalf("expected LaunchSafeRDPTarget to reject %q", badTarget)
		}
	}

	// Reject hex IP in SMB & HTTP URLs as well.
	if _, err := ValidateAndOpenLanService("smb", `\\0x08080808\share`); err == nil {
		t.Fatalf("expected SMB hex IP literal to be rejected")
	}
	if _, err := ValidateAndOpenLanService("http", "http://0x08080808/admin"); err == nil {
		t.Fatalf("expected HTTP hex IP literal to be rejected")
	}
	if _, err := ValidateAndOpenLanService("http", "http://user:pass@192.168.101.10/admin"); err == nil {
		t.Fatalf("expected HTTP URL with embedded credentials to be rejected")
	}

	// Allow legitimate private HTTP URL with query string (& and =).
	if gotURL, err := ValidateAndOpenLanService("http", "http://192.168.101.10:5000/home?foo=1&bar=2"); err != nil || gotURL != "http://192.168.101.10:5000/home?foo=1&bar=2" {
		t.Fatalf("expected valid private HTTP URL with query string to succeed, got url=%q err=%v", gotURL, err)
	}

	rdpReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/rdp", bytes.NewBufferString(`{"target":"192.168.101.20:3389"}`))
	rdpReq.Header.Set("Content-Type", "application/json")
	rdpReq.Header.Set("Origin", wp.URL())
	rdpResp, _ := http.DefaultClient.Do(rdpReq)
	rdpResp.Body.Close()
	if rdpResp.StatusCode != http.StatusOK || launchedRDP != "192.168.101.20:3389" {
		t.Fatalf("expected RDP launch 200, got status=%d target=%q", rdpResp.StatusCode, launchedRDP)
	}

	// Valid HTTP & SMB open-service, and invalid protocol/injection rejection
	if _, err := ValidateAndOpenLanService("file", "C:\\Windows\\System32"); err == nil {
		t.Fatalf("expected unsupported protocol 'file' to be rejected")
	}
	if _, err := ValidateAndOpenLanService("smb", `\\192.168.101.10\share&calc`); err == nil {
		t.Fatalf("expected SMB command injection to be rejected")
	}

	svcReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/open-service", bytes.NewBufferString(`{"protocol":"http","target":"192.168.101.10:5000/home"}`))
	svcReq.Header.Set("Content-Type", "application/json")
	svcReq.Header.Set("Origin", wp.URL())
	svcResp, _ := http.DefaultClient.Do(svcReq)
	svcResp.Body.Close()
	if svcResp.StatusCode != http.StatusOK || openedBrowser != "http://192.168.101.10:5000/home" {
		t.Fatalf("expected HTTP service launch 200, got status=%d url=%q", svcResp.StatusCode, openedBrowser)
	}

	smbReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/tools/open-service", bytes.NewBufferString(`{"protocol":"smb","target":"192.168.101.10/public"}`))
	smbReq.Header.Set("Content-Type", "application/json")
	smbReq.Header.Set("Origin", wp.URL())
	smbResp, _ := http.DefaultClient.Do(smbReq)
	smbResp.Body.Close()
	if smbResp.StatusCode != http.StatusOK || openedSMB != `\\192.168.101.10\public` {
		t.Fatalf("expected SMB service launch 200, got status=%d unc=%q", smbResp.StatusCode, openedSMB)
	}
}

func TestPhase1DiagAutoFixAndNotifyAdminCooldown(t *testing.T) {
	origCollect := diagCollectConflictsFn
	origFlush := diagFlushDNSFn
	origHosts := cleanHostsConflictsElevatedFn
	origNow := diagNowFn
	defer func() {
		diagCollectConflictsFn = origCollect
		diagFlushDNSFn = origFlush
		cleanHostsConflictsElevatedFn = origHosts
		diagNowFn = origNow
		resetDiagNotifyCooldownForTest()
	}()
	resetDiagNotifyCooldownForTest()

	var collectCalls atomic.Int32
	diagCollectConflictsFn = func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
		n := collectCalls.Add(1)
		if n == 1 {
			return LocalOSConflictSnapshot{
				SystemProxy: SystemProxyCheck{HasConflict: true, ProxyServer: "127.0.0.1:7890"},
				HostsFile:   HostsFileCheck{HasAIOverride: true},
				HostsOverrideDomains: []string{"api.openai.com"},
				ConflictingAdapters:  []DeviceEnvVPNAdapter{{Name: "ThirdPartyProxy0"}},
				AnyConflict:          true,
			}
		}
		return LocalOSConflictSnapshot{
			ConflictingAdapters: []DeviceEnvVPNAdapter{{Name: "ThirdPartyProxy0"}},
			AnyConflict:         true,
		}
	}
	diagFlushDNSFn = func(ctx context.Context) FlushDNSResult {
		return FlushDNSResult{OK: true, Output: "flushed"}
	}
	cleanHostsConflictsElevatedFn = func() error {
		return nil
	}

	var reportCalls atomic.Int32
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/host/report-issue" {
			reportCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"diag_code": "CRND-2026-ABCD",
				"notified":  true,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer routerSrv.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	app.repair = NewRepairManager(filepath.Join(t.TempDir(), "repair_backup.json"), nil)
	app.repair.ops = &fakeRepairOps{
		sysProxy: SystemProxyBackup{HasProxyEnable: true, ProxyEnable: 1, HasProxyServer: true, ProxyServer: "127.0.0.1:7890"},
		envVars:  map[string]string{},
	}
	defer app.Shutdown()

	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-diag-1",
		BusURL:     routerSrv.URL + "/api/host-bus",
		Role:       "member",
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. POST /api/diag/auto-fix
	fixReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/diag/auto-fix", nil)
	fixReq.Header.Set("Origin", wp.URL())
	fixResp, err := http.DefaultClient.Do(fixReq)
	if err != nil {
		t.Fatalf("POST /api/diag/auto-fix failed: %v", err)
	}
	var fixRes DiagAutoFixResult
	_ = json.NewDecoder(fixResp.Body).Decode(&fixRes)
	fixResp.Body.Close()
	if !fixRes.OK || fixRes.Before.TotalIssues != 3 || fixRes.After.TotalIssues != 1 || fixRes.FixedCount != 2 {
		t.Fatalf("unexpected auto-fix result: %+v", fixRes)
	}
	if len(fixRes.ThirdPartyGuides) == 0 || !strings.Contains(fixRes.ThirdPartyGuides[0], "ThirdPartyProxy0") {
		t.Fatalf("expected plain-language third-party software guide, got %+v", fixRes.ThirdPartyGuides)
	}

	// 2. POST /api/diag/notify-admin + 5-minute cooldown dedup
	baseTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	diagNowFn = func() time.Time { return baseTime }

	nReq1, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/diag/notify-admin", bytes.NewBufferString(`{"summary":"线路抖动","category":"route_fluctuation"}`))
	nReq1.Header.Set("Content-Type", "application/json")
	nReq1.Header.Set("Origin", wp.URL())
	nResp1, _ := http.DefaultClient.Do(nReq1)
	var nRes1 DiagNotifyAdminResult
	_ = json.NewDecoder(nResp1.Body).Decode(&nRes1)
	nResp1.Body.Close()
	if !nRes1.OK || !nRes1.Notified || nRes1.DiagCode != "CRND-2026-ABCD" || nRes1.Throttled {
		t.Fatalf("unexpected first notify-admin result: %+v", nRes1)
	}

	// Within 5 minutes -> throttled, router NOT called again
	diagNowFn = func() time.Time { return baseTime.Add(2 * time.Minute) }
	nReq2, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/diag/notify-admin", bytes.NewBufferString(`{"summary":"线路抖动","category":"route_fluctuation"}`))
	nReq2.Header.Set("Content-Type", "application/json")
	nReq2.Header.Set("Origin", wp.URL())
	nResp2, _ := http.DefaultClient.Do(nReq2)
	var nRes2 DiagNotifyAdminResult
	_ = json.NewDecoder(nResp2.Body).Decode(&nRes2)
	nResp2.Body.Close()
	if !nRes2.OK || !nRes2.Throttled || nRes2.Notified || nRes2.DiagCode != "CRND-2026-ABCD" {
		t.Fatalf("expected throttled response within 5m cooldown, got %+v", nRes2)
	}
	if reportCalls.Load() != 1 {
		t.Fatalf("expected router /api/host/report-issue to be called once during cooldown, got %d", reportCalls.Load())
	}
}

func TestPhase1PlainLanguageNoJargonRegression(t *testing.T) {
	forbidden := []string{"WFP", "TUN", "Exit Node", "DERP", "Subnet"}

	// 1. Check all tray states (StatusLine & Tooltip).
	trayInputs := []TrayVisualStateInput{
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1"},
		{Pairing: true, RouterIP: "192.168.101.1"},
		{RoamingFailClosed: true, RouterIP: "192.168.101.1"},
		{BusState: BusStateConnected, RouterIP: "192.168.101.1"},
		{BusState: BusStateConnected, RouterIP: "192.168.101.1", RoamingTunnelConnected: true},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingTunActive: true, RoamingTunnelMode: RoamingTunnelModeEasyTierTun},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingTunnelMode: RoamingTunnelModeConnecting},
		{BusState: BusStateAuthExpired, RouterIP: "192.168.101.1"},
		{BusState: BusStateConnecting, RouterIP: "192.168.101.1"},
	}
	for i, in := range trayInputs {
		st := ComputeTrayVisualState(in)
		combined := st.StatusLine + " | " + st.Tooltip
		for _, kw := range forbidden {
			if strings.Contains(strings.ToUpper(combined), strings.ToUpper(kw)) {
				t.Fatalf("tray case #%d contains forbidden jargon %q: %s", i, kw, combined)
			}
		}
	}

	// 2. Check visible text of main WebUI HTML (strip tags, scripts, styles).
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	rawBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	// Strip <script>...</script>, <style>...</style>, HTML comments, and tags to check user-visible HTML text.
	html := string(rawBytes)
	reScript := regexp.MustCompile(`(?s)<script.*?</script>`)
	reStyle := regexp.MustCompile(`(?s)<style.*?</style>`)
	reComment := regexp.MustCompile(`(?s)<!--.*?-->`)
	reTag := regexp.MustCompile(`<[^>]+>`)
	visible := reTag.ReplaceAllString(reComment.ReplaceAllString(reStyle.ReplaceAllString(reScript.ReplaceAllString(html, " "), " "), " "), " ")

	for _, kw := range forbidden {
		reWord := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(kw) + `\b`)
		if reWord.MatchString(visible) {
			t.Fatalf("main WebUI visible HTML text contains forbidden jargon %q", kw)
		}
	}

	// 3. Verify key Phase 1 UI elements are present & single source of truth (ADR-008) + zero jargon leak.
	for _, must := range []string{
		`id="headerExpiresPill"`,
		`id="btnQuickConnectRouter"`,
		`一键申请接入（无需输码）`,
		`id="btnTogglePairFallback"`,
		`id="chkSettingsRoamingAuto"`,
		`id="roamingAutoStatusPill"`,
		`id="btnJumpSettingsRoamingAuto"`,
		`无感自动漫游`,
		`id="lanToolsCollapseToggle"`,
		`id="popoverLanToolsCard"`,
		`id="memberRouteNoticeBar"`,
		`防抢跑断网保护`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("WebUI HTML missing required Phase 1 element/text %q", must)
		}
	}
	for _, forbiddenAttr := range []string{
		`id="chkRoamingAuto"`,
		`LAN_GUARD / ROAMING_CONNECTED / ROAMING_FAIL_CLOSED`,
		`windows_wfp_dynamic`,
	} {
		if strings.Contains(html, forbiddenAttr) {
			t.Fatalf("WebUI HTML must not contain duplicate switch or technical jargon %q", forbiddenAttr)
		}
	}
}

func TestPhase1DiagAutoFixConcurrencyAndFailureReporting(t *testing.T) {
	origCollect := diagCollectConflictsFn
	origFlush := diagFlushDNSFn
	origHosts := cleanHostsConflictsElevatedFn
	defer func() {
		diagCollectConflictsFn = origCollect
		diagFlushDNSFn = origFlush
		cleanHostsConflictsElevatedFn = origHosts
	}()

	diagCollectConflictsFn = func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
		return LocalOSConflictSnapshot{
			HostsFile:            HostsFileCheck{HasAIOverride: true},
			HostsOverrideDomains: []string{"api.openai.com"},
			AnyConflict:          true,
		}
	}
	diagFlushDNSFn = func(ctx context.Context) FlushDNSResult {
		return FlushDNSResult{OK: true}
	}
	cleanHostsConflictsElevatedFn = func() error {
		return ErrHostsCleanElevationCancelled
	}

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	// Case 1: UAC cancelled -> OK must be false (never hardcoded true).
	res := app.RunDiagAutoFix(context.Background())
	if res.OK {
		t.Fatalf("expected OK=false when hosts clean elevation is cancelled, got %+v", res)
	}

	// Case 2: hostsCleanOpBusy already locked -> returns ErrHostsCleanOpInProgress and OK=false.
	app.hostsCleanOpBusy.Store(true)
	resBusy := app.RunDiagAutoFix(context.Background())
	app.hostsCleanOpBusy.Store(false)
	if resBusy.OK {
		t.Fatalf("expected OK=false when hostsCleanOpBusy is already held, got %+v", resBusy)
	}
	foundBusyDetail := false
	for _, act := range resBusy.Actions {
		if act.Key == "hosts_clean" && !act.OK && strings.Contains(act.Detail, "正在清理") {
			foundBusyDetail = true
		}
	}
	if !foundBusyDetail {
		t.Fatalf("expected hosts_clean action to report concurrent op in progress, got %+v", resBusy.Actions)
	}
}

func TestPhase1NotifyAdminConcurrentCooldownAndCategorySanitization(t *testing.T) {
	origNow := diagNowFn
	defer func() {
		diagNowFn = origNow
		resetDiagNotifyCooldownForTest()
	}()
	resetDiagNotifyCooldownForTest()
	diagNowFn = func() time.Time {
		return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	}

	var calls atomic.Int32
	var gotCat atomic.Value
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/host/report-issue" {
			var body struct {
				Category string `json:"category"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotCat.Store(body.Category)
			calls.Add(1)
			time.Sleep(40 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"diag_code": "CRND-RACE-0001",
				"notified":  true,
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer routerSrv.Close()

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "settings.json")
	defer app.Shutdown()

	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-race-1",
		BusURL:     routerSrv.URL + "/api/host-bus",
		Role:       "member",
	}
	app.mu.Unlock()

	const workers = 10
	var wg sync.WaitGroup
	var notifiedCount atomic.Int32
	var throttledCount atomic.Int32
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			// Pass invalid category characters to verify whitelist normalization.
			res, status := app.NotifyAdminIssue(context.Background(), "并发线路波动", "bad/cat!@#")
			if status != http.StatusOK || !res.OK {
				t.Errorf("unexpected status=%d res=%+v", status, res)
				return
			}
			if res.Notified {
				notifiedCount.Add(1)
			}
			if res.Throttled {
				throttledCount.Add(1)
			}
		}()
	}
	wg.Wait()

	if calls.Load() != 1 || notifiedCount.Load() != 1 || throttledCount.Load() != workers-1 {
		t.Fatalf("expected exactly 1 router call and %d throttled, got calls=%d notified=%d throttled=%d",
			workers-1, calls.Load(), notifiedCount.Load(), throttledCount.Load())
	}
	if cat, _ := gotCat.Load().(string); cat != "route_fluctuation" {
		t.Fatalf("expected invalid category normalized to route_fluctuation, got %q", cat)
	}
}
