package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultComputeGatewayMaxConcurrent     = 2
	DefaultComputeGatewayTimeout           = 300 * time.Second
	DefaultComputeGatewayQueueWaitTimeout  = 15 * time.Second
	DefaultComputeGatewayRateLimitCooldown = 60 * time.Second
	MaxComputeGatewayAuditLogs             = 20
	DefaultClaudeSessionCacheMaxEntries    = 64
	DefaultClaudeSessionCacheTTL           = 55 * time.Minute
)

type ComputeGatewayConfig struct {
	Enabled          bool              `json:"enabled"`
	Port             int               `json:"port"`
	Token            string            `json:"token"`
	RouterTokens     map[string]string `json:"router_tokens,omitempty"` // routerID -> dedicated Bearer token
	DisableTools     bool              `json:"disable_tools"`
	SessionCache     bool              `json:"session_cache"`
	MaxConcurrent    int               `json:"max_concurrent,omitempty"`
	QueueWaitTimeout time.Duration     `json:"-"` // <=0 fails fast with 429; >0 queues up to this duration
}

// GatewayRouterStats tracks per-router usage & health when multiple routers share one desktop helper.
type GatewayRouterStats struct {
	RouterID         string `json:"router_id"`
	TotalRequests    int64  `json:"total_requests"`
	SuccessCount     int64  `json:"success_count"`
	ErrorCount       int64  `json:"error_count"`
	RateLimitedCount int64  `json:"rate_limited_count,omitempty"`
	LastClientIP     string `json:"last_client_ip,omitempty"`
	LastRequestAt    string `json:"last_request_at,omitempty"`
}

type engineCooldownEntry struct {
	until  time.Time
	reason string
}

type gatewayContextKey string

const gatewayRouterIDCtxKey gatewayContextKey = "cairn_gateway_router_id"

type GatewayEndpointCandidate struct {
	IP       string `json:"ip"`
	BaseURL  string `json:"base_url"`
	Kind     string `json:"kind"` // "mesh" | "lan" | "other" | "loopback"
	Label    string `json:"label"`
	Priority int    `json:"priority"`
}

type ComputeGatewayAuditEntry struct {
	Time       string `json:"time"`
	ClientIP   string `json:"client_ip"`
	Model      string `json:"model"`
	Engine     string `json:"engine"`
	Stream     bool   `json:"stream"`
	StatusCode int    `json:"status_code"`
	DurationMs int64  `json:"duration_ms"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

type ComputeGatewayStatus struct {
	Enabled                    bool                       `json:"enabled"`
	AutoEnabled                bool                       `json:"auto_enabled,omitempty"`
	Running                    bool                       `json:"running"`
	Port                       int                        `json:"port"`
	ListenAddr                 string                     `json:"listen_addr,omitempty"`
	ListenError                string                     `json:"listen_error,omitempty"`
	Token                      string                     `json:"token"`
	DisableTools               bool                       `json:"disable_tools"`
	SessionCache               bool                       `json:"session_cache"`
	KeepAwake                  bool                       `json:"keep_awake"`
	KeepAwakeActive            bool                       `json:"keep_awake_active,omitempty"`
	SessionCacheHits           int                        `json:"session_cache_hits"`
	SessionCacheMisses         int                        `json:"session_cache_misses"`
	ActiveSessions             int                        `json:"active_sessions"`
	CacheHitRate               float64                    `json:"cache_hit_rate"`
	TotalInputTokens           int64                      `json:"total_input_tokens"`
	TotalCacheReadTokens       int64                      `json:"total_cache_read_tokens"`
	TotalCacheCreationTokens   int64                      `json:"total_cache_creation_tokens"`
	TotalOutputTokens          int64                      `json:"total_output_tokens"`
	TotalEquivCostUSD          float64                    `json:"total_equiv_cost_usd"`
	TotalCacheSavedUSD         float64                    `json:"total_cache_saved_usd"`
	Window5hCostUSD            float64                    `json:"window_5h_cost_usd"`
	Window5hSavedUSD           float64                    `json:"window_5h_saved_usd"`
	Window5hRequests           int64                      `json:"window_5h_requests"`
	Window5hCacheHitRate       float64                    `json:"window_5h_cache_hit_rate"`
	TodayCostUSD               float64                    `json:"today_cost_usd"`
	TodaySavedUSD              float64                    `json:"today_saved_usd"`
	TodayRequests              int64                      `json:"today_requests"`
	ConsecutiveMultiTurnMisses int                        `json:"consecutive_multi_turn_misses"`
	CacheMissAlert             bool                       `json:"cache_miss_alert"`
	MaxConcurrent              int                        `json:"max_concurrent"`
	ActiveRequests             int                        `json:"active_requests"`
	QueuedRequests             int                        `json:"queued_requests,omitempty"`
	TotalRequests              int                        `json:"total_requests"`
	SuccessCount               int                        `json:"success_count"`
	ErrorCount                 int                        `json:"error_count"`
	EngineCooldowns            map[string]string          `json:"engine_cooldowns,omitempty"`
	RouterStats                []GatewayRouterStats       `json:"router_stats,omitempty"`
	Endpoints                  []GatewayEndpointCandidate `json:"endpoints"`
	Models                     []string                   `json:"models"`
	AuditLogs                  []ComputeGatewayAuditEntry `json:"audit_logs"`
}

// ClaudeTokenUsage captures official token billing metrics emitted by Claude CLI stream-json.
type ClaudeTokenUsage struct {
	InputTokens              int64   `json:"input_tokens"`
	CacheReadInputTokens     int64   `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64   `json:"cache_creation_input_tokens"`
	OutputTokens             int64   `json:"output_tokens"`
	TotalCostUSD             float64 `json:"total_cost_usd,omitempty"`
}

func (u ClaudeTokenUsage) HasAny() bool {
	return u.InputTokens > 0 || u.CacheReadInputTokens > 0 || u.CacheCreationInputTokens > 0 || u.OutputTokens > 0 || u.TotalCostUSD > 0
}

// CacheHitRatePercent returns official Prompt Caching hit rate as 0.0 ~ 100.0 (%).
func (u ClaudeTokenUsage) CacheHitRatePercent() float64 {
	denom := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	if denom <= 0 {
		return 0
	}
	return math.Round(float64(u.CacheReadInputTokens)*1000.0/float64(denom)) / 10.0
}

// estimateClaudeCostAndSavings computes equivalent official Anthropic API cost (USD) and
// estimated Prompt Caching savings (USD) for a Claude token usage record.
// Prefers official CLI-reported total_cost_usd when > 0, falling back to official list prices.
func estimateClaudeCostAndSavings(model string, u ClaudeTokenUsage) (equivUSD, savedUSD float64) {
	lower := strings.ToLower(strings.TrimSpace(model))
	// Official Anthropic list pricing (USD per 1M tokens)
	inPrice, outPrice, cacheReadPrice, cacheCreatePrice := 3.0, 15.0, 0.30, 3.75 // Sonnet / default
	switch {
	case strings.Contains(lower, "fable") || strings.Contains(lower, "opus"):
		inPrice, outPrice, cacheReadPrice, cacheCreatePrice = 15.0, 75.0, 1.50, 18.75
	case strings.Contains(lower, "haiku"):
		inPrice, outPrice, cacheReadPrice, cacheCreatePrice = 0.80, 4.0, 0.08, 1.00
	}

	if u.TotalCostUSD > 0 {
		equivUSD = u.TotalCostUSD
	} else {
		equivUSD = (float64(u.InputTokens)*inPrice +
			float64(u.OutputTokens)*outPrice +
			float64(u.CacheReadInputTokens)*cacheReadPrice +
			float64(u.CacheCreationInputTokens)*cacheCreatePrice) / 1e6
	}
	if u.CacheReadInputTokens > 0 {
		savedUSD = float64(u.CacheReadInputTokens) * (inPrice - cacheReadPrice) / 1e6
	}
	return equivUSD, savedUSD
}

// ============================================================================
// Claude CLI In-Process Session Reuse Cache (--resume / Prompt Caching)
// ============================================================================

type claudeSessionEntry struct {
	sessionID string
	expiresAt time.Time
	lastUsed  time.Time
}

type claudeSessionCache struct {
	mu         sync.Mutex
	entries    map[string]claudeSessionEntry
	maxEntries int
	ttl        time.Duration
	nowFn      func() time.Time
}

func newClaudeSessionCache(maxEntries int, ttl time.Duration) *claudeSessionCache {
	if maxEntries <= 0 {
		maxEntries = DefaultClaudeSessionCacheMaxEntries
	}
	if ttl <= 0 {
		ttl = DefaultClaudeSessionCacheTTL
	}
	return &claudeSessionCache{
		entries:    make(map[string]claudeSessionEntry),
		maxEntries: maxEntries,
		ttl:        ttl,
		nowFn:      time.Now,
	}
}

func (c *claudeSessionCache) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *claudeSessionCache) pruneLocked(now time.Time) {
	for k, v := range c.entries {
		if !now.Before(v.expiresAt) {
			delete(c.entries, k)
		}
	}
}

func (c *claudeSessionCache) Get(fingerprint string) (string, bool) {
	if c == nil || strings.TrimSpace(fingerprint) == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	c.pruneLocked(now)
	ent, ok := c.entries[fingerprint]
	if !ok || strings.TrimSpace(ent.sessionID) == "" {
		return "", false
	}
	ent.lastUsed = now
	c.entries[fingerprint] = ent
	return ent.sessionID, true
}

func (c *claudeSessionCache) Put(fingerprint, sessionID string) {
	if c == nil || strings.TrimSpace(fingerprint) == "" || strings.TrimSpace(sessionID) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	c.pruneLocked(now)
	if _, exists := c.entries[fingerprint]; !exists && len(c.entries) >= c.maxEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, v := range c.entries {
			if first || v.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.lastUsed
				first = false
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[fingerprint] = claudeSessionEntry{
		sessionID: strings.TrimSpace(sessionID),
		expiresAt: now.Add(c.ttl),
		lastUsed:  now,
	}
}

func (c *claudeSessionCache) Delete(fingerprint string) {
	if c == nil || strings.TrimSpace(fingerprint) == "" {
		return
	}
	c.mu.Lock()
	delete(c.entries, fingerprint)
	c.mu.Unlock()
}

func (c *claudeSessionCache) ActiveCount() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pruneLocked(c.now())
	return len(c.entries)
}

// GetComputeGatewaySessionsDir returns the isolated working directory for gateway-spawned
// Claude CLI subprocesses (%LOCALAPPDATA%\Cairn\gateway-sessions), preventing pollution of
// the user's daily project Claude Code session history.
func GetComputeGatewaySessionsDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		} else {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "Cairn", "gateway-sessions")
}

// GetComputeGatewayStatsPath returns the persistent billing/usage file path
// (%LOCALAPPDATA%\Cairn\gateway_stats.json).
func GetComputeGatewayStatsPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		} else {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "Cairn", "gateway_stats.json")
}

// GatewayUsageRecord stores a single gateway billing sample for 5h sliding window and daily totals.
type GatewayUsageRecord struct {
	TS                  int64   `json:"ts"`
	EquivCostUSD        float64 `json:"equiv_cost_usd"`
	CacheSavedUSD       float64 `json:"cache_saved_usd"`
	CacheReadTokens     int64   `json:"cache_read_tokens"`
	CacheCreationTokens int64   `json:"cache_creation_tokens,omitempty"`
	InputTokens         int64   `json:"input_tokens"`
	OutputTokens        int64   `json:"output_tokens"`
	SessionHit          bool    `json:"session_hit"`
}

type persistedGatewayStats struct {
	Version                  int                  `json:"version"`
	UpdatedAt                string               `json:"updated_at"`
	TotalInputTokens         int64                `json:"total_input_tokens"`
	TotalCacheReadTokens     int64                `json:"total_cache_read_tokens"`
	TotalCacheCreationTokens int64                `json:"total_cache_creation_tokens"`
	TotalOutputTokens        int64                `json:"total_output_tokens"`
	TotalEquivCostUSD        float64              `json:"total_equiv_cost_usd"`
	TotalCacheSavedUSD       float64              `json:"total_cache_saved_usd"`
	SessionCacheHits         int                  `json:"session_cache_hits"`
	SessionCacheMisses       int                  `json:"session_cache_misses"`
	Records                  []GatewayUsageRecord `json:"records"`
}

type gatewayUsageWindows struct {
	Window5hCostUSD      float64
	Window5hSavedUSD     float64
	Window5hRequests     int64
	Window5hCacheHitRate float64
	TodayCostUSD         float64
	TodaySavedUSD        float64
	TodayRequests        int64
}

