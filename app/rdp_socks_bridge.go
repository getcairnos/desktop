package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultRDPBridgeIdleTimeout    = 2 * time.Minute
	defaultRDPBridgeDialTimeout    = 5 * time.Second
	defaultRDPBridgeMaxBridges     = 8
	defaultRDPBridgeMaxConnsPerBrg = 8
)

// isRFC1918IPv4 returns true strictly for RFC 1918 private IPv4 ranges:
// 10.0.0.0/8, 172.16.0.0/12, and 192.168.0.0/16.
// Loopback, link-local, CGNAT, multicast, and public IPs return false.
func isRFC1918IPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] == 10 {
		return true
	}
	if v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31 {
		return true
	}
	if v4[0] == 192 && v4[1] == 168 {
		return true
	}
	return false
}

// ValidateStrictRFC1918RDPTarget validates raw as a canonical RFC 1918 IPv4 address
// with optional :port (defaulting to 3389). Used by zero-driver (--no-tun) SOCKS5 RDP
// bridging to prevent SSRF to loopback, link-local, or public internet destinations.
func ValidateStrictRFC1918RDPTarget(raw string) (displayTarget string, hostPort string, err error) {
	s := strings.TrimSpace(raw)
	if hasUnsafeShellChars(s) {
		return "", "", fmt.Errorf("远程桌面目标包含非法字符")
	}
	host, portStr, splitErr := splitHostPortOptional(s)
	if splitErr != nil {
		return "", "", splitErr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	if ip == nil {
		return "", "", fmt.Errorf("零驱动轻量模式远程桌面桥接仅支持内网私网 IPv4 地址（如 192.168.x.x）")
	}
	v4 := ip.To4()
	if v4 == nil || v4.String() != strings.TrimSpace(host) {
		return "", "", fmt.Errorf("仅支持标准点分十进制内网 IPv4 地址")
	}
	if !isRFC1918IPv4(v4) {
		return "", "", fmt.Errorf("出于安全限制，轻量模式远程桌面桥接仅允许连接 RFC1918 内网私网地址（10.x / 172.16-31.x / 192.168.x）")
	}
	portNum := defaultRDPPort
	if portStr != "" {
		pn, convErr := strconv.Atoi(portStr)
		if convErr != nil || pn < 1 || pn > 65535 {
			return "", "", fmt.Errorf("端口号必须在 1~65535 之间")
		}
		portNum = pn
	}
	canonicalHost := v4.String()
	hostPort = net.JoinHostPort(canonicalHost, strconv.Itoa(portNum))
	if portStr != "" {
		return hostPort, hostPort, nil
	}
	return canonicalHost, hostPort, nil
}

// dialViaSocks5IPv4 establishes a TCP connection to targetHostPort (must be IPv4:port)
// through a local no-auth SOCKS5 proxy (RFC 1928).
func dialViaSocks5IPv4(socks5Addr, targetHostPort string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		timeout = defaultRDPBridgeDialTimeout
	}
	host, portStr, err := net.SplitHostPort(targetHostPort)
	if err != nil {
		return nil, fmt.Errorf("无效的目标地址 %q: %w", targetHostPort, err)
	}
	ip := net.ParseIP(host).To4()
	if ip == nil || !isRFC1918IPv4(ip) {
		return nil, fmt.Errorf("拒绝通过 SOCKS5 桥接访问非内网地址: %s", host)
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 {
		return nil, fmt.Errorf("无效的目标端口: %s", portStr)
	}

	conn, err := net.DialTimeout("tcp", socks5Addr, timeout)
	if err != nil {
		return nil, fmt.Errorf("连接本地隧道 SOCKS5 通道失败: %w", err)
	}
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	// 1. SOCKS5 greeting: VER=5, NMETHODS=1, METHOD=0x00 (No Auth)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 握手发送失败: %w", err)
	}
	var methodResp [2]byte
	if _, err := io.ReadFull(conn, methodResp[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 握手响应读取失败: %w", err)
	}
	if methodResp[0] != 0x05 || methodResp[1] != 0x00 {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 代理不支持无认证模式 (ver=%d method=%d)", methodResp[0], methodResp[1])
	}

	// 2. SOCKS5 CONNECT request: VER=5, CMD=1 (CONNECT), RSV=0, ATYP=1 (IPv4), DST.ADDR(4), DST.PORT(2)
	var req [10]byte
	req[0] = 0x05
	req[1] = 0x01
	req[2] = 0x00
	req[3] = 0x01
	copy(req[4:8], ip)
	binary.BigEndian.PutUint16(req[8:10], uint16(portNum))
	if _, err := conn.Write(req[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 CONNECT 请求发送失败: %w", err)
	}

	var repHdr [4]byte
	if _, err := io.ReadFull(conn, repHdr[:]); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 CONNECT 响应读取失败: %w", err)
	}
	if repHdr[0] != 0x05 {
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 响应版本异常 (%d)", repHdr[0])
	}
	if repHdr[1] != 0x00 {
		_ = conn.Close()
		return nil, fmt.Errorf("安全通道无法连通目标 %s (SOCKS5 错误码 0x%02x)", targetHostPort, repHdr[1])
	}

	// Drain BND.ADDR + BND.PORT according to ATYP.
	var drainLen int
	switch repHdr[3] {
	case 0x01: // IPv4 (4) + port (2)
		drainLen = 6
	case 0x04: // IPv6 (16) + port (2)
		drainLen = 18
	case 0x03: // Domain: 1-byte length + domain + port (2)
		var l [1]byte
		if _, err := io.ReadFull(conn, l[:]); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("SOCKS5 响应域名长度读取失败: %w", err)
		}
		drainLen = int(l[0]) + 2
	default:
		_ = conn.Close()
		return nil, fmt.Errorf("SOCKS5 响应地址类型不支持 (atyp=0x%02x)", repHdr[3])
	}
	if drainLen > 0 {
		if _, err := io.CopyN(io.Discard, conn, int64(drainLen)); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("SOCKS5 响应尾部读取失败: %w", err)
		}
	}

	// Clear handshake deadline for long-lived RDP streaming.
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

