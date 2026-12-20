package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	LocalAITierAuto   = "auto"
	LocalAITierFast   = "fast"
	LocalAITierStrong = "strong"

	defaultLocalAIPoolCooldown = 60 * time.Second
	defaultLocalAIPoolTimeout  = 45 * time.Second
)

// TextSanitizer decouples LocalAIPool from concrete local DLP implementations.
// Track C injects *LocalDLPShield at AppController wiring time.
type TextSanitizer interface {
	SanitizeText(text string) (string, int)
	InterceptedCount() int64
}

// LocalAIQuotaConfig configures host-first yielding and daily external share soft limits
// to protect the PC owner's personal AI subscriptions from router/LAN oversharing.
type LocalAIQuotaConfig struct {
	HostFirstEnabled      bool `json:"host_first_enabled"`
	DailyShareSoftLimit   int  `json:"daily_share_soft_limit"`
	FastTierProtectStrong bool `json:"fast_tier_protect_strong"`
}

// LocalAIQuotaSnapshot is the white-box quota & DLP protection status snapshot.
type LocalAIQuotaSnapshot struct {
	Date                  string `json:"date"`
	TodayExternalShares   int    `json:"today_external_shares"`
	DailyShareSoftLimit   int    `json:"daily_share_soft_limit"`
	HostFirstEnabled      bool   `json:"host_first_enabled"`
	FastTierProtectStrong bool   `json:"fast_tier_protect_strong"`
	SoftLimitReached      bool   `json:"soft_limit_reached"`
	DLPInterceptedCount   int64  `json:"dlp_intercepted_count"`
}

// LocalAIPoolRequest represents a unified inference request to the local AI pool.
type LocalAIPoolRequest struct {
	Tier                string               `json:"tier,omitempty"`             // "fast" | "strong" | "auto"
	PreferredEngine     string               `json:"preferred_engine,omitempty"` // Optional engine override
	SystemPrompt        string               `json:"system_prompt,omitempty"`
	Prompt              string               `json:"prompt,omitempty"`
	Messages            []ComputeChatMessage `json:"messages,omitempty"`
	ExternalShare       bool                 `json:"external_share,omitempty"` // True when serving external router/LAN clients
	CLIMode             string               `json:"cli_mode,omitempty"`       // "inference_only" (default) | "agentic_action"
	HasUntrustedWebData bool                 `json:"has_untrusted_web_data,omitempty"`
	Timeout             time.Duration        `json:"-"`
	AllowRouterFallback bool                 `json:"-"`
}

type localAIPoolCtxKey string

const localAIPoolDisableToolsCtxKey localAIPoolCtxKey = "cairn_ai_pool_disable_tools"

func localAIPoolDisableToolsFromContext(ctx context.Context) bool {
	if ctx == nil {
		return true
	}
	if v, ok := ctx.Value(localAIPoolDisableToolsCtxKey).(bool); ok {
		return v
	}
	return true
}

// LocalAIPoolResult represents the outcome of a unified local AI pool inference call.
type LocalAIPoolResult struct {
	OK             bool             `json:"ok"`
	Content        string           `json:"content,omitempty"`
	Source         string           `json:"source"` // "local_pool" | "router_fallback" | "quota_yielded" | "none"
	EngineUsed     string           `json:"engine_used,omitempty"`
	ModelUsed      string           `json:"model_used,omitempty"`
	Tier           string           `json:"tier"`
	FailoverTrail  []string         `json:"failover_trail,omitempty"`
	Usage          ClaudeTokenUsage `json:"usage,omitempty"`
	DurationMs     int64            `json:"duration_ms"`
	Error          string           `json:"error,omitempty"`
	QuotaYielded   bool             `json:"quota_yielded,omitempty"`
	DLPIntercepted int              `json:"dlp_intercepted,omitempty"`
}

// LocalAIPoolEngineView is the white-box UI view of each engine in the local AI pool.
type LocalAIPoolEngineView struct {
	ID             string   `json:"id"`
	Label          string   `json:"label"`
	Kind           string   `json:"kind"`
	Tier           string   `json:"tier"`
	Model          string   `json:"model,omitempty"`
	Models         []string `json:"models,omitempty"`
	Ready          bool     `json:"ready"`
	SupportsVision bool     `json:"supports_vision"`
	Installed      bool     `json:"installed"`
	AuthReady      bool     `json:"auth_ready"`
	CoolingDown    bool     `json:"cooling_down"`
	CooldownSec    int      `json:"cooldown_sec,omitempty"`
	CooldownReason string   `json:"cooldown_reason,omitempty"`
	Detail         string   `json:"detail,omitempty"`
	InstallCmd     string   `json:"install_cmd,omitempty"`
	LoginCmd       string   `json:"login_cmd,omitempty"`
}