// computeClaudeSessionFingerprint builds a deterministic SHA-256 hash over model, disableTools,
// and the conversation history (system prompt + prior N-1 turns).
func computeClaudeSessionFingerprint(cliModelArg string, disableTools bool, history []ComputeChatMessage) string {
	h := sha256.New()
	_, _ = io.WriteString(h, "cairn-claude-sess-v1\x00")
	_, _ = io.WriteString(h, strings.ToLower(strings.TrimSpace(cliModelArg)))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strconv.FormatBool(disableTools))
	_, _ = io.WriteString(h, "\x00")
	for _, m := range history {
		_, _ = io.WriteString(h, strings.ToLower(strings.TrimSpace(m.Role)))
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, strings.TrimSpace(m.Content))
		_, _ = io.WriteString(h, "\x1e")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ComputeGatewayServer exposes local AI CLIs (Claude Code / Codex / Gemini / CodeBuddy) and local HTTP models
// (Ollama / LM Studio) as a standard OpenAI-compatible HTTP/SSE server for LAN / mesh clients.
type ComputeGatewayServer struct {
	lifecycleMu    sync.Mutex // serializes ApplyConfig and Stop (strict lock order: lifecycleMu -> mu)
	mu             sync.Mutex
	cfg            ComputeGatewayConfig
	listenHost     string // default "0.0.0.0", overridable in unit tests (e.g. "127.0.0.1")
	sessionsDir    string // optional override; defaults to GetComputeGatewaySessionsDir()
	statsPath      string // optional override; defaults to GetComputeGatewayStatsPath()
	statsSaveMu    sync.Mutex
	nowFn          func() time.Time
	requestTimeout time.Duration
	getEngines     func(ctx context.Context) []ComputeEngineInfo
	onAudit        func(rec ComputeAuditRecord)
	httpClient     *http.Client
	sessionCache   *claudeSessionCache
	quotaGuard     *LocalAIPool

	listener                   net.Listener
	server                     *http.Server
	running                    bool
	runningPort                int
	listenAddr                 string
	listenError                string
	activeRequests             int
	queuedRequests             int
	slotNotify                 chan struct{}
	rateLimitCooldown          time.Duration
	engineCooldowns            map[string]engineCooldownEntry
	routerStats                map[string]*GatewayRouterStats
	totalRequests              int
	successCount               int
	errorCount                 int
	sessionCacheHits           int
	sessionCacheMisses         int
	consecutiveMultiTurnMisses int
	totalInputTokens           int64
	totalCacheReadTokens       int64
	totalCacheCreationTokens   int64
	totalOutputTokens          int64
	totalEquivCostUSD          float64
	totalCacheSavedUSD         float64
	usageRecords               []GatewayUsageRecord
	onStatsUpdated             func()
	lastStatsNotifyAt          time.Time
	auditLogs                  []ComputeGatewayAuditEntry
	bgWG                       sync.WaitGroup
	stopped                    bool
}

func NewComputeGatewayServer(
	getEngines func(ctx context.Context) []ComputeEngineInfo,
	onAudit func(rec ComputeAuditRecord),
) *ComputeGatewayServer {
	s := &ComputeGatewayServer{
		cfg: ComputeGatewayConfig{
			Enabled:       false,
			Port:          DefaultComputeGatewayPort,
			DisableTools:  true,
			SessionCache:  true,
			MaxConcurrent: DefaultComputeGatewayMaxConcurrent,
		},
		listenHost:     "0.0.0.0",
		statsPath:      GetComputeGatewayStatsPath(),
		nowFn:          time.Now,
		requestTimeout: DefaultComputeGatewayTimeout,
		getEngines:     getEngines,
		onAudit:        onAudit,
		httpClient: &http.Client{
			Transport: &http.Transport{
				Proxy: nil, // Strict direct localhost forwarding for Ollama / LM Studio / Custom local API
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		sessionCache:      newClaudeSessionCache(DefaultClaudeSessionCacheMaxEntries, DefaultClaudeSessionCacheTTL),
		slotNotify:        make(chan struct{}),
		rateLimitCooldown: DefaultComputeGatewayRateLimitCooldown,
		engineCooldowns:   make(map[string]engineCooldownEntry),
		routerStats:       make(map[string]*GatewayRouterStats),
		usageRecords:      []GatewayUsageRecord{},
		auditLogs:         []ComputeGatewayAuditEntry{},
	}
	s.loadPersistedStats()
	return s
}

func (s *ComputeGatewayServer) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *ComputeGatewayServer) pruneUsageRecordsLocked(now time.Time) {
	cutoff24h := now.Add(-24 * time.Hour).Unix()
	if len(s.usageRecords) == 0 {
		return
	}
	kept := s.usageRecords[:0]
	for _, rec := range s.usageRecords {
		if rec.TS >= cutoff24h {
			kept = append(kept, rec)
		}
	}
	s.usageRecords = kept
}

func (s *ComputeGatewayServer) computeUsageWindowsLocked(now time.Time) gatewayUsageWindows {
	cutoff5h := now.Add(-5 * time.Hour).Unix()
	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).Unix()

	var w5hCost, w5hSaved float64
	var w5hReqs int64
	var w5hUsage ClaudeTokenUsage
	var todayCost, todaySaved float64
	var todayReqs int64

	for _, rec := range s.usageRecords {
		if rec.TS >= cutoff5h {
			w5hCost += rec.EquivCostUSD
			w5hSaved += rec.CacheSavedUSD
			w5hReqs++
			w5hUsage.InputTokens += rec.InputTokens
			w5hUsage.CacheReadInputTokens += rec.CacheReadTokens
			w5hUsage.CacheCreationInputTokens += rec.CacheCreationTokens
			w5hUsage.OutputTokens += rec.OutputTokens
		}
		if rec.TS >= todayStart {
			todayCost += rec.EquivCostUSD
			todaySaved += rec.CacheSavedUSD
			todayReqs++
		}
	}

	return gatewayUsageWindows{
		Window5hCostUSD:      math.Round(w5hCost*1e6) / 1e6,
		Window5hSavedUSD:     math.Round(w5hSaved*1e6) / 1e6,
		Window5hRequests:     w5hReqs,
		Window5hCacheHitRate: w5hUsage.CacheHitRatePercent(),
		TodayCostUSD:         math.Round(todayCost*1e6) / 1e6,
		TodaySavedUSD:        math.Round(todaySaved*1e6) / 1e6,
		TodayRequests:        todayReqs,
	}
}

func (s *ComputeGatewayServer) loadPersistedStats() {
	s.mu.Lock()
	p := strings.TrimSpace(s.statsPath)
	now := s.now()
	s.mu.Unlock()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var parsed persistedGatewayStats
	if err := json.Unmarshal(stripUTF8BOM(data), &parsed); err != nil {
		return
	}
	s.mu.Lock()
	s.totalInputTokens = parsed.TotalInputTokens
	s.totalCacheReadTokens = parsed.TotalCacheReadTokens
	s.totalCacheCreationTokens = parsed.TotalCacheCreationTokens
	s.totalOutputTokens = parsed.TotalOutputTokens
	s.totalEquivCostUSD = parsed.TotalEquivCostUSD
	s.totalCacheSavedUSD = parsed.TotalCacheSavedUSD
	s.sessionCacheHits = parsed.SessionCacheHits
	s.sessionCacheMisses = parsed.SessionCacheMisses
	if len(parsed.Records) > 0 {
		s.usageRecords = make([]GatewayUsageRecord, len(parsed.Records))
		copy(s.usageRecords, parsed.Records)
		s.pruneUsageRecordsLocked(now)
	}
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) savePersistedStatsSnapshot(path string, snap persistedGatewayStats) {
	path = strings.TrimSpace(path)
	if path == "" {
		return
	}
	s.statsSaveMu.Lock()
	defer s.statsSaveMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return
	}
	b = append(b, '\n')
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, b, 0600); err != nil {
		return
	}
	_ = os.Rename(tmpPath, path)
}

func cloneRouterTokensMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		id := strings.TrimSpace(k)
		tok := strings.TrimSpace(v)
		if id != "" && tok != "" {
			out[id] = tok
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// SetRouterTokens hot-updates the set of authorized per-router Bearer tokens without restarting the listener.
func (s *ComputeGatewayServer) SetRouterTokens(tokens map[string]string) {
	s.mu.Lock()
	s.cfg.RouterTokens = cloneRouterTokensMap(tokens)
	s.mu.Unlock()
}

// SetQuotaPool binds an optional LocalAIPool quota guard so external sharing requests respect
// daily soft limits and gracefully yield back to the router lightweight API.
func (s *ComputeGatewayServer) SetQuotaPool(p *LocalAIPool) {
	s.mu.Lock()
	s.quotaGuard = p
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) normalizeConfig(cfg ComputeGatewayConfig, allowZeroPort bool) ComputeGatewayConfig {
	if !allowZeroPort || cfg.Port < 0 || cfg.Port > 65535 {
		cfg.Port = NormalizeComputeGatewayPort(cfg.Port)
	}
	cfg.Token = strings.TrimSpace(cfg.Token)
	cfg.RouterTokens = cloneRouterTokensMap(cfg.RouterTokens)
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultComputeGatewayMaxConcurrent
	}
	return cfg
}

// ApplyConfig starts, stops, or hot-restarts the OpenAI gateway HTTP listener according to cfg.
// Once Stop() has been called, ApplyConfig permanently refuses to open a new listener.
func (s *ComputeGatewayServer) ApplyConfig(cfg ComputeGatewayConfig) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	allowZero := s.listenHost == "127.0.0.1"
	cfg = s.normalizeConfig(cfg, allowZero)
	if s.stopped {
		cfg.Enabled = false
		s.cfg = cfg
		s.mu.Unlock()
		return nil
	}

	oldSrv := s.server
	oldRunning := s.running
	oldPort := s.runningPort

	// If already running on the exact same port and still enabled, update config in place without dropping connections.
	if cfg.Enabled && oldRunning && oldSrv != nil && (cfg.Port == oldPort && cfg.Port != 0) {
		s.cfg = cfg
		s.listenError = ""
		s.mu.Unlock()
		return nil
	}

	// Otherwise stop existing server first (if any).
	s.cfg = cfg
	s.server = nil
	s.listener = nil
	s.running = false
	s.runningPort = 0
	s.listenAddr = ""
	s.listenError = ""
	host := s.listenHost
	if strings.TrimSpace(host) == "" {
		host = "0.0.0.0"
	}
	s.mu.Unlock()

	if oldSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = oldSrv.Shutdown(ctx)
		cancel()
	}

	if !cfg.Enabled {
		return nil
	}

	addr := fmt.Sprintf("%s:%d", host, cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Lock()
		s.listenError = fmt.Sprintf("端口 %d 监听失败：%v", cfg.Port, err)
		s.running = false
		s.mu.Unlock()
		return err
	}

	actualPort := cfg.Port
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		actualPort = tcpAddr.Port
	}

	srv := &http.Server{
		Handler:           s.buildHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0, // Must remain 0 for long-running SSE streams
		IdleTimeout:       120 * time.Second,
	}

	s.mu.Lock()
	s.listener = ln
	s.server = srv
	s.running = true
	s.runningPort = actualPort
	s.listenAddr = ln.Addr().String()
	s.listenError = ""
	if s.cfg.Port == 0 {
		s.cfg.Port = actualPort
	}
	s.bgWG.Add(1)
	s.mu.Unlock()

	go func(server *http.Server, listener net.Listener) {
		defer s.bgWG.Done()
		serveErr := server.Serve(listener)
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.mu.Lock()
			if s.server == server {
				s.running = false
				s.listenError = serveErr.Error()
			}
			s.mu.Unlock()
		}
	}(srv, ln)

	return nil
}

// Stop permanently shuts down the gateway HTTP server and waits for background goroutines/callbacks.
func (s *ComputeGatewayServer) Stop() {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	s.mu.Lock()
	oldSrv := s.server
	oldLn := s.listener
	s.server = nil
	s.listener = nil
	s.running = false
	s.runningPort = 0
	s.listenAddr = ""
	s.stopped = true
	s.mu.Unlock()

	if oldSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = oldSrv.Shutdown(ctx)
	} else if oldLn != nil {
		_ = oldLn.Close()
	}
	s.bgWG.Wait()
}

