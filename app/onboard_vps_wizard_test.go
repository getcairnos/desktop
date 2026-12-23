package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

type mockSSHExecHandler func(cmd string) (stdout string, stderr string, exitCode uint32)

type mockSSHServer struct {
	addr     string
	host     string
	port     int
	listener net.Listener
	mu       sync.Mutex
	cmds     []string
}

func startMockSSHServer(t *testing.T, expectedUser, expectedPass string, expectedPub ssh.PublicKey, execFn mockSSHExecHandler) *mockSSHServer {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == expectedUser && expectedPass != "" && string(pass) == expectedPass {
				return nil, nil
			}
			return nil, fmt.Errorf("invalid password")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() == expectedUser && expectedPub != nil && bytes.Equal(key.Marshal(), expectedPub.Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("invalid public key")
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock ssh: %v", err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)
	srv := &mockSSHServer{
		addr:     ln.Addr().String(),
		host:     "127.0.0.1",
		port:     tcpAddr.Port,
		listener: ln,
	}

	go func() {
		for {
			rawConn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sshConn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					return
				}
				defer sshConn.Close()
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, requests, err := newCh.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, in <-chan *ssh.Request) {
						defer channel.Close()
						for req := range in {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							if len(req.Payload) < 4 {
								_ = req.Reply(false, nil)
								continue
							}
							cmdLen := binary.BigEndian.Uint32(req.Payload[:4])
							cmd := ""
							if int(4+cmdLen) <= len(req.Payload) {
								cmd = string(req.Payload[4 : 4+cmdLen])
							}
							_ = req.Reply(true, nil)
							srv.mu.Lock()
							srv.cmds = append(srv.cmds, cmd)
							srv.mu.Unlock()

							stdout, stderr, code := execFn(cmd)
							if stdout != "" {
								_, _ = channel.Write([]byte(stdout))
							}
							if stderr != "" {
								_, _ = channel.Stderr().Write([]byte(stderr))
							}
							statusPayload := make([]byte, 4)
							binary.BigEndian.PutUint32(statusPayload, code)
							_, _ = channel.SendRequest("exit-status", false, statusPayload)
							return
						}
					}(ch, requests)
				}
			}(rawConn)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
	})
	return srv
}

