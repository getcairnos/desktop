package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func startMockIngressServer(t *testing.T, handler func(conn net.Conn, req *http.Request)) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock ingress: %v", err)
	}
	var wg sync.WaitGroup
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func(conn net.Conn) {
				defer wg.Done()
				br := bufio.NewReader(conn)
				req, err := http.ReadRequest(br)
				if err != nil {
					_ = conn.Close()
					return
				}
				handler(conn, req)
			}(c)
		}
	}()
	return ln.Addr().String(), func() {
		_ = ln.Close()
		wg.Wait()
	}
}

func TestRoamingIngressClientConnectContractAndTracking(t *testing.T) {
	var gotClientID, gotAppID, gotProto, gotToken, gotAuthority string
	addr, stop := startMockIngressServer(t, func(conn net.Conn, req *http.Request) {
		defer conn.Close()
		gotAuthority = req.Host
		gotClientID = req.Header.Get("X-Cairn-Client-ID")
		gotAppID = req.Header.Get("X-Cairn-App-ID")
		gotProto = req.Header.Get("X-Cairn-Proto")
		gotToken = req.Header.Get("X-Cairn-Token")
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		// Echo back payload
		_, _ = io.Copy(conn, conn)
	})
	defer stop()

	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	client := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: addr,
		ClientID:    "pc-dev-01",
		Token:       "tok-secret-123",
	}, engine)

	conn, err := client.DialTarget(context.Background(), "api.anthropic.com", 443, "claude_desktop", "tcp")
	if err != nil {
		t.Fatalf("DialTarget failed: %v", err)
	}
	if gotAuthority != "api.anthropic.com:443" || gotClientID != "pc-dev-01" || gotAppID != "claude_desktop" || gotProto != "tcp" || gotToken != "tok-secret-123" {
		t.Fatalf("unexpected CONNECT headers: host=%q cid=%q app=%q proto=%q tok=%q",
			gotAuthority, gotClientID, gotAppID, gotProto, gotToken)
	}
	if client.ActiveProtectedConnCount() != 1 {
		t.Fatalf("expected 1 tracked protected conn, got %d", client.ActiveProtectedConnCount())
	}

	_, _ = io.WriteString(conn, "ping-cairn")
	buf := make([]byte, 10)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("echo read failed: %v", err)
	}
	if string(buf) != "ping-cairn" {
		t.Fatalf("unexpected echo payload: %q", string(buf))
	}

	_ = conn.Close()
	if client.ActiveProtectedConnCount() != 0 {
		t.Fatalf("expected 0 tracked conns after Close, got %d", client.ActiveProtectedConnCount())
	}
}

