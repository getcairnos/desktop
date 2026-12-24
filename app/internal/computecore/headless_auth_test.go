package computecore

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestValidateHeadlessAuthTargetWhitelist(t *testing.T) {
	for _, valid := range []string{"claude", "CLAUDE", " gemini ", "Codex"} {
		got, err := ValidateHeadlessAuthTarget(valid)
		if err != nil {
			t.Fatalf("expected %q to be valid, got err: %v", valid, err)
		}
		if got != strings.ToLower(strings.TrimSpace(valid)) {
			t.Fatalf("unexpected normalized target: %q", got)
		}
	}

	for _, bad := range []string{
		"",
		"   ",
		"bash",
		"sh",
		"claude;id",
		"claude && whoami",
		"../claude",
		"/usr/bin/claude",
		"claude --version",
		"openai",
		"codebuddy",
	} {
		if _, err := ValidateHeadlessAuthTarget(bad); err == nil {
			t.Fatalf("expected invalid/injection target %q to be rejected", bad)
		}
	}
}

func TestExtractOAuthURLAndCallbackPort(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		wantURL  string
		wantPort int
		wantPath string
		wantOK   bool
	}{
		{
			name:     "ANSI colored claude URL with encoded redirect_uri",
			line:     "\x1b[32mOpen browser:\x1b[0m https://claude.ai/oauth/authorize?client_id=abc&redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Fcallback&state=xyz.",
			wantURL:  "https://claude.ai/oauth/authorize?client_id=abc&redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Fcallback&state=xyz",
			wantPort: 45678,
			wantPath: "/callback",
			wantOK:   true,
		},
		{
			name:     "Direct 127.0.0.1 callback listener line",
			line:     "Waiting for OAuth callback on http://127.0.0.1:1455/auth/callback)",
			wantURL:  "",
			wantPort: 1455,
			wantPath: "/auth/callback",
			wantOK:   true,
		},
		{
			name:     "Gemini encoded 127.0.0.1 redirect_uri",
			line:     "Please visit: https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=http%3a%2f%2f127.0.0.1%3a54321%2foauth2callback&scope=openid",
			wantURL:  "https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=http%3a%2f%2f127.0.0.1%3a54321%2foauth2callback&scope=openid",
			wantPort: 54321,
			wantPath: "/oauth2callback",
			wantOK:   true,
		},
		{
			name:     "Reject privileged port below 1024",
			line:     "Listening on http://127.0.0.1:80/callback",
			wantURL:  "",
			wantPort: 0,
			wantPath: "",
			wantOK:   false,
		},
		{
			name:     "Reject non-loopback redirect_uri",
			line:     "https://auth.openai.com/authorize?redirect_uri=https%3A%2F%2Fevil.example.com%3A8443%2Fcb",
			wantURL:  "https://auth.openai.com/authorize?redirect_uri=https%3A%2F%2Fevil.example.com%3A8443%2Fcb",
			wantPort: 0,
			wantPath: "",
			wantOK:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if gotURL := ExtractOAuthURL(tc.line); gotURL != tc.wantURL {
				t.Fatalf("ExtractOAuthURL = %q, want %q", gotURL, tc.wantURL)
			}
			port, path, ok := ExtractLoopbackCallbackPort(tc.line)
			if ok != tc.wantOK || port != tc.wantPort || (tc.wantOK && path != tc.wantPath) {
				t.Fatalf("ExtractLoopbackCallbackPort = (%d, %q, %v), want (%d, %q, %v)",
					port, path, ok, tc.wantPort, tc.wantPath, tc.wantOK)
			}
		})
	}
}