func (s *ComputeGatewayServer) Status(ctx context.Context) ComputeGatewayStatus {
	var engines []ComputeEngineInfo
	if s.getEngines != nil {
		engines = s.getEngines(ctx)
	}
	modelItems := buildOpenAIModelList(engines)
	modelIDs := make([]string, 0, len(modelItems))
	for _, m := range modelItems {
		modelIDs = append(modelIDs, m.ID)
	}

	s.mu.Lock()
	cfg := s.cfg
	running := s.running
	port := cfg.Port
	if running && s.runningPort > 0 {
		port = s.runningPort
	}
	listenAddr := s.listenAddr
	listenErr := s.listenError
	active := s.activeRequests
	queued := s.queuedRequests
	total := s.totalRequests
	succ := s.successCount
	errCnt := s.errorCount
	now := s.now()
	var cooldowns map[string]string
	for engID, cd := range s.engineCooldowns {
		if now.Before(cd.until) {
			if cooldowns == nil {
				cooldowns = make(map[string]string)
			}
			remSec := int(math.Ceil(cd.until.Sub(now).Seconds()))
			cooldowns[engID] = fmt.Sprintf("%s（剩余 %ds）", cd.reason, remSec)
		} else {
			delete(s.engineCooldowns, engID)
		}
	}
	var routerStats []GatewayRouterStats
	if len(s.routerStats) > 0 {
		routerStats = make([]GatewayRouterStats, 0, len(s.routerStats))
		for _, rs := range s.routerStats {
			routerStats = append(routerStats, *rs)
		}
		sort.Slice(routerStats, func(i, j int) bool {
			return routerStats[i].RouterID < routerStats[j].RouterID
		})
	}
	cacheHits := s.sessionCacheHits
	cacheMisses := s.sessionCacheMisses
	consecMisses := s.consecutiveMultiTurnMisses
	totUsage := ClaudeTokenUsage{
		InputTokens:              s.totalInputTokens,
		CacheReadInputTokens:     s.totalCacheReadTokens,
		CacheCreationInputTokens: s.totalCacheCreationTokens,
		OutputTokens:             s.totalOutputTokens,
	}
	equivCostUSD := math.Round(s.totalEquivCostUSD*1e6) / 1e6
	cacheSavedUSD := math.Round(s.totalCacheSavedUSD*1e6) / 1e6
	win := s.computeUsageWindowsLocked(s.now())
	logs := make([]ComputeGatewayAuditEntry, len(s.auditLogs))
	copy(logs, s.auditLogs)
	s.mu.Unlock()

	activeSessions := 0
	if s.sessionCache != nil {
		activeSessions = s.sessionCache.ActiveCount()
	}

	return ComputeGatewayStatus{
		Enabled:                    cfg.Enabled,
		Running:                    running,
		Port:                       port,
		ListenAddr:                 listenAddr,
		ListenError:                listenErr,
		Token:                      cfg.Token,
		DisableTools:               cfg.DisableTools,
		SessionCache:               cfg.SessionCache,
		SessionCacheHits:           cacheHits,
		SessionCacheMisses:         cacheMisses,
		ActiveSessions:             activeSessions,
		CacheHitRate:               totUsage.CacheHitRatePercent(),
		TotalInputTokens:           totUsage.InputTokens,
		TotalCacheReadTokens:       totUsage.CacheReadInputTokens,
		TotalCacheCreationTokens:   totUsage.CacheCreationInputTokens,
		TotalOutputTokens:          totUsage.OutputTokens,
		TotalEquivCostUSD:          equivCostUSD,
		TotalCacheSavedUSD:         cacheSavedUSD,
		Window5hCostUSD:            win.Window5hCostUSD,
		Window5hSavedUSD:           win.Window5hSavedUSD,
		Window5hRequests:           win.Window5hRequests,
		Window5hCacheHitRate:       win.Window5hCacheHitRate,
		TodayCostUSD:               win.TodayCostUSD,
		TodaySavedUSD:              win.TodaySavedUSD,
		TodayRequests:              win.TodayRequests,
		ConsecutiveMultiTurnMisses: consecMisses,
		CacheMissAlert:             consecMisses >= 3,
		MaxConcurrent:              cfg.MaxConcurrent,
		ActiveRequests:             active,
		QueuedRequests:             queued,
		TotalRequests:              total,
		SuccessCount:               succ,
		ErrorCount:                 errCnt,
		EngineCooldowns:            cooldowns,
		RouterStats:                routerStats,
		Endpoints:                  DetectGatewayEndpoints(port),
		Models:                     modelIDs,
		AuditLogs:                  logs,
	}
}

// SetOnStatsUpdated registers an optional callback invoked asynchronously (throttled ~2s)
// whenever gateway usage/billing stats are updated, allowing near-real-time router heartbeat sync.
func (s *ComputeGatewayServer) SetOnStatsUpdated(fn func()) {
	s.mu.Lock()
	s.onStatsUpdated = fn
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) notifyStatsUpdatedAsync() {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	cb := s.onStatsUpdated
	if cb == nil {
		s.mu.Unlock()
		return
	}
	now := time.Now()
	if !s.lastStatsNotifyAt.IsZero() && now.Sub(s.lastStatsNotifyAt) < 2*time.Second {
		s.mu.Unlock()
		return
	}
	s.lastStatsNotifyAt = now
	s.bgWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.bgWG.Done()
		cb()
	}()
}

// HeartbeatInfo returns optional OpenAI shared gateway metadata to piggyback onto
// authenticated router heartbeats so Cairn Router can auto-proxy without manual IP/Key setup.
func (s *ComputeGatewayServer) HeartbeatInfo(engines []ComputeEngineInfo) ComputeGatewayHeartbeatInfo {
	s.mu.Lock()
	cfg := s.cfg
	running := s.running
	runningPort := s.runningPort
	cacheHits := s.sessionCacheHits
	cacheMisses := s.sessionCacheMisses
	consecMisses := s.consecutiveMultiTurnMisses
	equivCostUSD := math.Round(s.totalEquivCostUSD*1e6) / 1e6
	cacheSavedUSD := math.Round(s.totalCacheSavedUSD*1e6) / 1e6
	win := s.computeUsageWindowsLocked(s.now())
	totUsage := ClaudeTokenUsage{
		InputTokens:              s.totalInputTokens,
		CacheReadInputTokens:     s.totalCacheReadTokens,
		CacheCreationInputTokens: s.totalCacheCreationTokens,
		OutputTokens:             s.totalOutputTokens,
	}
	s.mu.Unlock()

	if !cfg.Enabled {
		return ComputeGatewayHeartbeatInfo{}
	}
	port := cfg.Port
	if running && runningPort > 0 {
		port = runningPort
	}
	port = NormalizeComputeGatewayPort(port)

	candidates := DetectGatewayEndpoints(port)
	var nonLoopback []string
	var fallback []string
	for _, ep := range candidates {
		if ep.Kind == "loopback" {
			fallback = append(fallback, ep.BaseURL)
		} else {
			nonLoopback = append(nonLoopback, ep.BaseURL)
		}
	}
	endpoints := nonLoopback
	if len(endpoints) == 0 {
		endpoints = fallback
	}

	modelItems := buildOpenAIModelList(engines)
	modelIDs := make([]string, 0, len(modelItems))
	for _, m := range modelItems {
		modelIDs = append(modelIDs, m.ID)
	}

	return ComputeGatewayHeartbeatInfo{
		Enabled:           true,
		Port:              port,
		Endpoints:         endpoints,
		Token:             strings.TrimSpace(cfg.Token),
		Models:            modelIDs,
		CacheHitRate:      totUsage.CacheHitRatePercent(),
		CacheReadTokens:   totUsage.CacheReadInputTokens,
		TotalInputTokens:  totUsage.InputTokens,
		TotalOutputTokens: totUsage.OutputTokens,
		SessionHits:       int64(cacheHits),
		SessionMisses:     int64(cacheMisses),
		CacheMissAlert:    consecMisses >= 3,
		EquivCostUSD:      equivCostUSD,
		CacheSavedUSD:     cacheSavedUSD,
		Window5hCostUSD:   win.Window5hCostUSD,
		Window5hSavedUSD:  win.Window5hSavedUSD,
		Window5hRequests:  win.Window5hRequests,
		TodayCostUSD:      win.TodayCostUSD,
		TodaySavedUSD:     win.TodaySavedUSD,
		TodayRequests:     win.TodayRequests,
	}
}

func (s *ComputeGatewayServer) buildHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", s.withCORSAndAuth(s.handleModels))
	mux.HandleFunc("/v1/chat/completions", s.withCORSAndAuth(s.handleChatCompletions))
	mux.HandleFunc("/health", s.withCORS(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "cairn-compute-gateway"})
	}))
	return mux
}

func (s *ComputeGatewayServer) withCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Cairn-CLI-Mode, X-Cairn-Runner-Mode, X-Cairn-Untrusted-Web-Data")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (s *ComputeGatewayServer) matchBearerToken(got string) (routerID string, ok bool) {
	got = strings.TrimSpace(got)
	if got == "" {
		return "", false
	}
	s.mu.Lock()
	primary := strings.TrimSpace(s.cfg.Token)
	routerTokens := make(map[string]string, len(s.cfg.RouterTokens))
	for id, tok := range s.cfg.RouterTokens {
		routerTokens[id] = tok
	}
	s.mu.Unlock()

	if primary != "" && subtle.ConstantTimeCompare([]byte(got), []byte(primary)) == 1 {
		return "default", true
	}
	for id, tok := range routerTokens {
		if tok != "" && subtle.ConstantTimeCompare([]byte(got), []byte(tok)) == 1 {
			return id, true
		}
	}
	return "", false
}

func (s *ComputeGatewayServer) withCORSAndAuth(next http.HandlerFunc) http.HandlerFunc {
	return s.withCORS(func(w http.ResponseWriter, r *http.Request) {
		got := extractBearerToken(r.Header.Get("Authorization"))
		routerID, ok := s.matchBearerToken(got)
		if !ok {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key", "Invalid API key provided.")
			return
		}
		ctx := context.WithValue(r.Context(), gatewayRouterIDCtxKey, routerID)
		next(w, r.WithContext(ctx))
	})
}

func extractBearerToken(authHeader string) string {
	h := strings.TrimSpace(authHeader)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
			"code":    code,
		},
	})
}

// ============================================================================
// GET /v1/models
// ============================================================================

type openAIModelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

func buildOpenAIModelList(engines []ComputeEngineInfo) []openAIModelObject {
	const createdTS = 1735689600
	seen := make(map[string]bool)
	var out []openAIModelObject
	add := func(id, ownedBy string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, openAIModelObject{
			ID:      id,
			Object:  "model",
			Created: createdTS,
			OwnedBy: ownedBy,
		})
	}

	readyCount := 0
	for _, e := range engines {
		if !e.Ready {
			continue
		}
		readyCount++
		switch strings.ToLower(e.ID) {
		case "claude-cli":
			add("🧠 Claude 最强 · Fable 5.2", "anthropic-cli")
			add("⭐ Claude 主力 · Opus 5.5", "anthropic-cli")
			add("💻 Claude 均衡 · Sonnet 5.5", "anthropic-cli")
			add("⚡ Claude 快速 · Haiku 5.5", "anthropic-cli")
			add("claude-fable", "anthropic-cli")
			add("claude-opus", "anthropic-cli")
			add("claude-sonnet", "anthropic-cli")
			add("claude-haiku", "anthropic-cli")
			add("claude-code", "anthropic-cli")
			add("claude-cli", "anthropic-cli")
		case "codex-cli":
			add("codex-cli", "openai-cli")
		case "gemini-cli":
			add("gemini-cli", "google-cli")
		case "codebuddy-cli":
			add("codebuddy-cli", "tencent-cli")
			add("codebuddy-auto", "tencent-cli")
			add("codebuddy", "tencent-cli")
			for _, m := range e.Models {
				if clean := sanitizeCodeBuddyModelID(m); clean != "" {
					add("codebuddy:"+clean, "tencent-cli")
				}
			}
		case "ollama":
			add("ollama", "ollama")
			for _, m := range e.Models {
				add("ollama:"+m, "ollama")
			}
		case "lm-studio":
			add("lm-studio", "lm-studio")
			for _, m := range e.Models {
				add("lm-studio:"+m, "lm-studio")
			}
		default:
			if e.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(e.ID), "custom-") {
				add(e.ID, "custom-local-api")
				for _, m := range e.Models {
					add(e.ID+":"+m, "custom-local-api")
				}
			}
		}
	}
	if readyCount > 0 {
		add("cairn-auto", "cairn-host-helper")
		add("cairn-fast", "cairn-host-helper")
		add("cairn-strong", "cairn-host-helper")
		add("auto", "cairn-host-helper")
	}
	return out
}

func (s *ComputeGatewayServer) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "Only GET is supported for /v1/models.")
		return
	}
	var engines []ComputeEngineInfo
	if s.getEngines != nil {
		engines = s.getEngines(r.Context())
	}
	models := buildOpenAIModelList(engines)
	if models == nil {
		models = []openAIModelObject{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   models,
	})
}

// ============================================================================
// Model routing & OpenAI request parsing
// ============================================================================

type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIChatRequest struct {
	Model               string               `json:"model"`
	Messages            []openAIChatMessage  `json:"messages"`
	Stream              bool                 `json:"stream"`
	StreamOptions       *openAIStreamOptions `json:"stream_options,omitempty"`
	ReasoningEffort     string               `json:"reasoning_effort,omitempty"`
	Tools               []openAIToolDef      `json:"tools,omitempty"`
	ToolChoice          any                  `json:"tool_choice,omitempty"`
	CLIMode             string               `json:"cli_mode,omitempty"`
	RunnerMode          string               `json:"runner_mode,omitempty"`
	HasUntrustedWebData bool                 `json:"has_untrusted_web_data,omitempty"`
}

