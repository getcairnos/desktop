package computecore

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DefaultOllamaBaseURL         = "http://127.0.0.1:11434"
	DefaultLMStudioBaseURL       = "http://127.0.0.1:1234"
	DefaultComputeHeartbeatEvery = 20 * time.Second
	DefaultComputePollWaitMs     = 15000
	DefaultComputeOfflineTimeout = 1500 * time.Millisecond
	MaxComputeAuditLogs          = 10

	DefaultPreferredComputeEngine = "auto"
	DefaultComputeGatewayPort     = 18787
	DefaultHeadlessGatewayPort    = 18620
	ComputeShareScopeSelfOnly     = "self_only"
	ComputeShareScopeTeamShared   = "team_shared"

	LocalAITierAuto   = "auto"
	LocalAITierFast   = "fast"
	LocalAITierStrong = "strong"
)

// PathsEnv abstracts user profile / data directories across Windows and Unix.
type PathsEnv struct {
	UserProfile  string
	AppData      string
	LocalAppData string
}

func resolveDefaultHomeDir(
	getenv func(string) string,
	userHomeDir func() (string, error),
	currentUserHome func() string,
	goos string,
	euid int,
) string {
	home := strings.TrimSpace(getenv("USERPROFILE"))
	if home == "" {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" && userHomeDir != nil {
		if h, err := userHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	if home == "" && currentUserHome != nil {
		home = strings.TrimSpace(currentUserHome())
	}
	if home == "" && goos != "windows" && euid == 0 {
		home = "/root"
	}
	return home
}

// DefaultPathsEnv returns the current platform's user profile and app data paths.
func DefaultPathsEnv() PathsEnv {
	home := resolveDefaultHomeDir(
		os.Getenv,
		os.UserHomeDir,
		func() string {
			if u, err := user.Current(); err == nil && u != nil {
				return u.HomeDir
			}
			return ""
		},
		runtime.GOOS,
		os.Geteuid(),
	)
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" && home != "" && runtime.GOOS == "windows" {
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localAppData == "" && home != "" && runtime.GOOS == "windows" {
		localAppData = filepath.Join(home, "AppData", "Local")
	}
	return PathsEnv{
		UserProfile:  home,
		AppData:      appData,
		LocalAppData: localAppData,
	}
}

// CustomLocalAIEndpoint represents a user-configured local OpenAI-compatible HTTP endpoint.
type CustomLocalAIEndpoint struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key,omitempty"`
	Model   string `json:"model,omitempty"`
	Tier    string `json:"tier,omitempty"` // "fast" | "strong"
	Enabled bool   `json:"enabled"`
}

// NormalizeCustomAIEndpointTier normalizes a custom endpoint tier to "fast" or "strong".
func NormalizeCustomAIEndpointTier(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "strong", "heavy", "pro":
		return LocalAITierStrong
	default:
		return LocalAITierFast
	}
}

// NormalizeComputeShareScope normalizes share_scope to "self_only" or "team_shared".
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

// NormalizeComputeGatewayPort validates and defaults the gateway port.
func NormalizeComputeGatewayPort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultComputeGatewayPort
	}
	return port
}

// NormalizePreferredComputeEngine normalizes an engine preference ID.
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

// EngineSupportsVision reports whether the specified engine/model supports multimodal vision input.
func EngineSupportsVision(engineID, model string) bool {
	id := strings.ToLower(strings.TrimSpace(engineID))
	switch id {
	case "claude-cli", "gemini-cli":
		return true
	case "codex-cli":
		return false
	}
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	for _, needle := range []string{
		"qwen2.5-vl",
		"minicpm-v",
		"gpt-4o",
		"llava",
		"gemma3",
		"vision",
		"claude",
		"gemini",
		"vl",
	} {
		if strings.Contains(m, needle) {
			return true
		}
	}
	return false
}

