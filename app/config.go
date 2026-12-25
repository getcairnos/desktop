package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	AppVersion        = "1.14.9"
	AppNameCN         = "AI 电脑助手"
	PanelWindowTitle  = "成蹊 CairnOS · AI 电脑助手"
	AppNameEN         = "CairnHelper"
	DefaultRouterIP   = "192.168.101.1"
	DefaultRouterPort = 80
	DefaultMcpPath    = "/mcp"
	DefaultServerName = "cairn"
	DefaultPollSec    = 25
	DefaultPairSec    = 180
)

// AppBuildTag can be injected at compile time via:
//   -ldflags "-X main.AppBuildTag=20261215-2330"
var AppBuildTag = "dev"

// FormatAppVersionDisplay returns a human-friendly version label such as "v1.1.1 (1215-2330)".
func FormatAppVersionDisplay() string {
	tag := strings.TrimSpace(AppBuildTag)
	if tag == "" {
		return "v" + AppVersion
	}
	// Shorten yyyyMMdd-HHmm (13 chars) -> MMdd-HHmm for compact UI display.
	if len(tag) == 13 && tag[8] == '-' {
		allDigits := true
		for i, ch := range tag {
			if i == 8 {
				continue
			}
			if ch < '0' || ch > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			tag = tag[4:]
		}
	}
	return fmt.Sprintf("v%s (%s)", AppVersion, tag)
}

// PairingCache mirrors %LOCALAPPDATA%\Cairn\pairing.json for compatibility with the PowerShell helper.
type PairingCache struct {
	RouterIP   string `json:"router_ip"`
	RouterPort int    `json:"router_port"`
	McpToken   string `json:"mcp_token"`
	McpURL     string `json:"mcp_url"`
	BusURL     string `json:"bus_url"`
	PairedAt   string `json:"paired_at"`
	Role       string `json:"role,omitempty"`
	CanWrite   *bool  `json:"can_write,omitempty"`
	ExpiresAt  string `json:"expires_at,omitempty"`
}

// EffectiveCanWrite returns whether this paired credential has write permission on the router.
// When the router does not emit role/can_write (legacy compatibility), it defaults to true.
func (c PairingCache) EffectiveCanWrite() bool {
	if c.CanWrite != nil {
		return *c.CanWrite
	}
	if strings.EqualFold(strings.TrimSpace(c.Role), "member") {
		return false
	}
	return true
}

// EffectiveRole returns the normalized role ("admin" or "member") for this paired credential.
func (c PairingCache) EffectiveRole() string {
	if !c.EffectiveCanWrite() {
		return "member"
	}
	r := strings.ToLower(strings.TrimSpace(c.Role))
	if r == "member" {
		return "member"
	}
	return "admin"
}

const (
	DefaultPreferredComputeEngine = "auto"
	DefaultComputeGatewayPort     = 18787
	DefaultRoamingLocalProxyPort  = 18080
	ComputeShareScopeSelfOnly     = "self_only"
	ComputeShareScopeTeamShared   = "team_shared"
)

func NormalizeComputeShareScope(raw string, legacyAuthorized bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ComputeShareScopeSelfOnly, "self", "private", "personal":
		return ComputeShareScopeSelfOnly
	case ComputeShareScopeTeamShared, "team", "shared", "lan":
		return ComputeShareScopeTeamShared
	default:
		if legacyAuthorized {
			return ComputeShareScopeTeamShared
		}
		return ComputeShareScopeSelfOnly
	}
}

func NormalizeComputeGatewayPort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultComputeGatewayPort
	}
	return port
}

func NormalizeComputeGatewayMaxConcurrent(n int) int {
	if n <= 0 {
		return 2
	}
	if n > 8 {
		return 8
	}
	return n
}

func NormalizeRoamingLocalProxyPort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultRoamingLocalProxyPort
	}
	return port
}

func GenerateComputeGatewayToken() string {
	var buf [24]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("sk-cairn-%d", time.Now().UnixNano())
	}
	return "sk-cairn-" + hex.EncodeToString(buf[:])
}

func NormalizePreferredComputeEngine(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "cairn-auto":
		return DefaultPreferredComputeEngine
	case "claude-cli", "claude":
		return "claude-cli"
	case "codex-cli", "codex":
		return "codex-cli"
	case "gemini-cli", "gemini":
		return "gemini-cli"
	case "codebuddy-cli", "codebuddy", "codebuddy-auto", "cbc":
		return "codebuddy-cli"
	case "ollama":
		return "ollama"
	case "lm-studio", "lmstudio":
		return "lm-studio"
	default:
		low := strings.ToLower(strings.TrimSpace(raw))
		if strings.HasPrefix(low, "custom-") && len(low) > len("custom-") && len(low) <= 48 {
			return low
		}
		return DefaultPreferredComputeEngine
	}
}

// CustomLocalAIEndpoint represents a user-configured local OpenAI-compatible HTTP endpoint
// (e.g. vLLM, llama.cpp server, LocalAI, One-API, custom gateway). Always accessed with Proxy: nil.
type CustomLocalAIEndpoint struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key,omitempty"`
	Model   string `json:"model,omitempty"`
	Tier    string `json:"tier,omitempty"` // "fast" | "strong"
	Enabled bool   `json:"enabled"`
}

