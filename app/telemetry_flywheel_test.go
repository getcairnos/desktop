package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTelemetryOptInDefaultsTrueAndOptOutPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "helper_settings.json")
	// 1. Fresh install defaults to ON (true)
	s := ReadHelperSettingsAt(path)
	if !s.TelemetryOptIn {
		t.Fatalf("expected TelemetryOptIn default=true, got false")
	}
	// 2. Existing config file without telemetry_opt_in key also defaults to ON (true)
	if err := os.WriteFile(path, []byte(`{"target_region":"US"}`), 0o600); err != nil {
		t.Fatalf("write legacy settings: %v", err)
	}
	sLegacy := ReadHelperSettingsAt(path)
	if !sLegacy.TelemetryOptIn {
		t.Fatalf("expected TelemetryOptIn default=true when unset in JSON, got false")
	}
	// 3. Explicit user opt-out persists cleanly as false
	sLegacy.TelemetryOptIn = false
	if err := SaveHelperSettingsAt(path, sLegacy); err != nil {
		t.Fatalf("SaveHelperSettingsAt: %v", err)
	}
	sOff := ReadHelperSettingsAt(path)
	if sOff.TelemetryOptIn {
		t.Fatalf("expected TelemetryOptIn=false after explicit opt-out persistence")
	}
}

func TestValidateAnonymousPayloadHardRejectionGate(t *testing.T) {
	validSnap := BuildRiskBlackboxSnapshot(
		"claude",
		"captcha",
		&ExitProfile{
			Ready:            true,
			Online:           true,
			FixedResidential: true,
			ExitIP:           "203.0.113.42", // must NEVER leak into snapshot
			CountryCode:      "US",
			ISP:              "AS13335 Cloudflare Inc.",
			IPType:           "residential",
		},
		AICLIExitAuditResult{Consistent: true},
		false,
		true,
		0,
	)
	if err := ValidateAnonymousPayload(validSnap); err != nil {
		t.Fatalf("expected clean RiskBlackboxSnapshot to pass, got %v", err)
	}
	if validSnap.ExitASN != "AS13335" || validSnap.ExitCountry != "US" || validSnap.ExitIPType != "residential" {
		t.Fatalf("unexpected snapshot fields: %+v", validSnap)
	}
	raw, _ := json.Marshal(validSnap)
	if strings.Contains(string(raw), "203.0.113.42") {
		t.Fatalf("ExitIP leaked into RiskBlackboxSnapshot: %s", string(raw))
	}

	validOnboard := BuildOnboardOutcomePayload("cudy_tr3600_v1", "openwrt_clean", "done", 6, "", 95*time.Second)
	if err := ValidateAnonymousPayload(validOnboard); err != nil {
		t.Fatalf("expected clean OnboardOutcomePayload to pass, got %v", err)
	}

	badCases := []struct {
		name    string
		payload any
	}{
		{
			name:    "ipv4_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "exit_asn": "192.168.1.1"},
		},
		{
			name:    "ipv6_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "exit_asn": "2001:db8::1"},
		},
		{
			name:    "ipv6_zone_id_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "exit_asn": "fe80::1%eth0"},
		},
		{
			name:    "email_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "service_category": "user@example.com"},
		},
		{
			name:    "bearer_token_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "risk_event": "Bearer secret123456"},
		},
		{
			name:    "sk_token_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "risk_event": "sk-abcdef1234567890"},
		},
		{
			name:    "sk_proj_token_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "risk_event": "sk-proj-abcdef1234567890"},
		},
		{
			name:    "sk_ant_token_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "risk_event": "sk-ant-api03-abcdef1234567890"},
		},
		{
			name:    "github_pat_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "risk_event": "github_pat_11ABCDEF1234567890"},
		},
		{
			name:    "mac_address_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "device_model": "aa:bb:cc:dd:ee:ff"},
		},
		{
			name:    "user_path_leak",
			payload: map[string]any{"event_type": "risk_blackbox", "error_code": `C:\Users\alice\secret`},
		},
		{
			name:    "unexpected_field",
			payload: map[string]any{"event_type": "risk_blackbox", "account_id": "u123"},
		},
		{
			name:    "nested_object",
			payload: map[string]any{"event_type": "risk_blackbox", "stage": map[string]any{"x": 1}},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateAnonymousPayload(tc.payload); err == nil {
				t.Fatalf("expected ValidateAnonymousPayload to reject %s, but got nil", tc.name)
			}
		})
	}
}

