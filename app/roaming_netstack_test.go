package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// buildClientTestStack creates a second in-memory gVisor stack simulating the Windows host TCP/IP stack
// wired back-to-back with RoamingNetstack.Endpoint() via a virtual L3 wire.
func buildClientTestStack(t *testing.T, clientIP string, serverEP *channel.Endpoint) (*stack.Stack, func()) {
	t.Helper()
	cs := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	clientEP := channel.New(512, 1500, "")
	if err := cs.CreateNIC(1, clientEP); err != nil {
		t.Fatalf("client CreateNIC: %v", err)
	}
	ip4 := netip.MustParseAddr(clientIP).As4()
	if err := cs.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: netip.PrefixFrom(netip.AddrFrom4(ip4), 32),
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("client AddProtocolAddress: %v", err)
	}
	cs.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
	})

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	// Client -> Server wire
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			pb := clientEP.ReadContext(ctx)
			if pb == nil {
				return
			}
			view := pb.ToView()
			in := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithView(view)})
			serverEP.InjectInbound(header.IPv4ProtocolNumber, in)
			in.DecRef()
			pb.DecRef()
		}
	}()
	// Server -> Client wire
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			pb := serverEP.ReadContext(ctx)
			if pb == nil {
				return
			}
			view := pb.ToView()
			in := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithView(view)})
			clientEP.InjectInbound(header.IPv4ProtocolNumber, in)
			in.DecRef()
			pb.DecRef()
		}
	}()

	return cs, func() {
		cancel()
		clientEP.Close()
		cs.Close()
		wg.Wait()
	}
}