// CustomLocalAIEndpointSummary is the sanitized UI view (masks APIKey).
type CustomLocalAIEndpointSummary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	BaseURL      string `json:"base_url"`
	HasAPIKey    bool   `json:"has_api_key"`
	APIKeyMasked string `json:"api_key_masked,omitempty"`
	Model        string `json:"model,omitempty"`
	Tier         string `json:"tier"`
	Enabled      bool   `json:"enabled"`
}

func NormalizeCustomAIEndpointTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "strong", "heavy", "pro":
		return "strong"
	default:
		return "fast"
	}
}

var nonCustomEndpointIDChars = regexp.MustCompile(`[^a-z0-9-]`)

func isAllowedLocalOrPrivateHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan") {
		return true
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return true
	}
	// Allow CGNAT 100.64.0.0/10 (Tailscale / EasyTier mesh LAN)
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return true
	}
	return false
}

func NormalizeCustomLocalAIEndpoint(ep CustomLocalAIEndpoint) (CustomLocalAIEndpoint, bool) {
	base := strings.TrimRight(strings.TrimSpace(ep.BaseURL), "/")
	if base == "" {
		return CustomLocalAIEndpoint{}, false
	}
	u, err := url.Parse(base)
	if err != nil {
		return CustomLocalAIEndpoint{}, false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return CustomLocalAIEndpoint{}, false
	}
	if u.User != nil {
		return CustomLocalAIEndpoint{}, false
	}
	host := strings.TrimSpace(u.Hostname())
	if !isAllowedLocalOrPrivateHost(host) {
		return CustomLocalAIEndpoint{}, false
	}
	name := strings.TrimSpace(ep.Name)
	if name == "" {
		name = "自定义本地 API"
	}
	id := strings.ToLower(strings.TrimSpace(ep.ID))
	id = strings.TrimPrefix(id, "custom-")
	id = nonCustomEndpointIDChars.ReplaceAllString(id, "-")
	id = strings.Trim(id, "-")
	if id == "" {
		slug := nonCustomEndpointIDChars.ReplaceAllString(strings.ToLower(name), "-")
		slug = strings.Trim(slug, "-")
		if slug == "" {
			slug = fmt.Sprintf("ep-%d", time.Now().UnixNano()%100000)
		}
		id = slug
	}
	if len(id) > 32 {
		id = strings.Trim(id[:32], "-")
	}
	return CustomLocalAIEndpoint{
		ID:      id,
		Name:    name,
		BaseURL: base,
		APIKey:  strings.TrimSpace(ep.APIKey),
		Model:   strings.TrimSpace(ep.Model),
		Tier:    NormalizeCustomAIEndpointTier(ep.Tier),
		Enabled: ep.Enabled,
	}, true
}

func NormalizeCustomLocalAIEndpoints(list []CustomLocalAIEndpoint) []CustomLocalAIEndpoint {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(list))
	out := make([]CustomLocalAIEndpoint, 0, len(list))
	for _, ep := range list {
		norm, ok := NormalizeCustomLocalAIEndpoint(ep)
		if !ok {
			continue
		}
		if seen[norm.ID] {
			continue
		}
		seen[norm.ID] = true
		out = append(out, norm)
		if len(out) >= 16 {
			break
		}
	}
	return out
}

func SummarizeCustomLocalAIEndpoints(list []CustomLocalAIEndpoint) []CustomLocalAIEndpointSummary {
	out := make([]CustomLocalAIEndpointSummary, 0, len(list))
	for _, ep := range list {
		sum := CustomLocalAIEndpointSummary{
			ID:        ep.ID,
			Name:      ep.Name,
			BaseURL:   ep.BaseURL,
			HasAPIKey: strings.TrimSpace(ep.APIKey) != "",
			Model:     ep.Model,
			Tier:      NormalizeCustomAIEndpointTier(ep.Tier),
			Enabled:   ep.Enabled,
		}
		if sum.HasAPIKey {
			sum.APIKeyMasked = FormatMaskedToken(ep.APIKey)
		}
		out = append(out, sum)
	}
	return out
}

