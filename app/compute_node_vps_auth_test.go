package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cairnhelper/internal/computecore"
)

func TestComputeNodeVPSAuthCLIAndOAuthURLGuards(t *testing.T) {
	t.Run("strict CLI allowlist blocks injection", func(t *testing.T) {
		for _, okCLI := range []string{"claude", "codex", "gemini", " GEMINI ", "Claude"} {
			got, label, err := validateComputeAuthCLI(okCLI)
			if err != nil || got == "" || label == "" {
				t.Fatalf("expected %q to be allowed, got (%q, %q, %v)", okCLI, got, label, err)
			}
		}
		for _, badCLI := range []string{"", "bash", "claude;id", "gemini && rm -rf /", "$(whoami)", "codex\nid", "openai"} {
			if _, _, err := validateComputeAuthCLI(badCLI); err == nil {
				t.Fatalf("expected %q to be rejected", badCLI)
			}
			if _, err := buildComputeVPSAuthCommand("root", badCLI, 300); err == nil {
				t.Fatalf("expected buildComputeVPSAuthCommand(%q) to fail", badCLI)
			}
		}
		cmdRoot, err := buildComputeVPSAuthCommand("root", "gemini", 300)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, wantTok := range []string{
			`mktemp -d /tmp/cairn-oauth.XXXXXX`,
			`chmod 700 "$T"`,
			`"$T/xdg-open"`,
			`mv "%s/url.tmp" "%s/url"`,
			`GOOGLE_GENAI_USE_GCA=true GEMINI_CLI_TRUST_WORKSPACE=true DISPLAY=:99`,
			`PATH="$T:/usr/local/bin:/usr/bin:/bin:$PATH"`,
			`BROWSER="$T/xdg-open"`,
			`gemini --skip-trust -p hi`,
			`timeout -k 3 300`,
			`rm -rf "$T"`,
		} {
			if !strings.Contains(cmdRoot, wantTok) {
				t.Fatalf("root gemini auth command missing %q:\ngot: %s", wantTok, cmdRoot)
			}
		}
		if strings.Contains(cmdRoot, "sudo -n") {
			t.Fatalf("root gemini auth command must not invoke sudo: %s", cmdRoot)
		}
		cmdGeminiUser, err := buildComputeVPSAuthCommand("ubuntu", "gemini", 300)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(cmdGeminiUser, `sudo -n -H sh -c`) ||
			!strings.Contains(cmdGeminiUser, `HOME=/root`) ||
			!strings.Contains(cmdGeminiUser, `GEMINI_CLI_TRUST_WORKSPACE=true`) ||
			!strings.Contains(cmdGeminiUser, `gemini --skip-trust -p hi`) {
			t.Fatalf("unexpected non-root gemini auth command:\ngot: %s", cmdGeminiUser)
		}
		cmdUser, err := buildComputeVPSAuthCommand("ubuntu", "claude", 300)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(cmdUser, `sudo -n -H cairn-compute-agent auth 'claude' --bind 127.0.0.1 --timeout 300`) {
			t.Fatalf("unexpected non-root auth command: %s", cmdUser)
		}
	})

	t.Run("encoded redirect_uri port extraction and official OAuth URL extraction", func(t *testing.T) {
		line := `https://accounts.google.com/o/oauth2/v2/auth?client_id=681255809395.apps.googleusercontent.com&redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Foauth2callback&response_type=code&scope=openid`
		gotURL := extractOfficialOAuthURLFromLine(line)
		if gotURL != line {
			t.Fatalf("extractOfficialOAuthURLFromLine = %q, want %q", gotURL, line)
		}
		port, cbPath, ok := computecore.ExtractLoopbackCallbackPort(line)
		if !ok || port != 45678 || cbPath != "/oauth2callback" {
			t.Fatalf("ExtractLoopbackCallbackPort = (%d, %q, %v), want (45678, /oauth2callback, true)", port, cbPath, ok)
		}
		// Ensure non-official URL on same line is ignored while official Google URL is extracted
		mixed := `warn https://evil.example.com/phish then https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Foauth2callback`
		if got := extractOfficialOAuthURLFromLine(mixed); !strings.HasPrefix(got, "https://accounts.google.com/") {
			t.Fatalf("expected official Google URL from mixed line, got %q", got)
		}
	})

	t.Run("official OAuth URL allowlist rejects http, IP, SSRF, and lookalike domains", func(t *testing.T) {
		validURLs := []string{
			"https://accounts.google.com/o/oauth2/v2/auth?client_id=abc&redirect_uri=http%3A%2F%2Flocalhost%3A1455%2Fcallback",
			"https://claude.ai/oauth/authorize?client_id=123",
			"https://console.anthropic.com/oauth/authorize?state=xyz",
			"https://auth.openai.com/oauth/authorize?redirect_uri=http%3A%2F%2F127.0.0.1%3A1455%2Fauth%2Fcallback",
			"https://chatgpt.com/auth/login",
		}
		for _, u := range validURLs {
			got, err := validateOfficialOAuthURL(u)
			if err != nil || got != u {
				t.Fatalf("expected valid official URL %q, got (%q, %v)", u, got, err)
			}
		}

		rejectedURLs := []string{
			"",
			"http://accounts.google.com/o/oauth2/v2/auth",
			"javascript:alert(1)",
			"file:///etc/passwd",
			"https://evil.example.com/oauth/authorize",
			"https://accounts.google.com.evil.com/auth",
			"https://127.0.0.1:8080/admin",
			"https://169.254.169.254/latest/meta-data/",
			"https://10.0.0.1/oauth",
			"https://localhost/oauth",
			"https://router.local/oauth",
			"https://user:pass@accounts.google.com/oauth",
			"--proxy-server=http://evil.com",
			"https://accounts.google.com/auth\n--evil",
		}
		for _, u := range rejectedURLs {
			if got, err := validateOfficialOAuthURL(u); err == nil {
				t.Fatalf("expected URL %q to be rejected, but allowed %q", u, got)
			}
		}
	})
}

