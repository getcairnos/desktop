package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	CapabilitySSEv1          = "sse.v1"
	CapabilityGuardianStats  = "guardian.stats.v1"
	CapabilityAIDLPv1        = "ai_dlp.v1"
	PluginIDNativeAIDLP      = "native-ai-dlp"
	defaultHandshakeInterval = 5 * time.Minute
	defaultHandshakeTimeout  = 4 * time.Second
)

// LicenseSummary describes the router's license tier reported by /api/client/handshake.
type LicenseSummary struct {
	Tier      string `json:"tier,omitempty"`
	Status    string `json:"status,omitempty"`
	Active    bool   `json:"active,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// InstalledPluginSummary describes a plugin installed on the router.
type InstalledPluginSummary struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Status  string `json:"status,omitempty"`
}

// ClientFeatureFlags lists dynamic desktop helper capabilities toggled by router handshake.
type ClientFeatureFlags struct {
	GuardianStats bool `json:"guardian_stats"`
	SSEEvents     bool `json:"sse_events"`
	AIDLPStatus   bool `json:"ai_dlp_status"`
}

// ClientHandshakeSnapshot captures the result of GET /api/client/handshake (or legacy fallback).
type ClientHandshakeSnapshot struct {
	Supported        bool                     `json:"supported"`
	LegacyFallback   bool                     `json:"legacy_fallback,omitempty"`
	Reachable        bool                     `json:"reachable"`
	Product          string                   `json:"product,omitempty"`
	FirmwareVersion  string                   `json:"firmware_version,omitempty"`
	APICapabilities  []string                 `json:"api_capabilities,omitempty"`
	License          LicenseSummary           `json:"license,omitempty"`
	InstalledPlugins []InstalledPluginSummary `json:"installed_plugins,omitempty"`
	Features         ClientFeatureFlags       `json:"features"`
	CheckedAt        string                   `json:"checked_at,omitempty"`
	Error            string                   `json:"error,omitempty"`
}

// HasCapability checks whether the router advertised a capability (case-insensitive).
func (s ClientHandshakeSnapshot) HasCapability(capName string) bool {
	want := strings.ToLower(strings.TrimSpace(capName))
	if want == "" {
		return false
	}
	for _, c := range s.APICapabilities {
		if strings.ToLower(strings.TrimSpace(c)) == want {
			return true
		}
	}
	return false
}

// HasActivePlugin reports whether the given plugin ID is installed and enabled/running.
func (s ClientHandshakeSnapshot) HasActivePlugin(pluginID string) bool {
	want := strings.ToLower(strings.TrimSpace(pluginID))
	if want == "" {
		return false
	}
	for _, p := range s.InstalledPlugins {
		if strings.ToLower(strings.TrimSpace(p.ID)) != want {
			continue
		}
		if p.Running || p.Enabled {
			return true
		}
		st := strings.ToLower(strings.TrimSpace(p.Status))
		if st == "running" || st == "active" || st == "enabled" {
			return true
		}
	}
	return false
}

// GuardianStatsSnapshot captures the lightweight protection streak summary from GET /api/guardian/stats.
type GuardianStatsSnapshot struct {
	Supported      bool   `json:"supported"`
	Available      bool   `json:"available"`
	StreakDays     int64  `json:"streak_days"`
	BlockedCount   int64  `json:"blocked_count"`
	TodayBlocked   int64  `json:"today_blocked,omitempty"`
	FailoverCount  int64  `json:"failover_count,omitempty"`
	SummaryText    string `json:"summary_text,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	LastFetchedAt  string `json:"last_fetched_at,omitempty"`
}