type rdpSocks5Bridge struct {
	key        string
	socks5Addr string
	targetAddr string
	localAddr  string
	ln         net.Listener

	mu          sync.Mutex
	closed      bool
	activeConns int
	maxConns    int
	conns       map[net.Conn]struct{}
	idleTimer   *time.Timer
	idleTimeout time.Duration
	dialTimeout time.Duration
	createdAt   time.Time
	onClose     func(key string, b *rdpSocks5Bridge)
}

func (b *rdpSocks5Bridge) close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	if b.idleTimer != nil {
		b.idleTimer.Stop()
		b.idleTimer = nil
	}
	ln := b.ln
	active := make([]net.Conn, 0, len(b.conns))
	for c := range b.conns {
		active = append(active, c)
	}
	b.conns = nil
	cb := b.onClose
	b.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range active {
		_ = c.Close()
	}
	if cb != nil {
		cb(b.key, b)
	}
}

func (b *rdpSocks5Bridge) resetIdleTimerLocked() {
	if b.closed || b.idleTimeout <= 0 {
		return
	}
	if b.activeConns > 0 {
		if b.idleTimer != nil {
			b.idleTimer.Stop()
			b.idleTimer = nil
		}
		return
	}
	if b.idleTimer != nil {
		b.idleTimer.Stop()
	}
	b.idleTimer = time.AfterFunc(b.idleTimeout, func() {
		b.mu.Lock()
		shouldClose := !b.closed && b.activeConns == 0
		b.mu.Unlock()
		if shouldClose {
			b.close()
		}
	})
}

func (b *rdpSocks5Bridge) touch() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.resetIdleTimerLocked()
	return true
}