func TestVPSLoopbackCallbackTunnelLifecycle(t *testing.T) {
	// Start a fake remote echo server simulating the CLI callback server on VPS 127.0.0.1:<port>.
	remoteLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake remote failed: %v", err)
	}
	defer remoteLn.Close()
	remoteAddr := remoteLn.Addr().String()

	go func() {
		for {
			c, err := remoteLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	// Pick a free ephemeral local port in 1024..65535.
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port failed: %v", err)
	}
	port := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	var dialedAddr string
	var dialMu sync.Mutex
	tunnel, err := startVPSLoopbackCallbackTunnel(port, nil, func(network, addr string) (net.Conn, error) {
		dialMu.Lock()
		dialedAddr = addr
		dialMu.Unlock()
		return net.Dial("tcp", remoteAddr)
	})
	if err != nil {
		t.Fatalf("startVPSLoopbackCallbackTunnel failed: %v", err)
	}

	// Verify round-trip data flows through 127.0.0.1:<port> -> fake SSH dial -> remote server.
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		_ = tunnel.Close()
		t.Fatalf("dial tunnel failed: %v", err)
	}
	msg := "GET /callback?state=ok HTTP/1.1\r\n\r\n"
	if _, err := c.Write([]byte(msg)); err != nil {
		_ = c.Close()
		_ = tunnel.Close()
		t.Fatalf("write tunnel failed: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil {
		_ = c.Close()
		_ = tunnel.Close()
		t.Fatalf("read tunnel failed: %v", err)
	}
	_ = c.Close()
	if string(buf) != msg {
		_ = tunnel.Close()
		t.Fatalf("unexpected tunnel echo %q", string(buf))
	}

	dialMu.Lock()
	gotDialed := dialedAddr
	dialMu.Unlock()
	if gotDialed != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Fatalf("expected SSH dial target strictly 127.0.0.1:%d, got %q", port, gotDialed)
	}

	// Verify Close releases the port immediately.
	if err := tunnel.Close(); err != nil {
		t.Fatalf("tunnel Close failed: %v", err)
	}
	rebindLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("expected port %d to be released after tunnel.Close, got: %v", port, err)
	}
	_ = rebindLn.Close()
}

func TestVPSLoopbackCallbackTunnelIPv6Fallback(t *testing.T) {
	remoteLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake remote failed: %v", err)
	}
	defer remoteLn.Close()
	remoteAddr := remoteLn.Addr().String()

	go func() {
		for {
			c, err := remoteLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port failed: %v", err)
	}
	port := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	var dialedAddrs []string
	var dialMu sync.Mutex
	tunnel, err := startVPSLoopbackCallbackTunnel(port, nil, func(network, addr string) (net.Conn, error) {
		dialMu.Lock()
		dialedAddrs = append(dialedAddrs, addr)
		dialMu.Unlock()
		if strings.HasPrefix(addr, "127.0.0.1:") {
			return nil, errors.New("connection refused on IPv4 loopback")
		}
		if addr == fmt.Sprintf("[::1]:%d", port) {
			return net.Dial("tcp", remoteAddr)
		}
		return nil, fmt.Errorf("unexpected non-loopback target %q", addr)
	})
	if err != nil {
		t.Fatalf("startVPSLoopbackCallbackTunnel failed: %v", err)
	}
	defer tunnel.Close()

	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("dial tunnel failed: %v", err)
	}
	defer c.Close()
	msg := "PING-IPV6-FALLBACK"
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if string(buf) != msg {
		t.Fatalf("got %q, want %q", string(buf), msg)
	}

	dialMu.Lock()
	gotAddrs := append([]string(nil), dialedAddrs...)
	dialMu.Unlock()
	if len(gotAddrs) != 2 || gotAddrs[0] != fmt.Sprintf("127.0.0.1:%d", port) || gotAddrs[1] != fmt.Sprintf("[::1]:%d", port) {
		t.Fatalf("expected dial order [127.0.0.1:%d [::1]:%d], got %+v", port, port, gotAddrs)
	}
}

type fakeAuthInteractiveSession struct {
	mu          sync.Mutex
	stdinBuf    bytes.Buffer
	stdinCh     chan string
	releaseCh   chan error
	closed      atomic.Bool
	closeOnce   sync.Once
}

func newFakeAuthInteractiveSession() *fakeAuthInteractiveSession {
	return &fakeAuthInteractiveSession{
		stdinCh:   make(chan string, 4),
		releaseCh: make(chan error, 1),
	}
}

func (s *fakeAuthInteractiveSession) WriteStdin(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.stdinBuf.Write(p)
	select {
	case s.stdinCh <- string(p):
	default:
	}
	return n, err
}

func (s *fakeAuthInteractiveSession) CloseStdin() error { return nil }
func (s *fakeAuthInteractiveSession) Wait() error       { return <-s.releaseCh }
func (s *fakeAuthInteractiveSession) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		select {
		case s.releaseCh <- errors.New("closed"):
		default:
		}
	})
	return nil
}