// ComputeEngineInfo aligns 1:1 with router-side ComputeEngineCapability JSON contract.
type ComputeEngineInfo struct {
	ID             string   `json:"id"`                     // claude-cli | codex-cli | gemini-cli | codebuddy-cli | ollama | lm-studio | custom-*
	Label          string   `json:"label"`                  // Human-readable engine name
	Kind           string   `json:"kind"`                   // cli | local_http | custom_http
	Tier           string   `json:"tier,omitempty"`         // strong | fast
	Model          string   `json:"model,omitempty"`        // Default active model
	Models         []string `json:"models,omitempty"`       // Available local models (Ollama / LM Studio / Custom)
	Ready          bool     `json:"ready"`                  // True iff binary/endpoint + auth/model are ready
	SupportsVision bool     `json:"supports_vision"`        // True iff engine/model supports vision input
	Installed      bool     `json:"installed"`              // True iff CLI binary or local service is reachable
	AuthReady      bool     `json:"auth_ready"`             // True iff official auth credentials / local models exist
	CommandPath    string   `json:"command_path,omitempty"` // Resolved CLI path or local HTTP endpoint
	BinaryPath     string   `json:"binary_path,omitempty"`  // Resolved absolute CLI binary path for direct exec
	Version        string   `json:"version,omitempty"`      // Probed CLI version string (e.g. "2.1.45")
	APIKey         string   `json:"-"`                      // Optional Bearer key for custom local OpenAI endpoints (never serialized)
	InstallCmd     string   `json:"install_cmd,omitempty"`  // Official CLI install command
	LoginCmd       string   `json:"login_cmd,omitempty"`    // Official CLI interactive login command
	Detail         string   `json:"detail,omitempty"`       // Single-line status summary
}

type ComputeChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ComputeJobPayload aligns 1:1 with router-side ComputeJobPayload JSON contract.
type ComputeJobPayload struct {
	JobID               string               `json:"job_id"`
	CreatedAt           string               `json:"created_at,omitempty"`
	TimeoutMs           int                  `json:"timeout_ms,omitempty"`
	TargetNodeID        string               `json:"target_node_id,omitempty"`
	PreferredEngine     string               `json:"preferred_engine,omitempty"`
	RequestedModel      string               `json:"requested_model,omitempty"`
	ToolMode            string               `json:"tool_mode,omitempty"`
	HasUntrustedWebData bool                 `json:"has_untrusted_web_data,omitempty"`
	SystemPrompt        string               `json:"system_prompt,omitempty"`
	Prompt              string               `json:"prompt,omitempty"`
	Messages            []ComputeChatMessage `json:"messages,omitempty"`
	Tools               []any                `json:"tools,omitempty"`
}

// ComputeJobResult aligns 1:1 with router-side ComputeJobResult JSON contract.
type ComputeJobResult struct {
	NodeID     string `json:"node_id"`
	JobID      string `json:"job_id"`
	OK         bool   `json:"ok"`
	EngineUsed string `json:"engine_used,omitempty"`
	ModelUsed  string `json:"model_used,omitempty"`
	Content    string `json:"content,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// ComputeAuditRecord records a white-box audit entry for each router co-processor call or local self-test.
type ComputeAuditRecord struct {
	Time          string `json:"time"`
	Source        string `json:"source"` // "router" | "self_test" | "openai_gateway"
	JobID         string `json:"job_id"`
	Engine        string `json:"engine"`
	Model         string `json:"model,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	OK            bool   `json:"ok"`
	PromptSummary string `json:"prompt_summary"`
	ReplySummary  string `json:"reply_summary,omitempty"`
	Error         string `json:"error,omitempty"`
}

// ComputeGatewayHeartbeatInfo carries optional LAN/mesh OpenAI shared gateway metadata.
type ComputeGatewayHeartbeatInfo struct {
	Enabled           bool     `json:"gateway_enabled,omitempty"`
	Port              int      `json:"gateway_port,omitempty"`
	Endpoints         []string `json:"gateway_endpoints,omitempty"`
	Token             string   `json:"gateway_token,omitempty"`
	Models            []string `json:"gateway_models,omitempty"`
	CacheHitRate      float64  `json:"gateway_cache_hit_rate,omitempty"`
	CacheReadTokens   int64    `json:"gateway_cache_read_tokens,omitempty"`
	TotalInputTokens  int64    `json:"gateway_total_input_tokens,omitempty"`
	TotalOutputTokens int64    `json:"gateway_total_output_tokens,omitempty"`
	SessionHits       int64    `json:"gateway_session_hits,omitempty"`
	SessionMisses     int64    `json:"gateway_session_misses,omitempty"`
	CacheMissAlert    bool     `json:"gateway_cache_miss_alert,omitempty"`
	EquivCostUSD      float64  `json:"gateway_equiv_cost_usd,omitempty"`
	CacheSavedUSD     float64  `json:"gateway_cache_saved_usd,omitempty"`
	Window5hCostUSD   float64  `json:"gateway_window_5h_cost_usd,omitempty"`
	Window5hSavedUSD  float64  `json:"gateway_window_5h_saved_usd,omitempty"`
	Window5hRequests  int64    `json:"gateway_window_5h_requests,omitempty"`
	TodayCostUSD      float64  `json:"gateway_today_cost_usd,omitempty"`
	TodaySavedUSD     float64  `json:"gateway_today_saved_usd,omitempty"`
	TodayRequests     int64    `json:"gateway_today_requests,omitempty"`
}