// ComputeClientFeatureFlags derives dynamic feature flags from a handshake snapshot.
func ComputeClientFeatureFlags(s ClientHandshakeSnapshot) ClientFeatureFlags {
	if !s.Supported {
		return ClientFeatureFlags{}
	}
	sseOn := s.HasCapability(CapabilitySSEv1)
	guardianOn := s.HasCapability(CapabilityGuardianStats) || s.HasCapability("guardian.stats") || len(s.APICapabilities) == 0
	aiDlpOn := s.HasActivePlugin(PluginIDNativeAIDLP) || s.HasCapability(CapabilityAIDLPv1) || s.HasCapability("dlp.v1")
	return ClientFeatureFlags{
		GuardianStats: guardianOn,
		SSEEvents:     sseOn,
		AIDLPStatus:   aiDlpOn,
	}
}

// FormatGuardianSummary builds a concise ADR-034 compliant status summary string.
func FormatGuardianSummary(g GuardianStatsSnapshot) string {
	if !g.Available {
		return ""
	}
	parts := make([]string, 0, 3)
	if g.StreakDays > 0 {
		parts = append(parts, fmt.Sprintf("连续护航 %d 天", g.StreakDays))
	}
	if g.BlockedCount > 0 {
		parts = append(parts, fmt.Sprintf("累计拦截 %d 次", g.BlockedCount))
	} else if g.TodayBlocked > 0 {
		parts = append(parts, fmt.Sprintf("今日拦截 %d 次", g.TodayBlocked))
	}
	if g.FailoverCount > 0 {
		parts = append(parts, fmt.Sprintf("自动自愈 %d 次", g.FailoverCount))
	}
	if len(parts) == 0 {
		return "安全守护运行中"
	}
	return strings.Join(parts, " · ")
}

func parseCapabilitiesField(raw any) []string {
	if raw == nil {
		return nil
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	add := func(v string) {
		s := strings.TrimSpace(v)
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if _, dup := seen[low]; dup {
			return
		}
		seen[low] = struct{}{}
		out = append(out, s)
	}
	switch t := raw.(type) {
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	case []string:
		for _, s := range t {
			add(s)
		}
	case map[string]any:
		for k, v := range t {
			switch bv := v.(type) {
			case bool:
				if bv {
					add(k)
				}
			case string:
				if strings.TrimSpace(bv) != "" && strings.ToLower(strings.TrimSpace(bv)) != "false" {
					add(k)
				}
			case float64:
				if bv > 0 {
					add(k)
				}
			}
		}
	}
	return out
}

func parseInstalledPluginsField(raw any) []InstalledPluginSummary {
	if raw == nil {
		return nil
	}
	out := make([]InstalledPluginSummary, 0)
	seen := make(map[string]struct{})
	appendUnique := func(item InstalledPluginSummary) {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			return
		}
		low := strings.ToLower(id)
		if _, dup := seen[low]; dup {
			return
		}
		seen[low] = struct{}{}
		item.ID = id
		out = append(out, item)
	}
	switch t := raw.(type) {
	case []any:
		for _, el := range t {
			switch v := el.(type) {
			case string:
				appendUnique(InstalledPluginSummary{ID: v, Enabled: true, Running: true, Status: "running"})
			case map[string]any:
				id := firstString(v, "id", "plugin_id", "name")
				if id == "" {
					continue
				}
				status := strings.ToLower(strings.TrimSpace(firstString(v, "status", "state")))
				enabled, hasEnabled := mapBool(v, "enabled")
				running, hasRunning := mapBool(v, "running", "active")
				if !hasEnabled && !hasRunning {
					if status == "" || status == "running" || status == "active" || status == "enabled" {
						enabled = true
						running = status != "stopped" && status != "disabled"
					}
				}
				appendUnique(InstalledPluginSummary{
					ID:      id,
					Version: firstString(v, "version"),
					Enabled: enabled || running,
					Running: running,
					Status:  status,
				})
			}
		}
	case map[string]any:
		for id, el := range t {
			switch v := el.(type) {
			case bool:
				appendUnique(InstalledPluginSummary{ID: id, Enabled: v, Running: v})
			case map[string]any:
				status := strings.ToLower(strings.TrimSpace(firstString(v, "status", "state")))
				enabled, _ := mapBool(v, "enabled")
				running, _ := mapBool(v, "running", "active")
				appendUnique(InstalledPluginSummary{
					ID:      id,
					Version: firstString(v, "version"),
					Enabled: enabled || running,
					Running: running,
					Status:  status,
				})
			}
		}
	}
	return out
}

