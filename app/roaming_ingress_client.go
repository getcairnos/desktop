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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// Unified Cairn Roaming Ingress rejection reason headers (X-Cairn-Reason).
	IngressReasonSlotPinTripped    = "SLOT_PIN_TRIPPED"
	IngressReasonSlotOffline       = "SLOT_OFFLINE"
	IngressReasonAuthRevoked       = "AUTH_REVOKED"
	IngressReasonConnLimitExceeded = "CONN_LIMIT_EXCEEDED"
	IngressReasonHeartbeatTimeout  = "TUNNEL_HEARTBEAT_TIMEOUT"

	DefaultIngressHeartbeatInterval = 3 * time.Second
	DefaultIngressHeartbeatTimeout  = 2 * time.Second
	DefaultIngressHeartbeatMaxFails = 2
	DefaultIngressDialTimeout       = 8 * time.Second

	// maxIngressHandshakeHeaderBytes caps HTTP CONNECT response header bytes to prevent OOM DoS.
	maxIngressHandshakeHeaderBytes = 16 * 1024
)

// IngressConnectError represents a structured rejection from the home Cairn Router's Roaming Ingress.
// Callers MUST NEVER fall back to local direct internet when receiving this error.
type IngressConnectError struct {
	StatusCode int
	Reason     string
	Detail     string
}

func (e *IngressConnectError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("roaming ingress rejected (HTTP %d, reason=%s): %s", e.StatusCode, e.Reason, e.Detail)
	}
	return fmt.Sprintf("roaming ingress rejected (HTTP %d, reason=%s)", e.StatusCode, e.Reason)
}

// prefixReaderConn delivers any already-buffered tunnel bytes read ahead during HTTP CONNECT
// parsing before seamlessly switching to unlimited reads directly from the underlying raw net.Conn.
type prefixReaderConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixReaderConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		if len(c.prefix) == 0 {
			c.prefix = nil
		}
		return n, nil
	}
	return c.Conn.Read(p)
}

func unwrapTCPConn(conn net.Conn) *net.TCPConn {
	for conn != nil {
		switch v := conn.(type) {
		case *net.TCPConn:
			return v
		case *prefixReaderConn:
			conn = v.Conn
		case *trackedProtectedConn:
			conn = v.Conn
		default:
			return nil
		}
	}
	return nil
}

func containsHeaderControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\r' || b == '\n' || b == 0 {
			return true
		}
	}
	return false
}

// trackedProtectedConn automatically unregisters itself from activeProtectedConns upon Close().
type trackedProtectedConn struct {
	net.Conn
	client *RoamingIngressClient
	id     uint64
	once   sync.Once
}

func (c *trackedProtectedConn) Close() error {
	var err error
	c.once.Do(func() {
		if c.client != nil {
			c.client.untrackProtectedConn(c.id)
		}
		if tc := unwrapTCPConn(c.Conn); tc != nil {
			_ = tc.SetLinger(0)
		}
		err = c.Conn.Close()
	})
	return err
}

// RoamingIngressConfig holds the endpoint and auth credentials for the home router's Roaming Ingress.
type RoamingIngressConfig struct {
	IngressAddr string // e.g. "127.0.0.1:18080" or "10.126.126.1:18443"
	ClientID    string
	Token       string
}

// RoamingIngressClient implements the PC-side Cairn Roaming Ingress CONNECT client,
// active protected connection tracking (for instant RST/Close on Fail-Closed),
// and the 3s x 2 consecutive-timeout tunnel heartbeat watchdog.
type RoamingIngressClient struct {
	mu           sync.RWMutex
	cfg          RoamingIngressConfig
	engine       *RoamingAIGuardEngine
	dialerFn     func(ctx context.Context, network, address string) (net.Conn, error)
	probeFn      func(ctx context.Context) error
	onFailClosed func(reason string)
	onRecovered  func()

	heartbeatInterval time.Duration
	heartbeatTimeout  time.Duration
	heartbeatMaxFails int

	connMu               sync.Mutex
	nextConnID           uint64
	activeProtectedConns map[uint64]net.Conn

	hbCancel           context.CancelFunc
	hbDone             chan struct{}
	consecutiveFails   atomic.Int32
	authRevoked        atomic.Bool
	lastHeartbeatOKAt  time.Time
	lastHeartbeatError string
	resetCount         atomic.Int64
}

