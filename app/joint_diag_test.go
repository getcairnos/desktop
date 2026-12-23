package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestMaskPublicIP(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"192.168.101.1", "192.168.101.1"},
		{"10.0.0.1", "10.0.0.1"},
		{"172.16.5.1", "172.16.5.1"},
		{"100.64.0.1", "100.64.0.1"},
		{"127.0.0.1", "127.0.0.1"},
		{"169.254.1.1", "169.254.1.1"},
		{"fc00::1", "fc00::1"},
		{"fe80::1", "fe80::1"},
		{"203.0.113.42", "<REDACTED_PUBLIC_IP>"},
		{"8.8.8.8", "<REDACTED_PUBLIC_IP>"},
		{"2001:4860:4860::8888", "<REDACTED_PUBLIC_IP>"},
		{"2001:4860:4860::8888%eth0", "<REDACTED_PUBLIC_IP>"},
		{"fe80::1%eth0", "fe80::1%eth0"},
		{"::ffff:8.8.8.8", "<REDACTED_PUBLIC_IP>"},
		{"198.51.100.7:8080", "<REDACTED_PUBLIC_IP>:8080"},
		{"192.168.103.1:80", "192.168.103.1:80"},
		{"", ""},
	}
	for _, tc := range cases {
		got := MaskPublicIP(tc.in)
		if got != tc.want {
			t.Errorf("MaskPublicIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeProxyValueStripsCredentialsAndTokens(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		mustKeep  []string
		mustStrip []string
	}{
		{
			name:      "http user pass",
			raw:       "http://corpuser:CorpPass888@127.0.0.1:7890",
			mustKeep:  []string{"http://127.0.0.1:7890"},
			mustStrip: []string{"corpuser", "CorpPass888"},
		},
		{
			name:      "socks5h single token",
			raw:       "socks5h://SecretOnlyToken999@127.0.0.1:1080",
			mustKeep:  []string{"socks5h://127.0.0.1:1080"},
			mustStrip: []string{"SecretOnlyToken999"},
		},
		{
			name:      "windows semicolon multi scheme",
			raw:       "http=u1:PassOne111@10.0.0.2:8080;https=TokTwo222@10.0.0.3:8443;socks=u3:PassThree333@127.0.0.1:1080",
			mustKeep:  []string{"http=10.0.0.2:8080", "https=10.0.0.3:8443", "socks=127.0.0.1:1080"},
			mustStrip: []string{"u1", "PassOne111", "TokTwo222", "u3", "PassThree333"},
		},
		{
			name:      "bare host with user pass",
			raw:       "alice:AliceSecret777@proxy.internal:3128",
			mustKeep:  []string{"proxy.internal:3128"},
			mustStrip: []string{"alice", "AliceSecret777"},
		},
		{
			name:      "pac url with query token",
			raw:       "https://pacuser:PacPass444@pac.local/proxy.pac?token=SuperPacTok555&mode=auto",
			mustKeep:  []string{"https://pac.local/proxy.pac", "mode=auto"},
			mustStrip: []string{"pacuser", "PacPass444", "SuperPacTok555"},
		},
		{
			name:      "password containing semicolon must not split",
			raw:       "http://semiuser:pa;ss999@127.0.0.1:7890",
			mustKeep:  []string{"http://127.0.0.1:7890"},
			mustStrip: []string{"semiuser", "pa;ss999", "pa", "ss999"},
		},
		{
			name:      "malformed percent password fallback still scrubs query",
			raw:       "https://pctuser:p%ss888@pac.local/proxy.pac?sig=SecretSig123&pwd=12345&mode=auto",
			mustKeep:  []string{"https://pac.local/proxy.pac", "mode=auto"},
			mustStrip: []string{"pctuser", "p%ss888", "SecretSig123", "12345"},
		},
		{
			name:      "password containing at sign",
			raw:       "http://atuser:p@ssWord77@127.0.0.1:7890",
			mustKeep:  []string{"http://127.0.0.1:7890"},
			mustStrip: []string{"atuser", "p@ssWord77", "ssWord77"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeProxyValue(tc.raw)
			for _, keep := range tc.mustKeep {
				if !strings.Contains(got, keep) {
					t.Errorf("expected %q to contain %q", got, keep)
				}
			}
			for _, strip := range tc.mustStrip {
				if strings.Contains(got, strip) {
					t.Errorf("sensitive value %q leaked in %q", strip, got)
				}
			}
		})
	}
}

func TestProbeConflictProxyPortsFastAndAccurate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()
	openPort := ln.Addr().(*net.TCPAddr).Port

	// Grab and immediately release a second ephemeral port so it is closed.
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen2 failed: %v", err)
	}
	closedPort := ln2.Addr().(*net.TCPAddr).Port
	_ = ln2.Close()

	start := time.Now()
	got := ProbeConflictProxyPorts(context.Background(), []int{closedPort, openPort, openPort}, 120*time.Millisecond)
	elapsed := time.Since(start)

	if elapsed > 1*time.Second {
		t.Fatalf("ProbeConflictProxyPorts took too long: %v", elapsed)
	}
	if len(got) != 1 || got[0] != openPort {
		t.Fatalf("expected [%d], got %v", openPort, got)
	}
}