// LocalAIPoolStatus is the white-box status snapshot returned by GET /api/ai-pool/status.
type LocalAIPoolStatus struct {
	Mode              string                         `json:"mode"`       // "pc_cli_sharing" | "draining_fallback" | "local_ready" | "router_fallback"
	ModeLabel         string                         `json:"mode_label"` // Plain-language label
	Draining          bool                           `json:"draining"`
	DrainingReason    string                         `json:"draining_reason,omitempty"`
	Authorized        bool                           `json:"authorized"`
	ShareScope        string                         `json:"share_scope"`
	GatewayRunning    bool                           `json:"gateway_running"`
	ReadyEngineCount  int                            `json:"ready_engine_count"`
	ActiveEngineCount int                            `json:"active_engine_count"`
	TodayRequests     int64                          `json:"today_requests"`
	TodaySavedUSD     float64                        `json:"today_saved_usd"`
	TodayCostUSD      float64                        `json:"today_cost_usd"`
	Quota             LocalAIQuotaSnapshot           `json:"quota"`
	Engines           []LocalAIPoolEngineView        `json:"engines"`
	CustomEndpoints   []CustomLocalAIEndpointSummary `json:"custom_endpoints"`
}

// LocalAIPool schedules inference across all local official CLIs, Ollama, LM Studio,
// and custom local OpenAI-compatible HTTP endpoints with tiering, 429 cooldown failover,
// subscription quota protection, local DLP sanitization, and seamless router lightweight API fallback.
type LocalAIPool struct {
	mu                  sync.Mutex
	cooldowns           map[string]engineCooldownEntry
	cooldownTTL         time.Duration
	nowFn               func() time.Time
	getEnginesFn        func(ctx context.Context) []ComputeEngineInfo
	routerEndpointFn    func() (string, PairingCache, error)
	executeEngineFn     func(ctx context.Context, engine ComputeEngineInfo, tier string, msgs []ComputeChatMessage, prompt string) (string, string, ClaudeTokenUsage, error)
	routerFallbackFn    func(ctx context.Context, req LocalAIPoolRequest) (string, error)
	onUsageFn           func(model string, u ClaudeTokenUsage)
	dlpShield           TextSanitizer
	dlpInterceptedLocal int64
	quotaCfg            LocalAIQuotaConfig
	quotaDate           string
	todayExternalShares int
	httpClient          *http.Client
}

func NewLocalAIPool(
	getEngines func(ctx context.Context) []ComputeEngineInfo,
	routerEndpoint func() (string, PairingCache, error),
) *LocalAIPool {
	p := &LocalAIPool{
		cooldowns:        make(map[string]engineCooldownEntry),
		cooldownTTL:      defaultLocalAIPoolCooldown,
		nowFn:            time.Now,
		getEnginesFn:     getEngines,
		routerEndpointFn: routerEndpoint,
		quotaCfg: LocalAIQuotaConfig{
			HostFirstEnabled:      true,
			DailyShareSoftLimit:   0,
			FastTierProtectStrong: true,
		},
		quotaDate: time.Now().Format("2006-01-02"),
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Strict direct local/LAN transport, zero OS proxy loopback
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	p.executeEngineFn = p.defaultExecuteEngine
	p.routerFallbackFn = p.defaultRouterFallback
	return p
}

func (p *LocalAIPool) SetOnUsage(fn func(model string, u ClaudeTokenUsage)) {
	p.mu.Lock()
	p.onUsageFn = fn
	p.mu.Unlock()
}

// SetDLPShield attaches an optional local DLP sanitizer invoked before any engine/fallback call.
func (p *LocalAIPool) SetDLPShield(s TextSanitizer) {
	p.mu.Lock()
	p.dlpShield = s
	p.mu.Unlock()
}

// SetQuotaConfig updates the host-first & daily external share soft limit configuration.
func (p *LocalAIPool) SetQuotaConfig(cfg LocalAIQuotaConfig) {
	if cfg.DailyShareSoftLimit < 0 {
		cfg.DailyShareSoftLimit = 0
	}
	p.mu.Lock()
	p.quotaCfg = cfg
	p.mu.Unlock()
}

// QuotaConfig returns the current subscription quota protection configuration.
func (p *LocalAIPool) QuotaConfig() LocalAIQuotaConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.quotaCfg
}

func (p *LocalAIPool) resetQuotaIfNewDayLocked(now time.Time) {
	today := now.Format("2006-01-02")
	if p.quotaDate != today {
		p.quotaDate = today
		p.todayExternalShares = 0
	}
}

// RecordExternalShare increments today's external compute sharing counter (auto-resets daily).
func (p *LocalAIPool) RecordExternalShare() {
	p.mu.Lock()
	p.resetQuotaIfNewDayLocked(p.now())
	p.todayExternalShares++
	p.mu.Unlock()
}

