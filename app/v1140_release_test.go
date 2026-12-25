package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestV1140VersionAndCleanUIContracts(t *testing.T) {
	if AppVersion != "1.14.9" {
		t.Fatalf("expected AppVersion 1.14.9, got %q", AppVersion)
	}
	// 1. WorkBuddy UI clutter & raw JSON preview wall must be absent
	for _, forbidden := range []string{
		`id="onboardWorkBuddyDetails"`,
		`使用 WorkBuddy AI 对话装机`,
		`id="btnOnboardBootstrapWB"`,
		`id="btnVPSWorkBuddyHandoff"`,
		`不懂云控制台？交给 WorkBuddy 代操作`,
		`id="blackboxPreviewBox"`,
		`id="blackboxPreviewPre"`,
	} {
		if strings.Contains(panelBodyHTML, forbidden) {
			t.Errorf("panelBodyHTML must not contain %q in v1.14.0", forbidden)
		}
	}
	// 2. Step 6 inline password setup + resume button + Router Manage card + clean Telemetry card
	for _, want := range []string{
		`id="wizardInlineSetupForm"`,
		`id="wizardRouterPwInput"`,
		`id="wizardRouterPwConfirmInput"`,
		`id="chkWizardRouterEula"`,
		`id="btnWizardSetupRouterPw"`,
		`设置密码并完成配对`,
		`id="btnWizardOpenRouterSetup"`,
		`id="btnWizardResumeRouterSetup"`,
		`我已设密，继续配对`,
		`id="routerManageCard"`,
		`路由器授权与系统更新`,
		`id="btnRouterClaimTrial"`,
		`免费领取 7 天体验`,
		`id="btnRouterActivateLicense"`,
		`id="btnRouterCheckUpdate"`,
		`检查路由器更新`,
		`id="btnRouterApplyUpdate"`,
		`id="btnBlackboxDirectSubmit"`,
		`匿名参与全网避坑共建`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing v1.14.0 element %q", want)
		}
	}
	for _, want := range []string{
		"/api/onboard/wizard/setup-router",
		"/api/router/manage/status",
		"/api/router/license/claim",
		"/api/router/license/activate",
		"/api/router/update/check",
		"/api/router/update/apply",
		"submitWizardRouterSetup",
		"refreshRouterManageStatus",
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing v1.14.0 hook %q", want)
		}
	}
}

func TestV1140Step6SetupRouterAndPair_ValidationAndGuards(t *testing.T) {
	tmpEnv := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmpEnv)
	t.Setenv("XDG_CONFIG_HOME", tmpEnv)
	t.Setenv("HOME", tmpEnv)

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		setupRouterPassword: func(_ context.Context, _ string, _ int, _ string) ([]*http.Cookie, error) {
			t.Fatalf("setupRouterPassword must not be called on invalid input")
			return nil, nil
		},
	})

	// 1. EULA unchecked
	_, code, err := eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.123.1",
		Password:         "StrongPass123!",
		ConfirmPassword:  "StrongPass123!",
		AcceptCompliance: false,
	})
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected 400 when EULA unchecked, got code=%d err=%v", code, err)
	}

	// 2. Password too short
	_, code, err = eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.123.1",
		Password:         "short7!",
		ConfirmPassword:  "short7!",
		AcceptCompliance: true,
	})
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected 400 for short password, got code=%d err=%v", code, err)
	}

	// 3. Password with space
	_, code, err = eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.123.1",
		Password:         "Bad Pass123",
		ConfirmPassword:  "Bad Pass123",
		AcceptCompliance: true,
	})
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected 400 for password with space, got code=%d err=%v", code, err)
	}

	// 4. Password mismatch
	_, code, err = eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.123.1",
		Password:         "StrongPass123!",
		ConfirmPassword:  "OtherPass456!",
		AcceptCompliance: true,
	})
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected 400 for password mismatch, got code=%d err=%v", code, err)
	}

	// 5. Public IP rejected (RFC1918 guard)
	_, code, err = eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "8.8.8.8",
		Password:         "StrongPass123!",
		ConfirmPassword:  "StrongPass123!",
		AcceptCompliance: true,
	})
	if err == nil || code != http.StatusBadRequest {
		t.Fatalf("expected 400 for public IP, got code=%d err=%v", code, err)
	}

	// 6. PROD-101 guard (192.168.101.1 must be strictly rejected)
	_, code, err = eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.101.1",
		Password:         "StrongPass123!",
		ConfirmPassword:  "StrongPass123!",
		AcceptCompliance: true,
	})
	if err == nil || code != http.StatusForbidden {
		t.Fatalf("expected 403 for protected PROD gateway 192.168.101.1, got code=%d err=%v", code, err)
	}
}

