package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestV1143VersionAndUIContracts(t *testing.T) {
	if AppVersion != "1.14.9" {
		t.Fatalf("expected AppVersion 1.14.9, got %q", AppVersion)
	}
	for _, want := range []string{
		`id="tabSettingsUpdateDot"`,
		`v1.14.9 · CairnOS`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing v1.14.3 element %q", want)
		}
	}
	for _, want := range []string{
		`updateSettingsTabUpdateDot`,
		`data.ota_status`,
		`/api/pair/silent`,
		`wizVpsAdvFold`,
		`端口号?`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing v1.14.3 hook %q", want)
		}
	}
	if !strings.Contains(panelHeadCSS, ".tab-dot") {
		t.Errorf("panelHeadCSS missing .tab-dot style")
	}
}

func TestV1143Feature1_FreshInstallAutoSwitch19216811To1231AndNon11Guard(t *testing.T) {
	// Isolate user config dirs so SetupRouterAndPair never pollutes real %LOCALAPPDATA%\CairnHelper\router_passcode.dat
	tmpEnv := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmpEnv)
	t.Setenv("XDG_CONFIG_HOME", tmpEnv)
	t.Setenv("HOME", tmpEnv)

	// Case A: Fresh install on 192.168.1.1 -> switches to 192.168.123.1 and updates saved creds
	var switchCalls atomic.Int32
	var pairedCreds PairingCache
	var cookieBase string

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		setupRouterPassword: func(ctx context.Context, gatewayIP string, port int, password string) ([]*http.Cookie, error) {
			return []*http.Cookie{{Name: "cairn_sess", Value: "fresh-11"}}, nil
		},
		onRouterCookies: func(baseURL string, cookies []*http.Cookie) {
			cookieBase = baseURL
		},
		tryAutoPair: func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
			return PairingCache{
				RouterIP:   gatewayIP,
				RouterPort: port,
				McpToken:   "tok-fresh-11",
				McpURL:     McpEndpointURL(gatewayIP, port, DefaultMcpPath),
				BusURL:     BusEndpointURL(gatewayIP, port),
			}, false, nil
		},
		switchDefaultLANSubnet: func(ctx context.Context, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (string, bool, string) {
			switchCalls.Add(1)
			if oldIP != "192.168.1.1" {
				t.Errorf("expected oldIP 192.168.1.1, got %q", oldIP)
			}
			return "192.168.123.1", true, "已自动将新装路由器网段从 192.168.1.1 切换至 192.168.123.1/24（避免与光猫冲突）"
		},
		onPaired: func(creds PairingCache) {
			pairedCreds = creds
		},
	})

	st, code, err := eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.1.1",
		Password:         "StrongPass#2026",
		ConfirmPassword:  "StrongPass#2026",
		AcceptCompliance: true,
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("SetupRouterAndPair failed: code=%d err=%v", code, err)
	}
	if switchCalls.Load() != 1 {
		t.Fatalf("expected switchDefaultLANSubnet called once for 192.168.1.1, got %d", switchCalls.Load())
	}
	if pairedCreds.RouterIP != "192.168.123.1" || !strings.Contains(pairedCreds.McpURL, "192.168.123.1") || !strings.Contains(pairedCreds.BusURL, "192.168.123.1") {
		t.Fatalf("expected paired creds rewritten to 192.168.123.1, got %+v", pairedCreds)
	}
	if st.GatewayIP != "192.168.123.1" || st.RouterURL != "http://192.168.123.1/" {
		t.Fatalf("expected wizard status updated to 192.168.123.1, got %+v", st)
	}
	if cookieBase != "http://192.168.123.1" {
		t.Fatalf("expected cookies migrated to http://192.168.123.1, got %q", cookieBase)
	}

	// Case B: Router already on custom/safe LAN (192.168.103.1) -> MUST NOT trigger subnet switch!
	var customSwitchCalls atomic.Int32
	engCustom := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		setupRouterPassword: func(ctx context.Context, gatewayIP string, port int, password string) ([]*http.Cookie, error) {
			return nil, nil
		},
		tryAutoPair: func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
			return PairingCache{
				RouterIP:   gatewayIP,
				RouterPort: port,
				McpToken:   "tok-custom-103",
			}, false, nil
		},
		switchDefaultLANSubnet: func(ctx context.Context, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (string, bool, string) {
			customSwitchCalls.Add(1)
			return "192.168.123.1", true, ""
		},
	})
	stCustom, codeCustom, errCustom := engCustom.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.103.1",
		Password:         "StrongPass#2026",
		ConfirmPassword:  "StrongPass#2026",
		AcceptCompliance: true,
	})
	if errCustom != nil || codeCustom != http.StatusOK {
		t.Fatalf("custom LAN setup failed: code=%d err=%v", codeCustom, errCustom)
	}
	if customSwitchCalls.Load() != 0 {
		t.Fatalf("MUST NOT switch subnet for non-192.168.1.1 router, got %d calls", customSwitchCalls.Load())
	}
	if stCustom.GatewayIP != "192.168.103.1" {
		t.Fatalf("expected GatewayIP preserved as 192.168.103.1, got %q", stCustom.GatewayIP)
	}

	// Case C: Direct guard in defaultWizardSwitchDefaultLANSubnet rejects non-192.168.1.1 IPs
	for _, nonDefaultIP := range []string{"192.168.123.1", "192.168.101.1", "192.168.103.1", "10.0.0.1", ""} {
		ip, switched, _ := defaultWizardSwitchDefaultLANSubnet(context.Background(), nil, nonDefaultIP, 80, nil, "tok", "")
		if switched || ip != nonDefaultIP {
			t.Fatalf("defaultWizardSwitchDefaultLANSubnet(%q) must be no-op, got (%q, %v)", nonDefaultIP, ip, switched)
		}
	}
}

