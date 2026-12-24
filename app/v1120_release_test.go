package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestV1120WiFiRandomMACDetectionAndNetshInjectionDefense(t *testing.T) {
	// 1. IEEE 802.3 locally administered unicast MAC check (2nd hex nibble in 2, 6, A, E)
	cases := []struct {
		mac  string
		want bool
	}{
		{"02:11:22:33:44:55", true},
		{"a6-bb-cc-dd-ee-ff", true},
		{"DA:12:34:56:78:9A", true},
		{"fe:00:11:22:33:44", true},
		{"00:11:22:33:44:55", false}, // factory OUI
		{"B4:2E:99:11:22:33", false}, // factory OUI
		{"C8:3A:35:00:11:22", false}, // factory OUI
		{"03:11:22:33:44:55", false}, // multicast bit set
		{"invalid", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isLocallyAdministeredMAC(tc.mac); got != tc.want {
			t.Errorf("isLocallyAdministeredMAC(%q) = %v, want %v", tc.mac, got, tc.want)
		}
	}

	// 2. Parse English & Chinese netsh wlan show interfaces output (ignoring BSSID)
	enOut := `
There is 1 interface on the system:

    Name                   : Wi-Fi
    Description            : Intel(R) Wi-Fi 6E AX211 160MHz
    GUID                   : 12345678-1234-1234-1234-1234567890ab
    Physical address       : d2:4a:91:cc:22:10
    State                  : connected
    SSID                   : OpenWrt-5G
    BSSID                  : 00:11:22:33:44:55
`
	iface, ssid, mac, conn := parseNetshWLANInterfaces(enOut)
	if !conn || iface != "Wi-Fi" || ssid != "OpenWrt-5G" || mac != "D2:4A:91:CC:22:10" {
		t.Fatalf("unexpected EN netsh parse: iface=%q ssid=%q mac=%q conn=%v", iface, ssid, mac, conn)
	}

	zhOut := `
系统上有 1 个接口:

    名称                   : WLAN
    物理地址               : 06:aa:bb:cc:dd:ee
    状态                   : 已连接
    SSID                   : CairnOffice-5G
    AP BSSID               : 00:11:22:33:44:55
`
	iface2, ssid2, mac2, conn2 := parseNetshWLANInterfaces(zhOut)
	if !conn2 || iface2 != "WLAN" || ssid2 != "CairnOffice-5G" || mac2 != "06:AA:BB:CC:DD:EE" {
		t.Fatalf("unexpected ZH netsh parse: iface=%q ssid=%q mac=%q conn=%v", iface2, ssid2, mac2, conn2)
	}

	// 3. Strict SSID validation against command / argument injection
	badSSIDs := []string{
		"",
		"   ",
		"OpenWrt & calc.exe",
		"OpenWrt;whoami",
		"OpenWrt|dir",
		`OpenWrt" randommac=enable`,
		"OpenWrt'test",
		"OpenWrt$(id)",
		"OpenWrt`id`",
		"OpenWrt\r\nEvil",
		"OpenWrt%PATH%",
		strings.Repeat("A", 33),
	}
	for _, bad := range badSSIDs {
		if err := validateWiFiSSIDForNetsh(bad); err == nil {
			t.Errorf("validateWiFiSSIDForNetsh(%q) unexpectedly succeeded", bad)
		}
	}
	for _, good := range []string{"OpenWrt-5G", "Office WiFi 2.4G", "成蹊办公网络_5G", "Cairn.Lab+1"} {
		if err := validateWiFiSSIDForNetsh(good); err != nil {
			t.Errorf("validateWiFiSSIDForNetsh(%q) unexpectedly failed: %v", good, err)
		}
	}

	// 4. Mock netsh runner end-to-end detect + disable
	var capturedArgs [][]string
	disabled := false
	mockRunner := func(ctx context.Context, args ...string) (string, error) {
		capturedArgs = append(capturedArgs, append([]string(nil), args...))
		if len(args) >= 3 && args[0] == "wlan" && args[1] == "show" && args[2] == "interfaces" {
			if disabled {
				return strings.ReplaceAll(enOut, "d2:4a:91:cc:22:10", "b4:2e:99:11:22:33"), nil
			}
			return enOut, nil
		}
		if len(args) == 5 && args[0] == "wlan" && args[1] == "set" && args[2] == "profileparameter" &&
			args[3] == "name=OpenWrt-5G" && args[4] == "randommac=disable" {
			disabled = true
			return "Profile OpenWrt-5G updated successfully.", nil
		}
		return "", nil
	}

	st := detectWiFiRandomMACWithRunner(context.Background(), true, mockRunner)
	if !st.OK || !st.Connected || !st.IsRandomMAC || st.SSID != "OpenWrt-5G" {
		t.Fatalf("expected random MAC detected, got %+v", st)
	}

	res := disableWiFiRandomMACWithRunner(context.Background(), true, "", mockRunner)
	if !res.OK || res.SSID != "OpenWrt-5G" || res.Status.IsRandomMAC {
		t.Fatalf("expected disableWiFiRandomMAC success, got %+v", res)
	}

	// 5. Anti-risk integration emits local:wifi_random_mac card with 1-click repair action
	mgr := NewAntiRiskGuardManager()
	ar := mgr.EvaluateAlerts(AntiRiskEvalInput{
		WiFiRandomMAC: st,
	})
	found := false
	for _, card := range ar.Alerts {
		if card.ID == "local:wifi_random_mac" && card.Category == "wifi_random_mac" {
			found = true
			if len(card.Actions) == 0 || card.Actions[0].Endpoint != "/api/wifi/disable-random-mac" {
				t.Fatalf("unexpected wifi_random_mac card actions: %+v", card.Actions)
			}
		}
	}
	if !found {
		t.Fatalf("expected local:wifi_random_mac alert card, got %+v", ar.Alerts)
	}
}

func TestV1120ExistingLineAutoRebindAndOnlineDeviceGuard(t *testing.T) {
	var bindCalls []map[string]any
	staleOnline := false

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			var req struct {
				ID     any `json:"id"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Params.Name {
			case "list_proxies":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"proxies": []map[string]any{
								{
									"slot_id":    "slot_01",
									"label":      "美国硅谷独享云",
									"exit_ip":    "198.51.100.88",
									"country":    "United States",
									"city":       "San Jose",
									"latency_ms": 142,
									"status":     "ok",
								},
							},
						},
					},
				})
			case "list_devices":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"devices": []map[string]any{
								{"ip": "192.168.103.50", "mac": "D2:11:22:33:44:55", "slot_id": "slot_01", "online": staleOnline},
								{"ip": "192.168.103.66", "mac": "B4:2E:99:11:22:33", "slot_id": "direct", "online": true},
							},
						},
					},
				})
			case "bind_device":
				bindCalls = append(bindCalls, req.Params.Arguments)
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			}
		case "/api/ext/exit-profile":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"schema":            ExitProfileSchemaV1,
				"ready":             true,
				"fixed_residential": true,
				"online":            true,
				"exit_ip":           "198.51.100.88",
				"country_name":      "United States",
				"city":              "San Jose",
				"iana_timezone":     "America/Los_Angeles",
				"slot_id":           "slot_01",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer routerSrv.Close()

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  routerSrv.URL,
				McpURL:   routerSrv.URL + "/mcp",
				Token:    "tok_rebind_v1120",
				RouterIP: "192.168.103.1",
			}, nil
		},
		detectLocalLANIP: func(string) string { return "192.168.103.66" },
		exitProfileRetry: 0,
	})

	// 1. Query detects existing healthy line with stale offline binding
	rep := eng.QueryExistingLines(context.Background())
	if !rep.OK || !rep.Paired || rep.Recommended == nil || rep.Recommended.SlotID != "slot_01" {
		t.Fatalf("unexpected existing lines report: %+v", rep)
	}
	if len(rep.Recommended.StaleOfflineDevices) != 1 || rep.Recommended.StaleOfflineDevices[0] != "192.168.103.50" {
		t.Fatalf("expected 1 stale offline device, got %+v", rep.Recommended)
	}

	// 2. Rebind cleanly releases stale offline device -> direct, then exclusively binds local PC -> slot_01
	res := eng.RebindExistingLine(context.Background(), RebindExistingVPSRequest{SlotID: "slot_01"})
	if !res.OK || !res.FixedExitReady || res.BoundDeviceIP != "192.168.103.66" || len(res.ReleasedStaleDevices) != 1 {
		t.Fatalf("unexpected rebind result: %+v", res)
	}
	if len(bindCalls) != 2 {
		t.Fatalf("expected 2 bind_device calls (release stale + bind local), got %d: %+v", len(bindCalls), bindCalls)
	}
	if bindCalls[0]["device"] != "192.168.103.50" || bindCalls[0]["slot_id"] != "direct" {
		t.Fatalf("first bind_device must release stale offline device to direct, got %+v", bindCalls[0])
	}
	if bindCalls[1]["device"] != "192.168.103.66" || bindCalls[1]["slot_id"] != "slot_01" || bindCalls[1]["allow_shared"] != false {
		t.Fatalf("second bind_device must exclusively bind local PC, got %+v", bindCalls[1])
	}

	// 3. Safety guard: if another device on the slot is ONLINE, refuse to hijack it
	staleOnline = true
	resBlocked := eng.RebindExistingLine(context.Background(), RebindExistingVPSRequest{SlotID: "slot_01"})
	if resBlocked.OK || !strings.Contains(resBlocked.Error, "其他在线设备") {
		t.Fatalf("expected rebind blocked when another device is online, got %+v", resBlocked)
	}
}

func TestV1120WiFiDisableEndpointRejectsCrossOriginAndInjection(t *testing.T) {
	wp := &WebPanelServer{}

	// Cross-origin POST must be rejected 403
	reqBadOrigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/wifi/disable-random-mac", bytes.NewBufferString(`{"ssid":"OpenWrt-5G"}`))
	reqBadOrigin.RemoteAddr = "127.0.0.1:54321"
	reqBadOrigin.Host = "127.0.0.1:18618"
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	reqBadOrigin.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	wp.handleWiFiDisableRandomMAC(rec, reqBadOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d", rec.Code)
	}

	// Injection SSID must be rejected 400
	prevOverride := wifiNetshRunnerOverride
	wifiNetshRunnerOverride = func(ctx context.Context, args ...string) (string, error) {
		return "", nil
	}
	defer func() { wifiNetshRunnerOverride = prevOverride }()

	reqInject := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/wifi/disable-random-mac", bytes.NewBufferString(`{"ssid":"Bad&whoami"}`))
	reqInject.RemoteAddr = "127.0.0.1:54321"
	reqInject.Host = "127.0.0.1:18618"
	reqInject.Header.Set("Origin", "http://127.0.0.1:18618")
	reqInject.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	wp.handleWiFiDisableRandomMAC(rec2, reqInject)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for injection SSID, got %d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestV1120BeginnerWizardUIAndPureWhiteCompliance(t *testing.T) {
	if AppVersion != "1.14.6" {
		t.Fatalf("expected AppVersion 1.14.6, got %q", AppVersion)
	}
	if cairnVersionedIconFileName(AppVersion) != "cairn_v1146.ico" {
		t.Fatalf("unexpected cairn icon name: %s", cairnVersionedIconFileName(AppVersion))
	}
	if vaultVersionedIconFileName(AppVersion) != "vault_v1146.ico" {
		t.Fatalf("unexpected vault icon name: %s", vaultVersionedIconFileName(AppVersion))
	}

	// Required v1.12.0 Beginner Wizard HTML elements
	for _, req := range []string{
		`id="beginnerWizardView"`,
		`id="btnExitBeginnerWizard"`,
		`进入高级面板 →`,
		`id="bwStepper1"`,
		`id="bwStepper2"`,
		`id="bwStepper3"`,
		`id="btnWizStep1Primary"`,
		`id="wizWifiRandomMacCard"`,
		`id="btnWizDisableRandomMac"`,
		`一键关闭随机 Wi-Fi 地址`,
		`id="wizExistingLineBox"`,
		`id="btnWizRebindExisting"`,
		`id="btnWizVpsPasteParse"`,
		`id="btnWizVpsStart"`,
		`id="btnWizStep3Launch"`,
		`一键配置并打开 AI 安全舱`,
		`id="wizSubstepTz"`,
		`id="wizSubstepExt"`,
		`id="wizSubstepVault"`,
		`id="wizSubstepLaunch"`,
		`id="btnOpenBeginnerWizardOverview"`,
		`id="btnOpenBeginnerWizardSettings"`,
		`v1.14.6 · CairnOS`,
	} {
		if !strings.Contains(panelBodyHTML, req) {
			t.Errorf("panelBodyHTML missing v1.12.0 element %q", req)
		}
	}

	// Required CSS classes
	for _, cssReq := range []string{
		`.popover-shell.wizard-mode-active #popoverTopbar`,
		`.beginner-wizard-view`,
		`.bw-stepper`,
		`.bw-amber-card`,
		`.bw-existing-box`,
		`.bw-checklist`,
	} {
		if !strings.Contains(panelHeadCSS, cssReq) {
			t.Errorf("panelHeadCSS missing v1.12.0 style %q", cssReq)
		}
	}

	// Required JS functions & endpoints
	for _, jsReq := range []string{
		`function syncBeginnerWizardMode`,
		`function runWizStep3FourInOne`,
		`/api/wifi/random-mac`,
		`/api/wifi/disable-random-mac`,
		`/api/onboard/vps/existing-lines`,
		`/api/onboard/vps/rebind-existing`,
		`将本机直接锁定到已有云出口`,
	} {
		if !strings.Contains(panelScriptHTML, jsReq) {
			t.Errorf("panelScriptHTML missing v1.12.0 logic %q", jsReq)
		}
	}

	// Pure-white check: vault preflight must use "固定独享云出口" instead of "固定独享住宅出口"
	ok, _, reason := ValidateExitProfileReady(&ExitProfile{
		Online:           true,
		Ready:            true,
		FixedResidential: false,
		IANATimezone:     "America/Los_Angeles",
	}, "linux")
	if ok || strings.Contains(reason, "住宅") || !strings.Contains(reason, "固定独享云出口") {
		t.Fatalf("expected pure-white '固定独享云出口' reason, got ok=%v reason=%q", ok, reason)
	}

	// Zero sensitive words in UI
	for _, forbidden := range []string{"固定独享住宅出口", "海外主机", "美国住宅", "固定住宅出口", "lisahost"} {
		if strings.Contains(panelBodyHTML, forbidden) || strings.Contains(panelScriptHTML, forbidden) {
			t.Errorf("UI contains forbidden sensitive wording %q", forbidden)
		}
	}
}
