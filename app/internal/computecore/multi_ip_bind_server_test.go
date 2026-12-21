package computecore

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func pickFreeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pickFreeLocalPort failed: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func sendRawRequest(t *testing.T, addr, rawReq string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s failed: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, rawReq); err != nil {
		t.Fatalf("write request failed: %v", err)
	}
	br := bufio.NewReader(conn)
	var sb strings.Builder
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			sb.WriteString(line)
			if line == "\r\n" {
				break
			}
		}
		if err != nil {
			break
		}
	}
	return sb.String()
}

func TestMultiIPBindManagerFailClosedStartup(t *testing.T) {
	port := pickFreeLocalPort(t)
	hostIPs := map[string]bool{"198.51.100.10": true}
	validRule := []MultiIPBindRule{
		{Name: "slot-1", ListenIP: "127.0.0.1", ListenPort: port, SourceIPv4: "198.51.100.10"},
	}

	// Empty or short AuthToken must be rejected.
	if _, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules:       validRule,
		AuthToken:   "",
		HostIPv4Set: hostIPs,
	}); err == nil {
		t.Fatal("expected empty AuthToken to fail")
	}
	if _, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules:       validRule,
		AuthToken:   "short-tok",
		HostIPv4Set: hostIPs,
	}); err == nil {
		t.Fatal("expected short AuthToken (<16) to fail")
	}

	// Wildcard 0.0.0.0 listen_ip must be rejected.
	if _, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules:       []MultiIPBindRule{{Name: "wild", ListenIP: "0.0.0.0", ListenPort: port, SourceIPv4: "198.51.100.10"}},
		AuthToken:   "strong-token-0123456789abcdef",
		HostIPv4Set: hostIPs,
	}); err == nil {
		t.Fatal("expected 0.0.0.0 listen_ip to be rejected")
	}

	// Public listen_ip must be rejected.
	if _, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules:       []MultiIPBindRule{{Name: "pub", ListenIP: "8.8.8.8", ListenPort: port, SourceIPv4: "198.51.100.10"}},
		AuthToken:   "strong-token-0123456789abcdef",
		HostIPv4Set: hostIPs,
	}); err == nil {
		t.Fatal("expected public listen_ip to be rejected")
	}

	// Unbound source_ipv4 must be rejected.
	if _, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules:       []MultiIPBindRule{{Name: "missing", ListenIP: "127.0.0.1", ListenPort: port, SourceIPv4: "198.51.100.99"}},
		AuthToken:   "strong-token-0123456789abcdef",
		HostIPv4Set: hostIPs,
	}); err == nil {
		t.Fatal("expected unbound source_ipv4 to be rejected")
	}
}