// NewRoamingIngressClient constructs a RoamingIngressClient bound to engine.
func NewRoamingIngressClient(cfg RoamingIngressConfig, engine *RoamingAIGuardEngine) *RoamingIngressClient {
	c := &RoamingIngressClient{
		cfg:                  cfg,
		engine:               engine,
		heartbeatInterval:    DefaultIngressHeartbeatInterval,
		heartbeatTimeout:     DefaultIngressHeartbeatTimeout,
		heartbeatMaxFails:    DefaultIngressHeartbeatMaxFails,
		activeProtectedConns: make(map[uint64]net.Conn, 64),
	}
	c.dialerFn = (&net.Dialer{Timeout: DefaultIngressDialTimeout, KeepAlive: 30 * time.Second}).DialContext
	c.probeFn = c.defaultHeartbeatProbe
	return c
}

// UpdateConfig hot-updates the ingress target address and authentication token.
func (c *RoamingIngressClient) UpdateConfig(cfg RoamingIngressConfig) {
	c.mu.Lock()
	c.cfg = cfg
	c.mu.Unlock()
	if strings.TrimSpace(cfg.Token) != "" {
		c.authRevoked.Store(false)
	}
}

// SetCallbacks registers optional Fail-Closed (tray alert + WFP push) and tunnel recovery callbacks.
func (c *RoamingIngressClient) SetCallbacks(onFailClosed func(reason string), onRecovered func()) {
	c.mu.Lock()
	c.onFailClosed = onFailClosed
	c.onRecovered = onRecovered
	c.mu.Unlock()
}

// TrackProtectedConn registers an established protected AI connection so Fail-Closed can
// instantaneously terminate/RST all live long-lived streams.
func (c *RoamingIngressClient) TrackProtectedConn(conn net.Conn) net.Conn {
	if conn == nil {
		return nil
	}
	c.connMu.Lock()
	c.nextConnID++
	id := c.nextConnID
	tc := &trackedProtectedConn{Conn: conn, client: c, id: id}
	c.activeProtectedConns[id] = tc
	c.connMu.Unlock()
	return tc
}

func (c *RoamingIngressClient) untrackProtectedConn(id uint64) {
	c.connMu.Lock()
	delete(c.activeProtectedConns, id)
	c.connMu.Unlock()
}

// ActiveProtectedConnCount returns the number of currently tracked protected AI connections.
func (c *RoamingIngressClient) ActiveProtectedConnCount() int {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return len(c.activeProtectedConns)
}

// ResetActiveProtectedConns atomically detaches and forcefully closes (TCP RST where supported)
// every active protected AI connection. Returns the number of connections terminated.
func (c *RoamingIngressClient) ResetActiveProtectedConns() int {
	c.connMu.Lock()
	conns := make([]net.Conn, 0, len(c.activeProtectedConns))
	for id, conn := range c.activeProtectedConns {
		conns = append(conns, conn)
		delete(c.activeProtectedConns, id)
	}
	c.connMu.Unlock()

	for _, conn := range conns {
		_ = conn.Close()
	}
	if len(conns) > 0 {
		c.resetCount.Add(int64(len(conns)))
	}
	return len(conns)
}

// TriggerFailClosed transitions the guard engine into ROAMING_FAIL_CLOSED, destroys all
// active protected connections, and notifies the caller (tray alert + WFP push).
func (c *RoamingIngressClient) TriggerFailClosed(reason string) {
	if reason == IngressReasonSlotPinTripped && c.engine != nil {
		c.engine.SetSlotPinTripped(true)
	}
	if reason == IngressReasonAuthRevoked {
		c.authRevoked.Store(true)
	}
	if c.engine != nil {
		c.engine.UpdateGuardState(GuardStateRoamingFailClosed)
	}
	c.ResetActiveProtectedConns()

	c.mu.RLock()
	cb := c.onFailClosed
	c.mu.RUnlock()
	if cb != nil {
		cb(reason)
	}
}

