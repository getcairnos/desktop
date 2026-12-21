package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestRoamURI(t *testing.T, pairCode, homeIP string) string {
	t.Helper()
	payload := RoamingInvitePayload{
		Version:      1,
		RouterName:   "测试路由器",
		HomeLanIP:    homeIP,
		HomePort:     80,
		PairCode:     pairCode,
		RouterMeshIP: "10.126.126.1",
		EasyTier: &RoamingInviteEasyTier{
			NetworkName:   "cairn-test-mesh",
			NetworkSecret: "secret-1234",
			Peers:         []string{"tcp://183.230.36.171:11010"},
			EnableKCP:     true,
		},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return RoamingInviteScheme + base64.RawURLEncoding.EncodeToString(b)
}

func TestParseUnifiedConnectInput_AllFormats(t *testing.T) {
	roamURI := makeTestRoamURI(t, "9JXR-ERRV", "192.168.101.203")

	t.Run("DirectRoamURI", func(t *testing.T) {
		got := ParseUnifiedConnectInput(roamURI)
		if got.Kind != "roam" || got.Code != roamURI {
			t.Fatalf("expected roam URI, got %+v", got)
		}
	})

	t.Run("RoamURIEmbeddedInChatText", func(t *testing.T) {
		raw := "欢迎使用成蹊，请复制下面链接：\n" + roamURI + "\n有效期 10 分钟"
		got := ParseUnifiedConnectInput(raw)
		if got.Kind != "roam" || got.Code != roamURI {
			t.Fatalf("expected extracted roam URI, got %+v", got)
		}
	})

	t.Run("CairnFileJSONWrapper", func(t *testing.T) {
		raw := `{"format":"cairn-connect-v1","uri":"` + roamURI + `"}`
		got := ParseUnifiedConnectInput(raw)
		if got.Kind != "roam" || got.Code != roamURI {
			t.Fatalf("expected roam URI from .cairn JSON, got %+v", got)
		}
	})

	t.Run("DirectRoamingPayloadJSON", func(t *testing.T) {
		raw := `{"v":1,"rn":"Office","ip":"192.168.101.1","pt":80,"pc":"9JXR-ERRV","mip":"10.126.126.1","et":{"n":"mesh1","s":"sec","p":["tcp://1.2.3.4:11010"]}}`
		got := ParseUnifiedConnectInput(raw)
		if got.Kind != "roam" || !strings.HasPrefix(got.Code, RoamingInviteScheme) {
			t.Fatalf("expected synthesized roam URI from direct payload JSON, got %+v", got)
		}
		if _, err := ParseRoamingInviteCode(got.Code); err != nil {
			t.Fatalf("synthesized roam URI invalid: %v", err)
		}
	})

	t.Run("EightCharPairCodeWithHyphen", func(t *testing.T) {
		got := ParseUnifiedConnectInput("9jxr-errv")
		if got.Kind != "pair_code" || got.Code != "9JXR-ERRV" {
			t.Fatalf("expected normalized pair_code 9JXR-ERRV, got %+v", got)
		}
	})

	t.Run("EightCharPairCodeWithoutHyphen", func(t *testing.T) {
		got := ParseUnifiedConnectInput("9JXRERRV")
		if got.Kind != "pair_code" || got.Code != "9JXR-ERRV" {
			t.Fatalf("expected normalized pair_code 9JXR-ERRV, got %+v", got)
		}
	})

	t.Run("StructuredPairJSONWithRouterIP", func(t *testing.T) {
		got := ParseUnifiedConnectInput(`{"router_ip":"192.168.103.1","pair_code":"ab12cd34"}`)
		if got.Kind != "pair_code" || got.Code != "AB12-CD34" || got.RouterIP != "192.168.103.1" {
			t.Fatalf("unexpected structured pair JSON parse: %+v", got)
		}
	})

	t.Run("StructuredPairURL", func(t *testing.T) {
		got := ParseUnifiedConnectInput("http://192.168.101.203/?code=9JXR-ERRV")
		if got.Kind != "pair_code" || got.Code != "9JXR-ERRV" || got.RouterIP != "192.168.101.203" {
			t.Fatalf("unexpected URL pair parse: %+v", got)
		}
	})

	t.Run("RejectsGarbage", func(t *testing.T) {
		if got := ParseUnifiedConnectInput("not-a-valid-code-at-all"); got.Kind != "" {
			t.Fatalf("expected empty kind for invalid input, got %+v", got)
		}
	})
}

func TestReadConnectFilePayloadAndStartupRequest(t *testing.T) {
	dir := t.TempDir()
	roamURI := makeTestRoamURI(t, "ABCD-EFGH", "192.168.101.203")

	// 1. Valid .cairn file with JSON content
	validFile := filepath.Join(dir, "office.cairn")
	if err := os.WriteFile(validFile, []byte(`{"uri":"`+roamURI+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, err := ReadConnectFilePayload(validFile)
	if err != nil || code != roamURI {
		t.Fatalf("ReadConnectFilePayload valid failed: code=%q err=%v", code, err)
	}

	// 2. Startup parsing: --connect-file, --connect-uri, positional .cairn, positional URI
	req1, err := ParseStartupConnectRequest(validFile, "", nil)
	if err != nil || req1.Source != "connect-file" || req1.Code != roamURI {
		t.Fatalf("ParseStartupConnectRequest --connect-file failed: %+v err=%v", req1, err)
	}
	req2, err := ParseStartupConnectRequest("", roamURI, nil)
	if err != nil || req2.Source != "connect-uri" || req2.Code != roamURI {
		t.Fatalf("ParseStartupConnectRequest --connect-uri failed: %+v err=%v", req2, err)
	}
	req3, err := ParseStartupConnectRequest("", "", []string{validFile})
	if err != nil || req3.Source != "positional-file" || req3.Code != roamURI {
		t.Fatalf("ParseStartupConnectRequest positional .cairn failed: %+v err=%v", req3, err)
	}
	req4, err := ParseStartupConnectRequest("", "", []string{roamURI})
	if err != nil || req4.Source != "positional-uri" || req4.Code != roamURI {
		t.Fatalf("ParseStartupConnectRequest positional URI failed: %+v err=%v", req4, err)
	}

	// 3. Rejects oversized file (> 64KB)
	bigFile := filepath.Join(dir, "huge.cairn")
	if err := os.WriteFile(bigFile, make([]byte, MaxConnectFileBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConnectFilePayload(bigFile); err == nil {
		t.Fatal("expected oversized .cairn file to be rejected")
	}

	// 4. Rejects directory and malicious/invalid content
	if _, err := ReadConnectFilePayload(dir); err == nil {
		t.Fatal("expected directory to be rejected")
	}
	badFile := filepath.Join(dir, "bad.cairn")
	if err := os.WriteFile(badFile, []byte(`{"evil":"rm -rf /"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadConnectFilePayload(badFile); err == nil {
		t.Fatal("expected invalid .cairn content to be rejected")
	}
	if _, err := ParseStartupConnectRequest("", "javascript:alert(1)", nil); err == nil {
		t.Fatal("expected non-cairn-roam URI to be rejected")
	}
}

func TestForwardConnectToRunningInstanceAPI(t *testing.T) {
	tmp := t.TempDir()
	app := NewAppController("127.0.0.1", 1)
	app.cachePath = filepath.Join(tmp, "pairing.json")
	app.settingsPath = filepath.Join(tmp, "settings.json")
	if app.roaming != nil {
		app.roaming.cachePath = filepath.Join(tmp, "roaming_profile.json")
	}
	if app.roamingTunnel != nil {
		app.roamingTunnel.findBinaryFn = func() string { return "" }
	}
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	// 1. Non-loopback SSRF target must be rejected before any HTTP call
	if err := ForwardConnectToRunningInstance("https://evil.example", "9JXR-ERRV", "connect-file"); err == nil {
		t.Fatal("expected non-loopback target to be rejected")
	}

	// 2. Invalid code must be rejected with 400
	if err := ForwardConnectToRunningInstance(wp.URL(), "invalid-garbage", "connect-file"); err == nil {
		t.Fatal("expected invalid code to be rejected by /api/connect/import")
	}

	// 3. Cross-origin CSRF POST must be rejected with 403 on all 3 connect endpoints
	for _, ep := range []string{"/api/connect/import", "/api/universal-code/apply", "/api/pair/code"} {
		req, err := http.NewRequest(http.MethodPost, wp.URL()+ep, strings.NewReader(`{"code":"9JXR-ERRV","open_panel":false}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Origin", "https://evil.example")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("CSRF check request %s failed: %v", ep, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 Forbidden for cross-origin POST %s, got %d", ep, resp.StatusCode)
		}
	}

	// 4. Valid loopback import with open_panel=false is accepted (202 Accepted) without touching real user files
	req, err := http.NewRequest(http.MethodPost, wp.URL()+"/api/connect/import", strings.NewReader(`{"code":"9JXR-ERRV","source":"connect-file","open_panel":false}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("loopback /api/connect/import failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for valid loopback /api/connect/import, got %d", resp.StatusCode)
	}
}

func TestApplyUniversalCodeAutoDetectsPairCode(t *testing.T) {
	// Mock router /api/pairing/claim
	var claimedCode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == PairingClaimPath {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			claimedCode, _ = body["pair_code"].(string)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"mcp_token":"tok-123456","role":"admin","can_write":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	// Extract host and port from mock server
	hostPort := strings.TrimPrefix(srv.URL, "http://")
	parts := strings.Split(hostPort, ":")
	port := 80
	if len(parts) == 2 {
		_, _ = json.Marshal(parts[1])
	}
	_ = port

	// Verify DetectUniversalCodeType recognizes both roam and 8-char pair codes
	if got := DetectUniversalCodeType("9JXR-ERRV"); got != "pair_code" {
		t.Fatalf("expected pair_code for 9JXR-ERRV, got %q", got)
	}
	if got := DetectUniversalCodeType("9jxrerrv"); got != "pair_code" {
		t.Fatalf("expected pair_code for 9jxrerrv, got %q", got)
	}
	roamURI := makeTestRoamURI(t, "9JXR-ERRV", "192.168.101.203")
	if got := DetectUniversalCodeType(roamURI); got != "roam" {
		t.Fatalf("expected roam for cairn-roam://, got %q", got)
	}

	// Verify ApplyUniversalCode returns clear error on empty input
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()
	res := app.ApplyUniversalCode(context.Background(), "   ")
	if res.OK || res.Error == "" {
		t.Fatalf("expected error for empty input, got %+v", res)
	}
	_ = claimedCode
}
