package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	DefaultOllamaBaseURL         = "http://127.0.0.1:11434"
	DefaultLMStudioBaseURL       = "http://127.0.0.1:1234"
	DefaultComputeHeartbeatEvery = 20 * time.Second
	DefaultComputePollWaitMs     = 15000
	DefaultComputeOfflineTimeout = 800 * time.Millisecond
	MaxComputeAuditLogs          = 10
)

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
	ID          string   `json:"id"`                     // claude-cli | codex-cli | gemini-cli | codebuddy-cli | ollama | lm-studio | custom-*
	Label       string   `json:"label"`                  // Human-readable engine name
	Kind        string   `json:"kind"`                   // cli | local_http | custom_http
	Tier        string   `json:"tier,omitempty"`         // strong | fast
	Model       string   `json:"model,omitempty"`        // Default active model
	Models      []string `json:"models,omitempty"`       // Available local models (Ollama / LM Studio / Custom)
	Ready          bool     `json:"ready"`                  // True iff binary/endpoint + auth/model are ready
	SupportsVision bool     `json:"supports_vision"`        // True iff engine/model supports vision input
	Installed      bool     `json:"installed"`              // True iff CLI binary or local service is reachable
	AuthReady   bool     `json:"auth_ready"`             // True iff official auth credentials / local models exist
	CommandPath string   `json:"command_path,omitempty"` // Resolved CLI path or local HTTP endpoint
	BinaryPath  string   `json:"binary_path,omitempty"`  // Resolved absolute CLI binary path for direct exec
	APIKey      string   `json:"-"`                      // Optional Bearer key for custom local OpenAI endpoints (never serialized)
	InstallCmd  string   `json:"install_cmd,omitempty"`  // Official CLI install command for one-click copy onboarding
	LoginCmd    string   `json:"login_cmd,omitempty"`    // Official CLI interactive login command
	Detail      string   `json:"detail,omitempty"`       // Single-line status summary for white-box table
}

type ComputeChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ComputeJobPayload aligns 1:1 with router-side ComputeJobPayload JSON contract.
type ComputeJobPayload struct {
	JobID           string               `json:"job_id"`
	CreatedAt       string               `json:"created_at,omitempty"`
	TimeoutMs       int                  `json:"timeout_ms,omitempty"`
	TargetNodeID    string               `json:"target_node_id,omitempty"`
	PreferredEngine string               `json:"preferred_engine,omitempty"`
	RequestedModel  string               `json:"requested_model,omitempty"`
	SystemPrompt    string               `json:"system_prompt,omitempty"`
	Prompt          string               `json:"prompt,omitempty"`
	Messages        []ComputeChatMessage `json:"messages,omitempty"`
	Tools           []any                `json:"tools,omitempty"`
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
	Source        string `json:"source"` // "router" | "self_test"
	JobID         string `json:"job_id"`
	Engine        string `json:"engine"`
	Model         string `json:"model,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	OK            bool   `json:"ok"`
	PromptSummary string `json:"prompt_summary"`
	ReplySummary  string `json:"reply_summary,omitempty"`
	Error         string `json:"error,omitempty"`
}

// ComputeGatewayHeartbeatInfo carries optional LAN/mesh OpenAI shared gateway metadata
// piggybacked onto authenticated router heartbeats (all fields omitempty for backward compatibility).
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
	GatewayTodayCostUSD      float64             `json:"gateway_today_cost_usd,omitempty"`
	GatewayTodaySavedUSD     float64             `json:"gateway_today_saved_usd,omitempty"`
	GatewayTodayRequests     int64               `json:"gateway_today_requests,omitempty"`
}

// ComputeBridgeStatus represents the full white-box state exposed to the local Web panel.
type ComputeBridgeStatus struct {
	ScannedAt           string               `json:"scanned_at"`
	NodeID              string               `json:"node_id"`
	Authorized          bool                 `json:"authorized"`
	ShareScope          string               `json:"share_scope"`
	PreferredEngine     string               `json:"preferred_engine"`
	Supported           bool                 `json:"supported"`
	Connected           bool                 `json:"connected"`
	Draining            bool                 `json:"draining,omitempty"`
	DrainingReason      string               `json:"draining_reason,omitempty"`
	RouterPreferDesktop bool                 `json:"router_prefer_desktop"`
	LastHeartbeatAt     string               `json:"last_heartbeat_at,omitempty"`
	LastError           string               `json:"last_error,omitempty"`
	ReadyEngineCount    int                  `json:"ready_engine_count"`
	CompletedJobs       int                  `json:"completed_jobs"`
	FailedJobs          int                  `json:"failed_jobs"`
	Engines             []ComputeEngineInfo  `json:"engines"`
	AuditLogs           []ComputeAuditRecord `json:"audit_logs"`
}

type ComputeScannerOptions struct {
	Env             PathsEnv
	OllamaBaseURL   string
	LMStudioBaseURL string
	CustomEndpoints []CustomLocalAIEndpoint
	LookPathFn      func(file string) (string, error)
	HTTPClient      *http.Client
	ExtraEnv        map[string]string
}

func defaultComputeScannerOptions() ComputeScannerOptions {
	return ComputeScannerOptions{
		Env:             DefaultPathsEnv(),
		OllamaBaseURL:   DefaultOllamaBaseURL,
		LMStudioBaseURL: DefaultLMStudioBaseURL,
		LookPathFn:      exec.LookPath,
		HTTPClient: &http.Client{
			Timeout: 500 * time.Millisecond,
			Transport: &http.Transport{
				Proxy:             nil,  // Strict localhost direct probe
				DisableKeepAlives: true, // Prevent stale keep-alive EOF on rapid rescans
			},
		},
	}
}

func getEnvWithOverride(opts ComputeScannerOptions, key string) string {
	if opts.ExtraEnv != nil {
		if v, ok := opts.ExtraEnv[key]; ok {
			return strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

// ScanComputeEngines probes all 6 official local AI engines (CLI + local HTTP models).
// Strict Compliance: 100% official CLIs and public localhost APIs only; zero browser cookies or private protocols.
func ScanComputeEngines(ctx context.Context) []ComputeEngineInfo {
	return ScanComputeEnginesWithOptions(ctx, defaultComputeScannerOptions())
}

func ScanComputeEnginesWithOptions(ctx context.Context, opts ComputeScannerOptions) []ComputeEngineInfo {
	if opts.Env.UserProfile == "" && opts.Env.AppData == "" && opts.Env.LocalAppData == "" {
		opts.Env = DefaultPathsEnv()
	}
	if opts.OllamaBaseURL == "" {
		opts.OllamaBaseURL = DefaultOllamaBaseURL
	}
	if opts.LMStudioBaseURL == "" {
		opts.LMStudioBaseURL = DefaultLMStudioBaseURL
	}
	if opts.LookPathFn == nil {
		opts.LookPathFn = exec.LookPath
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{
			Timeout:   500 * time.Millisecond,
			Transport: &http.Transport{Proxy: nil},
		}
	}

	var enabledCustom []CustomLocalAIEndpoint
	for _, ep := range opts.CustomEndpoints {
		if ep.Enabled {
			enabledCustom = append(enabledCustom, ep)
		}
	}

	out := make([]ComputeEngineInfo, 6+len(enabledCustom))
	var wg sync.WaitGroup
	wg.Add(6 + len(enabledCustom))

	go func() {
		defer wg.Done()
		out[0] = probeClaudeCLI(opts)
	}()
	go func() {
		defer wg.Done()
		out[1] = probeCodexCLI(opts)
	}()
	go func() {
		defer wg.Done()
		out[2] = probeGeminiCLI(opts)
	}()
	go func() {
		defer wg.Done()
		out[3] = probeCodeBuddyCLI(opts)
	}()
	go func() {
		defer wg.Done()
		out[4] = probeOllamaHTTP(ctx, opts)
	}()
	go func() {
		defer wg.Done()
		out[5] = probeLMStudioHTTP(ctx, opts)
	}()
	for i, ep := range enabledCustom {
		idx := 6 + i
		endpoint := ep
		go func() {
			defer wg.Done()
			out[idx] = probeCustomOpenAIHTTP(ctx, endpoint, opts.HTTPClient)
		}()
	}

	wg.Wait()
	return out
}

// resolveCLIBinaryPath locates an official CLI executable on Windows even when the
// tray process inherits a minimal PATH without user-local or npm shim directories.
func resolveCLIBinaryPath(cmdName string) string {
	exclude := ""
	if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(cmdName), filepath.Ext(strings.TrimSpace(cmdName))), "claude") {
		exclude = `\anthropicclaude\`
	}
	return resolveCLIBinaryPathWithOptions(cmdName, defaultComputeScannerOptions(), exclude)
}

func cliBaseName(cmdName string) string {
	name := strings.TrimSpace(cmdName)
	lower := strings.ToLower(name)
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		if strings.HasSuffix(lower, ext) {
			name = name[:len(name)-len(ext)]
			break
		}
	}
	return strings.TrimSpace(name)
}

func resolveCLIBinaryPathWithOptions(cmdName string, opts ComputeScannerOptions, excludeSubstr string) string {
	base := cliBaseName(cmdName)
	if base == "" {
		return ""
	}
	lookPath := opts.LookPathFn
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	lookNames := []string{base, base + ".exe", base + ".cmd", base + ".bat"}
	env := opts.Env
	nvmSymlink := getEnvWithOverride(opts, "NVM_SYMLINK")
	programFiles := getEnvWithOverride(opts, "ProgramFiles")

	var searchDirs []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d != "" {
			searchDirs = append(searchDirs, d)
		}
	}
	if strings.TrimSpace(env.LocalAppData) != "" {
		addDir(filepath.Join(env.LocalAppData, "codebuddy", "bin"))
	}
	if strings.TrimSpace(env.UserProfile) != "" {
		addDir(filepath.Join(env.UserProfile, ".local", "bin"))
		addDir(filepath.Join(env.UserProfile, ".claude", "local"))
	}
	if strings.TrimSpace(env.AppData) != "" {
		addDir(filepath.Join(env.AppData, "npm"))
	}
	if strings.TrimSpace(env.LocalAppData) != "" {
		addDir(filepath.Join(env.LocalAppData, "Programs", "claude-code"))
		addDir(filepath.Join(env.LocalAppData, "Volta", "bin"))
	}
	if strings.TrimSpace(env.UserProfile) != "" {
		addDir(filepath.Join(env.UserProfile, "scoop", "shims"))
	}
	addDir(nvmSymlink)
	if programFiles != "" {
		addDir(filepath.Join(programFiles, "nodejs"))
	}

	exts := []string{".exe", ".cmd", ".bat"}
	candidates := make([]string, 0, len(searchDirs)*len(exts))
	for _, dir := range searchDirs {
		for _, ext := range exts {
			candidates = append(candidates, filepath.Join(dir, base+ext))
		}
	}
	resolved := resolveCLIBinary(lookPath, lookNames, candidates, excludeSubstr)
	if resolved != "" {
		if abs, err := filepath.Abs(resolved); err == nil {
			return abs
		}
	}
	return resolved
}

func resolveEngineBinaryPath(engine ComputeEngineInfo) string {
	p := strings.TrimSpace(engine.BinaryPath)
	if p == "" {
		p = strings.TrimSpace(engine.CommandPath)
	}
	if p != "" && (strings.Contains(p, `\`) || strings.Contains(p, `/`)) {
		return p
	}
	var cmdNames []string
	switch strings.ToLower(strings.TrimSpace(engine.ID)) {
	case "claude-cli":
		cmdNames = []string{"claude"}
	case "codex-cli":
		cmdNames = []string{"codex"}
	case "gemini-cli":
		cmdNames = []string{"gemini"}
	case "codebuddy-cli":
		cmdNames = []string{"codebuddy", "cbc"}
	}
	for _, cmdName := range cmdNames {
		if found := resolveCLIBinaryPath(cmdName); found != "" {
			return found
		}
	}
	return p
}

func resolveCLIBinary(lookPath func(string) (string, error), names []string, candidates []string, excludeSubstr string) string {
	isExcluded := func(p string) bool {
		if excludeSubstr == "" {
			return false
		}
		return strings.Contains(strings.ToLower(filepath.Clean(p)), strings.ToLower(excludeSubstr))
	}
	if lookPath != nil {
		for _, name := range names {
			if p, err := lookPath(name); err == nil && strings.TrimSpace(p) != "" && !isExcluded(p) && fileExists(p) {
				return p
			}
		}
	}
	for _, cand := range candidates {
		if strings.TrimSpace(cand) == "" || isExcluded(cand) {
			continue
		}
		if fileExists(cand) {
			return cand
		}
	}
	return ""
}

func jsonFileHasAnyKey(path string, keys ...string) bool {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 2 {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(stripUTF8BOM(data), &m); err != nil || len(m) == 0 {
		return false
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch tv := v.(type) {
			case string:
				if strings.TrimSpace(tv) != "" {
					return true
				}
			case map[string]any:
				if len(tv) > 0 {
					return true
				}
			default:
				return true
			}
		}
	}
	return false
}

func nonEmptyJSONFile(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	trimmed := bytes.TrimSpace(stripUTF8BOM(data))
	return len(trimmed) > 2 && string(trimmed) != "{}"
}

func probeClaudeCLI(opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	// Exclude AnthropicClaude Desktop Electron GUI binary (AnthropicClaude\claude.exe is NOT Claude Code CLI)
	binPath := resolveCLIBinaryPathWithOptions("claude", opts, `\anthropicclaude\`)

	credFile := filepath.Join(env.UserProfile, ".claude", ".credentials.json")
	legacyCfg := filepath.Join(env.UserProfile, ".claude.json")
	authReady := nonEmptyJSONFile(credFile) ||
		jsonFileHasAnyKey(legacyCfg, "oauthAccount", "primaryApiKey", "claudeAiOauth", "apiKeyHelper") ||
		getEnvWithOverride(opts, "ANTHROPIC_API_KEY") != ""

	info := ComputeEngineInfo{
		ID:             "claude-cli",
		Label:          "Claude Code (官方 CLI)",
		Kind:           "cli",
		Tier:           "strong",
		SupportsVision: EngineSupportsVision("claude-cli", ""),
		Installed:      binPath != "",
		AuthReady:   authReady,
		Ready:       binPath != "" && authReady,
		CommandPath: binPath,
		BinaryPath:  binPath,
		InstallCmd:  "irm https://claude.ai/install.ps1 | iex",
		LoginCmd:    "claude",
	}
	switch {
	case info.Ready:
		info.Detail = "官方 CLI 与登录凭证已就绪 (" + filepath.Base(binPath) + ")"
	case info.Installed && !info.AuthReady:
		info.Detail = "已安装 CLI，尚未检测到登录态（请终端运行 claude 登录）"
	default:
		info.Detail = "未检测到 Claude Code CLI"
	}
	return info
}

func probeCodexCLI(opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := resolveCLIBinaryPathWithOptions("codex", opts, "")
	authFile := filepath.Join(env.UserProfile, ".codex", "auth.json")
	authReady := nonEmptyJSONFile(authFile) || getEnvWithOverride(opts, "OPENAI_API_KEY") != ""

	info := ComputeEngineInfo{
		ID:             "codex-cli",
		Label:          "OpenAI Codex (官方 CLI)",
		Kind:           "cli",
		Tier:           "strong",
		SupportsVision: EngineSupportsVision("codex-cli", ""),
		Installed:      binPath != "",
		AuthReady:   authReady,
		Ready:       binPath != "" && authReady,
		CommandPath: binPath,
		BinaryPath:  binPath,
		InstallCmd:  "npm i -g @openai/codex",
		LoginCmd:    "codex",
	}
	switch {
	case info.Ready:
		info.Detail = "官方 CLI 与登录凭证已就绪 (" + filepath.Base(binPath) + ")"
	case info.Installed && !info.AuthReady:
		info.Detail = "已安装 CLI，尚未检测到登录态（请终端运行 codex 登录）"
	default:
		info.Detail = "未检测到 OpenAI Codex CLI"
	}
	return info
}

func probeGeminiCLI(opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := resolveCLIBinaryPathWithOptions("gemini", opts, "")
	oauthFile := filepath.Join(env.UserProfile, ".gemini", "oauth_creds.json")
	acctFile := filepath.Join(env.UserProfile, ".gemini", "google_accounts.json")
	authReady := nonEmptyJSONFile(oauthFile) ||
		nonEmptyJSONFile(acctFile) ||
		getEnvWithOverride(opts, "GEMINI_API_KEY") != "" ||
		getEnvWithOverride(opts, "GOOGLE_API_KEY") != ""

	info := ComputeEngineInfo{
		ID:             "gemini-cli",
		Label:          "Gemini CLI (官方 CLI)",
		Kind:           "cli",
		Tier:           "fast",
		SupportsVision: EngineSupportsVision("gemini-cli", ""),
		Installed:      binPath != "",
		AuthReady:   authReady,
		Ready:       binPath != "" && authReady,
		CommandPath: binPath,
		BinaryPath:  binPath,
		InstallCmd:  "npm i -g @google/gemini-cli",
		LoginCmd:    "gemini",
	}
	switch {
	case info.Ready:
		info.Detail = "官方 CLI 与登录凭证已就绪 (" + filepath.Base(binPath) + ")"
	case info.Installed && !info.AuthReady:
		info.Detail = "已安装 CLI，尚未检测到登录态（请终端运行 gemini 登录）"
	default:
		info.Detail = "未检测到 Gemini CLI"
	}
	return info
}

func probeCodeBuddyCLI(opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := resolveCLIBinaryPathWithOptions("codebuddy", opts, "")
	if binPath == "" {
		binPath = resolveCLIBinaryPathWithOptions("cbc", opts, "")
	}

	cfgDir := getEnvWithOverride(opts, "CODEBUDDY_CONFIG_DIR")
	if cfgDir == "" && strings.TrimSpace(env.UserProfile) != "" {
		cfgDir = filepath.Join(env.UserProfile, ".codebuddy")
	}

	authReady := getEnvWithOverride(opts, "CODEBUDDY_API_KEY") != "" ||
		getEnvWithOverride(opts, "CODEBUDDY_AUTH_TOKEN") != ""
	if !authReady && cfgDir != "" {
		authReady = nonEmptyJSONFile(filepath.Join(cfgDir, "auth.json")) ||
			nonEmptyJSONFile(filepath.Join(cfgDir, "credentials.json")) ||
			nonEmptyJSONFile(filepath.Join(cfgDir, ".credentials.json")) ||
			nonEmptyJSONFile(filepath.Join(cfgDir, "config.json")) ||
			nonEmptyJSONFile(filepath.Join(cfgDir, "settings.json")) ||
			jsonFileHasAnyKey(filepath.Join(cfgDir, "models.json"), "models", "availableModels")
	}
	if !authReady && strings.TrimSpace(env.UserProfile) != "" {
		authReady = jsonFileHasAnyKey(
			filepath.Join(env.UserProfile, ".codebuddy.json"),
			"oauthAccount", "account", "user", "token", "accessToken", "apiKey", "auth",
		)
	}
	if !authReady && strings.TrimSpace(env.AppData) != "" {
		authReady = nonEmptyJSONFile(filepath.Join(env.AppData, "CodeBuddy", "auth.json"))
	}
	if !authReady && strings.TrimSpace(env.LocalAppData) != "" {
		authReady = nonEmptyJSONFile(filepath.Join(env.LocalAppData, "CodeBuddy", "auth.json"))
	}

	discoveredModels, defaultModel := discoverCodeBuddyModels(cfgDir, env.UserProfile)

	info := ComputeEngineInfo{
		ID:             "codebuddy-cli",
		Label:          "CodeBuddy (官方 CLI)",
		Kind:           "cli",
		Tier:           "fast",
		Model:          defaultModel,
		Models:         discoveredModels,
		SupportsVision: EngineSupportsVision("codebuddy-cli", defaultModel),
		Installed:      binPath != "",
		AuthReady:   authReady,
		Ready:       binPath != "" && authReady,
		CommandPath: binPath,
		BinaryPath:  binPath,
		InstallCmd:  "irm https://www.codebuddy.cn/cli/install.ps1 | iex",
		LoginCmd:    "codebuddy",
	}
	switch {
	case info.Ready:
		if len(info.Models) > 0 {
			info.Detail = fmt.Sprintf("官方 CLI 与登录凭证已就绪 (%s · %d 个模型)", filepath.Base(binPath), len(info.Models))
		} else {
			info.Detail = "官方 CLI 与登录凭证已就绪 (" + filepath.Base(binPath) + ")"
		}
	case info.Installed && !info.AuthReady:
		info.Detail = "已安装 CLI，尚未检测到登录态（请终端运行 codebuddy 登录或配置 CODEBUDDY_API_KEY）"
	default:
		info.Detail = "未检测到 CodeBuddy CLI (@tencent-ai/codebuddy-code)"
	}
	return info
}

// sanitizeCodeBuddyModelID validates and normalizes a discovered CodeBuddy sub-model ID.
// Rejects whitespace, control chars, path traversal, or shell metacharacters.
func sanitizeCodeBuddyModelID(raw string) string {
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

// discoverCodeBuddyModels reads local official CodeBuddy config files (~/.codebuddy/models.json,
// settings.json, config.json, and ~/.codebuddy.json) to dynamically discover available sub-models.
func discoverCodeBuddyModels(cfgDir, userProfile string) ([]string, string) {
	seen := make(map[string]struct{})
	var out []string
	addModel := func(raw string) {
		clean := sanitizeCodeBuddyModelID(raw)
		if clean == "" {
			return
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}

	readJSONMap := func(path string) map[string]any {
		if strings.TrimSpace(path) == "" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) < 2 {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal(stripUTF8BOM(data), &m); err != nil {
			return nil
		}
		return m
	}

	extractListFromMap := func(m map[string]any) (whitelist []string, defined []string) {
		if m == nil {
			return nil, nil
		}
		if rawAvail, ok := m["availableModels"].([]any); ok {
			for _, item := range rawAvail {
				if s, ok := item.(string); ok {
					whitelist = append(whitelist, s)
				}
			}
		}
		if rawModels, ok := m["models"].([]any); ok {
			for _, item := range rawModels {
				switch v := item.(type) {
				case string:
					defined = append(defined, v)
				case map[string]any:
					if id, ok := v["id"].(string); ok && strings.TrimSpace(id) != "" {
						defined = append(defined, id)
					} else if name, ok := v["model"].(string); ok && strings.TrimSpace(name) != "" {
						defined = append(defined, name)
					}
				}
			}
		}
		return whitelist, defined
	}

	extractDefaultFromMap := func(m map[string]any) string {
		if m == nil {
			return ""
		}
		for _, key := range []string{"defaultModel", "model", "selectedModel", "currentModel"} {
			if s, ok := m[key].(string); ok {
				if clean := sanitizeCodeBuddyModelID(s); clean != "" {
					return clean
				}
			}
		}
		return ""
	}

	defaultModel := ""
	if strings.TrimSpace(cfgDir) != "" {
		if modelsDoc := readJSONMap(filepath.Join(cfgDir, "models.json")); modelsDoc != nil {
			wl, defs := extractListFromMap(modelsDoc)
			if len(wl) > 0 {
				for _, id := range wl {
					addModel(id)
				}
			} else {
				for _, id := range defs {
					addModel(id)
				}
			}
			if defaultModel == "" {
				defaultModel = extractDefaultFromMap(modelsDoc)
			}
		}
		for _, fname := range []string{"settings.json", "config.json"} {
			if doc := readJSONMap(filepath.Join(cfgDir, fname)); doc != nil {
				if defaultModel == "" {
					defaultModel = extractDefaultFromMap(doc)
				}
				wl, defs := extractListFromMap(doc)
				for _, id := range wl {
					addModel(id)
				}
				for _, id := range defs {
					addModel(id)
				}
			}
		}
	}
	if strings.TrimSpace(userProfile) != "" {
		if doc := readJSONMap(filepath.Join(userProfile, ".codebuddy.json")); doc != nil {
			if defaultModel == "" {
				defaultModel = extractDefaultFromMap(doc)
			}
			wl, defs := extractListFromMap(doc)
			for _, id := range wl {
				addModel(id)
			}
			for _, id := range defs {
				addModel(id)
			}
		}
	}
	if defaultModel != "" {
		addModel(defaultModel)
	} else if len(out) > 0 {
		defaultModel = out[0]
	}
	return out, defaultModel
}

var launchCLILoginTerminalHook func(title, binPath string) error

// OfficialCLIOnboardingInfo returns the official white-box install & login commands for a CLI engine ID.
func OfficialCLIOnboardingInfo(engineID string) (label, installCmd, loginCmd string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(engineID)) {
	case "claude-cli":
		return "Claude Code", "irm https://claude.ai/install.ps1 | iex", "claude", true
	case "codex-cli":
		return "OpenAI Codex", "npm i -g @openai/codex", "codex", true
	case "gemini-cli":
		return "Gemini CLI", "npm i -g @google/gemini-cli", "gemini", true
	case "codebuddy-cli":
		return "CodeBuddy", "irm https://www.codebuddy.cn/cli/install.ps1 | iex", "codebuddy", true
	default:
		return "", "", "", false
	}
}

// LaunchCLILoginTerminal opens a visible Windows terminal window running the official CLI binary
// so the user can complete interactive OAuth/login cleanly with zero hidden state.
func LaunchCLILoginTerminal(engine ComputeEngineInfo) error {
	label, _, _, ok := OfficialCLIOnboardingInfo(engine.ID)
	if !ok {
		return fmt.Errorf("不支持的官方 CLI 引擎：%s", engine.ID)
	}
	binPath := resolveEngineBinaryPath(engine)
	if strings.TrimSpace(binPath) == "" {
		return fmt.Errorf("%s CLI 尚未安装，请先复制官方安装命令完成安装", label)
	}
	title := fmt.Sprintf("Cairn - %s Login", label)
	if launchCLILoginTerminalHook != nil {
		return launchCLILoginTerminalHook(title, binPath)
	}
	// Safely launch a visible interactive cmd.exe window with quoted binary path.
	cmd := exec.Command("cmd.exe", "/C", "start", title, "cmd.exe", "/K", fmt.Sprintf(`"%s"`, binPath))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	return cmd.Start()
}

// GetCodeBuddySandboxDir returns a dedicated empty working directory for CodeBuddy CLI
// (%LOCALAPPDATA%\Cairn\codebuddy-sandbox), preventing the agent from scanning %TEMP% or user repos.
func GetCodeBuddySandboxDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		} else {
			base = os.TempDir()
		}
	}
	dir := filepath.Join(base, "Cairn", "codebuddy-sandbox")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return os.TempDir()
	}
	return dir
}

// buildCodeBuddyCLIArgs constructs deterministic flags for official `@tencent-ai/codebuddy-code` CLI.
// Uses headless print mode (`-p --output-format text`) with stdin prompt delivery and optional `--model`.
func buildCodeBuddyCLIArgs(cliModel string) []string {
	args := []string{"-p", "--output-format", "text"}
	m := strings.TrimSpace(cliModel)
	if m != "" && !strings.EqualFold(m, "auto") && !strings.EqualFold(m, "codebuddy-auto") {
		args = append(args, "--model", m)
	}
	return args
}

// buildCodeBuddyCLIGatewayArgs constructs deterministic flags for OpenAI gateway calls to
// official `@tencent-ai/codebuddy-code` CLI.
// Streaming uses `-p --output-format stream-json --include-partial-messages` for real-time token deltas & usage;
// non-streaming uses `-p --output-format json` to capture real token usage cleanly.
// Always caps `--max-turns 1` and adds `--tools ""` when disableTools is true so long questions
// never trigger multi-turn agentic disk-scanning loops.
func buildCodeBuddyCLIGatewayArgs(stream bool, cliModel string, disableTools bool) []string {
	var args []string
	if stream {
		args = []string{"-p", "--output-format", "stream-json", "--include-partial-messages", "--max-turns", "1"}
	} else {
		args = []string{"-p", "--output-format", "json", "--max-turns", "1"}
	}
	if disableTools {
		args = append(args, "--tools", "")
	}
	m := strings.TrimSpace(cliModel)
	if m != "" && !strings.EqualFold(m, "auto") && !strings.EqualFold(m, "codebuddy-auto") {
		args = append(args, "--model", m)
	}
	return args
}

func probeOllamaHTTP(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	base := strings.TrimRight(opts.OllamaBaseURL, "/")
	info := ComputeEngineInfo{
		ID:          "ollama",
		Label:       "Ollama (本地模型)",
		Kind:        "local_http",
		Tier:        "fast",
		CommandPath: base,
	}
	reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/api/tags", nil)
	if err != nil {
		info.Detail = "本地 11434 端口未运行"
		return info
	}
	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		info.Detail = "本地 11434 端口未启动"
		return info
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		info.Detail = fmt.Sprintf("Ollama 响应异常 (HTTP %d)", resp.StatusCode)
		return info
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	_ = json.Unmarshal(body, &parsed)
	info.Installed = true
	for _, m := range parsed.Models {
		if n := strings.TrimSpace(m.Name); n != "" {
			info.Models = append(info.Models, n)
		}
	}
	if len(info.Models) > 0 {
		info.Model = info.Models[0]
		info.SupportsVision = EngineSupportsVision(info.ID, info.Model)
		info.AuthReady = true
		info.Ready = true
		info.Detail = fmt.Sprintf("已就绪 · %d 个模型（默认 %s）", len(info.Models), info.Model)
	} else {
		info.Detail = "Ollama 已运行，但尚未下载本地模型 (ollama pull)"
	}
	return info
}

func probeLMStudioHTTP(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	base := strings.TrimRight(opts.LMStudioBaseURL, "/")
	info := ComputeEngineInfo{
		ID:          "lm-studio",
		Label:       "LM Studio (本地模型)",
		Kind:        "local_http",
		Tier:        "fast",
		CommandPath: base,
	}
	reqCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		info.Detail = "本地 1234 端口未运行"
		return info
	}
	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		info.Detail = "本地 1234 端口未启动"
		return info
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		info.Detail = fmt.Sprintf("LM Studio 响应异常 (HTTP %d)", resp.StatusCode)
		return info
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &parsed)
	info.Installed = true
	for _, m := range parsed.Data {
		if id := strings.TrimSpace(m.ID); id != "" {
			info.Models = append(info.Models, id)
		}
	}
	if len(info.Models) > 0 {
		info.Model = info.Models[0]
		info.SupportsVision = EngineSupportsVision(info.ID, info.Model)
		info.AuthReady = true
		info.Ready = true
		info.Detail = fmt.Sprintf("已就绪 · %d 个模型（默认 %s）", len(info.Models), info.Model)
	} else {
		info.Detail = "LM Studio 服务已开启，但尚未加载模型"
	}
	return info
}

func customOpenAIEndpointURL(baseURL, suffix string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(strings.ToLower(base), "/v1") {
		return base + suffix
	}
	return base + "/v1" + suffix
}

func probeCustomOpenAIHTTP(ctx context.Context, ep CustomLocalAIEndpoint, client *http.Client) ComputeEngineInfo {
	id := "custom-" + ep.ID
	info := ComputeEngineInfo{
		ID:          id,
		Label:       ep.Name + " (本地 API)",
		Kind:        "custom_http",
		Tier:        NormalizeCustomAIEndpointTier(ep.Tier),
		Model:       strings.TrimSpace(ep.Model),
		CommandPath: ep.BaseURL,
		APIKey:      ep.APIKey,
	}
	if client == nil {
		client = &http.Client{
			Timeout:   600 * time.Millisecond,
			Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		}
	}
	// Clone client with redirect disabled to prevent 3xx SSRF/header-leak redirects.
	noRedirClient := *client
	noRedirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	reqCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()

	modelsURL := customOpenAIEndpointURL(ep.BaseURL, "/models")
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, modelsURL, nil)
	if err != nil {
		info.Detail = "地址格式无效"
		return info
	}
	if strings.TrimSpace(ep.APIKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(ep.APIKey))
	}
	resp, err := noRedirClient.Do(req)
	if err != nil {
		info.Detail = "本地端点暂不可达"
		return info
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		info.Installed = true
		info.Detail = fmt.Sprintf("鉴权失败 (HTTP %d)，请检查 API Key", resp.StatusCode)
		return info
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Some OpenAI-compatible servers omit /v1/models; if a model is explicitly configured, treat as reachable when HTTP responds.
		if info.Model != "" && resp.StatusCode == http.StatusNotFound {
			info.Installed = true
			info.AuthReady = true
			info.Ready = true
			info.SupportsVision = EngineSupportsVision(info.ID, info.Model)
			info.Models = []string{info.Model}
			info.Detail = fmt.Sprintf("已配置端点（默认模型 %s）", info.Model)
			return info
		}
		info.Installed = true
		info.Detail = fmt.Sprintf("端点响应异常 (HTTP %d)", resp.StatusCode)
		return info
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &parsed)
	info.Installed = true
	for _, m := range parsed.Data {
		if mid := strings.TrimSpace(m.ID); mid != "" {
			info.Models = append(info.Models, mid)
		}
	}
	if info.Model == "" && len(info.Models) > 0 {
		info.Model = info.Models[0]
	} else if info.Model != "" {
		found := false
		for _, m := range info.Models {
			if strings.EqualFold(m, info.Model) {
				found = true
				break
			}
		}
		if !found {
			info.Models = append([]string{info.Model}, info.Models...)
		}
	}
	if info.Model != "" {
		info.SupportsVision = EngineSupportsVision(info.ID, info.Model)
		info.AuthReady = true
		info.Ready = true
		info.Detail = fmt.Sprintf("已就绪 · %d 个模型（默认 %s）", len(info.Models), info.Model)
	} else {
		info.Detail = "端点已连通，请填写默认模型名称"
	}
	return info
}

// selectTargetComputeEngine resolves which ready engine & model should execute a job.
func selectTargetComputeEngine(job ComputeJobPayload, localPreferred string, engines []ComputeEngineInfo) (ComputeEngineInfo, string, error) {
	byID := make(map[string]ComputeEngineInfo, len(engines))
	var readyList []ComputeEngineInfo
	for _, e := range engines {
		byID[strings.ToLower(e.ID)] = e
		if e.Ready {
			readyList = append(readyList, e)
		}
	}
	if len(readyList) == 0 {
		return ComputeEngineInfo{}, "", fmt.Errorf("本机暂无已就绪的 AI 推理引擎（请安装登录 Claude Code / Codex / Gemini CLI / CodeBuddy CLI 或启动 Ollama / LM Studio）")
	}

	reqModel := strings.TrimSpace(job.RequestedModel)
	if idx := strings.Index(reqModel, ":"); idx > 0 {
		prefix := strings.ToLower(strings.TrimSpace(reqModel[:idx]))
		subModel := strings.TrimSpace(reqModel[idx+1:])
		if prefix == "codebuddy" || prefix == "cbc" {
			prefix = "codebuddy-cli"
		}
		if e, ok := byID[prefix]; ok && e.Ready {
			if subModel == "" {
				subModel = e.Model
			}
			return e, subModel, nil
		}
	}
	if reqModel != "" && !strings.EqualFold(reqModel, "auto") && !strings.EqualFold(reqModel, "cairn-auto") {
		lookup := strings.ToLower(reqModel)
		if lookup == "codebuddy" || lookup == "codebuddy-auto" || lookup == "cbc" {
			lookup = "codebuddy-cli"
		}
		if e, ok := byID[lookup]; ok && e.Ready {
			return e, e.Model, nil
		}
	}

	for _, pref := range []string{job.PreferredEngine, localPreferred} {
		norm := NormalizePreferredComputeEngine(pref)
		if norm != DefaultPreferredComputeEngine {
			if e, ok := byID[norm]; ok && e.Ready {
				return e, e.Model, nil
			}
		}
	}

	// Deterministic priority order: official subscription CLIs -> local GPU/CPU engines
	priority := []string{"claude-cli", "codex-cli", "gemini-cli", "codebuddy-cli", "ollama", "lm-studio"}
	for _, id := range priority {
		if e, ok := byID[id]; ok && e.Ready {
			return e, e.Model, nil
		}
	}
	return readyList[0], readyList[0].Model, nil
}

func buildJobChatMessages(job ComputeJobPayload) []ComputeChatMessage {
	var msgs []ComputeChatMessage
	sys := strings.TrimSpace(job.SystemPrompt)
	hasSys := false
	for _, m := range job.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if role == "system" {
			hasSys = true
		}
		if role == "" {
			role = "user"
		}
		msgs = append(msgs, ComputeChatMessage{Role: role, Content: content})
	}
	if sys != "" && !hasSys {
		msgs = append([]ComputeChatMessage{{Role: "system", Content: sys}}, msgs...)
	}
	if len(msgs) == 0 || (strings.TrimSpace(job.Prompt) != "" && len(job.Messages) == 0) {
		p := strings.TrimSpace(job.Prompt)
		if p != "" {
			msgs = append(msgs, ComputeChatMessage{Role: "user", Content: p})
		}
	}
	return msgs
}

func flattenJobPromptForCLI(job ComputeJobPayload) string {
	var sb strings.Builder
	sb.WriteString("[成蹊路由器白盒诊断协处理任务：请仅根据以下输入输出纯文本分析回答，不要执行或修改任何本地文件]\n\n")
	msgs := buildJobChatMessages(job)
	if len(msgs) > 0 {
		for _, m := range msgs {
			switch m.Role {
			case "system":
				sb.WriteString("【系统要求】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			case "assistant":
				sb.WriteString("【历史回复】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			default:
				sb.WriteString("【问题内容】\n")
				sb.WriteString(m.Content)
				sb.WriteString("\n\n")
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return strings.TrimSpace(sb.String() + "\n" + strings.TrimSpace(job.Prompt))
}

func summarizeSingleLine(s string, maxRunes int) string {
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

// ExecuteComputeJob executes a single sanitized router or self-test job on the selected ready engine.
// Prompts are piped strictly over stdin (zero command-line injection risk, hidden window CREATE_NO_WINDOW).
func ExecuteComputeJob(ctx context.Context, nodeID string, job ComputeJobPayload, localPreferred string, engines []ComputeEngineInfo, httpClient *http.Client) ComputeJobResult {
	start := time.Now()
	res := ComputeJobResult{
		NodeID: nodeID,
		JobID:  job.JobID,
	}

	engine, chosenModel, err := selectTargetComputeEngine(job, localPreferred, engines)
	if err != nil {
		res.OK = false
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.EngineUsed = engine.ID
	res.ModelUsed = chosenModel

	timeoutMs := job.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 45000
	}
	if timeoutMs < 4000 {
		timeoutMs = 4000
	}
	if timeoutMs > 90000 {
		timeoutMs = 90000
	}
	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var content string
	switch engine.ID {
	case "claude-cli":
		content, err = runNonInteractiveCLI(execCtx, resolveEngineBinaryPath(engine), []string{"-p", "--output-format", "text"}, flattenJobPromptForCLI(job))
	case "codex-cli":
		content, err = runNonInteractiveCLI(execCtx, resolveEngineBinaryPath(engine), []string{"exec", "--skip-git-repo-check", "-"}, flattenJobPromptForCLI(job))
	case "gemini-cli":
		content, err = runNonInteractiveCLI(execCtx, resolveEngineBinaryPath(engine), []string{"-p", "请根据标准输入内容直接给出简洁纯文本回答。"}, flattenJobPromptForCLI(job))
	case "codebuddy-cli":
		cbBin := resolveEngineBinaryPath(engine)
		cbPrompt := flattenJobPromptForCLI(job)
		cbArgs := append(buildCodeBuddyCLIArgs(chosenModel), "--max-turns", "1", "--tools", "")
		content, err = runNonInteractiveCLIInDir(execCtx, cbBin, cbArgs, cbPrompt, GetCodeBuddySandboxDir())
		if err != nil && execCtx.Err() == nil && isCodeBuddyStructuredFlagError(err) {
			err = fmt.Errorf("codebuddy-cli 在无工具隔离模式下不支持 --tools \"\" 参数，安全护栏已拒绝降级执行（fail-closed）：%w", err)
		}
	case "ollama":
		content, err = runOllamaChat(execCtx, engine.CommandPath, chosenModel, buildJobChatMessages(job), httpClient)
	case "lm-studio":
		content, err = runLMStudioChat(execCtx, engine.CommandPath, chosenModel, buildJobChatMessages(job), httpClient)
	default:
		if engine.Kind == "custom_http" || strings.HasPrefix(strings.ToLower(engine.ID), "custom-") {
			content, _, err = runCustomOpenAIChat(execCtx, engine.CommandPath, engine.APIKey, chosenModel, buildJobChatMessages(job), httpClient)
		} else {
			err = fmt.Errorf("不支持的推理引擎 %s", engine.ID)
		}
	}

	res.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		res.OK = false
		res.Error = summarizeSingleLine(err.Error(), 200)
		return res
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		res.OK = false
		res.Error = "本地引擎返回空内容"
		return res
	}
	res.OK = true
	res.Content = trimmed
	return res
}

func runNonInteractiveCLI(ctx context.Context, binPath string, staticArgs []string, stdinPrompt string) (string, error) {
	return runNonInteractiveCLIInDir(ctx, binPath, staticArgs, stdinPrompt, os.TempDir())
}

func runNonInteractiveCLIInDir(ctx context.Context, binPath string, staticArgs []string, stdinPrompt string, workDir string) (string, error) {
	if strings.TrimSpace(binPath) == "" {
		return "", fmt.Errorf("CLI 路径为空")
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = os.TempDir()
	}
	cmd := exec.CommandContext(ctx, binPath, staticArgs...)
	cmd.Dir = workDir
	cmd.Stdin = strings.NewReader(stdinPrompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW: zero console flash
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	outStr := strings.TrimSpace(string(stripUTF8BOM(stdout.Bytes())))
	errStr := strings.TrimSpace(string(stripUTF8BOM(stderr.Bytes())))

	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("本地 CLI 推理超时")
		}
		if errStr != "" {
			return "", fmt.Errorf("%v: %s", err, summarizeSingleLine(errStr, 160))
		}
		if outStr != "" {
			return "", fmt.Errorf("%v: %s", err, summarizeSingleLine(outStr, 160))
		}
		return "", err
	}
	if outStr == "" && errStr != "" {
		return errStr, nil
	}
	return outStr, nil
}

func runOllamaChat(ctx context.Context, baseURL, model string, msgs []ComputeChatMessage, client *http.Client) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("Ollama 未指定可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/api/chat", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Ollama HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		Response string `json:"response"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if strings.TrimSpace(parsed.Message.Content) != "" {
		return strings.TrimSpace(parsed.Message.Content), nil
	}
	return strings.TrimSpace(parsed.Response), nil
}