func (b *rdpSocks5Bridge) serve() {
	for {
		clientConn, err := b.ln.Accept()
		if err != nil {
			b.close()
			return
		}
		b.mu.Lock()
		if b.closed || b.activeConns >= b.maxConns {
			b.mu.Unlock()
			_ = clientConn.Close()
			continue
		}
		b.activeConns++
		if b.conns == nil {
			b.conns = make(map[net.Conn]struct{})
		}
		b.conns[clientConn] = struct{}{}
		if b.idleTimer != nil {
			b.idleTimer.Stop()
			b.idleTimer = nil
		}
		b.mu.Unlock()

		go b.handleConn(clientConn)
	}
}

func (b *rdpSocks5Bridge) handleConn(clientConn net.Conn) {
	defer func() {
		_ = clientConn.Close()
		b.mu.Lock()
		delete(b.conns, clientConn)
		if b.activeConns > 0 {
			b.activeConns--
		}
		b.resetIdleTimerLocked()
		b.mu.Unlock()
	}()

	upstreamConn, err := dialViaSocks5IPv4(b.socks5Addr, b.targetAddr, b.dialTimeout)
	if err != nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		_ = upstreamConn.Close()
		return
	}
	b.conns[upstreamConn] = struct{}{}
	b.mu.Unlock()

	defer func() {
		_ = upstreamConn.Close()
		b.mu.Lock()
		delete(b.conns, upstreamConn)
		b.mu.Unlock()
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	pipe := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}
	go pipe(upstreamConn, clientConn)
	go pipe(clientConn, upstreamConn)
	wg.Wait()
}

// RDPSocks5BridgeManager manages ephemeral 127.0.0.1 TCP listeners that bridge
// Windows mstsc.exe connections through EasyTier's local loopback SOCKS5 proxy
// when running in zero-driver (--no-tun) roaming mode.
type RDPSocks5BridgeManager struct {
	mu                sync.Mutex
	bridges           map[string]*rdpSocks5Bridge
	idleTimeout       time.Duration
	dialTimeout       time.Duration
	maxBridges        int
	maxConnsPerBridge int
}

func NewRDPSocks5BridgeManager() *RDPSocks5BridgeManager {
	return &RDPSocks5BridgeManager{
		bridges:           make(map[string]*rdpSocks5Bridge),
		idleTimeout:       defaultRDPBridgeIdleTimeout,
		dialTimeout:       defaultRDPBridgeDialTimeout,
		maxBridges:        defaultRDPBridgeMaxBridges,
		maxConnsPerBridge: defaultRDPBridgeMaxConnsPerBrg,
	}
}

func (m *RDPSocks5BridgeManager) removeBridge(key string, b *rdpSocks5Bridge) {
	m.mu.Lock()
	if cur, ok := m.bridges[key]; ok && cur == b {
		delete(m.bridges, key)
	}
	m.mu.Unlock()
}

