package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestV1110PreflightFailsImmediatelyAtZeroPctWhenRouterUnlicensed(t *testing.T) {
	var sshDialCalled atomic.Int32
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/license/status" {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "unlicensed",
				"trial_active":  false,
				"trial_expired": false,
				"license": map[string]any{
					"activated":     false,
					"degraded":      true,
					"license_state": "unlicensed",
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer routerSrv.Close()

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  routerSrv.URL,
				McpURL:   routerSrv.URL + "/mcp",
				Token:    "tok_unlicensed_test",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshDialCalled.Add(1)
			return nil, fmt.Errorf("should never dial SSH when router is unlicensed")
		},
	})

	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     "198.51.100.10",
		Port:     22,
		Username: "root",
		AuthType: "password",
		Password: "TestPassword#123",
		Mode:     "egress",
	})
	if err != nil {
		t.Fatalf("Start returned unexpected validation error: %v", err)
	}

	final := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if final.State != vpsWizardStateError {
		t.Fatalf("expected error state, got %+v", final)
	}
	if final.Step != 0 || final.ProgressPct != 0 {
		t.Fatalf("expected immediate 0%% failure at step 0, got step=%d pct=%d", final.Step, final.ProgressPct)
	}
	if final.ErrorCode != "router_unlicensed" {
		t.Fatalf("expected error_code=router_unlicensed, got %q (status=%+v)", final.ErrorCode, final)
	}
	if sshDialCalled.Load() != 0 {
		t.Fatalf("expected zero SSH dials when router is unlicensed, got %d", sshDialCalled.Load())
	}
}

func TestV1110PreflightFallbackToMCPDetectsUnlicensed(t *testing.T) {
	var sshDialCalled atomic.Int32
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			w.WriteHeader(http.StatusUnauthorized)
		case "/mcp":
			writeJSON(w, http.StatusOK, map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"isError": true,
					"content": []map[string]any{
						{"type": "text", "text": "LICENSE_REQUIRED: 路由器尚未激活永久授权"},
					},
				},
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
				Token:    "tok_mcp_unlicensed",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshDialCalled.Add(1)
			return nil, fmt.Errorf("should not dial SSH")
		},
	})

	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     "198.51.100.11",
		Port:     22,
		Username: "root",
		AuthType: "password",
		Password: "TestPassword#123",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	final := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if final.State != vpsWizardStateError || final.ErrorCode != "router_unlicensed" || final.ProgressPct != 0 || final.Step != 0 {
		t.Fatalf("expected MCP fallback router_unlicensed at 0%%, got %+v", final)
	}
	if sshDialCalled.Load() != 0 {
		t.Fatalf("expected zero SSH dials, got %d", sshDialCalled.Load())
	}
}

func TestV1110PreflightFailsImmediatelyWhenRouterUnreachable(t *testing.T) {
	var sshDialCalled atomic.Int32
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  closedURL,
				McpURL:   closedURL + "/mcp",
				Token:    "tok_unreachable",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshDialCalled.Add(1)
			return nil, fmt.Errorf("should not dial SSH")
		},
	})

	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     "198.51.100.12",
		Port:     22,
		Username: "root",
		AuthType: "password",
		Password: "TestPassword#123",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	final := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if final.State != vpsWizardStateError || final.ErrorCode != "router_unreachable" || final.ProgressPct != 0 || final.Step != 0 {
		t.Fatalf("expected router_unreachable at 0%%, got %+v", final)
	}
	if sshDialCalled.Load() != 0 {
		t.Fatalf("expected zero SSH dials, got %d", sshDialCalled.Load())
	}
}

