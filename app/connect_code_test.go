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

func TestParseUnifiedConnectInput_ClipboardSanitizationAndTruncationDiagnosis(t *testing.T) {
	roamURI := makeTestRoamURI(t, "9JXR-ERRV", "192.168.101.203")

	t.Run("ZeroWidthAndFullWidthSpacesAndSoftWraps", func(t *testing.T) {
		mid := len(roamURI) / 2
		messy := "\ufeff\u200b" + roamURI[:mid] + "\u200c\n\u3000\u2060" + roamURI[mid:] + "\u200d\u00ad"
		got := ParseUnifiedConnectInput(messy)
		if got.Kind != "roam" || got.Code != roamURI {
			t.Fatalf("expected cleaned roam URI, got %+v", got)
		}
	})

	t.Run("MarkdownCodeFencesAndQuotesAndBrackets", func(t *testing.T) {
		cases := []string{
			"`" + roamURI + "`",
			"```text\n" + roamURI + "\n```",
			"“" + roamURI + "”",
			"「" + roamURI + "」",
			"《" + roamURI + "》",
			"【" + roamURI + "】",
			"<" + roamURI + ">",
			"(" + roamURI + ")",
			"请复制《" + roamURI + "》到电脑助手",
		}
		for _, raw := range cases {
			got := ParseUnifiedConnectInput(raw)
			if got.Kind != "roam" || got.Code != roamURI {
				t.Fatalf("failed to parse wrapped roam URI %q: got %+v", raw, got)
			}
		}
		if got := ParseUnifiedConnectInput("(9JXR-ERRV)"); got.Kind != "pair_code" || got.Code != "9JXR-ERRV" {
			t.Fatalf("expected parenthesized pair code to parse, got %+v", got)
		}
	})

	t.Run("TruncatedRoamCodeGivesFriendlyDiagnosis", func(t *testing.T) {
		truncated := roamURI[:len(roamURI)-12]
		if got := ParseUnifiedConnectInput(truncated); got.Kind != "" {
			t.Fatalf("expected truncated roam URI to fail parsing, got %+v", got)
		}
		diag := DiagnoseConnectInputError(truncated)
		if diag != TruncatedRoamCodeMessage {
			t.Fatalf("expected TruncatedRoamCodeMessage, got %q", diag)
		}

		app := NewAppController("192.168.101.1", 80)
		app.settingsPath = filepath.Join(t.TempDir(), "s.json")
		defer app.Shutdown()
		res := app.ApplyUniversalCode(context.Background(), truncated)
		if res.OK || res.Error != TruncatedRoamCodeMessage {
			t.Fatalf("expected ApplyUniversalCode to surface truncation hint, got %+v", res)
		}
	})

	t.Run("TruncatedJSONGivesFriendlyDiagnosis", func(t *testing.T) {
		diag := DiagnoseConnectInputError(`{"format":"cairn-connect-v1","uri":"cairn-roam://abc`)
		if !strings.Contains(diag, "不完整") && !strings.Contains(diag, "截断") {
			t.Fatalf("expected truncation diagnosis for broken JSON, got %q", diag)
		}
	})
}

