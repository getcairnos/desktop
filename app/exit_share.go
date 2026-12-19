package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ExitShareScheme                = "cairn-exit://"
	ExitShareVersionPrefix         = "v1."
	DefaultExitSharePort           = 18790
	DefaultExitShareUser           = "cairn"
	DefaultExitShareMaxConns       = 256
	DefaultExitShareBaseUpMbps     = 50.0
	DefaultExitShareSmartCapMbps   = 30.0
	DefaultExitShareManualUpMbps   = 15.0
	DefaultExitShareManualDownMbps = 50.0
	DefaultExitShareDailyQuotaGB   = 20.0
	DefaultExitShareQuotaFloorMbps = 2.0
	DefaultExitShareHighLoadWindow = 15 * time.Minute
	DefaultExitShareTTLHours       = 24
	DefaultExitClientReadyWindow   = 35 * time.Second
	DefaultExitClientProbeTick     = 600 * time.Millisecond

	ExitShareModeSmart  = "smart"
	ExitShareModeManual = "manual"

	ExitClientStateIdle       = "idle"
	ExitClientStateConnecting = "connecting"
	ExitClientStateConnected  = "connected"
	ExitClientStateError      = "error"
)

var DefaultExitSharePeers = []string{
	"wss://public.easytier.top:11012",
	"tcp://public.easytier.top:11010",
}

// ExitSharePayload matches the router-side 1-line broadband exit share schema:
// cairn-exit://v1.<base64url-no-pad(JSON)>
type ExitSharePayload struct {
	Version       int      `json:"v"`
	Type          string   `json:"type"`
	Scope         string   `json:"scope,omitempty"`
	Label         string   `json:"label,omitempty"`
	NetworkName   string   `json:"network_name"`
	NetworkSecret string   `json:"network_secret"`
	Peers         []string `json:"peers"`
	ExitSocksHost string   `json:"exit_socks_host"`
	ExitSocksPort int      `json:"exit_socks_port"`
	ExitUser      string   `json:"exit_user"`
	ExitPass      string   `json:"exit_pass"`
	ExpiresAt     int64    `json:"expires_at"`
}

// EncodeExitShareCode encodes an ExitSharePayload into cairn-exit://v1.<base64url-no-pad(JSON)>.
func EncodeExitShareCode(p ExitSharePayload) (string, error) {
	if p.Version == 0 {
		p.Version = 1
	}
	if strings.TrimSpace(p.Type) == "" {
		p.Type = "exit_share"
	}
	if strings.TrimSpace(p.Scope) == "" {
		p.Scope = "exit_only"
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return ExitShareScheme + ExitShareVersionPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// ParseExitShareCode parses and validates a "cairn-exit://v1.<base64url-no-pad(JSON)>" code.
func ParseExitShareCode(raw string, now time.Time) (*ExitSharePayload, error) {
	if now.IsZero() {
		now = time.Now()
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("宽带共享码不能为空，请粘贴对方发来的 cairn-exit:// 共享码")
	}
	if len(trimmed) < len(ExitShareScheme) || !strings.EqualFold(trimmed[:len(ExitShareScheme)], ExitShareScheme) {
		return nil, fmt.Errorf("宽带共享码格式错误：必须以 %s 开头", ExitShareScheme)
	}
	rest := trimmed[len(ExitShareScheme):]
	rest = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, rest)
	if len(rest) <= len(ExitShareVersionPrefix) || !strings.EqualFold(rest[:len(ExitShareVersionPrefix)], ExitShareVersionPrefix) {
		return nil, fmt.Errorf("宽带共享码版本前缀无效：必须以 %s%s 开头", ExitShareScheme, ExitShareVersionPrefix)
	}
	encoded := strings.TrimRight(rest[len(ExitShareVersionPrefix):], "=")
	if encoded == "" {
		return nil, fmt.Errorf("宽带共享码内容为空，请让对方重新复制完整的共享码")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("宽带共享码解码失败，请确认已完整复制（未被截断或夹杂多余文字）")
	}

	var payload ExitSharePayload
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return nil, fmt.Errorf("宽带共享码 JSON 内容无效，请让对方重新生成")
	}

	payload.Type = strings.TrimSpace(payload.Type)
	payload.Scope = strings.TrimSpace(payload.Scope)
	payload.Label = strings.TrimSpace(payload.Label)
	payload.NetworkName = strings.TrimSpace(payload.NetworkName)
	payload.NetworkSecret = strings.TrimSpace(payload.NetworkSecret)
	payload.ExitSocksHost = strings.TrimSpace(payload.ExitSocksHost)
	payload.ExitUser = strings.TrimSpace(payload.ExitUser)
	payload.ExitPass = strings.TrimSpace(payload.ExitPass)

	cleanPeers := make([]string, 0, len(payload.Peers))
	for _, p := range payload.Peers {
		if cp := strings.TrimSpace(p); cp != "" {
			cleanPeers = append(cleanPeers, cp)
		}
	}
	payload.Peers = cleanPeers

	if payload.Version != 1 {
		return nil, fmt.Errorf("不支持的宽带共享码版本（v=%d），请升级成蹊电脑助手后重试", payload.Version)
	}
	if payload.Type != "exit_share" {
		return nil, fmt.Errorf("宽带共享码类型无效（type=%s）", payload.Type)
	}
	if payload.NetworkName == "" {
		return nil, fmt.Errorf("宽带共享码缺少组网名称（network_name）")
	}
	if payload.NetworkSecret == "" {
		return nil, fmt.Errorf("宽带共享码缺少组网密钥（network_secret）")
	}
	if len(payload.Peers) == 0 {
		return nil, fmt.Errorf("宽带共享码缺少中继节点地址（peers）")
	}
	if payload.ExitSocksHost == "" {
		return nil, fmt.Errorf("宽带共享码缺少出口代理地址（exit_socks_host）")
	}
	if payload.ExitSocksPort <= 0 || payload.ExitSocksPort > 65535 {
		return nil, fmt.Errorf("宽带共享码出口端口无效（exit_socks_port=%d）", payload.ExitSocksPort)
	}
	if payload.ExitUser == "" || payload.ExitPass == "" {
		return nil, fmt.Errorf("宽带共享码缺少代理鉴权凭据（exit_user / exit_pass）")
	}
	if payload.Label == "" {
		payload.Label = "远端共享宽带"
	}
	if payload.ExpiresAt <= 0 || payload.ExpiresAt <= now.Unix() {
		return nil, fmt.Errorf("该宽带共享码已过期，请让对方重新生成")
	}
	return &payload, nil
}

// DetectUniversalCodeType identifies the protocol scheme of a pasted Cairn code.
// Returns "roam", "assist", "exit", or "" if unrecognized.
func DetectUniversalCodeType(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, strings.ToLower(RoamingInviteScheme)):
		return "roam"
	case strings.HasPrefix(lower, strings.ToLower(RemoteAssistScheme)):
		return "assist"
	case strings.HasPrefix(lower, strings.ToLower(ExitShareScheme)):
		return "exit"
	default:
		return ""
	}
}

// ============================================================================
// Private / Reserved IP Blocking (100% LAN & Loopback Isolation)
// ============================================================================

var blockedExitPrefixes = []netip.Prefix{
	// IPv4 private, loopback, link-local, CGNAT, unspecified, multicast, reserved
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	// IPv6 unspecified, loopback, unique local, link-local, multicast
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// IsBlockedExitIP returns true if the IP belongs to any private, loopback, link-local,
// CGNAT, multicast, or reserved range (including IPv4-mapped IPv6 addresses).
func IsBlockedExitIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok || !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	for _, pfx := range blockedExitPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// ============================================================================
// Bidirectional Token Bucket + Smart Adaptive & Anti-PCDN Bandwidth Governor
// ============================================================================

// ExitTokenBucket is a pure-Go thread-safe byte token bucket limiter.
type ExitTokenBucket struct {
	mu              sync.Mutex
	rateBytesPerSec float64
	burstBytes      float64
	tokens          float64
	last            time.Time
	nowFn           func() time.Time
}

func NewExitTokenBucket(mbps float64, nowFn func() time.Time) *ExitTokenBucket {
	if nowFn == nil {
		nowFn = time.Now
	}
	b := &ExitTokenBucket{
		nowFn: nowFn,
		last:  nowFn(),
	}
	b.SetRateMbps(mbps)
	return b
}

func (b *ExitTokenBucket) SetRateMbps(mbps float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if mbps <= 0 {
		b.rateBytesPerSec = 0
		b.burstBytes = 0
		b.tokens = 0
		return
	}
	rate := mbps * 1_000_000.0 / 8.0
	burst := rate * 0.25
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	if burst > 2*1024*1024 {
		burst = 2 * 1024 * 1024
	}
	b.rateBytesPerSec = rate
	b.burstBytes = burst
	if b.tokens > burst || b.tokens == 0 {
		b.tokens = burst
	}
}

func (b *ExitTokenBucket) RateMbps() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rateBytesPerSec * 8.0 / 1_000_000.0
}

