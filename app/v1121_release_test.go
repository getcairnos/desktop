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

func TestV1121_FetchBestUpdateMetaSurfacesOfficialErrorWhenRouterUnavailable(t *testing.T) {
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/client-downloads/helper-meta" {
			writeJSON(w, http.StatusOK, RouterHelperMeta{
				OK:        true,
				Available: false,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream gateway timeout", http.StatusGatewayTimeout)
	}))
	defer ghSrv.Close()

	mgr := NewSelfUpdateManager(nil, nil, nil)
	mgr.baseURLOvr = routerSrv.URL
	mgr.githubMetaURLOvr = ghSrv.URL + "/latest.json"

	_, _, err := mgr.fetchBestUpdateMeta(context.Background())
	if err == nil {
		t.Fatalf("expected real official-source error when router Available=false and official source fails, got nil")
	}
	if !strings.Contains(err.Error(), "504") {
		t.Fatalf("expected error to surface HTTP 504 from official source, got: %v", err)
	}
}

func TestV1121_LocalPairingInheritSecurityAndFlow(t *testing.T) {
	// Mock router /api/pairing/inherit-ext
	var routerGotAuth string
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/pairing/inherit-ext" {
			routerGotAuth = r.Header.Get("Authorization")
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"ext_token":  "ext-scoped-token-v452",
				"pairing_id": "pair-browser-1",
				"role":       "admin",
				"label":      "Chrome · AUTO",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	app := NewAppController("192.168.123.1", 80)
	wp := &WebPanelServer{app: app}

	// Bind mock router credentials
	SetExtTrustBridge(app, NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		rc := &RouterClient{
			BaseURL: routerSrv.URL,
			HTTP:    routerSrv.Client(),
		}
		return rc, "desktop-secret-mcp-token", "192.168.123.1", 80, nil
	}))
	defer SetExtTrustBridge(app, nil)

	app.mu.Lock()
	app.routerIP = "192.168.123.1"
	app.routerPort = 80
	app.creds = &PairingCache{
		RouterIP:   "192.168.123.1",
		RouterPort: 80,
		McpToken:   "desktop-secret-mcp-token",
	}
	app.mu.Unlock()

	// 1. Reject regular web page Origins, non-loopback RemoteAddr, DNS rebinding Host, and cross-site empty Origin
	badCases := []struct {
		name       string
		remoteAddr string
		host       string
		origin     string
		secFetch   string
		clientHdr  string
	}{
		{"evil_https_origin", "127.0.0.1:54321", "127.0.0.1:18618", "https://evil.example", "", "browser"},
		{"evil_http_local_origin", "127.0.0.1:54321", "127.0.0.1:18618", "http://127.0.0.1:8080", "", "browser"},
		{"null_origin", "127.0.0.1:54321", "127.0.0.1:18618", "null", "", "browser"},
		{"malformed_ext_origin", "127.0.0.1:54321", "127.0.0.1:18618", "chrome-extension://short/path", "", "browser"},
		{"non_loopback_remote", "192.168.101.55:54321", "127.0.0.1:18618", OfficialBrowserExtensionOrigin, "", "browser"},
		{"dns_rebinding_host", "127.0.0.1:54321", "rebind.evil.com:18618", OfficialBrowserExtensionOrigin, "", "browser"},
		{"empty_origin_cross_site", "127.0.0.1:54321", "127.0.0.1:18618", "", "cross-site", "browser"},
		{"empty_origin_no_client_hdr", "127.0.0.1:54321", "127.0.0.1:18618", "", "", ""},
	}
	for _, tc := range badCases {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/local/pairing/inherit-ext", bytes.NewBufferString(`{}`))
		req.RemoteAddr = tc.remoteAddr
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.secFetch != "" {
			req.Header.Set("Sec-Fetch-Site", tc.secFetch)
		}
		if tc.clientHdr != "" {
			req.Header.Set("X-Cairn-Client", tc.clientHdr)
		}
		rec := httptest.NewRecorder()
		wp.handleLocalPairingInheritExt(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("case %s: expected 403, got %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "desktop-secret-mcp-token") || strings.Contains(rec.Body.String(), "ext-scoped-token") {
			t.Fatalf("case %s: leaked token in forbidden response", tc.name)
		}
	}

	// 2. Valid chrome-extension:// Origin -> GET /api/local/status returns router_origin without any token
	reqStatus := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/local/status", nil)
	reqStatus.RemoteAddr = "127.0.0.1:54322"
	reqStatus.Host = "127.0.0.1:18618"
	reqStatus.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	reqStatus.Header.Set("X-Cairn-Client", "browser")
	recStatus := httptest.NewRecorder()
	wp.handleLocalStatus(recStatus, reqStatus)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("handleLocalStatus expected 200, got %d %s", recStatus.Code, recStatus.Body.String())
	}
	if recStatus.Header().Get("Access-Control-Allow-Origin") != OfficialBrowserExtensionOrigin {
		t.Fatalf("expected exact extension CORS header, got %q", recStatus.Header().Get("Access-Control-Allow-Origin"))
	}
	if strings.Contains(recStatus.Body.String(), "desktop-secret-mcp-token") {
		t.Fatalf("handleLocalStatus must never expose McpToken")
	}
	var stBody map[string]any
	if err := json.Unmarshal(recStatus.Body.Bytes(), &stBody); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if stBody["paired"] != true || stBody["router_origin"] != "http://192.168.123.1" {
		t.Fatalf("unexpected status body: %+v", stBody)
	}

	// 3. Valid chrome-extension:// Origin -> POST /api/local/pairing/inherit-ext mints scoped ext_token
	reqInherit := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/local/pairing/inherit-ext",
		bytes.NewBufferString(`{"client_name":"Chrome · AUTO","instance_id":"inst-123","extension_version":"4.5.2"}`))
	reqInherit.RemoteAddr = "127.0.0.1:54323"
	reqInherit.Host = "127.0.0.1:18618"
	reqInherit.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	reqInherit.Header.Set("X-Cairn-Client", "browser")
	recInherit := httptest.NewRecorder()
	wp.handleLocalPairingInheritExt(recInherit, reqInherit)
	if recInherit.Code != http.StatusOK {
		t.Fatalf("handleLocalPairingInheritExt expected 200, got %d %s", recInherit.Code, recInherit.Body.String())
	}
	if routerGotAuth != "Bearer desktop-secret-mcp-token" {
		t.Fatalf("expected helper to authenticate to router with Bearer token, got %q", routerGotAuth)
	}
	if strings.Contains(recInherit.Body.String(), "desktop-secret-mcp-token") {
		t.Fatalf("handleLocalPairingInheritExt must never expose desktop helper's McpToken")
	}
	var inhBody map[string]any
	if err := json.Unmarshal(recInherit.Body.Bytes(), &inhBody); err != nil {
		t.Fatalf("unmarshal inherit: %v", err)
	}
	if inhBody["token"] != "ext-scoped-token-v452" || inhBody["router_origin"] != "http://192.168.123.1" {
		t.Fatalf("unexpected inherit body: %+v", inhBody)
	}
}
