package computecore

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMultiIPBindMaxConcurrent = 64
	DefaultMultiIPBindHeaderTimeout = 10 * time.Second
	DefaultMultiIPBindDialTimeout   = 15 * time.Second
	MinMultiIPBindAuthTokenLen      = 16
)

// MultiIPBindManagerOptions configures the enterprise multi-IP source-bound outbound listener service.
type MultiIPBindManagerOptions struct {
	Rules         []MultiIPBindRule
	AuthToken     string
	HostIPv4Set   map[string]bool // Optional override for tests; defaults to HostInterfaceIPv4Set().
	MaxConcurrent int             // Defaults to DefaultMultiIPBindMaxConcurrent (64).
	HeaderTimeout time.Duration   // Defaults to DefaultMultiIPBindHeaderTimeout (10s).
	DialTimeout   time.Duration   // Defaults to DefaultMultiIPBindDialTimeout (15s).
	Resolver      *net.Resolver   // Optional DNS resolver override.

	// Unexported test-only hooks for deterministic loopback integration tests.
	allowPrivateTargetForTest bool
	dialerOverrideForTest     func(sourceIPv4 string, timeout time.Duration) (*net.Dialer, error)
}

type multiIPBindEntry struct {
	name       string
	listenAddr string
	sourceIPv4 string
	active     bool
	listener   net.Listener
	dialer     *net.Dialer
}

// MultiIPBindManager manages authenticated, private-interface-only HTTP CONNECT listeners
// that bind outbound TCP connections to validated local IPv4 source addresses.
type MultiIPBindManager struct {
	opts MultiIPBindManagerOptions

	authToken     string
	maxConcurrent int
	headerTimeout time.Duration
	dialTimeout   time.Duration
	resolver      *net.Resolver
	sem           chan struct{}
	baseCtx       context.Context
	baseCancel    context.CancelFunc

	mu          sync.Mutex
	started     bool
	closed      bool
	entries     []*multiIPBindEntry
	activeConns map[net.Conn]struct{}

	listenerWG sync.WaitGroup
	connWG     sync.WaitGroup
}

// NewMultiIPBindManager creates a MultiIPBindManager with normalized defaults.
func NewMultiIPBindManager(opts MultiIPBindManagerOptions) *MultiIPBindManager {
	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		maxConc = DefaultMultiIPBindMaxConcurrent
	}
	hdrTimeout := opts.HeaderTimeout
	if hdrTimeout <= 0 {
		hdrTimeout = DefaultMultiIPBindHeaderTimeout
	}
	dialTimeout := opts.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = DefaultMultiIPBindDialTimeout
	}
	resolver := opts.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &MultiIPBindManager{
		opts:          opts,
		authToken:     strings.TrimSpace(opts.AuthToken),
		maxConcurrent: maxConc,
		headerTimeout: hdrTimeout,
		dialTimeout:   dialTimeout,
		resolver:      resolver,
		sem:           make(chan struct{}, maxConc),
		baseCtx:       baseCtx,
		baseCancel:    baseCancel,
		activeConns:   make(map[net.Conn]struct{}),
	}
}

// StartMultiIPBindManager constructs and starts a MultiIPBindManager in one call.
func StartMultiIPBindManager(opts MultiIPBindManagerOptions) (*MultiIPBindManager, error) {
	mgr := NewMultiIPBindManager(opts)
	if err := mgr.Start(); err != nil {
		return nil, err
	}
	return mgr, nil
}