func makeTestCairnTransitURI(host string, port int, user, pass string) string {
	payload := fmt.Sprintf(`{"v":1,"label":"US-Resi-01","protocol":"https","address":"%s","port":%d,"username":"%s","password":"%s","tls_pin_sha256":"abcdef123456"}`,
		host, port, user, pass)
	return "cairntransit://v1/" + base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func waitForVPSState(t *testing.T, eng *OnboardVPSWizardEngine, wantStates ...string) OnboardVPSStatus {
	t.Helper()
	want := make(map[string]bool, len(wantStates))
	for _, s := range wantStates {
		want[s] = true
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		st := eng.Status()
		if want[st.State] {
			return st
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for states %v, last status: %+v", wantStates, eng.Status())
	return OnboardVPSStatus{}
}

func TestOnboardVPSWizard_EndToEndSuccessAndZeroSecretLeak(t *testing.T) {
	const (
		sshPass      = "SuperSecretSSHPass#2026!"
		proxyUser    = "cairn_u99"
		proxyPass    = "UltraSecretProxyPass$8899"
		routerToken  = "tok_router_test_123"
		localDevice  = "192.168.103.88"
		diagCode     = "CRNV-20261222-7A9B"
	)
	importURI := makeTestCairnTransitURI("198.51.100.42", 443, proxyUser, proxyPass)

	sshSrv := startMockSSHServer(t, "root", sshPass, nil, func(cmd string) (string, string, uint32) {
		switch {
		case strings.Contains(cmd, "curl -fsSL"):
			return "", "", 0
		case strings.Contains(cmd, "--check-only"):
			return fmt.Sprintf(`JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"%s","public_ip":"198.51.100.42","country":"United States","city":"Los Angeles","asn":"AS7922","org":"Comcast","virt":"kvm","os":"Ubuntu 24.04","arch":"x86_64","ram_total_mb":1024,"ram_avail_mb":768,"disk_free_gb":18,"port_443_free":true,"ai_endpoints":{"openai":{"http_code":401,"ip_ok":true},"anthropic":{"http_code":401,"ip_ok":true},"xai":{"http_code":401,"ip_ok":true}}}`+"\n", diagCode), "", 0
		case strings.Contains(cmd, "--mode egress"):
			return fmt.Sprintf(`JSON_REPORT={"mode":"egress","ok":true,"diag_code":"%s","egress":{"ok":true,"port":443,"cred_file":"/etc/cairn-egress/import-uri.txt"}}`+"\n", diagCode), "", 0
		case strings.Contains(cmd, "cat '/etc/cairn-egress/import-uri.txt'"):
			return importURI + "\n", "", 0
		default:
			return "", "unexpected cmd: " + cmd, 1
		}
	})

	var mcpMu sync.Mutex
	var mcpToolsCalled []string
	var importedLines string
	var boundDeviceArg, boundSlotArg string

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+routerToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/mcp" {
			var req struct {
				ID     any `json:"id"`
				Method string `json:"method"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mcpMu.Lock()
			mcpToolsCalled = append(mcpToolsCalled, req.Params.Name)
			mcpMu.Unlock()

			switch req.Params.Name {
			case "import_proxies":
				importedLines, _ = req.Params.Arguments["lines"].(string)
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"slot_id": "slot_07", "imported": 1},
					},
				})
			case "test_proxies":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true, "slot_id": "slot_07", "latency_ms": 145},
					},
				})
			case "list_devices":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"devices": []map[string]any{
								{"ip": localDevice, "name": "Dev-PC", "online": true},
							},
						},
					},
				})
			case "bind_device":
				boundDeviceArg, _ = req.Params.Arguments["device"].(string)
				boundSlotArg, _ = req.Params.Arguments["slot_id"].(string)
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true},
					},
				})
			default:
				t.Errorf("unexpected MCP tool called: %s", req.Params.Name)
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		if r.URL.Path == "/api/ext/exit-profile" {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"schema":            ExitProfileSchemaV1,
				"ready":             true,
				"fixed_residential": true,
				"online":            true,
				"exit_ip":           "198.51.100.42",
				"country_code":      "US",
				"country_name":      "United States",
				"city":              "Los Angeles",
				"iana_timezone":     "America/Los_Angeles",
				"slot_id":           "slot_07",
				"slot_label":        "美国住宅-01",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer routerSrv.Close()

	bindTrue := true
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

	st, running, err := eng.Start(OnboardVPSStartRequest{
		Host:           sshSrv.host,
		Port:           sshSrv.port,
		Username:       "root",
		AuthType:       "password",
		Password:       sshPass,
		Mode:           "egress",
		SlotLabel:      "美国住宅-01",
		BindThisDevice: &bindTrue,
	})
	if err != nil || running || st.State != vpsWizardStateRunning {
		t.Fatalf("Start failed: st=%+v running=%v err=%v", st, running, err)
	}

	final := waitForVPSState(t, eng, vpsWizardStateDone, vpsWizardStateError)
	if final.State != vpsWizardStateDone || !final.OK {
		t.Fatalf("expected done, got %+v", final)
	}
	if final.Result == nil || !final.Result.ExitProfileReady || !final.Result.FixedResidential {
		t.Fatalf("expected ready fixed_residential result, got %+v", final.Result)
	}
	if final.Result.SlotID != "slot_07" || final.Result.BoundDeviceIP != localDevice || final.Result.IANATimezone != "America/Los_Angeles" {
		t.Fatalf("unexpected result fields: %+v", final.Result)
	}

	// Verify exact MCP tool sequence (never touches __transit__ / import_transit_node)
	wantTools := []string{"import_proxies", "test_proxies", "list_devices", "bind_device"}
	if strings.Join(mcpToolsCalled, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("MCP sequence mismatch: got %v want %v", mcpToolsCalled, wantTools)
	}
	if !strings.HasPrefix(importedLines, "https://"+proxyUser+":"+proxyPass+"@198.51.100.42:443?tls_pin_sha256=abcdef123456#") {
		t.Fatalf("unexpected imported proxy line format")
	}
	if boundDeviceArg != localDevice || boundSlotArg != "slot_07" {
		t.Fatalf("unexpected bind_device args: device=%s slot=%s", boundDeviceArg, boundSlotArg)
	}

	// Zero secret leak check across entire JSON status payload
	rawStatus, _ := json.Marshal(final)
	statusStr := string(rawStatus)
	for _, secret := range []string{sshPass, proxyPass, importURI, "cairntransit://", routerToken} {
		if strings.Contains(statusStr, secret) {
			t.Fatalf("SECRET LEAKED in status JSON: found %q in %s", secret, statusStr)
		}
	}
}

func TestOnboardVPSWizard_CheckFailureExtractsCRNVDiagCode(t *testing.T) {
	const (
		sshPass  = "CheckFailPass#99"
		diagCode = "CRNV-20261222-FAIL9"
	)
	sshSrv := startMockSSHServer(t, "root", sshPass, nil, func(cmd string) (string, string, uint32) {
		if strings.Contains(cmd, "curl -fsSL") {
			return "", "", 0
		}
		if strings.Contains(cmd, "--check-only") {
			return fmt.Sprintf(`JSON_REPORT={"mode":"check-only","ok":false,"diag_code":"%s","error_code":"PORT_443_BUSY","error_detail":"nginx_occupying_443 password=%s cairntransit://v1/leaktest","port_443_free":false}`+"\n", diagCode, sshPass), "", 1
		}
		return "", "should not reach deploy step", 1
	})

	licSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "license_state": "active", "license": map[string]any{"activated": true, "license_state": "active"}})
	}))
	defer licSrv.Close()

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: licSrv.URL, McpURL: licSrv.URL + "/mcp", Token: "tok"}, nil
		},
	})

	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     sshSrv.host,
		Port:     sshSrv.port,
		Username: "root",
		AuthType: "password",
		Password: sshPass,
	})
	if err != nil {
		t.Fatalf("unexpected start err: %v", err)
	}

	final := waitForVPSState(t, eng, vpsWizardStateError, vpsWizardStateDone)
	if final.State != vpsWizardStateError || !final.OK {
		t.Fatalf("expected error state with status OK=true, got %+v", final)
	}
	if final.DiagCode != diagCode {
		t.Fatalf("expected diag_code %q, got %q", diagCode, final.DiagCode)
	}
	raw, _ := json.Marshal(final)
	if strings.Contains(string(raw), sshPass) || strings.Contains(string(raw), "cairntransit://v1/leaktest") {
		t.Fatalf("secret leaked in error status: %s", string(raw))
	}
}

func TestOnboardVPSWizard_ValidationAndCommandInjectionBlocked(t *testing.T) {
	cases := []struct {
		name string
		req  OnboardVPSStartRequest
	}{
		{"empty_host", OnboardVPSStartRequest{Host: "", Password: "p"}},
		{"semicolon_injection", OnboardVPSStartRequest{Host: "1.2.3.4;rm -rf /", Password: "p"}},
		{"subshell_injection", OnboardVPSStartRequest{Host: "$(whoami).example.com", Password: "p"}},
		{"backtick_injection", OnboardVPSStartRequest{Host: "`id`.example.com", Password: "p"}},
		{"pipe_injection", OnboardVPSStartRequest{Host: "1.2.3.4|cat /etc/passwd", Password: "p"}},
		{"invalid_port_high", OnboardVPSStartRequest{Host: "198.51.100.1", Port: 70000, Password: "p"}},
		{"invalid_port_neg", OnboardVPSStartRequest{Host: "198.51.100.1", Port: -1, Password: "p"}},
		{"invalid_user_shell", OnboardVPSStartRequest{Host: "198.51.100.1", Username: "root;id", Password: "p"}},
		{"invalid_user_dash", OnboardVPSStartRequest{Host: "198.51.100.1", Username: "-root", Password: "p"}},
		{"invalid_auth_type", OnboardVPSStartRequest{Host: "198.51.100.1", AuthType: "none", Password: "p"}},
		{"missing_password", OnboardVPSStartRequest{Host: "198.51.100.1", AuthType: "password"}},
		{"invalid_pem_key", OnboardVPSStartRequest{Host: "198.51.100.1", AuthType: "key", PrivateKey: "not-a-key"}},
		{"invalid_mode", OnboardVPSStartRequest{Host: "198.51.100.1", Password: "p", Mode: "all;id"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateVPSStartRequest(tc.req); err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}
}

func TestOnboardVPSWizard_SSHKeyAuthAndConcurrencyAndCancel(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519: %v", err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatalf("ssh pub: %v", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	pemStr := string(pem.EncodeToMemory(pemBlock))

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	sshSrv := startMockSSHServer(t, "ubuntu", "", sshPub, func(cmd string) (string, string, uint32) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return "", "", 0
	})
	defer close(release)

	licSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "license_state": "active", "license": map[string]any{"activated": true, "license_state": "active"}})
	}))
	defer licSrv.Close()

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: licSrv.URL, McpURL: licSrv.URL + "/mcp", Token: "tok"}, nil
		},
	})

	st1, already1, err := eng.Start(OnboardVPSStartRequest{
		Host:       sshSrv.host,
		Port:       sshSrv.port,
		Username:   "ubuntu",
		AuthType:   "key",
		PrivateKey: pemStr,
	})
	if err != nil || already1 || st1.State != vpsWizardStateRunning {
		t.Fatalf("first Start failed: st=%+v already=%v err=%v", st1, already1, err)
	}

	// Concurrency mutex: second Start must be rejected as alreadyRunning
	st2, already2, err2 := eng.Start(OnboardVPSStartRequest{
		Host:       sshSrv.host,
		Port:       sshSrv.port,
		Username:   "ubuntu",
		AuthType:   "key",
		PrivateKey: pemStr,
	})
	if err2 != nil || !already2 || st2.State != vpsWizardStateRunning {
		t.Fatalf("expected concurrent Start to report alreadyRunning, got st=%+v already=%v err=%v", st2, already2, err2)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatalf("mock SSH server did not receive command with key auth")
	}

	canceled := eng.Cancel()
	if canceled.State != vpsWizardStateIdle {
		t.Fatalf("expected idle after Cancel, got %+v", canceled)
	}
	raw, _ := json.Marshal(canceled)
	if strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatalf("private key leaked after cancel")
	}
}

func TestOnboardVPSHTTPHandlers_SameOriginAndStatus(t *testing.T) {
	wp := &WebPanelServer{
		port: 18618,
		url:  "http://127.0.0.1:18618",
	}

	// GET /api/onboard/vps/status -> 200 OK
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/vps/status", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	wp.handleOnboardVPSStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for status, got %d %s", rec.Code, rec.Body.String())
	}
	var st OnboardVPSStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.OK || st.State != vpsWizardStateIdle || st.TotalSteps != 4 {
		t.Fatalf("unexpected initial status: %+v", st)
	}

	// Cross-origin POST /api/onboard/vps/start must be rejected (403)
	badReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/vps/start", strings.NewReader(`{"host":"198.51.100.1","password":"abc"}`))
	badReq.RemoteAddr = "127.0.0.1:54321"
	badReq.Header.Set("Origin", "https://evil.example")
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	wp.handleOnboardVPSStart(badRec, badReq)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin start, got %d", badRec.Code)
	}

	// Same-origin POST with invalid host -> 400
	invReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/vps/start", strings.NewReader(`{"host":"1.2.3.4;id","password":"abc"}`))
	invReq.RemoteAddr = "127.0.0.1:54321"
	invReq.Header.Set("Origin", "http://127.0.0.1:18618")
	invReq.Header.Set("Sec-Fetch-Site", "same-origin")
	invReq.Header.Set("Content-Type", "application/json")
	invRec := httptest.NewRecorder()
	wp.handleOnboardVPSStart(invRec, invReq)
	if invRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for injection host, got %d %s", invRec.Code, invRec.Body.String())
	}
}

func TestOnboardVPSWizard_SecurityRegressions(t *testing.T) {
	// 1. Leading '-' slot_label must NOT be passed to setup.sh --egress-label
	params, err := validateVPSStartRequest(OnboardVPSStartRequest{
		Host:      "198.51.100.10",
		Password:  "Pass#1234",
		SlotLabel: "--retire-legacy-443",
	})
	if err != nil {
		t.Fatalf("validateVPSStartRequest failed: %v", err)
	}
	if strings.HasPrefix(params.SafeASCIILabel, "-") {
		t.Fatalf("SafeASCIILabel must not start with '-': got %q", params.SafeASCIILabel)
	}

	// 2. Sanitizer must redact Bearer, JSON secrets, quoted secrets, @-containing proxy URIs, and URL-encoded secrets
	rawPass := "P@ss#2026!$"
	sample := `Authorization: Bearer tok_live_998877 {"password":"JsonSecret99"} password="QuotedSecret88" https://u:p@ss@198.51.100.1:443 encoded=P%40ss%232026%21%24`
	redacted := sanitizeVPSText(sample, rawPass, "tok_live_998877")
	for _, leak := range []string{"tok_live_998877", "JsonSecret99", "QuotedSecret88", "p@ss@", "P%40ss%232026%21%24"} {
		if strings.Contains(redacted, leak) {
			t.Fatalf("sanitizer leaked %q in %q", leak, redacted)
		}
	}

	// 3. vpsLimitedBuffer concurrent Write + String safety
	lb := &vpsLimitedBuffer{max: 1024}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_, _ = lb.Write([]byte("chunk-data\n"))
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			_ = lb.String()
		}
	}()
	wg.Wait()
}

func TestOnboardVPSWizard_FloatDiskFreeGBAndErrorStatusOK(t *testing.T) {
	// 1. Real setup.sh --check-only outputs float disk_free_gb (e.g. 15.9)
	chkOut := "info line\n" +
		`JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"CRNV-20261222-FLT1","env_fingerprint":{"os":"ubuntu","virt":"kvm"},"error_code":"","error_detail":"","duration_sec":4,"public_ip":"203.0.113.10","country":"Japan","city":"Tokyo","asn":"AS2516","org":"KDDI","proxy":false,"hosting":false,"virt":"kvm","os":"Ubuntu 24.04","arch":"x86_64","ram_total_mb":2048,"ram_avail_mb":1536.5,"disk_free_gb":15.9,"port_443_free":true,"ai_endpoints":{"openai":{"http_code":401,"ip_ok":true},"anthropic":{"http_code":401,"ip_ok":true},"xai":{"http_code":401,"ip_ok":true}}}` + "\n"
	rep, ok, parseErr := parseSetupJSONReport(chkOut)
	if !ok || parseErr != nil {
		t.Fatalf("expected float disk_free_gb JSON_REPORT to parse cleanly, ok=%v err=%v", ok, parseErr)
	}
	if rep.DiskFreeGB != 15.9 || rep.RAMTotalMB != 2048 || rep.RAMAvailMB != 1536.5 || !rep.OK {
		t.Fatalf("unexpected parsed float fields: %+v", rep)
	}
	sum := buildVPSCheckSummary(rep)
	if sum.DiskFreeGB != 15.9 || sum.RAMTotalMB != 2048 {
		t.Fatalf("unexpected check summary: %+v", sum)
	}

	// 2. Real setup.sh --mode egress JSON_REPORT (including error_hint & null port on failure)
	depFailOut := `JSON_REPORT={"mode":"egress","ok":false,"diag_code":"CRNV-20261222-EGR1","env_fingerprint":{"os":"ubuntu"},"error_code":"ERR_EGRESS_HEALTH","error_detail":"egress-exit-1","error_hint":"443 端口被占用","duration_sec":12,"public_ip":"203.0.113.10","relay":null,"egress":{"ok":false,"port":null,"tls_pin_sha256":"","nginx":"inactive","squid":"active","no_407_ok":false,"auth_ok":false,"cred_file":"/etc/cairn-egress/import-uri.txt"},"log_file":"/tmp/cairn-setup-all.log"}` + "\n"
	depRep, depOK, depErr := parseSetupJSONReport(depFailOut)
	if !depOK || depErr != nil {
		t.Fatalf("expected egress failure JSON_REPORT with null port to parse cleanly, ok=%v err=%v", depOK, depErr)
	}
	if depRep.OK || depRep.ErrorCode != "ERR_EGRESS_HEALTH" || depRep.ErrorHint != "443 端口被占用" || depRep.Egress == nil || depRep.Egress.Port != 0 {
		t.Fatalf("unexpected parsed egress report: %+v", depRep)
	}

	// 3. Malformed JSON_REPORT returns sanitized parse error for diagnostics
	_, badOK, badErr := parseSetupJSONReport(`JSON_REPORT={"disk_free_gb":"not_a_number","password":"SecretLeak99"}`)
	if badOK || badErr == nil {
		t.Fatalf("expected parse error for malformed JSON_REPORT, ok=%v err=%v", badOK, badErr)
	}
	if strings.Contains(badErr.Error(), "SecretLeak99") {
		t.Fatalf("parse error leaked secret: %v", badErr)
	}

	// 4. failRun() must keep top-level status.OK == true while state == "error"
	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{}, fmt.Errorf("router not paired")
		},
	})
	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:     "203.0.113.10",
		Port:     22,
		Username: "root",
		AuthType: "password",
		Password: "TestPass#123",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	final := waitForVPSState(t, eng, vpsWizardStateError)
	if !final.OK || final.State != vpsWizardStateError {
		t.Fatalf("expected status.OK==true && state==error, got %+v", final)
	}

	// Verify GET /api/onboard/vps/status returns HTTP 200 with ok=true, state="error"
	wp := &WebPanelServer{port: 18618, url: "http://127.0.0.1:18618", vpsWizard: eng}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/vps/status", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	rec := httptest.NewRecorder()
	wp.handleOnboardVPSStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var httpSt OnboardVPSStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &httpSt); err != nil {
		t.Fatalf("decode http status: %v", err)
	}
	if !httpSt.OK || httpSt.State != vpsWizardStateError {
		t.Fatalf("expected HTTP status ok=true state=error, got %+v", httpSt)
	}
}

