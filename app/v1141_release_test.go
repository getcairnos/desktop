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

func TestV1142VersionAndZeroActivationBlockerContracts(t *testing.T) {
	if AppVersion != "1.14.8" {
		t.Fatalf("expected AppVersion 1.14.8, got %q", AppVersion)
	}
	// v1.14.2: ZERO activation blockers or red nag boxes in Wizard Step 2, Escort tab, or WorkBuddy text
	for _, forbidden := range []string{
		`WorkBuddy 代操作`,
		`查看云厂商适配 / WorkBuddy`,
		`/api/auth/login`,
		`尚未激活授权`,
		`前往路由器激活授权`,
		`btnWizVpsActivateLicense`,
		`btnVPSGoActivateLicense`,
		`license_unactivated`,
		`license_required`,
		`LICENSE_REQUIRED`,
		`router_unlicensed`,
	} {
		if strings.Contains(panelBodyHTML, forbidden) {
			t.Errorf("panelBodyHTML must not contain %q in v1.14.2", forbidden)
		}
		if strings.Contains(panelScriptHTML, forbidden) {
			t.Errorf("panelScriptHTML must not contain %q in v1.14.2", forbidden)
		}
	}
	for _, want := range []string{
		`还没买服务器？查看主流云厂商选购指引`,
		`id="btnToggleRouterManagePass"`,
		`id="btnRouterManageAuthConfirm"`,
		`id="routerManageCard"`,
		`验证密码`,
		`v1.14.8 · CairnOS`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing v1.14.2 element %q", want)
		}
	}
	for _, want := range []string{
		`/api/router/manage/auth`,
		`submitRouterManageAuthConfirm`,
		`btnToggleRouterManagePass`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing v1.14.2 hook %q", want)
		}
	}
}