func (b *ExitTokenBucket) WaitN(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	remaining := n
	for remaining > 0 {
		b.mu.Lock()
		rate := b.rateBytesPerSec
		if rate <= 0 {
			b.mu.Unlock()
			return nil
		}
		now := b.nowFn()
		elapsed := now.Sub(b.last).Seconds()
		if elapsed > 0 {
			b.tokens += elapsed * rate
			if b.tokens > b.burstBytes {
				b.tokens = b.burstBytes
			}
			b.last = now
		}
		chunk := remaining
		maxChunk := int(b.burstBytes)
		if maxChunk < 1024 {
			maxChunk = 1024
		}
		if chunk > maxChunk {
			chunk = maxChunk
		}
		if b.tokens >= float64(chunk) {
			b.tokens -= float64(chunk)
			remaining -= chunk
			b.mu.Unlock()
			continue
		}
		deficit := float64(chunk) - b.tokens
		waitSec := deficit / rate
		b.tokens = 0
		remaining -= chunk
		b.mu.Unlock()

		waitDur := time.Duration(waitSec * float64(time.Second))
		if waitDur < time.Millisecond {
			waitDur = time.Millisecond
		}
		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// ExitShareStartConfig configures the local broadband exit sharing server.
type ExitShareStartConfig struct {
	Label          string   `json:"label,omitempty"`
	Port           int      `json:"port,omitempty"`
	Mode           string   `json:"mode,omitempty"` // "smart" | "manual"
	BaseUpMbps     float64  `json:"base_up_mbps,omitempty"`
	ManualUpMbps   float64  `json:"manual_up_mbps,omitempty"`   // 限制对方下载（保护我方上行）
	ManualDownMbps float64  `json:"manual_down_mbps,omitempty"` // 限制对方上传（保护我方下行）
	DailyQuotaGB   float64  `json:"daily_quota_gb,omitempty"`
	MaxConns       int      `json:"max_conns,omitempty"`
	TTLHours       int      `json:"ttl_hours,omitempty"`
	Peers          []string `json:"peers,omitempty"`
}

func normalizeExitShareStartConfig(cfg ExitShareStartConfig) ExitShareStartConfig {
	cfg.Label = strings.TrimSpace(cfg.Label)
	if cfg.Label == "" {
		host := strings.TrimSpace(os.Getenv("COMPUTERNAME"))
		if host == "" {
			if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
				host = strings.TrimSpace(h)
			} else {
				host = "本机电脑"
			}
		}
		cfg.Label = host + " 宽带出口"
	}
	if cfg.Port < 0 || cfg.Port > 65535 {
		cfg.Port = DefaultExitSharePort
	}
	if cfg.Port == 0 {
		cfg.Port = DefaultExitSharePort
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode != ExitShareModeManual {
		cfg.Mode = ExitShareModeSmart
	}
	if cfg.BaseUpMbps <= 0 {
		cfg.BaseUpMbps = DefaultExitShareBaseUpMbps
	}
	if cfg.ManualUpMbps <= 0 {
		cfg.ManualUpMbps = DefaultExitShareManualUpMbps
	}
	if cfg.ManualDownMbps <= 0 {
		cfg.ManualDownMbps = DefaultExitShareManualDownMbps
	}
	if cfg.DailyQuotaGB <= 0 {
		cfg.DailyQuotaGB = DefaultExitShareDailyQuotaGB
	}
	if cfg.MaxConns <= 0 {
		cfg.MaxConns = DefaultExitShareMaxConns
	}
	if cfg.TTLHours <= 0 {
		cfg.TTLHours = DefaultExitShareTTLHours
	} else if cfg.TTLHours > 168 {
		cfg.TTLHours = 168
	}
	cleanPeers := make([]string, 0, len(cfg.Peers))
	for _, p := range cfg.Peers {
		if cp := strings.TrimSpace(p); cp != "" {
			cleanPeers = append(cleanPeers, cp)
		}
	}
	if len(cleanPeers) == 0 {
		cleanPeers = append([]string(nil), DefaultExitSharePeers...)
	}
	cfg.Peers = cleanPeers
	return cfg
}

// ExitBandwidthGovernor enforces smart adaptive host-priority yield and anti-PCDN rules
// (daily upload quota floor + 15-minute sustained high-upload 50% backoff).
type ExitBandwidthGovernor struct {
	mu sync.Mutex

	cfg            ExitShareStartConfig
	upBucket       *ExitTokenBucket
	downBucket     *ExitTokenBucket
	nowFn          func() time.Time
	highLoadWindow time.Duration

	dayKey            string
	todayUploadBytes  int64
	todayDownloadBytes int64
	quotaExceeded     bool

	hostBusyRatio     float64 // 0.0 (idle) .. 1.0 (saturated)
	highLoadSince     time.Time
	backoffActive     bool
	windowStart       time.Time
	windowUploadBytes int64

	effectiveUpMbps   float64
	effectiveDownMbps float64
}

func NewExitBandwidthGovernor(cfg ExitShareStartConfig, nowFn func() time.Time) *ExitBandwidthGovernor {
	if nowFn == nil {
		nowFn = time.Now
	}
	cfg = normalizeExitShareStartConfig(cfg)
	now := nowFn()
	g := &ExitBandwidthGovernor{
		cfg:            cfg,
		upBucket:       NewExitTokenBucket(DefaultExitShareSmartCapMbps, nowFn),
		downBucket:     NewExitTokenBucket(DefaultExitShareManualDownMbps, nowFn),
		nowFn:          nowFn,
		highLoadWindow: DefaultExitShareHighLoadWindow,
		dayKey:         now.Format("2006-01-02"),
		windowStart:    now,
	}
	g.recomputeLocked(now)
	return g
}

func (g *ExitBandwidthGovernor) SetHostBusyRatio(ratio float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	g.hostBusyRatio = ratio
	g.recomputeLocked(g.nowFn())
}

func (g *ExitBandwidthGovernor) RecordUpload(n int64) {
	if n <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.nowFn()
	g.rollDayLocked(now)
	g.todayUploadBytes += n
	g.windowUploadBytes += n

	// Evaluate sustained high-load window every >= 10 seconds
	elapsed := now.Sub(g.windowStart)
	if elapsed >= 10*time.Second {
		rateMbps := (float64(g.windowUploadBytes) * 8.0) / (elapsed.Seconds() * 1_000_000.0)
		g.evaluateHighLoadLocked(now, rateMbps)
		g.windowStart = now
		g.windowUploadBytes = 0
	}
	g.recomputeLocked(now)
}

// ObserveUploadRateMbps allows direct evaluation (and deterministic testing) of sustained high upload load.
func (g *ExitBandwidthGovernor) ObserveUploadRateMbps(now time.Time, rateMbps float64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rollDayLocked(now)
	g.evaluateHighLoadLocked(now, rateMbps)
	g.recomputeLocked(now)
}

func (g *ExitBandwidthGovernor) RecordDownload(n int64) {
	if n <= 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.nowFn()
	g.rollDayLocked(now)
	g.todayDownloadBytes += n
}

func (g *ExitBandwidthGovernor) rollDayLocked(now time.Time) {
	key := now.Format("2006-01-02")
	if key != g.dayKey {
		g.dayKey = key
		g.todayUploadBytes = 0
		g.todayDownloadBytes = 0
		g.quotaExceeded = false
		g.backoffActive = false
		g.highLoadSince = time.Time{}
	}
}

func (g *ExitBandwidthGovernor) baseSmartUpCapLocked() float64 {
	capMbps := math.Min(g.cfg.BaseUpMbps*0.65, DefaultExitShareSmartCapMbps)
	if capMbps < 1.0 {
		capMbps = 1.0
	}
	if g.hostBusyRatio > 0 {
		capMbps = capMbps * (1.0 - g.hostBusyRatio*0.6)
		if capMbps < DefaultExitShareQuotaFloorMbps {
			capMbps = DefaultExitShareQuotaFloorMbps
		}
	}
	return capMbps
}

func (g *ExitBandwidthGovernor) evaluateHighLoadLocked(now time.Time, rateMbps float64) {
	if g.cfg.Mode != ExitShareModeSmart {
		g.backoffActive = false
		g.highLoadSince = time.Time{}
		return
	}
	refCap := g.baseSmartUpCapLocked()
	highThreshold := refCap * 0.70
	if rateMbps >= highThreshold {
		if g.highLoadSince.IsZero() {
			g.highLoadSince = now
		} else if now.Sub(g.highLoadSince) >= g.highLoadWindow {
			g.backoffActive = true
		}
	} else if rateMbps < refCap*0.30 {
		g.highLoadSince = time.Time{}
		g.backoffActive = false
	}
}

func (g *ExitBandwidthGovernor) recomputeLocked(now time.Time) {
	g.rollDayLocked(now)
	quotaBytes := int64(g.cfg.DailyQuotaGB * 1024 * 1024 * 1024)
	g.quotaExceeded = quotaBytes > 0 && g.todayUploadBytes >= quotaBytes

	var upMbps, downMbps float64
	if g.cfg.Mode == ExitShareModeManual {
		upMbps = g.cfg.ManualUpMbps
		downMbps = g.cfg.ManualDownMbps
	} else {
		upMbps = g.baseSmartUpCapLocked()
		if g.backoffActive {
			upMbps = upMbps * 0.5
			if upMbps < DefaultExitShareQuotaFloorMbps {
				upMbps = DefaultExitShareQuotaFloorMbps
			}
		}
		downMbps = math.Min(g.cfg.BaseUpMbps*2.0, 100.0)
		if downMbps < 20.0 {
			downMbps = 20.0
		}
	}

	if g.quotaExceeded && upMbps > DefaultExitShareQuotaFloorMbps {
		upMbps = DefaultExitShareQuotaFloorMbps
	}

	g.effectiveUpMbps = math.Round(upMbps*10) / 10
	g.effectiveDownMbps = math.Round(downMbps*10) / 10
	g.upBucket.SetRateMbps(g.effectiveUpMbps)
	g.downBucket.SetRateMbps(g.effectiveDownMbps)
}

type ExitGovernorSnapshot struct {
	Mode               string  `json:"mode"`
	BaseUpMbps         float64 `json:"base_up_mbps"`
	ManualUpMbps       float64 `json:"manual_up_mbps"`
	ManualDownMbps     float64 `json:"manual_down_mbps"`
	EffectiveUpMbps    float64 `json:"effective_up_mbps"`
	EffectiveDownMbps  float64 `json:"effective_down_mbps"`
	DailyQuotaGB       float64 `json:"daily_quota_gb"`
	TodayUploadBytes   int64   `json:"today_upload_bytes"`
	TodayDownloadBytes int64   `json:"today_download_bytes"`
	QuotaExceeded      bool    `json:"quota_exceeded"`
	BackoffActive      bool    `json:"backoff_active"`
	HostBusyRatio      float64 `json:"host_busy_ratio"`
}

func (g *ExitBandwidthGovernor) Snapshot() ExitGovernorSnapshot {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recomputeLocked(g.nowFn())
	return ExitGovernorSnapshot{
		Mode:               g.cfg.Mode,
		BaseUpMbps:         g.cfg.BaseUpMbps,
		ManualUpMbps:       g.cfg.ManualUpMbps,
		ManualDownMbps:     g.cfg.ManualDownMbps,
		EffectiveUpMbps:    g.effectiveUpMbps,
		EffectiveDownMbps:  g.effectiveDownMbps,
		DailyQuotaGB:       g.cfg.DailyQuotaGB,
		TodayUploadBytes:   g.todayUploadBytes,
		TodayDownloadBytes: g.todayDownloadBytes,
		QuotaExceeded:      g.quotaExceeded,
		BackoffActive:      g.backoffActive,
		HostBusyRatio:      g.hostBusyRatio,
	}
}

// ============================================================================
// ExitShareServer: Pure Go Authenticated SOCKS5 + Strict Private-IP Blocking
// ============================================================================

type ExitShareServerStatus struct {
	Running            bool                 `json:"running"`
	Label              string               `json:"label,omitempty"`
	ListenAddr         string               `json:"listen_addr,omitempty"`
	Port               int                  `json:"port,omitempty"`
	MeshIP             string               `json:"mesh_ip,omitempty"`
	MeshRunning        bool                 `json:"mesh_running"`
	ShareCode          string               `json:"share_code,omitempty"`
	QRSVG              string               `json:"qr_svg,omitempty"`
	ExpiresAt          int64                `json:"expires_at,omitempty"`
	RemainingSeconds   int64                `json:"remaining_seconds"`
	ActiveConns        int                  `json:"active_conns"`
	MaxConns           int                  `json:"max_conns"`
	BlockedPrivateHits int64                `json:"blocked_private_hits"`
	Governor           ExitGovernorSnapshot `json:"governor"`
	Error              string               `json:"error,omitempty"`
}

type ExitShareServer struct {
	mu sync.Mutex

	listenAddr string
	user       string
	pass       string
	maxConns   int
	governor   *ExitBandwidthGovernor

	ln          net.Listener
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	activeConns map[net.Conn]struct{}
	blockedHits atomic.Int64

	// Testable hooks
	resolveIPFn func(ctx context.Context, host string) ([]net.IP, error)
	dialFn      func(ctx context.Context, network, addr string) (net.Conn, error)
}

func NewExitShareServer(listenAddr, user, pass string, maxConns int, gov *ExitBandwidthGovernor) *ExitShareServer {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = fmt.Sprintf("0.0.0.0:%d", DefaultExitSharePort)
	}
	if maxConns <= 0 {
		maxConns = DefaultExitShareMaxConns
	}
	if gov == nil {
		gov = NewExitBandwidthGovernor(ExitShareStartConfig{}, nil)
	}
	return &ExitShareServer{
		listenAddr:  listenAddr,
		user:        user,
		pass:        pass,
		maxConns:    maxConns,
		governor:    gov,
		activeConns: make(map[net.Conn]struct{}),
		resolveIPFn: func(ctx context.Context, host string) ([]net.IP, error) {
			addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			ips := make([]net.IP, 0, len(addrs))
			for _, a := range addrs {
				ips = append(ips, a.IP)
			}
			return ips, nil
		},
		dialFn: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
}

func (s *ExitShareServer) Start() (string, error) {
	s.mu.Lock()
	if s.ln != nil {
		addr := s.ln.Addr().String()
		s.mu.Unlock()
		return addr, nil
	}
	ln, err := net.Listen("tcp", s.listenAddr)
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ln = ln
	s.ctx = ctx
	s.cancel = cancel
	addr := ln.Addr().String()
	s.wg.Add(1)
	s.mu.Unlock()

	go s.acceptLoop(ctx, ln)
	return addr, nil
}

func (s *ExitShareServer) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

func (s *ExitShareServer) ActiveConnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.activeConns) / 2
}