// SavedRouterProfile persists a paired Cairn router entry for quick multi-router switching
// and simultaneous multi-router compute gateway sharing.
type SavedRouterProfile struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	RouterIP     string `json:"router_ip"`
	RouterPort   int    `json:"router_port"`
	McpToken     string `json:"mcp_token"`
	GatewayToken string `json:"gateway_token,omitempty"`
	McpURL       string `json:"mcp_url,omitempty"`
	BusURL       string `json:"bus_url,omitempty"`
	PairedAt     string `json:"paired_at,omitempty"`
	LastUsedAt   string `json:"last_used_at,omitempty"`
	Role         string `json:"role,omitempty"`
	CanWrite     *bool  `json:"can_write,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
}

// SavedRouterSummary is the sanitized UI view of SavedRouterProfile (never exposes McpToken).
type SavedRouterSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	RouterIP   string `json:"router_ip"`
	RouterPort int    `json:"router_port"`
	RouterURL  string `json:"router_url"`
	PairedAt   string `json:"paired_at,omitempty"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	Role       string `json:"role,omitempty"`
	CanWrite   bool   `json:"can_write"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	Active     bool   `json:"active"`
}

func SavedRouterID(ip string, port int) string {
	cleanIP := strings.TrimSpace(ip)
	if cleanIP == "" {
		cleanIP = DefaultRouterIP
	}
	if port <= 0 {
		port = DefaultRouterPort
	}
	return fmt.Sprintf("%s:%d", cleanIP, port)
}

func NormalizeSavedRouterProfile(r SavedRouterProfile) (SavedRouterProfile, bool) {
	ip := strings.TrimSpace(r.RouterIP)
	tok := strings.TrimSpace(r.McpToken)
	if ip == "" || tok == "" {
		return SavedRouterProfile{}, false
	}
	port := r.RouterPort
	if port <= 0 || port > 65535 {
		port = DefaultRouterPort
	}
	id := SavedRouterID(ip, port)
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = fmt.Sprintf("成蹊 CairnOS (%s)", ip)
	}
	mcpURL := strings.TrimSpace(r.McpURL)
	if mcpURL == "" {
		mcpURL = McpEndpointURL(ip, port, DefaultMcpPath)
	}
	busURL := strings.TrimSpace(r.BusURL)
	if busURL == "" {
		busURL = BusEndpointURL(ip, port)
	}
	var cwCopy *bool
	if r.CanWrite != nil {
		v := *r.CanWrite
		cwCopy = &v
	}
	return SavedRouterProfile{
		ID:           id,
		Name:         name,
		RouterIP:     ip,
		RouterPort:   port,
		McpToken:     tok,
		GatewayToken: strings.TrimSpace(r.GatewayToken),
		McpURL:       mcpURL,
		BusURL:       busURL,
		PairedAt:     strings.TrimSpace(r.PairedAt),
		LastUsedAt:   strings.TrimSpace(r.LastUsedAt),
		Role:         strings.ToLower(strings.TrimSpace(r.Role)),
		CanWrite:     cwCopy,
		ExpiresAt:    strings.TrimSpace(r.ExpiresAt),
	}, true
}

func UpsertSavedRouter(list []SavedRouterProfile, item SavedRouterProfile) []SavedRouterProfile {
	norm, ok := NormalizeSavedRouterProfile(item)
	if !ok {
		return list
	}
	if norm.LastUsedAt == "" {
		norm.LastUsedAt = time.Now().Format(time.RFC3339)
	}
	out := make([]SavedRouterProfile, 0, len(list)+1)
	replaced := false
	for _, existing := range list {
		exNorm, exOK := NormalizeSavedRouterProfile(existing)
		if !exOK {
			continue
		}
		if strings.EqualFold(exNorm.ID, norm.ID) {
			if norm.PairedAt == "" {
				norm.PairedAt = exNorm.PairedAt
			}
			if norm.Role == "" {
				norm.Role = exNorm.Role
			}
			if norm.CanWrite == nil && exNorm.CanWrite != nil {
				v := *exNorm.CanWrite
				norm.CanWrite = &v
			}
			if norm.GatewayToken == "" {
				norm.GatewayToken = exNorm.GatewayToken
			}
			if norm.GatewayToken == "" {
				norm.GatewayToken = GenerateComputeGatewayToken()
			}
			// Preserve custom name if caller passed default generated name
			defaultName := fmt.Sprintf("成蹊 CairnOS (%s)", norm.RouterIP)
			legacyDefaultName := fmt.Sprintf("成蹊路由器 (%s)", norm.RouterIP)
			if exNorm.Name != "" && exNorm.Name != defaultName && exNorm.Name != legacyDefaultName && (norm.Name == defaultName || norm.Name == legacyDefaultName) {
				norm.Name = exNorm.Name
			}
			out = append(out, norm)
			replaced = true
		} else {
			if exNorm.GatewayToken == "" {
				exNorm.GatewayToken = GenerateComputeGatewayToken()
			}
			out = append(out, exNorm)
		}
	}
	if !replaced {
		if norm.GatewayToken == "" {
			norm.GatewayToken = GenerateComputeGatewayToken()
		}
		out = append(out, norm)
	}
	return out
}

// HelperSettings persists local user preferences (such as manual target region override, DND,
// white-box compute co-processor authorization, and pre-flight account guard)
// separately from router pairing credentials so re-pairing never resets user choices.
type HelperSettings struct {
	TargetRegion               string               `json:"target_region"`
	MuteNotifications          bool                 `json:"mute_notifications"`
	ComputeShareAuthorized     bool                 `json:"compute_share_authorized"`
	ComputeShareUserToggled    bool                 `json:"compute_share_user_toggled,omitempty"`
	ComputeShareScope          string               `json:"compute_share_scope,omitempty"`
	PreferredComputeEngine     string               `json:"preferred_compute_engine"`
	ComputeGatewayEnabled       bool                 `json:"compute_gateway_enabled"`
	ComputeGatewayPort          int                  `json:"compute_gateway_port"`
	ComputeGatewayToken         string               `json:"compute_gateway_token,omitempty"`
	ComputeGatewayDisableTools  bool                 `json:"compute_gateway_disable_tools"`
	ComputeGatewaySessionCache  bool                 `json:"compute_gateway_session_cache"`
	ComputeGatewayKeepAwake     bool                 `json:"compute_gateway_keep_awake"`
	ComputeGatewayMaxConcurrent int                     `json:"compute_gateway_max_concurrent,omitempty"`
	CustomAIEndpoints           []CustomLocalAIEndpoint `json:"custom_ai_endpoints,omitempty"`
	PreflightGuardEnabled       bool                    `json:"preflight_guard_enabled"`
	ProcessTelemetryEnabled    bool                 `json:"process_telemetry_enabled"`
	TelemetryOptIn             bool                 `json:"telemetry_opt_in"`
	AutoPurityPatrolEnabled    bool                 `json:"auto_purity_patrol_enabled"`
	RoamingAutoTunnelEnabled   bool                 `json:"roaming_auto_tunnel_enabled"`
	RoamingTunMode             bool                 `json:"roaming_tun_mode"`
	RoamingLocalProxyPort      int                  `json:"roaming_local_proxy_port"`
	LocalAIFacadePort          int                  `json:"local_ai_facade_port,omitempty"`
	RoamingSplitMode           string               `json:"roaming_split_mode,omitempty"`
	RoamingFailClosedEnabled   bool                 `json:"roaming_fail_closed_enabled"`
	AwayAIPromptDismissedUntil string               `json:"away_ai_prompt_dismissed_until,omitempty"`
	Workspaces                  []WorkspaceProfile   `json:"workspaces"`
	SavedRouters                []SavedRouterProfile `json:"saved_routers,omitempty"`
	DesktopWorkspaces           []string             `json:"desktop_workspaces,omitempty"`
	AIPoolHostFirstEnabled      *bool                `json:"ai_pool_host_first_enabled,omitempty"`
	AIPoolDailyShareSoftLimit   int                  `json:"ai_pool_daily_share_soft_limit,omitempty"`
	AIPoolFastTierProtectStrong *bool                `json:"ai_pool_fast_tier_protect_strong,omitempty"`
	LocalDLPEnabled             *bool                `json:"local_dlp_enabled,omitempty"`
	LocalDLPAlwaysMaskSecrets   *bool                `json:"local_dlp_always_mask_secrets,omitempty"`
	LocalDLPMaskPII             *bool                `json:"local_dlp_mask_pii,omitempty"`
	LocalDLPMaskUserPaths       *bool                `json:"local_dlp_mask_user_paths,omitempty"`
	HotkeyEnabled               *bool                `json:"hotkey_enabled,omitempty"`
	HotkeyCombo                 string               `json:"hotkey_combo,omitempty"`
	TrustedVirtualAdapters      []string             `json:"trusted_virtual_adapters,omitempty"`
	PinnedLanDevices            []string             `json:"pinned_lan_devices,omitempty"`
	UpdatedAt                   string               `json:"updated_at,omitempty"`
}

// NormalizePinnedLanDeviceKey normalizes a stable LAN device identifier (MAC preferred, IP fallback).
func NormalizePinnedLanDeviceKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	if strictMACRegex.MatchString(s) {
		return strings.ToLower(strings.ReplaceAll(s, "-", ":"))
	}
	if ip := net.ParseIP(s); ip != nil {
		return strings.ToLower(ip.String())
	}
	return ""
}

// NormalizePinnedLanDevices deduplicates, normalizes, and caps pinned LAN device identifiers (preserve order).
func NormalizePinnedLanDevices(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, raw := range list {
		k := NormalizePinnedLanDeviceKey(raw)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
		if len(out) >= 64 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func boolPtrVal(v bool) *bool {
	b := v
	return &b
}

func boolOrDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func GetHelperSettingsPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "helper_settings.json")
}

func ReadHelperSettingsAt(path string) HelperSettings {
	out := HelperSettings{
		TargetRegion:               DefaultTargetRegion,
		ComputeShareScope:          ComputeShareScopeSelfOnly,
		PreferredComputeEngine:     DefaultPreferredComputeEngine,
		ComputeGatewayEnabled:      false,
		ComputeGatewayPort:         DefaultComputeGatewayPort,
		ComputeGatewayDisableTools: true, // Default to pure chat mode (--tools "")
		ComputeGatewaySessionCache: true, // Default to Claude CLI --resume session cache ON
		ComputeGatewayKeepAwake:    true, // Default to keep system awake (display off allowed) while sharing
		PreflightGuardEnabled:      true, // Pre-flight account guard defaults to ON
		ProcessTelemetryEnabled:    true, // Zero-NIC process telemetry defaults to ON
		TelemetryOptIn:             true, // Anonymous zero-PII network & troubleshooting telemetry defaults to ON (opt-out)
		RoamingAutoTunnelEnabled:   true, // Auto-roaming tunnel defaults to ON
		RoamingTunMode:             true, // Original-IP TUN transparent direct defaults to ON
		RoamingLocalProxyPort:      DefaultRoamingLocalProxyPort,
		LocalAIFacadePort:          DefaultLocalAIFacadePort,
		RoamingSplitMode:           RoamingSplitModeAIFocus, // ADR-014 default: AI 专注护航
		RoamingFailClosedEnabled:    true,                    // ADR-014 default: Fail-Closed ON
		Workspaces:                  DefaultWorkspaceTemplates(),
		DesktopWorkspaces:           nil,
		AIPoolHostFirstEnabled:      boolPtrVal(true),
		AIPoolDailyShareSoftLimit:   0,
		AIPoolFastTierProtectStrong: boolPtrVal(true),
		LocalDLPEnabled:             boolPtrVal(true),
		LocalDLPAlwaysMaskSecrets:   boolPtrVal(true),
		LocalDLPMaskPII:             boolPtrVal(true),
		LocalDLPMaskUserPaths:       boolPtrVal(true),
		HotkeyEnabled:               boolPtrVal(true),
		HotkeyCombo:                 DefaultGlobalHotkey,
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	data = stripUTF8BOM(data)
	var parsed struct {
		TargetRegion               string              `json:"target_region"`
		MuteNotifications          bool                `json:"mute_notifications"`
		ComputeShareAuthorized     bool                `json:"compute_share_authorized"`
		ComputeShareUserToggled    bool                `json:"compute_share_user_toggled"`
		ComputeShareScope          string              `json:"compute_share_scope"`
		PreferredComputeEngine     string              `json:"preferred_compute_engine"`
		ComputeGatewayEnabled      bool                `json:"compute_gateway_enabled"`
		ComputeGatewayPort         int                 `json:"compute_gateway_port"`
		ComputeGatewayToken        string              `json:"compute_gateway_token"`
		ComputeGatewayDisableTools *bool               `json:"compute_gateway_disable_tools"`
		ComputeGatewaySessionCache *bool               `json:"compute_gateway_session_cache"`
		ComputeGatewayKeepAwake    *bool                    `json:"compute_gateway_keep_awake"`
		CustomAIEndpoints          *[]CustomLocalAIEndpoint `json:"custom_ai_endpoints"`
		PreflightGuardEnabled      *bool                    `json:"preflight_guard_enabled"`
		ProcessTelemetryEnabled    *bool               `json:"process_telemetry_enabled"`
		TelemetryOptIn             *bool               `json:"telemetry_opt_in"`
		AutoPurityPatrolEnabled    bool                `json:"auto_purity_patrol_enabled"`
		RoamingAutoTunnelEnabled   *bool                 `json:"roaming_auto_tunnel_enabled"`
		RoamingTunMode             *bool                 `json:"roaming_tun_mode"`
		RoamingLocalProxyPort      int                   `json:"roaming_local_proxy_port"`
		LocalAIFacadePort          int                   `json:"local_ai_facade_port"`
		RoamingSplitMode           string                `json:"roaming_split_mode"`
		RoamingFailClosedEnabled   *bool                 `json:"roaming_fail_closed_enabled"`
		AwayAIPromptDismissedUntil string                `json:"away_ai_prompt_dismissed_until"`
		Workspaces                  *[]WorkspaceProfile   `json:"workspaces"`
		SavedRouters                *[]SavedRouterProfile `json:"saved_routers"`
		DesktopWorkspaces           *[]string             `json:"desktop_workspaces"`
		AIPoolHostFirstEnabled      *bool                 `json:"ai_pool_host_first_enabled"`
		AIPoolDailyShareSoftLimit   *int                  `json:"ai_pool_daily_share_soft_limit"`
		AIPoolFastTierProtectStrong *bool                 `json:"ai_pool_fast_tier_protect_strong"`
		LocalDLPEnabled             *bool                 `json:"local_dlp_enabled"`
		LocalDLPAlwaysMaskSecrets   *bool                 `json:"local_dlp_always_mask_secrets"`
		LocalDLPMaskPII             *bool                 `json:"local_dlp_mask_pii"`
		LocalDLPMaskUserPaths       *bool                 `json:"local_dlp_mask_user_paths"`
		HotkeyEnabled               *bool                 `json:"hotkey_enabled"`
		HotkeyCombo                 string                `json:"hotkey_combo"`
		TrustedVirtualAdapters      *[]string             `json:"trusted_virtual_adapters"`
		PinnedLanDevices            *[]string             `json:"pinned_lan_devices"`
		UpdatedAt                   string                `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return out
	}
	if norm, err := NormalizeTargetRegion(parsed.TargetRegion); err == nil {
		out.TargetRegion = norm
	}
	out.MuteNotifications = parsed.MuteNotifications
	out.ComputeShareAuthorized = parsed.ComputeShareAuthorized
	out.ComputeShareUserToggled = parsed.ComputeShareUserToggled
	out.PreferredComputeEngine = NormalizePreferredComputeEngine(parsed.PreferredComputeEngine)
	out.ComputeGatewayEnabled = parsed.ComputeGatewayEnabled
	// Unified compute share master switch alignment:
	// If legacy config enabled only one of ComputeShareAuthorized / ComputeGatewayEnabled,
	// automatically align both to true to eliminate split-brain states.
	if out.ComputeShareAuthorized || out.ComputeGatewayEnabled {
		out.ComputeShareAuthorized = true
		out.ComputeGatewayEnabled = true
	}
	out.ComputeShareScope = NormalizeComputeShareScope(parsed.ComputeShareScope, out.ComputeShareAuthorized)
	if parsed.ComputeGatewayPort >= 1 && parsed.ComputeGatewayPort <= 65535 {
		out.ComputeGatewayPort = parsed.ComputeGatewayPort
	}
	out.ComputeGatewayToken = strings.TrimSpace(parsed.ComputeGatewayToken)
	if parsed.ComputeGatewayDisableTools != nil {
		out.ComputeGatewayDisableTools = *parsed.ComputeGatewayDisableTools
	}
	if parsed.ComputeGatewaySessionCache != nil {
		out.ComputeGatewaySessionCache = *parsed.ComputeGatewaySessionCache
	}
	if parsed.ComputeGatewayKeepAwake != nil {
		out.ComputeGatewayKeepAwake = *parsed.ComputeGatewayKeepAwake
	}
	if parsed.CustomAIEndpoints != nil {
		out.CustomAIEndpoints = NormalizeCustomLocalAIEndpoints(*parsed.CustomAIEndpoints)
	}
	if parsed.PreflightGuardEnabled != nil {
		out.PreflightGuardEnabled = *parsed.PreflightGuardEnabled
	}
	if parsed.ProcessTelemetryEnabled != nil {
		out.ProcessTelemetryEnabled = *parsed.ProcessTelemetryEnabled
	}
	if parsed.TelemetryOptIn != nil {
		out.TelemetryOptIn = *parsed.TelemetryOptIn
	}
	out.AutoPurityPatrolEnabled = parsed.AutoPurityPatrolEnabled
	if parsed.RoamingAutoTunnelEnabled != nil {
		out.RoamingAutoTunnelEnabled = *parsed.RoamingAutoTunnelEnabled
	}
	if parsed.RoamingTunMode != nil {
		out.RoamingTunMode = *parsed.RoamingTunMode
	}
	if parsed.RoamingLocalProxyPort >= 1 && parsed.RoamingLocalProxyPort <= 65535 {
		out.RoamingLocalProxyPort = parsed.RoamingLocalProxyPort
	}
	if parsed.LocalAIFacadePort >= 1 && parsed.LocalAIFacadePort <= 65535 {
		out.LocalAIFacadePort = parsed.LocalAIFacadePort
	}
	if strings.TrimSpace(parsed.RoamingSplitMode) != "" {
		out.RoamingSplitMode = NormalizeRoamingSplitMode(parsed.RoamingSplitMode)
	}
	if parsed.RoamingFailClosedEnabled != nil {
		out.RoamingFailClosedEnabled = *parsed.RoamingFailClosedEnabled
	}
	out.AwayAIPromptDismissedUntil = strings.TrimSpace(parsed.AwayAIPromptDismissedUntil)
	if parsed.Workspaces != nil {
		cleanWS := make([]WorkspaceProfile, 0, len(*parsed.Workspaces))
		for _, ws := range *parsed.Workspaces {
			if normWS, err := NormalizeWorkspaceProfile(ws); err == nil {
				cleanWS = append(cleanWS, normWS)
			}
		}
		out.Workspaces = cleanWS
	}
	if parsed.SavedRouters != nil {
		var cleanRouters []SavedRouterProfile
		for _, r := range *parsed.SavedRouters {
			cleanRouters = UpsertSavedRouter(cleanRouters, r)
		}
		out.SavedRouters = cleanRouters
	}
	if parsed.DesktopWorkspaces != nil {
		cleanDirs := make([]string, 0, len(*parsed.DesktopWorkspaces))
		for _, d := range *parsed.DesktopWorkspaces {
			trimmed := strings.TrimSpace(d)
			if trimmed != "" {
				cleanDirs = append(cleanDirs, trimmed)
			}
		}
		out.DesktopWorkspaces = cleanDirs
	}
	if parsed.AIPoolHostFirstEnabled != nil {
		out.AIPoolHostFirstEnabled = boolPtrVal(*parsed.AIPoolHostFirstEnabled)
	}
	if parsed.AIPoolDailyShareSoftLimit != nil && *parsed.AIPoolDailyShareSoftLimit >= 0 {
		out.AIPoolDailyShareSoftLimit = *parsed.AIPoolDailyShareSoftLimit
	}
	if parsed.AIPoolFastTierProtectStrong != nil {
		out.AIPoolFastTierProtectStrong = boolPtrVal(*parsed.AIPoolFastTierProtectStrong)
	}
	if parsed.LocalDLPEnabled != nil {
		out.LocalDLPEnabled = boolPtrVal(*parsed.LocalDLPEnabled)
	}
	if parsed.LocalDLPAlwaysMaskSecrets != nil {
		out.LocalDLPAlwaysMaskSecrets = boolPtrVal(*parsed.LocalDLPAlwaysMaskSecrets)
	}
	if parsed.LocalDLPMaskPII != nil {
		out.LocalDLPMaskPII = boolPtrVal(*parsed.LocalDLPMaskPII)
	}
	if parsed.LocalDLPMaskUserPaths != nil {
		out.LocalDLPMaskUserPaths = boolPtrVal(*parsed.LocalDLPMaskUserPaths)
	}
	if parsed.HotkeyEnabled != nil {
		out.HotkeyEnabled = boolPtrVal(*parsed.HotkeyEnabled)
	}
	if strings.TrimSpace(parsed.HotkeyCombo) != "" {
		out.HotkeyCombo = strings.TrimSpace(parsed.HotkeyCombo)
	}
	if parsed.TrustedVirtualAdapters != nil {
		out.TrustedVirtualAdapters = NormalizeTrustedVirtualAdapters(*parsed.TrustedVirtualAdapters)
	}
	if parsed.PinnedLanDevices != nil {
		out.PinnedLanDevices = NormalizePinnedLanDevices(*parsed.PinnedLanDevices)
	}
	out.UpdatedAt = strings.TrimSpace(parsed.UpdatedAt)
	return out
}