func TestV1141RouterManageProxy_BearerFirstZeroPasswordAndRealLoginFallback(t *testing.T) {
	const pairedTok = "tok-mcp-v108-zero-pass"
	const adminPass = "RealAdmin#2026"

	// Part A: CairnOS v1.0.8+ accepts Authorization: Bearer <McpToken> directly -> zero password ever needed!
	var loginHits atomic.Int32
	v108Router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isBearer := r.Header.Get("Authorization") == "Bearer "+pairedTok
		switch r.URL.Path {
		case "/api/login":
			loginHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"version":           "1.0.8",
				"arch":              "linux/arm64",
				"device_model":      "Cudy TR3600 v1",
				"authenticated":     false, // No cookie yet!
				"admin_access_mode": "passcode",
			})
		case "/api/license/status":
			if !isBearer {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":              true,
				"license_state":   "trial",
				"trial_active":    true,
				"trial_days_left": 7,
			})
		case "/api/license/claim":
			if !isBearer {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "7 天体验授权已免密领取"})
		case "/api/system/check-update":
			if !isBearer {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":              true,
				"has_update":      false,
				"current_version": "1.0.8",
				"latest_version":  "1.0.8",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer v108Router.Close()

	wp := &WebPanelServer{
		app: &AppController{
			creds: &PairingCache{
				RouterIP:   "192.168.103.1",
				RouterPort: 80,
				McpToken:   pairedTok,
			},
		},
		routerManageBaseURLOverride: v108Router.URL,
	}

	newReq := func(method, path, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, "http://127.0.0.1:18618"+path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		} else {
			r = httptest.NewRequest(method, "http://127.0.0.1:18618"+path, nil)
		}
		r.RemoteAddr = "127.0.0.1:52001"
		r.Host = "127.0.0.1:18618"
		r.Header.Set("Origin", "http://127.0.0.1:18618")
		return r
	}

	// Status should authenticate via Bearer with zero password!
	recSt := httptest.NewRecorder()
	wp.handleRouterManageStatus(recSt, newReq(http.MethodGet, "/api/router/manage/status", ""))
	if recSt.Code != http.StatusOK {
		t.Fatalf("v1.0.8 status expected 200, got %d: %s", recSt.Code, recSt.Body.String())
	}
	var st RouterManageStatusResponse
	_ = json.Unmarshal(recSt.Body.Bytes(), &st)
	if !st.Authenticated || st.NeedsRouterAuth || !st.TrialActive {
		t.Fatalf("v1.0.8 Bearer auth should set authenticated=true, needs_router_auth=false, got %+v", st)
	}

	// Claim & Check-Update should succeed with empty passcode (Bearer only)
	recClaim := httptest.NewRecorder()
	wp.handleRouterLicenseClaim(recClaim, newReq(http.MethodPost, "/api/router/license/claim", `{}`))
	if recClaim.Code != http.StatusOK {
		t.Fatalf("v1.0.8 zero-password claim expected 200, got %d: %s", recClaim.Code, recClaim.Body.String())
	}
	recUpd := httptest.NewRecorder()
	wp.handleRouterUpdateCheck(recUpd, newReq(http.MethodPost, "/api/router/update/check", `{}`))
	if recUpd.Code != http.StatusOK {
		t.Fatalf("v1.0.8 zero-password check-update expected 200, got %d: %s", recUpd.Code, recUpd.Body.String())
	}
	if loginHits.Load() != 0 {
		t.Fatalf("v1.0.8 Bearer-first path must never call /api/login, got %d hits", loginHits.Load())
	}

	// Part B: Older v1.0.6/v1.0.7 router rejects Bearer with 401 -> fallback uses REAL /api/login (NOT /api/auth/login!)
	var realLoginHits atomic.Int32
	v107Router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hasCookie := false
		if c, err := r.Cookie("cairn_sess"); err == nil && c.Value == "sess-v107" {
			hasCookie = true
		}
		switch r.URL.Path {
		case "/api/auth/login":
			t.Errorf("BUG REGRESSION: must NEVER call non-existent /api/auth/login!")
			w.WriteHeader(http.StatusNotFound)
		case "/api/login":
			realLoginHits.Add(1)
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["passcode"] != adminPass {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "密码错误"})
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "cairn_sess", Value: "sess-v107", Path: "/"})
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "authenticated": true})
		case "/api/session":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"version":           "1.0.7",
				"device_model":      "Cudy TR3600 v1",
				"authenticated":     hasCookie,
				"admin_access_mode": "passcode",
			})
		case "/api/license/status":
			// Simulate older router: reject Authorization: Bearer even if cookie is present unless cookie-only, or require cookie
			if !hasCookie || r.Header.Get("Authorization") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "unlicensed",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer v107Router.Close()

	wpLegacy := &WebPanelServer{
		app: &AppController{
			creds: &PairingCache{
				RouterIP:   "192.168.103.1",
				RouterPort: 80,
				McpToken:   pairedTok,
			},
		},
		routerManageBaseURLOverride: v107Router.URL,
	}

	// Explicit inline confirm endpoint POST /api/router/manage/auth uses /api/login
	recAuth := httptest.NewRecorder()
	wpLegacy.handleRouterManageAuth(recAuth, newReq(http.MethodPost, "/api/router/manage/auth", `{"passcode":"`+adminPass+`"}`))
	if recAuth.Code != http.StatusOK {
		t.Fatalf("legacy /api/router/manage/auth expected 200, got %d: %s", recAuth.Code, recAuth.Body.String())
	}
	if realLoginHits.Load() != 1 {
		t.Fatalf("expected exactly 1 hit to /api/login, got %d", realLoginHits.Load())
	}
	var authResp struct {
		OK     bool                       `json:"ok"`
		Status RouterManageStatusResponse `json:"status"`
	}
	_ = json.Unmarshal(recAuth.Body.Bytes(), &authResp)
	if !authResp.OK || !authResp.Status.Authenticated || authResp.Status.NeedsRouterAuth {
		t.Fatalf("expected authenticated status after manage/auth, got %+v", authResp)
	}
}