// DialTarget establishes a tunneled stream through the home Cairn Router's Roaming Ingress
// using HTTP CONNECT with X-Cairn-Client-ID, X-Cairn-App-ID, X-Cairn-Proto, and X-Cairn-Token.
// Never falls back to direct local egress on failure.
func (c *RoamingIngressClient) DialTarget(ctx context.Context, targetHost string, targetPort int, appID, proto string) (net.Conn, error) {
	if c.authRevoked.Load() {
		return nil, &IngressConnectError{StatusCode: http.StatusForbidden, Reason: IngressReasonAuthRevoked, Detail: "roaming auth revoked"}
	}
	host := strings.TrimSpace(targetHost)
	if host == "" || targetPort <= 0 || targetPort > 65535 {
		return nil, errors.New("roaming ingress: invalid target host/port")
	}
	cleanAppID := strings.TrimSpace(appID)
	cleanProto := strings.ToLower(strings.TrimSpace(proto))
	if cleanProto == "" {
		cleanProto = "tcp"
	}

	c.mu.RLock()
	cfg := c.cfg
	dialFn := c.dialerFn
	c.mu.RUnlock()

	// Strict CRLF / NUL header injection guard
	if containsHeaderControlChars(host) ||
		containsHeaderControlChars(cleanAppID) ||
		containsHeaderControlChars(cleanProto) ||
		containsHeaderControlChars(cfg.ClientID) ||
		containsHeaderControlChars(cfg.Token) {
		return nil, errors.New("roaming ingress: invalid control character in request header")
	}

	if strings.TrimSpace(cfg.IngressAddr) == "" {
		return nil, errors.New("roaming ingress: ingress address not configured")
	}
	if dialFn == nil {
		dialFn = (&net.Dialer{Timeout: DefaultIngressDialTimeout}).DialContext
	}

	rawConn, err := dialFn(ctx, "tcp", cfg.IngressAddr)
	if err != nil {
		return nil, fmt.Errorf("roaming ingress dial %s failed: %w", cfg.IngressAddr, err)
	}

	if dl, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(dl)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(DefaultIngressDialTimeout))
	}

	authority := net.JoinHostPort(host, fmt.Sprintf("%d", targetPort))
	var reqBuilder strings.Builder
	reqBuilder.WriteString("CONNECT ")
	reqBuilder.WriteString(authority)
	reqBuilder.WriteString(" HTTP/1.1\r\n")
	reqBuilder.WriteString("Host: ")
	reqBuilder.WriteString(authority)
	reqBuilder.WriteString("\r\n")
	if cfg.ClientID != "" {
		reqBuilder.WriteString("X-Cairn-Client-ID: ")
		reqBuilder.WriteString(cfg.ClientID)
		reqBuilder.WriteString("\r\n")
	}
	if cleanAppID != "" {
		reqBuilder.WriteString("X-Cairn-App-ID: ")
		reqBuilder.WriteString(cleanAppID)
		reqBuilder.WriteString("\r\n")
	}
	reqBuilder.WriteString("X-Cairn-Proto: ")
	reqBuilder.WriteString(cleanProto)
	reqBuilder.WriteString("\r\n")
	if cfg.Token != "" {
		reqBuilder.WriteString("X-Cairn-Token: ")
		reqBuilder.WriteString(cfg.Token)
		reqBuilder.WriteString("\r\n")
	}
	reqBuilder.WriteString("\r\n")

	if _, err := io.WriteString(rawConn, reqBuilder.String()); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("roaming ingress write CONNECT failed: %w", err)
	}

	// Cap CONNECT response header reading to maxIngressHandshakeHeaderBytes (16KB) to prevent OOM DoS.
	limited := io.LimitReader(rawConn, maxIngressHandshakeHeaderBytes+1)
	br := bufio.NewReaderSize(limited, 4096)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("roaming ingress read response failed: %w", err)
	}
	if limited.(*io.LimitedReader).N == 0 {
		_ = resp.Body.Close()
		_ = rawConn.Close()
		return nil, errors.New("roaming ingress response header exceeded 16KB limit")
	}
	// Clear handshake deadline once CONNECT response is parsed
	_ = rawConn.SetDeadline(time.Time{})

	reason := strings.ToUpper(strings.TrimSpace(resp.Header.Get("X-Cairn-Reason")))
	if resp.StatusCode != http.StatusOK {
		bodySnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		_ = rawConn.Close()

		if reason == "" && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			reason = IngressReasonAuthRevoked
		}
		if reason == IngressReasonSlotPinTripped || reason == IngressReasonAuthRevoked {
			// STRICT FAIL-CLOSED: immediately lock engine and reset all existing protected connections.
			c.TriggerFailClosed(reason)
		}
		return nil, &IngressConnectError{
			StatusCode: resp.StatusCode,
			Reason:     reason,
			Detail:     strings.TrimSpace(string(bodySnippet)),
		}
	}

	// Switch back to unlimited rawConn while preserving any tunnel payload bytes already buffered in br.
	var outConn net.Conn = rawConn
	if bufferedN := br.Buffered(); bufferedN > 0 {
		peeked, _ := br.Peek(bufferedN)
		if len(peeked) > 0 {
			prefix := make([]byte, len(peeked))
			copy(prefix, peeked)
			outConn = &prefixReaderConn{Conn: rawConn, prefix: prefix}
		}
	}
	return c.TrackProtectedConn(outConn), nil
}