func SaveHelperSettingsAt(path string, s HelperSettings) error {
	norm, err := NormalizeTargetRegion(s.TargetRegion)
	if err != nil {
		norm = DefaultTargetRegion
	}
	s.TargetRegion = norm
	s.ComputeShareScope = NormalizeComputeShareScope(s.ComputeShareScope, s.ComputeShareAuthorized)
	s.PreferredComputeEngine = NormalizePreferredComputeEngine(s.PreferredComputeEngine)
	s.ComputeGatewayPort = NormalizeComputeGatewayPort(s.ComputeGatewayPort)
	s.ComputeGatewayToken = strings.TrimSpace(s.ComputeGatewayToken)
	s.CustomAIEndpoints = NormalizeCustomLocalAIEndpoints(s.CustomAIEndpoints)
	s.RoamingLocalProxyPort = NormalizeRoamingLocalProxyPort(s.RoamingLocalProxyPort)
	s.LocalAIFacadePort = NormalizeLocalAIFacadePort(s.LocalAIFacadePort)
	s.RoamingSplitMode = NormalizeRoamingSplitMode(s.RoamingSplitMode)
	s.AwayAIPromptDismissedUntil = strings.TrimSpace(s.AwayAIPromptDismissedUntil)
	if s.Workspaces == nil {
		s.Workspaces = []WorkspaceProfile{}
	} else {
		cleanWS := make([]WorkspaceProfile, 0, len(s.Workspaces))
		for _, ws := range s.Workspaces {
			if normWS, wErr := NormalizeWorkspaceProfile(ws); wErr == nil {
				cleanWS = append(cleanWS, normWS)
			}
		}
		s.Workspaces = cleanWS
	}
	if len(s.SavedRouters) > 0 {
		var cleanRouters []SavedRouterProfile
		for _, r := range s.SavedRouters {
			cleanRouters = UpsertSavedRouter(cleanRouters, r)
		}
		s.SavedRouters = cleanRouters
	}
	if s.AIPoolDailyShareSoftLimit < 0 {
		s.AIPoolDailyShareSoftLimit = 0
	}
	if len(s.DesktopWorkspaces) > 0 {
		cleanDirs := make([]string, 0, len(s.DesktopWorkspaces))
		for _, d := range s.DesktopWorkspaces {
			trimmed := strings.TrimSpace(d)
			if trimmed != "" {
				cleanDirs = append(cleanDirs, trimmed)
			}
		}
		s.DesktopWorkspaces = cleanDirs
	}
	if strings.TrimSpace(s.HotkeyCombo) == "" {
		s.HotkeyCombo = DefaultGlobalHotkey
	}
	s.TrustedVirtualAdapters = NormalizeTrustedVirtualAdapters(s.TrustedVirtualAdapters)
	s.PinnedLanDevices = NormalizePinnedLanDevices(s.PinnedLanDevices)
	s.UpdatedAt = time.Now().Format(time.RFC3339)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmpPath := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, b, 0600); err != nil {
		return os.WriteFile(path, b, 0600)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return os.WriteFile(path, b, 0600)
	}
	return nil
}

