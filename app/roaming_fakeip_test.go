package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFakeIPPoolRangeAvoidsReservedAndRoundTrips(t *testing.T) {
	pool := NewFakeIPPool(100, 5*time.Minute)

	ip1, err := pool.Allocate("Claude.AI.")
	if err != nil {
		t.Fatalf("Allocate failed: %v", err)
	}
	if !pool.IsFakeIP(ip1) {
		t.Fatalf("expected %v to be FakeIP", ip1)
	}
	if ip1 == netip.MustParseAddr(FakeIPGatewayAddr) || ip1 == netip.MustParseAddr(FakeIPDNSAddr) {
		t.Fatalf("allocated reserved IP: %v", ip1)
	}
	if ip1 != netip.MustParseAddr("198.18.0.10") {
		t.Fatalf("expected first allocated IP to be 198.18.0.10, got %v", ip1)
	}

	// Re-allocating same domain returns identical IP
	ip1Again, err := pool.Allocate("claude.ai")
	if err != nil || ip1Again != ip1 {
		t.Fatalf("expected idempotent IP %v, got %v (err=%v)", ip1, ip1Again, err)
	}

	dom, ok := pool.Lookup(ip1)
	if !ok || dom != "claude.ai" {
		t.Fatalf("Lookup(%v) = (%q, %v), want (claude.ai, true)", ip1, dom, ok)
	}

	if pool.IsFakeIP(netip.MustParseAddr("198.17.255.254")) {
		t.Fatalf("198.17.x.x must not be FakeIP")
	}
	if pool.IsFakeIP(netip.MustParseAddr("198.20.0.1")) {
		t.Fatalf("198.20.x.x must not be FakeIP")
	}

	pool.Clear()
	if _, ok := pool.Lookup(ip1); ok {
		t.Fatalf("expected Lookup after Clear to return false")
	}
	if pool.Size() != 0 {
		t.Fatalf("expected Size=0 after Clear, got %d", pool.Size())
	}
}

func TestFakeIPPoolLRUEvictionAndTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	pool := NewFakeIPPool(2, 10*time.Second)
	pool.nowFn = func() time.Time { return now }

	ipA, err := pool.Allocate("a.claude.ai")
	if err != nil {
		t.Fatal(err)
	}
	ipB, err := pool.Allocate("b.claude.ai")
	if err != nil {
		t.Fatal(err)
	}
	// Touch A so B becomes least recently used
	if dom, ok := pool.Lookup(ipA); !ok || dom != "a.claude.ai" {
		t.Fatalf("Lookup(ipA) failed")
	}

	// Allocating C must evict B and reuse B's IP
	ipC, err := pool.Allocate("c.claude.ai")
	if err != nil {
		t.Fatal(err)
	}
	if ipC != ipB {
		t.Fatalf("expected LRU eviction to reuse %v, got %v", ipB, ipC)
	}
	if dom, ok := pool.Lookup(ipC); !ok || dom != "c.claude.ai" {
		t.Fatalf("expected ipC -> c.claude.ai, got %q (%v)", dom, ok)
	}
	if _, ok := pool.Lookup(ipA); !ok {
		t.Fatalf("expected ipA to remain cached")
	}

	// Advance past TTL -> Lookup expires
	now = now.Add(15 * time.Second)
	if _, ok := pool.Lookup(ipA); ok {
		t.Fatalf("expected ipA to expire after TTL")
	}
	if _, ok := pool.Lookup(ipC); ok {
		t.Fatalf("expected ipC to expire after TTL")
	}
}

func TestFakeIPPoolConcurrency(t *testing.T) {
	pool := NewFakeIPPool(256, 5*time.Minute)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				dom := fmt.Sprintf("host-%d-%d.openai.com", gid, i%20)
				ip, err := pool.Allocate(dom)
				if err != nil {
					t.Errorf("Allocate(%s) failed: %v", dom, err)
					return
				}
				if !pool.IsFakeIP(ip) {
					t.Errorf("non-FakeIP returned: %v", ip)
					return
				}
				_, _ = pool.Lookup(ip)
			}
		}(g)
	}
	wg.Wait()
	if pool.Size() == 0 || pool.Size() > 256 {
		t.Fatalf("unexpected pool size: %d", pool.Size())
	}
}

func startMockUpstreamDNS(t *testing.T, answerIP [4]byte) (string, *atomic.Int64, func()) {
	t.Helper()
	var hits atomic.Int64
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock upstream dns: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 2048)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			hits.Add(1)
			q, err := parseDNSQuestion(buf[:n])
			if err != nil {
				continue
			}
			resp := buildDNSFakeIPAResponse(buf[:n], q.QuestionEnd, netip.AddrFrom4(answerIP), 60)
			_, _ = pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String(), &hits, func() {
		_ = pc.Close()
		<-done
	}
}

