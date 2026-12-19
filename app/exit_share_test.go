package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestExitShareProtocolEncodeParse(t *testing.T) {
	now := time.Unix(1797300000, 0)
	orig := ExitSharePayload{
		Version:       1,
		Type:          "exit_share",
		Scope:         "exit_only",
		Label:         "西安办公电脑",
		NetworkName:   "cairn-exit-abc123",
		NetworkSecret: "super-secret-hex-999",
		Peers:         []string{"wss://public.easytier.top:11012"},
		ExitSocksHost: "10.144.144.88",
		ExitSocksPort: 18790,
		ExitUser:      "cairn",
		ExitPass:      "high-entropy-pass-0123456789",
		ExpiresAt:     now.Add(2 * time.Hour).Unix(),
	}

	code, err := EncodeExitShareCode(orig)
	if err != nil {
		t.Fatalf("EncodeExitShareCode failed: %v", err)
	}
	if !strings.HasPrefix(code, "cairn-exit://v1.") {
		t.Fatalf("unexpected prefix: %s", code)
	}
	if strings.Contains(code, "=") {
		t.Fatalf("expected unpadded base64url, got: %s", code)
	}

	// Parse with accidental spaces/newlines from chat apps
	wrapped := "  " + code[:24] + "\n  " + code[24:] + "\r\n"
	parsed, err := ParseExitShareCode(wrapped, now)
	if err != nil {
		t.Fatalf("ParseExitShareCode failed: %v", err)
	}
	if parsed.Label != orig.Label || parsed.ExitSocksHost != orig.ExitSocksHost || parsed.ExitSocksPort != orig.ExitSocksPort || parsed.ExitPass != orig.ExitPass {
		t.Fatalf("parsed payload mismatch: %+v", parsed)
	}

	// Expired code must be rejected
	if _, err := ParseExitShareCode(code, now.Add(3*time.Hour)); err == nil {
		t.Fatalf("expected expired code to fail")
	}

	// Wrong scheme must be rejected
	if _, err := ParseExitShareCode("cairn-assist://v1.abc", now); err == nil {
		t.Fatalf("expected wrong scheme to fail")
	}

	// Offline QR SVG generation must succeed with valid SVG structure
	svg, err := GenerateQRCodeSVG(code)
	if err != nil {
		t.Fatalf("GenerateQRCodeSVG failed: %v", err)
	}
	if !strings.HasPrefix(svg, "<svg ") || !strings.Contains(svg, "<path ") || !strings.HasSuffix(svg, "</svg>") {
		t.Fatalf("unexpected QR SVG output: %s", svg[:minInt(120, len(svg))])
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestIsBlockedExitIP(t *testing.T) {
	blocked := []string{
		"10.0.0.1",
		"10.255.255.254",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.0.1",
		"192.168.101.1",
		"127.0.0.1",
		"127.0.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"100.127.255.254",
		"0.0.0.0",
		"224.0.0.1",
		"::1",
		"::",
		"fc00::1",
		"fd12:3456::1",
		"fe80::1",
		"::ffff:192.168.1.1",
		"::ffff:127.0.0.1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if !IsBlockedExitIP(ip) {
			t.Errorf("expected %s to be blocked", s)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"172.32.0.1",
		"100.128.0.1",
		"2606:4700:4700::1111",
	}
	for _, s := range allowed {
		ip := net.ParseIP(s)
		if IsBlockedExitIP(ip) {
			t.Errorf("expected public IP %s to be allowed", s)
		}
	}
}

func socks5Connect(t *testing.T, proxyAddr, user, pass string, atyp byte, dstAddr []byte, dstPort uint16) (net.Conn, byte, error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	if err != nil {
		return nil, 0, err
	}
	// Greeting: offer user/pass (0x02)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	var mResp [2]byte
	if _, err := io.ReadFull(conn, mResp[:]); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	if mResp[0] != 0x05 || mResp[1] != 0x02 {
		_ = conn.Close()
		return nil, 0xFF, nil
	}
	// Auth
	auth := append([]byte{0x01, byte(len(user))}, []byte(user)...)
	auth = append(auth, byte(len(pass)))
	auth = append(auth, []byte(pass)...)
	if _, err := conn.Write(auth); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	var aResp [2]byte
	if _, err := io.ReadFull(conn, aResp[:]); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	if aResp[1] != 0x00 {
		_ = conn.Close()
		return nil, 0xFE, nil // sentinel for auth rejected
	}
	// Request
	req := []byte{0x05, 0x01, 0x00, atyp}
	if atyp == 0x03 {
		req = append(req, byte(len(dstAddr)))
	}
	req = append(req, dstAddr...)
	var pBuf [2]byte
	binary.BigEndian.PutUint16(pBuf[:], dstPort)
	req = append(req, pBuf[:]...)
	if _, err := conn.Write(req); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	var rResp [10]byte
	if _, err := io.ReadFull(conn, rResp[:]); err != nil {
		_ = conn.Close()
		return nil, 0, err
	}
	return conn, rResp[1], nil
}

func TestExitShareServerAuthPrivateBlockAndShutdown(t *testing.T) {
	// Local echo server acting as a simulated public upstream via custom dialFn
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo: %v", err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()

	gov := NewExitBandwidthGovernor(ExitShareStartConfig{
		Mode:           ExitShareModeManual,
		ManualUpMbps:   100,
		ManualDownMbps: 100,
		DailyQuotaGB:   20,
		MaxConns:       16,
	}, nil)
	srv := NewExitShareServer("127.0.0.1:0", "cairn", "secret123", 16, gov)
	srv.resolveIPFn = func(ctx context.Context, host string) ([]net.IP, error) {
		switch host {
		case "lan.internal":
			return []net.IP{net.ParseIP("192.168.101.1")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		default:
			return nil, net.UnknownNetworkError("not found")
		}
	}
	srv.dialFn = func(ctx context.Context, network, addr string) (net.Conn, error) {
		// Redirect validated public IP to our local echo server
		return net.DialTimeout("tcp", echoLn.Addr().String(), 2*time.Second)
	}

	proxyAddr, err := srv.Start()
	if err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer srv.Stop()

	// 1. Wrong password must be rejected
	if _, rep, err := socks5Connect(t, proxyAddr, "cairn", "wrong", 0x01, net.ParseIP("1.1.1.1").To4(), 80); err != nil || rep != 0xFE {
		t.Fatalf("expected auth reject (0xFE), got rep=0x%x err=%v", rep, err)
	}

	// 2. Private IPv4 literal must be blocked with 0x02
	c1, rep, err := socks5Connect(t, proxyAddr, "cairn", "secret123", 0x01, net.ParseIP("192.168.101.1").To4(), 80)
	if err != nil {
		t.Fatalf("socks5Connect private ip err: %v", err)
	}
	_ = c1.Close()
	if rep != 0x02 {
		t.Fatalf("expected private IPv4 reply 0x02, got 0x%x", rep)
	}

	// 3. Loopback IPv6 ::1 must be blocked with 0x02
	c2, rep, err := socks5Connect(t, proxyAddr, "cairn", "secret123", 0x04, net.ParseIP("::1").To16(), 80)
	if err != nil {
		t.Fatalf("socks5Connect ::1 err: %v", err)
	}
	_ = c2.Close()
	if rep != 0x02 {
		t.Fatalf("expected ::1 reply 0x02, got 0x%x", rep)
	}

	// 4. Domain resolving to private IP must be blocked with 0x02
	c3, rep, err := socks5Connect(t, proxyAddr, "cairn", "secret123", 0x03, []byte("lan.internal"), 80)
	if err != nil {
		t.Fatalf("socks5Connect lan.internal err: %v", err)
	}
	_ = c3.Close()
	if rep != 0x02 {
		t.Fatalf("expected lan.internal reply 0x02, got 0x%x", rep)
	}
	if srv.BlockedPrivateHits() < 3 {
		t.Fatalf("expected >=3 blocked hits, got %d", srv.BlockedPrivateHits())
	}

	// 5. Public domain succeeds and echoes data cleanly
	cPub, rep, err := socks5Connect(t, proxyAddr, "cairn", "secret123", 0x03, []byte("public.example"), 443)
	if err != nil || rep != 0x00 {
		t.Fatalf("expected public.example success, got rep=0x%x err=%v", rep, err)
	}
	payload := []byte("hello cairn exit share!")
	if _, err := cPub.Write(payload); err != nil {
		t.Fatalf("write payload: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(cPub, got); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo mismatch: got %q", string(got))
	}

	// 6. Graceful Stop() must immediately close active connection and listener
	srv.Stop()
	_ = cPub.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	var tmp [1]byte
	if _, err := cPub.Read(tmp[:]); err == nil {
		t.Fatalf("expected active connection to be closed after Stop()")
	}
	_ = cPub.Close()
}

func TestExitTokenBucketAndPCDNBackoffQuota(t *testing.T) {
	// 1. Token bucket rate check (1 Mbps = 125 KB/s; burst min 32 KB; 64 KB should take ~250ms)
	b := NewExitTokenBucket(1.0, nil)
	start := time.Now()
	if err := b.WaitN(context.Background(), 64*1024); err != nil {
		t.Fatalf("WaitN failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("expected token bucket throttling (>=150ms), elapsed=%v", elapsed)
	}

	// 2. Smart governor: base_up=50 -> min(50*0.65, 30) = 30 Mbps
	curTime := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	gov := NewExitBandwidthGovernor(ExitShareStartConfig{
		Mode:         ExitShareModeSmart,
		BaseUpMbps:   50,
		DailyQuotaGB: 20,
	}, func() time.Time { return curTime })

	snap := gov.Snapshot()
	if snap.EffectiveUpMbps != 30.0 {
		t.Fatalf("expected smart cap 30.0 Mbps, got %.1f", snap.EffectiveUpMbps)
	}

	// 3. Continuous high load for 15 minutes -> 50% backoff (15.0 Mbps)
	gov.ObserveUploadRateMbps(curTime, 25.0)
	curTime = curTime.Add(15*time.Minute + time.Second)
	gov.ObserveUploadRateMbps(curTime, 25.0)
	snap = gov.Snapshot()
	if !snap.BackoffActive || snap.EffectiveUpMbps != 15.0 {
		t.Fatalf("expected 50%% PCDN backoff (15.0 Mbps), got backoff=%v up=%.1f", snap.BackoffActive, snap.EffectiveUpMbps)
	}

	// 4. Exceeding 20 GB daily upload quota -> 2.0 Mbps floor
	gov.RecordUpload(20 * 1024 * 1024 * 1024)
	snap = gov.Snapshot()
	if !snap.QuotaExceeded || snap.EffectiveUpMbps != DefaultExitShareQuotaFloorMbps {
		t.Fatalf("expected quota exceeded floor %.1f Mbps, got exceeded=%v up=%.1f", DefaultExitShareQuotaFloorMbps, snap.QuotaExceeded, snap.EffectiveUpMbps)
	}

	// 5. Next calendar day resets quota and backoff
	curTime = curTime.Add(24 * time.Hour)
	snap = gov.Snapshot()
	if snap.QuotaExceeded || snap.BackoffActive || snap.EffectiveUpMbps != 30.0 {
		t.Fatalf("expected next-day reset to 30.0 Mbps, got %+v", snap)
	}
}

func TestExitShareClientArgsAndLifecycle(t *testing.T) {
	now := time.Unix(1797300000, 0)
	payload := ExitSharePayload{
		Version:       1,
		Type:          "exit_share",
		Scope:         "exit_only",
		Label:         "海外亲友节点",
		NetworkName:   "cairn-exit-overseas",
		NetworkSecret: "very-secret-token",
		Peers:         []string{"wss://public.easytier.top:11012"},
		ExitSocksHost: "10.144.144.66",
		ExitSocksPort: 18790,
		ExitUser:      "cairn",
		ExitPass:      "pass-xyz-987",
		ExpiresAt:     now.Add(1 * time.Hour).Unix(),
	}
	code, err := EncodeExitShareCode(payload)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	cli := NewExitShareClient()
	cli.nowFn = func() time.Time { return now }
	cli.findBinaryFn = func() string { return "C:\\fake\\easytier-core.exe" }
	portSeq := []int{21890, 21891}
	portIdx := 0
	cli.pickPortFn = func() (int, error) {
		p := portSeq[portIdx]
		portIdx++
		return p, nil
	}
	var capturedArgs []string
	var capturedEnv []string
	cli.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		capturedArgs = append([]string(nil), args...)
		capturedEnv = append([]string(nil), extraEnv...)
		return nil, newLimitedBuffer(1024), nil
	}
	cli.probePortFn = func(ctx context.Context, localPort int) bool { return localPort == 21890 }
	cli.probeInterval = 20 * time.Millisecond

	st, err := cli.Connect(code)
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if st.State != ExitClientStateConnecting && st.State != ExitClientStateConnected {
		t.Fatalf("unexpected state: %s", st.State)
	}

	// Verify isolated --no-tun args & secret never in CLI args
	joined := strings.Join(capturedArgs, " ")
	if !strings.Contains(joined, "--no-tun") ||
		!strings.Contains(joined, "--rpc-portal 127.0.0.1:21891") ||
		!strings.Contains(joined, "--port-forward tcp://127.0.0.1:21890/10.144.144.66:18790") {
		t.Fatalf("unexpected easytier args: %s", joined)
	}
	if strings.Contains(joined, payload.NetworkSecret) {
		t.Fatalf("network secret must NOT appear in CLI args")
	}
	if !strings.Contains(strings.Join(capturedEnv, ";"), "ET_NETWORK_SECRET="+payload.NetworkSecret) {
		t.Fatalf("expected ET_NETWORK_SECRET in env")
	}

	// Wait for probe to mark connected
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		st = cli.Status()
		if st.State == ExitClientStateConnected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st.State != ExitClientStateConnected {
		t.Fatalf("expected connected state, got %+v", st)
	}
	wantURL := "socks5://cairn:pass-xyz-987@127.0.0.1:21890"
	if st.LocalSocksURL != wantURL {
		t.Fatalf("expected %s, got %s", wantURL, st.LocalSocksURL)
	}

	// Disconnect wipes state
	st = cli.Disconnect()
	if st.State != ExitClientStateIdle || st.LocalSocksURL != "" {
		t.Fatalf("expected clean idle state after Disconnect, got %+v", st)
	}
}

func TestUniversalCodeRoutingThreeProtocols(t *testing.T) {
	if DetectUniversalCodeType("cairn-roam://abc") != "roam" {
		t.Fatalf("expected roam")
	}
	if DetectUniversalCodeType("cairn-assist://v1.abc") != "assist" {
		t.Fatalf("expected assist")
	}
	if DetectUniversalCodeType("cairn-exit://v1.abc") != "exit" {
		t.Fatalf("expected exit")
	}
	if DetectUniversalCodeType("https://example.com") != "" {
		t.Fatalf("expected empty for unknown scheme")
	}

	tmpDir := t.TempDir()
	app := NewAppController("127.0.0.1", 80)
	app.cachePath = tmpDir + "\\pairing.json"
	app.settingsPath = tmpDir + "\\helper_settings.json"
	app.roaming.cachePath = tmpDir + "\\roaming_profile.json"
	defer app.Shutdown()

	// Hook exitShare client & remoteAssist so we can test dispatch cleanly without real easytier binary
	now := time.Now()
	app.exitShare.client.findBinaryFn = func() string { return "C:\\fake\\easytier-core.exe" }
	app.exitShare.client.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(512), nil
	}
	app.exitShare.client.probePortFn = func(ctx context.Context, localPort int) bool { return true }
	app.exitShare.client.probeInterval = 20 * time.Millisecond

	app.remoteAssist.findBinaryFn = func() string { return "C:\\fake\\easytier-core.exe" }
	app.remoteAssist.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(512), nil
	}
	app.remoteAssist.probeSessionFn = func(ctx context.Context, localPort int) bool { return false }
	app.remoteAssist.openBrowserFn = func(string) {}

	// 1. Dispatch cairn-exit://
	exitCode, _ := EncodeExitShareCode(ExitSharePayload{
		Version:       1,
		Type:          "exit_share",
		Label:         "测试节点",
		NetworkName:   "cairn-exit-t1",
		NetworkSecret: "sec1",
		Peers:         []string{"wss://public.easytier.top:11012"},
		ExitSocksHost: "10.144.144.22",
		ExitSocksPort: 18790,
		ExitUser:      "cairn",
		ExitPass:      "p1",
		ExpiresAt:     now.Add(1 * time.Hour).Unix(),
	})
	resExit := app.ApplyUniversalCode(context.Background(), exitCode)
	if !resExit.OK || resExit.CodeType != "exit" || resExit.ExitClientStatus == nil {
		t.Fatalf("expected exit dispatch success, got %+v", resExit)
	}

	// 2. Dispatch cairn-assist://
	assistRaw, _ := json.Marshal(RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		NetworkName:   "assist-n1",
		NetworkSecret: "assist-s1",
		Peers:         []string{"tcp://public.easytier.top:11010"},
		RouterLANIP:   "192.168.101.1",
		RouterPort:    80,
		RouterName:    "同事路由器",
		AssistToken:   "tok-123",
		ExpiresAt:     now.Add(30 * time.Minute).Unix(),
	})
	assistCode := RemoteAssistScheme + RemoteAssistVersionPrefix + base64.RawURLEncoding.EncodeToString(assistRaw)
	resAssist := app.ApplyUniversalCode(context.Background(), assistCode)
	if !resAssist.OK || resAssist.CodeType != "assist" || resAssist.AssistStatus == nil {
		t.Fatalf("expected assist dispatch success, got %+v", resAssist)
	}

	// 3. Dispatch cairn-roam:// (invalid payload still routes to "roam" branch and returns CodeType="roam")
	resRoam := app.ApplyUniversalCode(context.Background(), "cairn-roam://not-valid-base64!!!")
	if resRoam.OK || resRoam.CodeType != "roam" {
		t.Fatalf("expected roam dispatch routing with validation error, got %+v", resRoam)
	}

	// 4. Verify HTTP handler POST /api/universal-code/apply
	wp := &WebPanelServer{app: app}
	req := httptest.NewRequest(http.MethodPost, "/api/universal-code/apply", strings.NewReader(`{"code":"invalid://123"}`))
	rec := httptest.NewRecorder()
	wp.handleUniversalCodeApply(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown scheme, got %d", rec.Code)
	}
}

func TestParseEasyTierLinkQuality(t *testing.T) {
	p2pLog := "2026-12-16 INFO easytier: hole_punch success peer=10.144.144.1 lat_ms=18.4ms\n"
	mode, lat := parseEasyTierLinkQuality(p2pLog)
	if mode != "p2p" || lat != 18 {
		t.Fatalf("expected (p2p, 18), got (%q, %d)", mode, lat)
	}

	relayLog := "2026-12-16 INFO easytier: route via relay peer=public.easytier.top rtt=62ms\n"
	mode, lat = parseEasyTierLinkQuality(relayLog)
	if mode != "relay" || lat != 62 {
		t.Fatalf("expected (relay, 62), got (%q, %d)", mode, lat)
	}

	emptyMode, emptyLat := parseEasyTierLinkQuality("just started listening on 127.0.0.1")
	if emptyMode != "" || emptyLat != 0 {
		t.Fatalf("expected graceful empty fallback, got (%q, %d)", emptyMode, emptyLat)
	}
}
