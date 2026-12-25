package computecore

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
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultGatewayMaxConcurrent     = 2
	DefaultGatewayTimeout           = 300 * time.Second
	DefaultGatewayQueueWaitTimeout  = 90 * time.Second
	DefaultGatewayRateLimitCooldown = DefaultGatewayUsageLimitCooldown
	DefaultSessionCacheMaxEntries   = 64
	DefaultSessionCacheTTL          = 55 * time.Minute
)

// GatewayConfig configures the headless OpenAI-compatible compute gateway.
type GatewayConfig struct {
	Enabled             bool              `json:"enabled"`
	BindIP              string            `json:"bind_ip"`
	Port                int               `json:"port"`
	Token               string            `json:"token"`
	RouterTokens        map[string]string `json:"router_tokens,omitempty"`
	DisableTools        bool              `json:"disable_tools"`
	ForceInferenceOnly  bool              `json:"force_inference_only"` // When true, physically locks inference_only + disable_tools=true
	StrictPrivateBind   bool              `json:"strict_private_bind"`  // When true, rejects 0.0.0.0 / :: / public IPs
	SessionCache        bool              `json:"session_cache"`
	MaxConcurrent       int               `json:"max_concurrent,omitempty"`
	EngineMaxConcurrent map[string]int    `json:"engine_max_concurrent,omitempty"`
	QueueWaitTimeoutSec int               `json:"queue_wait_timeout_sec,omitempty"`
	QueueWaitTimeout    time.Duration     `json:"-"`
	ClaudeMinInterval   time.Duration     `json:"-"`
	ClaudeMaxJitter     time.Duration     `json:"-"`
	UsageLimitCooldown  time.Duration     `json:"-"`
	WarmupQuota         WarmupQuotaConfig `json:"warmup_quota,omitempty"`
}

type engineCooldownEntry struct {
	until  time.Time
	code   string
	reason string
}

type engineHardCircuitEntry struct {
	trippedAt time.Time
	reason    string
	detail    string
}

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
		maxEntries = DefaultSessionCacheMaxEntries
	}
	if ttl <= 0 {
		ttl = DefaultSessionCacheTTL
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

func (c *claudeSessionCache) Get(fp string) (string, bool) {
	if c == nil || strings.TrimSpace(fp) == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.pruneLocked(now)
	ent, ok := c.entries[fp]
	if !ok || strings.TrimSpace(ent.sessionID) == "" {
		return "", false
	}
	ent.lastUsed = now
	c.entries[fp] = ent
	return ent.sessionID, true
}

func (c *claudeSessionCache) Put(fp, sid string) {
	if c == nil || strings.TrimSpace(fp) == "" || strings.TrimSpace(sid) == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.pruneLocked(now)
	if _, exists := c.entries[fp]; !exists && len(c.entries) >= c.maxEntries {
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
	c.entries[fp] = claudeSessionEntry{
		sessionID: strings.TrimSpace(sid),
		expiresAt: now.Add(c.ttl),
		lastUsed:  now,
	}
}

func (c *claudeSessionCache) Delete(fp string) {
	if c == nil || strings.TrimSpace(fp) == "" {
		return
	}
	c.mu.Lock()
	delete(c.entries, fp)
	c.mu.Unlock()
}

func computeClaudeSessionFingerprint(callerKey, cliModelArg string, disableTools bool, history []ComputeChatMessage) string {
	h := sha256.New()
	_, _ = io.WriteString(h, "cairn-claude-sess-v2\x00")
	_, _ = io.WriteString(h, strings.TrimSpace(callerKey))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strings.ToLower(strings.TrimSpace(cliModelArg)))
	_, _ = io.WriteString(h, "\x00")
	_, _ = io.WriteString(h, strconv.FormatBool(disableTools))
	_, _ = io.WriteString(h, "\x00")
	for _, m := range history {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		content := strings.TrimSpace(m.Content)
		if role == "system" {
			// Normalize volatile timestamps/UUIDs/trace IDs so clients like WorkBuddy
			// never bust --resume caching across turns.
			content = NormalizeVolatileSystemText(content)
		}
		_, _ = io.WriteString(h, role)
		_, _ = io.WriteString(h, "\x1f")
		_, _ = io.WriteString(h, content)
		_, _ = io.WriteString(h, "\x1e")
	}
	return hex.EncodeToString(h.Sum(nil))
}

// GatewayServer exposes local CLI/HTTP AI engines as an OpenAI-compatible HTTP/SSE server.
type GatewayServer struct {
	lifecycleMu    sync.Mutex
	mu             sync.Mutex
	cfg            GatewayConfig
	sessionsDir    string
	nowFn          func() time.Time
	sleepFn        func(ctx context.Context, d time.Duration) error
	randFloatFn    func() float64
	requestTimeout time.Duration
	getEngines     func(ctx context.Context) []ComputeEngineInfo
	onAudit        func(rec ComputeAuditRecord)
	httpClient     *http.Client
	sessionCache   *claudeSessionCache

	listener           net.Listener
	server             *http.Server
	running            bool
	runningPort        int
	listenAddr         string
	listenError        string
	activeRequests        int
	queuedRequests        int
	maintenanceInProgress bool
	engineActive          map[string]int
	engineLastFinished map[string]time.Time
	slotNotify         chan struct{}
	rateLimitCooldown  time.Duration
	engineCooldowns    map[string]engineCooldownEntry
	engineHardCircuits map[string]engineHardCircuitEntry
	warmupTracker      *warmupQuotaTracker
	totalRequests      int
	successCount       int
	errorCount         int
	bgWG               sync.WaitGroup
	stopped            bool
}

func defaultContextSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func cryptoRandFloat() float64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0.5
	}
	var v uint64
	for i := 0; i < 8; i++ {
		v = (v << 8) | uint64(b[i])
	}
	// Map top 53 bits to [0, 1).
	return float64(v>>11) / float64(uint64(1)<<53)
}

// NewGatewayServer constructs a cross-platform OpenAI-compatible compute gateway.
func NewGatewayServer(
	getEngines func(ctx context.Context) []ComputeEngineInfo,
	onAudit func(rec ComputeAuditRecord),
) *GatewayServer {
	return &GatewayServer{
		cfg: GatewayConfig{
			Enabled:            false,
			Port:               DefaultHeadlessGatewayPort,
			DisableTools:       true,
			ForceInferenceOnly: true,
			StrictPrivateBind:  true,
			SessionCache:       true,
			MaxConcurrent:      DefaultGatewayMaxConcurrent,
			QueueWaitTimeout:   DefaultGatewayQueueWaitTimeout,
			ClaudeMinInterval:  DefaultClaudeMinInterval,
			ClaudeMaxJitter:    DefaultClaudeMaxJitter,
			UsageLimitCooldown: DefaultGatewayUsageLimitCooldown,
		},
		nowFn:          time.Now,
		sleepFn:        defaultContextSleep,
		randFloatFn:    cryptoRandFloat,
		requestTimeout: DefaultGatewayTimeout,
		getEngines:     getEngines,
		onAudit:        onAudit,
		httpClient: &http.Client{
			Transport: &http.Transport{Proxy: nil},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		sessionCache:       newClaudeSessionCache(DefaultSessionCacheMaxEntries, DefaultSessionCacheTTL),
		engineActive:       make(map[string]int),
		engineLastFinished: make(map[string]time.Time),
		slotNotify:         make(chan struct{}),
		rateLimitCooldown:  DefaultGatewayUsageLimitCooldown,
		engineCooldowns:    make(map[string]engineCooldownEntry),
		engineHardCircuits: make(map[string]engineHardCircuitEntry),
		warmupTracker:      newWarmupQuotaTracker(),
	}
}

func (s *GatewayServer) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// ListenAddr returns the active bound host:port, or empty if not running.
func (s *GatewayServer) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listenAddr
}