// Start validates all rules (Fail-Closed) and opens all private-interface listeners atomically.
func (m *MultiIPBindManager) Start() error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return errors.New("多 IP 源地址绑定服务已启动")
	}
	if m.closed {
		m.mu.Unlock()
		return errors.New("多 IP 源地址绑定服务已关闭")
	}
	m.mu.Unlock()

	if len(m.opts.Rules) == 0 {
		return nil
	}
	if len(m.authToken) < MinMultiIPBindAuthTokenLen {
		return fmt.Errorf("安全策略拒绝：多 IP 源地址绑定服务必须配置不少于 %d 位的鉴权令牌", MinMultiIPBindAuthTokenLen)
	}

	hostIPs := m.opts.HostIPv4Set
	if hostIPs == nil {
		hostIPs = HostInterfaceIPv4Set()
	}
	if err := ValidateMultiIPBindRules(m.opts.Rules, hostIPs); err != nil {
		return err
	}

	dialerFn := m.opts.dialerOverrideForTest
	if dialerFn == nil {
		dialerFn = NewSourceBoundDialer
	}

	entries := make([]*multiIPBindEntry, 0, len(m.opts.Rules))
	cleanupEntries := func() {
		for _, e := range entries {
			if e.listener != nil {
				_ = e.listener.Close()
			}
		}
	}

	for i, r := range m.opts.Rules {
		name := strings.TrimSpace(r.Name)
		if name == "" {
			name = fmt.Sprintf("slot-%d", i+1)
		}
		cleanListenIP, err := ValidateHeadlessBindIP(r.ListenIP)
		if err != nil {
			cleanupEntries()
			return err
		}
		dialer, err := dialerFn(r.SourceIPv4, m.dialTimeout)
		if err != nil {
			cleanupEntries()
			return fmt.Errorf("多 IP 规则 [%s] 构建源地址拨号器失败: %w", name, err)
		}
		addr := net.JoinHostPort(cleanListenIP, strconv.Itoa(r.ListenPort))
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			cleanupEntries()
			return fmt.Errorf("多 IP 规则 [%s] 监听 %s 失败: %w", name, addr, err)
		}
		entries = append(entries, &multiIPBindEntry{
			name:       name,
			listenAddr: ln.Addr().String(),
			sourceIPv4: strings.TrimSpace(r.SourceIPv4),
			active:     true,
			listener:   ln,
			dialer:     dialer,
		})
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cleanupEntries()
		return errors.New("多 IP 源地址绑定服务已关闭")
	}
	m.entries = entries
	m.started = true
	m.mu.Unlock()

	for _, entry := range entries {
		m.listenerWG.Add(1)
		go m.acceptLoop(entry)
	}
	return nil
}

// Summaries returns a read-only, secret-free snapshot of configured listeners.
func (m *MultiIPBindManager) Summaries() []MultiIPBindSummary {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.entries) == 0 {
		return nil
	}
	out := make([]MultiIPBindSummary, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, MultiIPBindSummary{
			Name:       e.name,
			ListenAddr: e.listenAddr,
			SourceIPv4: e.sourceIPv4,
			Active:     e.active && !m.closed,
		})
	}
	return out
}

// Shutdown gracefully stops all listeners, force-closes active tunnel connections,
// and waits for all goroutines to exit until ctx expires.
func (m *MultiIPBindManager) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	if m.baseCancel != nil {
		m.baseCancel()
	}

	m.mu.Lock()
	m.closed = true
	listeners := make([]net.Listener, 0, len(m.entries))
	for _, e := range m.entries {
		e.active = false
		if e.listener != nil {
			listeners = append(listeners, e.listener)
		}
	}
	conns := make([]net.Conn, 0, len(m.activeConns))
	for c := range m.activeConns {
		conns = append(conns, c)
	}
	m.mu.Unlock()

	for _, ln := range listeners {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}

	done := make(chan struct{})
	go func() {
		m.listenerWG.Wait()
		m.connWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *MultiIPBindManager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *MultiIPBindManager) trackConn(c net.Conn) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.activeConns[c] = struct{}{}
	return true
}

func (m *MultiIPBindManager) untrackConn(c net.Conn) {
	m.mu.Lock()
	delete(m.activeConns, c)
	m.mu.Unlock()
}

func (m *MultiIPBindManager) acceptLoop(entry *multiIPBindEntry) {
	defer m.listenerWG.Done()
	for {
		conn, err := entry.listener.Accept()
		if err != nil {
			if m.isClosed() || errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if !m.trackConn(conn) {
			_ = conn.Close()
			return
		}
		m.connWG.Add(1)
		go func(c net.Conn) {
			defer m.connWG.Done()
			defer func() {
				m.untrackConn(c)
				_ = c.Close()
			}()
			m.handleConn(entry, c)
		}(conn)
	}
}

func (m *MultiIPBindManager) handleConn(entry *multiIPBindEntry, conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(m.headerTimeout))
	br := bufio.NewReaderSize(conn, 8192)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	defer func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	}()

	if req.Method != http.MethodConnect {
		writeRawHTTPResponse(conn, http.StatusMethodNotAllowed, "Method Not Allowed", "")
		return
	}

	if !checkMultiIPProxyAuth(req.Header.Get("Proxy-Authorization"), m.authToken) {
		writeRawHTTPResponse(conn, http.StatusProxyAuthRequired, "Proxy Authentication Required",
			"Proxy-Authenticate: Basic realm=\"cairn-source-bind\"\r\n")
		return
	}

	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	default:
		writeRawHTTPResponse(conn, http.StatusServiceUnavailable, "Service Unavailable", "")
		return
	}

	host, portStr, err := net.SplitHostPort(strings.TrimSpace(req.Host))
	if err != nil || strings.TrimSpace(host) == "" {
		writeRawHTTPResponse(conn, http.StatusBadRequest, "Bad Request", "")
		return
	}
	portNum, pErr := strconv.Atoi(portStr)
	if pErr != nil || portNum < 1 || portNum > 65535 {
		writeRawHTTPResponse(conn, http.StatusBadRequest, "Bad Request", "")
		return
	}

	dialCtx, dialCancel := context.WithTimeout(m.baseCtx, m.dialTimeout)
	targetIPv4, ssrfBlocked, resolveErr := m.resolveAndValidateTargetIPv4(dialCtx, host)
	if ssrfBlocked {
		dialCancel()
		writeRawHTTPResponse(conn, http.StatusForbidden, "Forbidden", "")
		return
	}
	if resolveErr != nil {
		dialCancel()
		writeRawHTTPResponse(conn, http.StatusBadGateway, "Bad Gateway", "")
		return
	}

	targetAddr := net.JoinHostPort(targetIPv4.String(), portStr)
	upstream, dialErr := entry.dialer.DialContext(dialCtx, "tcp4", targetAddr)
	dialCancel()
	if dialErr != nil {
		writeRawHTTPResponse(conn, http.StatusBadGateway, "Bad Gateway", "")
		return
	}
	if !m.trackConn(upstream) {
		_ = upstream.Close()
		return
	}
	defer func() {
		m.untrackConn(upstream)
		_ = upstream.Close()
	}()

	_ = conn.SetReadDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(upstream, br)
		closeWriteSide(upstream)
	}()
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(conn, upstream)
		closeWriteSide(conn)
	}()
	pipeWG.Wait()
}