// CheckExternalShareAllowed checks whether another external share request is permitted under
// today's soft limit. When DailyShareSoftLimit <= 0, external sharing is unlimited.
func (p *LocalAIPool) CheckExternalShareAllowed() (bool, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetQuotaIfNewDayLocked(p.now())
	if p.quotaCfg.DailyShareSoftLimit > 0 && p.todayExternalShares >= p.quotaCfg.DailyShareSoftLimit {
		return false, fmt.Sprintf("今日对外算力共享已达软上限（%d/%d），已自动避让保护本机订阅额度", p.todayExternalShares, p.quotaCfg.DailyShareSoftLimit)
	}
	return true, ""
}

// QuotaSnapshot returns a daily-reset white-box snapshot of quota & DLP guard metrics.
func (p *LocalAIPool) QuotaSnapshot() LocalAIQuotaSnapshot {
	p.mu.Lock()
	p.resetQuotaIfNewDayLocked(p.now())
	snap := LocalAIQuotaSnapshot{
		Date:                  p.quotaDate,
		TodayExternalShares:   p.todayExternalShares,
		DailyShareSoftLimit:   p.quotaCfg.DailyShareSoftLimit,
		HostFirstEnabled:      p.quotaCfg.HostFirstEnabled,
		FastTierProtectStrong: p.quotaCfg.FastTierProtectStrong,
		SoftLimitReached:      p.quotaCfg.DailyShareSoftLimit > 0 && p.todayExternalShares >= p.quotaCfg.DailyShareSoftLimit,
	}
	shield := p.dlpShield
	localDLP := p.dlpInterceptedLocal
	p.mu.Unlock()

	dlpCount := localDLP
	if shield != nil {
		if sc := shield.InterceptedCount(); sc > dlpCount {
			dlpCount = sc
		}
	}
	snap.DLPInterceptedCount = dlpCount
	return snap
}

func (p *LocalAIPool) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func NormalizeLocalAITier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case LocalAITierFast, "light", "quick":
		return LocalAITierFast
	case LocalAITierStrong, "heavy", "pro":
		return LocalAITierStrong
	default:
		return LocalAITierAuto
	}
}

func (p *LocalAIPool) MarkEngineCooldown(engineID, reason string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return
	}
	p.mu.Lock()
	ttl := p.cooldownTTL
	if ttl <= 0 {
		ttl = defaultLocalAIPoolCooldown
	}
	p.cooldowns[id] = engineCooldownEntry{
		until:  p.now().Add(ttl),
		reason: strings.TrimSpace(reason),
	}
	p.mu.Unlock()
}

func (p *LocalAIPool) EngineCooldownState(engineID string) (bool, int, string) {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false, 0, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ent, ok := p.cooldowns[id]
	if !ok {
		return false, 0, ""
	}
	now := p.now()
	if !now.Before(ent.until) {
		delete(p.cooldowns, id)
		return false, 0, ""
	}
	rem := int(ent.until.Sub(now).Seconds())
	if rem < 1 {
		rem = 1
	}
	return true, rem, ent.reason
}

func (p *LocalAIPool) CooldownSnapshot() map[string]engineCooldownEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	out := make(map[string]engineCooldownEntry)
	for k, v := range p.cooldowns {
		if now.Before(v.until) {
			out[k] = v
		} else {
			delete(p.cooldowns, k)
		}
	}
	return out
}

// isPureLocalModelEngine reports whether the engine runs purely on localhost without
// requiring internet connectivity (Ollama, LM Studio, or loopback custom HTTP endpoints).
func isPureLocalModelEngine(e ComputeEngineInfo) bool {
	id := strings.ToLower(strings.TrimSpace(e.ID))
	switch id {
	case "ollama", "lm-studio":
		return true
	}
	if e.Kind == "custom_http" || strings.HasPrefix(id, "custom-") {
		rawURL := strings.TrimSpace(e.CommandPath)
		if rawURL == "" {
			return true
		}
		if u, err := url.Parse(rawURL); err == nil {
			host := strings.ToLower(strings.TrimSpace(u.Hostname()))
			return host == "127.0.0.1" || host == "localhost" || host == "::1"
		}
	}
	return false
}

// isPureLocalModelEngineID checks whether an engine ID corresponds to a pure local model.
func isPureLocalModelEngineID(engineID string, engines []ComputeEngineInfo) bool {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "ollama" || id == "lm-studio" {
		return true
	}
	for _, e := range engines {
		if strings.EqualFold(strings.TrimSpace(e.ID), id) {
			return isPureLocalModelEngine(e)
		}
	}
	return false
}

// HasPureLocalModel reports whether at least one pure local (offline-capable) model engine is ready.
func (p *LocalAIPool) HasPureLocalModel(ctx context.Context) bool {
	if p == nil || p.getEnginesFn == nil {
		return false
	}
	for _, e := range p.getEnginesFn(ctx) {
		if !e.Ready {
			continue
		}
		if cooling, _, _ := p.EngineCooldownState(e.ID); cooling {
			continue
		}
		if isPureLocalModelEngine(e) {
			return true
		}
	}
	return false
}