// StartHeartbeat begins the 3s x 2 consecutive-timeout tunnel heartbeat loop.
func (c *RoamingIngressClient) StartHeartbeat() {
	c.StopHeartbeat()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	c.mu.Lock()
	c.hbCancel = cancel
	c.hbDone = done
	interval := c.heartbeatInterval
	c.mu.Unlock()
	if interval <= 0 {
		interval = DefaultIngressHeartbeatInterval
	}

	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.RunHeartbeatOnce(ctx)
			}
		}
	}()
}

// StopHeartbeat terminates the background heartbeat loop.
func (c *RoamingIngressClient) StopHeartbeat() {
	c.mu.Lock()
	cancel := c.hbCancel
	done := c.hbDone
	c.hbCancel = nil
	c.hbDone = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// RunHeartbeatOnce executes a single tunnel heartbeat check.
// Two consecutive timeouts/failures immediately trigger ROAMING_FAIL_CLOSED and reset active protected connections.
func (c *RoamingIngressClient) RunHeartbeatOnce(ctx context.Context) bool {
	c.mu.RLock()
	probe := c.probeFn
	timeout := c.heartbeatTimeout
	maxFails := c.heartbeatMaxFails
	onRecovered := c.onRecovered
	c.mu.RUnlock()

	if timeout <= 0 {
		timeout = DefaultIngressHeartbeatTimeout
	}
	if maxFails <= 0 {
		maxFails = DefaultIngressHeartbeatMaxFails
	}
	if probe == nil {
		return true
	}

	pCtx, cancel := context.WithTimeout(ctx, timeout)
	err := probe(pCtx)
	cancel()

	if err != nil {
		fails := int(c.consecutiveFails.Add(1))
		c.mu.Lock()
		c.lastHeartbeatError = err.Error()
		c.mu.Unlock()
		if fails >= maxFails {
			c.TriggerFailClosed(IngressReasonHeartbeatTimeout)
		}
		return false
	}

	prevFails := c.consecutiveFails.Swap(0)
	c.mu.Lock()
	c.lastHeartbeatOKAt = time.Now()
	c.lastHeartbeatError = ""
	c.mu.Unlock()

	if prevFails >= int32(maxFails) && !c.authRevoked.Load() {
		if c.engine != nil && !c.engine.Status().SlotPinTripped {
			c.engine.UpdateGuardState(GuardStateRoamingConnected)
		}
		if onRecovered != nil {
			onRecovered()
		}
	}
	return true
}

func (c *RoamingIngressClient) defaultHeartbeatProbe(ctx context.Context) error {
	c.mu.RLock()
	addr := strings.TrimSpace(c.cfg.IngressAddr)
	dialFn := c.dialerFn
	c.mu.RUnlock()
	if addr == "" {
		return errors.New("ingress address empty")
	}
	if dialFn == nil {
		dialFn = (&net.Dialer{Timeout: DefaultIngressHeartbeatTimeout}).DialContext
	}
	conn, err := dialFn(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	_ = conn.Close()
	return nil
}

// RoamingPolicySlotHealth describes a router-anchored egress slot's health in /api/host/roaming-policy.
type RoamingPolicySlotHealth struct {
	SlotID       string `json:"slot_id"`
	SlotName     string `json:"slot_name,omitempty"`
	DisplayLabel string `json:"display_label,omitempty"`
	ExitIP       string `json:"exit_ip,omitempty"`
	ExitIPMasked string `json:"exit_ip_masked,omitempty"`
	Healthy      bool   `json:"healthy"`
	PinTripped   bool   `json:"pin_tripped"`
	PinReason    string `json:"pin_reason,omitempty"`
	PinTrippedR  string `json:"pin_tripped_reason,omitempty"`
}

// RoamingPolicyEcosystemFamily matches the router's PlatformEcosystemFamily wire shape.
type RoamingPolicyEcosystemFamily struct {
	ID      string   `json:"id"`
	Name    string   `json:"name,omitempty"`
	Domains []string `json:"domains"`
}

// RoamingPolicyPayload is the contract returned by GET /api/host/roaming-policy.
type RoamingPolicyPayload struct {
	Version             int                            `json:"version,omitempty"`
	ConfigVersion       int                            `json:"config_version,omitempty"`
	ETag                string                         `json:"etag,omitempty"`
	UpdatedAt           string                         `json:"updated_at,omitempty"`
	AnyPinTripped       bool                           `json:"any_pin_tripped"`
	EcosystemDomains    map[string][]string            `json:"ecosystem_domains,omitempty"`
	Ecosystems          []RoamingPolicyEcosystemFamily `json:"ecosystems,omitempty"`
	CustomProtectedExes []string                       `json:"custom_protected_exes,omitempty"`
	Slots               []RoamingPolicySlotHealth      `json:"slots,omitempty"`
	FixedSlots          []RoamingPolicySlotHealth      `json:"fixed_slots,omitempty"`
	GeoIPAttribution    string                         `json:"geoip_attribution,omitempty"`
}

func (p *RoamingPolicyPayload) normalizeRouterWireShape() {
	if p == nil {
		return
	}
	if len(p.Ecosystems) > 0 {
		if p.EcosystemDomains == nil {
			p.EcosystemDomains = make(map[string][]string, len(p.Ecosystems))
		}
		for _, fam := range p.Ecosystems {
			id := strings.ToLower(strings.TrimSpace(fam.ID))
			if id == "" || len(fam.Domains) == 0 {
				continue
			}
			if _, exists := p.EcosystemDomains[id]; !exists {
				p.EcosystemDomains[id] = append([]string(nil), fam.Domains...)
			}
		}
	}
	if len(p.FixedSlots) > 0 && len(p.Slots) == 0 {
		p.Slots = append([]RoamingPolicySlotHealth(nil), p.FixedSlots...)
	}
}

// GetRoamingPolicyCachePath returns %LOCALAPPDATA%\Cairn\roaming_policy.json.
func GetRoamingPolicyCachePath() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "roaming_policy.json")
}