type fakeAuthSSHRunner struct {
	mu          sync.Mutex
	runCommands []string
	startCmd    string
	sess        *fakeAuthInteractiveSession
	onStart     func(onLine func(string), sess *fakeAuthInteractiveSession)
	onRun       func(cmd string) (string, string, error)
	dialErr     error
	closed      atomic.Bool
}

func (r *fakeAuthSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	r.mu.Lock()
	r.runCommands = append(r.runCommands, cmd)
	fn := r.onRun
	r.mu.Unlock()
	if fn != nil {
		return fn(cmd)
	}
	return "", "", nil
}

func (r *fakeAuthSSHRunner) StartInteractive(ctx context.Context, cmd string, usePTY bool, onLine func(line string)) (vpsInteractiveSession, error) {
	r.mu.Lock()
	r.startCmd = cmd
	sess := r.sess
	if sess == nil {
		sess = newFakeAuthInteractiveSession()
		r.sess = sess
	}
	fn := r.onStart
	r.mu.Unlock()
	if fn != nil {
		go fn(onLine, sess)
	}
	return sess, nil
}

func (r *fakeAuthSSHRunner) DialTCP(network, addr string) (net.Conn, error) {
	if r.dialErr != nil {
		return nil, r.dialErr
	}
	return nil, errors.New("no remote")
}

func (r *fakeAuthSSHRunner) Close() error {
	r.closed.Store(true)
	return nil
}

func TestComputeNodeVPSAuthEndToEndFlowAndNoSecretLeak(t *testing.T) {
	const (
		secretPW   = "SuperSecretAuthPW#2026"
		secretCode = "4/0A-SECRET-OAUTH-CODE-9999"
	)

	// Prepare a free ephemeral port for the simulated loopback callback tunnel.
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port failed: %v", err)
	}
	cbPort := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	// Seed deploy engine's in-memory credential cache (simulating Step 1 deploy success).
	deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
	deployEng.storeAuthConnCache("198.51.100.77", 22, "root", []byte(secretPW))
	if !deployEng.HasCachedAuthConn() {
		t.Fatalf("expected cached auth conn to be present")
	}

	var routerRefreshed atomic.Bool
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-bus/status" {
			routerRefreshed.Store(true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nodes": []any{}})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	var openedURL string
	var openMu sync.Mutex
	var autoConfirmed atomic.Bool
	fakeRunner := &fakeAuthSSHRunner{
		onStart: func(onLine func(string), sess *fakeAuthInteractiveSession) {
			// Gemini CLI 0.74.1 prompts [Y/n] first; expect auto "y\n" written by engine!
			firstIn := <-sess.stdinCh
			if strings.TrimSpace(firstIn) != "y" {
				sess.releaseCh <- fmt.Errorf("expected auto y confirmation first, got %q", firstIn)
				return
			}
			autoConfirmed.Store(true)
			// Emit malicious non-official URL first (must be ignored!)
			onLine("ignore me: https://evil.example.com/phish")
			// Emit real official Google OAuth URL + localhost callback port + code prompt
			onLine(fmt.Sprintf("   https://accounts.google.com/o/oauth2/v2/auth?client_id=test&redirect_uri=http%%3A%%2F%%2Flocalhost%%3A%d%%2Foauth2callback", cbPort))
			onLine("Or paste the authorization code here:")
			// Wait for submitted code via stdin (SubmitCode must still work after auto "y\n")
			gotCode := <-sess.stdinCh
			if strings.TrimSpace(gotCode) == secretCode {
				onLine("[OK] gemini 无头授权流程已完成。")
				sess.releaseCh <- nil
			} else {
				sess.releaseCh <- errors.New("wrong code")
			}
		},
	}

	var dialedPWCopy []byte
	authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			dialedPWCopy = append([]byte(nil), password...)
			return fakeRunner, nil
		},
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: routerSrv.URL, Token: "tok_test"}, nil
		},
		openAuthURL: func(ctx context.Context, authURL string) (bool, string, string) {
			openMu.Lock()
			openedURL = authURL
			openMu.Unlock()
			return true, "AI 安全舱 · US", "已在 AI 安全舱「AI 安全舱 · US」打开官方授权页"
		},
		httpClient: routerSrv.Client(),
	})

	// Start auth WITHOUT passing password — must seamlessly reuse in-memory cache!
	st, already, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "gemini"})
	if err != nil || already {
		t.Fatalf("Start failed: st=%+v already=%v err=%v", st, already, err)
	}

	// Wait until waiting_browser + tunnel_active + needs_code_input
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur := authEng.Status()
		if cur.State == computeVPSAuthStateWaitingBrowser && cur.TunnelActive && cur.NeedsCodeInput && cur.OpenedInVault {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cur := authEng.Status()
	if cur.State != computeVPSAuthStateWaitingBrowser {
		t.Fatalf("expected waiting_browser, got %+v", cur)
	}
	if !cur.TunnelActive || cur.CallbackPort != cbPort {
		t.Fatalf("expected active tunnel on port %d, got active=%v port=%d", cbPort, cur.TunnelActive, cur.CallbackPort)
	}
	if !strings.HasPrefix(cur.AuthURL, "https://accounts.google.com/") {
		t.Fatalf("expected official Google OAuth URL, got %q", cur.AuthURL)
	}
	openMu.Lock()
	gotOpened := openedURL
	openMu.Unlock()
	if gotOpened != cur.AuthURL {
		t.Fatalf("expected openAuthURL to be called with %q, got %q", cur.AuthURL, gotOpened)
	}
	if string(dialedPWCopy) != secretPW {
		t.Fatalf("expected dialSSH to receive cached password")
	}

	// Submit authorization code
	if _, err := authEng.SubmitCode(secretCode); err != nil {
		t.Fatalf("SubmitCode failed: %v", err)
	}

	// Wait for completion
	deadline = time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if authEng.Status().State == computeVPSAuthStateDone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	finalSt := authEng.Status()
	if finalSt.State != computeVPSAuthStateDone || !finalSt.OK {
		t.Fatalf("expected done status, got %+v", finalSt)
	}
	if !strings.Contains(finalSt.Message, "Gemini CLI 已授权就绪") {
		t.Fatalf("unexpected done message: %q", finalSt.Message)
	}
	if len(finalSt.AuthorizedCLIs) != 1 || finalSt.AuthorizedCLIs[0] != "gemini" {
		t.Fatalf("expected authorized_clis=[gemini], got %+v", finalSt.AuthorizedCLIs)
	}
	if finalSt.TunnelActive {
		t.Fatalf("expected tunnel to be closed after completion")
	}
	if !routerRefreshed.Load() {
		t.Fatalf("expected router /api/ai-bus/status to be refreshed after reload")
	}

	// Verify reload command ran
	fakeRunner.mu.Lock()
	ranReload := false
	for _, c := range fakeRunner.runCommands {
		if strings.Contains(c, "systemctl reload cairn-compute-agent") {
			ranReload = true
		}
	}
	fakeRunner.mu.Unlock()
	if !ranReload {
		t.Fatalf("expected systemctl reload cairn-compute-agent to run, commands=%+v", fakeRunner.runCommands)
	}

	if !autoConfirmed.Load() {
		t.Fatalf("expected gemini auth pipeline to automatically write y\\n to stdin")
	}
	foundConnectedLog := false
	for _, l := range finalSt.Logs {
		if strings.Contains(l, "SSH 已连接，正在等待远端输出官方授权链接…") {
			foundConnectedLog = true
			break
		}
	}
	if !foundConnectedLog {
		t.Fatalf("expected SSH connected waiting log in finalSt.Logs, got %+v", finalSt.Logs)
	}

	// Verify zero secret leak in serialized status & logs!
	rawJSON, _ := json.Marshal(finalSt)
	jsonStr := string(rawJSON)
	if strings.Contains(jsonStr, secretPW) {
		t.Fatalf("SECURITY VIOLATION: SSH password leaked into auth status JSON!")
	}
	if strings.Contains(jsonStr, secretCode) {
		t.Fatalf("SECURITY VIOLATION: submitted OAuth code leaked into auth status JSON!")
	}
}