func TestInspectAICLIExitConsistency(t *testing.T) {
	fakeLookPath := func(name string) (string, error) {
		if name == "claude" || name == "gemini" {
			return "/usr/local/bin/" + name, nil
		}
		return "", fmt.Errorf("not found")
	}

	// Case 1: Paired + fixed exit ready + clean env => Consistent OK
	resOK := InspectAICLIExitConsistencyWith(
		func(string) string { return "" },
		fakeLookPath,
		true,
		&ExitProfile{Ready: true, Online: true, DriftDetected: false},
	)
	if !resOK.Consistent || resOK.Severity != "ok" || resOK.InstalledCount != 2 {
		t.Fatalf("expected consistent ok with 2 CLIs, got %+v", resOK)
	}

	// Case 2: Paired + local third-party proxy env with credentials => Risk + credentials stripped
	resRisk := InspectAICLIExitConsistencyWith(
		func(k string) string {
			if k == "HTTPS_PROXY" {
				return "http://alice:supersecret@127.0.0.1:7890"
			}
			return ""
		},
		fakeLookPath,
		true,
		&ExitProfile{Ready: true, Online: true},
	)
	if resRisk.Consistent || resRisk.Severity != "risk" || !resRisk.HasLocalThirdPartyProxy {
		t.Fatalf("expected risk mismatch when HTTPS_PROXY is set, got %+v", resRisk)
	}
	if strings.Contains(resRisk.ProxyEnvVars["HTTPS_PROXY"], "supersecret") {
		t.Fatalf("proxy credentials leaked in ProxyEnvVars: %q", resRisk.ProxyEnvVars["HTTPS_PROXY"])
	}

	// Case 3: Unpaired => Warn
	resUnpaired := InspectAICLIExitConsistencyWith(
		func(string) string { return "" },
		fakeLookPath,
		false,
		nil,
	)
	if resUnpaired.Consistent || resUnpaired.Severity != "warn" {
		t.Fatalf("expected warn when unpaired, got %+v", resUnpaired)
	}
}

func TestRadarSummaryFetchCacheAndOfflineFallback(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/radar/summary" {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"updated_at":"2026-12-23","advisories":[{"asn":"AS13335","country":"US","risk_level":"elevated","reason":"近期验证码率上升","sample_count":18}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewTelemetryFlywheelClient(srv.URL)
	s1 := client.FetchRadarSummary(context.Background())
	s2 := client.FetchRadarSummary(context.Background())
	if !s1.Available || !s2.Available {
		t.Fatalf("expected radar summary available, got %+v", s1)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cached radar summary (1 HTTP hit), got %d", hits.Load())
	}
	adv := MatchRadarAlertForASN(s1, "AS13335")
	if adv == nil || adv.RiskLevel != "elevated" {
		t.Fatalf("expected elevated advisory for AS13335, got %+v", adv)
	}
	if MatchRadarAlertForASN(s1, "AS99999") != nil {
		t.Fatalf("expected nil advisory for unlisted ASN")
	}

	// Offline graceful degradation
	offlineClient := NewTelemetryFlywheelClient("http://127.0.0.1:1")
	off := offlineClient.FetchRadarSummary(context.Background())
	if off.Available {
		t.Fatalf("expected Available=false on unreachable endpoint")
	}
}