func TestV1141SilentAutoClaimBeforeVPSDeploy_Guards(t *testing.T) {
	// Case 1: Unclaimed (not expired) -> silently calls POST /api/license/claim ONCE and proceeds to SSH!
	var claimHits1 atomic.Int32
	var sshReached1 atomic.Int32
	srvUnclaimed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "unlicensed",
				"trial_active":  false,
				"trial_expired": false,
			})
		case "/api/license/claim":
			claimHits1.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok_auto_claim" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "7天体验已自动激活"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvUnclaimed.Close()

	eng1 := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  srvUnclaimed.URL,
				McpURL:   srvUnclaimed.URL + "/mcp",
				Token:    "tok_auto_claim",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshReached1.Add(1)
			return nil, fmt.Errorf("sentinel_ssh_reached")
		},
	})
	if _, _, err := eng1.Start(OnboardVPSStartRequest{
		Host: "198.51.100.20", Port: 22, Username: "root", AuthType: "password", Password: "TestPassword#123",
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	final1 := waitForVPSState(t, eng1, vpsWizardStateError, vpsWizardStateDone)
	if claimHits1.Load() != 1 {
		t.Fatalf("expected exactly 1 silent auto-claim hit, got %d", claimHits1.Load())
	}
	if sshReached1.Load() != 1 || final1.ErrorCode == "router_unlicensed" {
		t.Fatalf("expected silent auto-claim to unblock VPS deploy and reach SSH, got ssh=%d state=%+v", sshReached1.Load(), final1)
	}

	// Case 2: Unclaimed AND silent claim returns 401 (as on v1.0.6) -> STILL proceeds to SSH without blocking!
	var claimHits2 atomic.Int32
	var sshReached2 atomic.Int32
	srvClaim401 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "unlicensed",
				"trial_active":  false,
				"trial_expired": false,
			})
		case "/api/license/claim":
			claimHits2.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvClaim401.Close()

	eng2 := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  srvClaim401.URL,
				McpURL:   srvClaim401.URL + "/mcp",
				Token:    "tok_v106_401",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshReached2.Add(1)
			return nil, fmt.Errorf("sentinel_ssh_reached")
		},
	})
	if _, _, err := eng2.Start(OnboardVPSStartRequest{
		Host: "198.51.100.21", Port: 22, Username: "root", AuthType: "password", Password: "TestPassword#123",
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	final2 := waitForVPSState(t, eng2, vpsWizardStateError, vpsWizardStateDone)
	if claimHits2.Load() != 1 {
		t.Fatalf("expected at most 1 silent best-effort claim attempt, got %d hits", claimHits2.Load())
	}
	if sshReached2.Load() != 1 || final2.ErrorCode == "router_unlicensed" {
		t.Fatalf("v1.14.2: preflight MUST proceed to SSH even when claim returns 401, got ssh=%d final=%+v", sshReached2.Load(), final2)
	}

	// Case 3: Expired or revoked license -> MUST NOT loop /api/license/claim AND still proceeds to SSH without blocking!
	var claimHits3 atomic.Int32
	var sshReached3 atomic.Int32
	srvExpired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/license/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":            true,
				"license_state": "expired",
				"trial_active":  false,
				"trial_expired": true,
			})
		case "/api/license/claim":
			claimHits3.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srvExpired.Close()

	eng3 := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  srvExpired.URL,
				McpURL:   srvExpired.URL + "/mcp",
				Token:    "tok_expired",
				RouterIP: "192.168.103.1",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			sshReached3.Add(1)
			return nil, fmt.Errorf("sentinel_ssh_reached")
		},
	})
	if _, _, err := eng3.Start(OnboardVPSStartRequest{
		Host: "198.51.100.22", Port: 22, Username: "root", AuthType: "password", Password: "TestPassword#123",
	}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	final3 := waitForVPSState(t, eng3, vpsWizardStateError, vpsWizardStateDone)
	if claimHits3.Load() != 0 {
		t.Fatalf("expired trial must not call /api/license/claim, got %d hits", claimHits3.Load())
	}
	if sshReached3.Load() != 1 || final3.ErrorCode == "router_unlicensed" {
		t.Fatalf("v1.14.2: preflight must proceed to SSH without blocking even when expired, got ssh=%d final=%+v", sshReached3.Load(), final3)
	}
}