func TestComputeNodeVPSAuthCancelReleasesTunnelWithin2Seconds(t *testing.T) {
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port failed: %v", err)
	}
	cbPort := probeLn.Addr().(*net.TCPAddr).Port
	_ = probeLn.Close()

	deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
	deployEng.storeAuthConnCache("198.51.100.88", 22, "root", []byte("pw123"))

	fakeRunner := &fakeAuthSSHRunner{
		onStart: func(onLine func(string), sess *fakeAuthInteractiveSession) {
			onLine(fmt.Sprintf("https://claude.ai/oauth/authorize?redirect_uri=http%%3A%%2F%%2F127.0.0.1%%3A%d%%2Fcb", cbPort))
			// Block until closed by Cancel()
		},
	}

	authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return fakeRunner, nil
		},
		openAuthURL: func(ctx context.Context, authURL string) (bool, string, string) {
			return true, "AI 安全舱", "ok"
		},
	})

	if _, _, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "claude"}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if authEng.Status().TunnelActive {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !authEng.Status().TunnelActive {
		t.Fatalf("expected tunnel active before cancel")
	}

	t0 := time.Now()
	cancelSt := authEng.Cancel()
	elapsed := time.Since(t0)
	if elapsed > 2*time.Second {
		t.Fatalf("Cancel took %v (> 2s)", elapsed)
	}
	if cancelSt.State != computeVPSAuthStateError || cancelSt.ErrorCode != "CANCELLED" || cancelSt.TunnelActive {
		t.Fatalf("unexpected cancel status: %+v", cancelSt)
	}

	// Verify local callback port was freed immediately!
	rebindLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cbPort))
	if err != nil {
		t.Fatalf("expected callback port %d to be released after Cancel, got: %v", cbPort, err)
	}
	_ = rebindLn.Close()
}

type blockingCloseAuthSession struct {
	fakeAuthInteractiveSession
	unblockCh chan struct{}
}

func (s *blockingCloseAuthSession) Close() error {
	<-s.unblockCh
	return s.fakeAuthInteractiveSession.Close()
}

