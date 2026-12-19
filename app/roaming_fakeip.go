package main

import (
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// FakeIPCIDR is the RFC 2544 benchmarking range reserved for Cairn roaming FakeIP mapping.
	FakeIPCIDR = "198.18.0.0/15"

	// FakeIPGatewayAddr and FakeIPDNSAddr are reserved inside 198.18.0.0/15 for the local Wintun
	// virtual gateway and DNS interceptor; pool allocation starts at 198.18.0.10.
	FakeIPGatewayAddr = "198.18.0.1"
	FakeIPDNSAddr     = "198.18.0.2"

	fakeIPRangeStartUint32 uint32 = (198 << 24) | (18 << 16) | (0 << 8) | 10  // 198.18.0.10
	fakeIPRangeEndUint32   uint32 = (198 << 24) | (19 << 16) | (255 << 8) | 254 // 198.19.255.254

	DefaultFakeIPPoolCapacity = 65536
	DefaultFakeIPTTL          = 5 * time.Minute
	DefaultFakeIPResponseTTL  = 30 // seconds returned in DNS A answer

	dnsTypeA    uint16 = 1
	dnsTypeAAAA uint16 = 28
	dnsClassIN  uint16 = 1
)

type fakeIPEntry struct {
	domain    string
	ip        netip.Addr
	ipUint32  uint32
	expiresAt time.Time
	elem      *list.Element
}

// FakeIPPool is a concurrency-safe LRU + TTL IPv4 allocator within 198.18.0.10 ~ 198.19.255.254
// (avoiding .0.1 gateway and .0.2 DNS). It maps high-risk / roaming domains to synthetic IPs so
// real DNS resolution is deferred to the user's home Cairn router with zero local DNS leakage.
type FakeIPPool struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	nowFn    func() time.Time

	nextIP     uint32
	byDomain   map[string]*fakeIPEntry
	byIP       map[netip.Addr]*fakeIPEntry
	lru        *list.List // front = most recently used, back = least recently used
}