// RoamingPolicySyncer consumes GET /api/host/roaming-policy with ETag caching, persists to
// %LOCALAPPDATA%\Cairn\roaming_policy.json, hot-updates RoamingAIGuardEngine, and triggers
// Fail-Closed immediately on any_pin_tripped or 403 AUTH_REVOKED.
type RoamingPolicySyncer struct {
	mu           sync.Mutex
	cachePath    string
	etag         string
	lastPolicy   *RoamingPolicyPayload
	httpClient   *http.Client
	engine       *RoamingAIGuardEngine
	ingress      *RoamingIngressClient
	onFailClosed func(reason string)
}

func NewRoamingPolicySyncer(cachePath string, engine *RoamingAIGuardEngine, ingress *RoamingIngressClient) *RoamingPolicySyncer {
	if strings.TrimSpace(cachePath) == "" {
		cachePath = GetRoamingPolicyCachePath()
	}
	s := &RoamingPolicySyncer{
		cachePath: cachePath,
		httpClient: &http.Client{
			Timeout: 6 * time.Second,
			Transport: &http.Transport{
				Proxy: nil,
			},
		},
		engine:  engine,
		ingress: ingress,
	}
	s.loadCacheFromDisk()
	return s
}

func (s *RoamingPolicySyncer) SetOnFailClosed(fn func(reason string)) {
	s.mu.Lock()
	s.onFailClosed = fn
	s.mu.Unlock()
}