func parseLicenseSummary(root, inner map[string]any) LicenseSummary {
	var licMap map[string]any
	if m, ok := inner["license"].(map[string]any); ok {
		licMap = m
	} else if m, ok := root["license"].(map[string]any); ok {
		licMap = m
	}
	out := LicenseSummary{}
	if licMap != nil {
		out.Tier = strings.TrimSpace(firstString(licMap, "tier", "plan", "edition"))
		out.Status = strings.TrimSpace(firstString(licMap, "status", "state"))
		out.ExpiresAt = strings.TrimSpace(firstString(licMap, "expires_at"))
		if b, ok := mapBool(licMap, "active", "valid"); ok {
			out.Active = b
		} else {
			st := strings.ToLower(out.Status)
			out.Active = st == "active" || st == "valid" || st == "trial" || out.Tier != ""
		}
		return out
	}
	if tier := strings.TrimSpace(firstString(inner, "license_tier")); tier != "" {
		out.Tier = tier
		out.Active = true
	} else if tier := strings.TrimSpace(firstString(root, "license_tier")); tier != "" {
		out.Tier = tier
		out.Active = true
	}
	return out
}

// ParseClientHandshakePayload parses JSON from GET /api/client/handshake into a normalized snapshot.
func ParseClientHandshakePayload(parsed map[string]any) ClientHandshakeSnapshot {
	inner := nestedPayload(parsed)
	if inner == nil {
		inner = parsed
	}
	snap := ClientHandshakeSnapshot{
		Supported:       true,
		Reachable:       true,
		Product:         firstString(inner, "product", "brand"),
		FirmwareVersion: firstString(inner, "firmware_version", "version", "router_version"),
		License:         parseLicenseSummary(parsed, inner),
		CheckedAt:       time.Now().Format(time.RFC3339),
	}
	if snap.Product == "" {
		snap.Product = firstString(parsed, "product", "brand")
	}
	if snap.FirmwareVersion == "" {
		snap.FirmwareVersion = firstString(parsed, "firmware_version", "version", "router_version")
	}

	if caps := parseCapabilitiesField(inner["api_capabilities"]); len(caps) > 0 {
		snap.APICapabilities = caps
	} else if caps := parseCapabilitiesField(parsed["api_capabilities"]); len(caps) > 0 {
		snap.APICapabilities = caps
	} else if caps := parseCapabilitiesField(inner["capabilities"]); len(caps) > 0 {
		snap.APICapabilities = caps
	}

	if plugs := parseInstalledPluginsField(inner["installed_plugins"]); len(plugs) > 0 {
		snap.InstalledPlugins = plugs
	} else if plugs := parseInstalledPluginsField(parsed["installed_plugins"]); len(plugs) > 0 {
		snap.InstalledPlugins = plugs
	} else if plugs := parseInstalledPluginsField(inner["plugins"]); len(plugs) > 0 {
		snap.InstalledPlugins = plugs
	}

	snap.Features = ComputeClientFeatureFlags(snap)
	return snap
}

// ParseGuardianStatsPayload parses JSON from GET /api/guardian/stats into a normalized snapshot.
func ParseGuardianStatsPayload(parsed map[string]any) GuardianStatsSnapshot {
	inner := nestedPayload(parsed)
	if inner == nil {
		inner = parsed
	}
	out := GuardianStatsSnapshot{
		Supported:     true,
		Available:     true,
		UpdatedAt:     firstString(inner, "updated_at", "ts", "generated_at"),
		LastFetchedAt: time.Now().Format(time.RFC3339),
	}
	if v, ok := mapInt64(inner, "streak_days", "consecutive_days", "guard_days", "days"); ok && v >= 0 {
		out.StreakDays = v
	}
	if v, ok := mapInt64(inner, "blocked_count", "intercepted_count", "total_blocked", "leaks_blocked"); ok && v >= 0 {
		out.BlockedCount = v
	}
	if v, ok := mapInt64(inner, "today_blocked", "blocked_today"); ok && v >= 0 {
		out.TodayBlocked = v
	}
	if v, ok := mapInt64(inner, "failover_count", "self_heal_count", "auto_failovers"); ok && v >= 0 {
		out.FailoverCount = v
	}
	out.SummaryText = FormatGuardianSummary(out)
	return out
}

