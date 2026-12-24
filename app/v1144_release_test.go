package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestV1144VersionAndUXAssets(t *testing.T) {
	if AppVersion != "1.14.8" {
		t.Fatalf("expected AppVersion 1.14.8, got %q", AppVersion)
	}

	for _, want := range []string{
		`v1.14.8 · CairnOS`,
		`id="btnToggleVpsPassword"`,
		`id="btnToggleWizVpsPassword"`,
		`id="bwStep1PassPairBox"`,
		`id="bwStep1RouterPassInput"`,
		`id="btnToggleBwStep1RouterPass"`,
		`id="btnWizStep1PassPair"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing v1.14.4 element %q", want)
		}
	}

	for _, want := range []string{
		`.pw-input-wrap`,
		`.pw-eye-btn`,
		`.bw-pass-pair-box`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing v1.14.4 style %q", want)
		}
	}

	for _, want := range []string{
		`bindPasswordEyeToggle('btnToggleVpsPassword', 'vpsPasswordInput')`,
		`bindPasswordEyeToggle('btnToggleWizVpsPassword', 'wizVpsPasswordInput')`,
		`bindPasswordEyeToggle('btnToggleBwStep1RouterPass', 'bwStep1RouterPassInput')`,
		`/api/pair/password`,
		`setBwStep1PassPairVisible`,
		`submitBwStep1PassPair`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing v1.14.4 hook %q", want)
		}
	}
}

func TestV1144PanelScriptNoDanglingVarsAndValidSyntax(t *testing.T) {
	// Guard against dangling references to deleted license blocker variables/elements.
	forbidden := []string{
		"licBtn",
		"btnLic",
		"vpsLicenseBtn",
		"btnVPSGoActivateLicense",
		"btnWizVpsActivateLicense",
		"isUnlicensed",
		"isUnlic",
	}
	for _, sym := range forbidden {
		if strings.Contains(panelScriptHTML, sym) {
			t.Errorf("panelScriptHTML still contains deleted/dangling symbol %q", sym)
		}
	}

	// Extract JS inside <script>...</script> and syntax-check with node --check if available.
	start := strings.Index(panelScriptHTML, "<script>")
	end := strings.LastIndex(panelScriptHTML, "</script>")
	if start < 0 || end <= start {
		t.Fatalf("failed to locate <script>...</script> block in panelScriptHTML")
	}
	jsCode := panelScriptHTML[start+len("<script>") : end]
	if strings.TrimSpace(jsCode) == "" {
		t.Fatalf("extracted JS from panelScriptHTML is empty")
	}

	if nodePath, err := exec.LookPath("node"); err == nil && nodePath != "" {
		tmpJS := filepath.Join(t.TempDir(), "webpanel_core.js")
		if err := os.WriteFile(tmpJS, []byte(jsCode), 0o600); err != nil {
			t.Fatalf("write temp js: %v", err)
		}
		cmd := exec.Command(nodePath, "--check", tmpJS)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("node --check failed on panelScriptHTML: %v\n%s", err, string(out))
		}
	}
}

func TestV1144PairWithRouterPasswordEndToEnd(t *testing.T) {
	const (
		validPass   = "AdminPass#2026!"
		wrongPass   = "WrongPass#0000"
		issuedToken = "cairn_mcp_tok_v1144_pass_pair_ok"
	)

	var (
		mu       sync.Mutex
		approved = map[string]bool{}
		reqSeq   int
		approveSawBearer bool
	)

	mockRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/login":
			var body struct {
				Passcode string `json:"passcode"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Passcode != validPass {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "管理密码错误"})
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "cairn_sid", Value: "admin_sess_1144", Path: "/"})
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})

		case PairingRequestPath:
			mu.Lock()
			reqSeq++
			id := "req-1144-" + string(rune('0'+reqSeq))
			approved[id] = false
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":         true,
				"request_id": id,
				"status":     "pending",
			})

		case PairingApprovePath:
			if strings.TrimSpace(r.Header.Get("Authorization")) != "" || strings.TrimSpace(r.Header.Get("X-Host-Token")) != "" {
				mu.Lock()
				approveSawBearer = true
				mu.Unlock()
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "禁止终端令牌调用"})
				return
			}
			ck, err := r.Cookie("cairn_sid")
			if err != nil || ck.Value != "admin_sess_1144" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "未登录"})
				return
			}
			var body struct {
				RequestID string `json:"request_id"`
				Approve   bool   `json:"approve"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			_, exists := approved[body.RequestID]
			if exists && body.Approve {
				approved[body.RequestID] = true
			}
			mu.Unlock()
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "request not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "approved"})

		case PairingStatusPath:
			reqID := r.URL.Query().Get("request_id")
			mu.Lock()
			isOK := approved[reqID]
			mu.Unlock()
			if isOK {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"ok":          true,
					"status":      "approved",
					"mcp_token":   issuedToken,
					"router_name": "CairnOS-Test",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "status": "pending"})

		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockRouter.Close()

	tmp := t.TempDir()
	cachePath := filepath.Join(tmp, "pairing.json")
	app := NewAppController("192.168.123.1", 80)
	app.cachePath = cachePath
	app.settingsPath = filepath.Join(tmp, "settings.json")
	rc := NewRouterClient("192.168.123.1", 80)
	rc.BaseURL = mockRouter.URL
	rc.HTTP = mockRouter.Client()
	app.pairClientOvr = rc
	wp := &WebPanelServer{app: app, port: 18999}

	// 1. Cross-site Origin must be rejected with 403.
	reqCSRF := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18999/api/pair/password", bytes.NewReader([]byte(`{"router_ip":"192.168.123.1","passcode":"`+validPass+`"}`)))
	reqCSRF.RemoteAddr = "127.0.0.1:54321"
	reqCSRF.Host = "127.0.0.1:18999"
	reqCSRF.Header.Set("Content-Type", "application/json")
	reqCSRF.Header.Set("Origin", "https://evil.example")
	recCSRF := httptest.NewRecorder()
	wp.handlePairWithPassword(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site origin, got %d: %s", recCSRF.Code, recCSRF.Body.String())
	}

	// 2. Wrong password must fail cleanly and never echo the password.
	reqBad := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18999/api/pair/password", bytes.NewReader([]byte(`{"router_ip":"192.168.123.1","passcode":"`+wrongPass+`"}`)))
	reqBad.RemoteAddr = "127.0.0.1:54321"
	reqBad.Host = "127.0.0.1:18999"
	reqBad.Header.Set("Content-Type", "application/json")
	reqBad.Header.Set("Origin", "http://127.0.0.1:18999")
	recBad := httptest.NewRecorder()
	wp.handlePairWithPassword(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong passcode, got %d: %s", recBad.Code, recBad.Body.String())
	}
	if strings.Contains(recBad.Body.String(), wrongPass) {
		t.Fatalf("response must never echo wrong password")
	}

	// 3. Valid password must pair in < 1s without Bearer on /api/pairing/approve, and never persist password.
	reqOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18999/api/pair/password", bytes.NewReader([]byte(`{"router_ip":"192.168.123.1","passcode":"`+validPass+`"}`)))
	reqOK.RemoteAddr = "127.0.0.1:54321"
	reqOK.Host = "127.0.0.1:18999"
	reqOK.Header.Set("Content-Type", "application/json")
	reqOK.Header.Set("Origin", "http://127.0.0.1:18999")
	recOK := httptest.NewRecorder()
	wp.handlePairWithPassword(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid passcode pair, got %d: %s", recOK.Code, recOK.Body.String())
	}
	if approveSawBearer {
		t.Fatalf("/api/pairing/approve must NOT carry Bearer or X-Host-Token header")
	}
	if strings.Contains(recOK.Body.String(), validPass) {
		t.Fatalf("response must never echo valid password")
	}
	if app.creds == nil || app.creds.McpToken != issuedToken {
		t.Fatalf("expected paired creds with token %q, got %+v", issuedToken, app.creds)
	}
	if rawCache, err := os.ReadFile(cachePath); err == nil && strings.Contains(string(rawCache), validPass) {
		t.Fatalf("pairing cache on disk must never contain router admin password")
	}
}