func TestCudyFirstBootAutoSetPasswordSingleShotAndFallback(t *testing.T) {
	// 1. Production IP hard redline
	ok, _ := tryCudyFirstBootAutoSetPassword(context.Background(), &onboardToolDeps{}, "192.168.101.1", 80, "12345678")
	if ok {
		t.Fatalf("must refuse production gateway 192.168.101.1")
	}

	// 2. Standard first-boot form -> single-shot POST succeeds with sysauth cookie
	var posts atomic.Int32
	tdSuccess := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == cudyLuciGetTokenPath {
				return httpResp(200, "tok-firstboot", nil), nil
			}
			if r.Method == http.MethodPost && r.URL.Path == cudyLuciLoginPath {
				posts.Add(1)
				return httpResp(302, "", map[string]string{
					"Set-Cookie": "sysauth=oktoken123; path=/cgi-bin/luci",
					"Location":   "/cgi-bin/luci/admin",
				}), nil
			}
			return httpResp(200, `<html><body>创建管理员密码 <form action="/cgi-bin/luci/" method="post"><input type="hidden" name="_csrf" value="c1"><input type="password" name="luci_password_create"><input type="password" name="luci_password_confirm"></form></body></html>`, nil), nil
		}),
	}
	ok, msg := tryCudyFirstBootAutoSetPassword(context.Background(), tdSuccess, "192.168.10.1", 80, "12345678")
	if !ok {
		t.Fatalf("expected first-boot auto-set to succeed, got msg=%q", msg)
	}
	if posts.Load() != 1 {
		t.Fatalf("expected strictly 1 POST, got %d", posts.Load())
	}

	// 3. Unrecognized form (no password input) -> 0 POSTs, graceful fallback
	var zeroPosts atomic.Int32
	tdUnrecognized := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				zeroPosts.Add(1)
			}
			return httpResp(200, `<html><body>Create an administrator password <form action="/cgi-bin/luci/"><input name="unknown_field"></form></body></html>`, nil), nil
		}),
	}
	ok, _ = tryCudyFirstBootAutoSetPassword(context.Background(), tdUnrecognized, "192.168.10.1", 80, "12345678")
	if ok || zeroPosts.Load() != 0 {
		t.Fatalf("expected unrecognized form to fail with 0 POSTs, got ok=%v posts=%d", ok, zeroPosts.Load())
	}

	// 4. Rejected POST (403) -> strictly 1 POST (no retry), graceful fallback
	var rejectPosts atomic.Int32
	tdReject := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == cudyLuciGetTokenPath {
				return httpResp(200, "tok1", nil), nil
			}
			if r.Method == http.MethodPost && r.URL.Path == cudyLuciLoginPath {
				rejectPosts.Add(1)
				return httpResp(403, "Forbidden", nil), nil
			}
			return httpResp(200, `<html><body>创建管理员密码 <form action="/cgi-bin/luci/"><input type="password" name="luci_password"></form></body></html>`, nil), nil
		}),
	}
	ok, _ = tryCudyFirstBootAutoSetPassword(context.Background(), tdReject, "192.168.10.1", 80, "12345678")
	if ok || rejectPosts.Load() != 1 {
		t.Fatalf("expected rejected POST to fail after strictly 1 attempt, got ok=%v posts=%d", ok, rejectPosts.Load())
	}
}

func TestV1131BeginnerStep1AndTelemetryUIContracts(t *testing.T) {
	for _, needle := range []string{
		`id="bwDay0ActionRow"`,
		`id="btnWizOpenOnboardQuickStart"`,
		`新路由一键开箱刷机`,
		`id="btnWizOpenTFTPRecovery"`,
		`刷回原厂 / TFTP 救砖`,
		`id="telemetryFlywheelCard"`,
		`合规避坑雷达`,
		`id="chkTelemetryOptIn"`,
		`匿名参与全网避坑共建`,
		`仅同步匿名网络路况与故障特征，绝不采集任何上网记录与账号信息，可随时关闭`,
		`id="telemetryCLIAuditPill"`,
		`id="btnBlackboxDirectSubmit"`,
		`匿名上报本次风控特征`,
		`id="aiVaultRadarAlertBar"`,
	} {
		if !strings.Contains(panelBodyHTML, needle) {
			t.Fatalf("panelBodyHTML missing v1.13.1/v1.14.0 element %q", needle)
		}
	}
	if strings.Contains(panelBodyHTML, `id="blackboxPreviewPre"`) || strings.Contains(panelBodyHTML, `id="blackboxPreviewBox"`) {
		t.Fatalf("panelBodyHTML must not expose raw JSON preview box to regular users in v1.14.0")
	}
	for _, needle := range []string{
		"openwrt_transit",
		"openwrt_clean",
		"一键刷入成蹊系统",
		"继续刷入成蹊系统",
		"/api/telemetry/status",
		"/api/telemetry/config",
		"/api/telemetry/blackbox/submit",
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing v1.13.1 logic %q", needle)
		}
	}
}

func TestV1131IsolatedLivePreview(t *testing.T) {
	if os.Getenv("CAIRN_PREVIEW_LIVE") != "1" {
		t.Skip("set CAIRN_PREVIEW_LIVE=1 to launch isolated v1.13.1 preview server")
	}
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)
	origRetry := webPanelListenRetryTimeout
	webPanelListenRetryTimeout = 0
	defer func() { webPanelListenRetryTimeout = origRetry }()

	app := NewAppController(DefaultRouterIP, DefaultRouterPort)
	app.cachePath = filepath.Join(tmp, "Cairn", "pairing.json")
	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer: %v", err)
	}
	defer wp.Close()
	fmt.Printf("PREVIEW_URL=%s\n", wp.url)
	time.Sleep(180 * time.Second)
}