// ProbeClientHandshake calls GET /api/client/handshake first and smoothly falls back to legacy
// /api/ext/ping -> /api/health probes when talking to older router firmware (404/405).
func ProbeClientHandshake(ctx context.Context, client *RouterClient, token string) (ClientHandshakeSnapshot, error) {
	if client == nil {
		return ClientHandshakeSnapshot{}, fmt.Errorf("router client is nil")
	}
	fullURL := client.baseURL() + "/api/client/handshake"
	headers := map[string]string{
		"X-Cairn-Client": "desktop",
	}
	parsed, _, status, err := client.doJSONWithHeaders(ctx, http.MethodGet, fullURL, token, nil, headers, defaultHandshakeTimeout)
	if err == nil {
		return ParseClientHandshakePayload(parsed), nil
	}

	// Legacy firmware compatibility: 404/405/501 gracefully falls back to existing reachability probes.
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		snap := ClientHandshakeSnapshot{
			Supported:      false,
			LegacyFallback: true,
			CheckedAt:      time.Now().Format(time.RFC3339),
		}
		httpCli := client.HTTP
		if httpCli == nil {
			httpCli = newRouterProbeHTTPClient(defaultRouterProbeTimeout)
		}
		pStatus, _, pErr := probeSingleRouterEndpoint(ctx, httpCli, client.baseURL(), token, "/api/ext/ping")
		if pErr == nil && pStatus >= 200 && pStatus < 300 {
			snap.Reachable = true
			return snap, nil
		}
		if pErr == nil && (pStatus == http.StatusNotFound || pStatus == http.StatusMethodNotAllowed) {
			hStatus, _, hErr := probeSingleRouterEndpoint(ctx, httpCli, client.baseURL(), token, "/api/health")
			if hErr == nil && hStatus >= 200 && hStatus < 300 {
				snap.Reachable = true
				return snap, nil
			}
		}
		snap.Error = "旧版固件握手不可用，已降级兼容模式"
		return snap, nil
	}

	return ClientHandshakeSnapshot{
		Supported: false,
		Reachable: false,
		CheckedAt: time.Now().Format(time.RFC3339),
		Error:     err.Error(),
	}, err
}

// FetchGuardianStats queries GET /api/guardian/stats; 404/405 returns Available=false cleanly without error.
func FetchGuardianStats(ctx context.Context, client *RouterClient, token string) (GuardianStatsSnapshot, error) {
	if client == nil {
		return GuardianStatsSnapshot{}, fmt.Errorf("router client is nil")
	}
	fullURL := client.baseURL() + "/api/guardian/stats"
	headers := map[string]string{
		"X-Cairn-Client": "desktop",
	}
	parsed, _, status, err := client.doJSONWithHeaders(ctx, http.MethodGet, fullURL, token, nil, headers, defaultHandshakeTimeout)
	if err != nil {
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
			return GuardianStatsSnapshot{
				Supported:     false,
				Available:     false,
				LastFetchedAt: time.Now().Format(time.RFC3339),
			}, nil
		}
		return GuardianStatsSnapshot{
			Supported:     false,
			Available:     false,
			LastFetchedAt: time.Now().Format(time.RFC3339),
		}, err
	}
	return ParseGuardianStatsPayload(parsed), nil
}