func TestComputeNodeVPSAuthCancelResponsivenessOnHungSSHAndFrontendHandling(t *testing.T) {
	// 1. Backend Cancel() must return promptly even when SSH session Close() is hung/blackholed.
	deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
	deployEng.storeAuthConnCache("198.51.100.99", 22, "root", []byte("pw123"))

	unblockCh := make(chan struct{})
	defer close(unblockCh)
	hungSess := &blockingCloseAuthSession{
		fakeAuthInteractiveSession: *newFakeAuthInteractiveSession(),
		unblockCh:                  unblockCh,
	}
	fakeRunner := &fakeAuthSSHRunner{}
	var runnerClosed atomic.Bool
	authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return &cancelTrackSSHRunner{
				fakeAuthSSHRunner: fakeRunner,
				sess:              hungSess,
				onClose:           func() { runnerClosed.Store(true) },
			}, nil
		},
	})

	if _, _, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "claude"}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		authEng.mu.Lock()
		hasSess := authEng.activeSess != nil
		authEng.mu.Unlock()
		if hasSess {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	t0 := time.Now()
	st := authEng.Cancel()
	elapsed := time.Since(t0)
	if elapsed > 1200*time.Millisecond {
		t.Fatalf("Cancel() blocked too long (%v) on hung SSH session", elapsed)
	}
	if st.State != computeVPSAuthStateError || st.ErrorCode != "CANCELLED" {
		t.Fatalf("expected error/CANCELLED immediately from Cancel(), got %+v", st)
	}
	// Wait briefly for the background runner.Close() fallback to fire.
	deadline = time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) && !runnerClosed.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if !runnerClosed.Load() {
		t.Fatalf("expected runner.Close() to be invoked when sess.Close() hangs")
	}

	// 2. Frontend cancel & status polling must NOT gate on res.ok (since cancelled/error statuses have ok:false).
	cancelBlockIdx := strings.Index(panelScriptHTML, "if ($('btnComputeVPSAuthCancel'))")
	if cancelBlockIdx < 0 {
		t.Fatalf("missing btnComputeVPSAuthCancel listener in panelScriptHTML")
	}
	cancelBlock := panelScriptHTML[cancelBlockIdx : cancelBlockIdx+900]
	if strings.Contains(cancelBlock, "res.ok && res.data") {
		t.Fatalf("btnComputeVPSAuthCancel handler must check res.data.state instead of res.ok (ok is false on cancel/error)")
	}
	if !strings.Contains(cancelBlock, "res.data && res.data.state") || !strings.Contains(cancelBlock, "refreshComputeVPSAuthStatus()") {
		t.Fatalf("btnComputeVPSAuthCancel handler must render res.data.state and refresh status")
	}
	refreshBlockIdx := strings.Index(panelScriptHTML, "async function refreshComputeVPSAuthStatus()")
	if refreshBlockIdx < 0 {
		t.Fatalf("missing refreshComputeVPSAuthStatus in panelScriptHTML")
	}
	refreshBlock := panelScriptHTML[refreshBlockIdx : refreshBlockIdx+350]
	if strings.Contains(refreshBlock, "res.ok && res.data") || !strings.Contains(refreshBlock, "res.data && res.data.state") {
		t.Fatalf("refreshComputeVPSAuthStatus must render res.data.state even when data.ok === false")
	}
}

type cancelTrackSSHRunner struct {
	*fakeAuthSSHRunner
	sess    vpsInteractiveSession
	onClose func()
}

func (r *cancelTrackSSHRunner) StartInteractive(ctx context.Context, cmd string, usePTY bool, onLine func(line string)) (vpsInteractiveSession, error) {
	return r.sess, nil
}

func (r *cancelTrackSSHRunner) Close() error {
	if r.onClose != nil {
		r.onClose()
	}
	return r.fakeAuthSSHRunner.Close()
}