func runLMStudioChat(ctx context.Context, baseURL, model string, msgs []ComputeChatMessage, client *http.Client) (string, error) {
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("LM Studio 未加载可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("LM Studio HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	if len(parsed.Choices) > 0 {
		return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
	}
	return "", fmt.Errorf("LM Studio 未返回 choices")
}

// runCustomOpenAIChat calls any local OpenAI-compatible /v1/chat/completions endpoint
// with Proxy: nil strictly enforced to prevent OS proxy loopbacks.
func runCustomOpenAIChat(ctx context.Context, baseURL, apiKey, model string, msgs []ComputeChatMessage, client *http.Client) (string, ClaudeTokenUsage, error) {
	if strings.TrimSpace(model) == "" {
		return "", ClaudeTokenUsage{}, fmt.Errorf("自定义本地 API 未指定可用模型")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	noRedirClient := *client
	noRedirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	payload := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   false,
	}
	b, _ := json.Marshal(payload)
	chatURL := customOpenAIEndpointURL(baseURL, "/chat/completions")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatURL, bytes.NewReader(b))
	if err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(apiKey) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(apiKey))
	}
	resp, err := noRedirClient.Do(req)
	if err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", ClaudeTokenUsage{}, fmt.Errorf("HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 140))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", ClaudeTokenUsage{}, err
	}
	usage := ClaudeTokenUsage{
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
	}
	if len(parsed.Choices) > 0 {
		return strings.TrimSpace(parsed.Choices[0].Message.Content), usage, nil
	}
	return "", usage, fmt.Errorf("自定义本地 API 未返回 choices")
}