func TestRoamingNetstackEndToEndRoutingFailClosedRSTAndReset(t *testing.T) {
	// 1. Setup engine + DB-IP CIDR file loading (IP Geolocation by DB-IP)
	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	dbipFile := filepath.Join(t.TempDir(), "dbip-cn.txt")
	if err := os.WriteFile(dbipFile, []byte("# IP Geolocation by DB-IP\n223.5.5.0/24\n114.114.114.0/24\n"), 0600); err != nil {
		t.Fatalf("write dbip file: %v", err)
	}
	loaded, err := engine.LoadDomesticCIDRsFromFile(dbipFile)
	if err != nil || loaded != 2 {
		t.Fatalf("LoadDomesticCIDRsFromFile = (%d, %v), want (2, nil)", loaded, err)
	}
	if engine.Status().GeoIPAttribution != DBIPAttribution {
		t.Fatalf("missing DB-IP attribution")
	}

	// 2. Setup FakeIPPool + DNSProxy + SocketOwnerCache
	pool := NewFakeIPPool(256, 5*time.Minute)
	claudeFakeIP, err := pool.Allocate("claude.ai")
	if err != nil {
		t.Fatalf("pool.Allocate: %v", err)
	}
	dnsProxy := NewRoamingDNSProxy(pool, engine, "127.0.0.1:1", 0, nil)

	ownerCache := NewSocketOwnerCache(engine, 50*time.Millisecond)
	ownerCache.fetchFn = func() map[socketOwnerKey]SocketOwnerInfo {
		return map[socketOwnerKey]SocketOwnerInfo{
			{proto: "tcp", srcIP: "198.18.0.5", srcPort: 45001}: {
				PID:     4242,
				ExeName: "Claude.exe",
				ExePath: `C:\Users\test\AppData\Local\AnthropicClaude\Claude.exe`,
				AppID:   "claude_desktop",
			},
		}
	}

	// 3. Mock Home Router Roaming Ingress (echoes "INGRESS:<host>:<app>")
	var ingressHits atomic.Int32
	ingressAddr, stopIngress := startMockIngressServer(t, func(conn net.Conn, req *http.Request) {
		defer conn.Close()
		ingressHits.Add(1)
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		_, _ = io.WriteString(conn, "INGRESS:"+req.Host+":"+req.Header.Get("X-Cairn-App-ID"))
		// Keep open until client or reset closes it
		buf := make([]byte, 64)
		for {
			if _, err := conn.Read(buf); err != nil {
				return
			}
		}
	})
	defer stopIngress()

	ingressClient := NewRoamingIngressClient(RoamingIngressConfig{
		IngressAddr: ingressAddr,
		ClientID:    "pc-test",
		Token:       "tok-test",
	}, engine)

	// 4. Mock Direct Local TCP echo server (for L2 domestic CIDR traffic)
	var directHits atomic.Int32
	directLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen direct mock: %v", err)
	}
	defer directLn.Close()
	go func() {
		for {
			c, err := directLn.Accept()
			if err != nil {
				return
			}
			directHits.Add(1)
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.WriteString(conn, "DIRECT-LOCAL-OK")
			}(c)
		}
	}()

	// 5. Build RoamingNetstack + wired client gVisor stack
	ns, err := NewRoamingNetstack(RoamingNetstackConfig{
		Engine:       engine,
		FakeIPPool:   pool,
		DNSProxy:     dnsProxy,
		SocketOwners: ownerCache,
		Ingress:      ingressClient,
		DirectDialer: func(ctx context.Context, network, address string) (net.Conn, error) {
			// Redirect any direct dial in test to local mock echo server
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp4", directLn.Addr().String())
		},
	})
	if err != nil {
		t.Fatalf("NewRoamingNetstack: %v", err)
	}
	defer ns.Close()

	clientStack, stopClient := buildClientTestStack(t, "198.18.0.5", ns.Endpoint())
	defer stopClient()

	// --- Case A: ROAMING_FAIL_CLOSED -> L1 claude.ai FakeIP MUST receive immediate TCP RST ---
	engine.UpdateGuardState(GuardStateRoamingFailClosed)
	{
		dst := tcpip.FullAddress{
			NIC:  1,
			Addr: tcpip.AddrFrom4(claudeFakeIP.As4()),
			Port: 443,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, dialErr := gonet.DialContextTCP(ctx, clientStack, dst, ipv4.ProtocolNumber)
		cancel()
		if dialErr == nil {
			t.Fatalf("expected TCP RST / dial failure in ROAMING_FAIL_CLOSED, got nil")
		}
		if ingressHits.Load() != 0 || directHits.Load() != 0 {
			t.Fatalf("Fail-Closed must not touch ingress (%d) or direct (%d)", ingressHits.Load(), directHits.Load())
		}
		if engine.Status().FailClosedBlockedCount == 0 {
			t.Fatalf("expected FailClosedBlockedCount > 0 after RST block")
		}
	}

	// --- Case B: ROAMING_CONNECTED -> L1 claude.ai FakeIP routes through RoamingIngressClient ---
	engine.UpdateGuardState(GuardStateRoamingConnected)
	{
		dst := tcpip.FullAddress{
			NIC:  1,
			Addr: tcpip.AddrFrom4(claudeFakeIP.As4()),
			Port: 443,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		conn, dialErr := gonet.DialContextTCP(ctx, clientStack, dst, ipv4.ProtocolNumber)
		cancel()
		if dialErr != nil {
			t.Fatalf("DialContextTCP to claude.ai FakeIP failed: %v", dialErr)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 128)
		n, rErr := conn.Read(buf)
		if rErr != nil {
			t.Fatalf("read from ingress tunnel failed: %v", rErr)
		}
		got := string(buf[:n])
		if !strings.HasPrefix(got, "INGRESS:claude.ai:443:") {
			t.Fatalf("expected INGRESS:claude.ai:443:..., got %q", got)
		}
		if directHits.Load() != 0 {
			t.Fatalf("L1 traffic must never hit direct dialer")
		}

		// Verify ResetProtectedConnections immediately tears down the live connection
		resetCnt := ns.ResetProtectedConnections()
		if resetCnt == 0 {
			t.Fatalf("expected ResetProtectedConnections to close active protected conn")
		}
		_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
		_, afterResetErr := conn.Read(buf)
		if afterResetErr == nil {
			t.Fatalf("expected read error/EOF after ResetProtectedConnections")
		}
		_ = conn.Close()
	}

	// --- Case C: ROAMING_CONNECTED -> L2 DB-IP Domestic IP routes through DirectDialer ---
	{
		dst := tcpip.FullAddress{
			NIC:  1,
			Addr: tcpip.AddrFrom4([4]byte{223, 5, 5, 5}),
			Port: 443,
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		conn, dialErr := gonet.DialContextTCP(ctx, clientStack, dst, ipv4.ProtocolNumber)
		cancel()
		if dialErr != nil {
			t.Fatalf("DialContextTCP to L2 domestic IP failed: %v", dialErr)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		data, _ := io.ReadAll(conn)
		_ = conn.Close()
		if string(data) != "DIRECT-LOCAL-OK" {
			t.Fatalf("expected DIRECT-LOCAL-OK for L2 domestic IP, got %q", string(data))
		}
		if directHits.Load() != 1 {
			t.Fatalf("expected 1 direct hit, got %d", directHits.Load())
		}
	}

	// --- Case D: UDP DNS query to 198.18.0.2:53 intercepted by netstack -> RoamingDNSProxy ---
	{
		dnsDst := &tcpip.FullAddress{
			NIC:  1,
			Addr: tcpip.AddrFrom4([4]byte{198, 18, 0, 2}),
			Port: 53,
		}
		udpConn, uErr := gonet.DialUDP(clientStack, nil, dnsDst, ipv4.ProtocolNumber)
		if uErr != nil {
			t.Fatalf("DialUDP DNS failed: %v", uErr)
		}
		defer udpConn.Close()
		_ = udpConn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := udpConn.Write(BuildTestDNSQuery(0xABCD, "api.openai.com", dnsTypeA)); err != nil {
			t.Fatalf("write UDP DNS query: %v", err)
		}
		respBuf := make([]byte, 1024)
		nr, err := udpConn.Read(respBuf)
		if err != nil {
			t.Fatalf("read UDP DNS resp: %v", err)
		}
		ip, anCnt, ok := extractFirstARecord(respBuf[:nr])
		if !ok || anCnt != 1 || !pool.IsFakeIP(ip) {
			t.Fatalf("expected FakeIP from netstack UDP DNS proxy, got ip=%v an=%d ok=%v", ip, anCnt, ok)
		}
	}
}

func TestRoamingNetstackDirectLocalBlocksUnmappedFakeIPAndResolvesMappedViaUpstreamDNS(t *testing.T) {
	upstreamAddr, upstreamHits, stopUpstream := startMockUpstreamDNS(t, [4]byte{93, 184, 216, 34})
	defer stopUpstream()

	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	pool := NewFakeIPPool(64, 5*time.Minute)
	mappedFakeIP, err := pool.Allocate("example.org")
	if err != nil {
		t.Fatal(err)
	}
	dnsProxy := NewRoamingDNSProxy(pool, engine, upstreamAddr, 0, (&net.Dialer{Timeout: 2 * time.Second}).DialContext)

	directLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer directLn.Close()
	go func() {
		for {
			c, err := directLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.WriteString(conn, "RESOLVED-DIRECT-OK")
			}(c)
		}
	}()

	var dialedAddrs []string
	var mu sync.Mutex
	ns, err := NewRoamingNetstack(RoamingNetstackConfig{
		Engine:     engine,
		FakeIPPool: pool,
		DNSProxy:   dnsProxy,
		DirectDialer: func(ctx context.Context, network, address string) (net.Conn, error) {
			mu.Lock()
			dialedAddrs = append(dialedAddrs, address)
			mu.Unlock()
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp4", directLn.Addr().String())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ns.Close()

	clientStack, stopClient := buildClientTestStack(t, "198.18.0.5", ns.Endpoint())
	defer stopClient()

	// 1. Unmapped FakeIP (198.18.99.99) MUST be aborted (RST) and never reach DirectDialer
	{
		dst := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{198, 18, 99, 99}), Port: 80}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, dErr := gonet.DialContextTCP(ctx, clientStack, dst, ipv4.ProtocolNumber)
		cancel()
		if dErr == nil {
			// Wait for server-side Abort() RST
			_ = conn.SetReadDeadline(time.Now().Add(1 * time.Second))
			var b [1]byte
			_, rErr := conn.Read(b[:])
			_ = conn.Close()
			if rErr == nil {
				t.Fatalf("expected unmapped FakeIP connection to be aborted")
			}
		}
		mu.Lock()
		nDialed := len(dialedAddrs)
		mu.Unlock()
		if nDialed != 0 {
			t.Fatalf("unmapped FakeIP must NEVER reach DirectDialer, dialed=%v", dialedAddrs)
		}
	}

	// 2. Mapped FakeIP for example.org (DirectLocal in ai_focus) MUST resolve via physical upstream DNS (93.184.216.34)
	{
		dst := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(mappedFakeIP.As4()), Port: 80}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, dErr := gonet.DialContextTCP(ctx, clientStack, dst, ipv4.ProtocolNumber)
		cancel()
		if dErr != nil {
			t.Fatalf("DialContextTCP mapped FakeIP DirectLocal failed: %v", dErr)
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		data, _ := io.ReadAll(conn)
		_ = conn.Close()
		if string(data) != "RESOLVED-DIRECT-OK" {
			t.Fatalf("expected RESOLVED-DIRECT-OK, got %q", string(data))
		}
		if upstreamHits.Load() == 0 {
			t.Fatalf("expected ResolveDirectIPv4 to query physical-bound upstream DNS")
		}
		mu.Lock()
		gotDial := dialedAddrs
		mu.Unlock()
		if len(gotDial) != 1 || gotDial[0] != "93.184.216.34:80" {
			t.Fatalf("expected DirectDialer to receive resolved real IP 93.184.216.34:80, got %v", gotDial)
		}
	}
}