func TestComputeNodeVPSAuthHTTPGuards(t *testing.T) {
	newTestServer := func(paired bool, role string) *WebPanelServer {
		app := &AppController{}
		if paired {
			app.creds = &PairingCache{
				McpToken: "tok_admin_123",
				Role:     role,
			}
		}
		wp := &WebPanelServer{
			app:  app,
			port: 19090,
		}
		return wp
	}

	postJSON := func(handler http.HandlerFunc, origin string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19090/api/compute-node/vps/auth/start", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Host = "127.0.0.1:19090"
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}

	// 1. Cross-origin CSRF rejected (403)
	wpAdmin := newTestServer(true, "admin")
	if rec := postJSON(wpAdmin.handleComputeNodeVPSAuthStart, "https://evil.example.com", `{"cli":"gemini"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin, got %d", rec.Code)
	}

	// 2. Unpaired rejected (401)
	wpUnpaired := newTestServer(false, "")
	if rec := postJSON(wpUnpaired.handleComputeNodeVPSAuthStart, "http://127.0.0.1:19090", `{"cli":"gemini"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unpaired, got %d", rec.Code)
	}

	// 3. Read-only member rejected (403)
	wpReadOnly := newTestServer(true, "member")
	if rec := postJSON(wpReadOnly.handleComputeNodeVPSAuthStart, "http://127.0.0.1:19090", `{"cli":"gemini"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for read-only member, got %d", rec.Code)
	}

	// 4. Invalid CLI rejected (400)
	if rec := postJSON(wpAdmin.handleComputeNodeVPSAuthStart, "http://127.0.0.1:19090", `{"cli":"bash;id"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cli, got %d", rec.Code)
	}
}

func TestVaultManagerOpenURLInPreferredVault(t *testing.T) {
	tmp := t.TempDir()
	vm := &VaultManager{
		storePath:       filepath.Join(tmp, "vaults.json"),
		profilesBaseDir: filepath.Join(tmp, "AIVaults"),
		running:         make(map[string]bool),
		platformOverride: "linux",
		findChromeFn:    func() string { return "/usr/bin/google-chrome" },
		collectConflictsFn: func() LocalOSConflictSnapshot {
			return LocalOSConflictSnapshot{}
		},
		fetchExitProfileFn: func(ctx context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK:     true,
				Paired: true,
				Profile: &ExitProfile{
					Ready:            true,
					Online:           true,
					FixedResidential: true,
					IANATimezone:     "America/Los_Angeles",
					CountryCode:      "US",
					ExitIP:           "198.51.100.10",
				},
			}
		},
		isChromeRunningFn: func(profileDir string) bool { return false },
	}

	// 1. No vaults created yet -> graceful fallback note
	opened, _, note := vm.OpenURLInPreferredVault(context.Background(), "https://accounts.google.com/o/oauth2/v2/auth")
	if opened || !strings.Contains(note, "尚未创建 AI 安全舱") {
		t.Fatalf("expected graceful fallback when no vault exists, got opened=%v note=%q", opened, note)
	}

	// 2. Create a vault and verify targetURL is passed to Chrome args
	var launchedArgs []string
	vm.launchChromeFn = func(chromePath string, args []string, extraEnv []string) (int, func() error, error) {
		launchedArgs = append([]string(nil), args...)
		return 12345, func() error { return nil }, nil
	}
	v, err := vm.CreateVault(context.Background(), VaultCreateReq{Name: "US-Work"})
	if err != nil {
		t.Fatalf("CreateVault failed: %v", err)
	}
	targetURL := "https://accounts.google.com/o/oauth2/v2/auth?client_id=123"
	opened, vName, _ := vm.OpenURLInPreferredVault(context.Background(), targetURL)
	if !opened || vName != v.Name {
		t.Fatalf("expected vault open success, got opened=%v vName=%q", opened, vName)
	}
	if len(launchedArgs) == 0 || launchedArgs[len(launchedArgs)-1] != targetURL {
		t.Fatalf("expected Chrome args to end with %q, got %+v", targetURL, launchedArgs)
	}

	// 3. Reject non-HTTPS or flag-like URL
	if _, err := validateSafeVaultLaunchURL("--evil-flag"); err == nil {
		t.Fatalf("expected flag-like URL to be rejected")
	}
	if _, err := validateSafeVaultLaunchURL("http://accounts.google.com"); err == nil {
		t.Fatalf("expected http:// URL to be rejected")
	}
}

func TestFrontendBackendVersionAutoReloadGuard(t *testing.T) {
	for _, needle := range []string{
		"function hasActiveLongRunningTask()",
		"function checkBackendVersionAutoReload(snap)",
		"window.location.reload()",
		"isOnboardWizardActive()",
		"isTFTPRecoveryActive()",
		"vpsOnboardState === 'running'",
		"computeVPSPollTimer",
		"isComputeVPSAuthActiveState",
	} {
		if !strings.Contains(panelScriptHTML, needle) {
			t.Fatalf("panelScriptHTML missing version auto-reload guard token %q", needle)
		}
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH")
	}
	reScript := regexp.MustCompile(`(?s)<script[^>]*>(.*)</script>`)
	m := reScript.FindStringSubmatch(panelScriptHTML)
	if len(m) < 2 {
		t.Fatalf("failed to extract <script> from panelScriptHTML")
	}
	// 1. Verify full <script> has zero syntax errors.
	checkCmd := exec.Command(nodePath, "-e", "new Function(require('fs').readFileSync(0, 'utf8'));")
	checkCmd.Stdin = strings.NewReader(m[1])
	if out, err := checkCmd.CombinedOutput(); err != nil {
		t.Fatalf("panelScriptHTML JS syntax check failed: %v\n%s", err, string(out))
	}

	// 2. Extract and run checkBackendVersionAutoReload + hasActiveLongRunningTask behavior in Node.
	startIdx := strings.Index(m[1], "var initialBackendVersionSig = '';")
	endIdx := strings.Index(m[1], "function renderStatus(snap)")
	if startIdx < 0 || endIdx <= startIdx {
		t.Fatalf("failed to locate version auto-reload guard block in panelScriptHTML")
	}
	guardSnippet := m[1][startIdx:endIdx]
	harness := `
var reloadCount = 0;
var window = { location: { reload: function () { reloadCount++; } } };
var state = { onboardBusy: false };
var tftpActive = false;
var onboardActive = false;
var vpsOnboardState = 'idle';
var bwState = { flashPollTimer: null, vpsPollTimer: null };
var computeVPSPollTimer = null;
var computeVPSAuthPollTimer = null;
var computeVPSAuthLastData = null;
function isOnboardWizardActive() { return onboardActive; }
function isTFTPRecoveryActive() { return tftpActive; }
function isComputeVPSAuthActiveState(st) { return st === 'starting' || st === 'waiting_browser' || st === 'reloading'; }
` + guardSnippet + `
checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1300)' });
if (reloadCount !== 0) throw new Error('initial status must not reload');

checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1300)' });
if (reloadCount !== 0) throw new Error('same version must not reload');

// Active TFTP task must block reload
tftpActive = true;
checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1400)' });
if (reloadCount !== 0) throw new Error('active TFTP must block reload');
tftpActive = false;

// Active compute VPS auth must block reload
computeVPSAuthLastData = { state: 'waiting_browser' };
checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1400)' });
if (reloadCount !== 0) throw new Error('active VPS auth must block reload');
computeVPSAuthLastData = { state: 'done' };

// Idle + version changed -> must reload exactly once
checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1400)' });
if (reloadCount !== 1) throw new Error('expected reloadCount=1 when idle and version changed, got ' + reloadCount);

// Repeated polls after reload triggered must not fire reload twice
checkBackendVersionAutoReload({ version_display: 'v1.14.8 (1224-1500)' });
if (reloadCount !== 1) throw new Error('expected reloadCount to stay 1, got ' + reloadCount);
`
	runCmd := exec.Command(nodePath, "-e", harness)
	if out, err := runCmd.CombinedOutput(); err != nil {
		t.Fatalf("version auto-reload guard behavioral test failed: %v\n%s", err, string(out))
	}
}

func TestComputeNodeVPSAuthVerifyCommandAndParser(t *testing.T) {
	cmdRoot, err := buildComputeVPSAuthVerifyCommand("root", "gemini", 45)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"export HOME=/root",
		"cairn-compute-agent doctor",
		"/root/.gemini/oauth_creds.json",
		"stat -c %Y",
		"-le 45",
		"CAIRN_CRED_FILE_OK=gemini",
	} {
		if !strings.Contains(cmdRoot, want) {
			t.Fatalf("verify cmd missing %q: %s", want, cmdRoot)
		}
	}
	if strings.Contains(cmdRoot, "sudo -n") {
		t.Fatalf("root verify cmd must not use sudo: %s", cmdRoot)
	}
	cmdUser, err := buildComputeVPSAuthVerifyCommand("ubuntu", "gemini", 45)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(cmdUser, "sudo -n -H sh -c") {
		t.Fatalf("non-root verify cmd must use sudo -n -H sh -c: %s", cmdUser)
	}
	if _, err := buildComputeVPSAuthVerifyCommand("root", "bash;id", 45); err == nil {
		t.Fatalf("expected invalid CLI to be rejected")
	}

	okOut := strings.Join([]string{
		"本地算力引擎探测:",
		"  - claude-cli     [未安装] auth_ready=false vision=true | 未检测到 Claude Code CLI",
		"  - gemini-cli     [就绪] auth_ready=true vision=true ver=0.74.1 | 官方 CLI 与登录凭证已就绪 (gemini)",
		"CAIRN_CRED_FILE_OK=gemini",
	}, "\n")
	if !parseComputeVPSAuthVerifyOutput("gemini", okOut) {
		t.Fatalf("expected valid gemini doctor + cred file output to pass")
	}
	// Missing cred file marker must fail even if doctor line says auth_ready=true
	noCredOut := "  - gemini-cli     [就绪] auth_ready=true vision=true ver=0.74.1 | ok\n"
	if parseComputeVPSAuthVerifyOutput("gemini", noCredOut) {
		t.Fatalf("expected missing CAIRN_CRED_FILE_OK marker to fail")
	}
	// auth_ready=false must fail even if cred file marker exists
	notReadyOut := "  - gemini-cli     [已安装(未登录)] auth_ready=false vision=true\nCAIRN_CRED_FILE_OK=gemini\n"
	if parseComputeVPSAuthVerifyOutput("gemini", notReadyOut) {
		t.Fatalf("expected auth_ready=false to fail")
	}
	// Another CLI ready must not satisfy gemini
	wrongCLIOut := "  - claude-cli     [就绪] auth_ready=true vision=true\nCAIRN_CRED_FILE_OK=gemini\n"
	if parseComputeVPSAuthVerifyOutput("gemini", wrongCLIOut) {
		t.Fatalf("expected claude-cli ready not to satisfy gemini")
	}

	// Reload command must self-heal legacy systemd unit missing Environment=HOME=/root
	reloadRoot := buildComputeVPSReloadCommand("root")
	for _, want := range []string{
		"/etc/systemd/system/cairn-compute-agent.service",
		`grep -Eq '^Environment="?HOME='`,
		"Environment=HOME=/root",
		"systemctl daemon-reload",
		"systemctl restart cairn-compute-agent",
		"systemctl reload cairn-compute-agent",
	} {
		if !strings.Contains(reloadRoot, want) {
			t.Fatalf("root reload cmd missing %q:\ngot: %s", want, reloadRoot)
		}
	}
	if strings.Contains(reloadRoot, "sudo -n") {
		t.Fatalf("root reload cmd must not use sudo: %s", reloadRoot)
	}
	reloadUser := buildComputeVPSReloadCommand("ubuntu")
	if !strings.Contains(reloadUser, "sudo -n -H sh -c") || !strings.Contains(reloadUser, "Environment=HOME=/root") {
		t.Fatalf("non-root reload cmd must wrap self-heal in sudo -n -H sh -c:\ngot: %s", reloadUser)
	}
}