// ComputeBridgeManager manages engine scanning, white-box authorization state,
// outbound router heartbeat + long-poll job execution, and the 10-entry audit ring buffer.
type ComputeBridgeManager struct {
	mu                  sync.Mutex
	nodeID              string
	deviceName          string
	scannerOpts         ComputeScannerOptions
	heartbeatInterval   time.Duration
	pollWaitMs          int
	cancel              context.CancelFunc
	done                chan struct{}
	wakeCh              chan struct{}
	pollWakeCh          chan struct{}
	creds               *PairingCache
	clientOverride      *RouterClient
	getConfig           func() (authorized bool, preferredEngine string)
	getShareScope       func() string
	getGatewayInfo      func(engines []ComputeEngineInfo) ComputeGatewayHeartbeatInfo
	engines             []ComputeEngineInfo
	scannedAt           string
	supported           bool
	connected           bool
	draining            bool
	drainingReason      string
	drainingAt          time.Time
	routerPreferDesktop bool
	lastHeartbeatAt     string
	lastError           string
	completedJobs       int
	failedJobs          int
	auditLogs           []ComputeAuditRecord
}

func NewComputeBridgeManager(nodeID, deviceName string, getConfig func() (bool, string)) *ComputeBridgeManager {
	if strings.TrimSpace(nodeID) == "" {
		nodeID = DefaultClientID()
	}
	if strings.TrimSpace(deviceName) == "" {
		deviceName = HostDisplayName()
	}
	return &ComputeBridgeManager{
		nodeID:            nodeID,
		deviceName:        deviceName,
		scannerOpts:       defaultComputeScannerOptions(),
		heartbeatInterval: DefaultComputeHeartbeatEvery,
		pollWaitMs:        DefaultComputePollWaitMs,
		wakeCh:            make(chan struct{}, 1),
		pollWakeCh:        make(chan struct{}, 1),
		getConfig:         getConfig,
		supported:         true,
		engines:           []ComputeEngineInfo{},
		auditLogs:         []ComputeAuditRecord{},
	}
}