// HasCloudEngine reports whether at least one non-local (cloud CLI / non-loopback) engine is ready.
func (p *LocalAIPool) HasCloudEngine(ctx context.Context) bool {
	if p == nil || p.getEnginesFn == nil {
		return false
	}
	for _, e := range p.getEnginesFn(ctx) {
		if !e.Ready {
			continue
		}
		if cooling, _, _ := p.EngineCooldownState(e.ID); cooling {
			continue
		}
		if !isPureLocalModelEngine(e) {
			return true
		}
	}
	return false
}

// OrderPoolCandidates returns ready engines sorted by tier preference, preferred override,
// and cooldown status (healthy engines first, cooling-down engines skipped).
func (p *LocalAIPool) OrderPoolCandidates(engines []ComputeEngineInfo, tier, preferred string) []ComputeEngineInfo {
	return p.OrderPoolCandidatesForRequest(engines, tier, preferred, false)
}

// OrderPoolCandidatesForRequest sorts ready engines while applying FastTierProtectStrong
// when externalShare is true and tier == fast (pushing expensive primary subscriptions
// claude-cli/codex-cli behind zero-cost/high-quota engines).
func (p *LocalAIPool) OrderPoolCandidatesForRequest(engines []ComputeEngineInfo, tier, preferred string, externalShare bool) []ComputeEngineInfo {
	tier = NormalizeLocalAITier(tier)
	pref := NormalizePreferredComputeEngine(preferred)
	cfg := p.QuotaConfig()

	readyByID := make(map[string]ComputeEngineInfo)
	var customStrong, customFast []ComputeEngineInfo
	for _, e := range engines {
		if !e.Ready {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(e.ID))
		if cooling, _, _ := p.EngineCooldownState(id); cooling {
			continue
		}
		readyByID[id] = e
		if e.Kind == "custom_http" || strings.HasPrefix(id, "custom-") {
			if NormalizeCustomAIEndpointTier(e.Tier) == LocalAITierStrong {
				customStrong = append(customStrong, e)
			} else {
				customFast = append(customFast, e)
			}
		}
	}

	seen := make(map[string]bool)
	var ordered []ComputeEngineInfo
	appendIfReady := func(id string) {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" || seen[id] {
			return
		}
		if e, ok := readyByID[id]; ok {
			seen[id] = true
			ordered = append(ordered, e)
		}
	}
	appendList := func(list []ComputeEngineInfo) {
		for _, e := range list {
			id := strings.ToLower(strings.TrimSpace(e.ID))
			if !seen[id] {
				seen[id] = true
				ordered = append(ordered, e)
			}
		}
	}

	if pref != "" && pref != DefaultPreferredComputeEngine {
		appendIfReady(pref)
	}

	switch tier {
	case LocalAITierFast:
		if externalShare && cfg.FastTierProtectStrong {
			// Protect primary high-cost subscriptions (claude-cli / codex-cli):
			// prefer zero-cost local models and high-quota fast CLIs first.
			for _, id := range []string{"ollama", "lm-studio"} {
				appendIfReady(id)
			}
			appendList(customFast)
			appendList(customStrong)
			for _, id := range []string{"gemini-cli", "codebuddy-cli", "claude-cli", "codex-cli"} {
				appendIfReady(id)
			}
		} else {
			for _, id := range []string{"codebuddy-cli", "gemini-cli", "claude-cli", "codex-cli"} {
				appendIfReady(id)
			}
			appendList(customFast)
			for _, id := range []string{"ollama", "lm-studio"} {
				appendIfReady(id)
			}
			appendList(customStrong)
		}
	case LocalAITierStrong:
		for _, id := range []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli"} {
			appendIfReady(id)
		}
		appendList(customStrong)
		for _, id := range []string{"ollama", "lm-studio"} {
			appendIfReady(id)
		}
		appendList(customFast)
	default:
		for _, id := range []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"} {
			appendIfReady(id)
		}
		appendList(customStrong)
		appendList(customFast)
	}

	return ordered
}

func (p *LocalAIPool) sanitizeRequest(req LocalAIPoolRequest) (LocalAIPoolRequest, int) {
	p.mu.Lock()
	shield := p.dlpShield
	p.mu.Unlock()
	if shield == nil {
		return req, 0
	}

	out := req
	total := 0
	if out.SystemPrompt != "" {
		s, n := shield.SanitizeText(out.SystemPrompt)
		out.SystemPrompt = s
		total += n
	}
	if out.Prompt != "" {
		s, n := shield.SanitizeText(out.Prompt)
		out.Prompt = s
		total += n
	}
	if len(out.Messages) > 0 {
		msgsCopy := make([]ComputeChatMessage, len(out.Messages))
		for i, m := range out.Messages {
			if m.Content != "" {
				s, n := shield.SanitizeText(m.Content)
				m.Content = s
				total += n
			}
			msgsCopy[i] = m
		}
		out.Messages = msgsCopy
	}
	if total > 0 {
		p.mu.Lock()
		p.dlpInterceptedLocal += int64(total)
		p.mu.Unlock()
	}
	return out, total
}