func TestMultiIPBindManagerAuthMethodAndSSRFGuards(t *testing.T) {
	port := pickFreeLocalPort(t)
	token := "cairn-multi-ip-secret-token-1234567890"
	hostIPs := map[string]bool{"198.51.100.10": true}

	mgr, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules: []MultiIPBindRule{
			{Name: "slot-a", ListenIP: "127.0.0.1", ListenPort: port, SourceIPv4: "198.51.100.10"},
		},
		AuthToken:   token,
		HostIPv4Set: hostIPs,
	})
	if err != nil {
		t.Fatalf("StartMultiIPBindManager failed: %v", err)
	}
	defer func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = mgr.Shutdown(shCtx)
	}()

	addr := fmt.Sprintf("127.0.0.1:%d", port)

	// 1. Non-CONNECT HTTP request must be rejected with 405.
	resp := sendRawRequest(t, addr, "GET http://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if !strings.Contains(resp, "405 Method Not Allowed") {
		t.Fatalf("expected 405 for GET, got: %q", resp)
	}

	// 2. Missing Proxy-Authorization must return 407 with Basic realm.
	resp = sendRawRequest(t, addr, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
	if !strings.Contains(resp, "407 Proxy Authentication Required") || !strings.Contains(resp, `Proxy-Authenticate: Basic realm="cairn-source-bind"`) {
		t.Fatalf("expected 407 with realm header, got: %q", resp)
	}

	// 3. Wrong Bearer token must return 407.
	resp = sendRawRequest(t, addr, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\nProxy-Authorization: Bearer wrong-token-000000000000\r\n\r\n")
	if !strings.Contains(resp, "407 Proxy Authentication Required") {
		t.Fatalf("expected 407 for wrong bearer token, got: %q", resp)
	}

	// 4. SSRF targets must all be rejected with 403 Forbidden.
	ssrfTargets := []string{
		"127.0.0.1:80",
		"[::1]:80",
		"169.254.169.254:80",
		"[fe80::1]:80",
		"10.0.0.1:443",
		"172.16.0.1:443",
		"192.168.1.1:443",
		"100.64.0.1:443",
		"0.0.0.0:80",
		"224.0.0.1:80",
	}
	for _, target := range ssrfTargets {
		req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Bearer %s\r\n\r\n", target, target, token)
		r := sendRawRequest(t, addr, req)
		if !strings.Contains(r, "403 Forbidden") {
			t.Fatalf("expected 403 Forbidden for SSRF target %s, got: %q", target, r)
		}
	}

	// 5. Summaries contain no secret and reflect active state.
	sums := mgr.Summaries()
	if len(sums) != 1 || !sums[0].Active || sums[0].Name != "slot-a" || sums[0].SourceIPv4 != "198.51.100.10" {
		t.Fatalf("unexpected summaries: %+v", sums)
	}
	rawJSON, _ := json.Marshal(sums)
	if strings.Contains(string(rawJSON), token) {
		t.Fatalf("summaries leaked auth token: %s", string(rawJSON))
	}
}

func TestMultiIPBindManagerConnectTunnelConcurrencyAndShutdown(t *testing.T) {
	// Start a local echo server. Prefer a real host IPv4 if available so we exercise real NewSourceBoundDialer.
	hostIPs := HostInterfaceIPv4Set()
	var sourceIP string
	for ip := range hostIPs {
		sourceIP = ip
		break
	}

	var (
		echoLn   net.Listener
		err      error
		dialHook func(sourceIPv4 string, timeout time.Duration) (*net.Dialer, error)
	)
	if sourceIP != "" {
		echoLn, err = net.Listen("tcp4", net.JoinHostPort(sourceIP, "0"))
	}
	if echoLn == nil || err != nil {
		// Fallback for isolated environments without non-loopback IPv4 interfaces.
		sourceIP = "198.51.100.10"
		hostIPs = map[string]bool{sourceIP: true}
		echoLn, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("start echo server failed: %v", err)
		}
		dialHook = func(_ string, timeout time.Duration) (*net.Dialer, error) {
			return &net.Dialer{Timeout: timeout}, nil
		}
	}
	defer echoLn.Close()

	// Echo server accepts connections and echoes back received bytes; also keeps idle connections open until closed.
	go func() {
		for {
			c, aErr := echoLn.Accept()
			if aErr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	proxyPort := pickFreeLocalPort(t)
	token := "cairn-multi-ip-tunnel-token-abcdef123456"
	mgr, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules: []MultiIPBindRule{
			{Name: "tunnel-1", ListenIP: "127.0.0.1", ListenPort: proxyPort, SourceIPv4: sourceIP},
		},
		AuthToken:                 token,
		HostIPv4Set:               hostIPs,
		MaxConcurrent:             1,
		HeaderTimeout:             5 * time.Second,
		DialTimeout:               5 * time.Second,
		allowPrivateTargetForTest: true,
		dialerOverrideForTest:     dialHook,
	})
	if err != nil {
		t.Fatalf("StartMultiIPBindManager failed: %v", err)
	}

	proxyAddr := fmt.Sprintf("127.0.0.1:%d", proxyPort)
	echoAddr := echoLn.Addr().String()

	// 1. Test Basic auth (password matches token) + bidirectional streaming.
	basicCred := base64.StdEncoding.EncodeToString([]byte("cairn:" + token))
	conn1, err := net.DialTimeout("tcp", proxyAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy failed: %v", err)
	}
	_, _ = fmt.Fprintf(conn1, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", echoAddr, echoAddr, basicCred)
	br1 := bufio.NewReader(conn1)
	statusLine, err := br1.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "200 Connection Established") {
		_ = conn1.Close()
		t.Fatalf("expected 200 Connection Established, got %q (err=%v)", statusLine, err)
	}
	// Drain blank line after headers.
	_, _ = br1.ReadString('\n')

	payload := "hello-cairn-source-bind\n"
	if _, err := io.WriteString(conn1, payload); err != nil {
		_ = conn1.Close()
		t.Fatalf("write through tunnel failed: %v", err)
	}
	echoed, err := br1.ReadString('\n')
	if err != nil || echoed != payload {
		_ = conn1.Close()
		t.Fatalf("echo mismatch: got %q (err=%v), want %q", echoed, err, payload)
	}

	// 2. While conn1 holds the single concurrency slot, a second CONNECT must get 503.
	resp2 := sendRawRequest(t, proxyAddr, fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Bearer %s\r\n\r\n", echoAddr, echoAddr, token))
	if !strings.Contains(resp2, "503 Service Unavailable") {
		_ = conn1.Close()
		t.Fatalf("expected 503 when concurrency limit reached, got: %q", resp2)
	}

	// 3. Shutdown must force-close the active hanging tunnel (conn1) and return cleanly.
	shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := mgr.Shutdown(shCtx); err != nil {
		_ = conn1.Close()
		t.Fatalf("Shutdown failed with active tunnel: %v", err)
	}
	_ = conn1.Close()

	// Summaries must now show Active == false.
	for _, s := range mgr.Summaries() {
		if s.Active {
			t.Fatalf("expected Active=false after Shutdown, got %+v", s)
		}
	}
}

func TestMultiIPBindManagerShutdownCancelsInFlightDial(t *testing.T) {
	proxyPort := pickFreeLocalPort(t)
	token := "cairn-multi-ip-cancel-token-1234567890"
	hostIPs := map[string]bool{"198.51.100.10": true}

	dialStarted := make(chan struct{})
	dialCanceled := make(chan struct{})
	slowResolver := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			select {
			case <-dialStarted:
			default:
				close(dialStarted)
			}
			<-ctx.Done()
			select {
			case <-dialCanceled:
			default:
				close(dialCanceled)
			}
			return nil, ctx.Err()
		},
	}

	mgr, err := StartMultiIPBindManager(MultiIPBindManagerOptions{
		Rules: []MultiIPBindRule{
			{Name: "cancel-test", ListenIP: "127.0.0.1", ListenPort: proxyPort, SourceIPv4: "198.51.100.10"},
		},
		AuthToken:   token,
		HostIPv4Set: hostIPs,
		DialTimeout: 10 * time.Second,
		Resolver:    slowResolver,
	})
	if err != nil {
		t.Fatalf("StartMultiIPBindManager failed: %v", err)
	}

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", proxyPort), 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy failed: %v", err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "CONNECT slow.example.invalid:443 HTTP/1.1\r\nHost: slow.example.invalid:443\r\nProxy-Authorization: Bearer %s\r\n\r\n", token)

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("expected slow resolver to start")
	}

	start := time.Now()
	shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := mgr.Shutdown(shCtx); err != nil {
		t.Fatalf("Shutdown failed during in-flight dial: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("expected Shutdown to cancel in-flight dial quickly, took %v", elapsed)
	}
	select {
	case <-dialCanceled:
	case <-time.After(time.Second):
		t.Fatal("expected in-flight dial context to be canceled by Shutdown")
	}
}