func TestRoamingIngressClientSlotPinTrippedAndAuthRevokedResetExistingConns(t *testing.T) {
	var mode atomic.Int32 // 0 = ok, 1 = SLOT_PIN_TRIPPED, 2 = AUTH_REVOKED, 3 = SLOT_OFFLINE, 4 = CONN_LIMIT_EXCEEDED
	addr, stop := startMockIngressServer(t, func(conn net.Conn, req *http.Request) {
		defer conn.Close()
		switch mode.Load() {
		case 0:
			_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
			buf := make([]byte, 64)
			for {
				if _, err := conn.Read(buf); err != nil {
					return
				}
			}
		case 1:
			_, _ = io.WriteString(conn, "HTTP/1.1 503 Service Unavailable\r\nX-Cairn-Reason: SLOT_PIN_TRIPPED\r\nContent-Length: 10\r\n\r\npin_locked")
		case 2:
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nX-Cairn-Reason: AUTH_REVOKED\r\nContent-Length: 7\r\n\r\nrevoked")
		case 3:
			_, _ = io.WriteString(conn, "HTTP/1.1 503 Service Unavailable\r\nX-Cairn-Reason: SLOT_OFFLINE\r\nContent-Length: 7\r\n\r\noffline")
		case 4:
			_, _ = io.WriteString(conn, "HTTP/1.1 429 Too Many Requests\r\nX-Cairn-Reason: CONN_LIMIT_EXCEEDED\r\nContent-Length: 5\r\n\r\nlimit")
		}
	})
	defer stop()

	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	var trippedReasons []string
	var mu sync.Mutex
	client := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: addr,
		ClientID:    "pc-01",
		Token:       "tok-1",
	}, engine)
	client.SetCallbacks(func(reason string) {
		mu.Lock()
		trippedReasons = append(trippedReasons, reason)
		mu.Unlock()
	}, nil)

	// Open an existing long-lived protected connection first
	liveConn, err := client.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp")
	if err != nil {
		t.Fatalf("initial DialTarget failed: %v", err)
	}
	if client.ActiveProtectedConnCount() != 1 {
		t.Fatalf("expected 1 active conn, got %d", client.ActiveProtectedConnCount())
	}

	// Test SLOT_OFFLINE & CONN_LIMIT_EXCEEDED return structured errors without killing live connections
	mode.Store(3)
	_, err = client.DialTarget(context.Background(), "api.openai.com", 443, "chatgpt_desktop", "tcp")
	var ice *IngressConnectError
	if !errors.As(err, &ice) || ice.Reason != IngressReasonSlotOffline {
		t.Fatalf("expected SLOT_OFFLINE IngressConnectError, got %v", err)
	}
	mode.Store(4)
	_, err = client.DialTarget(context.Background(), "api.openai.com", 443, "chatgpt_desktop", "tcp")
	if !errors.As(err, &ice) || ice.Reason != IngressReasonConnLimitExceeded {
		t.Fatalf("expected CONN_LIMIT_EXCEEDED IngressConnectError, got %v", err)
	}

	// Now trigger SLOT_PIN_TRIPPED -> must enter ROAMING_FAIL_CLOSED and close liveConn immediately
	mode.Store(1)
	_, err = client.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp")
	if !errors.As(err, &ice) || ice.Reason != IngressReasonSlotPinTripped {
		t.Fatalf("expected SLOT_PIN_TRIPPED IngressConnectError, got %v", err)
	}
	st := engine.Status()
	if st.GuardState != GuardStateRoamingFailClosed || !st.SlotPinTripped {
		t.Fatalf("expected ROAMING_FAIL_CLOSED + SlotPinTripped=true, got state=%s pin=%v", st.GuardState, st.SlotPinTripped)
	}
	if client.ActiveProtectedConnCount() != 0 {
		t.Fatalf("expected all active protected conns to be closed on SLOT_PIN_TRIPPED, remaining=%d", client.ActiveProtectedConnCount())
	}
	// Verify liveConn is actually closed
	if _, wErr := liveConn.Write([]byte("x")); wErr == nil {
		t.Fatalf("expected liveConn write to fail after Fail-Closed reset")
	}

	// Now test AUTH_REVOKED
	engine.SetSlotPinTripped(false)
	engine.UpdateGuardState(GuardStateRoamingConnected)
	mode.Store(2)
	_, err = client.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp")
	if !errors.As(err, &ice) || ice.Reason != IngressReasonAuthRevoked {
		t.Fatalf("expected AUTH_REVOKED IngressConnectError, got %v", err)
	}
	if engine.Status().GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("expected ROAMING_FAIL_CLOSED on AUTH_REVOKED, got %s", engine.Status().GuardState)
	}
	// Subsequent DialTarget immediately fails fast with AUTH_REVOKED
	mode.Store(0)
	_, err = client.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp")
	if !errors.As(err, &ice) || ice.Reason != IngressReasonAuthRevoked {
		t.Fatalf("expected cached AUTH_REVOKED rejection, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(trippedReasons) < 2 || trippedReasons[0] != IngressReasonSlotPinTripped || trippedReasons[1] != IngressReasonAuthRevoked {
		t.Fatalf("unexpected Fail-Closed callback reasons: %v", trippedReasons)
	}
}