func (s *ExitShareServer) BlockedPrivateHits() int64 {
	return s.blockedHits.Load()
}

// Stop closes the listener and immediately terminates all active proxied connections.
func (s *ExitShareServer) Stop() {
	s.mu.Lock()
	ln := s.ln
	cancel := s.cancel
	s.ln = nil
	s.cancel = nil
	conns := make([]net.Conn, 0, len(s.activeConns))
	for c := range s.activeConns {
		conns = append(conns, c)
	}
	s.activeConns = make(map[net.Conn]struct{})
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	s.wg.Wait()
}

func (s *ExitShareServer) registerConn(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return false
	}
	// Each session registers up to 2 connections (client + upstream).
	if len(s.activeConns) >= s.maxConns*2 {
		return false
	}
	s.activeConns[c] = struct{}{}
	return true
}

func (s *ExitShareServer) unregisterConn(c net.Conn) {
	s.mu.Lock()
	delete(s.activeConns, c)
	s.mu.Unlock()
}

func (s *ExitShareServer) acceptLoop(ctx context.Context, ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		if !s.registerConn(conn) {
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			defer func() {
				s.unregisterConn(c)
				_ = c.Close()
			}()
			s.handleConn(ctx, c)
		}(conn)
	}
}

func (s *ExitShareServer) handleConn(ctx context.Context, client net.Conn) {
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))

	// 1. SOCKS5 Greeting: [VER, NMETHODS, METHODS...]
	var hdr [2]byte
	if _, err := io.ReadFull(client, hdr[:]); err != nil || hdr[0] != 0x05 {
		return
	}
	nMethods := int(hdr[1])
	if nMethods <= 0 {
		return
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	hasUserPass := false
	for _, m := range methods {
		if m == 0x02 {
			hasUserPass = true
			break
		}
	}
	if !hasUserPass {
		_, _ = client.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := client.Write([]byte{0x05, 0x02}); err != nil {
		return
	}

	// 2. RFC 1929 Username/Password Authentication
	var authHdr [2]byte
	if _, err := io.ReadFull(client, authHdr[:]); err != nil || authHdr[0] != 0x01 {
		_, _ = client.Write([]byte{0x01, 0x01})
		return
	}
	uLen := int(authHdr[1])
	uBuf := make([]byte, uLen)
	if _, err := io.ReadFull(client, uBuf); err != nil {
		return
	}
	var pLenBuf [1]byte
	if _, err := io.ReadFull(client, pLenBuf[:]); err != nil {
		return
	}
	pBuf := make([]byte, int(pLenBuf[0]))
	if _, err := io.ReadFull(client, pBuf); err != nil {
		return
	}
	userOK := subtle.ConstantTimeCompare(uBuf, []byte(s.user)) == 1
	passOK := subtle.ConstantTimeCompare(pBuf, []byte(s.pass)) == 1
	if !userOK || !passOK {
		_, _ = client.Write([]byte{0x01, 0x01})
		return
	}
	if _, err := client.Write([]byte{0x01, 0x00}); err != nil {
		return
	}

	// 3. SOCKS5 Request: [VER, CMD, RSV, ATYP, DST.ADDR, DST.PORT]
	var reqHdr [4]byte
	if _, err := io.ReadFull(client, reqHdr[:]); err != nil || reqHdr[0] != 0x05 {
		return
	}
	if reqHdr[1] != 0x01 { // CONNECT only
		writeSocks5Reply(client, 0x07)
		return
	}

	var targetIP net.IP
	switch reqHdr[3] {
	case 0x01: // IPv4
		var ip4 [4]byte
		if _, err := io.ReadFull(client, ip4[:]); err != nil {
			return
		}
		targetIP = net.IP(ip4[:])
		if IsBlockedExitIP(targetIP) {
			s.blockedHits.Add(1)
			writeSocks5Reply(client, 0x02) // Connection not allowed by ruleset
			return
		}
	case 0x04: // IPv6
		var ip6 [16]byte
		if _, err := io.ReadFull(client, ip6[:]); err != nil {
			return
		}
		targetIP = net.IP(ip6[:])
		if IsBlockedExitIP(targetIP) {
			s.blockedHits.Add(1)
			writeSocks5Reply(client, 0x02)
			return
		}
	case 0x03: // Domain name
		var dLen [1]byte
		if _, err := io.ReadFull(client, dLen[:]); err != nil {
			return
		}
		dBuf := make([]byte, int(dLen[0]))
		if _, err := io.ReadFull(client, dBuf); err != nil {
			return
		}
		host := strings.TrimSpace(string(dBuf))
		if host == "" {
			writeSocks5Reply(client, 0x02)
			return
		}
		// Reject literal private IP passed as domain name
		if parsed := net.ParseIP(host); parsed != nil {
			if IsBlockedExitIP(parsed) {
				s.blockedHits.Add(1)
				writeSocks5Reply(client, 0x02)
				return
			}
			targetIP = parsed
		} else {
			if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".local") || strings.HasSuffix(strings.ToLower(host), ".lan") {
				s.blockedHits.Add(1)
				writeSocks5Reply(client, 0x02)
				return
			}
			resolveCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			ips, err := s.resolveIPFn(resolveCtx, host)
			cancel()
			if err != nil || len(ips) == 0 {
				writeSocks5Reply(client, 0x04) // Host unreachable
				return
			}
			// Strict: if ANY resolved IP is private/reserved, block to prevent DNS rebinding/LAN probing.
			for _, ip := range ips {
				if IsBlockedExitIP(ip) {
					s.blockedHits.Add(1)
					writeSocks5Reply(client, 0x02)
					return
				}
			}
			targetIP = ips[0]
		}
	default:
		writeSocks5Reply(client, 0x08) // Address type not supported
		return
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(client, portBuf[:]); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(portBuf[:]))
	if port <= 0 {
		writeSocks5Reply(client, 0x02)
		return
	}

	// Clear handshake deadline before dialing & streaming
	_ = client.SetDeadline(time.Time{})

	dialCtx, dialCancel := context.WithTimeout(ctx, 10*time.Second)
	upstream, err := s.dialFn(dialCtx, "tcp", net.JoinHostPort(targetIP.String(), strconv.Itoa(port)))
	dialCancel()
	if err != nil {
		writeSocks5Reply(client, 0x05) // Connection refused
		return
	}
	if !s.registerConn(upstream) {
		_ = upstream.Close()
		writeSocks5Reply(client, 0x01)
		return
	}
	defer func() {
		s.unregisterConn(upstream)
		_ = upstream.Close()
	}()

	if err := writeSocks5Reply(client, 0x00); err != nil {
		return
	}

	// 4. Bidirectional throttled relay
	//   - upstream -> client: peer downloading from internet (consumes HOST UPLOAD -> upBucket)
	//   - client -> upstream: peer uploading to internet (consumes HOST DOWNLOAD -> downBucket)
	relayDone := make(chan struct{}, 2)
	go func() {
		_, _ = throttledCopy(ctx, client, upstream, s.governor.upBucket, s.governor.RecordUpload)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		relayDone <- struct{}{}
	}()
	go func() {
		_, _ = throttledCopy(ctx, upstream, client, s.governor.downBucket, s.governor.RecordDownload)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		relayDone <- struct{}{}
	}()

	select {
	case <-ctx.Done():
	case <-relayDone:
		select {
		case <-relayDone:
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

func writeSocks5Reply(w io.Writer, rep byte) error {
	_, err := w.Write([]byte{0x05, rep, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	return err
}

func throttledCopy(ctx context.Context, dst io.Writer, src io.Reader, bucket *ExitTokenBucket, onBytes func(int64)) (int64, error) {
	buf := make([]byte, 16*1024)
	var total int64
	for {
		n, rErr := src.Read(buf)
		if n > 0 {
			if bucket != nil {
				if err := bucket.WaitN(ctx, n); err != nil {
					return total, err
				}
			}
			written, wErr := dst.Write(buf[:n])
			if written > 0 {
				total += int64(written)
				if onBytes != nil {
					onBytes(int64(written))
				}
			}
			if wErr != nil {
				return total, wErr
			}
			if written != n {
				return total, io.ErrShortWrite
			}
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return total, nil
			}
			return total, rErr
		}
	}
}

// ============================================================================
// ExitShareClient: Isolated --no-tun EasyTier Port-Forwarding Client
// ============================================================================

type ExitShareClientStatus struct {
	Active           bool     `json:"active"`
	State            string   `json:"state"`
	Label            string   `json:"label,omitempty"`
	LocalPort        int      `json:"local_port,omitempty"`
	LocalSocksAddr   string   `json:"local_socks_addr,omitempty"`
	LocalSocksURL    string   `json:"local_socks_url,omitempty"`
	ExitUser         string   `json:"exit_user,omitempty"`
	ExpiresAt        int64    `json:"expires_at,omitempty"`
	RemainingSeconds int64    `json:"remaining_seconds"`
	Error            string   `json:"error,omitempty"`
	DiagLines        []string `json:"diag_lines,omitempty"`
}

func buildExitShareClientEasyTierArgs(payload ExitSharePayload, localPort int, rpcPort int) []string {
	args := []string{
		"--no-tun",
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--network-name", strings.TrimSpace(payload.NetworkName),
		"--rpc-portal", fmt.Sprintf("127.0.0.1:%d", rpcPort),
	}
	for _, p := range payload.Peers {
		if t := strings.TrimSpace(p); t != "" {
			args = append(args, "-p", t)
		}
	}
	forwardSpec := fmt.Sprintf("tcp://127.0.0.1:%d/%s:%d", localPort, strings.TrimSpace(payload.ExitSocksHost), payload.ExitSocksPort)
	args = append(args, "--port-forward", forwardSpec)
	return args
}

func buildExitShareServerEasyTierArgs(networkName string, meshIP string, peers []string, rpcPort int) []string {
	args := []string{
		"--no-tun",
		"-i", strings.TrimSpace(meshIP),
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"--network-name", strings.TrimSpace(networkName),
		"--rpc-portal", fmt.Sprintf("127.0.0.1:%d", rpcPort),
		"-n", fmt.Sprintf("127.0.0.1/32->%s/32", strings.TrimSpace(meshIP)),
	}
	for _, p := range peers {
		if t := strings.TrimSpace(p); t != "" {
			args = append(args, "-p", t)
		}
	}
	return args
}

type ExitShareClient struct {
	mu sync.RWMutex

	state         string
	label         string
	localPort     int
	rpcPort       int
	exitUser      string
	exitPass      string
	networkSecret string
	expiresAt     int64
	lastError     string
	diagLines     []string

	sessionID uint64
	cmd       *exec.Cmd
	logBuf    *limitedBuffer
	cancel    context.CancelFunc
	done      chan struct{}

	// Testable hooks
	onStateChanged func()
	nowFn          func() time.Time
	findBinaryFn   func() string
	pickPortFn     func() (int, error)
	startProcessFn func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
	probePortFn    func(ctx context.Context, localPort int) bool
	readyWindow    time.Duration
	probeInterval  time.Duration
}

func NewExitShareClient() *ExitShareClient {
	return &ExitShareClient{
		state:          ExitClientStateIdle,
		nowFn:          time.Now,
		findBinaryFn:   FindEasyTierCoreBinary,
		pickPortFn:     pickFreeLoopbackPort,
		startProcessFn: defaultStartEasyTierProcess,
		probePortFn: func(ctx context.Context, localPort int) bool {
			ok, _ := defaultProbeLoopbackPort(ctx, localPort)
			return ok
		},
		readyWindow:   DefaultExitClientReadyWindow,
		probeInterval: DefaultExitClientProbeTick,
	}
}

func (c *ExitShareClient) SetOnStateChanged(fn func()) {
	c.mu.Lock()
	c.onStateChanged = fn
	c.mu.Unlock()
}

func (c *ExitShareClient) notifyStateChanged() {
	c.mu.RLock()
	fn := c.onStateChanged
	c.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (c *ExitShareClient) now() time.Time {
	c.mu.RLock()
	fn := c.nowFn
	c.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (c *ExitShareClient) Status() ExitShareClientStatus {
	nowUnix := c.now().Unix()
	c.mu.RLock()
	defer c.mu.RUnlock()

	var rem int64
	if c.expiresAt > nowUnix && (c.state == ExitClientStateConnecting || c.state == ExitClientStateConnected) {
		rem = c.expiresAt - nowUnix
	}
	var diag []string
	if c.logBuf != nil && (c.state == ExitClientStateConnecting || c.state == ExitClientStateConnected) {
		diag = extractSanitizedRemoteAssistDiagLines(c.logBuf.String(), c.networkSecret, c.exitPass, 4)
	} else if len(c.diagLines) > 0 {
		diag = make([]string, len(c.diagLines))
		copy(diag, c.diagLines)
	}

	var addr, socksURL string
	if c.localPort > 0 && (c.state == ExitClientStateConnected || c.state == ExitClientStateConnecting) {
		addr = fmt.Sprintf("127.0.0.1:%d", c.localPort)
		if c.state == ExitClientStateConnected && c.exitUser != "" && c.exitPass != "" {
			socksURL = fmt.Sprintf("socks5://%s:%s@127.0.0.1:%d", c.exitUser, c.exitPass, c.localPort)
		}
	}

	return ExitShareClientStatus{
		Active:           c.state == ExitClientStateConnecting || c.state == ExitClientStateConnected,
		State:            c.state,
		Label:            c.label,
		LocalPort:        c.localPort,
		LocalSocksAddr:   addr,
		LocalSocksURL:    socksURL,
		ExitUser:         c.exitUser,
		ExpiresAt:        c.expiresAt,
		RemainingSeconds: rem,
		Error:            c.lastError,
		DiagLines:        diag,
	}
}

func (c *ExitShareClient) Connect(rawCode string) (ExitShareClientStatus, error) {
	now := c.now()
	payload, err := ParseExitShareCode(rawCode, now)
	if err != nil {
		return c.Status(), err
	}

	c.mu.RLock()
	findBin := c.findBinaryFn
	pickPort := c.pickPortFn
	startProc := c.startProcessFn
	probeFn := c.probePortFn
	readyWindow := c.readyWindow
	probeInterval := c.probeInterval
	c.mu.RUnlock()

	if findBin == nil {
		findBin = FindEasyTierCoreBinary
	}
	if pickPort == nil {
		pickPort = pickFreeLoopbackPort
	}
	if startProc == nil {
		startProc = defaultStartEasyTierProcess
	}
	if probeFn == nil {
		probeFn = func(ctx context.Context, localPort int) bool {
			ok, _ := defaultProbeLoopbackPort(ctx, localPort)
			return ok
		}
	}
	if readyWindow <= 0 {
		readyWindow = DefaultExitClientReadyWindow
	}
	if probeInterval <= 0 {
		probeInterval = DefaultExitClientProbeTick
	}

	binPath := strings.TrimSpace(findBin())
	if binPath == "" {
		return c.Status(), fmt.Errorf("%s", MissingEasyTierBundleMessage)
	}

	c.Disconnect()

	localPort, err := pickPort()
	if err != nil {
		return c.Status(), fmt.Errorf("分配本机 SOCKS5 转发端口失败: %v", err)
	}
	rpcPort, err := pickPort()
	if err != nil {
		return c.Status(), fmt.Errorf("分配本机临时 RPC 端口失败: %v", err)
	}
	if rpcPort == localPort {
		if p2, err2 := pickPort(); err2 == nil && p2 != localPort {
			rpcPort = p2
		}
	}

	args := buildExitShareClientEasyTierArgs(*payload, localPort, rpcPort)
	extraEnv := []string{"ET_NETWORK_SECRET=" + payload.NetworkSecret}

	ctx, cancel := context.WithCancel(context.Background())
	cmd, logBuf, startErr := startProc(ctx, binPath, args, extraEnv)
	if startErr != nil {
		cancel()
		errMsg := fmt.Sprintf("启动临时宽带借用通道失败: %v", startErr)
		c.mu.Lock()
		c.state = ExitClientStateError
		c.lastError = errMsg
		c.diagLines = extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.ExitPass, 4)
		c.mu.Unlock()
		c.notifyStateChanged()
		return c.Status(), fmt.Errorf("%s", errMsg)
	}

	done := make(chan struct{})
	c.mu.Lock()
	c.sessionID++
	sid := c.sessionID
	c.state = ExitClientStateConnecting
	c.label = payload.Label
	c.localPort = localPort
	c.rpcPort = rpcPort
	c.exitUser = payload.ExitUser
	c.exitPass = payload.ExitPass
	c.networkSecret = payload.NetworkSecret
	c.expiresAt = payload.ExpiresAt
	c.lastError = ""
	c.diagLines = nil
	c.cmd = cmd
	c.logBuf = logBuf
	c.cancel = cancel
	c.done = done
	c.mu.Unlock()
	c.notifyStateChanged()

	go c.runSession(ctx, sid, *payload, localPort, cmd, logBuf, probeFn, readyWindow, probeInterval, done)
	return c.Status(), nil
}

func (c *ExitShareClient) runSession(
	ctx context.Context,
	sid uint64,
	payload ExitSharePayload,
	localPort int,
	cmd *exec.Cmd,
	logBuf *limitedBuffer,
	probeFn func(ctx context.Context, localPort int) bool,
	readyWindow time.Duration,
	probeInterval time.Duration,
	done chan struct{},
) {
	defer close(done)

	exitCh := make(chan error, 1)
	go func() {
		if cmd != nil && cmd.Process != nil {
			exitCh <- cmd.Wait()
		} else {
			<-ctx.Done()
			exitCh <- ctx.Err()
		}
	}()

	killAndWait := func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exitCh:
		case <-time.After(1500 * time.Millisecond):
		}
	}

	ttl := time.Unix(payload.ExpiresAt, 0).Sub(c.now())
	if ttl < 0 {
		ttl = 0
	}
	expireTimer := time.NewTimer(ttl)
	defer expireTimer.Stop()

	readyTimer := time.NewTimer(readyWindow)
	defer readyTimer.Stop()

	probeTicker := time.NewTicker(probeInterval)
	defer probeTicker.Stop()

	connected := false
	for {
		select {
		case <-ctx.Done():
			killAndWait()
			return
		case <-expireTimer.C:
			killAndWait()
			changed := false
			c.mu.Lock()
			if c.sessionID == sid {
				c.clearSessionLocked(ExitClientStateIdle, "宽带共享会话已到期，临时通道已自动销毁", nil)
				changed = true
			}
			c.mu.Unlock()
			if changed {
				c.notifyStateChanged()
			}
			return
		case exitErr := <-exitCh:
			diag := extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.ExitPass, 4)
			errMsg := "临时宽带共享通道已断开"
			if exitErr != nil && ctx.Err() == nil {
				errMsg = fmt.Sprintf("临时宽带共享通道异常退出: %v", exitErr)
			}
			changed := false
			c.mu.Lock()
			if c.sessionID == sid {
				c.clearSessionLocked(ExitClientStateError, errMsg, diag)
				changed = true
			}
			c.mu.Unlock()
			if changed {
				c.notifyStateChanged()
			}
			return
		case <-readyTimer.C:
			if connected {
				continue
			}
			diag := extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.ExitPass, 4)
			killAndWait()
			changed := false
			c.mu.Lock()
			if c.sessionID == sid {
				c.clearSessionLocked(ExitClientStateError, "连接对方宽带出口超时（35 秒未就绪），请确认对方电脑在线且未关闭宽带共享", diag)
				changed = true
			}
			c.mu.Unlock()
			if changed {
				c.notifyStateChanged()
			}
			return
		case <-probeTicker.C:
			if connected {
				continue
			}
			pCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
			ok := probeFn(pCtx, localPort)
			pCancel()
			if ok {
				c.mu.Lock()
				if c.sessionID == sid && c.state == ExitClientStateConnecting {
					c.state = ExitClientStateConnected
					c.lastError = ""
					connected = true
				}
				c.mu.Unlock()
				if connected {
					readyTimer.Stop()
					probeTicker.Stop()
					c.notifyStateChanged()
				}
			}
		}
	}
}

func (c *ExitShareClient) clearSessionLocked(nextState, errMsg string, diag []string) {
	c.state = nextState
	c.label = ""
	c.localPort = 0
	c.rpcPort = 0
	c.exitUser = ""
	c.exitPass = ""
	c.networkSecret = ""
	c.expiresAt = 0
	c.lastError = errMsg
	c.diagLines = diag
	c.cmd = nil
	c.logBuf = nil
	c.cancel = nil
	c.done = nil
}

func (c *ExitShareClient) Disconnect() ExitShareClientStatus {
	c.mu.Lock()
	prevState := c.state
	c.sessionID++
	cancel := c.cancel
	done := c.done
	cmd := c.cmd
	c.clearSessionLocked(ExitClientStateIdle, "", nil)
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	if prevState != ExitClientStateIdle {
		c.notifyStateChanged()
	}
	return c.Status()
}

func (c *ExitShareClient) Stop() {
	c.Disconnect()
}

// ============================================================================
// ExitShareManager: Unified Coordinator for Server + Client Lifecycle
// ============================================================================

type ExitShareCombinedStatus struct {
	Server ExitShareServerStatus `json:"server"`
	Client ExitShareClientStatus `json:"client"`
}

type ExitShareManager struct {
	mu sync.Mutex

	server        *ExitShareServer
	governor      *ExitBandwidthGovernor
	serverLabel   string
	serverPort    int
	meshIP        string
	shareCode     string
	qrSVG         string
	expiresAt     int64
	lastErr       string
	meshCmd       *exec.Cmd
	meshCancel    context.CancelFunc
	meshDone      chan struct{}
	meshRunning   bool
	expireTimer   *time.Timer

	client *ExitShareClient

	// Testable hooks
	nowFn          func() time.Time
	findBinaryFn   func() string
	pickPortFn     func() (int, error)
	startProcessFn func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
}

func NewExitShareManager() *ExitShareManager {
	return &ExitShareManager{
		client:         NewExitShareClient(),
		nowFn:          time.Now,
		findBinaryFn:   FindEasyTierCoreBinary,
		pickPortFn:     pickFreeLoopbackPort,
		startProcessFn: defaultStartEasyTierProcess,
	}
}

func randomExitHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func randomExitMeshIP() string {
	var b [1]byte
	_, _ = rand.Read(b[:])
	octet := 20 + int(b[0]%220) // 10.144.144.20 .. 10.144.144.239
	return fmt.Sprintf("10.144.144.%d", octet)
}

func (m *ExitShareManager) Status() ExitShareCombinedStatus {
	return ExitShareCombinedStatus{
		Server: m.ServerStatus(),
		Client: m.client.Status(),
	}
}

func (m *ExitShareManager) ServerStatus() ExitShareServerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	nowUnix := time.Now().Unix()
	if m.nowFn != nil {
		nowUnix = m.nowFn().Unix()
	}

	if m.server == nil {
		return ExitShareServerStatus{
			Running:  false,
			MaxConns: DefaultExitShareMaxConns,
			Governor: ExitGovernorSnapshot{
				Mode:           ExitShareModeSmart,
				BaseUpMbps:     DefaultExitShareBaseUpMbps,
				ManualUpMbps:   DefaultExitShareManualUpMbps,
				ManualDownMbps: DefaultExitShareManualDownMbps,
				DailyQuotaGB:   DefaultExitShareDailyQuotaGB,
			},
			Error: m.lastErr,
		}
	}

	var rem int64
	if m.expiresAt > nowUnix {
		rem = m.expiresAt - nowUnix
	}
	return ExitShareServerStatus{
		Running:            true,
		Label:              m.serverLabel,
		ListenAddr:         m.server.Addr(),
		Port:               m.serverPort,
		MeshIP:             m.meshIP,
		MeshRunning:        m.meshRunning,
		ShareCode:          m.shareCode,
		QRSVG:              m.qrSVG,
		ExpiresAt:          m.expiresAt,
		RemainingSeconds:   rem,
		ActiveConns:        m.server.ActiveConnCount(),
		MaxConns:           m.server.maxConns,
		BlockedPrivateHits: m.server.BlockedPrivateHits(),
		Governor:           m.governor.Snapshot(),
		Error:              m.lastErr,
	}
}