// Running reports whether the gateway HTTP listener is currently active.
func (s *GatewayServer) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// Handler returns the HTTP handler for testing or direct embedding.
func (s *GatewayServer) Handler() http.Handler {
	return s.buildHandler()
}

// ApplyConfig starts, stops, or reconfigures the OpenAI gateway listener.
// When StrictPrivateBind is enabled, non-private/0.0.0.0/public bind IPs are rejected fail-closed.
func (s *GatewayServer) ApplyConfig(cfg GatewayConfig) error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if cfg.ForceInferenceOnly {
		cfg.DisableTools = true
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultGatewayMaxConcurrent
	}
	if cfg.QueueWaitTimeout == 0 {
		if cfg.QueueWaitTimeoutSec > 0 {
			cfg.QueueWaitTimeout = time.Duration(cfg.QueueWaitTimeoutSec) * time.Second
		} else {
			cfg.QueueWaitTimeout = DefaultGatewayQueueWaitTimeout
		}
	}
	if cfg.UsageLimitCooldown <= 0 {
		cfg.UsageLimitCooldown = DefaultGatewayUsageLimitCooldown
	}
	if cfg.ClaudeMinInterval == 0 {
		cfg.ClaudeMinInterval = DefaultClaudeMinInterval
	}
	if cfg.ClaudeMaxJitter == 0 {
		cfg.ClaudeMaxJitter = DefaultClaudeMaxJitter
	}
	cfg.WarmupQuota = NormalizeWarmupQuotaConfig(cfg.WarmupQuota)
	cfg.Token = strings.TrimSpace(cfg.Token)
	if cfg.Enabled && cfg.Token == "" && len(cfg.RouterTokens) == 0 {
		return errors.New("安全策略拒绝：网关 Bearer Token 不能为空")
	}

	bindIP := strings.TrimSpace(cfg.BindIP)
	if cfg.Enabled {
		if cfg.StrictPrivateBind {
			validated, err := ValidateHeadlessBindIP(bindIP)
			if err != nil {
				return err
			}
			bindIP = validated
		} else if bindIP == "" {
			bindIP = "127.0.0.1"
		}
	}
	cfg.BindIP = bindIP

	s.mu.Lock()
	if s.stopped {
		cfg.Enabled = false
		s.cfg = cfg
		s.mu.Unlock()
		return nil
	}
	oldSrv := s.server
	s.cfg = cfg
	s.server = nil
	s.listener = nil
	s.running = false
	s.runningPort = 0
	s.listenAddr = ""
	s.listenError = ""
	s.mu.Unlock()

	if oldSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = oldSrv.Shutdown(ctx)
		cancel()
	}

	if !cfg.Enabled {
		return nil
	}

	addr := net.JoinHostPort(bindIP, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Lock()
		s.listenError = fmt.Sprintf("监听 %s 失败: %v", addr, err)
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

// Stop permanently shuts down the gateway HTTP server.
func (s *GatewayServer) Stop() {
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

// HeartbeatInfo builds the gateway metadata attached to router heartbeats.
func (s *GatewayServer) HeartbeatInfo(engines []ComputeEngineInfo) ComputeGatewayHeartbeatInfo {
	s.mu.Lock()
	cfg := s.cfg
	running := s.running
	runningPort := s.runningPort
	s.mu.Unlock()

	if !cfg.Enabled || !running {
		return ComputeGatewayHeartbeatInfo{}
	}
	port := runningPort
	if port <= 0 {
		port = cfg.Port
	}
	endpoints := []string{}
	if ip := net.ParseIP(strings.TrimSpace(cfg.BindIP)); ip != nil && !ip.IsLoopback() && IsPrivateOrMeshIP(ip) {
		endpoints = append(endpoints, fmt.Sprintf("http://%s/v1", net.JoinHostPort(ip.String(), strconv.Itoa(port))))
	}
	models := BuildOpenAIModelIDs(engines)
	return ComputeGatewayHeartbeatInfo{
		Enabled:   true,
		Port:      port,
		Endpoints: endpoints,
		Token:     strings.TrimSpace(cfg.Token),
		Models:    models,
	}
}

func (s *GatewayServer) buildHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", s.withAuth(s.handleModels))
	mux.HandleFunc("/v1/chat/completions", s.withAuth(s.handleChatCompletions))
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"service":       "cairn-compute-agent",
			"engine_states": s.EngineHealthSnapshot(),
		})
	})
	return mux
}

func (s *GatewayServer) matchBearerToken(got string) bool {
	got = strings.TrimSpace(got)
	if got == "" {
		return false
	}
	s.mu.Lock()
	primary := strings.TrimSpace(s.cfg.Token)
	routerTokens := make(map[string]string, len(s.cfg.RouterTokens))
	for k, v := range s.cfg.RouterTokens {
		routerTokens[k] = v
	}
	s.mu.Unlock()

	if primary != "" && subtle.ConstantTimeCompare([]byte(got), []byte(primary)) == 1 {
		return true
	}
	for _, tok := range routerTokens {
		if tok != "" && subtle.ConstantTimeCompare([]byte(got), []byte(tok)) == 1 {
			return true
		}
	}
	return false
}

func extractBearerToken(authHeader string) string {
	h := strings.TrimSpace(authHeader)
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func (s *GatewayServer) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := extractBearerToken(r.Header.Get("Authorization"))
		if !s.matchBearerToken(got) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_request_error", "invalid_api_key", "Invalid API key provided.")
			return
		}
		next(w, r)
	}
}

func writeOpenAIError(w http.ResponseWriter, status int, errType, code, msg string) {
	WriteJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
			"code":    code,
		},
	})
}

type OpenAIModelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// BuildOpenAIModelList builds the /v1/models list from ready engines.
func BuildOpenAIModelList(engines []ComputeEngineInfo) []OpenAIModelObject {
	const createdTS = 1735689600
	seen := make(map[string]bool)
	var out []OpenAIModelObject
	add := func(id, ownedBy string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, OpenAIModelObject{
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
			add("claude-code", "anthropic-cli")
			add("claude-cli", "anthropic-cli")
			add("claude-sonnet", "anthropic-cli")
			add("claude-opus", "anthropic-cli")
			add("claude-haiku", "anthropic-cli")
		case "codex-cli":
			add("codex-cli", "openai-cli")
		case "gemini-cli":
			add("gemini-cli", "google-cli")
		case "codebuddy-cli":
			add("codebuddy-cli", "tencent-cli")
			add("codebuddy-auto", "tencent-cli")
			for _, m := range e.Models {
				if clean := SanitizeCodeBuddyModelID(m); clean != "" {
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
		add("cairn-auto", "cairn-compute-agent")
		add("cairn-fast", "cairn-compute-agent")
		add("cairn-strong", "cairn-compute-agent")
		add("auto", "cairn-compute-agent")
	}
	return out
}

// BuildOpenAIModelIDs returns only the model ID strings from ready engines.
func BuildOpenAIModelIDs(engines []ComputeEngineInfo) []string {
	items := BuildOpenAIModelList(engines)
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

func (s *GatewayServer) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "Only GET is supported for /v1/models.")
		return
	}
	var engines []ComputeEngineInfo
	if s.getEngines != nil {
		engines = s.getEngines(r.Context())
	}
	models := BuildOpenAIModelList(engines)
	if models == nil {
		models = []OpenAIModelObject{}
	}
	WriteJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"data":   models,
	})
}

type openAIStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type openAIChatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Name       string          `json:"name,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
}

type openAIChatRequest struct {
	Model               string               `json:"model"`
	Messages            []openAIChatMessage  `json:"messages"`
	Stream              bool                 `json:"stream"`
	StreamOptions       *openAIStreamOptions `json:"stream_options,omitempty"`
	Tools               []json.RawMessage    `json:"tools,omitempty"`
	ToolChoice          json.RawMessage      `json:"tool_choice,omitempty"`
	ReasoningEffort     string               `json:"reasoning_effort,omitempty"`
	CLIMode             string               `json:"cli_mode,omitempty"`
	RunnerMode          string               `json:"runner_mode,omitempty"`
	HasUntrustedWebData bool                 `json:"has_untrusted_web_data,omitempty"`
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
		if role == "assistant" && len(bytes.TrimSpace(m.ToolCalls)) > 0 && !bytes.Equal(bytes.TrimSpace(m.ToolCalls), []byte("null")) {
			tcBlock := "[Tool Calls]\n" + strings.TrimSpace(string(m.ToolCalls))
			if text != "" {
				text = text + "\n" + tcBlock
			} else {
				text = tcBlock
			}
		}
		if role == "tool" {
			prefix := "[Tool Result"
			if id := strings.TrimSpace(m.ToolCallID); id != "" {
				prefix += " id=" + id
			}
			if name := strings.TrimSpace(m.Name); name != "" {
				prefix += " name=" + name
			}
			prefix += "]\n"
			text = prefix + text
		}
		if text == "" {
			continue
		}
		out = append(out, ComputeChatMessage{Role: role, Content: text})
	}
	return out
}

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
		default:
			sb.WriteString("[User]\n")
		}
		sb.WriteString(m.Content)
	}
	return sb.String()
}

type gatewayModelRoute struct {
	Engine        ComputeEngineInfo
	CLIModelArg   string
	LocalModel    string
	ResponseModel string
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
		return gatewayModelRoute{}, fmt.Errorf("本机暂无已就绪的 AI 推理引擎")
	}

	req := strings.TrimSpace(requestedModel)
	lower := strings.ToLower(req)

	requireReady := func(id string) (ComputeEngineInfo, error) {
		e, ok := byID[id]
		if !ok || !e.Ready {
			return ComputeEngineInfo{}, fmt.Errorf("目标引擎 %s 未就绪或未登录", id)
		}
		return e, nil
	}

	if idx := strings.Index(req, ":"); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(req[:idx]))
		sub := strings.TrimSpace(req[idx+1:])
		switch prefix {
		case "claude", "claude-cli", "claude-code":
			cleanSub, sErr := SanitizeCLIModelArg(sub)
			if sErr != nil {
				return gatewayModelRoute{}, sErr
			}
			e, err := requireReady("claude-cli")
			return gatewayModelRoute{Engine: e, CLIModelArg: cleanSub, ResponseModel: req}, err
		case "codex", "codex-cli":
			cleanSub, sErr := SanitizeCLIModelArg(sub)
			if sErr != nil {
				return gatewayModelRoute{}, sErr
			}
			e, err := requireReady("codex-cli")
			return gatewayModelRoute{Engine: e, CLIModelArg: cleanSub, ResponseModel: req}, err
		case "gemini", "gemini-cli":
			cleanSub, sErr := SanitizeCLIModelArg(sub)
			if sErr != nil {
				return gatewayModelRoute{}, sErr
			}
			e, err := requireReady("gemini-cli")
			return gatewayModelRoute{Engine: e, CLIModelArg: cleanSub, ResponseModel: req}, err
		case "codebuddy", "codebuddy-cli", "cbc":
			cleanSub, sErr := SanitizeCLIModelArg(sub)
			if sErr != nil {
				return gatewayModelRoute{}, sErr
			}
			e, err := requireReady("codebuddy-cli")
			return gatewayModelRoute{Engine: e, CLIModelArg: cleanSub, ResponseModel: req}, err
		case "ollama":
			e, err := requireReady("ollama")
			if sub == "" {
				sub = e.Model
			}
			return gatewayModelRoute{Engine: e, LocalModel: sub, ResponseModel: req}, err
		case "lm-studio", "lmstudio":
			e, err := requireReady("lm-studio")
			if sub == "" {
				sub = e.Model
			}
			return gatewayModelRoute{Engine: e, LocalModel: sub, ResponseModel: req}, err
		}
	}

	switch {
	case lower == "claude-code" || lower == "claude-cli" || lower == "claude":
		e, err := requireReady("claude-cli")
		return gatewayModelRoute{Engine: e, ResponseModel: req}, err
	case strings.Contains(lower, "opus"):
		e, err := requireReady("claude-cli")
		return gatewayModelRoute{Engine: e, CLIModelArg: "opus", ResponseModel: req}, err
	case strings.Contains(lower, "sonnet"):
		e, err := requireReady("claude-cli")
		return gatewayModelRoute{Engine: e, CLIModelArg: "sonnet", ResponseModel: req}, err
	case strings.Contains(lower, "haiku"):
		e, err := requireReady("claude-cli")
		return gatewayModelRoute{Engine: e, CLIModelArg: "haiku", ResponseModel: req}, err
	case strings.HasPrefix(lower, "claude-"):
		cleanArg, sErr := SanitizeCLIModelArg(req)
		if sErr != nil {
			return gatewayModelRoute{}, sErr
		}
		e, err := requireReady("claude-cli")
		return gatewayModelRoute{Engine: e, CLIModelArg: cleanArg, ResponseModel: req}, err
	case lower == "codex-cli" || lower == "codex":
		e, err := requireReady("codex-cli")
		return gatewayModelRoute{Engine: e, ResponseModel: req}, err
	case lower == "gemini-cli" || lower == "gemini":
		e, err := requireReady("gemini-cli")
		return gatewayModelRoute{Engine: e, ResponseModel: req}, err
	case lower == "codebuddy-cli" || lower == "codebuddy" || lower == "codebuddy-auto" || lower == "cbc":
		e, err := requireReady("codebuddy-cli")
		return gatewayModelRoute{Engine: e, ResponseModel: req}, err
	case lower == "ollama":
		e, err := requireReady("ollama")
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: req}, err
	case lower == "lm-studio" || lower == "lmstudio":
		e, err := requireReady("lm-studio")
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: req}, err
	}

	if lower == "" || lower == "auto" || lower == "cairn-auto" || lower == "fast" || lower == "cairn-fast" || lower == "strong" || lower == "cairn-strong" {
		order := []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"}
		if lower == "fast" || lower == "cairn-fast" {
			order = []string{"gemini-cli", "codebuddy-cli", "claude-cli", "codex-cli", "ollama", "lm-studio"}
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
				return gatewayModelRoute{Engine: e, CLIModelArg: cliArg, LocalModel: e.Model, ResponseModel: respModel}, nil
			}
		}
		e := readyList[0]
		return gatewayModelRoute{Engine: e, LocalModel: e.Model, ResponseModel: e.ID}, nil
	}

	return gatewayModelRoute{}, fmt.Errorf("未识别的模型名称 %q", req)
}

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

func (s *GatewayServer) checkEngineHardCircuit(engineID string) (bool, string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.engineHardCircuits[id]
	if !ok {
		return false, ""
	}
	return true, fmt.Sprintf("引擎 %s 已触发账号受限硬熔断（%s），已停止所有重试，请人工恢复或重新授权后再启用", engineID, ent.reason)
}

func (s *GatewayServer) tripEngineHardCircuit(engineID, reason, detail string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return
	}
	s.mu.Lock()
	if s.engineHardCircuits == nil {
		s.engineHardCircuits = make(map[string]engineHardCircuitEntry)
	}
	s.engineHardCircuits[id] = engineHardCircuitEntry{
		trippedAt: s.now(),
		reason:    FirstNonEmptyStr(reason, ErrCodeAccountRestricted),
		detail:    SummarizeSingleLine(detail, 180),
	}
	s.mu.Unlock()
}

// ClearEngineHardCircuit clears a hard circuit breaker after operator recovery or re-authentication.
// If engineID is empty, all engine hard circuits are cleared.
func (s *GatewayServer) ClearEngineHardCircuit(engineID string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" {
		s.engineHardCircuits = make(map[string]engineHardCircuitEntry)
		return
	}
	delete(s.engineHardCircuits, id)
}

func (s *GatewayServer) checkEngineCooldown(engineID string) (cooling bool, code string, remSec int, msg string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false, "", 0, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.engineCooldowns[id]
	if !ok {
		return false, "", 0, ""
	}
	now := s.now()
	if !now.Before(ent.until) {
		delete(s.engineCooldowns, id)
		return false, "", 0, ""
	}
	remSec = RetryAfterSeconds(ent.until.Sub(now))
	code = FirstNonEmptyStr(ent.code, ErrCodeCLIUsageLimit)
	return true, code, remSec, fmt.Sprintf("引擎 %s 处于限频冷却中（%s，剩余 %ds）", engineID, ent.reason, remSec)
}

func (s *GatewayServer) markEngineCooldownWithDuration(engineID, code, reason string, dur time.Duration) time.Duration {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return 0
	}
	s.mu.Lock()
	if dur <= 0 {
		dur = s.cfg.UsageLimitCooldown
	}
	if dur <= 0 {
		dur = s.rateLimitCooldown
	}
	if dur <= 0 {
		dur = DefaultGatewayUsageLimitCooldown
	}
	if s.engineCooldowns == nil {
		s.engineCooldowns = make(map[string]engineCooldownEntry)
	}
	s.engineCooldowns[id] = engineCooldownEntry{
		until:  s.now().Add(dur),
		code:   FirstNonEmptyStr(code, ErrCodeCLIUsageLimit),
		reason: FirstNonEmptyStr(reason, "usage_limit"),
	}
	s.mu.Unlock()
	return dur
}

// EngineHealthSnapshot returns per-engine hard-circuit, cooldown, and warm-up quota states.
func (s *GatewayServer) EngineHealthSnapshot() []EngineHealthState {
	s.mu.Lock()
	now := s.now()
	warmupCfg := NormalizeWarmupQuotaConfig(s.cfg.WarmupQuota)
	idsSet := make(map[string]bool)
	for id := range s.engineHardCircuits {
		idsSet[id] = true
	}
	for id, ent := range s.engineCooldowns {
		if now.Before(ent.until) {
			idsSet[id] = true
		} else {
			delete(s.engineCooldowns, id)
		}
	}
	if warmupCfg.Enabled {
		if len(warmupCfg.Engines) == 0 {
			idsSet["claude-cli"] = true
		} else {
			for _, id := range warmupCfg.Engines {
				idsSet[id] = true
			}
		}
	}
	hardCopy := make(map[string]engineHardCircuitEntry, len(s.engineHardCircuits))
	for k, v := range s.engineHardCircuits {
		hardCopy[k] = v
	}
	coolCopy := make(map[string]engineCooldownEntry, len(s.engineCooldowns))
	for k, v := range s.engineCooldowns {
		coolCopy[k] = v
	}
	tracker := s.warmupTracker
	s.mu.Unlock()

	// Collect installed-but-unauthenticated CLI engines from the cached engine snapshot
	// so /health accurately reports installed_unauthed to the router without blocking.
	unauthedEngines := make(map[string]string)
	if s.getEngines != nil {
		engCtx, engCancel := context.WithTimeout(context.Background(), 2*time.Second)
		engs := s.getEngines(engCtx)
		engCancel()
		for _, e := range engs {
			if e.Installed && !e.AuthReady && strings.TrimSpace(e.ID) != "" {
				unauthedEngines[e.ID] = e.Detail
				idsSet[e.ID] = true
			}
		}
	}

	ids := make([]string, 0, len(idsSet))
	for id := range idsSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]EngineHealthState, 0, len(ids))
	for _, id := range ids {
		st := EngineHealthState{
			Engine: id,
			State:  "ready",
		}
		if hc, ok := hardCopy[id]; ok {
			st.State = ErrCodeAccountRestricted
			st.Code = ErrCodeAccountRestricted
			st.Reason = hc.reason
			st.Detail = hc.detail
			st.TrippedAt = hc.trippedAt.Format(time.RFC3339)
		} else if ce, ok := coolCopy[id]; ok && now.Before(ce.until) {
			st.State = "cooldown"
			st.Code = FirstNonEmptyStr(ce.code, ErrCodeCLIUsageLimit)
			st.Reason = ce.reason
			st.Until = ce.until.Format(time.RFC3339)
			st.RemainingSeconds = RetryAfterSeconds(ce.until.Sub(now))
		} else if detail, unauthed := unauthedEngines[id]; unauthed {
			st.State = "installed_unauthed"
			st.Reason = "not_authenticated"
			st.Detail = detail
		}
		if tracker != nil && warmupCfg.AppliesTo(id) {
			u := tracker.UsageFor(id, warmupCfg, now)
			st.HourlyUsed = u.HourlyUsed
			st.HourlyCap = u.HourlyCap
			st.DailyUsed = u.DailyUsed
			st.DailyCap = u.DailyCap
		}
		out = append(out, st)
	}
	return out
}

func (s *GatewayServer) engineMaxConcurrentLocked(engineID string) int {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if s.cfg.EngineMaxConcurrent != nil {
		if v, ok := s.cfg.EngineMaxConcurrent[id]; ok && v > 0 {
			return v
		}
	}
	if id == "claude-cli" {
		return DefaultClaudeCLIMaxConcurrent
	}
	return 0
}

// TryAcquireMaintenanceLock atomically acquires an exclusive maintenance lock when there are
// zero active and zero queued requests (used by idle CLI auto-updates). While held, new
// gateway requests queue until the returned release function is called.
func (s *GatewayServer) TryAcquireMaintenanceLock() (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeRequests > 0 || s.queuedRequests > 0 || s.maintenanceInProgress {
		return nil, false
	}
	s.maintenanceInProgress = true
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.maintenanceInProgress = false
			if s.slotNotify != nil {
				close(s.slotNotify)
				s.slotNotify = make(chan struct{})
			}
			s.mu.Unlock()
		})
	}, true
}

func (s *GatewayServer) acquireSlotForEngine(ctx context.Context, engineID string) (release func(), err error) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	s.mu.Lock()
	globalLimit := s.cfg.MaxConcurrent
	if globalLimit <= 0 {
		globalLimit = DefaultGatewayMaxConcurrent
	}
	engineLimit := s.engineMaxConcurrentLocked(id)
	queueWait := s.cfg.QueueWaitTimeout
	if s.engineActive == nil {
		s.engineActive = make(map[string]int)
	}

	canAcquire := func() bool {
		if s.maintenanceInProgress {
			return false
		}
		if s.activeRequests >= globalLimit {
			return false
		}
		if engineLimit > 0 && id != "" && s.engineActive[id] >= engineLimit {
			return false
		}
		return true
	}

	makeRelease := func() func() {
		var once sync.Once
		return func() {
			once.Do(func() {
				s.mu.Lock()
				if s.activeRequests > 0 {
					s.activeRequests--
				}
				if id != "" && s.engineActive[id] > 0 {
					s.engineActive[id]--
				}
				if s.slotNotify != nil {
					close(s.slotNotify)
					s.slotNotify = make(chan struct{})
				}
				s.mu.Unlock()
			})
		}
	}

	if canAcquire() {
		s.activeRequests++
		if id != "" {
			s.engineActive[id]++
		}
		s.totalRequests++
		s.mu.Unlock()
		return makeRelease(), nil
	}
	if queueWait <= 0 {
		s.mu.Unlock()
		if engineLimit > 0 && id != "" && s.engineActive[id] >= engineLimit {
			return nil, fmt.Errorf("引擎 %s 并发已满（上限 %d）", engineID, engineLimit)
		}
		return nil, fmt.Errorf("too many concurrent requests (limit: %d)", globalLimit)
	}

	s.queuedRequests++
	timer := time.NewTimer(queueWait)
	defer timer.Stop()

	for {
		if s.slotNotify == nil {
			s.slotNotify = make(chan struct{})
		}
		ch := s.slotNotify
		s.mu.Unlock()

		select {
		case <-ch:
			s.mu.Lock()
			if canAcquire() {
				if s.queuedRequests > 0 {
					s.queuedRequests--
				}
				s.activeRequests++
				if id != "" {
					s.engineActive[id]++
				}
				s.totalRequests++
				s.mu.Unlock()
				return makeRelease(), nil
			}
		case <-timer.C:
			s.mu.Lock()
			if s.queuedRequests > 0 {
				s.queuedRequests--
			}
			s.mu.Unlock()
			if engineLimit > 0 && id != "" {
				return nil, fmt.Errorf("引擎 %s 串行排队超时（并发上限 %d，等待上限 %s）", engineID, engineLimit, queueWait)
			}
			return nil, fmt.Errorf("并发排队超时（上限 %d）", globalLimit)
		case <-ctx.Done():
			s.mu.Lock()
			if s.queuedRequests > 0 {
				s.queuedRequests--
			}
			s.mu.Unlock()
			return nil, ctx.Err()
		}
	}
}

func (s *GatewayServer) waitEnginePacing(ctx context.Context, engineID string) error {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id != "claude-cli" {
		return nil
	}
	s.mu.Lock()
	last := s.engineLastFinished[id]
	minInt := s.cfg.ClaudeMinInterval
	maxJit := s.cfg.ClaudeMaxJitter
	sleep := s.sleepFn
	rf := s.randFloatFn
	now := s.now()
	s.mu.Unlock()

	if last.IsZero() || (minInt <= 0 && maxJit <= 0) {
		return nil
	}
	if minInt < 0 {
		minInt = 0
	}
	if maxJit < 0 {
		maxJit = 0
	}
	jitter := time.Duration(0)
	if maxJit > 0 {
		f := 0.5
		if rf != nil {
			f = rf()
		}
		if f < 0 {
			f = 0
		}
		if f > 1 {
			f = 1
		}
		jitter = time.Duration(float64(maxJit) * f)
	}
	target := minInt + jitter
	elapsed := now.Sub(last)
	if elapsed >= target {
		return nil
	}
	wait := target - elapsed
	if sleep == nil {
		sleep = defaultContextSleep
	}
	return sleep(ctx, wait)
}

func (s *GatewayServer) recordEngineFinished(engineID string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return
	}
	s.mu.Lock()
	if s.engineLastFinished == nil {
		s.engineLastFinished = make(map[string]time.Time)
	}
	s.engineLastFinished[id] = s.now()
	s.mu.Unlock()
}

func (s *GatewayServer) defaultUsageLimitCooldown() time.Duration {
	s.mu.Lock()
	dur := s.cfg.UsageLimitCooldown
	if dur <= 0 {
		dur = s.rateLimitCooldown
	}
	s.mu.Unlock()
	if dur <= 0 {
		return DefaultGatewayUsageLimitCooldown
	}
	return dur
}

func (s *GatewayServer) handleCLIFailure(w http.ResponseWriter, engineID string, execErr error, execCtx context.Context) error {
	if execErr == nil {
		return nil
	}
	cls := ClassifyCLIError(execErr.Error(), s.now(), s.defaultUsageLimitCooldown())
	switch cls.Kind {
	case CLIErrorAccountRestricted:
		s.tripEngineHardCircuit(engineID, cls.Reason, execErr.Error())
		writeOpenAIError(w, http.StatusForbidden, cls.ErrorType, cls.Code, execErr.Error())
		return fmt.Errorf("[%s] %s", cls.Code, execErr.Error())
	case CLIErrorUsageLimit:
		dur := s.markEngineCooldownWithDuration(engineID, cls.Code, cls.Reason, cls.RetryAfter)
		w.Header().Set("Retry-After", strconv.Itoa(RetryAfterSeconds(dur)))
		writeOpenAIError(w, http.StatusTooManyRequests, cls.ErrorType, cls.Code, execErr.Error())
		return fmt.Errorf("[%s] %s", cls.Code, execErr.Error())
	default:
		status := http.StatusBadGateway
		if execCtx != nil && errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeOpenAIError(w, status, "server_error", "cli_execution_failed", execErr.Error())
		return execErr
	}
}

func (s *GatewayServer) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "Only POST is supported.")
		return
	}
	start := time.Now()
	clientIP := ExtractClientIP(r.RemoteAddr)

	s.mu.Lock()
	disableTools := s.cfg.DisableTools
	forceInferenceOnly := s.cfg.ForceInferenceOnly
	sessionCacheEnabled := s.cfg.SessionCache
	warmupCfg := s.cfg.WarmupQuota
	timeout := s.requestTimeout
	if timeout <= 0 {
		timeout = DefaultGatewayTimeout
	}
	if forceInferenceOnly {
		disableTools = true
	}
	s.mu.Unlock()

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 8*1024*1024))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body", "Failed to read request body.")
		return
	}
	var req openAIChatRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "invalid_json", "Invalid JSON request body.")
		return
	}

	// ADR-045 hard safety boundary: headless agent physically locks CLIModeInferenceOnly.
	rawCLIMode := FirstNonEmptyStr(req.CLIMode, r.Header.Get("X-Cairn-CLI-Mode"))
	rawRunnerMode := FirstNonEmptyStr(req.RunnerMode, r.Header.Get("X-Cairn-Runner-Mode"))
	untrustedHdr := strings.TrimSpace(r.Header.Get("X-Cairn-Untrusted-Web-Data"))
	hasUntrustedWebData := req.HasUntrustedWebData || strings.EqualFold(untrustedHdr, "true") || untrustedHdr == "1"
	cliMode := NormalizeCLIMode(rawCLIMode)
	if accessErr := ValidateCLIModeAccessWithLock(cliMode, rawRunnerMode, r.RemoteAddr, forceInferenceOnly); accessErr != nil {
		writeOpenAIError(w, http.StatusForbidden, "permission_error", "cli_mode_forbidden", accessErr.Error())
		return
	}
	disableTools = ResolveEffectiveDisableToolsWithLock(cliMode, disableTools, hasUntrustedWebData, forceInferenceOnly)

	msgs := parseOpenAIChatMessages(req.Messages)
	if len(msgs) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "empty_messages", "messages must contain at least one non-empty text message.")
		return
	}
	if hasUntrustedWebData {
		for i := range msgs {
			if msgs[i].Role == "user" || msgs[i].Role == "" {
				msgs[i].Content = WrapUntrustedWebData(msgs[i].Content)
			}
		}
	}

	var engines []ComputeEngineInfo
	if s.getEngines != nil {
		engines = s.getEngines(r.Context())
	}
	route, err := resolveGatewayModelRoute(req.Model, engines)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request_error", "model_not_available", err.Error())
		return
	}
	lastPrompt := msgs[len(msgs)-1].Content

	if restricted, msg := s.checkEngineHardCircuit(route.Engine.ID); restricted {
		writeOpenAIError(w, http.StatusForbidden, "permission_error", ErrCodeAccountRestricted, msg)
		s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", fmt.Errorf("[%s] %s", ErrCodeAccountRestricted, msg))
		return
	}
	if cooling, code, remSec, msg := s.checkEngineCooldown(route.Engine.ID); cooling {
		w.Header().Set("Retry-After", strconv.Itoa(remSec))
		writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", code, msg)
		s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", fmt.Errorf("[%s] %s", code, msg))
		return
	}

	releaseSlot, slotErr := s.acquireSlotForEngine(r.Context(), route.Engine.ID)
	if slotErr != nil {
		writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", "rate_limit_exceeded", slotErr.Error())
		return
	}
	defer releaseSlot()

	// Re-check hard circuit & cooldown after waiting in the queue so queued requests never
	// hammer a newly restricted or rate-limited CLI account.
	if restricted, msg := s.checkEngineHardCircuit(route.Engine.ID); restricted {
		writeOpenAIError(w, http.StatusForbidden, "permission_error", ErrCodeAccountRestricted, msg)
		s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", fmt.Errorf("[%s] %s", ErrCodeAccountRestricted, msg))
		return
	}
	if cooling, code, remSec, msg := s.checkEngineCooldown(route.Engine.ID); cooling {
		w.Header().Set("Retry-After", strconv.Itoa(remSec))
		writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", code, msg)
		s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", fmt.Errorf("[%s] %s", code, msg))
		return
	}
	// Admit warm-up soft quota only after acquiring slot and passing post-queue circuit/cooldown checks,
	// so timed-out or blocked queued requests never waste warm-up quota.
	if s.warmupTracker != nil {
		if allowed, retryAfter, msg := s.warmupTracker.CheckAndAdmit(route.Engine.ID, warmupCfg, s.now()); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(RetryAfterSeconds(retryAfter)))
			writeOpenAIError(w, http.StatusTooManyRequests, "rate_limit_error", ErrCodeWarmupQuotaReached, msg)
			s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", fmt.Errorf("[%s] %s", ErrCodeWarmupQuotaReached, msg))
			return
		}
	}

	execCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// Local HTTP engines (Ollama / LM Studio / Custom)
	if route.Engine.ID == "ollama" || route.Engine.ID == "lm-studio" || route.Engine.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(route.Engine.ID), "custom-") {
		s.forwardLocalHTTP(execCtx, w, route, rawBody, req.Stream, disableTools, hasUntrustedWebData, msgs)
		return
	}

	// Enforce human-rhythm pacing for claude-cli while holding its exclusive slot.
	if paceErr := s.waitEnginePacing(execCtx, route.Engine.ID); paceErr != nil {
		status := http.StatusGatewayTimeout
		if errors.Is(paceErr, context.Canceled) {
			status = 499
		}
		writeOpenAIError(w, status, "server_error", "request_cancelled", paceErr.Error())
		return
	}

	callerKey := SanitizeCallerSessionID(FirstNonEmptyStr(
		r.Header.Get("X-Cairn-SubKey-ID"),
		r.Header.Get("X-Cairn-Caller-ID"),
		r.Header.Get("X-Gateway-Caller"),
	))
	declaredTools := ParseOpenAIToolSpecs(req.Tools)
	toolPromptBlock := BuildToolBridgePromptBlock(declaredTools)

	promptText := formatOpenAIChatPrompt(msgs)
	if toolPromptBlock != "" {
		promptText = toolPromptBlock + "\n" + promptText
	}
	chatID := newOpenAIChatID()
	created := time.Now().Unix()

	useSessionCache := sessionCacheEnabled && route.Engine.ID == "claude-cli"
	effort := normalizeClaudeEffort(req.ReasoningEffort)
	prefixFP := ""
	resumeID := ""
	if useSessionCache && s.sessionCache != nil && len(msgs) >= 2 && msgs[len(msgs)-1].Role == "user" {
		prefixFP = computeClaudeSessionFingerprint(callerKey, route.CLIModelArg, disableTools, msgs[:len(msgs)-1])
		if sid, ok := s.sessionCache.Get(prefixFP); ok {
			resumeID = sid
		}
	}

	storeSession := func(reply, sid string) {
		if !useSessionCache || s.sessionCache == nil || strings.TrimSpace(sid) == "" || strings.TrimSpace(reply) == "" {
			return
		}
		nextHistory := append(append([]ComputeChatMessage(nil), msgs...), ComputeChatMessage{Role: "assistant", Content: strings.TrimSpace(reply)})
		s.sessionCache.Put(computeClaudeSessionFingerprint(callerKey, route.CLIModelArg, disableTools, nextHistory), sid)
	}

	resumePrompt := lastPrompt
	if toolPromptBlock != "" {
		resumePrompt = toolPromptBlock + "\n" + lastPrompt
	}

	if req.Stream && len(declaredTools) == 0 {
		reply, sid, streamErr := s.executeCLIStreaming(execCtx, w, route, callerKey, disableTools, useSessionCache, prefixFP, resumeID, effort, promptText, resumePrompt, chatID, created)
		s.recordEngineFinished(route.Engine.ID)
		s.emitAudit(clientIP, route, true, start, streamErr == nil, lastPrompt, reply, streamErr)
		if streamErr == nil {
			storeSession(reply, sid)
		}
		return
	}

	reply, sid, execErr := s.executeCLINonStreaming(execCtx, route, callerKey, disableTools, useSessionCache, prefixFP, resumeID, effort, promptText, resumePrompt)
	s.recordEngineFinished(route.Engine.ID)
	if execErr != nil {
		auditErr := s.handleCLIFailure(w, route.Engine.ID, execErr, execCtx)
		s.emitAudit(clientIP, route, req.Stream, start, false, lastPrompt, "", auditErr)
		return
	}
	storeSession(reply, sid)
	toolCalls, remainingText := ParseStructuredToolCalls(reply, declaredTools)
	if req.Stream {
		emitBufferedOpenAISSE(w, chatID, created, route.ResponseModel, remainingText, toolCalls)
		s.emitAudit(clientIP, route, true, start, true, lastPrompt, reply, nil)
		return
	}
	if len(toolCalls) > 0 {
		WriteJSON(w, http.StatusOK, buildOpenAIToolCallsResponse(chatID, created, route.ResponseModel, remainingText, toolCalls))
	} else {
		WriteJSON(w, http.StatusOK, buildOpenAIChatResponse(chatID, created, route.ResponseModel, reply))
	}
	s.emitAudit(clientIP, route, false, start, true, lastPrompt, reply, nil)
}

func (s *GatewayServer) emitAudit(clientIP string, route gatewayModelRoute, stream bool, start time.Time, ok bool, prompt, reply string, err error) {
	s.mu.Lock()
	if ok {
		s.successCount++
	} else {
		s.errorCount++
	}
	cb := s.onAudit
	s.mu.Unlock()
	if cb == nil {
		return
	}
	errMsg := ""
	if err != nil {
		errMsg = SummarizeSingleLine(err.Error(), 160)
	}
	cb(ComputeAuditRecord{
		Time:          time.Now().Format("15:04:05"),
		Source:        "openai_gateway",
		JobID:         fmt.Sprintf("gw-%s", clientIP),
		Engine:        route.Engine.ID,
		Model:         route.ResponseModel,
		DurationMs:    time.Since(start).Milliseconds(),
		OK:            ok,
		PromptSummary: SummarizeSingleLine(prompt, 48),
		ReplySummary:  SummarizeSingleLine(reply, 64),
		Error:         errMsg,
	})
}

func (s *GatewayServer) resolveSessionsDirForCaller(callerKey string) string {
	s.mu.Lock()
	dir := strings.TrimSpace(s.sessionsDir)
	s.mu.Unlock()
	if dir == "" {
		dir = ComputeSandboxDir("gateway-sessions")
	}
	if safe := strings.TrimSpace(callerKey); safe != "" && !strings.ContainsAny(safe, `/\`) && safe != "." && safe != ".." {
		dir = filepath.Join(dir, safe)
	}
	_ = os.MkdirAll(dir, 0700)
	return dir
}

func (s *GatewayServer) buildCLICommand(ctx context.Context, route gatewayModelRoute, callerKey string, stream, disableTools, sessionCache bool, resumeID, effort, stdinPrompt string) (*exec.Cmd, error) {
	binPath := ResolveEngineBinaryPath(route.Engine)
	if binPath == "" {
		return nil, fmt.Errorf("引擎 %s 的 CLI 路径为空", route.Engine.ID)
	}
	cleanModelArg, mErr := SanitizeCLIModelArg(route.CLIModelArg)
	if mErr != nil {
		return nil, mErr
	}
	var args []string
	workDir := os.TempDir()
	switch route.Engine.ID {
	case "claude-cli":
		args = buildClaudeCLIArgsWithSession(stream, cleanModelArg, disableTools, sessionCache, resumeID, effort)
		workDir = s.resolveSessionsDirForCaller(callerKey)
	case "codex-cli":
		args = []string{"exec", "--skip-git-repo-check"}
		if disableTools {
			args = append(args, "--sandbox", "read-only")
		}
		if cleanModelArg != "" {
			args = append(args, "--model", cleanModelArg)
		}
		args = append(args, "-")
	case "gemini-cli":
		_, _ = EnsureGeminiOAuthSettings("")
		if cleanModelArg != "" {
			args = append(args, "-m", cleanModelArg)
		}
		args = append(args, "-p", "请根据标准输入内容直接给出回答。")
	case "codebuddy-cli":
		workDir = ComputeSandboxDir("codebuddy-sandbox")
		args = BuildCodeBuddyCLIGatewayArgs(stream, cleanModelArg, disableTools)
	default:
		return nil, fmt.Errorf("不支持的 CLI 引擎: %s", route.Engine.ID)
	}

	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(stdinPrompt)
	ConfigureSubprocess(cmd)
	return cmd, nil
}

func (s *GatewayServer) executeCLINonStreaming(ctx context.Context, route gatewayModelRoute, callerKey string, disableTools, useSessionCache bool, prefixFP, resumeID, effort, fullPrompt, lastUserPrompt string) (string, string, error) {
	runOnce := func(targetResumeID, prompt string) (string, string, error) {
		cmd, err := s.buildCLICommand(ctx, route, callerKey, false, disableTools, useSessionCache, targetResumeID, effort, prompt)
		if err != nil {
			return "", "", err
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", "", errors.New("本地 CLI 推理超时")
			}
			errStr := strings.TrimSpace(string(StripUTF8BOM(stderr.Bytes())))
			outErr := strings.TrimSpace(string(StripUTF8BOM(stdout.Bytes())))
			combined := strings.TrimSpace(strings.Join([]string{errStr, outErr}, " "))
			if combined != "" {
				return "", "", fmt.Errorf("%v: %s", err, SummarizeSingleLine(combined, 240))
			}
			return "", "", err
		}
		outStr := strings.TrimSpace(string(StripUTF8BOM(stdout.Bytes())))
		if (route.Engine.ID == "claude-cli" && useSessionCache) || route.Engine.ID == "codebuddy-cli" {
			text, sid, parseErr := parseStreamJSONAll(outStr, true)
			if parseErr != nil {
				return "", FirstNonEmptyStr(sid, targetResumeID), parseErr
			}
			if text != "" {
				return text, FirstNonEmptyStr(sid, targetResumeID), nil
			}
		}
		if outStr == "" {
			return "", "", errors.New("本地 CLI 返回空内容")
		}
		return outStr, targetResumeID, nil
	}

	if resumeID != "" {
		reply, sid, err := runOnce(resumeID, lastUserPrompt)
		if err == nil {
			return reply, sid, nil
		}
		if ctx.Err() != nil {
			return "", "", err
		}
		// Never retry a second time when the account is restricted or rate-limited.
		if ClassifyCLIError(err.Error(), s.now(), s.defaultUsageLimitCooldown()).Kind != CLIErrorNone {
			return "", "", err
		}
		if s.sessionCache != nil && prefixFP != "" {
			s.sessionCache.Delete(prefixFP)
		}
	}
	return runOnce("", fullPrompt)
}

func (s *GatewayServer) executeCLIStreaming(ctx context.Context, w http.ResponseWriter, route gatewayModelRoute, callerKey string, disableTools, useSessionCache bool, prefixFP, resumeID, effort, fullPrompt, lastUserPrompt, chatID string, created int64) (string, string, error) {
	flusher, _ := w.(http.Flusher)
	sseStarted := false

	sendSSE := func(payload any) {
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	ensureSSE := func() {
		if sseStarted {
			return
		}
		sseStarted = true
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "assistant", "", nil))
	}
	finishSSE := func() {
		ensureSSE()
		stop := "stop"
		sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "", "", &stop))
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}

	runOnce := func(targetResumeID, prompt string) (string, string, bool, error) {
		runCtx, runCancel := context.WithCancel(ctx)
		defer runCancel()

		cmd, err := s.buildCLICommand(runCtx, route, callerKey, true, disableTools, useSessionCache, targetResumeID, effort, prompt)
		if err != nil {
			return "", "", false, err
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			return "", "", false, err
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			return "", "", false, err
		}

		var fullReply strings.Builder
		var streamErr error
		capturedSID := ""
		emitted := false

		if route.Engine.ID == "claude-cli" || route.Engine.ID == "codebuddy-cli" {
			parser := &streamJSONLineParser{allowPlainText: true}
			scanner := bufio.NewScanner(stdoutPipe)
			scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
			for scanner.Scan() {
				delta, isErr, errMsg := parser.FeedLine(scanner.Text())
				if isErr {
					streamErr = errors.New(errMsg)
					// Immediately cancel subprocess group so cmd.Wait() never hangs on full stdout pipe.
					runCancel()
					break
				}
				if delta != "" {
					ensureSSE()
					emitted = true
					fullReply.WriteString(delta)
					sendSSE(buildOpenAIStreamChunk(chatID, created, route.ResponseModel, "", delta, nil))
				}
			}
			capturedSID = parser.sessionID
			if sErr := scanner.Err(); sErr != nil && streamErr == nil && ctx.Err() == nil {
				streamErr = sErr
			}
		} else {
			buf := make([]byte, 2048)
			for {
				n, rErr := stdoutPipe.Read(buf)
				if n > 0 {
					ensureSSE()
					emitted = true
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
			errStr := strings.TrimSpace(string(StripUTF8BOM(stderr.Bytes())))
			if errStr != "" {
				streamErr = fmt.Errorf("%v: %s", waitErr, SummarizeSingleLine(errStr, 180))
			} else {
				streamErr = waitErr
			}
		}
		return strings.TrimSpace(fullReply.String()), FirstNonEmptyStr(capturedSID, targetResumeID), emitted, streamErr
	}

	if resumeID != "" {
		reply, sid, emitted, err := runOnce(resumeID, lastUserPrompt)
		if err == nil {
			finishSSE()
			return reply, sid, nil
		}
		cls := ClassifyCLIError(err.Error(), s.now(), s.defaultUsageLimitCooldown())
		if !emitted && ctx.Err() == nil && cls.Kind == CLIErrorNone {
			if s.sessionCache != nil && prefixFP != "" {
				s.sessionCache.Delete(prefixFP)
			}
		} else {
			if sseStarted {
				finishSSE()
				return reply, "", err
			}
			auditErr := s.handleCLIFailure(w, route.Engine.ID, err, ctx)
			return reply, "", auditErr
		}
	}

	reply, sid, emitted, err := runOnce("", fullPrompt)
	if err != nil && !emitted {
		auditErr := s.handleCLIFailure(w, route.Engine.ID, err, ctx)
		return "", "", auditErr
	}
	finishSSE()
	return reply, sid, err
}

func (s *GatewayServer) forwardLocalHTTP(ctx context.Context, w http.ResponseWriter, route gatewayModelRoute, rawBody []byte, stream bool, disableTools bool, hasUntrustedWebData bool, fencedMsgs []ComputeChatMessage) {
	baseURL := strings.TrimRight(strings.TrimSpace(route.Engine.CommandPath), "/")
	if baseURL == "" {
		if route.Engine.ID == "ollama" {
			baseURL = DefaultOllamaBaseURL
		} else {
			baseURL = DefaultLMStudioBaseURL
		}
	}
	var bodyMap map[string]any
	if err := json.Unmarshal(rawBody, &bodyMap); err == nil && bodyMap != nil {
		if strings.TrimSpace(route.LocalModel) != "" {
			bodyMap["model"] = route.LocalModel
		}
		if disableTools {
			delete(bodyMap, "tools")
			delete(bodyMap, "tool_choice")
			delete(bodyMap, "functions")
			delete(bodyMap, "function_call")
		}
		if hasUntrustedWebData && len(fencedMsgs) > 0 {
			outMsgs := make([]map[string]any, 0, len(fencedMsgs))
			for _, m := range fencedMsgs {
				outMsgs = append(outMsgs, map[string]any{
					"role":    m.Role,
					"content": m.Content,
				})
			}
			bodyMap["messages"] = outMsgs
		}
		if rewritten, mErr := json.Marshal(bodyMap); mErr == nil {
			rawBody = rewritten
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, CustomOpenAIEndpointURL(baseURL, "/chat/completions"), bytes.NewReader(rawBody))
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_request_failed", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(route.Engine.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(route.Engine.APIKey))
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_unreachable", err.Error())
		return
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
		for {
			n, rErr := resp.Body.Read(buf)
			if n > 0 {
				_, _ = w.Write(buf[:n])
				if flusher != nil {
					flusher.Flush()
				}
			}
			if rErr != nil {
				return
			}
		}
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, "server_error", "upstream_read_failed", err.Error())
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(bodyBytes)
}

type streamJSONLineParser struct {
	emitted          strings.Builder
	sawDelta         bool
	sawJSON          bool
	allowPlainText   bool
	plainTextEmitted bool
	sessionID        string
}

func (p *streamJSONLineParser) FeedLine(line string) (delta string, isError bool, errMsg string) {
	cleaned := string(StripUTF8BOM([]byte(line)))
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
	switch typ {
	case "content_block_delta":
		if d, ok := env["delta"].(map[string]any); ok {
			if txt, ok := d["text"].(string); ok && txt != "" {
				p.sawDelta = true
				p.emitted.WriteString(txt)
				return txt, false, ""
			}
		}
	case "stream_event":
		if ev, ok := env["event"].(map[string]any); ok {
			if evType, _ := ev["type"].(string); evType == "content_block_delta" {
				if d, ok := ev["delta"].(map[string]any); ok {
					if txt, ok := d["text"].(string); ok && txt != "" {
						p.sawDelta = true
						p.emitted.WriteString(txt)
						return txt, false, ""
					}
				}
			}
		}
	case "assistant":
		if msg, ok := env["message"].(map[string]any); ok {
			if arr, ok := msg["content"].([]any); ok {
				var sb strings.Builder
				for _, item := range arr {
					if blk, ok := item.(map[string]any); ok && blk["type"] == "text" {
						if txt, ok := blk["text"].(string); ok {
							sb.WriteString(txt)
						}
					}
				}
				full := sb.String()
				if full != "" {
					already := p.emitted.String()
					if already == "" {
						p.emitted.WriteString(full)
						return full, false, ""
					}
					if strings.HasPrefix(full, already) && len(full) > len(already) {
						suf := full[len(already):]
						p.emitted.WriteString(suf)
						return suf, false, ""
					}
				}
			}
		}
	case "result":
		if isErr, _ := env["is_error"].(bool); isErr {
			msg, _ := env["result"].(string)
			return "", true, FirstNonEmptyStr(msg, "CLI returned an error result")
		}
		if resText, _ := env["result"].(string); resText != "" && p.emitted.Len() == 0 {
			p.emitted.WriteString(resText)
			return resText, false, ""
		}
	default:
		if isErr, _ := env["is_error"].(bool); isErr {
			msg, _ := env["result"].(string)
			return "", true, FirstNonEmptyStr(msg, "CLI returned an error result")
		}
		if resText, _ := env["result"].(string); resText != "" && p.emitted.Len() == 0 {
			p.emitted.WriteString(resText)
			return resText, false, ""
		}
	}
	return "", false, ""
}

func parseStreamJSONAll(outStr string, allowPlainText bool) (string, string, error) {
	p := &streamJSONLineParser{allowPlainText: allowPlainText}
	scanner := bufio.NewScanner(strings.NewReader(strings.TrimSpace(outStr)))
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		_, isErr, errMsg := p.FeedLine(scanner.Text())
		if isErr {
			return "", p.sessionID, errors.New(errMsg)
		}
	}
	return strings.TrimSpace(p.emitted.String()), p.sessionID, nil
}

func newOpenAIChatID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	return "chatcmpl-" + hex.EncodeToString(b[:])
}

func buildOpenAIChatResponse(id string, created int64, model, content string) map[string]any {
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
	}
}

func buildOpenAIToolCallsResponse(id string, created int64, model, content string, calls []OpenAIToolCall) map[string]any {
	var contentVal any
	if strings.TrimSpace(content) != "" {
		contentVal = content
	}
	return map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]any{
					"role":       "assistant",
					"content":    contentVal,
					"tool_calls": calls,
				},
				"finish_reason": "tool_calls",
			},
		},
	}
}

func emitBufferedOpenAISSE(w http.ResponseWriter, id string, created int64, model, content string, calls []OpenAIToolCall) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(payload any) {
		if b, err := json.Marshal(payload); err == nil {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}

	send(buildOpenAIStreamChunk(id, created, model, "assistant", "", nil))
	if strings.TrimSpace(content) != "" {
		send(buildOpenAIStreamChunk(id, created, model, "", content, nil))
	}
	if len(calls) > 0 {
		deltaCalls := make([]map[string]any, 0, len(calls))
		for i, tc := range calls {
			deltaCalls = append(deltaCalls, map[string]any{
				"index": i,
				"id":    tc.ID,
				"type":  tc.Type,
				"function": map[string]any{
					"name":      tc.Function.Name,
					"arguments": tc.Function.Arguments,
				},
			})
		}
		send(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []map[string]any{
				{
					"index":         0,
					"delta":         map[string]any{"tool_calls": deltaCalls},
					"finish_reason": nil,
				},
			},
		})
		send(map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []map[string]any{
				{
					"index":         0,
					"delta":         map[string]any{},
					"finish_reason": "tool_calls",
				},
			},
		})
	} else {
		stop := "stop"
		send(buildOpenAIStreamChunk(id, created, model, "", "", &stop))
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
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