func TestRoamingIngressHeartbeat3sx2TimeoutAndRecovery(t *testing.T) {
	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	client := NewRoamingIngressClient(RoamingIngressConfig{IngressAddr: "127.0.0.1:1"}, engine)
	var failProbe atomic.Bool
	client.probeFn = func(ctx context.Context) error {
		if failProbe.Load() {
			return errors.New("timeout")
		}
		return nil
	}

	var failClosedCalled atomic.Int32
	var recoveredCalled atomic.Int32
	client.SetCallbacks(func(reason string) {
		if reason == IngressReasonHeartbeatTimeout {
			failClosedCalled.Add(1)
		}
	}, func() {
		recoveredCalled.Add(1)
	})

	// Track a dummy pipe connection to verify heartbeat Fail-Closed resets active protected connections
	c1, c2 := net.Pipe()
	defer c2.Close()
	client.TrackProtectedConn(c1)

	// 1st failure: should NOT trip Fail-Closed yet (3s x 2 policy)
	failProbe.Store(true)
	if ok := client.RunHeartbeatOnce(context.Background()); ok {
		t.Fatalf("expected 1st heartbeat to fail")
	}
	if engine.Status().GuardState != GuardStateRoamingConnected {
		t.Fatalf("1st failure must not trip Fail-Closed yet, state=%s", engine.Status().GuardState)
	}
	if client.ActiveProtectedConnCount() != 1 {
		t.Fatalf("1st failure must not reset active conns yet")
	}

	// 2nd consecutive failure: MUST immediately enter ROAMING_FAIL_CLOSED and reset active conns
	if ok := client.RunHeartbeatOnce(context.Background()); ok {
		t.Fatalf("expected 2nd heartbeat to fail")
	}
	if engine.Status().GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("2nd consecutive failure must enter ROAMING_FAIL_CLOSED, got %s", engine.Status().GuardState)
	}
	if client.ActiveProtectedConnCount() != 0 {
		t.Fatalf("2nd consecutive failure must reset active conns, remaining=%d", client.ActiveProtectedConnCount())
	}
	if failClosedCalled.Load() != 1 {
		t.Fatalf("expected onFailClosed callback once, got %d", failClosedCalled.Load())
	}

	// Heartbeat recovers -> transitions back to ROAMING_CONNECTED
	failProbe.Store(false)
	if ok := client.RunHeartbeatOnce(context.Background()); !ok {
		t.Fatalf("expected recovery heartbeat to succeed")
	}
	if engine.Status().GuardState != GuardStateRoamingConnected {
		t.Fatalf("expected recovery to ROAMING_CONNECTED, got %s", engine.Status().GuardState)
	}
	if recoveredCalled.Load() != 1 {
		t.Fatalf("expected onRecovered callback once, got %d", recoveredCalled.Load())
	}
}

func TestRoamingPolicySyncerETagCachePinTrippedAndAuthRevoked(t *testing.T) {
	var serverMode atomic.Int32 // 0 = v1 ok, 1 = v2 any_pin_tripped, 2 = 403 AUTH_REVOKED
	var gotIfNoneMatch string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/host/roaming-policy" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		gotIfNoneMatch = r.Header.Get("If-None-Match")
		mu.Unlock()

		switch serverMode.Load() {
		case 0:
			if r.Header.Get("If-None-Match") == `"pol-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"pol-v1"`)
			_ = json.NewEncoder(w).Encode(RoamingPolicyPayload{
				Version:       1,
				AnyPinTripped: false,
				EcosystemDomains: map[string][]string{
					"anthropic": {"claude.ai", "anthropic.com", "custom-ai.example.net"},
				},
				CustomProtectedExes: []string{"MyAIClient.exe"},
			})
		case 1:
			w.Header().Set("ETag", `"pol-v2"`)
			_ = json.NewEncoder(w).Encode(RoamingPolicyPayload{
				Version:       2,
				AnyPinTripped: true,
			})
		case 2:
			w.Header().Set("X-Cairn-Reason", IngressReasonAuthRevoked)
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprint(w, `{"error":"AUTH_REVOKED"}`)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "roaming_policy.json")
	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)
	ingress := NewRoamingIngressClient(RoamingIngressConfig{IngressAddr: "127.0.0.1:1"}, engine)
	syncer := NewRoamingPolicySyncer(cachePath, engine, ingress)

	// 1. Initial sync fetches policy v1, updates engine, and writes cache
	updated, err := syncer.SyncOnce(context.Background(), srv.URL, "tok-abc")
	if err != nil || !updated {
		t.Fatalf("SyncOnce v1 failed: updated=%v err=%v", updated, err)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected cache file to be persisted at %s: %v", cachePath, err)
	}
	if eco, ok := engine.MatchHighRiskEcosystemDomain("sub.custom-ai.example.net"); !ok || eco != "anthropic" {
		t.Fatalf("expected hot-updated ecosystem domain match, got eco=%q ok=%v", eco, ok)
	}
	if appID, _, ok := engine.MatchProtectedProcess("MyAIClient.exe", "", ""); !ok || !strings.Contains(appID, "myaiclient.exe") {
		t.Fatalf("expected custom protected exe match, got appID=%q ok=%v", appID, ok)
	}

	// 2. Second sync sends ETag and receives 304 Not Modified
	updated, err = syncer.SyncOnce(context.Background(), srv.URL, "tok-abc")
	if err != nil || updated {
		t.Fatalf("expected 304 Not Modified (updated=false, err=nil), got updated=%v err=%v", updated, err)
	}
	mu.Lock()
	inm := gotIfNoneMatch
	mu.Unlock()
	if inm != `"pol-v1"` {
		t.Fatalf("expected If-None-Match=\"pol-v1\", got %q", inm)
	}

	// 3. Policy update with any_pin_tripped=true immediately triggers Fail-Closed
	serverMode.Store(1)
	updated, err = syncer.SyncOnce(context.Background(), srv.URL, "tok-abc")
	if err != nil || !updated {
		t.Fatalf("SyncOnce v2 failed: updated=%v err=%v", updated, err)
	}
	if engine.Status().GuardState != GuardStateRoamingFailClosed || !engine.Status().SlotPinTripped {
		t.Fatalf("expected ROAMING_FAIL_CLOSED + SlotPinTripped on any_pin_tripped=true")
	}

	// 4. 403 AUTH_REVOKED triggers Fail-Closed and returns structured error
	engine.SetSlotPinTripped(false)
	engine.UpdateGuardState(GuardStateRoamingConnected)
	serverMode.Store(2)
	_, err = syncer.SyncOnce(context.Background(), srv.URL, "tok-abc")
	var ice *IngressConnectError
	if !errors.As(err, &ice) || ice.Reason != IngressReasonAuthRevoked {
		t.Fatalf("expected AUTH_REVOKED IngressConnectError on 403, got %v", err)
	}
	if engine.Status().GuardState != GuardStateRoamingFailClosed {
		t.Fatalf("expected ROAMING_FAIL_CLOSED on 403 AUTH_REVOKED, got %s", engine.Status().GuardState)
	}
}