func (m *ComputeBridgeManager) SetGatewayInfoProvider(fn func(engines []ComputeEngineInfo) ComputeGatewayHeartbeatInfo) {
	m.mu.Lock()
	m.getGatewayInfo = fn
	m.mu.Unlock()
}

func (m *ComputeBridgeManager) SetShareScopeProvider(fn func() string) {
	m.mu.Lock()
	m.getShareScope = fn
	m.mu.Unlock()
}

func (m *ComputeBridgeManager) effectiveShareScope(auth bool) string {
	m.mu.Lock()
	fn := m.getShareScope
	m.mu.Unlock()
	if fn != nil {
		return NormalizeComputeShareScope(fn(), auth)
	}
	return NormalizeComputeShareScope("", auth)
}

func (m *ComputeBridgeManager) SetCustomEndpoints(list []CustomLocalAIEndpoint) {
	norm := NormalizeCustomLocalAIEndpoints(list)
	m.mu.Lock()
	m.scannerOpts.CustomEndpoints = norm
	m.mu.Unlock()
}

func (m *ComputeBridgeManager) TriggerHeartbeatNow() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// NotifyPowerDraining immediately notifies the paired router that this desktop node is
// suspending or shutting down (draining: true, offline: true) so the router can fail over
// to its lightweight API in 0 seconds instead of waiting for heartbeat TTL expiry.
func (m *ComputeBridgeManager) NotifyPowerDraining(ctx context.Context, reason string) error {
	r := strings.TrimSpace(reason)
	if r == "" {
		r = "suspend"
	}
	m.mu.Lock()
	// Idempotent deduplication: avoid double-blocking when WM_QUERYENDSESSION and app shutdown fire back-to-back.
	if m.draining && time.Since(m.drainingAt) < 5*time.Second {
		m.mu.Unlock()
		return nil
	}
	m.draining = true
	m.drainingReason = r
	m.drainingAt = time.Now()
	var creds *PairingCache
	if m.creds != nil {
		cp := *m.creds
		creds = &cp
	}
	override := m.clientOverride
	engines := make([]ComputeEngineInfo, len(m.engines))
	copy(engines, m.engines)
	m.mu.Unlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return nil
	}
	baseCtx := ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	rc := m.routerClient(*creds, override)

	// Priority 1: call dedicated POST /api/ai-butler/compute-node/offline with bounded 800ms timeout.
	offlineURL := rc.baseURL() + "/api/ai-butler/compute-node/offline"
	offlinePayload := ComputeNodeOfflinePayload{
		NodeID:        m.nodeID,
		DeviceName:    m.deviceName,
		Version:       AppVersion,
		Reason:        r,
		OfflineReason: r,
		Draining:      true,
		Offline:       true,
	}
	offlineCtx, offlineCancel := context.WithTimeout(baseCtx, DefaultComputeOfflineTimeout)
	_, _, _, err := rc.doJSON(offlineCtx, http.MethodPost, offlineURL, creds.McpToken, offlinePayload, DefaultComputeOfflineTimeout)
	offlineCancel()
	if err == nil {
		return nil
	}
	// Compatibility fallback for older routers that return HTTP 404 or 405 on /offline.
	if !IsHTTPStatus(err, http.StatusNotFound) && !IsHTTPStatus(err, http.StatusMethodNotAllowed) {
		return err
	}

	hbURL := rc.baseURL() + "/api/ai-butler/compute-node/heartbeat"
	hbPayload := ComputeNodeHeartbeatPayload{
		NodeID:        m.nodeID,
		DeviceName:    m.deviceName,
		Version:       AppVersion,
		Authorized:    false,
		ShareScope:    m.effectiveShareScope(false),
		Draining:      true,
		Offline:       true,
		OfflineReason: r,
		Engines:       engines,
	}
	fbCtx, fbCancel := context.WithTimeout(baseCtx, DefaultComputeOfflineTimeout)
	_, _, _, fbErr := rc.doJSON(fbCtx, http.MethodPost, hbURL, creds.McpToken, hbPayload, DefaultComputeOfflineTimeout)
	fbCancel()
	if fbErr != nil && IsHTTPStatus(fbErr, http.StatusNotFound) {
		return nil
	}
	return fbErr
}