func TestOnboardVPSWizard_ConvertImportURIPreservesTLSPinAndStaticLabel(t *testing.T) {
	pin := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	payload := fmt.Sprintf(`{"v":1,"label":"US-Egress","protocol":"https","address":"198.51.100.77","port":443,"username":"u_pin","password":"PassPin#99","tls_pin_sha256":"%s"}`, pin)
	uri := "cairntransit://v1/" + base64.RawURLEncoding.EncodeToString([]byte(payload))

	line, pass, err := convertImportURIToProxyLine(uri, "")
	if err != nil {
		t.Fatalf("convertImportURIToProxyLine failed: %v", err)
	}
	if pass != "PassPin#99" {
		t.Fatalf("expected extracted password, got %q", pass)
	}
	u, err := url.Parse(line)
	if err != nil {
		t.Fatalf("parse returned proxy line: %v", err)
	}
	if got := u.Query().Get("tls_pin_sha256"); got != pin {
		t.Fatalf("expected tls_pin_sha256=%q, got %q (line=%q)", pin, got, line)
	}

	// Default label for empty SlotLabel should include "Static-VPS-" so router recognizes fixed dedicated egress
	params, err := validateVPSStartRequest(OnboardVPSStartRequest{
		Host:     "198.51.100.77",
		Port:     22,
		Username: "root",
		AuthType: "password",
		Password: "TestPass#123",
	})
	if err != nil {
		t.Fatalf("validateOnboardVPSRequest failed: %v", err)
	}
	if params.SlotLabel != "Static-VPS-198.51.100.77" {
		t.Fatalf("expected default SlotLabel Static-VPS-198.51.100.77, got %q", params.SlotLabel)
	}
}