// EnsureBridge returns a loopback 127.0.0.1:<ephemeralPort> listener forwarding to targetHostPort
// over socks5Addr. Reuses an existing healthy bridge for the same (socks5Addr, targetHostPort),
// evicts stale bridges from older SOCKS5 ports, and enforces strict connection/bridge caps.
func (m *RDPSocks5BridgeManager) EnsureBridge(socks5Addr, targetHostPort string) (string, error) {
	socks5Addr = strings.TrimSpace(socks5Addr)
	if socks5Addr == "" {
		return "", errors.New("本地安全通道 SOCKS5 代理未就绪")
	}
	// Verify socks5Addr is strictly loopback.
	sHost, _, splitErr := net.SplitHostPort(socks5Addr)
	if splitErr != nil {
		return "", fmt.Errorf("无效的本地 SOCKS5 地址: %w", splitErr)
	}
	sIP := net.ParseIP(sHost)
	if sIP == nil || !sIP.IsLoopback() {
		return "", fmt.Errorf("安全拦截：SOCKS5 桥接仅允许连接本机回环地址")
	}
	_, canonicalHostPort, valErr := ValidateStrictRFC1918RDPTarget(targetHostPort)
	if valErr != nil {
		return "", valErr
	}

	key := socks5Addr + "->" + canonicalHostPort

	m.mu.Lock()
	// Close any stale bridges pointing to an old SOCKS5 port (e.g. after tunnel restart).
	var stale []*rdpSocks5Bridge
	for k, br := range m.bridges {
		if br.socks5Addr != socks5Addr {
			stale = append(stale, br)
			delete(m.bridges, k)
		}
	}
	if existing, ok := m.bridges[key]; ok {
		if existing.touch() {
			localAddr := existing.localAddr
			m.mu.Unlock()
			for _, s := range stale {
				s.close()
			}
			return localAddr, nil
		}
		delete(m.bridges, key)
	}

	maxBridges := m.maxBridges
	if maxBridges <= 0 {
		maxBridges = defaultRDPBridgeMaxBridges
	}
	// If at capacity, evict the oldest idle bridge; if all busy, reject cleanly.
	var evicted *rdpSocks5Bridge
	if len(m.bridges) >= maxBridges {
		var oldestKey string
		for k, br := range m.bridges {
			br.mu.Lock()
			idle := !br.closed && br.activeConns == 0
			created := br.createdAt
			br.mu.Unlock()
			if idle && (evicted == nil || created.Before(evicted.createdAt)) {
				evicted = br
				oldestKey = k
			}
		}
		if evicted != nil {
			delete(m.bridges, oldestKey)
		} else {
			m.mu.Unlock()
			for _, s := range stale {
				s.close()
			}
			return "", fmt.Errorf("当前活跃远程桌面桥接数量已达上限（%d），请关闭部分会话后重试", maxBridges)
		}
	}

	idleTimeout := m.idleTimeout
	if idleTimeout <= 0 {
		idleTimeout = defaultRDPBridgeIdleTimeout
	}
	dialTimeout := m.dialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultRDPBridgeDialTimeout
	}
	maxConns := m.maxConnsPerBridge
	if maxConns <= 0 {
		maxConns = defaultRDPBridgeMaxConnsPerBrg
	}
	m.mu.Unlock()

	for _, s := range stale {
		s.close()
	}
	if evicted != nil {
		evicted.close()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("创建本地远程桌面桥接端口失败: %w", err)
	}
	localAddr := ln.Addr().String()
	br := &rdpSocks5Bridge{
		key:         key,
		socks5Addr:  socks5Addr,
		targetAddr:  canonicalHostPort,
		localAddr:   localAddr,
		ln:          ln,
		maxConns:    maxConns,
		conns:       make(map[net.Conn]struct{}),
		idleTimeout: idleTimeout,
		dialTimeout: dialTimeout,
		createdAt:   time.Now(),
		onClose:     m.removeBridge,
	}

	m.mu.Lock()
	if existing, ok := m.bridges[key]; ok && existing.touch() {
		addr := existing.localAddr
		m.mu.Unlock()
		_ = ln.Close()
		return addr, nil
	}
	if len(m.bridges) >= maxBridges {
		m.mu.Unlock()
		_ = ln.Close()
		return "", fmt.Errorf("当前活跃远程桌面桥接数量已达上限（%d），请关闭部分会话后重试", maxBridges)
	}
	m.bridges[key] = br
	br.mu.Lock()
	br.resetIdleTimerLocked()
	br.mu.Unlock()
	m.mu.Unlock()

	go br.serve()
	return localAddr, nil
}

// CloseAll tears down all active RDP bridge listeners and connections.
func (m *RDPSocks5BridgeManager) CloseAll() {
	if m == nil {
		return
	}
	m.mu.Lock()
	list := make([]*rdpSocks5Bridge, 0, len(m.bridges))
	for k, br := range m.bridges {
		list = append(list, br)
		delete(m.bridges, k)
	}
	m.mu.Unlock()

	for _, br := range list {
		br.close()
	}
}

// ActiveBridgeCount returns the number of currently active bridge listeners.
func (m *RDPSocks5BridgeManager) ActiveBridgeCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bridges)
}