func TestV1110SelfService443DetectedAndForceReinstallSucceeds(t *testing.T) {
	const (
		sshPass     = "ReinstallSSH#2026!"
		proxyUser   = "cairn_re"
		proxyPass   = "ReinstallProxy$77"
		routerToken = "tok_reinstall_test"
		localDevice = "192.168.103.66"
	)
	importURI := makeTestCairnTransitURI("198.51.100.66", 443, proxyUser, proxyPass)

	var selfExitPresent atomic.Bool
	selfExitPresent.Store(true)
	var stopNginxCalled atomic.Int32

	sshSrv := startMockSSHServer(t, "root", sshPass, nil, func(cmd string) (string, string, uint32) {
		switch {
		case strings.Contains(cmd, "curl -fsSL"):
			return "", "", 0
		case strings.Contains(cmd, "--check-only"):
			return `JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"CRNV-20261223-443R","public_ip":"198.51.100.66","country":"United States","city":"San Jose","virt":"kvm","os":"Ubuntu 24.04","arch":"x86_64","ram_total_mb":1024,"ram_avail_mb":768,"disk_free_gb":20,"port_443_free":false}` + "\n", "", 0
		case strings.Contains(cmd, "CAIRN_SELF_EXIT=1"):
			if selfExitPresent.Load() {
				return "CAIRN_SELF_EXIT=1\n", "", 0
			}
			return "CAIRN_SELF_EXIT=0\n", "", 0
		case strings.Contains(cmd, "systemctl stop nginx"):
			stopNginxCalled.Add(1)
			return "", "", 0
		case strings.Contains(cmd, "--mode egress"):
			return `JSON_REPORT={"mode":"egress","ok":true,"diag_code":"CRNV-20261223-443R","egress":{"ok":true,"port":443,"cred_file":"/etc/cairn-egress/import-uri.txt"}}` + "\n", "", 0
		case strings.Contains(cmd, "cat '/etc/cairn-egress/import-uri.txt'"):
			return importURI + "\n", "", 0
		default:
			return "", "unexpected cmd: " + cmd, 1
		}
	})

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "active",
				"license":       map[string]any{"activated": true, "license_state": "active"},
			})
		case "/mcp":
			var req struct {
				ID     any `json:"id"`
				Params struct {
					Name string `json:"name"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Params.Name {
			case "import_proxies":
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"structuredContent": map[string]any{"slot_id": "slot_re"}}})
			case "test_proxies":
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"structuredContent": map[string]any{"ok": true}}})
			case "list_devices":
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"structuredContent": map[string]any{"devices": []map[string]any{{"ip": localDevice}}}}})
			case "bind_device":
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"structuredContent": map[string]any{"ok": true}}})
			}
		case "/api/ext/exit-profile":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"schema":            ExitProfileSchemaV1,
				"ready":             true,
				"fixed_residential": true,
				"online":            true,
				"exit_ip":           "198.51.100.66",
				"country_name":      "United States",
				"city":              "San Jose",
				"iana_timezone":     "America/Los_Angeles",
				"slot_id":           "slot_re",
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
				Token:    routerToken,
				RouterIP: "192.168.103.1",
			}, nil
		},
		detectLocalLANIP: func(string) string { return localDevice },
		exitProfileRetry: 0,
	})

	// 1) Without force_reinstall -> returns self_service_443_in_use
	if _, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     sshSrv.host,
		Port:     sshSrv.port,
		Username: "root",
		AuthType: "password",
		Password: sshPass,
		Mode:     "egress",
	}); err != nil {
		t.Fatalf("first Start failed: %v", err)
	}
	st1 := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if st1.State != vpsWizardStateError || st1.ErrorCode != "self_service_443_in_use" {
		t.Fatalf("expected self_service_443_in_use, got %+v", st1)
	}
	if stopNginxCalled.Load() != 0 {
		t.Fatalf("must not stop nginx before user confirms force_reinstall")
	}

	// 2) With force_reinstall=true -> stops old Cairn nginx and completes 1->4
	if _, _, err := eng.Start(OnboardVPSStartRequest{
		Host:           sshSrv.host,
		Port:           sshSrv.port,
		Username:       "root",
		AuthType:       "password",
		Password:       sshPass,
		Mode:           "egress",
		ForceReinstall: true,
	}); err != nil {
		t.Fatalf("force reinstall Start failed: %v", err)
	}
	st2 := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if st2.State != vpsWizardStateDone || st2.ProgressPct != 100 {
		t.Fatalf("expected done 100%% on force_reinstall, got %+v", st2)
	}
	if stopNginxCalled.Load() != 1 {
		t.Fatalf("expected nginx stop to be called once on force_reinstall, got %d", stopNginxCalled.Load())
	}

	// 3) Third-party 443 service (CAIRN_SELF_EXIT=0) must NEVER be stopped even if force_reinstall=true
	selfExitPresent.Store(false)
	if _, _, err := eng.Start(OnboardVPSStartRequest{
		Host:           sshSrv.host,
		Port:           sshSrv.port,
		Username:       "root",
		AuthType:       "password",
		Password:       sshPass,
		Mode:           "egress",
		ForceReinstall: true,
	}); err != nil {
		t.Fatalf("third-party 443 Start failed: %v", err)
	}
	st3 := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if st3.State != vpsWizardStateError || st3.ErrorCode != "port_443_in_use" {
		t.Fatalf("expected port_443_in_use for third-party 443, got %+v", st3)
	}
	if stopNginxCalled.Load() != 1 {
		t.Fatalf("must never stop third-party 443 service, stopNginxCalled=%d", stopNginxCalled.Load())
	}
}

func TestV1110UIUpgradesAndPureWhiteCompliance(t *testing.T) {
	if AppVersion == "" {
		t.Fatalf("expected non-empty AppVersion")
	}
	if !strings.HasPrefix(cairnVersionedIconFileName(AppVersion), "cairn_v") {
		t.Fatalf("unexpected cairn icon name: %s", cairnVersionedIconFileName(AppVersion))
	}
	if !strings.HasPrefix(vaultVersionedIconFileName(AppVersion), "vault_v") {
		t.Fatalf("unexpected vault icon name: %s", vaultVersionedIconFileName(AppVersion))
	}

	// Required v1.11.0 UI elements
	for _, req := range []string{
		`id="overviewOpsToolbox"`,
		`<span>排障工具箱</span>`,
		`id="btnVPSPasteParse"`,
		`整段粘贴识别`,
		`id="btnVPSGoActivateLicense"`,
		`前往路由器激活授权 ↗`,
		`id="btnVPSForceReinstall"`,
		`检测到该服务器已部署过出口服务，覆盖重接`,
		`id="btnCreateAndOpenVaultAfterVPS"`,
		`立即创建并打开 AI 安全舱 →`,
		`for="vpsPortInput">SSH 端口</label>`,
		`placeholder="22"`,
		`for="vpsUserInput">用户名</label>`,
		`v` + AppVersion + ` · CairnOS`,
	} {
		if !strings.Contains(panelBodyHTML, req) {
			t.Errorf("panelBodyHTML missing v1.11.0 element %q", req)
		}
	}

	// Overview toolbox must be collapsed by default (no "open" attribute)
	if strings.Contains(panelBodyHTML, `id="overviewOpsToolbox" open`) {
		t.Errorf("overviewOpsToolbox must be collapsed by default")
	}

	// Required CSS polishes
	for _, cssReq := range []string{
		`grid-template-columns: 112px minmax(0, 1fr);`,
		`align-items: end;`,
		`white-space: nowrap;`,
		`.overview-ops-fold`,
		`.vps-mini-action`,
		`.vps-error-actions`,
		`.vps-success-cta`,
	} {
		if !strings.Contains(panelHeadCSS, cssReq) {
			t.Errorf("panelHeadCSS missing v1.11.0 style %q", cssReq)
		}
	}

	// Required JS upgrades
	for _, jsReq := range []string{
		`function parseVPSCredentialSnippet`,
		`function applyParsedVPSCredentials`,
		`btnVPSGoActivateLicense`,
		`btnVPSForceReinstall`,
		`btnCreateAndOpenVaultAfterVPS`,
		`errBox.scrollIntoView`,
		`force_reinstall`,
	} {
		if !strings.Contains(panelScriptHTML, jsReq) {
			t.Errorf("panelScriptHTML missing v1.11.0 logic %q", jsReq)
		}
	}

	// Pure-white zero sensitive words check
	for _, forbidden := range []string{"海外主机", "美国住宅", "固定住宅出口", "lisahost"} {
		if strings.Contains(panelBodyHTML, forbidden) || strings.Contains(panelScriptHTML, forbidden) {
			t.Errorf("pure-white violation: found forbidden term %q in WebPanel UI", forbidden)
		}
	}
}