func TestLoopbackCallbackForwarderBindGuardAndAntiSSRF(t *testing.T) {
	for _, badBind := range []string{"0.0.0.0", "::", "[::]", "8.8.8.8", "1.1.1.1", "example.com"} {
		if _, err := StartLoopbackCallbackForwarder(badBind, 14550, 50*time.Millisecond, nil); err == nil {
			t.Fatalf("expected bind %q to be rejected", badBind)
		}
	}

	// Start a mock local CLI OAuth callback server on 127.0.0.1:<port>.
	var gotPath, gotQuery, gotHeader string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotHeader = r.Header.Get("X-Test-Trace")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OAuth Login Complete"))
	}))
	defer backend.Close()

	u, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatalf("parse backend url: %v", err)
	}
	targetPort, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse backend port: %v", err)
	}

	var forwardedPath string
	var mu sync.Mutex
	fw, err := StartLoopbackCallbackForwarder("127.0.0.1", targetPort, 80*time.Millisecond, func(method, path string, statusCode int) {
		mu.Lock()
		forwardedPath = path
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("StartLoopbackCallbackForwarder failed: %v", err)
	}
	defer fw.Close()

	// Verify anti-SSRF: CONNECT method rejected with 405.
	conn, err := net.DialTimeout("tcp", fw.ListenAddr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder: %v", err)
	}
	_, _ = fmt.Fprintf(conn, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	respLine, _ := bufio.NewReader(conn).ReadString('\n')
	_ = conn.Close()
	if !strings.Contains(respLine, "405") {
		t.Fatalf("expected CONNECT to be rejected with 405, got %q", respLine)
	}

	// Verify anti-SSRF: absolute-URI open proxy request rejected with 403.
	conn2, err := net.DialTimeout("tcp", fw.ListenAddr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial forwarder for absolute URI: %v", err)
	}
	_, _ = fmt.Fprintf(conn2, "GET http://example.com/secret HTTP/1.1\r\nHost: example.com\r\n\r\n")
	respLine2, _ := bufio.NewReader(conn2).ReadString('\n')
	_ = conn2.Close()
	if !strings.Contains(respLine2, "403") {
		t.Fatalf("expected absolute-URI proxy request to be rejected with 403, got %q", respLine2)
	}

	// Verify legitimate callback forwarding.
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/oauth/callback?code=secret-code-123&state=ok", fw.ListenAddr()), nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Test-Trace", "cairn-trace-1")
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("forward request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "OAuth Login Complete" {
		t.Fatalf("unexpected forwarded response: status=%d body=%q", resp.StatusCode, string(body))
	}
	if gotPath != "/oauth/callback" || gotQuery != "code=secret-code-123&state=ok" || gotHeader != "cairn-trace-1" {
		t.Fatalf("backend received mismatch: path=%q query=%q header=%q", gotPath, gotQuery, gotHeader)
	}

	select {
	case <-fw.CallbackDone():
	case <-time.After(2 * time.Second):
		t.Fatal("expected CallbackDone to close after grace delay")
	}

	mu.Lock()
	fp := forwardedPath
	mu.Unlock()
	if fp != "/oauth/callback" {
		t.Fatalf("expected onForward path /oauth/callback (without query), got %q", fp)
	}
}

// TestHeadlessAuthHelperProcess is invoked as a subprocess by TestRunHeadlessAuthEndToEnd and TestRunHeadlessAuthTimeout.
func TestHeadlessAuthHelperProcess(t *testing.T) {
	mode := os.Getenv("CAIRN_AUTH_HELPER_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "oauth_success":
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(2)
		}
		port := ln.Addr().(*net.TCPAddr).Port
		done := make(chan struct{})
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("OK"))
				close(done)
			}),
		}
		go func() { _ = srv.Serve(ln) }()
		fmt.Printf("\x1b[36mVisit:\x1b[0m https://claude.ai/oauth/authorize?redirect_uri=http%%3A%%2F%%2F127.0.0.1%%3A%d%%2Fcb\n", port)
		select {
		case <-done:
			time.Sleep(50 * time.Millisecond)
			_ = srv.Close()
			os.Exit(0)
		case <-time.After(5 * time.Second):
			_ = srv.Close()
			os.Exit(3)
		}
	case "hang":
		fmt.Println("https://claude.ai/oauth/authorize?client_id=test")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "gemini_echo_stdin_and_output":
		// Verify Gemini env vars are set properly and NO_BROWSER is absent.
		fmt.Printf("ENV_GCA=%s ENV_DISPLAY=%s ENV_BROWSER=%s ENV_NO_BROWSER=%s\n",
			os.Getenv("GOOGLE_GENAI_USE_GCA"),
			os.Getenv("DISPLAY"),
			os.Getenv("BROWSER"),
			os.Getenv("NO_BROWSER"),
		)
		fmt.Fprintln(os.Stderr, "STDERR_PASSTHROUGH_LINE: starting oauth check")
		fmt.Println("https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=http%3A%2F%2Flocalhost%3A45678%2Foauth2callback&response_type=code")
		fmt.Println("callback received: http://localhost:45678/oauth2callback?code=secret-should-redact")
		sc := bufio.NewScanner(os.Stdin)
		if sc.Scan() {
			fmt.Printf("STDIN_LINE_1=%s\n", sc.Text())
		}
		if os.Getenv("CAIRN_AUTH_EXPECT_ONE_LINE") == "1" {
			os.Exit(0)
		}
		if sc.Scan() {
			fmt.Printf("STDIN_LINE_2=%s\n", sc.Text())
		}
		os.Exit(0)
	}
}