// HandshakeManager maintains periodic capability handshake and guardian stats state for the active router.
type HandshakeManager struct {
	lifecycleMu         sync.Mutex
	mu                  sync.RWMutex
	creds               PairingCache
	clientOverride      *RouterClient
	activeEntryResolver func() string
	onUpdated           func(ClientHandshakeSnapshot, GuardianStatsSnapshot)
	interval            time.Duration
	handshake           ClientHandshakeSnapshot
	guardian            GuardianStatsSnapshot
	running             bool
	cancel              context.CancelFunc
	refreshCh           chan struct{}
	wg                  sync.WaitGroup
}

func NewHandshakeManager(onUpdated func(ClientHandshakeSnapshot, GuardianStatsSnapshot)) *HandshakeManager {
	return &HandshakeManager{
		onUpdated: onUpdated,
		interval:  defaultHandshakeInterval,
		refreshCh: make(chan struct{}, 1),
	}
}

func (m *HandshakeManager) SetActiveEntryResolver(fn func() string) {
	m.mu.Lock()
	m.activeEntryResolver = fn
	m.mu.Unlock()
}

func (m *HandshakeManager) Start(creds PairingCache, clientOverride *RouterClient) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
	if strings.TrimSpace(creds.McpToken) == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.mu.Lock()
	m.creds = creds
	m.clientOverride = clientOverride
	m.cancel = cancel
	m.running = true
	m.handshake = ClientHandshakeSnapshot{}
	m.guardian = GuardianStatsSnapshot{}
	m.mu.Unlock()

	m.wg.Add(1)
	go m.loop(ctx)
}

func (m *HandshakeManager) Stop() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
}

func (m *HandshakeManager) stopLocked() {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.running = false
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func (m *HandshakeManager) TriggerRefresh() {
	select {
	case m.refreshCh <- struct{}{}:
	default:
	}
}

func (m *HandshakeManager) Snapshot() (ClientHandshakeSnapshot, GuardianStatsSnapshot) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	h := m.handshake
	if len(m.handshake.APICapabilities) > 0 {
		h.APICapabilities = append([]string(nil), m.handshake.APICapabilities...)
	}
	if len(m.handshake.InstalledPlugins) > 0 {
		h.InstalledPlugins = append([]InstalledPluginSummary(nil), m.handshake.InstalledPlugins...)
	}
	return h, m.guardian
}

func (m *HandshakeManager) resolveClient(creds PairingCache) *RouterClient {
	m.mu.RLock()
	ovr := m.clientOverride
	resolver := m.activeEntryResolver
	m.mu.RUnlock()
	if ovr != nil {
		return ovr
	}
	rc := NewRouterClientForCreds(creds)
	if resolver != nil {
		if entry := strings.TrimRight(strings.TrimSpace(resolver()), "/"); entry != "" {
			rc.BaseURL = entry
		}
	}
	return rc
}

func (m *HandshakeManager) loop(ctx context.Context) {
	defer m.wg.Done()
	m.syncOnce(ctx)
	interval := m.interval
	if interval <= 0 {
		interval = defaultHandshakeInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-m.refreshCh:
			m.syncOnce(ctx)
		case <-ticker.C:
			m.syncOnce(ctx)
		}
	}
}

func (m *HandshakeManager) syncOnce(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	m.mu.RLock()
	creds := m.creds
	onUpdated := m.onUpdated
	m.mu.RUnlock()

	if strings.TrimSpace(creds.McpToken) == "" {
		return
	}
	rc := m.resolveClient(creds)
	hs, _ := ProbeClientHandshake(ctx, rc, creds.McpToken)

	var gs GuardianStatsSnapshot
	if hs.Features.GuardianStats {
		fetched, err := FetchGuardianStats(ctx, rc, creds.McpToken)
		if err == nil {
			gs = fetched
		}
	}

	m.mu.Lock()
	m.handshake = hs
	m.guardian = gs
	m.mu.Unlock()

	if onUpdated != nil && ctx.Err() == nil {
		onUpdated(hs, gs)
	}
}

// UnmarshalJSON helper to keep json import used even in minimal builds.
var _ = json.Unmarshal
var _ = io.Discard