func TestRoamingIngressClientHandshakeCapCRLFGuardAndPostHandshakeUnlimitedStream(t *testing.T) {
	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	// 1. CRLF / NUL header injection MUST be rejected before dialing
	clientBad := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: "127.0.0.1:1",
		ClientID:    "pc-01",
		Token:       "tok-ok",
	}, engine)
	if _, err := clientBad.DialTarget(context.Background(), "claude.ai\r\nX-Injected: 1", 443, "claude_desktop", "tcp"); err == nil {
		t.Fatalf("expected CRLF in targetHost to be rejected")
	}
	if _, err := clientBad.DialTarget(context.Background(), "claude.ai", 443, "app\nid", "tcp"); err == nil {
		t.Fatalf("expected LF in appID to be rejected")
	}
	if _, err := clientBad.DialTarget(context.Background(), "claude.ai", 443, "app", "tcp\x00"); err == nil {
		t.Fatalf("expected NUL in proto to be rejected")
	}
	clientBadToken := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: "127.0.0.1:1",
		ClientID:    "pc-01",
		Token:       "tok\r\nbad",
	}, engine)
	if _, err := clientBadToken.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp"); err == nil {
		t.Fatalf("expected CRLF in Token to be rejected")
	}

	// 2. Oversized CONNECT response header (> 16KB) MUST fail cleanly without OOM
	oomAddr, stopOOM := startMockIngressServer(t, func(conn net.Conn, req *http.Request) {
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n")
		pad := strings.Repeat("A", 1024)
		for i := 0; i < 24; i++ {
			_, _ = io.WriteString(conn, fmt.Sprintf("X-Pad-%d: %s\r\n", i, pad))
		}
		_, _ = io.WriteString(conn, "\r\n")
	})
	defer stopOOM()

	clientOOM := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: oomAddr,
		ClientID:    "pc-01",
		Token:       "tok-1",
	}, engine)
	if _, err := clientOOM.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp"); err == nil {
		t.Fatalf("expected >16KB CONNECT response header to be rejected")
	}

	// 3. Post-handshake stream must deliver pre-buffered bytes AND transfer >16KB (32KB) without LimitReader truncation
	streamPayload := strings.Repeat("CAIRN-STREAM-DATA-", 2000) // ~36KB > 16KB handshake cap
	streamAddr, stopStream := startMockIngressServer(t, func(conn net.Conn, req *http.Request) {
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"+streamPayload)
	})
	defer stopStream()

	clientStream := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: streamAddr,
		ClientID:    "pc-01",
		Token:       "tok-1",
	}, engine)
	conn, err := clientStream.DialTarget(context.Background(), "claude.ai", 443, "claude_desktop", "tcp")
	if err != nil {
		t.Fatalf("DialTarget stream failed: %v", err)
	}
	if unwrapTCPConn(conn) == nil {
		t.Fatalf("expected unwrapTCPConn to locate underlying *net.TCPConn")
	}
	got, err := io.ReadAll(conn)
	_ = conn.Close()
	if err != nil {
		t.Fatalf("ReadAll post-handshake stream failed: %v", err)
	}
	if string(got) != streamPayload {
		t.Fatalf("post-handshake stream mismatch: got %d bytes, want %d bytes", len(got), len(streamPayload))
	}
}