func RouterBaseURL(ip string, port int) string {
	cleanIP := strings.TrimSpace(ip)
	if cleanIP == "" {
		cleanIP = DefaultRouterIP
	}
	if port <= 0 || port == 80 {
		return "http://" + cleanIP
	}
	return fmt.Sprintf("http://%s:%d", cleanIP, port)
}

func McpEndpointURL(ip string, port int, pathStr string) string {
	base := RouterBaseURL(ip, port)
	p := strings.TrimSpace(pathStr)
	if p == "" {
		p = DefaultMcpPath
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return base + p
}

func BusEndpointURL(ip string, port int) string {
	return RouterBaseURL(ip, port) + "/api/ai-butler/bus"
}

func HostDisplayName() string {
	host := os.Getenv("COMPUTERNAME")
	if strings.TrimSpace(host) == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			host = h
		} else {
			host = "Windows"
		}
	}
	return fmt.Sprintf("%s (%s)", AppNameCN, host)
}

var nonClientIDChars = regexp.MustCompile(`[^a-z0-9-]`)

func DefaultClientID() string {
	host := strings.ToLower(os.Getenv("COMPUTERNAME"))
	if strings.TrimSpace(host) == "" {
		if h, err := os.Hostname(); err == nil {
			host = strings.ToLower(h)
		}
	}
	host = nonClientIDChars.ReplaceAllString(host, "")
	if host == "" {
		host = "winhost"
	}
	return "host-" + host
}