func TestV1143Feature2_SilentLanPairAndSecurityBoundaries(t *testing.T) {
	// Part A: Pre-approved router returns status="approved" on /api/pairing/request -> CreatePairRequest fetches token immediately!
	var statusHits atomic.Int32
	srvPreApproved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               true,
				"version":          "1.0.8",
				"device_model":     "Cudy TR3600 v1",
				"needs_onboarding": false,
			})
		case "/api/pairing/request":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"request_id": "req-pre-1",
				"status":     "approved",
			})
		case "/api/pairing/status":
			statusHits.Add(1)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":        true,
				"status":    "approved",
				"mcp_token": "tok-silent-preapproved",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvPreApproved.Close()

	app := NewAppController("192.168.123.1", 80)
	app.cachePath = t.TempDir() + "/pairing.json"
	app.settingsPath = t.TempDir() + "/settings.json"
	rc := NewRouterClient("192.168.123.1", 80)
	rc.BaseURL = srvPreApproved.URL
	app.pairClientOvr = rc

	// Reject public IP strictly
	pubRes := app.TrySilentLanPair(context.Background(), "8.8.8.8")
	if pubRes.OK || pubRes.SilentPaired {
		t.Fatalf("public IP must be rejected by TrySilentLanPair, got %+v", pubRes)
	}

	// Succeed silently on pre-approved local LAN router
	res := app.TrySilentLanPair(context.Background(), "192.168.123.1")
	if !res.OK || !res.SilentPaired || statusHits.Load() != 1 {
		t.Fatalf("expected silent pair success with 1 immediate status fetch, got res=%+v statusHits=%d", res, statusHits.Load())
	}
	if app.creds == nil || app.creds.McpToken != "tok-silent-preapproved" {
		t.Fatalf("expected creds saved after silent pair, got %+v", app.creds)
	}

	// Part B: Legacy / passcode router returning pending -> degrades smoothly + cooldown prevents spam
	var reqHits atomic.Int32
	srvPending := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               true,
				"version":          "1.0.7",
				"needs_onboarding": false,
			})
		case "/api/pairing/request":
			reqHits.Add(1)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"request_id": "req-pend-1",
				"status":     "pending",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvPending.Close()

	app2 := NewAppController("192.168.103.1", 80)
	rc2 := NewRouterClient("192.168.103.1", 80)
	rc2.BaseURL = srvPending.URL
	app2.pairClientOvr = rc2

	res2 := app2.TrySilentLanPair(context.Background(), "192.168.103.1")
	if !res2.OK || res2.SilentPaired || !res2.NeedsApproval {
		t.Fatalf("expected smooth degradation with needs_approval=true, got %+v", res2)
	}
	// Second immediate call must be skipped by cooldown (no spam!)
	res2Again := app2.TrySilentLanPair(context.Background(), "192.168.103.1")
	if !res2Again.CooldownSkipped || reqHits.Load() != 1 {
		t.Fatalf("expected cooldown to prevent duplicate pairing requests, got res=%+v hits=%d", res2Again, reqHits.Load())
	}
}