func TestV1140Step6SetupRouterAndPair_HappyPathAndZeroSecretLeak(t *testing.T) {
	tmpEnv := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmpEnv)
	t.Setenv("XDG_CONFIG_HOME", tmpEnv)
	t.Setenv("HOME", tmpEnv)

	const secretPw = "SuperSecretCairn#2026"
	var sawGateway string
	var sawCookies int
	var pairedCreds PairingCache

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		setupRouterPassword: func(_ context.Context, gw string, _ int, pw string) ([]*http.Cookie, error) {
			sawGateway = gw
			if pw != secretPw {
				t.Fatalf("unexpected password forwarded")
			}
			return []*http.Cookie{{Name: "cairn_session", Value: "sess-xyz"}}, nil
		},
		onRouterCookies: func(_ string, cookies []*http.Cookie) {
			sawCookies = len(cookies)
		},
		tryAutoPair: func(_ context.Context, gw string, _ int, _ string) (PairingCache, bool, error) {
			return PairingCache{
				RouterIP:   gw,
				RouterPort: 80,
				McpToken:   "mcp-auto-paired-token",
			}, false, nil
		},
		onPaired: func(creds PairingCache) {
			pairedCreds = creds
		},
	})

	st, code, err := eng.SetupRouterAndPair(context.Background(), OnboardWizardSetupRouterRequest{
		GatewayIP:        "192.168.123.1",
		Password:         secretPw,
		ConfirmPassword:  secretPw,
		AcceptCompliance: true,
	})
	if err != nil || code != http.StatusOK {
		t.Fatalf("expected 200 OK, got code=%d err=%v", code, err)
	}
	if sawGateway != "192.168.123.1" {
		t.Fatalf("expected gateway 192.168.123.1, got %q", sawGateway)
	}
	if sawCookies != 1 {
		t.Fatalf("expected 1 session cookie captured in memory, got %d", sawCookies)
	}
	if st.State != wizardStateDone || st.ProgressPct != 100 {
		t.Fatalf("expected state=done progress=100, got state=%q progress=%d", st.State, st.ProgressPct)
	}
	if pairedCreds.McpToken != "mcp-auto-paired-token" {
		t.Fatalf("expected onPaired called with token, got %+v", pairedCreds)
	}
	// Verify password NEVER leaked into status JSON or logs
	rawStatus, _ := json.Marshal(st)
	if strings.Contains(string(rawStatus), secretPw) {
		t.Fatalf("password leaked into wizard status JSON!")
	}
}