func (m *ExitShareManager) StartServer(cfg ExitShareStartConfig) (ExitShareServerStatus, error) {
	cfg = normalizeExitShareStartConfig(cfg)
	m.StopServer()

	now := time.Now()
	if m.nowFn != nil {
		now = m.nowFn()
	}
	gov := NewExitBandwidthGovernor(cfg, m.nowFn)
	user := DefaultExitShareUser
	pass := randomExitHex(16)
	netName := "cairn-exit-" + randomExitHex(6)
	netSecret := randomExitHex(16)
	meshIP := randomExitMeshIP()
	expiresAt := now.Add(time.Duration(cfg.TTLHours) * time.Hour).Unix()

	srv := NewExitShareServer(fmt.Sprintf("0.0.0.0:%d", cfg.Port), user, pass, cfg.MaxConns, gov)
	listenAddr, err := srv.Start()
	if err != nil {
		m.mu.Lock()
		m.lastErr = fmt.Sprintf("启动宽带共享 SOCKS5 监听失败: %v", err)
		m.mu.Unlock()
		return m.ServerStatus(), err
	}
	actualPort := cfg.Port
	if _, pStr, err2 := net.SplitHostPort(listenAddr); err2 == nil {
		if p, err3 := strconv.Atoi(pStr); err3 == nil && p > 0 {
			actualPort = p
		}
	}

	// Best-effort isolated EasyTier --no-tun mesh sidecar so remote peers can reach 10.144.144.xx:<port>
	var meshCmd *exec.Cmd
	var meshCancel context.CancelFunc
	var meshDone chan struct{}
	meshRunning := false
	meshWarn := ""

	findBin := m.findBinaryFn
	if findBin == nil {
		findBin = FindEasyTierCoreBinary
	}
	pickPort := m.pickPortFn
	if pickPort == nil {
		pickPort = pickFreeLoopbackPort
	}
	startProc := m.startProcessFn
	if startProc == nil {
		startProc = defaultStartEasyTierProcess
	}

	if binPath := strings.TrimSpace(findBin()); binPath != "" {
		if rpcPort, pErr := pickPort(); pErr == nil {
			args := buildExitShareServerEasyTierArgs(netName, meshIP, cfg.Peers, rpcPort)
			extraEnv := []string{"ET_NETWORK_SECRET=" + netSecret}
			ctx, cancel := context.WithCancel(context.Background())
			cmd, _, sErr := startProc(ctx, binPath, args, extraEnv)
			if sErr == nil {
				meshCmd = cmd
				meshCancel = cancel
				meshDone = make(chan struct{})
				meshRunning = true
				go func(c *exec.Cmd, d chan struct{}) {
					defer close(d)
					if c != nil && c.Process != nil {
						_ = c.Wait()
					}
					m.mu.Lock()
					if m.meshCmd == c {
						m.meshRunning = false
					}
					m.mu.Unlock()
				}(cmd, meshDone)
			} else {
				cancel()
				meshWarn = fmt.Sprintf("本地 SOCKS5 已就绪，但 EasyTier 跨网发布未启动：%v", sErr)
			}
		}
	} else {
		meshWarn = "本地 SOCKS5 已就绪，但未找到 easytier-core.exe（异地穿透需完整绿色包）"
	}

	payload := ExitSharePayload{
		Version:       1,
		Type:          "exit_share",
		Scope:         "exit_only",
		Label:         cfg.Label,
		NetworkName:   netName,
		NetworkSecret: netSecret,
		Peers:         cfg.Peers,
		ExitSocksHost: meshIP,
		ExitSocksPort: actualPort,
		ExitUser:      user,
		ExitPass:      pass,
		ExpiresAt:     expiresAt,
	}
	shareCode, err := EncodeExitShareCode(payload)
	if err != nil {
		srv.Stop()
		if meshCancel != nil {
			meshCancel()
		}
		return m.ServerStatus(), err
	}
	qrSVG, _ := GenerateQRCodeSVG(shareCode)

	ttl := time.Duration(cfg.TTLHours) * time.Hour
	expTimer := time.AfterFunc(ttl, func() {
		m.StopServer()
	})

	m.mu.Lock()
	m.server = srv
	m.governor = gov
	m.serverLabel = cfg.Label
	m.serverPort = actualPort
	m.meshIP = meshIP
	m.shareCode = shareCode
	m.qrSVG = qrSVG
	m.expiresAt = expiresAt
	m.lastErr = meshWarn
	m.meshCmd = meshCmd
	m.meshCancel = meshCancel
	m.meshDone = meshDone
	m.meshRunning = meshRunning
	m.expireTimer = expTimer
	m.mu.Unlock()

	return m.ServerStatus(), nil
}