// NotifyPowerResumed clears the draining flag after OS wake (or cancelled shutdown) and immediately triggers a fresh heartbeat.
func (m *ComputeBridgeManager) NotifyPowerResumed() {
	m.mu.Lock()
	m.draining = false
	m.drainingReason = ""
	m.drainingAt = time.Time{}
	m.mu.Unlock()
	m.TriggerHeartbeatNow()
	m.NotifyConfigChanged()
}

func (m *ComputeBridgeManager) RefreshEngines(ctx context.Context) []ComputeEngineInfo {
	m.mu.Lock()
	opts := m.scannerOpts
	m.mu.Unlock()

	engines := ScanComputeEnginesWithOptions(ctx, opts)
	nowStr := time.Now().Format(time.RFC3339)

	m.mu.Lock()
	m.engines = engines
	m.scannedAt = nowStr
	m.mu.Unlock()
	return engines
}

func (m *ComputeBridgeManager) Status(ctx context.Context, rescan bool) ComputeBridgeStatus {
	m.mu.Lock()
	needScan := rescan || len(m.engines) == 0
	m.mu.Unlock()
	if needScan {
		m.RefreshEngines(ctx)
	}

	auth, pref := false, DefaultPreferredComputeEngine
	if m.getConfig != nil {
		auth, pref = m.getConfig()
	}
	shareScope := m.effectiveShareScope(auth)
	pref = NormalizePreferredComputeEngine(pref)

	m.mu.Lock()
	defer m.mu.Unlock()

	readyCnt := 0
	engCopy := make([]ComputeEngineInfo, len(m.engines))
	for i, e := range m.engines {
		engCopy[i] = e
		if e.Ready {
			readyCnt++
		}
	}
	logsCopy := make([]ComputeAuditRecord, len(m.auditLogs))
	copy(logsCopy, m.auditLogs)

	return ComputeBridgeStatus{
		ScannedAt:           m.scannedAt,
		NodeID:              m.nodeID,
		Authorized:          auth,
		ShareScope:          shareScope,
		PreferredEngine:     pref,
		Supported:           m.supported,
		Connected:           m.connected,
		Draining:            m.draining,
		DrainingReason:      m.drainingReason,
		RouterPreferDesktop: m.routerPreferDesktop,
		LastHeartbeatAt:     m.lastHeartbeatAt,
		LastError:           m.lastError,
		ReadyEngineCount:    readyCnt,
		CompletedJobs:       m.completedJobs,
		FailedJobs:          m.failedJobs,
		Engines:             engCopy,
		AuditLogs:           logsCopy,
	}
}