func (s *RoamingPolicySyncer) loadCacheFromDisk() {
	data, err := os.ReadFile(s.cachePath)
	if err != nil || len(data) == 0 {
		return
	}
	var pol RoamingPolicyPayload
	if err := json.Unmarshal(stripUTF8BOM(data), &pol); err != nil {
		return
	}
	s.lastPolicy = &pol
	s.etag = strings.TrimSpace(pol.ETag)
	s.applyPolicyToEngine(&pol, false)
}

func (s *RoamingPolicySyncer) saveCacheToDisk(pol *RoamingPolicyPayload) error {
	if pol == nil || strings.TrimSpace(s.cachePath) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.cachePath), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(pol, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d.%d", s.cachePath, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmp, s.cachePath); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(s.cachePath, b, 0600)
	}
	return nil
}

func (s *RoamingPolicySyncer) triggerFailClosed(reason string) {
	if s.ingress != nil {
		s.ingress.TriggerFailClosed(reason)
	} else if s.engine != nil {
		if reason == IngressReasonSlotPinTripped {
			s.engine.SetSlotPinTripped(true)
		}
		s.engine.UpdateGuardState(GuardStateRoamingFailClosed)
	}
	s.mu.Lock()
	cb := s.onFailClosed
	s.mu.Unlock()
	if cb != nil {
		cb(reason)
	}
}

func (s *RoamingPolicySyncer) applyPolicyToEngine(pol *RoamingPolicyPayload, triggerOnPin bool) {
	if pol == nil || s.engine == nil {
		return
	}
	if len(pol.EcosystemDomains) > 0 {
		s.engine.UpdateEcosystemDomains(pol.EcosystemDomains, true)
	}
	if pol.CustomProtectedExes != nil {
		s.engine.SetCustomProtectedExes(pol.CustomProtectedExes)
	}
	anyTripped := pol.AnyPinTripped
	if !anyTripped {
		for _, sl := range pol.Slots {
			if sl.PinTripped {
				anyTripped = true
				break
			}
		}
	}
	s.engine.SetSlotPinTripped(anyTripped)
	if anyTripped && triggerOnPin {
		s.triggerFailClosed(IngressReasonSlotPinTripped)
	}
}

// SyncOnce fetches GET <baseURL>/api/host/roaming-policy using ETag conditional GET.
// Returns (updated, error). On 403 AUTH_REVOKED or any_pin_tripped, immediately trips Fail-Closed.
func (s *RoamingPolicySyncer) SyncOnce(ctx context.Context, baseURL, token string) (bool, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return false, errors.New("roaming policy sync: empty base URL")
	}

	s.mu.Lock()
	etag := s.etag
	client := s.httpClient
	s.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/host/roaming-policy", nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
		req.Header.Set("X-Cairn-Token", strings.TrimSpace(token))
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return false, nil
	}

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	reasonHdr := strings.ToUpper(strings.TrimSpace(resp.Header.Get("X-Cairn-Reason")))
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
		if reasonHdr == IngressReasonAuthRevoked || strings.Contains(strings.ToUpper(string(body)), IngressReasonAuthRevoked) || resp.StatusCode == http.StatusForbidden {
			s.triggerFailClosed(IngressReasonAuthRevoked)
			return false, &IngressConnectError{
				StatusCode: resp.StatusCode,
				Reason:     IngressReasonAuthRevoked,
				Detail:     strings.TrimSpace(string(body)),
			}
		}
		return false, fmt.Errorf("roaming policy sync unauthorized (HTTP %d)", resp.StatusCode)
	}

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("roaming policy sync failed (HTTP %d)", resp.StatusCode)
	}

	var pol RoamingPolicyPayload
	if err := json.Unmarshal(stripUTF8BOM(body), &pol); err != nil {
		return false, fmt.Errorf("roaming policy decode failed: %w", err)
	}
	pol.normalizeRouterWireShape()
	if respETag := strings.TrimSpace(resp.Header.Get("ETag")); respETag != "" {
		pol.ETag = respETag
	}

	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	s.mu.Lock()
	s.etag = pol.ETag
	s.lastPolicy = &pol
	s.mu.Unlock()

	if ctx.Err() == nil {
		_ = s.saveCacheToDisk(&pol)
	}
	s.applyPolicyToEngine(&pol, true)
	return true, nil
}