func TestComputeNodeVPSAuthNonZeroExitPostVerifySucceedsAndReloads(t *testing.T) {
	deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
	deployEng.storeAuthConnCache("198.51.100.77", 22, "root", []byte("pw-postverify"))

	var routerRefreshed atomic.Bool
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-bus/status" {
			routerRefreshed.Store(true)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "nodes": []any{}})
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	fakeRunner := &fakeAuthSSHRunner{
		onStart: func(onLine func(string), sess *fakeAuthInteractiveSession) {
			<-sess.stdinCh // auto "y\n"
			onLine("https://accounts.google.com/o/oauth2/v2/auth?client_id=test&redirect_uri=http%3A%2F%2Flocalhost%3A45123%2Foauth2callback")
			onLine("This client is no longer supported for Gemini Code Assist for individuals")
			sess.releaseCh <- errors.New("Process exited with status 1")
		},
		onRun: func(cmd string) (string, string, error) {
			if strings.Contains(cmd, "cairn-compute-agent doctor") {
				return "  - gemini-cli     [就绪] auth_ready=true vision=true ver=0.74.1 | 官方 CLI 与登录凭证已就绪 (gemini)\nCAIRN_CRED_FILE_OK=gemini\n", "", nil
			}
			return "", "", nil
		},
	}

	authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return fakeRunner, nil
		},
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{BaseURL: routerSrv.URL, Token: "tok_test"}, nil
		},
		openAuthURL: func(ctx context.Context, authURL string) (bool, string, string) {
			return true, "AI 安全舱 · US", "已在 AI 安全舱打开"
		},
		httpClient: routerSrv.Client(),
	})

	if _, _, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "gemini"}); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		st := authEng.Status()
		if st.State == computeVPSAuthStateDone || st.State == computeVPSAuthStateError {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	finalSt := authEng.Status()
	if finalSt.State != computeVPSAuthStateDone || !finalSt.OK {
		t.Fatalf("expected post-verify to promote status to done, got %+v", finalSt)
	}
	if len(finalSt.AuthorizedCLIs) != 1 || finalSt.AuthorizedCLIs[0] != "gemini" {
		t.Fatalf("expected authorized_clis=[gemini], got %+v", finalSt.AuthorizedCLIs)
	}
	if !routerRefreshed.Load() {
		t.Fatalf("expected router /api/ai-bus/status to refresh after post-verify reload")
	}

	fakeRunner.mu.Lock()
	cmds := append([]string(nil), fakeRunner.runCommands...)
	fakeRunner.mu.Unlock()
	ranDoctor := false
	ranReload := false
	for _, c := range cmds {
		if strings.Contains(c, "cairn-compute-agent doctor") {
			ranDoctor = true
		}
		if strings.Contains(c, "systemctl reload cairn-compute-agent") {
			ranReload = true
		}
	}
	if !ranDoctor || !ranReload {
		t.Fatalf("expected both doctor verify and systemctl reload to run, got commands=%+v", cmds)
	}

	allLogs := strings.Join(finalSt.Logs, "\n")
	if !strings.Contains(allLogs, "auth_ready=true") {
		t.Fatalf("expected secondary verification log mentioning auth_ready=true, got:\n%s", allLogs)
	}
	if !strings.Contains(allLogs, "GOOGLE_CLOUD_PROJECT") {
		t.Fatalf("expected friendly GCA personal account hint in logs, got:\n%s", allLogs)
	}
}

