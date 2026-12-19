package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizeDiagTextZeroSecretLeakage(t *testing.T) {
	secretBearer := "mcp_live_secret_token_9876543210"
	secretSK := "sk-ant-api03-SuperSecretKey1234567890"
	secretJWT := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIiwibmFtZSI6ImFsaWNlIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	secretPEM := "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234567890abcdef\n-----END RSA PRIVATE KEY-----"
	secretCLI := "UltraSecretNetPass99"

	raw := strings.Join([]string{
		"Authorization: Bearer " + secretBearer,
		`{"mcp_token":"` + secretBearer + `","api_key":"` + secretSK + `"}`,
		"jwt=" + secretJWT,
		secretPEM,
		`log path: C:\Users\alice\AppData\Local\Cairn\helper.log`,
		`mac path: /Users/bob/Library/Logs/cairn.log`,
		`cmd: easytier-core --network-secret ` + secretCLI + ` --token=myTokenValue12345`,
		"proxy1: http://corpuser:CorpPass888@10.0.0.2:8080",
		"proxy2: https://ops:HttpsSecret999@proxy.example.com:443",
		"proxy3: socks5h://alice:SocksSecret777@127.0.0.1:1080",
		"diag_code: CRND-20261219-XYZ987",
	}, "\n")

	cleaned := SanitizeDiagText(raw)

	for _, leaked := range []string{
		secretBearer,
		secretSK,
		secretJWT,
		"MIIEpAIBAAKCAQEA1234567890abcdef",
		`C:\Users\alice\`,
		`/Users/bob/`,
		secretCLI,
		"myTokenValue12345",
		"CorpPass888",
		"HttpsSecret999",
		"SocksSecret777",
	} {
		if strings.Contains(cleaned, leaked) {
			t.Fatalf("SanitizeDiagText leaked sensitive fragment %q in output:\n%s", leaked, cleaned)
		}
	}

	if !strings.Contains(cleaned, "http://corpuser:<REDACTED>@10.0.0.2:8080") {
		t.Fatalf("expected HTTP proxy password redacted, got:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, "socks5h://alice:<REDACTED>@127.0.0.1:1080") {
		t.Fatalf("expected SOCKS5h proxy password redacted, got:\n%s", cleaned)
	}

	if !strings.Contains(cleaned, `C:\Users\<REDACTED>\`) {
		t.Fatalf("expected Windows user path redacted, got:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, "CRND-20261219-XYZ987") {
		t.Fatalf("expected CRND diag code preserved, got:\n%s", cleaned)
	}
	if ExtractCRNDCode(cleaned) != "CRND-20261219-XYZ987" {
		t.Fatalf("ExtractCRNDCode mismatch: %q", ExtractCRNDCode(cleaned))
	}
}

func TestFullDiagReportOnlineWithCRNDAndSanitization(t *testing.T) {
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == RouterExtDeviceEnvPath:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"data":{"slot_name":"US-Static-01","exit_region":"US","health":"healthy"}}`)
		case r.URL.Path == "/api/diag/bundle":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, "DiagCode: CRND-20261219-A1B2C3\nAuthorization: Bearer top_secret_99999999\nPath: C:\\Users\\zhangsan\\AppData\\Local\\Cairn\\x.log\n")
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer routerSrv.Close()

	app := NewAppController("127.0.0.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	cwTrue := true
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-diag-secret-777777",
		BusURL:     routerSrv.URL + "/api/ai-butler/bus",
		Role:       "admin",
		CanWrite:   &cwTrue,
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	start := time.Now()
	resp, err := http.Get(wp.URL() + "/api/diag/full-report")
	if err != nil {
		t.Fatalf("GET /api/diag/full-report failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var report FullDiagReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatalf("decode FullDiagReport failed: %v", err)
	}
	if !report.OK {
		t.Fatalf("expected report.OK=true")
	}
	if report.RouterDiagCode != "CRND-20261219-A1B2C3" {
		t.Fatalf("expected RouterDiagCode CRND-20261219-A1B2C3, got %q", report.RouterDiagCode)
	}
	if !report.RouterBundleOK {
		t.Fatalf("expected RouterBundleOK=true, note=%q", report.RouterBundleNote)
	}
	if !strings.Contains(report.RouterEnvSummary, "US-Static-01") {
		t.Fatalf("expected RouterEnvSummary to include slot name, got %q", report.RouterEnvSummary)
	}
	if strings.Contains(report.ReportText, "top_secret_99999999") || strings.Contains(report.ReportText, "zhangsan") || strings.Contains(report.ReportText, "tok-diag-secret-777777") {
		t.Fatalf("report_text leaked secrets:\n%s", report.ReportText)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("full diag report exceeded fast timeout budget: %v", time.Since(start))
	}
}

func TestFullDiagReportOfflineGracefulDegradation(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL() + "/api/diag/full-report")
	if err != nil {
		t.Fatalf("GET /api/diag/full-report failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on offline degradation, got %d", resp.StatusCode)
	}
	var report FullDiagReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if !report.OK || report.Summary == "" || report.ReportText == "" {
		t.Fatalf("expected non-empty offline report, got %+v", report)
	}
	if report.RouterBundleOK {
		t.Fatalf("expected RouterBundleOK=false when unpaired")
	}
}

func TestSanitizeDoctorReportScrubsEmbeddedProxyAndEnvCredentials(t *testing.T) {
	rawDoc := DoctorReport{
		SystemProxy: SystemProxyCheck{
			ProxyEnable:   true,
			ProxyServer:   "http://admin:SysProxyPass123@192.168.1.9:7890",
			AutoConfigURL: "https://pacuser:PacSecret456@pac.example.com/proxy.pac?token=PacTok789012",
		},
		EnvProxy: EnvProxyCheck{
			HasConflict: true,
			Variables: []EnvProxyVar{
				{
					Name:    "HTTP_PROXY",
					Process: "http://dev:ProcPass111@127.0.0.1:7890",
					User:    "socks5://u1:UserPass222@127.0.0.1:1080",
					Machine: "https://m1:MachPass333@corp.local:8443",
				},
			},
		},
		RouterNetwork: RouterNetworkCheck{
			RouterError: "dial failed with Bearer secret_router_err_tok_999",
		},
		Issues:          []string{`proxy C:\Users\bob\pac.js with sk-proj-SecretIssueKey123456`},
		Recommendations: []string{"unset HTTP_PROXY=http://u:RecPass444@127.0.0.1:7890"},
	}

	clean := sanitizeDoctorReport(rawDoc)
	rawJSON, _ := json.Marshal(clean)
	s := string(rawJSON)

	for _, secret := range []string{
		"SysProxyPass123",
		"PacSecret456",
		"PacTok789012",
		"ProcPass111",
		"UserPass222",
		"MachPass333",
		"secret_router_err_tok_999",
		"SecretIssueKey123456",
		"RecPass444",
		`C:\\Users\\bob\\`,
	} {
		if strings.Contains(s, secret) {
			t.Fatalf("sanitizeDoctorReport leaked %q in JSON: %s", secret, s)
		}
	}
}