// Infer is an alias for Execute for Stage 2 callers.
func (p *LocalAIPool) Infer(ctx context.Context, req LocalAIPoolRequest) LocalAIPoolResult {
	return p.Execute(ctx, req)
}

// ExecuteLocalOnly runs inference strictly against pure local (offline-capable) model engines
// such as Ollama, LM Studio, or loopback custom HTTP endpoints, without invoking cloud CLIs
// or router fallback. Used by EnvAutopilotManager L1 offline rescue.
func (p *LocalAIPool) ExecuteLocalOnly(ctx context.Context, req LocalAIPoolRequest) LocalAIPoolResult {
	req.AllowRouterFallback = false
	return p.executeInternal(ctx, req, true)
}

// Execute runs an inference request through the local AI pool with automatic cross-engine
// 429/error failover, local DLP sanitization, subscription quota protection, and seamless
// fallback to the paired Cairn router lightweight API if AllowRouterFallback is true.
func (p *LocalAIPool) Execute(ctx context.Context, req LocalAIPoolRequest) LocalAIPoolResult {
	return p.executeInternal(ctx, req, false)
}

func (p *LocalAIPool) executeInternal(ctx context.Context, req LocalAIPoolRequest, pureLocalOnly bool) LocalAIPoolResult {
	start := time.Now()
	tier := NormalizeLocalAITier(req.Tier)
	res := LocalAIPoolResult{
		Tier:   tier,
		Source: "none",
	}

	// 1. Local DLP sanitization before any text leaves this process
	sanitizedReq, dlpCount := p.sanitizeRequest(req)
	res.DLPIntercepted = dlpCount

	// 1.5 Enforce ADR-045 dual-mode CLI safety boundary:
	// ExternalShare or untrusted web data always locks inference_only + disableTools=true.
	effectiveCLIMode := NormalizeCLIMode(sanitizedReq.CLIMode)
	if sanitizedReq.ExternalShare || sanitizedReq.HasUntrustedWebData {
		effectiveCLIMode = CLIModeInferenceOnly
	}
	disableTools := ResolveEffectiveDisableTools(effectiveCLIMode, true, sanitizedReq.HasUntrustedWebData)
	if sanitizedReq.HasUntrustedWebData {
		if strings.TrimSpace(sanitizedReq.Prompt) != "" {
			sanitizedReq.Prompt = WrapUntrustedWebData(sanitizedReq.Prompt)
		}
		if len(sanitizedReq.Messages) > 0 {
			wrapped := make([]ComputeChatMessage, len(sanitizedReq.Messages))
			for i, m := range sanitizedReq.Messages {
				if strings.EqualFold(strings.TrimSpace(m.Role), "user") || strings.TrimSpace(m.Role) == "" {
					m.Content = WrapUntrustedWebData(m.Content)
				}
				wrapped[i] = m
			}
			sanitizedReq.Messages = wrapped
		}
	}

	// 2. Host-first daily soft-limit guard for external sharing requests
	if sanitizedReq.ExternalShare {
		if allowed, reason := p.CheckExternalShareAllowed(); !allowed {
			res.QuotaYielded = true
			if sanitizedReq.AllowRouterFallback && p.routerFallbackFn != nil && ctx.Err() == nil {
				fbCtx, fbCancel := context.WithTimeout(ctx, 20*time.Second)
				reply, fbErr := p.routerFallbackFn(fbCtx, sanitizedReq)
				fbCancel()
				if fbErr == nil && strings.TrimSpace(reply) != "" {
					res.OK = true
					res.Content = strings.TrimSpace(reply)
					res.Source = "router_fallback"
					res.EngineUsed = "router-light-api"
					res.ModelUsed = "router-default"
					res.FailoverTrail = append(res.FailoverTrail, "quota_yielded->router_fallback")
					res.DurationMs = time.Since(start).Milliseconds()
					return res
				}
				if fbErr != nil {
					res.FailoverTrail = append(res.FailoverTrail, "quota_yielded->router_fallback:err("+summarizeSingleLine(fbErr.Error(), 48)+")")
				}
			}
			res.OK = false
			res.Source = "quota_yielded"
			res.Error = reason
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	timeout := sanitizedReq.Timeout
	if timeout <= 0 {
		timeout = defaultLocalAIPoolTimeout
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	job := ComputeJobPayload{
		SystemPrompt: sanitizedReq.SystemPrompt,
		Prompt:       sanitizedReq.Prompt,
		Messages:     sanitizedReq.Messages,
	}
	msgs := buildJobChatMessages(job)
	promptText := formatOpenAIChatPrompt(msgs)
	if strings.TrimSpace(promptText) == "" {
		res.Error = "请求内容为空"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	var engines []ComputeEngineInfo
	if p.getEnginesFn != nil {
		engines = p.getEnginesFn(execCtx)
	}
	if pureLocalOnly {
		var localOnly []ComputeEngineInfo
		for _, e := range engines {
			if isPureLocalModelEngine(e) {
				localOnly = append(localOnly, e)
			}
		}
		engines = localOnly
	}
	candidates := p.OrderPoolCandidatesForRequest(engines, tier, sanitizedReq.PreferredEngine, sanitizedReq.ExternalShare)

	var lastErr error
	for _, cand := range candidates {
		if execCtx.Err() != nil {
			lastErr = execCtx.Err()
			break
		}
		perEngineTimeout := 25 * time.Second
		if deadline, ok := execCtx.Deadline(); ok {
			if rem := time.Until(deadline); rem < perEngineTimeout {
				perEngineTimeout = rem
			}
		}
		if perEngineTimeout < 2*time.Second {
			perEngineTimeout = 2 * time.Second
		}
		eCtx, eCancel := context.WithTimeout(execCtx, perEngineTimeout)
		eCtx = context.WithValue(eCtx, localAIPoolDisableToolsCtxKey, disableTools)
		content, modelUsed, usage, err := p.executeEngineFn(eCtx, cand, tier, msgs, promptText)
		eCancel()

		if err == nil && strings.TrimSpace(content) != "" {
			if sanitizedReq.ExternalShare {
				p.RecordExternalShare()
			}
			if usage.HasAny() {
				p.mu.Lock()
				cb := p.onUsageFn
				p.mu.Unlock()
				if cb != nil {
					cb(firstNonEmptyStr(modelUsed, cand.ID), usage)
				}
			}
			res.OK = true
			res.Content = strings.TrimSpace(content)
			res.Source = "local_pool"
			res.EngineUsed = cand.ID
			res.ModelUsed = firstNonEmptyStr(modelUsed, cand.Model, cand.ID)
			res.Usage = usage
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}

		if err == nil {
			err = errors.New("引擎返回空内容")
		}
		lastErr = err
		if isRL, rlCode, _ := classifyPoolRateLimitError(err); isRL {
			p.MarkEngineCooldown(cand.ID, rlCode)
			res.FailoverTrail = append(res.FailoverTrail, fmt.Sprintf("%s:429(%s)", cand.ID, rlCode))
		} else {
			res.FailoverTrail = append(res.FailoverTrail, fmt.Sprintf("%s:err(%s)", cand.ID, summarizeSingleLine(err.Error(), 48)))
		}
	}

	// Seamless fallback to paired Cairn Router lightweight API
	if !pureLocalOnly && sanitizedReq.AllowRouterFallback && p.routerFallbackFn != nil && ctx.Err() == nil {
		fbCtx, fbCancel := context.WithTimeout(ctx, 20*time.Second)
		reply, fbErr := p.routerFallbackFn(fbCtx, sanitizedReq)
		fbCancel()
		if fbErr == nil && strings.TrimSpace(reply) != "" {
			res.OK = true
			res.Content = strings.TrimSpace(reply)
			res.Source = "router_fallback"
			res.EngineUsed = "router-light-api"
			res.ModelUsed = "router-default"
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		if fbErr != nil {
			res.FailoverTrail = append(res.FailoverTrail, "router-fallback:err("+summarizeSingleLine(fbErr.Error(), 48)+")")
			if lastErr == nil {
				lastErr = fbErr
			}
		}
	}

	if lastErr != nil {
		res.Error = summarizeSingleLine(lastErr.Error(), 180)
	} else if pureLocalOnly {
		res.Error = "本机暂无可用的纯本地模型引擎（Ollama / LM Studio）"
	} else {
		res.Error = "本机暂无可用 AI 引擎，且未配对路由器轻量 API"
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func classifyPoolRateLimitError(err error) (bool, string, string) {
	if err == nil {
		return false, "", ""
	}
	if isRL, code, msg := classifyCLIRateLimitError(err); isRL {
		return true, code, msg
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "http 429") || strings.Contains(lower, "status 429") || strings.Contains(lower, "too many requests") {
		return true, "rate_limit_exceeded", "上游触发 429 限流，已自动顺延切换其他引擎"
	}
	return false, "", ""
}

// parseGeminiStructuredOutput parses Gemini CLI `-o json` output and extracts response text & token usage.
func parseGeminiStructuredOutput(raw string) (string, ClaudeTokenUsage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ClaudeTokenUsage{}, nil
	}
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed, ClaudeTokenUsage{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(trimmed), &doc); err != nil {
		return trimmed, ClaudeTokenUsage{}, nil
	}
	if errObj, ok := doc["error"].(map[string]any); ok {
		if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return "", ClaudeTokenUsage{}, errors.New(strings.TrimSpace(msg))
		}
	}
	var usage ClaudeTokenUsage
	if stats, ok := doc["stats"].(map[string]any); ok {
		if models, ok := stats["models"].(map[string]any); ok {
			for _, mv := range models {
				if mm, ok := mv.(map[string]any); ok {
					if tok, ok := mm["tokens"].(map[string]any); ok {
						usage.InputTokens += toInt64Any(tok["prompt"])
						usage.OutputTokens += toInt64Any(tok["candidates"])
						usage.CacheReadInputTokens += toInt64Any(tok["cached"])
					}
				}
			}
		}
	}
	for _, key := range []string{"response", "result", "text", "content"} {
		if s, ok := doc[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), usage, nil
		}
	}
	return "", usage, nil
}

// parseCodexStructuredOutput parses Codex CLI `exec --json` JSONL events and extracts final message & usage.
func parseCodexStructuredOutput(raw string) (string, ClaudeTokenUsage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ClaudeTokenUsage{}, nil
	}
	var usage ClaudeTokenUsage
	var chunks []string
	sawJSON := false
	for _, line := range strings.Split(trimmed, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || !strings.HasPrefix(l, "{") {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			continue
		}
		sawJSON = true
		if typ, _ := ev["type"].(string); typ == "error" || typ == "turn.failed" {
			if msg := firstString(ev, "message", "error"); msg != "" {
				return "", usage, errors.New(msg)
			}
		}
		if u, ok := ev["usage"].(map[string]any); ok {
			usage.InputTokens += toInt64Any(u["input_tokens"])
			usage.CacheReadInputTokens += toInt64Any(u["cached_input_tokens"])
			usage.OutputTokens += toInt64Any(u["output_tokens"])
		}
		if item, ok := ev["item"].(map[string]any); ok {
			if itemType, _ := item["type"].(string); itemType == "agent_message" || itemType == "message" {
				if txt, ok := item["text"].(string); ok && strings.TrimSpace(txt) != "" {
					chunks = append(chunks, strings.TrimSpace(txt))
				}
			}
		}
		if msg, ok := ev["message"].(string); ok && strings.TrimSpace(msg) != "" {
			if typ, _ := ev["type"].(string); typ == "agent_message" || typ == "result" {
				chunks = append(chunks, strings.TrimSpace(msg))
			}
		}
	}
	if len(chunks) > 0 {
		return strings.Join(chunks, "\n"), usage, nil
	}
	if !sawJSON {
		return trimmed, usage, nil
	}
	return "", usage, nil
}

func toInt64Any(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case json.Number:
		if iv, err := n.Int64(); err == nil {
			return iv
		}
	}
	return 0
}

func isStructuredCLIFlagUnsupported(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, needle := range []string{
		"unknown option", "unrecognized option", "unknown flag", "unexpected argument",
		"invalid choice", "output-format", "--json", "-o",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func runHiddenCLIStdin(ctx context.Context, binPath string, args []string, stdinPrompt, workDir string) (string, error) {
	if strings.TrimSpace(binPath) == "" {
		return "", fmt.Errorf("CLI 路径为空")
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = os.TempDir()
	}
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(stdinPrompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			killProcessTree(cmd.Process.Pid)
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	outStr := strings.TrimSpace(string(stripUTF8BOM(stdout.Bytes())))
	errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("本地 CLI 推理超时")
		}
		if errStr != "" {
			return "", fmt.Errorf("%v: %s", err, summarizeSingleLine(errStr, 180))
		}
		if outStr != "" {
			return "", fmt.Errorf("%v: %s", err, summarizeSingleLine(outStr, 180))
		}
		return "", err
	}
	if outStr == "" && errStr != "" {
		return errStr, nil
	}
	return outStr, nil
}

func (p *LocalAIPool) defaultExecuteEngine(
	ctx context.Context,
	engine ComputeEngineInfo,
	tier string,
	msgs []ComputeChatMessage,
	prompt string,
) (string, string, ClaudeTokenUsage, error) {
	disableTools := localAIPoolDisableToolsFromContext(ctx)
	switch strings.ToLower(strings.TrimSpace(engine.ID)) {
	case "claude-cli":
		binPath := resolveEngineBinaryPath(engine)
		modelArg := ""
		if tier == LocalAITierFast {
			modelArg = "haiku"
		}
		// Use json output to capture usage cleanly
		args := []string{"-p", "--no-session-persistence", "--output-format", "json"}
		if disableTools {
			args = append(args, "--tools", "")
		}
		if modelArg != "" {
			args = append(args, "--model", modelArg)
		}
		raw, err := runHiddenCLIStdin(ctx, binPath, args, prompt, GetComputeGatewaySessionsDir())
		if err != nil {
			return "", modelArg, ClaudeTokenUsage{}, err
		}
		txt, _, usage, pErr := parseStructuredCLIOutput(raw, true)
		return txt, firstNonEmptyStr(modelArg, "claude-cli"), usage, pErr

	case "gemini-cli":
		binPath := resolveEngineBinaryPath(engine)
		args := []string{"-o", "json", "-p", "请根据标准输入内容直接给出回答。"}
		raw, err := runHiddenCLIStdin(ctx, binPath, args, prompt, os.TempDir())
		if err != nil && ctx.Err() == nil && isStructuredCLIFlagUnsupported(err) {
			raw, err = runHiddenCLIStdin(ctx, binPath, []string{"-p", "请根据标准输入内容直接给出回答。"}, prompt, os.TempDir())
		}
		if err != nil {
			return "", "gemini-cli", ClaudeTokenUsage{}, err
		}
		txt, usage, pErr := parseGeminiStructuredOutput(raw)
		return txt, "gemini-cli", usage, pErr

	case "codex-cli":
		binPath := resolveEngineBinaryPath(engine)
		args := []string{"exec", "--json", "--skip-git-repo-check", "-"}
		raw, err := runHiddenCLIStdin(ctx, binPath, args, prompt, os.TempDir())
		if err != nil && ctx.Err() == nil && isStructuredCLIFlagUnsupported(err) {
			raw, err = runHiddenCLIStdin(ctx, binPath, []string{"exec", "--skip-git-repo-check", "-"}, prompt, os.TempDir())
		}
		if err != nil {
			return "", "codex-cli", ClaudeTokenUsage{}, err
		}
		txt, usage, pErr := parseCodexStructuredOutput(raw)
		return txt, "codex-cli", usage, pErr

	case "codebuddy-cli":
		binPath := resolveEngineBinaryPath(engine)
		workDir := GetCodeBuddySandboxDir()
		args := buildCodeBuddyCLIGatewayArgs(false, engine.Model, disableTools)
		raw, err := runHiddenCLIStdin(ctx, binPath, args, prompt, workDir)
		if err != nil && ctx.Err() == nil && isCodeBuddyStructuredFlagError(err) {
			if disableTools {
				return "", firstNonEmptyStr(engine.Model, "codebuddy-cli"), ClaudeTokenUsage{}, fmt.Errorf("codebuddy-cli 在无工具隔离模式（disableTools=true）下不支持禁工具参数，安全护栏已拒绝降级执行（fail-closed）：%w", err)
			}
			raw, err = runHiddenCLIStdin(ctx, binPath, buildCodeBuddyCLIArgs(engine.Model), prompt, workDir)
		}
		if err != nil {
			return "", firstNonEmptyStr(engine.Model, "codebuddy-cli"), ClaudeTokenUsage{}, err
		}
		txt, _, usage, pErr := parseStructuredCLIOutput(raw, true)
		return txt, firstNonEmptyStr(engine.Model, "codebuddy-cli"), usage, pErr

	case "ollama":
		txt, err := runOllamaChat(ctx, engine.CommandPath, engine.Model, msgs, p.httpClient)
		return txt, engine.Model, ClaudeTokenUsage{}, err

	case "lm-studio":
		txt, err := runLMStudioChat(ctx, engine.CommandPath, engine.Model, msgs, p.httpClient)
		return txt, engine.Model, ClaudeTokenUsage{}, err

	default:
		if engine.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(engine.ID), "custom-") {
			txt, usage, err := runCustomOpenAIChat(ctx, engine.CommandPath, engine.APIKey, engine.Model, msgs, p.httpClient)
			return txt, engine.Model, usage, err
		}
		return "", "", ClaudeTokenUsage{}, fmt.Errorf("不支持的引擎 %s", engine.ID)
	}
}

func (p *LocalAIPool) defaultRouterFallback(ctx context.Context, req LocalAIPoolRequest) (string, error) {
	if p.routerEndpointFn == nil {
		return "", fmt.Errorf("未配对路由器")
	}
	baseURL, creds, err := p.routerEndpointFn()
	if err != nil {
		return "", err
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" && len(req.Messages) > 0 {
		prompt = req.Messages[len(req.Messages)-1].Content
	}
	if strings.TrimSpace(req.SystemPrompt) != "" {
		prompt = req.SystemPrompt + "\n\n" + prompt
	}
	payload := map[string]any{
		"message": prompt,
		"stream":  false,
	}
	bodyBytes, _ := json.Marshal(payload)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+RouterExtAIChatPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.McpToken))
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("路由器轻量 API HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 120))
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return strings.TrimSpace(string(raw)), nil
	}
	inner := nestedPayload(parsed)
	for _, key := range []string{"reply", "content", "message", "answer", "text"} {
		if s, ok := inner[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), nil
		}
		if s, ok := parsed[key].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s), nil
		}
	}
	return "", fmt.Errorf("路由器轻量 API 返回空内容")
}