func TestComputeNodeVPSAuthNonZeroExitPostVerifyFailsWhenNotReadyOrNoOAuth(t *testing.T) {
	t.Run("oauth captured but doctor still not ready -> fail without reload", func(t *testing.T) {
		deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
		deployEng.storeAuthConnCache("198.51.100.78", 22, "root", []byte("pw-fail1"))

		fakeRunner := &fakeAuthSSHRunner{
			onStart: func(onLine func(string), sess *fakeAuthInteractiveSession) {
				<-sess.stdinCh
				onLine("https://accounts.google.com/o/oauth2/v2/auth?client_id=test&redirect_uri=http%3A%2F%2Flocalhost%3A45124%2Foauth2callback")
				onLine("This client is no longer supported for Gemini Code Assist for individuals")
				sess.releaseCh <- errors.New("Process exited with status 1")
			},
			onRun: func(cmd string) (string, string, error) {
				if strings.Contains(cmd, "cairn-compute-agent doctor") {
					return "  - gemini-cli     [已安装(未登录)] auth_ready=false vision=true\n", "", nil
				}
				return "", "", nil
			},
		}

		authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return fakeRunner, nil
			},
			openAuthURL: func(ctx context.Context, authURL string) (bool, string, string) {
				return true, "AI 安全舱", "ok"
			},
		})

		if _, _, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "gemini"}); err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			st := authEng.Status()
			if st.State == computeVPSAuthStateError || st.State == computeVPSAuthStateDone {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		st := authEng.Status()
		if st.State != computeVPSAuthStateError || st.ErrorCode != "AUTH_FAILED" {
			t.Fatalf("expected AUTH_FAILED, got %+v", st)
		}
		if !strings.Contains(st.Message, "GCP 项目") {
			t.Fatalf("expected GCA personal account hint in error message, got %q", st.Message)
		}
		fakeRunner.mu.Lock()
		cmds := append([]string(nil), fakeRunner.runCommands...)
		fakeRunner.mu.Unlock()
		for _, c := range cmds {
			if strings.Contains(c, "systemctl reload") {
				t.Fatalf("must NOT run systemctl reload when post-verify fails, got commands=%+v", cmds)
			}
		}
	})

	t.Run("failed before any OAuth URL captured -> skip doctor verify and fail immediately", func(t *testing.T) {
		deployEng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{})
		deployEng.storeAuthConnCache("198.51.100.79", 22, "root", []byte("pw-fail2"))

		fakeRunner := &fakeAuthSSHRunner{
			onStart: func(onLine func(string), sess *fakeAuthInteractiveSession) {
				<-sess.stdinCh
				onLine("sh: gemini: command not found")
				sess.releaseCh <- errors.New("Process exited with status 127")
			},
			onRun: func(cmd string) (string, string, error) {
				// Even if doctor would have said ready (stale creds), it must NOT be called!
				return "  - gemini-cli     [就绪] auth_ready=true\nCAIRN_CRED_FILE_OK=gemini\n", "", nil
			},
		}

		authEng := newComputeNodeVPSAuthEngineWithDeps(deployEng, computeNodeVPSAuthDeps{
			dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
				return fakeRunner, nil
			},
		})

		if _, _, err := authEng.Start(ComputeNodeVPSAuthStartRequest{CLI: "gemini"}); err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			st := authEng.Status()
			if st.State == computeVPSAuthStateError || st.State == computeVPSAuthStateDone {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		st := authEng.Status()
		if st.State != computeVPSAuthStateError || st.ErrorCode != "AUTH_FAILED" {
			t.Fatalf("expected AUTH_FAILED when no OAuth URL was observed, got %+v", st)
		}
		fakeRunner.mu.Lock()
		cmds := append([]string(nil), fakeRunner.runCommands...)
		fakeRunner.mu.Unlock()
		if len(cmds) != 0 {
			t.Fatalf("expected zero Run() commands (no doctor, no reload) when OAuth was never triggered, got %+v", cmds)
		}
	})
}