func extractFirstARecord(resp []byte) (netip.Addr, int, bool) {
	if len(resp) < 12 {
		return netip.Addr{}, 0, false
	}
	anCount := int(binary.BigEndian.Uint16(resp[6:8]))
	if anCount == 0 {
		return netip.Addr{}, 0, true
	}
	q, err := parseDNSQuestion(resp)
	if err != nil {
		return netip.Addr{}, anCount, false
	}
	off := q.QuestionEnd
	// Skip name (compression ptr or labels)
	if off+2 > len(resp) {
		return netip.Addr{}, anCount, false
	}
	if resp[off]&0xC0 == 0xC0 {
		off += 2
	} else {
		_, nextOff, err := decodeDNSName(resp, off)
		if err != nil {
			return netip.Addr{}, anCount, false
		}
		off = nextOff
	}
	if off+14 > len(resp) {
		return netip.Addr{}, anCount, false
	}
	rdlen := int(binary.BigEndian.Uint16(resp[off+8 : off+10]))
	if rdlen != 4 {
		return netip.Addr{}, anCount, false
	}
	var ip4 [4]byte
	copy(ip4[:], resp[off+10:off+14])
	return netip.AddrFrom4(ip4), anCount, true
}

func TestRoamingDNSProxyRoutingAndZeroLeak(t *testing.T) {
	upstreamAddr, upstreamHits, stopUpstream := startMockUpstreamDNS(t, [4]byte{110, 242, 68, 66})
	defer stopUpstream()

	pool := NewFakeIPPool(1024, 5*time.Minute)
	engine := NewRoamingAIGuardEngine(RoamingSplitModeAIFocus, true)
	engine.UpdateGuardState(GuardStateRoamingConnected)

	proxy := NewRoamingDNSProxy(pool, engine, upstreamAddr, 0, (&net.Dialer{Timeout: 2 * time.Second}).DialContext)
	udpAddr, tcpAddr, err := proxy.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("proxy.Start failed: %v", err)
	}
	defer proxy.Stop()

	queryUDP := func(domain string, qtype uint16) []byte {
		conn, err := net.DialTimeout("udp4", udpAddr, 2*time.Second)
		if err != nil {
			t.Fatalf("dial udp proxy: %v", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Write(BuildTestDNSQuery(0x1234, domain, qtype)); err != nil {
			t.Fatalf("write query: %v", err)
		}
		buf := make([]byte, 2048)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("read resp: %v", err)
		}
		return buf[:n]
	}

	// 1. L1 High-risk AI domain (A) -> FakeIP, zero upstream DNS hits!
	respClaudeA := queryUDP("api.anthropic.com", dnsTypeA)
	ipClaude, anCnt, ok := extractFirstARecord(respClaudeA)
	if !ok || anCnt != 1 || !pool.IsFakeIP(ipClaude) {
		t.Fatalf("expected FakeIP A record for api.anthropic.com, got ip=%v an=%d ok=%v", ipClaude, anCnt, ok)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("L1 high-risk AI domain must NOT hit local upstream DNS, hits=%d", upstreamHits.Load())
	}
	if dom, found := pool.Lookup(ipClaude); !found || dom != "api.anthropic.com" {
		t.Fatalf("FakeIP reverse lookup failed: %q (%v)", dom, found)
	}

	// 2. L1 High-risk AI domain (AAAA) -> empty NOERROR (prevents IPv6 bypass), zero upstream hits
	respClaudeAAAA := queryUDP("claude.ai", dnsTypeAAAA)
	_, anCntAAAA, okAAAA := extractFirstARecord(respClaudeAAAA)
	if !okAAAA || anCntAAAA != 0 {
		t.Fatalf("expected empty AAAA response for claude.ai, got an=%d ok=%v", anCntAAAA, okAAAA)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("L1 AAAA query must NOT hit local upstream DNS, hits=%d", upstreamHits.Load())
	}

	// 3. L0 Captive portal -> direct upstream real IP
	respCaptive := queryUDP("msftconnecttest.com", dnsTypeA)
	ipCaptive, anCap, okCap := extractFirstARecord(respCaptive)
	if !okCap || anCap != 1 || ipCaptive != netip.MustParseAddr("110.242.68.66") {
		t.Fatalf("expected real upstream IP for captive portal, got %v", ipCaptive)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit for captive portal, got %d", upstreamHits.Load())
	}

	// 4. L2 Domestic domain -> direct upstream real IP
	respBaidu := queryUDP("www.baidu.com", dnsTypeA)
	ipBaidu, _, okBaidu := extractFirstARecord(respBaidu)
	if !okBaidu || ipBaidu != netip.MustParseAddr("110.242.68.66") {
		t.Fatalf("expected real upstream IP for domestic domain, got %v", ipBaidu)
	}

	// 5. L3 Unclassified overseas domain in ai_focus mode -> direct upstream
	respExampleFocus := queryUDP("example.org", dnsTypeA)
	ipExFocus, _, _ := extractFirstARecord(respExampleFocus)
	if pool.IsFakeIP(ipExFocus) {
		t.Fatalf("in ai_focus mode, example.org should NOT get FakeIP, got %v", ipExFocus)
	}

	// 6. Switch to all_overseas mode -> unclassified overseas domain gets FakeIP (test over TCP too)
	modeAll := RoamingSplitModeAllOverseas
	engine.SetConfig(&modeAll, nil)
	hitsBeforeAll := upstreamHits.Load()

	tcpConn, err := net.DialTimeout("tcp4", tcpAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial tcp proxy: %v", err)
	}
	defer tcpConn.Close()
	_ = tcpConn.SetDeadline(time.Now().Add(2 * time.Second))
	qBytes := BuildTestDNSQuery(0x5678, "news.ycombinator.com", dnsTypeA)
	var lenHdr [2]byte
	binary.BigEndian.PutUint16(lenHdr[:], uint16(len(qBytes)))
	_, _ = tcpConn.Write(lenHdr[:])
	_, _ = tcpConn.Write(qBytes)
	if _, err := io.ReadFull(tcpConn, lenHdr[:]); err != nil {
		t.Fatalf("read tcp dns len: %v", err)
	}
	respTCP := make([]byte, binary.BigEndian.Uint16(lenHdr[:]))
	if _, err := io.ReadFull(tcpConn, respTCP); err != nil {
		t.Fatalf("read tcp dns body: %v", err)
	}
	ipHN, _, okHN := extractFirstARecord(respTCP)
	if !okHN || !pool.IsFakeIP(ipHN) {
		t.Fatalf("in all_overseas mode, expected FakeIP for news.ycombinator.com, got %v", ipHN)
	}
	if upstreamHits.Load() != hitsBeforeAll {
		t.Fatalf("all_overseas FakeIP query should not leak to upstream DNS")
	}

	// 7. In LAN_GUARD, even claude.ai bypasses FakeIP and goes direct
	engine.UpdateGuardState(GuardStateLANGuard)
	respLAN, err := proxy.HandlePacket(context.Background(), BuildTestDNSQuery(0x9999, "claude.ai", dnsTypeA))
	if err != nil {
		t.Fatalf("HandlePacket in LAN_GUARD failed: %v", err)
	}
	ipLAN, _, _ := extractFirstARecord(respLAN)
	if pool.IsFakeIP(ipLAN) {
		t.Fatalf("LAN_GUARD must never return FakeIP, got %v", ipLAN)
	}
}