// normalizeClaudeEffort maps OpenAI reasoning_effort values to official Claude CLI --effort levels.
// Intentionally excluded from Claude session fingerprint so mid-session effort changes keep --resume & Prompt Cache intact.
func normalizeClaudeEffort(reasoningEffort string) string {
	switch strings.ToLower(strings.TrimSpace(reasoningEffort)) {
	case "minimal", "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	default:
		return ""
	}
}

type openAIChatMessage struct {
	Role       string           `json:"role"`
	Name       string           `json:"name,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	Content    json.RawMessage  `json:"content"`
}

func extractOpenAIMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asStr string
	if err := json.Unmarshal(trimmed, &asStr); err == nil {
		return asStr
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		var texts []string
		for _, p := range parts {
			if strings.TrimSpace(p.Text) != "" {
				texts = append(texts, p.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	return ""
}

func parseOpenAIChatMessages(rawMsgs []openAIChatMessage) []ComputeChatMessage {
	out := make([]ComputeChatMessage, 0, len(rawMsgs))
	for _, m := range rawMsgs {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "" {
			role = "user"
		}
		text := strings.TrimSpace(extractOpenAIMessageText(m.Content))
		switch {
		case role == "tool":
			formatted := formatOpenAIToolResultText(m.Name, m.ToolCallID, text)
			out = append(out, ComputeChatMessage{Role: "tool", Content: formatted})
		case role == "assistant" && len(m.ToolCalls) > 0:
			formatted := formatOpenAIAssistantToolCallsText(text, m.ToolCalls)
			if formatted != "" {
				out = append(out, ComputeChatMessage{Role: "assistant", Content: formatted})
			}
		default:
			if text == "" {
				continue
			}
			out = append(out, ComputeChatMessage{Role: role, Content: text})
		}
	}
	return out
}

// formatOpenAIChatPrompt builds a clean, general-purpose multi-turn prompt for CLI stdin.
// Unlike flattenJobPromptForCLI, it contains zero router-diagnostic boilerplate.
func formatOpenAIChatPrompt(msgs []ComputeChatMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	if len(msgs) == 1 && msgs[0].Role == "user" {
		return msgs[0].Content
	}
	var sb strings.Builder
	for i, m := range msgs {
		if i > 0 {
			sb.WriteString("\n\n")
		}
		switch m.Role {
		case "system":
			sb.WriteString("[System]\n")
		case "assistant":
			sb.WriteString("[Assistant]\n")
		case "tool":
			// Already prefixed with [Tool Result ...] by formatOpenAIToolResultText
		default:
			sb.WriteString("[User]\n")
		}
		sb.WriteString(m.Content)
	}
	return sb.String()
}

type gatewayModelRoute struct {
	Engine        ComputeEngineInfo
	CLIModelArg   string // Optional --model flag for CLI engines ("" = default model)
	LocalModel    string // Target model name for Ollama / LM Studio
	ResponseModel string // Echoed in OpenAI response "model" field
}

func resolveGatewayModelRoute(requestedModel string, engines []ComputeEngineInfo) (gatewayModelRoute, error) {
	byID := make(map[string]ComputeEngineInfo, len(engines))
	var readyList []ComputeEngineInfo
	for _, e := range engines {
		byID[strings.ToLower(e.ID)] = e
		if e.Ready {
			readyList = append(readyList, e)
		}
	}
	if len(readyList) == 0 {
		return gatewayModelRoute{}, fmt.Errorf("本机暂无已就绪的 AI 推理引擎（请先登录 Claude Code / Codex / Gemini CLI / CodeBuddy CLI 或启动 Ollama / LM Studio）")
	}

	req := strings.TrimSpace(requestedModel)
	lower := strings.ToLower(req)

	requireReady := func(id string) (ComputeEngineInfo, error) {
		e, ok := byID[id]
		if !ok || !e.Ready {
			return ComputeEngineInfo{}, fmt.Errorf("目标引擎 %s 未就绪或未登录，请在电脑助手面板检查引擎状态", id)
		}
		return e, nil
	}

	// 1. Explicit "<engine>:<submodel>" syntax (e.g. ollama:qwen2.5:14b, lm-studio:deepseek-r1, claude-code:opus)
	if idx := strings.Index(req, ":"); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(req[:idx]))
		sub := strings.TrimSpace(req[idx+1:])
		switch prefix {
		case "claude", "claude-cli", "claude-code":
			e, err := requireReady("claude-cli")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			return gatewayModelRoute{Engine: e, CLIModelArg: sub, ResponseModel: req}, nil
		case "codex", "codex-cli":
			e, err := requireReady("codex-cli")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			return gatewayModelRoute{Engine: e, CLIModelArg: sub, ResponseModel: req}, nil
		case "gemini", "gemini-cli":
			e, err := requireReady("gemini-cli")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			return gatewayModelRoute{Engine: e, CLIModelArg: sub, ResponseModel: req}, nil
		case "codebuddy", "codebuddy-cli", "cbc":
			e, err := requireReady("codebuddy-cli")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			return gatewayModelRoute{Engine: e, CLIModelArg: sub, ResponseModel: req}, nil
		case "ollama":
			e, err := requireReady("ollama")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			if sub == "" {
				sub = e.Model
			}
			return gatewayModelRoute{Engine: e, LocalModel: sub, ResponseModel: req}, nil
		case "lm-studio", "lmstudio":
			e, err := requireReady("lm-studio")
			if err != nil {
				return gatewayModelRoute{}, err
			}
			if sub == "" {
				sub = e.Model
			}
			return gatewayModelRoute{Engine: e, LocalModel: sub, ResponseModel: req}, nil
		default:
			if strings.HasPrefix(prefix, "custom-") {
				e, err := requireReady(prefix)
				if err != nil {
					return gatewayModelRoute{}, err
				}
				if sub == "" {
					sub = e.Model
				}
				return gatewayModelRoute{Engine: e, LocalModel: sub, ResponseModel: req}, nil
			}
		}
	}

	// 2. Claude first-class aliases, Chinese display names (id == name), & keyword routing
	switch {
	case lower == "claude-code" || lower == "claude-cli" || lower == "claude":
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "", ResponseModel: req}, nil
	case strings.Contains(lower, "fable"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "fable", ResponseModel: req}, nil
	case strings.Contains(lower, "opus"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "opus", ResponseModel: req}, nil
	case strings.Contains(lower, "sonnet"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "sonnet", ResponseModel: req}, nil
	case strings.Contains(lower, "haiku"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "haiku", ResponseModel: req}, nil
	case strings.HasPrefix(lower, "claude-"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: req, ResponseModel: req}, nil
	case strings.Contains(lower, "claude"):
		e, err := requireReady("claude-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, CLIModelArg: "", ResponseModel: req}, nil
	}

	// 3. Codex / Gemini / CodeBuddy / Ollama / LM Studio direct IDs
	switch lower {
	case "codex-cli", "codex":
		e, err := requireReady("codex-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, ResponseModel: req}, nil
	case "gemini-cli", "gemini":
		e, err := requireReady("gemini-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, ResponseModel: req}, nil
	case "codebuddy-cli", "codebuddy", "codebuddy-auto", "cbc":
		e, err := requireReady("codebuddy-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, ResponseModel: req}, nil
	case "ollama":
		e, err := requireReady("ollama")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: req}, nil
	case "lm-studio", "lmstudio":
		e, err := requireReady("lm-studio")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: req}, nil
	}
	if strings.HasPrefix(lower, "custom-") {
		if e, ok := byID[lower]; ok && e.Ready {
			return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: req}, nil
		}
	}
	if strings.HasPrefix(lower, "codebuddy-") {
		e, err := requireReady("codebuddy-cli")
		if err != nil {
			return gatewayModelRoute{}, err
		}
		sub := strings.TrimSpace(req[len("codebuddy-"):])
		return gatewayModelRoute{Engine: e, CLIModelArg: sub, ResponseModel: req}, nil
	}

	// 4. Direct match against loaded Ollama / LM Studio / CodeBuddy discovered model names
	for _, id := range []string{"ollama", "lm-studio"} {
		if e, ok := byID[id]; ok && e.Ready {
			for _, m := range e.Models {
				if strings.EqualFold(m, req) {
					return gatewayModelRoute{Engine: e, LocalModel: m, ResponseModel: m}, nil
				}
			}
		}
	}
	if e, ok := byID["codebuddy-cli"]; ok && e.Ready {
		for _, m := range e.Models {
			if strings.EqualFold(m, req) {
				return gatewayModelRoute{Engine: e, CLIModelArg: m, ResponseModel: "codebuddy:" + m}, nil
			}
		}
	}

	// 5. Auto / tier aliases (cairn-auto / cairn-fast / cairn-strong) -> deterministic priority
	if lower == "" || lower == "auto" || lower == "cairn-auto" || lower == "fast" || lower == "cairn-fast" || lower == "strong" || lower == "cairn-strong" {
		order := []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"}
		if lower == "fast" || lower == "cairn-fast" {
			order = []string{"codebuddy-cli", "gemini-cli", "claude-cli", "codex-cli", "ollama", "lm-studio"}
		}
		for _, id := range order {
			if e, ok := byID[id]; ok && e.Ready {
				respModel := id
				cliArg := ""
				if id == "claude-cli" {
					respModel = "claude-code"
					if lower == "fast" || lower == "cairn-fast" {
						cliArg = "haiku"
					}
				}
				return gatewayModelRoute{
					Engine:        e,
					CLIModelArg:   cliArg,
					LocalModel:    e.Model,
					ResponseModel: respModel,
				}, nil
			}
		}
		// Prefer custom endpoints matching requested tier before falling back to readyList[0]
		wantTier := ""
		if lower == "fast" || lower == "cairn-fast" {
			wantTier = LocalAITierFast
		} else if lower == "strong" || lower == "cairn-strong" {
			wantTier = LocalAITierStrong
		}
		if wantTier != "" {
			for _, e := range readyList {
				if (e.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(e.ID), "custom-")) &&
					NormalizeCustomAIEndpointTier(e.Tier) == wantTier {
					return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: e.ID}, nil
				}
			}
		}
		e := readyList[0]
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: e.ID}, nil
	}

	return gatewayModelRoute{}, fmt.Errorf("未识别的模型名称 %q，请先调用 GET /v1/models 查看可用模型（推荐 claude-code / claude-sonnet / codebuddy-auto / cairn-auto）", req)
}

// ============================================================================
// Claude CLI args & stream-json incremental parser
// ============================================================================

// buildClaudeCLIArgs constructs deterministic flags for official `claude` CLI in stateless mode.
// Always enforces --no-session-persistence; adds --tools "" when disableTools is true.
func buildClaudeCLIArgs(stream bool, cliModel string, disableTools bool) []string {
	return buildClaudeCLIArgsWithSession(stream, cliModel, disableTools, false, "", "")
}

// buildClaudeCLIArgsWithSession constructs flags for official `claude` CLI with optional
// session reuse (--resume <session_id> without --no-session-persistence) to hit Prompt Caching
// and optional --effort level mapped from OpenAI reasoning_effort.
func buildClaudeCLIArgsWithSession(stream bool, cliModel string, disableTools bool, sessionCache bool, resumeSessionID string, effort string) []string {
	args := []string{"-p"}
	resumeID := strings.TrimSpace(resumeSessionID)
	if resumeID != "" {
		args = append(args, "--resume", resumeID)
	} else if !sessionCache {
		args = append(args, "--no-session-persistence")
	}
	if stream || sessionCache {
		args = append(args, "--output-format", "stream-json", "--verbose")
	} else {
		args = append(args, "--output-format", "text")
	}
	if disableTools {
		args = append(args, "--tools", "")
	}
	if m := strings.TrimSpace(cliModel); m != "" {
		args = append(args, "--model", m)
	}
	if eff := normalizeClaudeEffort(effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	return args
}

// claudeStreamParser parses Claude / CodeBuddy CLI `--output-format stream-json` NDJSON lines
// and returns strictly deduplicated incremental text chunks while capturing session_id and official usage.
type claudeStreamParser struct {
	emitted          strings.Builder
	sawDelta         bool
	sawJSON          bool
	allowPlainText   bool
	plainTextEmitted bool
	sessionID        string
	usage            ClaudeTokenUsage
}

func (p *claudeStreamParser) FeedLine(line string) (delta string, isError bool, errMsg string) {
	cleaned := string(stripUTF8BOM([]byte(line)))
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return "", false, ""
	}
	if !strings.HasPrefix(trimmed, "{") {
		if p.allowPlainText && !p.sawJSON {
			chunk := cleaned
			if p.plainTextEmitted {
				chunk = "\n" + chunk
			}
			p.plainTextEmitted = true
			p.emitted.WriteString(chunk)
			return chunk, false, ""
		}
		return "", false, ""
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		if p.allowPlainText && !p.sawJSON {
			chunk := cleaned
			if p.plainTextEmitted {
				chunk = "\n" + chunk
			}
			p.plainTextEmitted = true
			p.emitted.WriteString(chunk)
			return chunk, false, ""
		}
		return "", false, ""
	}
	p.sawJSON = true
	if sid, ok := env["session_id"].(string); ok && strings.TrimSpace(sid) != "" {
		p.sessionID = strings.TrimSpace(sid)
	}
	typ, _ := env["type"].(string)
	p.captureUsageFromEnvelope(typ, env)
	switch typ {
	case "content_block_delta":
		txt := extractDeltaTextFromMap(env)
		if txt != "" {
			p.sawDelta = true
			p.emitted.WriteString(txt)
			return txt, false, ""
		}
	case "stream_event":
		if ev, ok := env["event"].(map[string]any); ok {
			evType, _ := ev["type"].(string)
			p.captureUsageFromEnvelope(evType, ev)
			if evType == "content_block_delta" {
				txt := extractDeltaTextFromMap(ev)
				if txt != "" {
					p.sawDelta = true
					p.emitted.WriteString(txt)
					return txt, false, ""
				}
			}
		}
	case "assistant":
		fullText := extractAssistantMessageText(env)
		if fullText == "" {
			return "", false, ""
		}
		already := p.emitted.String()
		if already == "" {
			p.emitted.WriteString(fullText)
			return fullText, false, ""
		}
		if fullText == already || strings.HasPrefix(already, fullText) {
			return "", false, ""
		}
		if strings.HasPrefix(fullText, already) {
			suffix := fullText[len(already):]
			p.emitted.WriteString(suffix)
			return suffix, false, ""
		}
		// If we already streamed deltas, avoid duplicating the full assistant message.
		if p.sawDelta {
			return "", false, ""
		}
		p.emitted.WriteString(fullText)
		return fullText, false, ""
	case "result":
		if isErr, _ := env["is_error"].(bool); isErr {
			msg, _ := env["result"].(string)
			if strings.TrimSpace(msg) == "" {
				msg = "CLI returned an error result"
			}
			return "", true, strings.TrimSpace(msg)
		}
		resText, _ := env["result"].(string)
		if resText != "" && p.emitted.Len() == 0 {
			p.emitted.WriteString(resText)
			return resText, false, ""
		}
	default:
		// Support single-object JSON results (e.g. `--output-format json` without explicit "type":"result")
		if isErr, _ := env["is_error"].(bool); isErr {
			msg, _ := env["result"].(string)
			if strings.TrimSpace(msg) == "" {
				msg = "CLI returned an error result"
			}
			return "", true, strings.TrimSpace(msg)
		}
		if resText, ok := env["result"].(string); ok && resText != "" && p.emitted.Len() == 0 {
			p.emitted.WriteString(resText)
			return resText, false, ""
		}
	}
	return "", false, ""
}

func (p *claudeStreamParser) FullText() string {
	return p.emitted.String()
}

func (p *claudeStreamParser) SessionID() string {
	return p.sessionID
}

func (p *claudeStreamParser) Usage() ClaudeTokenUsage {
	return p.usage
}

func (p *claudeStreamParser) captureUsageFromEnvelope(typ string, m map[string]any) {
	if m == nil {
		return
	}
	isFinal := typ == "result" || typ == ""
	if isFinal {
		if rawCost, ok := m["total_cost_usd"]; ok && rawCost != nil {
			switch v := rawCost.(type) {
			case float64:
				if v > 0 {
					p.usage.TotalCostUSD = v
				}
			case int64:
				if v > 0 {
					p.usage.TotalCostUSD = float64(v)
				}
			case int:
				if v > 0 {
					p.usage.TotalCostUSD = float64(v)
				}
			}
		}
	}
	if u, ok := m["usage"].(map[string]any); ok {
		mergeClaudeUsageMap(&p.usage, u, isFinal)
	}
	if msg, ok := m["message"].(map[string]any); ok {
		if u, ok := msg["usage"].(map[string]any); ok {
			mergeClaudeUsageMap(&p.usage, u, false)
		}
	}
}

func mergeClaudeUsageMap(dst *ClaudeTokenUsage, m map[string]any, preferOverwrite bool) {
	if dst == nil || len(m) == 0 {
		return
	}
	readInt := func(key string) (int64, bool) {
		raw, ok := m[key]
		if !ok || raw == nil {
			return 0, false
		}
		switch v := raw.(type) {
		case float64:
			if v < 0 {
				return 0, false
			}
			return int64(v), true
		case int64:
			if v < 0 {
				return 0, false
			}
			return v, true
		case int:
			if v < 0 {
				return 0, false
			}
			return int64(v), true
		}
		return 0, false
	}
	apply := func(target *int64, key string) {
		val, ok := readInt(key)
		if !ok {
			return
		}
		if preferOverwrite {
			if val > 0 || *target == 0 {
				*target = val
			}
		} else if val > *target {
			*target = val
		}
	}
	apply(&dst.InputTokens, "input_tokens")
	if dst.InputTokens == 0 {
		apply(&dst.InputTokens, "prompt_tokens")
	}
	apply(&dst.CacheReadInputTokens, "cache_read_input_tokens")
	if dst.CacheReadInputTokens == 0 {
		apply(&dst.CacheReadInputTokens, "cache_read_tokens")
	}
	if dst.CacheReadInputTokens == 0 {
		apply(&dst.CacheReadInputTokens, "cached_tokens")
	}
	apply(&dst.CacheCreationInputTokens, "cache_creation_input_tokens")
	apply(&dst.OutputTokens, "output_tokens")
	if dst.OutputTokens == 0 {
		apply(&dst.OutputTokens, "completion_tokens")
	}
}

func extractDeltaTextFromMap(m map[string]any) string {
	d, ok := m["delta"].(map[string]any)
	if !ok {
		return ""
	}
	if txt, ok := d["text"].(string); ok {
		return txt
	}
	return ""
}

func extractAssistantMessageText(m map[string]any) string {
	msg, ok := m["message"].(map[string]any)
	if !ok {
		return ""
	}
	contentArr, ok := msg["content"].([]any)
	if !ok {
		return ""
	}
	var sb strings.Builder
	for _, item := range contentArr {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if bt, _ := block["type"].(string); bt == "text" {
			if txt, ok := block["text"].(string); ok {
				sb.WriteString(txt)
			}
		}
	}
	return sb.String()
}

// ============================================================================
// POST /v1/chat/completions
// ============================================================================

func classifyCLIRateLimitError(err error) (isRateLimit bool, code string, friendlyMsg string) {
	if err == nil {
		return false, "", ""
	}
	raw := strings.TrimSpace(err.Error())
	lower := strings.ToLower(raw)
	quotaNeedles := []string{
		"insufficient_quota",
		"exceeded your current quota",
		"quota exceeded",
		"out of credits",
		"insufficient credit",
		"insufficient balance",
		"credit balance",
		"积分不足",
		"额度不足",
		"余额不足",
		"配额不足",
		"配额已用完",
		"次数已用完",
		"已达上限",
	}
	for _, n := range quotaNeedles {
		if strings.Contains(lower, n) {
			return true, "insufficient_quota", fmt.Sprintf("本地 CLI 账号额度或积分不足，已触发冷却并建议自动降级：%s", summarizeSingleLine(raw, 140))
		}
	}
	rateNeedles := []string{
		"429",
		"too many requests",
		"rate limit",
		"rate_limit",
		"ratelimit",
		"throttl",
		"qps limit",
		"rpm limit",
		"tpm limit",
		"限频",
		"限流",
		"频率限制",
		"请求过于频繁",
		"调用过于频繁",
	}
	for _, n := range rateNeedles {
		if strings.Contains(lower, n) {
			return true, "upstream_rate_limit", fmt.Sprintf("本地 CLI 触发上游限频，已进入短冷却并建议路由器自动切换备选节点：%s", summarizeSingleLine(raw, 140))
		}
	}
	return false, "", ""
}

func (s *ComputeGatewayServer) checkEngineCooldown(engineID string) (bool, string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.engineCooldowns[id]
	if !ok {
		return false, ""
	}
	now := s.now()
	if !now.Before(ent.until) {
		delete(s.engineCooldowns, id)
		return false, ""
	}
	remSec := int(math.Ceil(ent.until.Sub(now).Seconds()))
	if remSec < 1 {
		remSec = 1
	}
	return true, fmt.Sprintf("引擎 %s 处于限频保护冷却中（%s，剩余 %ds），请等待或由路由器自动降级", engineID, ent.reason, remSec)
}

func (s *ComputeGatewayServer) markEngineCooldown(engineID, reason string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return
	}
	s.mu.Lock()
	dur := s.rateLimitCooldown
	if dur <= 0 {
		dur = DefaultComputeGatewayRateLimitCooldown
	}
	if s.engineCooldowns == nil {
		s.engineCooldowns = make(map[string]engineCooldownEntry)
	}
	s.engineCooldowns[id] = engineCooldownEntry{
		until:  s.now().Add(dur),
		reason: firstNonEmptyStr(strings.TrimSpace(reason), "上游限频/额度不足"),
	}
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) recordRouterRequest(routerID, clientIP string, statusCode int, ok bool) {
	id := strings.TrimSpace(routerID)
	if id == "" {
		id = "default"
	}
	s.mu.Lock()
	if s.routerStats == nil {
		s.routerStats = make(map[string]*GatewayRouterStats)
	}
	rs, exists := s.routerStats[id]
	if !exists {
		rs = &GatewayRouterStats{RouterID: id}
		s.routerStats[id] = rs
	}
	rs.TotalRequests++
	if ok {
		rs.SuccessCount++
	} else {
		rs.ErrorCount++
	}
	if statusCode == http.StatusTooManyRequests {
		rs.RateLimitedCount++
	}
	if strings.TrimSpace(clientIP) != "" {
		rs.LastClientIP = clientIP
	}
	rs.LastRequestAt = s.now().Format(time.RFC3339)
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) acquireConcurrencySlot(ctx context.Context) (release func(), disableTools bool, sessionCacheEnabled bool, timeout time.Duration, limit int, queueWait time.Duration, err error) {
	s.mu.Lock()
	limit = s.cfg.MaxConcurrent
	if limit <= 0 {
		limit = DefaultComputeGatewayMaxConcurrent
	}
	queueWait = s.cfg.QueueWaitTimeout
	disableTools = s.cfg.DisableTools
	sessionCacheEnabled = s.cfg.SessionCache
	timeout = s.requestTimeout
	if timeout <= 0 {
		timeout = DefaultComputeGatewayTimeout
	}

	makeRelease := func() func() {
		var once sync.Once
		return func() {
			once.Do(func() {
				s.mu.Lock()
				if s.activeRequests > 0 {
					s.activeRequests--
				}
				if s.slotNotify != nil {
					close(s.slotNotify)
					s.slotNotify = make(chan struct{})
				}
				s.mu.Unlock()
			})
		}
	}

	if s.activeRequests < limit {
		s.activeRequests++
		s.totalRequests++
		s.mu.Unlock()
		return makeRelease(), disableTools, sessionCacheEnabled, timeout, limit, queueWait, nil
	}

	if queueWait <= 0 {
		s.mu.Unlock()
		return nil, disableTools, sessionCacheEnabled, timeout, limit, queueWait, fmt.Errorf("Too many concurrent requests (limit: %d). Please retry shortly.", limit)
	}

	// Queue and wait up to queueWait for a running CLI slot to free up.
	s.queuedRequests++
	timer := time.NewTimer(queueWait)
	defer timer.Stop()

	for {
		if s.slotNotify == nil {
			s.slotNotify = make(chan struct{})
		}
		notifyCh := s.slotNotify
		s.mu.Unlock()

		select {
		case <-notifyCh:
			s.mu.Lock()
			limit = s.cfg.MaxConcurrent
			if limit <= 0 {
				limit = DefaultComputeGatewayMaxConcurrent
			}
			if s.activeRequests < limit {
				if s.queuedRequests > 0 {
					s.queuedRequests--
				}
				s.activeRequests++
				s.totalRequests++
				s.mu.Unlock()
				return makeRelease(), disableTools, sessionCacheEnabled, timeout, limit, queueWait, nil
			}
		case <-timer.C:
			s.mu.Lock()
			if s.queuedRequests > 0 {
				s.queuedRequests--
			}
			s.mu.Unlock()
			return nil, disableTools, sessionCacheEnabled, timeout, limit, queueWait,
				fmt.Errorf("并发排队超时（上限 %d，等待 %s），请稍后重试。", limit, queueWait.Round(time.Millisecond))
		case <-ctx.Done():
			s.mu.Lock()
			if s.queuedRequests > 0 {
				s.queuedRequests--
			}
			s.mu.Unlock()
			return nil, disableTools, sessionCacheEnabled, timeout, limit, queueWait, ctx.Err()
		}
	}
}

func (s *ComputeGatewayServer) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "Only POST is supported for /v1/chat/completions.")
		return
	}

	start := time.Now()
	clientIP := extractClientIP(r.RemoteAddr)
	routerID, _ := r.Context().Value(gatewayRouterIDCtxKey).(string)
	if routerID == "" {
		routerID = "default"
	}

	// Host-first subscription quota soft-limit guard for external sharing requests
	s.mu.Lock()
	qg := s.quotaGuard
	s.mu.Unlock()
	if qg != nil {
		if allowed, reason := qg.CheckExternalShareAllowed(); !allowed {
			w.Header().Set("X-Cairn-Quota-Yielded", "1")
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"quota_yielded": true,
				"fallback_hint": "router_lightweight_api",
				"error": map[string]any{
					"message": reason,
					"type":    "rate_limit_error",
					"code":    "quota_yielded",
				},
			})
			s.recordRouterRequest(routerID, clientIP, http.StatusTooManyRequests, false)
			s.recordAudit(clientIP, "", "quota_guard", false, http.StatusTooManyRequests, time.Since(start).Milliseconds(), false, "", "", reason)
			return
		}
	}

	// Concurrency semaphore with optional bounded queueing
	releaseSlot, disableTools, sessionCacheEnabled, timeout, _, _, slotErr := s.acquireConcurrencySlot(r.Context())
	if slotErr != nil {
		status := http.StatusTooManyRequests
		if errors.Is(slotErr, context.Canceled) || errors.Is(slotErr, context.DeadlineExceeded) {
			status = 499
		} else {
			writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", slotErr.Error())
		}
		s.recordRouterRequest(routerID, clientIP, status, false)
		s.recordAudit(clientIP, "", "none", false, status, time.Since(start).Milliseconds(), false, "", "", "rate_limit_exceeded")
		return
	}
	defer releaseSlot()

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body", "Failed to read request body.")
		s.recordAudit(clientIP, "", "none", false, http.StatusBadRequest, time.Since(start).Milliseconds(), false, "", "", "read body failed")
		return
	}

	var req openAIChatRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "Invalid JSON request body.")
		s.recordAudit(clientIP, "", "none", false, http.StatusBadRequest, time.Since(start).Milliseconds(), false, "", "", "invalid json")
		return
	}

	// ADR-045: Enforce dual-mode CLI safety boundary before any model routing or process spawn.
	rawCLIMode := firstNonEmptyStr(req.CLIMode, r.Header.Get("X-Cairn-CLI-Mode"))
	rawRunnerMode := firstNonEmptyStr(req.RunnerMode, r.Header.Get("X-Cairn-Runner-Mode"))
	untrustedHdr := strings.TrimSpace(r.Header.Get("X-Cairn-Untrusted-Web-Data"))
	hasUntrustedWebData := req.HasUntrustedWebData || strings.EqualFold(untrustedHdr, "true") || untrustedHdr == "1"
	cliMode := NormalizeCLIMode(rawCLIMode)
	if accessErr := ValidateCLIModeAccess(cliMode, rawRunnerMode, r.RemoteAddr); accessErr != nil {
		writeOpenAIError(w, http.StatusForbidden, "permission_error", "cli_mode_forbidden", accessErr.Error())
		s.recordRouterRequest(routerID, clientIP, http.StatusForbidden, false)
		s.recordAudit(clientIP, req.Model, "cli_safety_guard", req.Stream, http.StatusForbidden, time.Since(start).Milliseconds(), false, "", "", accessErr.Error())
		return
	}
	// Physically lock disableTools=true in inference_only mode or whenever untrusted web data is present.
	disableTools = ResolveEffectiveDisableTools(cliMode, disableTools, hasUntrustedWebData)

	msgs := parseOpenAIChatMessages(req.Messages)
	if len(msgs) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "empty_messages", "messages must contain at least one non-empty text message.")
		s.recordAudit(clientIP, req.Model, "none", req.Stream, http.StatusBadRequest, time.Since(start).Milliseconds(), false, "", "", "empty messages")
		return
	}
	if hasUntrustedWebData {
		for i := range msgs {
			if msgs[i].Role == "user" || msgs[i].Role == "" {
				msgs[i].Content = WrapUntrustedWebData(msgs[i].Content)
			}
		}
	}

	lastPrompt := msgs[len(msgs)-1].Content

	var engines []ComputeEngineInfo
	if s.getEngines != nil {
		engines = s.getEngines(r.Context())
	}
	// For auto / tier requests, filter out engines currently in 429 cooldown so traffic
	// seamlessly fails over to the next healthy engine in the pool.
	reqLower := strings.ToLower(strings.TrimSpace(req.Model))
	isAutoTierReq := reqLower == "" || reqLower == "auto" || reqLower == "cairn-auto" || reqLower == "fast" || reqLower == "cairn-fast" || reqLower == "strong" || reqLower == "cairn-strong"
	routeEngines := engines
	if isAutoTierReq {
		var nonCooling []ComputeEngineInfo
		for _, e := range engines {
			if cooling, _ := s.checkEngineCooldown(e.ID); !cooling {
				nonCooling = append(nonCooling, e)
			}
		}
		if len(nonCooling) > 0 {
			routeEngines = nonCooling
		}
	}
	route, err := resolveGatewayModelRoute(req.Model, routeEngines)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model_not_available", err.Error())
		s.recordAudit(clientIP, req.Model, "none", req.Stream, http.StatusBadRequest, time.Since(start).Milliseconds(), false, lastPrompt, "", err.Error())
		return
	}

	// Check per-engine rate-limit cooldown before spawning CLI process
	if cooling, msg := s.checkEngineCooldown(route.Engine.ID); cooling {
		writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", "engine_cooldown", msg)
		s.recordRouterRequest(routerID, clientIP, http.StatusTooManyRequests, false)
		s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, req.Stream, http.StatusTooManyRequests, time.Since(start).Milliseconds(), false, lastPrompt, "", msg)
		return
	}

	// Request admitted to execution: count towards today's external sharing quota
	if qg != nil {
		qg.RecordExternalShare()
	}

	execCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// Local HTTP engines (Ollama / LM Studio / Custom local OpenAI API): reverse-proxy /v1/chat/completions
	if route.Engine.ID == "ollama" || route.Engine.ID == "lm-studio" || route.Engine.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(route.Engine.ID), "custom-") {
		statusCode, replyPreview, proxyErr := s.forwardLocalOpenAIHTTP(execCtx, w, route, rawBody, req.Stream)
		if statusCode == http.StatusTooManyRequests {
			s.markEngineCooldown(route.Engine.ID, "http_429")
		}
		ok := proxyErr == nil && statusCode >= 200 && statusCode < 300
		errStr := ""
		if proxyErr != nil {
			errStr = proxyErr.Error()
		}
		s.recordRouterRequest(routerID, clientIP, statusCode, ok)
		s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, req.Stream, statusCode, time.Since(start).Milliseconds(), ok, lastPrompt, replyPreview, errStr)
		return
	}

	// CLI engines (claude-cli / codex-cli / gemini-cli / codebuddy-cli)
	hasTools := hasActiveOpenAITools(req.Tools, req.ToolChoice)
	promptText := formatOpenAIChatPrompt(msgs)
	if hasTools {
		promptText = appendOpenAIToolsPrompt(promptText, req.Tools, req.ToolChoice)
	}
	chatID := newOpenAIChatID()
	created := time.Now().Unix()

	useSessionCache := sessionCacheEnabled && route.Engine.ID == "claude-cli" && !hasTools
	isMultiTurn := len(msgs) > 1
	includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
	effort := normalizeClaudeEffort(req.ReasoningEffort)
	prefixFP := ""
	resumeID := ""
	if useSessionCache && s.sessionCache != nil && len(msgs) >= 2 && msgs[len(msgs)-1].Role == "user" {
		prefixFP = computeClaudeSessionFingerprint(route.CLIModelArg, disableTools, msgs[:len(msgs)-1])
		if sid, ok := s.sessionCache.Get(prefixFP); ok {
			resumeID = sid
		}
	}

	storeSession := func(reply, sid string) {
		if !useSessionCache || s.sessionCache == nil {
			return
		}
		sid = strings.TrimSpace(sid)
		reply = strings.TrimSpace(reply)
		if sid == "" || reply == "" {
			return
		}
		nextHistory := make([]ComputeChatMessage, 0, len(msgs)+1)
		nextHistory = append(nextHistory, msgs...)
		nextHistory = append(nextHistory, ComputeChatMessage{Role: "assistant", Content: reply})
		nextFP := computeClaudeSessionFingerprint(route.CLIModelArg, disableTools, nextHistory)
		s.sessionCache.Put(nextFP, sid)
	}

	if req.Stream && !hasTools {
		reply, sessionID, cacheHit, usage, streamErr := s.executeCLIStreaming(execCtx, w, route, disableTools, useSessionCache, isMultiTurn, includeUsage, prefixFP, resumeID, effort, promptText, lastPrompt, chatID, created)
		if usage.HasAny() {
			s.recordClaudeUsageForModelWithHit(firstNonEmptyStr(route.CLIModelArg, route.ResponseModel), usage, cacheHit)
		}
		if streamErr != nil {
			statusCode := http.StatusBadGateway
			if isRL, _, _ := classifyCLIRateLimitError(streamErr); isRL {
				statusCode = http.StatusTooManyRequests
			}
			s.recordRouterRequest(routerID, clientIP, statusCode, false)
			s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, true, statusCode, time.Since(start).Milliseconds(), false, lastPrompt, reply, streamErr.Error())
			return
		}
		storeSession(reply, sessionID)
		s.recordRouterRequest(routerID, clientIP, http.StatusOK, true)
		s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, true, http.StatusOK, time.Since(start).Milliseconds(), true, lastPrompt, reply, "")
		return
	}

	// Non-streaming CLI execution, or buffered CLI execution for SSE with OpenAI tools
	reply, sessionID, cacheHit, usage, execErr := s.executeCLINonStreaming(execCtx, route, disableTools, useSessionCache, isMultiTurn, prefixFP, resumeID, effort, promptText, lastPrompt)
	if usage.HasAny() {
		s.recordClaudeUsageForModelWithHit(firstNonEmptyStr(route.CLIModelArg, route.ResponseModel), usage, cacheHit)
	}
	if execErr != nil {
		if isRL, rlCode, rlMsg := classifyCLIRateLimitError(execErr); isRL {
			s.markEngineCooldown(route.Engine.ID, rlCode)
			writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", rlCode, rlMsg)
			s.recordRouterRequest(routerID, clientIP, http.StatusTooManyRequests, false)
			s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, req.Stream, http.StatusTooManyRequests, time.Since(start).Milliseconds(), false, lastPrompt, "", rlMsg)
			return
		}
		code := http.StatusBadGateway
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			code = http.StatusGatewayTimeout
		}
		writeOpenAIError(w, code, "server_error", "cli_execution_failed", execErr.Error())
		s.recordRouterRequest(routerID, clientIP, code, false)
		s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, req.Stream, code, time.Since(start).Milliseconds(), false, lastPrompt, "", execErr.Error())
		return
	}
	storeSession(reply, sessionID)

	var bridgedToolCalls []openAIToolCall
	if hasTools {
		bridgedToolCalls, _ = parseOpenAIToolCallsFromText(reply, req.Tools)
	}

	if req.Stream {
		writeOpenAIBufferedToolSSE(w, chatID, created, route.ResponseModel, reply, bridgedToolCalls, usage, includeUsage)
		s.recordRouterRequest(routerID, clientIP, http.StatusOK, true)
		s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, true, http.StatusOK, time.Since(start).Milliseconds(), true, lastPrompt, reply, "")
		return
	}

	if useSessionCache {
		if cacheHit {
			w.Header().Set("X-Cairn-Session-Cache", "hit")
		} else {
			w.Header().Set("X-Cairn-Session-Cache", "miss")
		}
	}
	if usage.HasAny() {
		w.Header().Set("X-Cairn-Cache-Read-Tokens", strconv.FormatInt(usage.CacheReadInputTokens, 10))
	}
	if len(bridgedToolCalls) > 0 {
		writeJSON(w, http.StatusOK, buildOpenAIToolCallsCompletionResponseWithUsage(chatID, created, route.ResponseModel, bridgedToolCalls, usage))
	} else {
		writeJSON(w, http.StatusOK, buildOpenAIChatCompletionResponseWithUsage(chatID, created, route.ResponseModel, reply, usage))
	}
	s.recordRouterRequest(routerID, clientIP, http.StatusOK, true)
	s.recordAudit(clientIP, route.ResponseModel, route.Engine.ID, false, http.StatusOK, time.Since(start).Milliseconds(), true, lastPrompt, reply, "")
}

func (s *ComputeGatewayServer) resolveSessionsDir() string {
	s.mu.Lock()
	dir := strings.TrimSpace(s.sessionsDir)
	s.mu.Unlock()
	if dir == "" {
		dir = GetComputeGatewaySessionsDir()
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return os.TempDir()
	}
	return dir
}

func (s *ComputeGatewayServer) recordSessionCacheOutcome(hit bool, isMultiTurn bool) {
	s.mu.Lock()
	if hit {
		s.sessionCacheHits++
		s.consecutiveMultiTurnMisses = 0
	} else {
		s.sessionCacheMisses++
		if isMultiTurn {
			s.consecutiveMultiTurnMisses++
		}
	}
	s.mu.Unlock()
}

func (s *ComputeGatewayServer) recordClaudeUsage(u ClaudeTokenUsage) {
	s.recordClaudeUsageForModelWithHit("", u, false)
}

func (s *ComputeGatewayServer) recordClaudeUsageForModel(model string, u ClaudeTokenUsage) {
	s.recordClaudeUsageForModelWithHit(model, u, false)
}

func (s *ComputeGatewayServer) recordClaudeUsageForModelWithHit(model string, u ClaudeTokenUsage, sessionHit bool) {
	if !u.HasAny() {
		return
	}
	equivUSD, savedUSD := estimateClaudeCostAndSavings(model, u)
	s.mu.Lock()
	now := s.now()
	s.totalInputTokens += u.InputTokens
	s.totalCacheReadTokens += u.CacheReadInputTokens
	s.totalCacheCreationTokens += u.CacheCreationInputTokens
	s.totalOutputTokens += u.OutputTokens
	s.totalEquivCostUSD += equivUSD
	s.totalCacheSavedUSD += savedUSD
	s.usageRecords = append(s.usageRecords, GatewayUsageRecord{
		TS:                  now.Unix(),
		EquivCostUSD:        equivUSD,
		CacheSavedUSD:       savedUSD,
		CacheReadTokens:     u.CacheReadInputTokens,
		CacheCreationTokens: u.CacheCreationInputTokens,
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		SessionHit:          sessionHit,
	})
	s.pruneUsageRecordsLocked(now)
	statsPath := s.statsPath
	recsCopy := make([]GatewayUsageRecord, len(s.usageRecords))
	copy(recsCopy, s.usageRecords)
	snap := persistedGatewayStats{
		Version:                  1,
		UpdatedAt:                now.Format(time.RFC3339),
		TotalInputTokens:         s.totalInputTokens,
		TotalCacheReadTokens:     s.totalCacheReadTokens,
		TotalCacheCreationTokens: s.totalCacheCreationTokens,
		TotalOutputTokens:        s.totalOutputTokens,
		TotalEquivCostUSD:        s.totalEquivCostUSD,
		TotalCacheSavedUSD:       s.totalCacheSavedUSD,
		SessionCacheHits:         s.sessionCacheHits,
		SessionCacheMisses:       s.sessionCacheMisses,
		Records:                  recsCopy,
	}
	s.mu.Unlock()

	s.savePersistedStatsSnapshot(statsPath, snap)
	s.notifyStatsUpdatedAsync()
}

func isCodeBuddyStructuredFlagError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"unknown option",
		"unrecognized option",
		"unknown flag",
		"unexpected argument",
		"include-partial-messages",
		"stream-json",
		"max-turns",
		"--tools",
		"invalid choice",
		"invalid output-format",
		"output-format",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func parseStructuredCLIOutput(outStr string, allowPlainText bool) (reply string, sessionID string, usage ClaudeTokenUsage, err error) {
	trimmed := strings.TrimSpace(outStr)
	if trimmed == "" {
		return "", "", ClaudeTokenUsage{}, nil
	}
	// First try NDJSON / single-line JSON via claudeStreamParser.
	parser := &claudeStreamParser{allowPlainText: allowPlainText}
	scanner := bufio.NewScanner(strings.NewReader(trimmed))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		_, isErr, errMsg := parser.FeedLine(scanner.Text())
		if isErr {
			return "", parser.SessionID(), parser.Usage(), errors.New(errMsg)
		}
	}
	if parsed := strings.TrimSpace(parser.FullText()); parsed != "" {
		return parsed, parser.SessionID(), parser.Usage(), nil
	}
	// Support multi-line pretty-printed single JSON object (e.g. `codebuddy -p --output-format json`).
	if strings.HasPrefix(trimmed, "{") {
		var compact bytes.Buffer
		if json.Compact(&compact, []byte(trimmed)) == nil {
			singleParser := &claudeStreamParser{}
			_, isErr, errMsg := singleParser.FeedLine(compact.String())
			if isErr {
				return "", singleParser.SessionID(), singleParser.Usage(), errors.New(errMsg)
			}
			if parsed := strings.TrimSpace(singleParser.FullText()); parsed != "" {
				return parsed, singleParser.SessionID(), singleParser.Usage(), nil
			}
		}
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, parser.SessionID(), parser.Usage(), nil
	}
	return "", parser.SessionID(), parser.Usage(), nil
}

func (s *ComputeGatewayServer) buildCLICommand(
	ctx context.Context,
	route gatewayModelRoute,
	stream bool,
	disableTools bool,
	sessionCache bool,
	resumeSessionID string,
	effort string,
	stdinPrompt string,
) (*exec.Cmd, error) {
	return s.buildCLICommandWithFallback(ctx, route, stream, disableTools, sessionCache, resumeSessionID, effort, stdinPrompt, false)
}

func (s *ComputeGatewayServer) buildCLICommandWithFallback(
	ctx context.Context,
	route gatewayModelRoute,
	stream bool,
	disableTools bool,
	sessionCache bool,
	resumeSessionID string,
	effort string,
	stdinPrompt string,
	codeBuddyForceText bool,
) (*exec.Cmd, error) {
	binPath := resolveEngineBinaryPath(route.Engine)
	if binPath == "" {
		return nil, fmt.Errorf("引擎 %s 的 CLI 路径为空", route.Engine.ID)
	}
	var args []string
	workDir := os.TempDir()
	switch route.Engine.ID {
	case "claude-cli":
		args = buildClaudeCLIArgsWithSession(stream, route.CLIModelArg, disableTools, sessionCache, resumeSessionID, effort)
		workDir = s.resolveSessionsDir()
	case "codex-cli":
		args = []string{"exec", "--skip-git-repo-check"}
		if strings.TrimSpace(route.CLIModelArg) != "" {
			args = append(args, "--model", strings.TrimSpace(route.CLIModelArg))
		}
		args = append(args, "-")
	case "gemini-cli":
		args = []string{}
		if strings.TrimSpace(route.CLIModelArg) != "" {
			args = append(args, "-m", strings.TrimSpace(route.CLIModelArg))
		}
		args = append(args, "-p", "请根据标准输入内容直接给出回答。")
	case "codebuddy-cli":
		workDir = GetCodeBuddySandboxDir()
		if codeBuddyForceText {
			if disableTools {
				return nil, errors.New("codebuddy-cli 在 disable_tools=true 模式下禁止降级为无工具隔离的纯文本命令（fail-closed）")
			}
			args = buildCodeBuddyCLIArgs(route.CLIModelArg)
		} else {
			args = buildCodeBuddyCLIGatewayArgs(stream, route.CLIModelArg, disableTools)
		}
	default:
		return nil, fmt.Errorf("不支持的 CLI 引擎：%s", route.Engine.ID)
	}

	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(stdinPrompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			killProcessTree(cmd.Process.Pid)
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func killProcessTree(pid int) {
	if pid <= 0 {
		return
	}
	killCmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	killCmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	_ = killCmd.Run()
}

func (s *ComputeGatewayServer) executeCLINonStreaming(
	ctx context.Context,
	route gatewayModelRoute,
	disableTools bool,
	useSessionCache bool,
	isMultiTurn bool,
	prefixFP string,
	resumeID string,
	effort string,
	fullPrompt string,
	lastUserPrompt string,
) (string, string, bool, ClaudeTokenUsage, error) {
	runOnce := func(targetResumeID, prompt string, codeBuddyForceText bool) (string, string, ClaudeTokenUsage, error) {
		cmd, err := s.buildCLICommandWithFallback(ctx, route, false, disableTools, useSessionCache, targetResumeID, effort, prompt, codeBuddyForceText)
		if err != nil {
			return "", "", ClaudeTokenUsage{}, err
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		if err := cmd.Run(); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", "", ClaudeTokenUsage{}, fmt.Errorf("本地 CLI 推理超时")
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				return "", "", ClaudeTokenUsage{}, fmt.Errorf("客户端已取消请求")
			}
			errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))
			outStr := strings.TrimSpace(string(stripUTF8BOM(stdout.Bytes())))
			if errStr != "" {
				return "", "", ClaudeTokenUsage{}, fmt.Errorf("%v: %s", err, summarizeSingleLine(errStr, 200))
			}
			if outStr != "" {
				return "", "", ClaudeTokenUsage{}, fmt.Errorf("%v: %s", err, summarizeSingleLine(outStr, 200))
			}
			return "", "", ClaudeTokenUsage{}, err
		}

		outStr := strings.TrimSpace(string(stripUTF8BOM(stdout.Bytes())))
		if (route.Engine.ID == "claude-cli" && useSessionCache) || (route.Engine.ID == "codebuddy-cli" && !codeBuddyForceText) {
			allowPlain := route.Engine.ID == "codebuddy-cli"
			parsedText, parsedSID, parsedUsage, parseErr := parseStructuredCLIOutput(outStr, allowPlain)
			if parseErr != nil {
				return "", firstNonEmptyStr(parsedSID, targetResumeID), parsedUsage, parseErr
			}
			if parsedText != "" {
				return parsedText, firstNonEmptyStr(parsedSID, targetResumeID), parsedUsage, nil
			}
			errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))
			if errStr != "" {
				return errStr, firstNonEmptyStr(parsedSID, targetResumeID), parsedUsage, nil
			}
			return "", "", parsedUsage, fmt.Errorf("本地 CLI 返回空内容")
		}

		if outStr == "" {
			errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))
			if errStr != "" {
				return errStr, "", ClaudeTokenUsage{}, nil
			}
			return "", "", ClaudeTokenUsage{}, fmt.Errorf("本地 CLI 返回空内容")
		}
		return outStr, "", ClaudeTokenUsage{}, nil
	}

	if resumeID != "" {
		reply, sid, usage, err := runOnce(resumeID, lastUserPrompt, false)
		if err == nil {
			s.recordSessionCacheOutcome(true, isMultiTurn)
			return reply, firstNonEmptyStr(sid, resumeID), true, usage, nil
		}
		if ctx.Err() != nil {
			return "", "", false, usage, err
		}
		// Auto-fallback: evict stale session and retry once with full context
		if s.sessionCache != nil && prefixFP != "" {
			s.sessionCache.Delete(prefixFP)
		}
	}

	if useSessionCache {
		s.recordSessionCacheOutcome(false, isMultiTurn)
	}
	reply, sid, usage, err := runOnce("", fullPrompt, false)
	if err != nil && route.Engine.ID == "codebuddy-cli" && ctx.Err() == nil && isCodeBuddyStructuredFlagError(err) {
		if disableTools {
			err = fmt.Errorf("codebuddy-cli 在 disable_tools=true 模式下不支持结构化/禁工具参数，安全护栏已拒绝降级执行（fail-closed）：%w", err)
		} else {
			reply, sid, usage, err = runOnce("", fullPrompt, true)
		}
	}
	return reply, sid, false, usage, err
}

func (s *ComputeGatewayServer) executeCLIStreaming(
	ctx context.Context,
	w http.ResponseWriter,
	route gatewayModelRoute,
	disableTools bool,
	useSessionCache bool,
	isMultiTurn bool,
	includeUsage bool,
	prefixFP string,
	resumeID string,
	effort string,
	fullPrompt string,
	lastUserPrompt string,
	chatID string,
	created int64,
) (string, string, bool, ClaudeTokenUsage, error) {
	flusher, _ := w.(http.Flusher)
	sseStarted := false

	sendSSE := func(payload any) {
		b, mErr := json.Marshal(payload)
		if mErr != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}

	ensureSSEStarted := func(cacheHit bool, earlyUsage ClaudeTokenUsage) {
		if sseStarted {
			return
		}
		sseStarted = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		if useSessionCache {
			if cacheHit {
				w.Header().Set("X-Cairn-Session-Cache", "hit")
			} else {
				w.Header().Set("X-Cairn-Session-Cache", "miss")
			}
		}
		if earlyUsage.HasAny() {
			w.Header().Set("X-Cairn-Cache-Read-Tokens", strconv.FormatInt(earlyUsage.CacheReadInputTokens, 10))
		}
		w.WriteHeader(http.StatusOK)
		sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "assistant", "", nil))
	}

	finishSSE := func(cacheHit bool, finalUsage ClaudeTokenUsage) {
		ensureSSEStarted(cacheHit, finalUsage)
		stopReason := "stop"
		sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "", "", &stopReason))
		if includeUsage || finalUsage.HasAny() {
			sendSSE(buildOpenAIStreamUsageChunk(chatID, created, route.ResponseModel, finalUsage))
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}

	runStreamAttempt := func(targetResumeID, prompt string, codeBuddyForceText bool) (string, string, ClaudeTokenUsage, bool, error) {
		isHitAttempt := targetResumeID != ""
		cmd, err := s.buildCLICommandWithFallback(ctx, route, true, disableTools, useSessionCache, targetResumeID, effort, prompt, codeBuddyForceText)
		if err != nil {
			return "", "", ClaudeTokenUsage{}, false, err
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			return "", "", ClaudeTokenUsage{}, false, err
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		if err := cmd.Start(); err != nil {
			return "", "", ClaudeTokenUsage{}, false, err
		}

		var fullReply strings.Builder
		var streamErr error
		capturedSID := ""
		var capturedUsage ClaudeTokenUsage
		emittedContent := false

		if route.Engine.ID == "claude-cli" || (route.Engine.ID == "codebuddy-cli" && !codeBuddyForceText) {
			parser := &claudeStreamParser{allowPlainText: route.Engine.ID == "codebuddy-cli"}
			scanner := bufio.NewScanner(stdoutPipe)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			for scanner.Scan() {
				delta, isErr, errMsg := parser.FeedLine(scanner.Text())
				if isErr {
					streamErr = errors.New(errMsg)
					break
				}
				if delta != "" {
					ensureSSEStarted(isHitAttempt, parser.Usage())
					emittedContent = true
					fullReply.WriteString(delta)
					sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "", delta, nil))
				}
			}
			capturedSID = parser.SessionID()
			capturedUsage = parser.Usage()
			if scanErr := scanner.Err(); scanErr != nil && streamErr == nil && ctx.Err() == nil {
				streamErr = scanErr
			}
		} else {
			// Generic chunk streaming for codex-cli, gemini-cli, and codebuddy-cli text fallback
			buf := make([]byte, 2048)
			for {
				n, rErr := stdoutPipe.Read(buf)
				if n > 0 {
					ensureSSEStarted(false, ClaudeTokenUsage{})
					emittedContent = true
					chunk := string(buf[:n])
					fullReply.WriteString(chunk)
					sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "", chunk, nil))
				}
				if rErr != nil {
					if rErr != io.EOF && ctx.Err() == nil {
						streamErr = rErr
					}
					break
				}
			}
		}

		waitErr := cmd.Wait()
		if waitErr != nil && streamErr == nil && fullReply.Len() == 0 {
			errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))
			if errStr != "" {
				streamErr = fmt.Errorf("%v: %s", waitErr, summarizeSingleLine(errStr, 180))
			} else {
				streamErr = waitErr
			}
		}

		return strings.TrimSpace(fullReply.String()), firstNonEmptyStr(capturedSID, targetResumeID), capturedUsage, emittedContent, streamErr
	}

	if resumeID != "" {
		reply, sid, usage, emitted, err := runStreamAttempt(resumeID, lastUserPrompt, false)
		if err == nil {
			s.recordSessionCacheOutcome(true, isMultiTurn)
			finishSSE(true, usage)
			return reply, firstNonEmptyStr(sid, resumeID), true, usage, nil
		}
		if !emitted && ctx.Err() == nil {
			// Auto-fallback: evict stale session and retry once with full context
			if s.sessionCache != nil && prefixFP != "" {
				s.sessionCache.Delete(prefixFP)
			}
		} else {
			if sseStarted {
				finishSSE(true, usage)
			} else {
				writeOpenAIError(w, http.StatusBadGateway, "server_error", "cli_execution_failed", err.Error())
			}
			return reply, "", true, usage, err
		}
	}

	if useSessionCache {
		s.recordSessionCacheOutcome(false, isMultiTurn)
	}
	reply, sid, usage, emitted, err := runStreamAttempt("", fullPrompt, false)
	if err != nil && !emitted && route.Engine.ID == "codebuddy-cli" && ctx.Err() == nil && isCodeBuddyStructuredFlagError(err) {
		if disableTools {
			err = fmt.Errorf("codebuddy-cli 在 disable_tools=true 模式下不支持结构化/禁工具参数，安全护栏已拒绝降级执行（fail-closed）：%w", err)
		} else {
			reply, sid, usage, emitted, err = runStreamAttempt("", fullPrompt, true)
		}
	}
	if err != nil && !emitted {
		if isRL, rlCode, rlMsg := classifyCLIRateLimitError(err); isRL {
			s.markEngineCooldown(route.Engine.ID, rlCode)
			writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", rlCode, rlMsg)
			return "", "", false, usage, err
		}
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "cli_execution_failed", err.Error())
		return "", "", false, usage, err
	}
	finishSSE(false, usage)
	return reply, sid, false, usage, err
}

func (s *ComputeGatewayServer) forwardLocalOpenAIHTTP(
	ctx context.Context,
	w http.ResponseWriter,
	route gatewayModelRoute,
	rawBody []byte,
	stream bool,
) (int, string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(route.Engine.CommandPath), "/")
	if baseURL == "" {
		if route.Engine.ID == "ollama" {
			baseURL = DefaultOllamaBaseURL
		} else {
			baseURL = DefaultLMStudioBaseURL
		}
	}
	targetURL := customOpenAIEndpointURL(baseURL, "/chat/completions")

	// Rewrite model field to the resolved local model name while preserving all other OpenAI params.
	var bodyMap map[string]any
	if err := json.Unmarshal(rawBody, &bodyMap); err == nil {
		if strings.TrimSpace(route.LocalModel) != "" {
			bodyMap["model"] = route.LocalModel
		}
		if rewritten, mErr := json.Marshal(bodyMap); mErr == nil {
			rawBody = rewritten
		}
	}

	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_request_failed", err.Error())
		return http.StatusBadGateway, "", err
	}
	upReq.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(route.Engine.APIKey) != "" {
		upReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(route.Engine.APIKey))
	}

	client := s.httpClient
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	resp, err := client.Do(upReq)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_unreachable",
			fmt.Sprintf("无法连接本地 %s (%s): %v", route.Engine.ID, baseURL, err))
		return http.StatusBadGateway, "", err
	}
	defer resp.Body.Close()

	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		if stream {
			ct = "text/event-stream; charset=utf-8"
		} else {
			ct = "application/json; charset=utf-8"
		}
	}
	w.Header().Set("Content-Type", ct)
	if stream || strings.Contains(strings.ToLower(ct), "text/event-stream") {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		flusher, _ := w.(http.Flusher)
		buf := make([]byte, 4096)
		var preview bytes.Buffer
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				if preview.Len() < 512 {
					preview.Write(buf[:n])
				}
				_, _ = w.Write(buf[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rErr != nil {
				if rErr == io.EOF {
					return resp.StatusCode, "SSE 流式透传完成", nil
				}
				return resp.StatusCode, "", rErr
			}
		}
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_read_failed", err.Error())
		return http.StatusBadGateway, "", err
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(bodyBytes)

	preview := ""
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(bodyBytes, &parsed) == nil && len(parsed.Choices) > 0 {
		preview = parsed.Choices[0].Message.Content
	}
	return resp.StatusCode, preview, nil
}

// ============================================================================
// OpenAI JSON builders & Audit helpers
// ============================================================================

func newOpenAIChatID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	return "chatcmpl-" + hex.EncodeToString(b[:])
}

func buildOpenAIUsageMap(u ClaudeTokenUsage) map[string]any {
	promptTokens := u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
	completionTokens := u.OutputTokens
	return map[string]any{
		"prompt_tokens":     promptTokens,
		"completion_tokens": completionTokens,
		"total_tokens":      promptTokens + completionTokens,
		"prompt_tokens_details": map[string]any{
			"cached_tokens": u.CacheReadInputTokens,
		},
	}
}

func buildOpenAIChatCompletionResponse(id string, created int64, model, content string) map[string]any {
	return buildOpenAIChatCompletionResponseWithUsage(id, created, model, content, ClaudeTokenUsage{})
}

func buildOpenAIChatCompletionResponseWithUsage(id string, created int64, model, content string, u ClaudeTokenUsage) map[string]any {
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			},
		},
		"usage": buildOpenAIUsageMap(u),
	}
}

func buildOpenAIStreamUsageChunk(id string, created int64, model string, u ClaudeTokenUsage) map[string]any {
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]any{},
		"usage":   buildOpenAIUsageMap(u),
	}
}

func buildOpenAIStreamChunk(id string, created int64, model, role, content string, finishReason *string) map[string]any {
	delta := map[string]any{}
	if role != "" {
		delta["role"] = role
	}
	if content != "" {
		delta["content"] = content
	}
	var fr any
	if finishReason != nil {
		fr = *finishReason
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []map[string]any{
			{
				"index":         0,
				"delta":         delta,
				"finish_reason": fr,
			},
		},
	}
}

func extractClientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err == nil && host != "" {
		return host
	}
	if strings.TrimSpace(remoteAddr) == "" {
		return "unknown"
	}
	return strings.TrimSpace(remoteAddr)
}

func (s *ComputeGatewayServer) recordAudit(
	clientIP, model, engine string,
	stream bool,
	statusCode int,
	durationMs int64,
	ok bool,
	promptText, replyText, errMsg string,
) {
	nowStr := time.Now().Format("15:04:05")
	entry := ComputeGatewayAuditEntry{
		Time:       nowStr,
		ClientIP:   clientIP,
		Model:      model,
		Engine:     engine,
		Stream:     stream,
		StatusCode: statusCode,
		DurationMs: durationMs,
		OK:         ok,
		Error:      summarizeSingleLine(errMsg, 160),
	}
	if ok {
		entry.Error = ""
	}

	s.mu.Lock()
	if ok {
		s.successCount++
	} else {
		s.errorCount++
	}
	next := make([]ComputeGatewayAuditEntry, 0, MaxComputeGatewayAuditLogs)
	next = append(next, entry)
	for _, old := range s.auditLogs {
		if len(next) >= MaxComputeGatewayAuditLogs {
			break
		}
		next = append(next, old)
	}
	s.auditLogs = next
	cb := s.onAudit
	s.mu.Unlock()

	if cb != nil {
		promptSummary := fmt.Sprintf("[%s] %s", clientIP, summarizeSingleLine(promptText, 48))
		cb(ComputeAuditRecord{
			Time:          nowStr,
			Source:        "openai_gateway",
			JobID:         fmt.Sprintf("gw-%s", clientIP),
			Engine:        firstNonEmptyStr(engine, "none"),
			Model:         model,
			DurationMs:    durationMs,
			OK:            ok,
			PromptSummary: promptSummary,
			ReplySummary:  summarizeSingleLine(replyText, 64),
			Error:         entry.Error,
		})
	}
	s.notifyStatsUpdatedAsync()
}

// ============================================================================
// Host IPv4 / Mesh / LAN Endpoint Detection
// ============================================================================

func DetectGatewayEndpoints(port int) []GatewayEndpointCandidate {
	port = NormalizeComputeGatewayPort(port)
	seen := make(map[string]bool)
	var out []GatewayEndpointCandidate

	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, aErr := iface.Addrs()
			if aErr != nil {
				continue
			}
			ifaceLower := strings.ToLower(iface.Name)
			isTunnelIface := strings.Contains(ifaceLower, "tailscale") ||
				strings.Contains(ifaceLower, "zerotier") ||
				strings.Contains(ifaceLower, "wireguard") ||
				strings.Contains(ifaceLower, "easytier") ||
				strings.Contains(ifaceLower, "cairn") ||
				strings.HasPrefix(ifaceLower, "wg") ||
				strings.HasPrefix(ifaceLower, "tun") ||
				strings.HasPrefix(ifaceLower, "utun")

			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				ip4 := ip.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
					continue
				}
				ipStr := ip4.String()
				if seen[ipStr] {
					continue
				}
				seen[ipStr] = true

				kind, label, prio := classifyGatewayIPv4(ip4, iface.Name, isTunnelIface)
				out = append(out, GatewayEndpointCandidate{
					IP:       ipStr,
					BaseURL:  fmt.Sprintf("http://%s:%d/v1", ipStr, port),
					Kind:     kind,
					Label:    label,
					Priority: prio,
				})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].IP < out[j].IP
	})

	out = append(out, GatewayEndpointCandidate{
		IP:       "127.0.0.1",
		BaseURL:  fmt.Sprintf("http://127.0.0.1:%d/v1", port),
		Kind:     "loopback",
		Label:    "仅本机测试 (127.0.0.1)",
		Priority: 99,
	})
	return out
}

func classifyGatewayIPv4(ip4 net.IP, ifaceName string, isTunnelIface bool) (kind, label string, prio int) {
	// CGNAT 100.64.0.0/10 (Tailscale / EasyTier / Headscale / Mesh)
	if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return "mesh", fmt.Sprintf("异地组网 (%s)", ifaceName), 1
	}
	if isTunnelIface {
		return "mesh", fmt.Sprintf("异地组网 (%s)", ifaceName), 2
	}
	if ip4[0] == 192 && ip4[1] == 168 {
		return "lan", fmt.Sprintf("局域网 (%s)", ifaceName), 3
	}
	if ip4[0] == 10 {
		return "lan", fmt.Sprintf("局域网/组网 (%s)", ifaceName), 4
	}
	if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
		return "lan", fmt.Sprintf("局域网/组网 (%s)", ifaceName), 5
	}
	return "other", fmt.Sprintf("本机网卡 (%s)", ifaceName), 6
}