func TestV1143Feature3And4_VPSHandshakeEOFHintImportErrorLogAndSingleTrialRetry(t *testing.T) {
	// Case 1: Step 1 SSH handshake EOF on default port 22 -> friendly custom-port reminder
	srvOK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "license_state": "active"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvOK.Close()

	engEOF := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: srvOK.URL, McpURL: srvOK.URL + "/mcp", Token: "tok-1", RouterIP: "192.168.123.1"}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return nil, errors.New("ssh: handshake failed: EOF")
		},
	})
	if _, _, err := engEOF.Start(OnboardVPSStartRequest{
		Host: "198.51.100.30", Port: 22, Username: "root", AuthType: "password", Password: "SecretPass#2026",
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	stEOF := waitForVPSState(t, engEOF, vpsWizardStateError, vpsWizardStateDone)
	if !strings.Contains(stEOF.Message, "默认 22 端口") || !strings.Contains(stEOF.Message, "高级选项") {
		t.Fatalf("expected friendly port-22 EOF hint, got %q", stEOF.Message)
	}
	if strings.Contains(stEOF.Message, "SecretPass#2026") {
		t.Fatalf("password leaked in error message!")
	}

	// Case 2: Step 3 import_proxies fails with unlicensed error -> silently claims ONCE and retries ONCE!
	var importCalls atomic.Int32
	var claimCalls atomic.Int32
	srvStep3Retry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			// Pretend preflight saw 404 (older check) so Step 3 hits the unlicensed error first
			w.WriteHeader(http.StatusNotFound)
		case "/api/license/claim":
			claimCalls.Add(1)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "7天体验已激活"})
		case "/mcp":
			var rpc struct {
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			switch rpc.Params.Name {
			case "import_proxies":
				n := importCalls.Add(1)
				if n == 1 {
					writeJSON(w, http.StatusOK, map[string]any{
						"jsonrpc": "2.0",
						"result": map[string]any{
							"isError": true,
							"content": []map[string]any{{"type": "text", "text": "设备尚未激活授权，请先领取 7 天体验授权"}},
						},
					})
					return
				}
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"result": map[string]any{
						"isError": false,
						"content": []map[string]any{{"type": "text", "text": `{"slot_id":"slot-retry-ok"}`}},
					},
				})
			case "test_proxies":
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "result": map[string]any{"isError": false}})
			default:
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "result": map[string]any{"isError": false}})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvStep3Retry.Close()

	fakeSSH := &fakeVPSSSHRunner{
		onRun: func(cmd string) (string, string, error) {
			switch {
			case strings.Contains(cmd, "--check-only"):
				return `JSON_REPORT={"mode":"check","ok":true,"public_ip":"198.51.100.31","country":"US","city":"LA","virt":"kvm","ram_total_mb":1024,"disk_free_gb":15,"port_443_free":true}`, "", nil
			case strings.Contains(cmd, "--mode egress"):
				return `JSON_REPORT={"mode":"egress","ok":true,"egress":{"ok":true,"port":443,"cred_file":"/etc/cairn-egress/import-uri.txt"}}`, "", nil
			case strings.Contains(cmd, "cat '/etc/cairn-egress/import-uri.txt'"):
				return "https://u1:ProxySecret99@198.51.100.31:443#US-Test", "", nil
			default:
				return "", "", nil
			}
		},
	}
	bindFalse := false
	engRetry := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: srvStep3Retry.URL, McpURL: srvStep3Retry.URL + "/mcp", Token: "tok-retry", RouterIP: "192.168.123.1"}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return fakeSSH, nil
		},
		fetchExitProfile: func(ctx context.Context, baseURL, token string) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK: true,
				Profile: &ExitProfile{
					Ready:            true,
					FixedResidential: true,
					SlotID:           "slot-retry-ok",
					ExitIP:           "198.51.100.31",
					IANATimezone:     "America/Los_Angeles",
				},
			}
		},
		exitProfileRetry: 0,
	})
	if _, _, err := engRetry.Start(OnboardVPSStartRequest{
		Host: "198.51.100.31", Port: 24186, Username: "root", AuthType: "password", Password: "SecretPass#2026", Mode: "egress", BindThisDevice: &bindFalse,
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	stRetry := waitForVPSState(t, engRetry, vpsWizardStateError, vpsWizardStateDone)
	if stRetry.State != vpsWizardStateDone {
		t.Fatalf("expected Step 3 retry after silent auto-claim to succeed, got %+v", stRetry)
	}
	if claimCalls.Load() != 1 || importCalls.Load() != 2 {
		t.Fatalf("expected exactly 1 silent claim + 2 import_proxies calls (single retry), got claim=%d import=%d", claimCalls.Load(), importCalls.Load())
	}

	// Case 3: Step 3 import_proxies fails permanently -> redacted real error summary appears in logs & message (zero secret leak!)
	srvStep3Fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "license_state": "active"})
		case "/mcp":
			writeJSON(w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": "槽位数量已达上限（max=16），URI=https://u1:ProxySecret99@198.51.100.31:443"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvStep3Fail.Close()

	engFail := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: srvStep3Fail.URL, McpURL: srvStep3Fail.URL + "/mcp", Token: "tok-fail", RouterIP: "192.168.123.1"}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return fakeSSH, nil
		},
	})
	if _, _, err := engFail.Start(OnboardVPSStartRequest{
		Host: "198.51.100.31", Port: 22, Username: "root", AuthType: "password", Password: "SecretPass#2026", Mode: "egress", BindThisDevice: &bindFalse,
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	stFail := waitForVPSState(t, engFail, vpsWizardStateError, vpsWizardStateDone)
	joinedLogs := strings.Join(stFail.Logs, "\n")
	if !strings.Contains(joinedLogs, "槽位数量已达上限") {
		t.Fatalf("expected sanitized real error summary in progress logs, got logs=%v", stFail.Logs)
	}
	if strings.Contains(joinedLogs, "ProxySecret99") || strings.Contains(stFail.Message, "ProxySecret99") {
		t.Fatalf("proxy password leaked in logs/message! logs=%v msg=%q", stFail.Logs, stFail.Message)
	}
}

type fakeVPSSSHRunner struct {
	onRun func(cmd string) (string, string, error)
}

func (f *fakeVPSSSHRunner) Run(_ context.Context, cmd string) (string, string, error) {
	if f.onRun != nil {
		return f.onRun(cmd)
	}
	return "", "", nil
}

func (f *fakeVPSSSHRunner) Close() error { return nil }

func TestV1143Feature5_RouterManageStatusSurfacesOTAUpdateAndLegacyCompat(t *testing.T) {
	const tok = "tok-ota-status-v1143"

	// Part A: Router /api/status returns ota_status with has_update=true -> surfaced directly in /api/router/manage/status!
	srvWithOTA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":           true,
				"version":      "1.0.8",
				"device_model": "Cudy TR3600 v1",
				"arch":         "linux/arm64",
			})
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "active",
			})
		case "/api/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true,
				"ota_status": map[string]any{
					"checked_at":      1770000000,
					"current_version": "1.0.8",
					"latest_version":  "1.0.9",
					"has_update":      true,
					"min_from_ok":     true,
					"released_at":     "2026-12-23T00:00:00Z",
					"notes":           "修复若干稳定性问题并优化分流性能",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvWithOTA.Close()

	wp := &WebPanelServer{
		app: &AppController{
			creds: &PairingCache{RouterIP: "192.168.123.1", RouterPort: 80, McpToken: tok},
		},
		routerManageBaseURLOverride: srvWithOTA.URL,
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/router/manage/status", nil)
	req.RemoteAddr = "127.0.0.1:52111"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", "http://127.0.0.1:18618")
	rec := httptest.NewRecorder()
	wp.handleRouterManageStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp RouterManageStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.OTAStatus == nil || !resp.OTAStatus.HasUpdate || resp.OTAStatus.LatestVersion != "1.0.9" || !strings.Contains(resp.OTAStatus.ReleaseNotes, "优化分流性能") {
		t.Fatalf("expected ota_status with has_update=true & latest_version=1.0.9, got %+v", resp.OTAStatus)
	}

	// Part B: Legacy router where /api/status returns 404 -> /api/router/manage/status still returns 200 OK with nil OTAStatus!
	srvLegacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": "1.0.6"})
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "license_state": "active"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvLegacy.Close()

	wpLegacy := &WebPanelServer{
		app: &AppController{
			creds: &PairingCache{RouterIP: "192.168.123.1", RouterPort: 80, McpToken: tok},
		},
		routerManageBaseURLOverride: srvLegacy.URL,
	}
	recLeg := httptest.NewRecorder()
	wpLegacy.handleRouterManageStatus(recLeg, req)
	if recLeg.Code != http.StatusOK {
		t.Fatalf("legacy router expected 200, got %d: %s", recLeg.Code, recLeg.Body.String())
	}
	var respLeg RouterManageStatusResponse
	_ = json.Unmarshal(recLeg.Body.Bytes(), &respLeg)
	if !respLeg.OK || respLeg.OTAStatus != nil {
		t.Fatalf("legacy router expected OK=true and nil OTAStatus, got %+v", respLeg)
	}

	// Ensure fmt is used cleanly if needed
	_ = fmt.Sprintf("%s", resp.OTAStatus.LatestVersion)
}