func TestJointDiagOnlineAssemblyAndSecondarySanitization(t *testing.T) {
	const hostToken = "tok-joint-host-secret-987654"
	var gotAuthHeader string
	var gotQuery string

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/diag/bundle" {
			gotAuthHeader = r.Header.Get("Authorization")
			gotQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Cairn-Diag-Code", "CRND-20261220-J12345")
			_, _ = io.WriteString(w, `{
				"diag_code": "CRND-20261220-J12345",
				"gateway_status": "ok",
				"mcp_token": "router_leaked_mcp_tok_111111",
				"password": "router_leaked_pass_222222",
				"wireguard_key": "wg_priv_key_secret_666666",
				"preshared_key": "wg_psk_secret_777777",
				"session_id": "sess_secret_888888",
				"x-api-key": "hyphen_api_key_999999",
				"cookies": ["sid=cookie_secret_aaaa"],
				"token": 987654321,
				"has_token": true,
				"large_counter": 9007199254740993,
				"nested": {
					"log": "Authorization: Bearer nested_bearer_333333 Authorization: Basic dXNlcjpwYXNzMTIz path=C:\\Users\\John Doe\\AppData\\Local\\Cairn\\app.log proxy=http://u:p@ssLeak@127.0.0.1:7890",
					"key": "sk-ant-api03-LeakedAnthropicKey444444",
					"pem": "-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA555555\n-----END RSA PRIVATE KEY-----",
					"home_dir": "C:\\Users\\lisi"
				}
			}`)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"ok":true}`)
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
		McpToken:   hostToken,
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

	resp, err := http.Get(wp.URL() + "/api/joint-diag?download=1")
	if err != nil {
		t.Fatalf("GET /api/joint-diag failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	cd := resp.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment;") || !strings.Contains(cd, "cairn-joint-diag-") {
		t.Fatalf("expected Content-Disposition attachment header, got %q", cd)
	}
	if gotAuthHeader != "Bearer "+hostToken {
		t.Fatalf("expected router request Authorization Bearer token, got %q", gotAuthHeader)
	}
	if gotQuery != "preview=1" {
		t.Fatalf("expected router query preview=1, got %q", gotQuery)
	}

	rawBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	rawJSON := string(rawBytes)

	for _, leaked := range []string{
		hostToken,
		"router_leaked_mcp_tok_111111",
		"router_leaked_pass_222222",
		"wg_priv_key_secret_666666",
		"wg_psk_secret_777777",
		"sess_secret_888888",
		"hyphen_api_key_999999",
		"cookie_secret_aaaa",
		"987654321",
		"nested_bearer_333333",
		"dXNlcjpwYXNzMTIz",
		"ssLeak",
		"LeakedAnthropicKey444444",
		"MIIEpAIBAAKCAQEA555555",
		"John Doe",
		"lisi",
	} {
		if strings.Contains(rawJSON, leaked) {
			t.Fatalf("joint diag JSON leaked sensitive data %q:\n%s", leaked, rawJSON)
		}
	}
	if !strings.Contains(rawJSON, "9007199254740993") {
		t.Fatalf("expected 64-bit integer precision preserved in JSON:\n%s", rawJSON)
	}
	if !strings.Contains(rawJSON, `"has_token": true`) {
		t.Fatalf("expected boolean has_token flag preserved in JSON:\n%s", rawJSON)
	}

	var parsed JointDiagBundle
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		t.Fatalf("unmarshal JointDiagBundle failed: %v", err)
	}
	if parsed.Format != JointDiagFormatVersion {
		t.Fatalf("format = %q, want %q", parsed.Format, JointDiagFormatVersion)
	}
	if parsed.GeneratedAt == "" {
		t.Fatalf("expected non-empty generated_at")
	}
	if parsed.RouterDiagCode != "CRND-20261220-J12345" {
		t.Fatalf("router_diag_code = %q, want CRND-20261220-J12345", parsed.RouterDiagCode)
	}
	if parsed.RouterError != "" {
		t.Fatalf("expected empty router_error, got %q", parsed.RouterError)
	}
	if parsed.RouterBundle == nil {
		t.Fatalf("expected non-nil router_bundle")
	}
	if parsed.HostEnv.OS != runtime.GOOS || parsed.HostEnv.Arch != runtime.GOARCH || parsed.HostEnv.HelperVersion != AppVersion {
		t.Fatalf("unexpected host_env metadata: %+v", parsed.HostEnv)
	}
	if parsed.HostEnv.DNSServers == nil || parsed.HostEnv.ConflictProxyPorts == nil {
		t.Fatalf("expected non-nil slices for dns_servers and conflict_proxy_ports")
	}
}

func TestJointDiagOfflineGracefulDegradation(t *testing.T) {
	// Case 1: Unpaired router
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL() + "/api/joint-diag")
	if err != nil {
		t.Fatalf("GET /api/joint-diag failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on unpaired degradation, got %d", resp.StatusCode)
	}
	var bundle JointDiagBundle
	if err := json.NewDecoder(resp.Body).Decode(&bundle); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if bundle.Format != JointDiagFormatVersion {
		t.Fatalf("format = %q, want %q", bundle.Format, JointDiagFormatVersion)
	}
	if bundle.RouterBundle != nil {
		t.Fatalf("expected nil router_bundle when unpaired, got %#v", bundle.RouterBundle)
	}
	if bundle.RouterError == "" {
		t.Fatalf("expected non-empty router_error when unpaired")
	}
	if bundle.HostEnv.OS == "" || bundle.HostEnv.HelperVersion != AppVersion {
		t.Fatalf("expected complete host_env on offline degradation: %+v", bundle.HostEnv)
	}

	// Case 2: Paired but router offline (unreachable localhost port)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()

	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-offline-secret-123456",
		BusURL:     "http://" + deadAddr + "/api/ai-butler/bus",
	}
	app.mu.Unlock()

	resp2, err := http.Get(wp.URL() + "/api/joint-diag")
	if err != nil {
		t.Fatalf("GET /api/joint-diag offline failed: %v", err)
	}
	defer resp2.Body.Close()
	raw2, _ := io.ReadAll(resp2.Body)
	if strings.Contains(string(raw2), "tok-offline-secret-123456") {
		t.Fatalf("offline joint diag leaked token")
	}
	var bundle2 JointDiagBundle
	if err := json.Unmarshal(raw2, &bundle2); err != nil {
		t.Fatalf("decode offline bundle failed: %v", err)
	}
	if bundle2.Format != JointDiagFormatVersion || bundle2.RouterError == "" || bundle2.RouterBundle != nil {
		t.Fatalf("unexpected offline bundle2: %+v", bundle2)
	}
}

func TestJointDiagWebPanelButtonPresence(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	for _, must := range []string{
		`id="btnExportJointDiag"`,
		`id="btnCopyDiagSummary"`,
		`导出联合排障包`,
		`/api/joint-diag`,
		`cairn-joint-diag-`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("WebPanel HTML missing joint diag UI marker %q", must)
		}
	}
}