func TestV1140RouterManageProxy_SingleSourceOfTruth(t *testing.T) {
	authed := false
	trialActive := false
	activated := false
	const adminPass = "RouterAdmin#2026"

	mockRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hasCookie := false
		if c, err := r.Cookie("cairn_sess"); err == nil && c.Value == "valid-sess" {
			hasCookie = true
		}
		switch r.URL.Path {
		case "/api/login":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["passcode"] != adminPass {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "密码错误"})
				return
			}
			authed = true
			http.SetCookie(w, &http.Cookie{Name: "cairn_sess", Value: "valid-sess", Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/session":
			resp := map[string]any{
				"ok":                true,
				"version":           "1.0.5",
				"arch":              "linux/arm64",
				"device_model":      "Cudy TR3600 v1",
				"authenticated":     hasCookie || authed,
				"admin_access_mode": "passcode",
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/api/license/status":
			if !hasCookie {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			state := "unlicensed"
			if activated {
				state = "active"
			} else if trialActive {
				state = "trial"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"license_state":   state,
				"trial_active":    trialActive,
				"trial_days_left": 7,
				"license": map[string]any{
					"activated":  activated,
					"license_id": "LIC-TR3600-001",
				},
			})
		case "/api/license/claim":
			if !hasCookie {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			trialActive = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"message": "7 天体验授权已自动认领激活！",
			})
		case "/api/license/activate":
			if !hasCookie {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["code"] != "CRNL-VALID-KEY" {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "授权码无效"})
				return
			}
			activated = true
			trialActive = false
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"message": "永久授权激活成功！",
			})
		case "/api/system/check-update":
			if !hasCookie {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":              true,
				"has_update":      true,
				"min_from_ok":     true,
				"current_version": "1.0.5",
				"latest_version":  "1.0.6",
				"notes":           "性能优化与安全加固",
			})
		case "/api/system/ota-upgrade":
			if !hasCookie {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"message": "路由器已开始在线升级并重启",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockRouter.Close()

	app := &AppController{
		creds: &PairingCache{
			RouterIP:   "192.168.103.1",
			RouterPort: 80,
			McpToken:   "tok-paired-123",
		},
	}
	wp := &WebPanelServer{
		app:                         app,
		routerManageBaseURLOverride: mockRouter.URL,
	}

	newLocalReq := func(method, path, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, "http://127.0.0.1:18618"+path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, "http://127.0.0.1:18618"+path, nil)
		}
		r.RemoteAddr = "127.0.0.1:51234"
		r.Host = "127.0.0.1:18618"
		r.Header.Set("Origin", "http://127.0.0.1:18618")
		return r
	}

	// 0. Cross-origin / DNS-rebinding requests must be strictly rejected with 403
	badReq := httptest.NewRequest(http.MethodGet, "http://evil.example/api/router/manage/status", nil)
	badReq.RemoteAddr = "127.0.0.1:51234"
	badReq.Host = "evil.example"
	badRec := httptest.NewRecorder()
	wp.handleRouterManageStatus(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for DNS-rebinding Host, got %d", badRec.Code)
	}

	// 1. Initial GET /api/router/manage/status -> returns version + needs_router_auth=true
	rec := httptest.NewRecorder()
	wp.handleRouterManageStatus(rec, newLocalReq(http.MethodGet, "/api/router/manage/status", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("manage/status expected 200, got %d", rec.Code)
	}
	var st RouterManageStatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &st)
	if !st.Paired || st.RouterVersion != "1.0.5" || !st.NeedsRouterAuth {
		t.Fatalf("unexpected initial manage status: %+v", st)
	}

	// 2. Claim 7-day trial with passcode -> logs in & stores volatile cookie, succeeds!
	recClaim := httptest.NewRecorder()
	wp.handleRouterLicenseClaim(recClaim, newLocalReq(http.MethodPost, "/api/router/license/claim", `{"passcode":"`+adminPass+`"}`))
	if recClaim.Code != http.StatusOK {
		t.Fatalf("license/claim expected 200, got %d: %s", recClaim.Code, recClaim.Body.String())
	}

	// 3. Subsequent GET /api/router/manage/status reuses volatile cookie -> trial_active=true!
	rec2 := httptest.NewRecorder()
	wp.handleRouterManageStatus(rec2, newLocalReq(http.MethodGet, "/api/router/manage/status", ""))
	var st2 RouterManageStatusResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &st2)
	if !st2.Authenticated || !st2.TrialActive || st2.TrialDaysLeft != 7 {
		t.Fatalf("expected authenticated trial_active=true, got %+v", st2)
	}

	// 4. Activate license key
	recAct := httptest.NewRecorder()
	wp.handleRouterLicenseActivate(recAct, newLocalReq(http.MethodPost, "/api/router/license/activate", `{"code":"CRNL-VALID-KEY","passcode":"`+adminPass+`"}`))
	if recAct.Code != http.StatusOK {
		t.Fatalf("license/activate expected 200, got %d: %s", recAct.Code, recAct.Body.String())
	}

	// 5. Check router firmware update
	recChk := httptest.NewRecorder()
	wp.handleRouterUpdateCheck(recChk, newLocalReq(http.MethodPost, "/api/router/update/check", `{}`))
	if recChk.Code != http.StatusOK || !strings.Contains(recChk.Body.String(), `"latest_version":"1.0.6"`) {
		t.Fatalf("update/check unexpected response: code=%d body=%s", recChk.Code, recChk.Body.String())
	}

	// 6. Apply router firmware update
	recApp := httptest.NewRecorder()
	wp.handleRouterUpdateApply(recApp, newLocalReq(http.MethodPost, "/api/router/update/apply", `{"passcode":"`+adminPass+`"}`))
	if recApp.Code != http.StatusOK {
		t.Fatalf("update/apply expected 200, got %d: %s", recApp.Code, recApp.Body.String())
	}
}