func (m *MultiIPBindManager) resolveAndValidateTargetIPv4(ctx context.Context, host string) (targetIPv4 net.IP, ssrfBlocked bool, err error) {
	cleanHost := strings.Trim(strings.TrimSpace(host), "[]")
	var ips []net.IP
	if parsed := net.ParseIP(cleanHost); parsed != nil {
		ips = []net.IP{parsed}
	} else {
		ips, err = m.resolver.LookupIP(ctx, "ip", cleanHost)
		if err != nil || len(ips) == 0 {
			if err == nil {
				err = errors.New("DNS resolved no addresses")
			}
			return nil, false, err
		}
	}

	var firstIPv4 net.IP
	for _, ip := range ips {
		if !m.opts.allowPrivateTargetForTest && isForbiddenOutboundTargetIP(ip) {
			return nil, true, fmt.Errorf("target IP %s blocked by SSRF policy", ip.String())
		}
		if firstIPv4 == nil {
			if ip4 := ip.To4(); ip4 != nil {
				firstIPv4 = ip4
			}
		}
	}
	if firstIPv4 == nil {
		return nil, false, errors.New("no routable IPv4 target address")
	}
	return firstIPv4, false, nil
}

// isForbiddenOutboundTargetIP enforces strict SSRF protection on outbound CONNECT destinations.
// Blocks loopback, link-local, RFC1918, RFC6598 CGNAT, IPv6 ULA, unspecified, broadcast, and multicast.
func isForbiddenOutboundTargetIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 0 || ip4.Equal(net.IPv4bcast) {
			return true
		}
		return ip4.IsUnspecified() ||
			ip4.IsLoopback() ||
			ip4.IsMulticast() ||
			ip4.IsLinkLocalUnicast() ||
			ip4.IsLinkLocalMulticast() ||
			IsPrivateOrMeshIP(ip4)
	}
	return ip.IsUnspecified() ||
		ip.IsLoopback() ||
		ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		IsPrivateOrMeshIP(ip)
}

func checkMultiIPProxyAuth(headerVal, expectedToken string) bool {
	if expectedToken == "" {
		return false
	}
	raw := strings.TrimSpace(headerVal)
	if raw == "" {
		return false
	}
	sp := strings.IndexByte(raw, ' ')
	if sp <= 0 {
		return false
	}
	scheme := strings.ToLower(strings.TrimSpace(raw[:sp]))
	cred := strings.TrimSpace(raw[sp+1:])
	if cred == "" {
		return false
	}
	switch scheme {
	case "bearer":
		return constantTimeStringEqual(cred, expectedToken)
	case "basic":
		decoded, err := base64.StdEncoding.DecodeString(cred)
		if err != nil {
			return false
		}
		parts := strings.SplitN(string(decoded), ":", 2)
		if len(parts) != 2 {
			return false
		}
		return constantTimeStringEqual(parts[1], expectedToken) || constantTimeStringEqual(parts[0], expectedToken)
	default:
		return false
	}
}

func constantTimeStringEqual(a, b string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func writeRawHTTPResponse(conn net.Conn, status int, text, extraHeaders string) {
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\n%sConnection: close\r\nContent-Length: 0\r\n\r\n", status, text, extraHeaders)
}

func closeWriteSide(c net.Conn) {
	if tc, ok := c.(interface{ CloseWrite() error }); ok {
		_ = tc.CloseWrite()
	}
}