func (m *ComputeBridgeManager) EnginesSnapshot(ctx context.Context) []ComputeEngineInfo {
	m.mu.Lock()
	needScan := len(m.engines) == 0
	m.mu.Unlock()
	if needScan {
		return m.RefreshEngines(ctx)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]ComputeEngineInfo, len(m.engines))
	copy(out, m.engines)
	return out
}

func (m *ComputeBridgeManager) RecordExternalAudit(rec ComputeAuditRecord) {
	m.appendAuditLog(rec)
}

func (m *ComputeBridgeManager) appendAuditLog(rec ComputeAuditRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rec.OK {
		m.completedJobs++
	} else {
		m.failedJobs++
	}
	// Newest first, capped at MaxComputeAuditLogs (10)
	next := make([]ComputeAuditRecord, 0, MaxComputeAuditLogs)
	next = append(next, rec)
	for _, old := range m.auditLogs {
		if len(next) >= MaxComputeAuditLogs {
			break
		}
		next = append(next, old)
	}
	m.auditLogs = next
}

func (m *ComputeBridgeManager) NotifyConfigChanged() {
	select {
	case m.pollWakeCh <- struct{}{}:
	default:
	}
}

func (m *ComputeBridgeManager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	done := m.done
	m.cancel = nil
	m.done = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (m *ComputeBridgeManager) Start(creds PairingCache, clientOverride *RouterClient) {
	m.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	cp := creds
	m.mu.Lock()
	m.cancel = cancel
	m.done = done
	m.creds = &cp
	m.clientOverride = clientOverride
	m.supported = true
	m.mu.Unlock()

	go func() {
		defer close(done)
		m.runLoop(ctx, cp, clientOverride)
	}()
}

func (m *ComputeBridgeManager) routerClient(creds PairingCache, override *RouterClient) *RouterClient {
	if override != nil {
		return override
	}
	m.mu.Lock()
	rc := m.clientOverride
	m.mu.Unlock()
	if rc != nil {
		return rc
	}
	return NewRouterClientForCreds(creds)
}

func parseComputeJobFromMap(jm map[string]any) *ComputeJobPayload {
	if len(jm) == 0 {
		return nil
	}
	jobID := firstString(jm, "job_id", "id")
	if jobID == "" {
		return nil
	}
	b, err := json.Marshal(jm)
	if err != nil {
		return nil
	}
	var job ComputeJobPayload
	if err := json.Unmarshal(b, &job); err != nil {
		return nil
	}
	if job.JobID == "" {
		job.JobID = jobID
	}
	return &job
}

// SendHeartbeatOnce reports local engine capabilities and white-box authorization state to the paired router.
// If authorized and the router Piggybacks a pending_job in the heartbeat response, it executes and submits it immediately.
func (m *ComputeBridgeManager) SendHeartbeatOnce(ctx context.Context, creds PairingCache, override *RouterClient) error {
	if strings.TrimSpace(creds.McpToken) == "" {
		return nil
	}
	m.mu.Lock()
	draining := m.draining
	m.mu.Unlock()
	if draining {
		return nil
	}
	engines := m.RefreshEngines(ctx)
	for i := range engines {
		if !engines[i].SupportsVision {
			engines[i].SupportsVision = EngineSupportsVision(engines[i].ID, engines[i].Model)
		}
	}
	auth, pref := false, DefaultPreferredComputeEngine
	if m.getConfig != nil {
		auth, pref = m.getConfig()
	}
	shareScope := m.effectiveShareScope(auth)
	pref = NormalizePreferredComputeEngine(pref)
	wirePref := pref
	if wirePref == DefaultPreferredComputeEngine {
		wirePref = ""
	}

	rc := m.routerClient(creds, override)
	hbURL := rc.baseURL() + "/api/ai-butler/compute-node/heartbeat"
	payload := ComputeNodeHeartbeatPayload{
		NodeID:          m.nodeID,
		DeviceName:      m.deviceName,
		Version:         AppVersion,
		Authorized:      auth,
		ShareScope:      shareScope,
		PreferredEngine: wirePref,
		Engines:         engines,
	}

	m.mu.Lock()
	gwProvider := m.getGatewayInfo
	m.mu.Unlock()
	if gwProvider != nil {
		gwInfo := gwProvider(engines)
		if gwInfo.Enabled {
			payload.GatewayEnabled = true
			payload.GatewayPort = gwInfo.Port
			payload.GatewayEndpoints = gwInfo.Endpoints
			payload.GatewayModels = gwInfo.Models
			payload.GatewayCacheHitRate = gwInfo.CacheHitRate
			payload.GatewayCacheReadTokens = gwInfo.CacheReadTokens
			payload.GatewayTotalInputTokens = gwInfo.TotalInputTokens
			payload.GatewayTotalOutputTokens = gwInfo.TotalOutputTokens
			payload.GatewaySessionHits = gwInfo.SessionHits
			payload.GatewaySessionMisses = gwInfo.SessionMisses
			payload.GatewayCacheMissAlert = gwInfo.CacheMissAlert
			payload.GatewayEquivCostUSD = gwInfo.EquivCostUSD
			payload.GatewayCacheSavedUSD = gwInfo.CacheSavedUSD
			payload.GatewayWindow5hCostUSD = gwInfo.Window5hCostUSD
			payload.GatewayWindow5hSavedUSD = gwInfo.Window5hSavedUSD
			payload.GatewayWindow5hRequests = gwInfo.Window5hRequests
			payload.GatewayTodayCostUSD = gwInfo.TodayCostUSD
			payload.GatewayTodaySavedUSD = gwInfo.TodaySavedUSD
			payload.GatewayTodayRequests = gwInfo.TodayRequests
			if strings.TrimSpace(creds.McpToken) != "" {
				payload.GatewayToken = strings.TrimSpace(gwInfo.Token)
			}
		}
	}

	// Re-check draining right before sending online heartbeat to prevent TOCTOU overwrite
	// if OS suspend fired during RefreshEngines.
	m.mu.Lock()
	if m.draining {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()

	parsed, _, _, err := rc.doJSON(ctx, http.MethodPost, hbURL, creds.McpToken, payload, 6*time.Second)
	if err != nil {
		m.mu.Lock()
		if IsHTTPStatus(err, http.StatusNotFound) {
			m.supported = false
			m.connected = true
			m.lastError = ""
		} else {
			m.connected = false
			m.lastError = summarizeSingleLine(err.Error(), 120)
		}
		m.mu.Unlock()
		return err
	}

	inner := nestedPayload(parsed)
	preferDesktop, _ := mapBool(inner, "prefer_desktop_compute")

	m.mu.Lock()
	m.supported = true
	m.connected = true
	m.routerPreferDesktop = preferDesktop
	m.lastHeartbeatAt = time.Now().Format("15:04:05")
	m.lastError = ""
	m.mu.Unlock()

	if auth {
		if jm, ok := inner["pending_job"].(map[string]any); ok {
			if job := parseComputeJobFromMap(jm); job != nil {
				m.executeAndSubmitRouterJob(ctx, creds, rc, *job, pref, engines)
			}
		}
	}
	return nil
}

// PollAndExecuteOnce performs one outbound long-poll to GET /api/ai-butler/compute-node/poll when authorized.
func (m *ComputeBridgeManager) PollAndExecuteOnce(ctx context.Context, creds PairingCache, override *RouterClient) (bool, error) {
	if strings.TrimSpace(creds.McpToken) == "" {
		return false, nil
	}
	auth, pref := false, DefaultPreferredComputeEngine
	if m.getConfig != nil {
		auth, pref = m.getConfig()
	}
	if !auth {
		return false, nil
	}

	m.mu.Lock()
	engines := make([]ComputeEngineInfo, len(m.engines))
	copy(engines, m.engines)
	waitMs := m.pollWaitMs
	m.mu.Unlock()

	if len(engines) == 0 {
		engines = m.RefreshEngines(ctx)
	}
	hasReady := false
	for _, e := range engines {
		if e.Ready {
			hasReady = true
			break
		}
	}
	if !hasReady {
		return false, nil
	}
	if waitMs <= 0 {
		waitMs = DefaultComputePollWaitMs
	}

	rc := m.routerClient(creds, override)
	pollURL := fmt.Sprintf("%s/api/ai-butler/compute-node/poll?node_id=%s&wait_ms=%d",
		rc.baseURL(), url.QueryEscape(m.nodeID), waitMs)
	timeout := time.Duration(waitMs)*time.Millisecond + 6*time.Second

	parsed, _, _, err := rc.doJSON(ctx, http.MethodGet, pollURL, creds.McpToken, nil, timeout)
	if err != nil {
		if IsHTTPStatus(err, http.StatusNotFound) {
			// Node TTL may have expired after router restart; re-register via heartbeat once.
			_ = m.SendHeartbeatOnce(ctx, creds, rc)
		}
		return false, err
	}

	inner := nestedPayload(parsed)
	hasJob, _ := mapBool(inner, "has_job")
	if !hasJob {
		return false, nil
	}
	jm, _ := inner["job"].(map[string]any)
	job := parseComputeJobFromMap(jm)
	if job == nil {
		return false, nil
	}

	m.executeAndSubmitRouterJob(ctx, creds, rc, *job, pref, engines)
	return true, nil
}

func (m *ComputeBridgeManager) executeAndSubmitRouterJob(ctx context.Context, creds PairingCache, rc *RouterClient, job ComputeJobPayload, localPref string, engines []ComputeEngineInfo) {
	m.mu.Lock()
	httpClient := m.scannerOpts.HTTPClient
	m.mu.Unlock()

	// Use a dedicated inference client without the 500ms probe timeout
	inferHTTP := &http.Client{
		Timeout:   75 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	_ = httpClient

	res := ExecuteComputeJob(ctx, m.nodeID, job, localPref, engines, inferHTTP)

	promptText := job.Prompt
	if strings.TrimSpace(promptText) == "" && len(job.Messages) > 0 {
		promptText = job.Messages[len(job.Messages)-1].Content
	}
	m.appendAuditLog(ComputeAuditRecord{
		Time:          time.Now().Format("15:04:05"),
		Source:        "router",
		JobID:         job.JobID,
		Engine:        firstNonEmptyStr(res.EngineUsed, "none"),
		Model:         res.ModelUsed,
		DurationMs:    res.DurationMs,
		OK:            res.OK,
		PromptSummary: summarizeSingleLine(promptText, 56),
		ReplySummary:  summarizeSingleLine(res.Content, 64),
		Error:         res.Error,
	})

	resURL := rc.baseURL() + "/api/ai-butler/compute-node/result"
	submitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, _, _, _ = rc.doJSON(submitCtx, http.MethodPost, resURL, creds.McpToken, res, 8*time.Second)
}

// RunSelfTest runs a lightweight local reasoning smoke test from the Web panel without modifying any files.
func (m *ComputeBridgeManager) RunSelfTest(ctx context.Context, engineOverride string) (ComputeJobResult, ComputeBridgeStatus) {
	engines := m.RefreshEngines(ctx)
	_, pref := false, DefaultPreferredComputeEngine
	if m.getConfig != nil {
		_, pref = m.getConfig()
	}
	if strings.TrimSpace(engineOverride) != "" {
		pref = NormalizePreferredComputeEngine(engineOverride)
	}

	job := ComputeJobPayload{
		JobID:           fmt.Sprintf("selftest-%d", time.Now().UnixMilli()),
		TimeoutMs:       25000,
		PreferredEngine: pref,
		SystemPrompt:    "你是 AI 电脑助手本地算力协处理器自测探针，请用一句话简短确认推理链路正常。",
		Prompt:          "请用不超过 20 个字回复：本地算力协处理自测通过。",
	}
	inferHTTP := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	res := ExecuteComputeJob(ctx, m.nodeID, job, pref, engines, inferHTTP)
	m.appendAuditLog(ComputeAuditRecord{
		Time:          time.Now().Format("15:04:05"),
		Source:        "self_test",
		JobID:         job.JobID,
		Engine:        firstNonEmptyStr(res.EngineUsed, pref),
		Model:         res.ModelUsed,
		DurationMs:    res.DurationMs,
		OK:            res.OK,
		PromptSummary: "面板一键本机自测推理",
		ReplySummary:  summarizeSingleLine(res.Content, 64),
		Error:         res.Error,
	})
	return res, m.Status(ctx, false)
}

func (m *ComputeBridgeManager) runLoop(ctx context.Context, creds PairingCache, override *RouterClient) {
	_ = m.SendHeartbeatOnce(ctx, creds, override)

	var wg sync.WaitGroup
	wg.Add(2)

	// Goroutine 1: Periodic capability + authorization heartbeat
	go func() {
		defer wg.Done()
		hbEvery := m.heartbeatInterval
		if hbEvery <= 0 {
			hbEvery = DefaultComputeHeartbeatEvery
		}
		ticker := time.NewTicker(hbEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-m.wakeCh:
				_ = m.SendHeartbeatOnce(ctx, creds, override)
			case <-ticker.C:
				_ = m.SendHeartbeatOnce(ctx, creds, override)
			}
		}
	}()

	// Goroutine 2: Outbound Pull worker (only active when Authorized && Supported && >=1 Ready engine)
	go func() {
		defer wg.Done()
		for {
			if ctx.Err() != nil {
				return
			}
			auth := false
			if m.getConfig != nil {
				auth, _ = m.getConfig()
			}
			m.mu.Lock()
			sup := m.supported
			readyCnt := 0
			for _, e := range m.engines {
				if e.Ready {
					readyCnt++
				}
			}
			m.mu.Unlock()

			if !auth || !sup || readyCnt == 0 {
				select {
				case <-ctx.Done():
					return
				case <-m.pollWakeCh:
				case <-time.After(3 * time.Second):
				}
				continue
			}

			_, err := m.PollAndExecuteOnce(ctx, creds, override)
			if err != nil && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
		}
	}()

	wg.Wait()
}