func FormatMaskedToken(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return "<空>"
	}
	if len(t) <= 8 {
		return fmt.Sprintf("****(len=%d)", len(t))
	}
	return t[:4] + "****" + t[len(t)-4:]
}

func GetPairingCachePath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "pairing.json")
}

// PanelRuntimeInfo records the active loopback WebPanel endpoint and IPC token for single-instance handoff.
type PanelRuntimeInfo struct {
	PID       int    `json:"pid"`
	Port      int    `json:"port"`
	URL       string `json:"url"`
	IPCToken  string `json:"ipc_token"`
	UpdatedAt string `json:"updated_at"`
}

// panelRuntimePathOverride allows unit tests to isolate panel_runtime.json without touching user AppData.
var panelRuntimePathOverride string

func isRunningUnderGoTest() bool {
	if len(os.Args) == 0 {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(os.Args[0])))
	return strings.HasSuffix(base, ".test.exe") || strings.HasSuffix(base, ".test")
}

func GetPanelRuntimePath() string {
	if p := strings.TrimSpace(panelRuntimePathOverride); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(GetPairingCachePath()), "panel_runtime.json")
}

func generatePanelIPCToken() string {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("ipc-%d-%d", os.Getpid(), time.Now().UnixNano())
}

func WritePanelRuntimeInfoAt(path string, info PanelRuntimeInfo) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if info.PID <= 0 {
		info.PID = os.Getpid()
	}
	info.URL = strings.TrimRight(strings.TrimSpace(info.URL), "/")
	info.IPCToken = strings.TrimSpace(info.IPCToken)
	if info.UpdatedAt == "" {
		info.UpdatedAt = time.Now().Format(time.RFC3339)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmpFile, err := os.CreateTemp(dir, "panel_runtime-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Chmod(0o600)
	if _, err := tmpFile.Write(b); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmpPath, path); err2 != nil {
			_ = os.Remove(tmpPath)
			return os.WriteFile(path, b, 0o600)
		}
	}
	return nil
}