func (m *ExitShareManager) StopServer() ExitShareServerStatus {
	m.mu.Lock()
	srv := m.server
	meshCancel := m.meshCancel
	meshCmd := m.meshCmd
	meshDone := m.meshDone
	expTimer := m.expireTimer

	m.server = nil
	m.governor = nil
	m.serverLabel = ""
	m.serverPort = 0
	m.meshIP = ""
	m.shareCode = ""
	m.qrSVG = ""
	m.expiresAt = 0
	m.lastErr = ""
	m.meshCmd = nil
	m.meshCancel = nil
	m.meshDone = nil
	m.meshRunning = false
	m.expireTimer = nil
	m.mu.Unlock()

	if expTimer != nil {
		expTimer.Stop()
	}
	if srv != nil {
		srv.Stop()
	}
	if meshCancel != nil {
		meshCancel()
	}
	if meshCmd != nil && meshCmd.Process != nil {
		_ = meshCmd.Process.Kill()
	}
	if meshDone != nil {
		select {
		case <-meshDone:
		case <-time.After(2 * time.Second):
		}
	}
	return m.ServerStatus()
}

func (m *ExitShareManager) SetOnClientStateChanged(fn func()) {
	if m.client != nil {
		m.client.SetOnStateChanged(fn)
	}
}