// NewFakeIPPool creates a FakeIPPool with the given max entries and TTL.
// Zero or negative values fall back to DefaultFakeIPPoolCapacity / DefaultFakeIPTTL.
func NewFakeIPPool(capacity int, ttl time.Duration) *FakeIPPool {
	maxPossible := int(fakeIPRangeEndUint32-fakeIPRangeStartUint32) + 1
	if capacity <= 0 {
		capacity = DefaultFakeIPPoolCapacity
	}
	if capacity > maxPossible {
		capacity = maxPossible
	}
	if ttl <= 0 {
		ttl = DefaultFakeIPTTL
	}
	return &FakeIPPool{
		capacity: capacity,
		ttl:      ttl,
		nowFn:    time.Now,
		nextIP:   fakeIPRangeStartUint32,
		byDomain: make(map[string]*fakeIPEntry, minInt(capacity, 1024)),
		byIP:     make(map[netip.Addr]*fakeIPEntry, minInt(capacity, 1024)),
		lru:      list.New(),
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func uint32ToAddr4(v uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{
		byte(v >> 24),
		byte(v >> 16),
		byte(v >> 8),
		byte(v),
	})
}

// IsFakeIP reports whether ip falls within the 198.18.0.0/15 FakeIP subnet.
func (p *FakeIPPool) IsFakeIP(ip netip.Addr) bool {
	return IsFakeIPAddr(ip)
}

// IsFakeIPAddr reports whether ip is an IPv4 address in 198.18.0.0/15.
func IsFakeIPAddr(ip netip.Addr) bool {
	if !ip.IsValid() {
		return false
	}
	ip = ip.Unmap()
	if !ip.Is4() {
		return false
	}
	b := ip.As4()
	return b[0] == 198 && (b[1] == 18 || b[1] == 19)
}

// Allocate returns a FakeIP for domain, reusing an existing non-expired mapping if present,
// or allocating a fresh / LRU-evicted IP within 198.18.0.10 ~ 198.19.255.254.
func (p *FakeIPPool) Allocate(domain string) (netip.Addr, error) {
	norm := normalizeDomainHost(domain)
	if norm == "" {
		return netip.Addr{}, errors.New("fakeip: empty domain")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.nowFn()
	if ent, ok := p.byDomain[norm]; ok {
		ent.expiresAt = now.Add(p.ttl)
		p.lru.MoveToFront(ent.elem)
		return ent.ip, nil
	}

	// Evict any expired entries from the LRU tail first.
	p.evictExpiredLocked(now)

	var chosenUint32 uint32
	var chosenAddr netip.Addr
	var allocated bool

	// If at capacity, evict the least-recently-used entry and reuse its IP.
	if len(p.byDomain) >= p.capacity {
		if back := p.lru.Back(); back != nil {
			victim := back.Value.(*fakeIPEntry)
			chosenUint32 = victim.ipUint32
			chosenAddr = victim.ip
			p.removeEntryLocked(victim)
			allocated = true
		}
	}

	if !allocated {
		span := fakeIPRangeEndUint32 - fakeIPRangeStartUint32 + 1
		for i := uint32(0); i < span; i++ {
			cand := p.nextIP
			p.nextIP++
			if p.nextIP > fakeIPRangeEndUint32 || p.nextIP < fakeIPRangeStartUint32 {
				p.nextIP = fakeIPRangeStartUint32
			}
			addr := uint32ToAddr4(cand)
			if _, used := p.byIP[addr]; !used {
				chosenUint32 = cand
				chosenAddr = addr
				allocated = true
				break
			}
		}
	}

	if !allocated {
		// Fallback: evict LRU tail if the entire address span is occupied.
		back := p.lru.Back()
		if back == nil {
			return netip.Addr{}, errors.New("fakeip: pool exhausted")
		}
		victim := back.Value.(*fakeIPEntry)
		chosenUint32 = victim.ipUint32
		chosenAddr = victim.ip
		p.removeEntryLocked(victim)
	}

	ent := &fakeIPEntry{
		domain:    norm,
		ip:        chosenAddr,
		ipUint32:  chosenUint32,
		expiresAt: now.Add(p.ttl),
	}
	ent.elem = p.lru.PushFront(ent)
	p.byDomain[norm] = ent
	p.byIP[chosenAddr] = ent
	return chosenAddr, nil
}

// Lookup resolves a FakeIP back to its original domain if present and not expired.
func (p *FakeIPPool) Lookup(ip netip.Addr) (string, bool) {
	if !ip.IsValid() {
		return "", false
	}
	ip = ip.Unmap()

	p.mu.Lock()
	defer p.mu.Unlock()

	ent, ok := p.byIP[ip]
	if !ok {
		return "", false
	}
	now := p.nowFn()
	if !ent.expiresAt.After(now) {
		p.removeEntryLocked(ent)
		return "", false
	}
	p.lru.MoveToFront(ent.elem)
	return ent.domain, true
}

// Clear removes all mappings and resets the allocation cursor.
func (p *FakeIPPool) Clear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byDomain = make(map[string]*fakeIPEntry)
	p.byIP = make(map[netip.Addr]*fakeIPEntry)
	p.lru.Init()
	p.nextIP = fakeIPRangeStartUint32
}

// Size returns the number of currently stored entries (excluding expired entries).
func (p *FakeIPPool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.evictExpiredLocked(p.nowFn())
	return len(p.byDomain)
}

func (p *FakeIPPool) evictExpiredLocked(now time.Time) {
	for {
		back := p.lru.Back()
		if back == nil {
			return
		}
		ent := back.Value.(*fakeIPEntry)
		if ent.expiresAt.After(now) {
			return
		}
		p.removeEntryLocked(ent)
	}
}

func (p *FakeIPPool) removeEntryLocked(ent *fakeIPEntry) {
	if ent == nil {
		return
	}
	delete(p.byDomain, ent.domain)
	delete(p.byIP, ent.ip)
	if ent.elem != nil {
		p.lru.Remove(ent.elem)
		ent.elem = nil
	}
}

// RoamingDNSProxy is a lightweight pure-Go local DNS UDP/TCP interceptor that:
//   - Returns FakeIP A records (and empty AAAA records to block IPv6 bypass) for L1 high-risk
//     AI ecosystem domains (and unclassified overseas domains in all_overseas mode), deferring
//     real DNS resolution to the home Cairn router;
//   - Forwards L0 local/Captive Portal and L2 domestic domains directly to the physical-NIC-bound
//     upstream local DNS server to prevent TUN routing loops and preserve home upload bandwidth.
type RoamingDNSProxy struct {
	pool         *FakeIPPool
	engine       *RoamingAIGuardEngine
	upstreamAddr string
	upstreamDial func(ctx context.Context, network, address string) (net.Conn, error)

	mu      sync.Mutex
	udpConn *net.UDPConn
	tcpLn   net.Listener
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// NewRoamingDNSProxy constructs a local DNS proxy bound to pool and engine.
// If upstreamDial is nil, a physical-NIC-bound anti-loop dialer is used when physIfaceIdx > 0.
func NewRoamingDNSProxy(
	pool *FakeIPPool,
	engine *RoamingAIGuardEngine,
	upstreamAddr string,
	physIfaceIdx uint32,
	upstreamDial func(ctx context.Context, network, address string) (net.Conn, error),
) *RoamingDNSProxy {
	if pool == nil {
		pool = NewFakeIPPool(DefaultFakeIPPoolCapacity, DefaultFakeIPTTL)
	}
	if strings.TrimSpace(upstreamAddr) == "" {
		upstreamAddr = "223.5.5.5:53"
	}
	if upstreamDial == nil {
		dialer := NewPhysicalBoundDialer(physIfaceIdx, 3*time.Second)
		upstreamDial = dialer.DialContext
	}
	return &RoamingDNSProxy{
		pool:         pool,
		engine:       engine,
		upstreamAddr: upstreamAddr,
		upstreamDial: upstreamDial,
	}
}

// Start listens on listenAddr (e.g. "127.0.0.1:0" or "198.18.0.2:53") for UDP and TCP DNS queries.
func (d *RoamingDNSProxy) Start(listenAddr string) (udpAddr string, tcpAddr string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.udpConn != nil || d.tcpLn != nil {
		return d.udpConn.LocalAddr().String(), d.tcpLn.Addr().String(), nil
	}

	udpResolve, err := net.ResolveUDPAddr("udp4", listenAddr)
	if err != nil {
		return "", "", err
	}
	uc, err := net.ListenUDP("udp4", udpResolve)
	if err != nil {
		return "", "", err
	}
	tl, err := net.Listen("tcp4", uc.LocalAddr().String())
	if err != nil {
		// Fall back to ephemeral TCP port on same host if exact port collides
		host, _, _ := net.SplitHostPort(uc.LocalAddr().String())
		tl, err = net.Listen("tcp4", net.JoinHostPort(host, "0"))
		if err != nil {
			_ = uc.Close()
			return "", "", err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	d.udpConn = uc
	d.tcpLn = tl
	d.cancel = cancel

	d.wg.Add(2)
	go d.serveUDP(ctx, uc)
	go d.serveTCP(ctx, tl)

	return uc.LocalAddr().String(), tl.Addr().String(), nil
}

// Stop closes the UDP/TCP listeners and waits for active handlers to exit.
func (d *RoamingDNSProxy) Stop() {
	d.mu.Lock()
	cancel := d.cancel
	uc := d.udpConn
	tl := d.tcpLn
	d.cancel = nil
	d.udpConn = nil
	d.tcpLn = nil
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if uc != nil {
		_ = uc.Close()
	}
	if tl != nil {
		_ = tl.Close()
	}
	d.wg.Wait()
}

func (d *RoamingDNSProxy) serveUDP(ctx context.Context, uc *net.UDPConn) {
	defer d.wg.Done()
	buf := make([]byte, 4096)
	for {
		n, raddr, err := uc.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		go func(query []byte, peer *net.UDPAddr) {
			resp, err := d.HandlePacket(ctx, query)
			if err != nil || len(resp) == 0 {
				return
			}
			_, _ = uc.WriteToUDP(resp, peer)
		}(pkt, raddr)
	}
}

func (d *RoamingDNSProxy) serveTCP(ctx context.Context, ln net.Listener) {
	defer d.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go d.handleTCPConn(ctx, conn)
	}
}

func (d *RoamingDNSProxy) handleTCPConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var lenBuf [2]byte
	if _, err := io.ReadFull(conn, lenBuf[:]); err != nil {
		return
	}
	msgLen := int(binary.BigEndian.Uint16(lenBuf[:]))
	if msgLen < 12 || msgLen > 65535 {
		return
	}
	query := make([]byte, msgLen)
	if _, err := io.ReadFull(conn, query); err != nil {
		return
	}
	resp, err := d.HandlePacket(ctx, query)
	if err != nil {
		return
	}
	_ = writeDNSOverTCPResponse(conn, resp)
}

func writeDNSOverTCPResponse(w io.Writer, resp []byte) error {
	if len(resp) == 0 || len(resp) > 65535 {
		return errors.New("dns: tcp response length out of uint16 range")
	}
	var outLen [2]byte
	binary.BigEndian.PutUint16(outLen[:], uint16(len(resp)))
	if _, err := w.Write(outLen[:]); err != nil {
		return err
	}
	_, err := w.Write(resp)
	return err
}

type dnsQuestion struct {
	Name        string
	QType       uint16
	QClass      uint16
	QuestionEnd int
}

// ShouldUseFakeIP evaluates whether a DNS query for domain should be answered with a synthetic
// FakeIP (deferring real DNS resolution to the home Cairn router) or resolved directly locally.
func (d *RoamingDNSProxy) ShouldUseFakeIP(domain string) bool {
	clean := normalizeDomainHost(domain)
	if clean == "" || d.engine == nil {
		return false
	}
	st := d.engine.Status()
	// In LAN_GUARD or UNPAIRED, never intercept with FakeIP.
	if st.GuardState == GuardStateLANGuard || st.GuardState == GuardStateUnpaired {
		return false
	}
	// L0 local / captive portal MUST stay local direct.
	if isCaptivePortalHost(clean) || strings.HasSuffix(clean, ".local") || clean == "localhost" {
		return false
	}
	// L1 high-risk AI ecosystem domain family ALWAYS gets FakeIP while roaming
	// (even in ROAMING_FAIL_CLOSED so the subsequent connection hits netstack Fail-Closed RST
	// without leaking a single DNS query to local hotel/ISP DNS).
	if _, isHighRisk := d.engine.MatchHighRiskEcosystemDomain(clean); isHighRisk {
		return true
	}
	// L2 domestic domains stay local direct.
	if d.engine.IsDomesticDomain(clean) {
		return false
	}
	// L3 unclassified overseas domains get FakeIP only in all_overseas mode.
	return st.SplitMode == RoamingSplitModeAllOverseas
}

// HandlePacket processes a single raw DNS query packet and returns a raw DNS response packet.
func (d *RoamingDNSProxy) HandlePacket(ctx context.Context, query []byte) ([]byte, error) {
	q, err := parseDNSQuestion(query)
	if err != nil {
		return nil, err
	}

	if d.ShouldUseFakeIP(q.Name) {
		switch q.QType {
		case dnsTypeA:
			ip, err := d.pool.Allocate(q.Name)
			if err != nil {
				return buildDNSServFail(query, q.QuestionEnd), nil
			}
			return buildDNSFakeIPAResponse(query, q.QuestionEnd, ip, DefaultFakeIPResponseTTL), nil
		case dnsTypeAAAA:
			// Return NOERROR with 0 answers to prevent IPv6 direct-bypass leakage.
			return buildDNSEmptyNoErrorResponse(query, q.QuestionEnd), nil
		default:
			// Non-A/AAAA records (e.g. HTTPS/SVCB) return empty NOERROR so clients fall back cleanly to A.
			return buildDNSEmptyNoErrorResponse(query, q.QuestionEnd), nil
		}
	}

	// Forward to physical-NIC-bound upstream local DNS.
	return d.forwardUpstreamUDP(ctx, query)
}

func (d *RoamingDNSProxy) forwardUpstreamUDP(ctx context.Context, query []byte) ([]byte, error) {
	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := d.upstreamDial(dialCtx, "udp", d.upstreamAddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

func parseDNSQuestion(msg []byte) (dnsQuestion, error) {
	if len(msg) < 12 {
		return dnsQuestion{}, errors.New("dns: packet too short")
	}
	qdCount := binary.BigEndian.Uint16(msg[4:6])
	if qdCount == 0 {
		return dnsQuestion{}, errors.New("dns: no questions")
	}
	name, off, err := decodeDNSName(msg, 12)
	if err != nil {
		return dnsQuestion{}, err
	}
	if off+4 > len(msg) {
		return dnsQuestion{}, errors.New("dns: truncated question")
	}
	qtype := binary.BigEndian.Uint16(msg[off : off+2])
	qclass := binary.BigEndian.Uint16(msg[off+2 : off+4])
	return dnsQuestion{
		Name:        name,
		QType:       qtype,
		QClass:      qclass,
		QuestionEnd: off + 4,
	}, nil
}

// ResolveDirectIPv4 resolves domain directly against the physical-NIC-bound upstream local DNS
// (bypassing system DNS and FakeIP) so DirectLocal connections never loop back into 198.18.0.2.
func (d *RoamingDNSProxy) ResolveDirectIPv4(ctx context.Context, domain string) (netip.Addr, error) {
	clean := normalizeDomainHost(domain)
	if clean == "" {
		return netip.Addr{}, errors.New("dns: empty domain")
	}
	query := BuildTestDNSQuery(0xCA1A, clean, dnsTypeA)
	resp, err := d.forwardUpstreamUDP(ctx, query)
	if err != nil {
		return netip.Addr{}, err
	}
	ip, err := parseFirstARecordFromDNSResponse(resp)
	if err != nil {
		return netip.Addr{}, err
	}
	return ip, nil
}

func parseFirstARecordFromDNSResponse(resp []byte) (netip.Addr, error) {
	if len(resp) < 12 {
		return netip.Addr{}, errors.New("dns: response too short")
	}
	anCount := int(binary.BigEndian.Uint16(resp[6:8]))
	if anCount == 0 {
		return netip.Addr{}, errors.New("dns: no A answers")
	}
	q, err := parseDNSQuestion(resp)
	if err != nil {
		return netip.Addr{}, err
	}
	off := q.QuestionEnd
	for i := 0; i < anCount && off < len(resp); i++ {
		_, nextOff, err := decodeDNSName(resp, off)
		if err != nil {
			return netip.Addr{}, err
		}
		off = nextOff
		if off+10 > len(resp) {
			return netip.Addr{}, errors.New("dns: truncated answer header")
		}
		rtype := binary.BigEndian.Uint16(resp[off : off+2])
		rdlen := int(binary.BigEndian.Uint16(resp[off+8 : off+10]))
		off += 10
		if off+rdlen > len(resp) {
			return netip.Addr{}, errors.New("dns: truncated answer rdata")
		}
		if rtype == dnsTypeA && rdlen == 4 {
			var b [4]byte
			copy(b[:], resp[off:off+4])
			return netip.AddrFrom4(b), nil
		}
		off += rdlen
	}
	return netip.Addr{}, errors.New("dns: no A record found in response")
}

func decodeDNSName(msg []byte, offset int) (string, int, error) {
	var labels []string
	origEnd := -1
	jumped := false
	terminated := false
	pos := offset
	for steps := 0; steps < 128; steps++ {
		if pos >= len(msg) {
			return "", 0, errors.New("dns: name out of bounds")
		}
		length := int(msg[pos])
		if length == 0 {
			if !jumped {
				origEnd = pos + 1
			}
			terminated = true
			break
		}
		top2 := length & 0xC0
		if top2 == 0xC0 {
			if pos+1 >= len(msg) {
				return "", 0, errors.New("dns: truncated compression pointer")
			}
			ptr := int(binary.BigEndian.Uint16(msg[pos:pos+2]) & 0x3FFF)
			if !jumped {
				origEnd = pos + 2
				jumped = true
			}
			pos = ptr
			continue
		}
		if top2 != 0 {
			return "", 0, errors.New("dns: reserved label type")
		}
		pos++
		if pos+length > len(msg) {
			return "", 0, errors.New("dns: label out of bounds")
		}
		labels = append(labels, string(msg[pos:pos+length]))
		pos += length
	}
	if !terminated || origEnd < 0 {
		return "", 0, errors.New("dns: name loop")
	}
	return strings.ToLower(strings.Join(labels, ".")), origEnd, nil
}

func buildDNSHeaderAndQuestion(query []byte, qEnd int, flags uint16, anCount uint16) []byte {
	if qEnd > len(query) {
		qEnd = len(query)
	}
	resp := make([]byte, qEnd, qEnd+16)
	copy(resp, query[:qEnd])
	// Preserve ID (bytes 0..1)
	binary.BigEndian.PutUint16(resp[2:4], flags)
	binary.BigEndian.PutUint16(resp[4:6], 1)       // QDCOUNT = 1
	binary.BigEndian.PutUint16(resp[6:8], anCount) // ANCOUNT
	binary.BigEndian.PutUint16(resp[8:10], 0)      // NSCOUNT
	binary.BigEndian.PutUint16(resp[10:12], 0)     // ARCOUNT
	return resp
}

func buildDNSFakeIPAResponse(query []byte, qEnd int, ip netip.Addr, ttl uint32) []byte {
	// QR=1, RD copied from query, RA=1, RCODE=0 (NOERROR)
	rd := binary.BigEndian.Uint16(query[2:4]) & 0x0100
	flags := uint16(0x8080) | rd
	resp := buildDNSHeaderAndQuestion(query, qEnd, flags, 1)
	ip4 := ip.As4()
	ans := make([]byte, 16)
	binary.BigEndian.PutUint16(ans[0:2], 0xC00C) // pointer to question name at offset 12
	binary.BigEndian.PutUint16(ans[2:4], dnsTypeA)
	binary.BigEndian.PutUint16(ans[4:6], dnsClassIN)
	binary.BigEndian.PutUint32(ans[6:10], ttl)
	binary.BigEndian.PutUint16(ans[10:12], 4)
	copy(ans[12:16], ip4[:])
	return append(resp, ans...)
}

func buildDNSEmptyNoErrorResponse(query []byte, qEnd int) []byte {
	rd := binary.BigEndian.Uint16(query[2:4]) & 0x0100
	flags := uint16(0x8080) | rd
	return buildDNSHeaderAndQuestion(query, qEnd, flags, 0)
}

func buildDNSServFail(query []byte, qEnd int) []byte {
	rd := binary.BigEndian.Uint16(query[2:4]) & 0x0100
	flags := uint16(0x8082) | rd // RCODE=2 (SERVFAIL)
	return buildDNSHeaderAndQuestion(query, qEnd, flags, 0)
}

// BuildTestDNSQuery encodes a standard single-question DNS query packet (used by tests & diagnostics).
func BuildTestDNSQuery(id uint16, domain string, qtype uint16) []byte {
	buf := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(buf[0:2], id)
	binary.BigEndian.PutUint16(buf[2:4], 0x0100) // RD=1
	binary.BigEndian.PutUint16(buf[4:6], 1)      // QDCOUNT=1
	for _, label := range strings.Split(strings.TrimSuffix(domain, "."), ".") {
		if label == "" {
			continue
		}
		buf = append(buf, byte(len(label)))
		buf = append(buf, label...)
	}
	buf = append(buf, 0)
	var tail [4]byte
	binary.BigEndian.PutUint16(tail[0:2], qtype)
	binary.BigEndian.PutUint16(tail[2:4], dnsClassIN)
	buf = append(buf, tail[:]...)
	return buf
}