func ReadPanelRuntimeInfoAt(path string) (*PanelRuntimeInfo, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw = stripUTF8BOM(raw)
	var info PanelRuntimeInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	info.URL = strings.TrimRight(strings.TrimSpace(info.URL), "/")
	info.IPCToken = strings.TrimSpace(info.IPCToken)
	if info.Port <= 0 || info.Port > 65535 || info.URL == "" {
		return nil, fmt.Errorf("invalid panel runtime info")
	}
	u, err := url.Parse(info.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackRemoteAddr(u.Host) {
		return nil, fmt.Errorf("non-loopback panel runtime url")
	}
	return &info, nil
}

func ReadPanelRuntimeInfo() (*PanelRuntimeInfo, error) {
	return ReadPanelRuntimeInfoAt(GetPanelRuntimePath())
}

// RemovePanelRuntimeInfoIfOwned deletes path only if it belongs to expectedPID (and matching ipcToken if non-empty).
func RemovePanelRuntimeInfoIfOwned(path string, expectedPID int, expectedToken string) {
	path = strings.TrimSpace(path)
	if path == "" || expectedPID <= 0 {
		return
	}
	info, err := ReadPanelRuntimeInfoAt(path)
	if err != nil || info == nil {
		return
	}
	if info.PID != expectedPID {
		return
	}
	if expectedToken != "" && info.IPCToken != "" && info.IPCToken != expectedToken {
		return
	}
	_ = os.Remove(path)
}

func resolveRunningPanelURL() string {
	if info, err := ReadPanelRuntimeInfo(); err == nil && info != nil && info.URL != "" {
		return info.URL
	}
	return fmt.Sprintf("http://127.0.0.1:%d", DefaultWebPanelPort)
}

func ReadPairingCacheAt(path string) (*PairingCache, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// Strip UTF-8 BOM if present
	data = stripUTF8BOM(data)
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}

	tok := firstString(raw, "mcp_token", "token")
	if strings.TrimSpace(tok) == "" {
		return nil, fmt.Errorf("empty mcp_token in pairing cache")
	}

	ip := firstString(raw, "router_ip")
	if ip == "" {
		ip = DefaultRouterIP
	}
	port := DefaultRouterPort
	if v, ok := raw["router_port"]; ok {
		if f, ok := v.(float64); ok && int(f) > 0 {
			port = int(f)
		}
	}
	mcpURL := firstString(raw, "mcp_url")
	if mcpURL == "" {
		mcpURL = McpEndpointURL(ip, port, DefaultMcpPath)
	}
	busURL := strings.TrimRight(firstString(raw, "bus_url"), "/")
	if busURL == "" {
		busURL = BusEndpointURL(ip, port)
	}
	pairedAt := firstString(raw, "paired_at")
	expiresAt := strings.TrimSpace(firstString(raw, "expires_at"))
	role := strings.ToLower(firstString(raw, "role"))
	var canWrite *bool
	if b, ok := mapBool(raw, "can_write"); ok {
		v := b
		canWrite = &v
	}

	return &PairingCache{
		RouterIP:   ip,
		RouterPort: port,
		McpToken:   strings.TrimSpace(tok),
		McpURL:     strings.TrimSpace(mcpURL),
		BusURL:     busURL,
		PairedAt:   pairedAt,
		Role:       role,
		CanWrite:   canWrite,
		ExpiresAt:  expiresAt,
	}, nil
}

func SavePairingCacheAt(path string, c PairingCache) error {
	if c.RouterIP == "" {
		c.RouterIP = DefaultRouterIP
	}
	if c.RouterPort <= 0 {
		c.RouterPort = DefaultRouterPort
	}
	c.McpToken = strings.TrimSpace(c.McpToken)
	c.McpURL = strings.TrimSpace(c.McpURL)
	c.BusURL = strings.TrimRight(strings.TrimSpace(c.BusURL), "/")
	if c.PairedAt == "" {
		c.PairedAt = time.Now().Format(time.RFC3339)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return os.WriteFile(path, b, 0600)
}

func stripUTF8BOM(b []byte) []byte {
	if len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		return b[3:]
	}
	return b
}

func firstString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}