func (m *ExitShareManager) ConnectClient(rawCode string) (ExitShareClientStatus, error) {
	return m.client.Connect(rawCode)
}

func (m *ExitShareManager) DisconnectClient() ExitShareClientStatus {
	return m.client.Disconnect()
}

func (m *ExitShareManager) Stop() {
	m.StopServer()
	if m.client != nil {
		m.client.Stop()
	}
}

// ============================================================================
// Pure Go Zero-Dependency Offline QR Code SVG Encoder (ISO/IEC 18004, EC-L)
// Supports Versions 1..20 (Byte Mode, up to 858 bytes)
// ============================================================================

type qrVersionSpec struct {
	version        int
	totalCodewords int
	ecPerBlock     int
	group1Blocks   int
	group1Data     int
	group2Blocks   int
	group2Data     int
	alignCenters   []int
}

// Standard ISO/IEC 18004 Table 9 for Error Correction Level L (Versions 1..20).
var qrSpecsL = []qrVersionSpec{
	{1, 26, 7, 1, 19, 0, 0, nil},
	{2, 44, 10, 1, 34, 0, 0, []int{6, 18}},
	{3, 70, 15, 1, 55, 0, 0, []int{6, 22}},
	{4, 100, 20, 1, 80, 0, 0, []int{6, 26}},
	{5, 134, 26, 1, 108, 0, 0, []int{6, 30}},
	{6, 172, 18, 2, 68, 0, 0, []int{6, 34}},
	{7, 196, 20, 2, 78, 0, 0, []int{6, 22, 38}},
	{8, 242, 24, 2, 97, 0, 0, []int{6, 24, 42}},
	{9, 292, 30, 2, 116, 0, 0, []int{6, 26, 46}},
	{10, 346, 18, 2, 68, 2, 69, []int{6, 28, 50}},
	{11, 404, 20, 4, 81, 0, 0, []int{6, 30, 54}},
	{12, 466, 24, 2, 92, 2, 93, []int{6, 32, 58}},
	{13, 532, 26, 4, 107, 0, 0, []int{6, 34, 62}},
	{14, 581, 30, 3, 115, 1, 116, []int{6, 26, 46, 66}},
	{15, 655, 22, 5, 87, 1, 88, []int{6, 26, 48, 70}},
	{16, 733, 24, 5, 98, 1, 99, []int{6, 26, 50, 74}},
	{17, 815, 28, 1, 107, 5, 108, []int{6, 30, 54, 78}},
	{18, 901, 30, 5, 120, 1, 121, []int{6, 30, 56, 82}},
	{19, 991, 28, 3, 113, 4, 114, []int{6, 30, 58, 86}},
	{20, 1085, 28, 3, 107, 5, 108, []int{6, 34, 62, 90}},
}