func TestStartupConnectRequest_WindowsPathEdgeCases(t *testing.T) {
	baseDir := t.TempDir()
	spacedChineseDir := filepath.Join(baseDir, "我的 办公 配置")
	if err := os.MkdirAll(spacedChineseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roamURI := makeTestRoamURI(t, "ABCD-EFGH", "192.168.101.203")
	upperExtFile := filepath.Join(spacedChineseDir, "公司 路由.CAIRN")
	if err := os.WriteFile(upperExtFile, []byte(`{"uri":"`+roamURI+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Quoted --connect-file with spaces, Chinese characters, and uppercase .CAIRN
	req1, err := ParseStartupConnectRequest(`"`+upperExtFile+`"`, "", nil)
	if err != nil || req1.Source != "connect-file" || req1.Code != roamURI {
		t.Fatalf("expected quoted Chinese/spaced .CAIRN --connect-file to parse, got %+v err=%v", req1, err)
	}

	// Quoted positional argument with spaces, Chinese characters, and uppercase .CAIRN
	req2, err := ParseStartupConnectRequest("", "", []string{`"` + upperExtFile + `"`})
	if err != nil || req2.Source != "positional-file" || req2.Code != roamURI {
		t.Fatalf("expected quoted positional .CAIRN to parse, got %+v err=%v", req2, err)
	}

	// Truncated URI via --connect-uri returns friendly truncation error
	if _, err := ParseStartupConnectRequest("", roamURI[:len(roamURI)-10], nil); err == nil || !strings.Contains(err.Error(), "截断") {
		t.Fatalf("expected truncation error for truncated --connect-uri, got %v", err)
	}
}

func TestPanelRuntimeDiscoveryAndForwarding(t *testing.T) {
	tmp := t.TempDir()
	rtPath := filepath.Join(tmp, "panel_runtime.json")
	origOverride := panelRuntimePathOverride
	origRetryTimeout := webPanelListenRetryTimeout
	panelRuntimePathOverride = rtPath
	webPanelListenRetryTimeout = 0
	defer func() {
		panelRuntimePathOverride = origOverride
		webPanelListenRetryTimeout = origRetryTimeout
	}()

	// Start a first server (occupies DefaultWebPanelPort or ephemeral) and a second server guaranteed to be on a dynamic port.
	app1 := NewAppController("127.0.0.1", 1)
	app1.cachePath = filepath.Join(tmp, "p1.json")
	app1.settingsPath = filepath.Join(tmp, "s1.json")
	defer app1.Shutdown()

	wp1, err := StartWebPanelServer(app1)
	if err != nil {
		t.Fatalf("StartWebPanelServer #1 failed: %v", err)
	}
	defer wp1.Close()

	app2 := NewAppController("127.0.0.1", 1)
	app2.cachePath = filepath.Join(tmp, "p2.json")
	app2.settingsPath = filepath.Join(tmp, "s2.json")
	if app2.roaming != nil {
		app2.roaming.cachePath = filepath.Join(tmp, "r2.json")
	}
	if app2.roamingTunnel != nil {
		app2.roamingTunnel.findBinaryFn = func() string { return "" }
	}
	defer app2.Shutdown()

	wp2, err := StartWebPanelServer(app2)
	if err != nil {
		t.Fatalf("StartWebPanelServer #2 (dynamic port) failed: %v", err)
	}

	// 1. panel_runtime.json should reflect wp2's dynamic port and IPC token.
	info, err := ReadPanelRuntimeInfoAt(rtPath)
	if err != nil {
		t.Fatalf("ReadPanelRuntimeInfoAt failed: %v", err)
	}
	if info.PID != os.Getpid() || info.URL != wp2.URL() || info.IPCToken == "" || info.IPCToken != wp2.IPCToken() {
		t.Fatalf("unexpected panel_runtime.json info: %+v vs wp2.URL=%s", info, wp2.URL())
	}
	if got := resolveRunningPanelURL(); got != wp2.URL() {
		t.Fatalf("expected resolveRunningPanelURL=%q, got %q", wp2.URL(), got)
	}

	// 2. Wrong X-Cairn-IPC-Token must be rejected with 403 Forbidden.
	badTokReq, err := http.NewRequest(http.MethodPost, wp2.URL()+"/api/connect/import", strings.NewReader(`{"code":"9JXR-ERRV","open_panel":false}`))
	if err != nil {
		t.Fatal(err)
	}
	badTokReq.Header.Set("Content-Type", "application/json")
	badTokReq.Header.Set(PanelIPCTokenHeader, "wrong-token-123")
	badTokResp, err := http.DefaultClient.Do(badTokReq)
	if err != nil {
		t.Fatalf("wrong token request failed: %v", err)
	}
	badTokResp.Body.Close()
	if badTokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for wrong IPC token, got %d", badTokResp.StatusCode)
	}

	// 3. ForwardConnectErrorToRunningInstance with empty baseURL discovers wp2's dynamic port via panel_runtime.json
	//    and records the error into app2's StatusSnapshot().PairMessage.
	errPayload := connectImportForwardPayload{
		ErrorMessage: "连接文件内容为空",
		Source:       "startup-error",
		OpenPanel:    false,
	}
	if err := forwardConnectPayloadToRunningInstance("", errPayload); err != nil {
		t.Fatalf("forwardConnectPayloadToRunningInstance error report failed: %v", err)
	}
	if msg := app2.StatusSnapshot().PairMessage; !strings.Contains(msg, "连接文件内容为空") {
		t.Fatalf("expected PairMessage to contain forwarded error, got %q", msg)
	}

	// 4. Forward valid connect code via dynamic port discovery (open_panel=false to avoid spawning browser window in tests).
	codePayload := connectImportForwardPayload{
		Code:      "9JXR-ERRV",
		Source:    "connect-file",
		OpenPanel: false,
	}
	if err := forwardConnectPayloadToRunningInstance("", codePayload); err != nil {
		t.Fatalf("forwardConnectPayloadToRunningInstance code import failed: %v", err)
	}

	// 5. RemovePanelRuntimeInfoIfOwned must NOT delete file owned by another PID.
	RemovePanelRuntimeInfoIfOwned(rtPath, os.Getpid()+99999, wp2.IPCToken())
	if _, err := os.Stat(rtPath); err != nil {
		t.Fatalf("expected panel_runtime.json to remain when PID mismatches, err=%v", err)
	}

	// 6. Closing wp2 removes panel_runtime.json since PID & token match.
	wp2.Close()
	if _, err := os.Stat(rtPath); !os.IsNotExist(err) {
		t.Fatalf("expected panel_runtime.json to be removed after wp2.Close(), err=%v", err)
	}
}