func TestRunHeadlessAuthEndToEnd(t *testing.T) {
	var outBuf, errBuf bytes.Buffer
	var outMu sync.Mutex
	safeOut := &lockedBuffer{buf: &outBuf, mu: &outMu}

	doneCh := make(chan struct {
		res *HeadlessAuthResult
		err error
	}, 1)

	go func() {
		res, err := RunHeadlessAuth(context.Background(), HeadlessAuthOptions{
			Target:             "claude",
			BindIP:             "127.0.0.1",
			Timeout:            10 * time.Second,
			CallbackGraceDelay: 60 * time.Millisecond,
			PostCallbackWait:   2 * time.Second,
			HomeDir:            t.TempDir(),
			Stdout:             safeOut,
			Stderr:             &errBuf,
			BuildCommandFn: func(ctx context.Context, target string) (*exec.Cmd, error) {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHeadlessAuthHelperProcess")
				cmd.Env = append(os.Environ(), "CAIRN_AUTH_HELPER_MODE=oauth_success")
				return cmd, nil
			},
		})
		doneCh <- struct {
			res *HeadlessAuthResult
			err error
		}{res: res, err: err}
	}()

	// Wait until guidance prints the proxy listen address.
	var proxyAddr string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		outMu.Lock()
		s := outBuf.String()
		outMu.Unlock()
		if idx := strings.Index(s, "私网监听地址 : http://"); idx >= 0 {
			rest := s[idx+len("私网监听地址 : http://"):]
			if nl := strings.IndexByte(rest, '\n'); nl > 0 {
				proxyAddr = strings.TrimSpace(rest[:nl])
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if proxyAddr == "" {
		t.Fatalf("did not observe proxy listen address in stdout: %s (stderr: %s)", outBuf.String(), errBuf.String())
	}

	// Simulate user browser hitting the private callback forwarder with an OAuth code.
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Get("http://" + proxyAddr + "/cb?code=top-secret-oauth-code-999")
	if err != nil {
		t.Fatalf("callback GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 from callback forwarder, got %d", resp.StatusCode)
	}

	outcome := <-doneCh
	if outcome.err != nil {
		t.Fatalf("RunHeadlessAuth failed: %v", outcome.err)
	}
	if !outcome.res.CallbackForwarded || outcome.res.LocalCallbackPort < 1024 || outcome.res.ProxyListenPort < 1024 {
		t.Fatalf("unexpected HeadlessAuthResult: %+v", outcome.res)
	}
	if strings.Contains(outBuf.String(), "top-secret-oauth-code-999") {
		t.Fatalf("stdout leaked OAuth code query param: %s", outBuf.String())
	}
}

func TestRunHeadlessAuthTimeoutCleansUp(t *testing.T) {
	var outBuf, errBuf bytes.Buffer
	var callbackMu sync.Mutex
	var seenURLs []string
	_, err := RunHeadlessAuth(context.Background(), HeadlessAuthOptions{
		Target:  "codex",
		BindIP:  "127.0.0.1",
		Timeout: 350 * time.Millisecond,
		HomeDir: t.TempDir(),
		Stdout:  &outBuf,
		Stderr:  &errBuf,
		OnAuthURL: func(target, authURL string) {
			callbackMu.Lock()
			seenURLs = append(seenURLs, target+"|"+authURL)
			callbackMu.Unlock()
		},
		BuildCommandFn: func(ctx context.Context, target string) (*exec.Cmd, error) {
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHeadlessAuthHelperProcess")
			cmd.Env = append(os.Environ(), "CAIRN_AUTH_HELPER_MODE=hang")
			return cmd, nil
		},
	})
	if err == nil {
		t.Fatal("expected timeout error from RunHeadlessAuth")
	}
	callbackMu.Lock()
	gotSeen := append([]string(nil), seenURLs...)
	callbackMu.Unlock()
	if len(gotSeen) != 1 || gotSeen[0] != "codex|https://claude.ai/oauth/authorize?client_id=test" {
		t.Fatalf("expected OnAuthURL to fire once with intercepted URL, got: %+v", gotSeen)
	}
}

func TestRouterClientPendingOAuthAndNoSecretLeak(t *testing.T) {
	var lastBody string
	statusToReturn := http.StatusOK
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/compute-node/oauth-pending" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		lastBody = string(b)
		w.WriteHeader(statusToReturn)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	rc := NewRouterClient(ts.URL, "cairn-compute-agent/test")
	secretURL := "https://claude.ai/oauth/authorize?state=top-secret-state-7788&code_challenge=secret-pkce-9900"

	if err := rc.ReportPendingOAuth(context.Background(), "host-tok", "node-1", "claude", secretURL); err != nil {
		t.Fatalf("ReportPendingOAuth failed: %v", err)
	}
	if !strings.Contains(lastBody, `"clear":false`) || !strings.Contains(lastBody, `"engine":"claude"`) {
		t.Fatalf("unexpected ReportPendingOAuth payload: %s", lastBody)
	}

	if err := rc.ClearPendingOAuth(context.Background(), "host-tok", "node-1", "claude"); err != nil {
		t.Fatalf("ClearPendingOAuth failed: %v", err)
	}
	if !strings.Contains(lastBody, `"clear":true`) {
		t.Fatalf("unexpected ClearPendingOAuth payload: %s", lastBody)
	}

	// Ensure errors never leak authorize_url / state / code_challenge.
	statusToReturn = http.StatusInternalServerError
	err := rc.ReportPendingOAuth(context.Background(), "host-tok", "node-1", "claude", secretURL)
	if err == nil {
		t.Fatal("expected error on HTTP 500")
	}
	if strings.Contains(err.Error(), "top-secret-state-7788") || strings.Contains(err.Error(), "secret-pkce-9900") {
		t.Fatalf("ReportPendingOAuth error leaked authorize_url secrets: %v", err)
	}
}

type lockedBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func TestHeadlessAuthGeminiEnvStdinPassthroughAndLoopbackNoPortContention(t *testing.T) {
	t.Run("gemini env sets GCA/DISPLAY/BROWSER and strips NO_BROWSER", func(t *testing.T) {
		env := headlessAuthEnv([]string{"PATH=/usr/bin", "NO_BROWSER=1", "WAYLAND_DISPLAY=wayland-0", "DISPLAY="}, "gemini")
		m := make(map[string]string, len(env))
		for _, kv := range env {
			if idx := strings.IndexByte(kv, '='); idx >= 0 {
				m[kv[:idx]] = kv[idx+1:]
			}
		}
		if m["GOOGLE_GENAI_USE_GCA"] != "true" || m["DISPLAY"] != ":99" || m["BROWSER"] != "echo" {
			t.Fatalf("unexpected gemini env: %+v", m)
		}
		if _, hasNoBrowser := m["NO_BROWSER"]; hasNoBrowser {
			t.Fatalf("gemini env must NOT contain NO_BROWSER, got %+v", m)
		}
		if _, hasWayland := m["WAYLAND_DISPLAY"]; hasWayland {
			t.Fatalf("gemini env must NOT contain WAYLAND_DISPLAY, got %+v", m)
		}
	})

	t.Run("scanPipe forwards sanitized stdout/stderr and gemini pre-feeds y\\n before opts.Stdin", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		var ioMu sync.Mutex
		res, err := RunHeadlessAuth(context.Background(), HeadlessAuthOptions{
			Target:  "gemini",
			BindIP:  "127.0.0.1",
			Timeout: 10 * time.Second,
			HomeDir: t.TempDir(),
			Stdin:   strings.NewReader("extra-user-input\n"),
			Stdout:  &lockedBuffer{buf: &outBuf, mu: &ioMu},
			Stderr:  &lockedBuffer{buf: &errBuf, mu: &ioMu},
			BuildCommandFn: func(ctx context.Context, target string) (*exec.Cmd, error) {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHeadlessAuthHelperProcess")
				cmd.Env = append(os.Environ(), "CAIRN_AUTH_HELPER_MODE=gemini_echo_stdin_and_output", "NO_BROWSER=1")
				return cmd, nil
			},
		})
		if err != nil {
			t.Fatalf("RunHeadlessAuth(gemini) failed: %v (stdout=%s stderr=%s)", err, outBuf.String(), errBuf.String())
		}
		if res.LocalCallbackPort != 45678 {
			t.Fatalf("expected LocalCallbackPort=45678, got %+v", res)
		}
		outStr := outBuf.String()
		errStr := errBuf.String()
		if !strings.Contains(outStr, "ENV_GCA=true ENV_DISPLAY=:99 ENV_BROWSER=echo ENV_NO_BROWSER=") {
			t.Fatalf("unexpected gemini env in child stdout: %s", outStr)
		}
		if !strings.Contains(outStr, "STDIN_LINE_1=y") || !strings.Contains(outStr, "STDIN_LINE_2=extra-user-input") {
			t.Fatalf("expected auto y + Stdin passthrough, got stdout: %s", outStr)
		}
		if !strings.Contains(errStr, "STDERR_PASSTHROUGH_LINE: starting oauth check") {
			t.Fatalf("expected stderr to be forwarded without swallowing, got stderr: %s", errStr)
		}
		if strings.Contains(outStr, "secret-should-redact") {
			t.Fatalf("expected sensitive code query param to be redacted in forwarded stdout: %s", outStr)
		}
	})

	t.Run("gemini with non-EOF blocking Stdin does not hang cmd.Wait on child exit", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		defer pr.Close()

		var outBuf, errBuf bytes.Buffer
		var ioMu sync.Mutex
		doneCh := make(chan error, 1)
		go func() {
			_, runErr := RunHeadlessAuth(context.Background(), HeadlessAuthOptions{
				Target:  "gemini",
				BindIP:  "127.0.0.1",
				Timeout: 5 * time.Second,
				HomeDir: t.TempDir(),
				Stdin:   pr,
				Stdout:  &lockedBuffer{buf: &outBuf, mu: &ioMu},
				Stderr:  &lockedBuffer{buf: &errBuf, mu: &ioMu},
				BuildCommandFn: func(ctx context.Context, target string) (*exec.Cmd, error) {
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestHeadlessAuthHelperProcess")
					cmd.Env = append(os.Environ(), "CAIRN_AUTH_HELPER_MODE=gemini_echo_stdin_and_output", "CAIRN_AUTH_EXPECT_ONE_LINE=1")
					return cmd, nil
				},
			})
			doneCh <- runErr
		}()

		select {
		case runErr := <-doneCh:
			if runErr != nil {
				t.Fatalf("RunHeadlessAuth(gemini) with blocking Stdin failed: %v", runErr)
			}
			if !strings.Contains(outBuf.String(), "STDIN_LINE_1=y") {
				t.Fatalf("expected auto y\\n in stdout, got: %s", outBuf.String())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("RunHeadlessAuth(gemini) hung waiting on non-EOF Stdin after child exited")
		}
	})

	t.Run("bindIP 127.0.0.1 never contends for 127.0.0.1:<cbPort>", func(t *testing.T) {
		probeLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("probe port failed: %v", err)
		}
		freePort := probeLn.Addr().(*net.TCPAddr).Port
		_ = probeLn.Close()

		fw, err := StartLoopbackCallbackForwarder("127.0.0.1", freePort, 50*time.Millisecond, nil)
		if err != nil {
			t.Fatalf("StartLoopbackCallbackForwarder(127.0.0.1) failed: %v", err)
		}
		defer fw.Close()

		if fw.ListenPort() == freePort {
			t.Fatalf("LoopbackCallbackForwarder must not bind targetLocalPort %d on 127.0.0.1", freePort)
		}
		// Verify the child CLI can still bind 127.0.0.1:<freePort> without EADDRINUSE!
		cliLn, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", freePort))
		if err != nil {
			t.Fatalf("expected 127.0.0.1:%d to remain free for child CLI, got: %v", freePort, err)
		}
		_ = cliLn.Close()
	})
}