var (
	gfExp [512]byte
	gfLog [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		gfExp[i] = byte(x)
		gfLog[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for i := 255; i < 512; i++ {
		gfExp[i] = gfExp[i-255]
	}
}

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	for i := 0; i < degree; i++ {
		next := make([]byte, len(poly)+1)
		factor := gfExp[i]
		for j, coef := range poly {
			next[j] ^= coef
			next[j+1] ^= gfMul(coef, factor)
		}
		poly = next
	}
	return poly
}

func rsComputeECC(data []byte, ecLen int) []byte {
	gen := rsGeneratorPoly(ecLen)
	rem := make([]byte, ecLen)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[ecLen-1] = 0
		if factor != 0 {
			for i := 0; i < ecLen; i++ {
				rem[i] ^= gfMul(gen[i+1], factor)
			}
		}
	}
	return rem
}

// GenerateQRCodeSVG encodes content into an offline standard QR Code SVG (EC Level L, Byte Mode).
func GenerateQRCodeSVG(content string) (string, error) {
	data := []byte(content)
	if len(data) == 0 {
		return "", fmt.Errorf("qr content is empty")
	}

	var spec *qrVersionSpec
	for i := range qrSpecsL {
		s := &qrSpecsL[i]
		capBytes := s.group1Blocks*s.group1Data + s.group2Blocks*s.group2Data
		headerBits := 4 + 8
		if s.version >= 10 {
			headerBits = 4 + 16
		}
		if headerBits+len(data)*8 <= capBytes*8 {
			spec = s
			break
		}
	}
	if spec == nil {
		return "", fmt.Errorf("qr content too long (%d bytes)", len(data))
	}

	// Build bit stream: Mode 0100 (Byte), length, payload, terminator, padding
	totalDataBytes := spec.group1Blocks*spec.group1Data + spec.group2Blocks*spec.group2Data
	bits := make([]byte, 0, totalDataBytes*8)
	appendBits := func(val uint32, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, byte((val>>uint(i))&1))
		}
	}
	appendBits(0b0100, 4)
	if spec.version >= 10 {
		appendBits(uint32(len(data)), 16)
	} else {
		appendBits(uint32(len(data)), 8)
	}
	for _, b := range data {
		appendBits(uint32(b), 8)
	}
	// Terminator up to 4 zero bits
	for i := 0; i < 4 && len(bits) < totalDataBytes*8; i++ {
		bits = append(bits, 0)
	}
	// Pad to byte boundary
	for len(bits)%8 != 0 {
		bits = append(bits, 0)
	}
	dataBytes := make([]byte, 0, totalDataBytes)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			b = (b << 1) | bits[i+j]
		}
		dataBytes = append(dataBytes, b)
	}
	padSeq := [2]byte{0xEC, 0x11}
	for i := 0; len(dataBytes) < totalDataBytes; i++ {
		dataBytes = append(dataBytes, padSeq[i%2])
	}

	// Split into RS blocks & interleave
	numBlocks := spec.group1Blocks + spec.group2Blocks
	dataBlocks := make([][]byte, 0, numBlocks)
	ecBlocks := make([][]byte, 0, numBlocks)
	offset := 0
	for i := 0; i < spec.group1Blocks; i++ {
		blk := dataBytes[offset : offset+spec.group1Data]
		offset += spec.group1Data
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsComputeECC(blk, spec.ecPerBlock))
	}
	for i := 0; i < spec.group2Blocks; i++ {
		blk := dataBytes[offset : offset+spec.group2Data]
		offset += spec.group2Data
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsComputeECC(blk, spec.ecPerBlock))
	}

	finalBytes := make([]byte, 0, spec.totalCodewords)
	maxDataLen := spec.group1Data
	if spec.group2Data > maxDataLen {
		maxDataLen = spec.group2Data
	}
	for col := 0; col < maxDataLen; col++ {
		for _, blk := range dataBlocks {
			if col < len(blk) {
				finalBytes = append(finalBytes, blk[col])
			}
		}
	}
	for col := 0; col < spec.ecPerBlock; col++ {
		for _, ec := range ecBlocks {
			finalBytes = append(finalBytes, ec[col])
		}
	}

	// Allocate matrix
	size := spec.version*4 + 17
	modules := make([][]bool, size)
	isFunc := make([][]bool, size)
	for y := 0; y < size; y++ {
		modules[y] = make([]bool, size)
		isFunc[y] = make([]bool, size)
	}
	setFunc := func(x, y int, dark bool) {
		if x >= 0 && x < size && y >= 0 && y < size {
			modules[y][x] = dark
			isFunc[y][x] = true
		}
	}

	// Finder patterns + separators
	drawFinder := func(cx, cy int) {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := cx+dx, cy+dy
				if x < 0 || x >= size || y < 0 || y >= size {
					continue
				}
				dist := maxInt(absInt(dx), absInt(dy))
				dark := dist != 2 && dist != 4
				setFunc(x, y, dark)
			}
		}
	}
	drawFinder(3, 3)
	drawFinder(size-4, 3)
	drawFinder(3, size-4)

	// Timing patterns
	for i := 8; i < size-8; i++ {
		dark := i%2 == 0
		if !isFunc[6][i] {
			setFunc(i, 6, dark)
		}
		if !isFunc[i][6] {
			setFunc(6, i, dark)
		}
	}

	// Alignment patterns
	for _, cy := range spec.alignCenters {
		for _, cx := range spec.alignCenters {
			if isFunc[cy][cx] {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					dist := maxInt(absInt(dx), absInt(dy))
					setFunc(cx+dx, cy+dy, dist != 1)
				}
			}
		}
	}

	// Reserve format info & dark module
	for i := 0; i <= 8; i++ {
		if i != 6 {
			isFunc[8][i] = true
			isFunc[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		isFunc[8][size-1-i] = true
		isFunc[size-1-i][8] = true
	}
	setFunc(8, size-8, true) // Dark module

	// Version info for version >= 7
	if spec.version >= 7 {
		vBits := qrVersionInfoBits(spec.version)
		for i := 0; i < 18; i++ {
			dark := ((vBits >> uint(i)) & 1) != 0
			a := size - 11 + i%3
			b := i / 3
			setFunc(a, b, dark)
			setFunc(b, a, dark)
		}
	}

	// Place data bits in zig-zag order
	bitIdx := 0
	totalBits := len(finalBytes) * 8
	for right := size - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		upward := ((right + 1) & 2) == 0
		for vert := 0; vert < size; vert++ {
			y := vert
			if upward {
				y = size - 1 - vert
			}
			for j := 0; j < 2; j++ {
				x := right - j
				if isFunc[y][x] {
					continue
				}
				dark := false
				if bitIdx < totalBits {
					dark = ((finalBytes[bitIdx>>3] >> uint(7-(bitIdx&7))) & 1) != 0
					bitIdx++
				}
				modules[y][x] = dark
			}
		}
	}

	// Apply mask pattern 0 ((x+y)%2 == 0) — standard, deterministic, fast
	const maskID = 0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if !isFunc[y][x] && (x+y)%2 == 0 {
				modules[y][x] = !modules[y][x]
			}
		}
	}

	// Write format info (EC Level L = 01, maskID = 0)
	fmtBits := qrFormatInfoBits(0b01, maskID)
	for i := 0; i <= 5; i++ {
		modules[8][i] = ((fmtBits >> uint(14-i)) & 1) != 0
	}
	modules[8][7] = ((fmtBits >> 8) & 1) != 0
	modules[8][8] = ((fmtBits >> 7) & 1) != 0
	modules[7][8] = ((fmtBits >> 6) & 1) != 0
	for i := 0; i <= 5; i++ {
		modules[5-i][8] = ((fmtBits >> uint(5-i)) & 1) != 0
	}
	for i := 0; i < 8; i++ {
		modules[8][size-1-i] = ((fmtBits >> uint(i)) & 1) != 0
	}
	for i := 0; i < 7; i++ {
		modules[size-1-i][8] = ((fmtBits >> uint(14-i)) & 1) != 0
	}

	// Render compact SVG with 4-module quiet zone
	const quiet = 4
	vb := size + quiet*2
	var sb strings.Builder
	sb.Grow(size * size * 3)
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="180" height="180" shape-rendering="crispEdges"><rect width="%d" height="%d" fill="#ffffff"/><path fill="#0f172a" d="`, vb, vb, vb, vb)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if modules[y][x] {
				fmt.Fprintf(&sb, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String(), nil
}

func qrFormatInfoBits(ecLevelBits int, mask int) uint32 {
	data := uint32((ecLevelBits << 3) | mask)
	rem := data << 10
	for i := 14; i >= 10; i-- {
		if (rem & (1 << uint(i))) != 0 {
			rem ^= 0x537 << uint(i-10)
		}
	}
	return ((data << 10) | rem) ^ 0x5412
}

func qrVersionInfoBits(version int) uint32 {
	rem := uint32(version) << 12
	for i := 17; i >= 12; i-- {
		if (rem & (1 << uint(i))) != 0 {
			rem ^= 0x1F25 << uint(i-12)
		}
	}
	return (uint32(version) << 12) | rem
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