func TestDNSNameDecodeSecurityAndTCPOverflowGuard(t *testing.T) {
	// 1. Self-referential compression pointer (0xC0 0x0C at offset 12) MUST return "dns: name loop"
	loopPkt := make([]byte, 18)
	binary.BigEndian.PutUint16(loopPkt[0:2], 0x1111)
	binary.BigEndian.PutUint16(loopPkt[4:6], 1)
	loopPkt[12] = 0xC0
	loopPkt[13] = 0x0C
	binary.BigEndian.PutUint16(loopPkt[14:16], dnsTypeA)
	binary.BigEndian.PutUint16(loopPkt[16:18], dnsClassIN)
	if _, _, err := decodeDNSName(loopPkt, 12); err == nil || err.Error() != "dns: name loop" {
		t.Fatalf("expected 'dns: name loop' for self-referential pointer, got %v", err)
	}

	// 2. Reserved label types (0x40 and 0x80) MUST be rejected
	for _, badByte := range []byte{0x40, 0x80} {
		badPkt := make([]byte, 18)
		binary.BigEndian.PutUint16(badPkt[4:6], 1)
		badPkt[12] = badByte
		badPkt[13] = 0x00
		if _, _, err := decodeDNSName(badPkt, 12); err == nil || err.Error() != "dns: reserved label type" {
			t.Fatalf("expected 'dns: reserved label type' for 0x%02x, got %v", badByte, err)
		}
	}

	// 3. TCP DNS writer must reject oversized response (> 65535 bytes) without uint16 wraparound
	if err := writeDNSOverTCPResponse(io.Discard, make([]byte, 65536)); err == nil {
		t.Fatalf("expected oversized TCP DNS response (65536 bytes) to be rejected")
	}
	if err := writeDNSOverTCPResponse(io.Discard, nil); err == nil {
		t.Fatalf("expected empty TCP DNS response to be rejected")
	}
	if err := writeDNSOverTCPResponse(io.Discard, make([]byte, 512)); err != nil {
		t.Fatalf("expected valid 512-byte TCP DNS response to succeed, got %v", err)
	}
}