// ComputeNodeOfflinePayload is sent to POST /api/ai-butler/compute-node/offline for 0s draining.
type ComputeNodeOfflinePayload struct {
	NodeID        string `json:"node_id"`
	DeviceName    string `json:"device_name,omitempty"`
	OS            string `json:"os,omitempty"`
	Version       string `json:"version,omitempty"`
	Reason        string `json:"reason"`
	OfflineReason string `json:"offline_reason,omitempty"`
	Draining      bool   `json:"draining"`
	Offline       bool   `json:"offline"`
}

// ComputeNodeHeartbeatPayload is sent to POST /api/ai-butler/compute-node/heartbeat.
type ComputeNodeHeartbeatPayload struct {
	NodeID                   string              `json:"node_id"`
	DeviceName               string              `json:"device_name"`
	OS                       string              `json:"os,omitempty"`
	Version                  string              `json:"version"`
	Authorized               bool                `json:"authorized"`
	ShareScope               string              `json:"share_scope,omitempty"`
	Draining                 bool                `json:"draining,omitempty"`
	Offline                  bool                `json:"offline,omitempty"`
	OfflineReason            string              `json:"offline_reason,omitempty"`
	PreferredEngine          string              `json:"preferred_engine"`
	Engines                  []ComputeEngineInfo `json:"engines"`
	GatewayEnabled           bool                `json:"gateway_enabled,omitempty"`
	GatewayPort              int                 `json:"gateway_port,omitempty"`
	GatewayEndpoints         []string            `json:"gateway_endpoints,omitempty"`
	GatewayToken             string              `json:"gateway_token,omitempty"`
	GatewayModels            []string            `json:"gateway_models,omitempty"`
	GatewayCacheHitRate      float64             `json:"gateway_cache_hit_rate,omitempty"`
	GatewayCacheReadTokens   int64               `json:"gateway_cache_read_tokens,omitempty"`
	GatewayTotalInputTokens  int64               `json:"gateway_total_input_tokens,omitempty"`
	GatewayTotalOutputTokens int64               `json:"gateway_total_output_tokens,omitempty"`
	GatewaySessionHits       int64               `json:"gateway_session_hits,omitempty"`
	GatewaySessionMisses     int64               `json:"gateway_session_misses,omitempty"`
	GatewayCacheMissAlert    bool                `json:"gateway_cache_miss_alert,omitempty"`
	GatewayEquivCostUSD      float64             `json:"gateway_equiv_cost_usd,omitempty"`
	GatewayCacheSavedUSD     float64             `json:"gateway_cache_saved_usd,omitempty"`
	GatewayWindow5hCostUSD   float64             `json:"gateway_window_5h_cost_usd,omitempty"`
	GatewayWindow5hSavedUSD  float64             `json:"gateway_window_5h_saved_usd,omitempty"`
	GatewayWindow5hRequests  int64               `json:"gateway_window_5h_requests,omitempty"`
	GatewayTodayCostUSD      float64              `json:"gateway_today_cost_usd,omitempty"`
	GatewayTodaySavedUSD     float64              `json:"gateway_today_saved_usd,omitempty"`
	GatewayTodayRequests     int64                `json:"gateway_today_requests,omitempty"`
	MultiIPBinds        []MultiIPBindSummary `json:"multi_ip_binds,omitempty"`
	CLIAutoUpdate       *CLIAutoUpdateStatus `json:"cli_auto_update,omitempty"`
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

// EstimateClaudeCostAndSavings computes equivalent official Anthropic API cost (USD) and
// estimated Prompt Caching savings (USD) for a Claude token usage record.
func EstimateClaudeCostAndSavings(model string, u ClaudeTokenUsage) (equivUSD, savedUSD float64) {
	lower := strings.ToLower(strings.TrimSpace(model))
	inPrice, outPrice, cacheReadPrice, cacheCreatePrice := 3.0, 15.0, 0.30, 3.75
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

// StripUTF8BOM removes a leading UTF-8 BOM if present.
func StripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}

// FirstNonEmptyStr returns the first trimmed non-empty string from vals.
func FirstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// SummarizeSingleLine collapses whitespace and truncates to maxRunes.
func SummarizeSingleLine(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	if clean == "" {
		return "-"
	}
	runes := []rune(clean)
	if maxRunes > 0 && len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return clean
}

// WriteJSON writes a JSON response with UTF-8 content type.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// FileExists reports whether path exists and is a regular file (not a directory).
func FileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// ExecutableFileExists reports whether path exists, is not a directory, and is executable on Unix.
func ExecutableFileExists(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode().Perm()&0111 != 0
}

// ComputeSandboxDir returns a dedicated empty working directory for CLI subprocesses.
func ComputeSandboxDir(subDir string) string {
	base := ""
	if runtime.GOOS == "windows" {
		base = strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		if base == "" {
			if home, err := os.UserHomeDir(); err == nil {
				base = filepath.Join(home, "AppData", "Local")
			}
		}
		if base != "" {
			base = filepath.Join(base, "Cairn")
		}
	} else {
		if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
			base = filepath.Join(xdg, "cairn-compute-agent")
		} else if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
			base = filepath.Join(home, ".local", "state", "cairn-compute-agent")
		}
	}
	if base == "" {
		base = filepath.Join(os.TempDir(), "cairn-compute-agent")
	}
	dir := filepath.Join(base, subDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return os.TempDir()
	}
	return dir
}

// CustomOpenAIEndpointURL joins baseURL with suffix ensuring a single /v1 prefix.
func CustomOpenAIEndpointURL(baseURL, suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(strings.ToLower(base), "/v1") {
		return base + suffix
	}
	return base + "/v1" + suffix
}

// ExtractClientIP strips port from remoteAddr.
func ExtractClientIP(remoteAddr string) string {
	raw := strings.TrimSpace(remoteAddr)
	if raw == "" {
		return "unknown"
	}
	if idx := strings.LastIndex(raw, ":"); idx > 0 && !strings.Contains(raw[idx+1:], "]") {
		host := strings.Trim(raw[:idx], "[]")
		if host != "" {
			return host
		}
	}
	return raw
}

// SanitizeCodeBuddyModelID validates and normalizes a discovered CodeBuddy sub-model ID.
func SanitizeCodeBuddyModelID(raw string) string {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	for _, pfx := range []string{"codebuddy-cli:", "codebuddy:", "cbc:"} {
		if strings.HasPrefix(low, pfx) {
			s = strings.TrimSpace(s[len(pfx):])
			low = strings.ToLower(s)
			break
		}
	}
	if s == "" || len(s) > 96 {
		return ""
	}
	switch low {
	case "auto", "codebuddy", "codebuddy-auto", "codebuddy-cli", "cbc":
		return ""
	}
	if strings.Contains(s, "..") {
		return ""
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '+' || r == '@'
		if !ok {
			return ""
		}
	}
	return s
}

// SanitizeCLIModelArg validates a model argument before passing it to any CLI --model/-m flag.
// Rejects leading '-' (flag injection), whitespace/control chars, "..", or non-allowlisted chars.
func SanitizeCLIModelArg(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 96 {
		return "", fmt.Errorf("模型参数过长（上限 96 字符）")
	}
	if strings.HasPrefix(s, "-") || strings.Contains(s, "..") {
		return "", fmt.Errorf("非法的 CLI 模型参数 %q（禁止以 '-' 开头或包含路径穿越）", s)
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == ':' || r == '/' || r == '+' || r == '@' || r == '-'
		if !ok {
			return "", fmt.Errorf("非法的 CLI 模型参数 %q（包含不允许字符）", s)
		}
	}
	return s, nil
}

// FormatVersionBanner returns a concise version display string.
func FormatVersionBanner(name, version, commit, goos, goarch string) string {
	return fmt.Sprintf("%s v%s (%s, %s/%s)", name, version, FirstNonEmptyStr(commit, "dev"), goos, goarch)
}
