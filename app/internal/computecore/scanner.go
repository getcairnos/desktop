package computecore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// ComputeScannerOptions configures CLI and local HTTP engine discovery.
type ComputeScannerOptions struct {
	Env             PathsEnv
	OllamaBaseURL   string
	LMStudioBaseURL string
	CustomEndpoints []CustomLocalAIEndpoint
	LookPathFn      func(file string) (string, error)
	VersionFn       func(ctx context.Context, binPath string) string
	HTTPClient      *http.Client
	ExtraEnv        map[string]string
	TargetGOOS      string // Optional override for testing cross-platform search paths; defaults to runtime.GOOS.
}

// DefaultComputeScannerOptions returns default cross-platform scanner options.
func DefaultComputeScannerOptions() ComputeScannerOptions {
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

func scannerGOOS(opts ComputeScannerOptions) string {
	if s := strings.ToLower(strings.TrimSpace(opts.TargetGOOS)); s != "" {
		return s
	}
	return runtime.GOOS
}

// ScanComputeEngines probes all official local AI engines (CLI + local HTTP models).
func ScanComputeEngines(ctx context.Context) []ComputeEngineInfo {
	return ScanComputeEnginesWithOptions(ctx, DefaultComputeScannerOptions())
}

// ScanComputeEnginesWithOptions probes engines with customizable environment and endpoints.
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
		out[0] = probeClaudeCLI(ctx, opts)
	}()
	go func() {
		defer wg.Done()
		out[1] = probeCodexCLI(ctx, opts)
	}()
	go func() {
		defer wg.Done()
		out[2] = probeGeminiCLI(ctx, opts)
	}()
	go func() {
		defer wg.Done()
		out[3] = probeCodeBuddyCLI(ctx, opts)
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

// ResolveCLIBinaryPath locates an official CLI executable across Windows, Linux, and macOS.
func ResolveCLIBinaryPath(cmdName string) string {
	exclude := ""
	if strings.EqualFold(cliBaseName(cmdName), "claude") {
		exclude = "anthropicclaude"
	}
	return ResolveCLIBinaryPathWithOptions(cmdName, DefaultComputeScannerOptions(), exclude)
}

// ResolveCLIBinaryPathWithOptions resolves a CLI binary using PATH and platform-specific standard directories.
func ResolveCLIBinaryPathWithOptions(cmdName string, opts ComputeScannerOptions, excludeSubstr string) string {
	base := cliBaseName(cmdName)
	if base == "" {
		return ""
	}
	lookPath := opts.LookPathFn
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	goos := scannerGOOS(opts)
	env := opts.Env
	home := strings.TrimSpace(env.UserProfile)

	var lookNames []string
	var searchDirs []string
	var exts []string

	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d != "" {
			searchDirs = append(searchDirs, d)
		}
	}

	if goos == "windows" {
		lookNames = []string{base, base + ".exe", base + ".cmd", base + ".bat"}
		exts = []string{".exe", ".cmd", ".bat"}
		nvmSymlink := getEnvWithOverride(opts, "NVM_SYMLINK")
		programFiles := getEnvWithOverride(opts, "ProgramFiles")
		if strings.TrimSpace(env.LocalAppData) != "" {
			addDir(filepath.Join(env.LocalAppData, "codebuddy", "bin"))
		}
		if home != "" {
			addDir(filepath.Join(home, ".local", "bin"))
			addDir(filepath.Join(home, ".claude", "local"))
		}
		if strings.TrimSpace(env.AppData) != "" {
			addDir(filepath.Join(env.AppData, "npm"))
		}
		if strings.TrimSpace(env.LocalAppData) != "" {
			addDir(filepath.Join(env.LocalAppData, "Programs", "claude-code"))
			addDir(filepath.Join(env.LocalAppData, "Volta", "bin"))
		}
		if home != "" {
			addDir(filepath.Join(home, "scoop", "shims"))
		}
		addDir(nvmSymlink)
		if programFiles != "" {
			addDir(filepath.Join(programFiles, "nodejs"))
		}
	} else {
		// Linux / macOS headless CLI search order:
		// $PATH (via lookPath) -> ~/.local/bin -> ~/.claude/local -> ~/.npm-global/bin ->
		// ~/.nvm/versions/node/*/bin (newest first) -> ~/.volta/bin -> ~/.bun/bin ->
		// /usr/local/bin -> /opt/homebrew/bin -> /usr/bin
		lookNames = []string{base}
		exts = []string{""}
		if home != "" {
			addDir(filepath.Join(home, ".local", "bin"))
			addDir(filepath.Join(home, ".claude", "local"))
			addDir(filepath.Join(home, ".npm-global", "bin"))
			addDir(filepath.Join(home, ".nvm", "current", "bin"))
			if matches, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin")); err == nil && len(matches) > 0 {
				sort.Sort(sort.Reverse(sort.StringSlice(matches)))
				for _, m := range matches {
					addDir(m)
				}
			}
			addDir(filepath.Join(home, ".volta", "bin"))
			addDir(filepath.Join(home, ".bun", "bin"))
		}
		addDir("/usr/local/bin")
		addDir("/opt/homebrew/bin")
		addDir("/usr/bin")
	}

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

// ResolveEngineBinaryPath resolves the executable path for a ComputeEngineInfo.
func ResolveEngineBinaryPath(engine ComputeEngineInfo) string {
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
		if found := ResolveCLIBinaryPath(cmdName); found != "" {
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
			if p, err := lookPath(name); err == nil && strings.TrimSpace(p) != "" && !isExcluded(p) && ExecutableFileExists(p) {
				return p
			}
		}
	}
	for _, cand := range candidates {
		if strings.TrimSpace(cand) == "" || isExcluded(cand) {
			continue
		}
		if ExecutableFileExists(cand) {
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
	if err := json.Unmarshal(StripUTF8BOM(data), &m); err != nil || len(m) == 0 {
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
	trimmed := bytes.TrimSpace(StripUTF8BOM(data))
	return len(trimmed) > 2 && string(trimmed) != "{}"
}

func defaultProbeCLIVersion(ctx context.Context, binPath string) string {
	p := strings.TrimSpace(binPath)
	if p == "" {
		return ""
	}
	vCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(vCtx, p, "--version")
	ConfigureSubprocess(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return ""
	}
	line := SummarizeSingleLine(string(StripUTF8BOM(out)), 64)
	if line == "-" {
		return ""
	}
	return line
}

func probeCLIVersionWithOpts(ctx context.Context, binPath string, opts ComputeScannerOptions) string {
	if strings.TrimSpace(binPath) == "" {
		return ""
	}
	if opts.VersionFn != nil {
		return strings.TrimSpace(opts.VersionFn(ctx, binPath))
	}
	return defaultProbeCLIVersion(ctx, binPath)
}

func probeClaudeCLI(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	exclude := "anthropicclaude"
	binPath := ResolveCLIBinaryPathWithOptions("claude", opts, exclude)

	home := strings.TrimSpace(env.UserProfile)
	authReady := getEnvWithOverride(opts, "ANTHROPIC_API_KEY") != ""
	if !authReady && home != "" {
		credFile := filepath.Join(home, ".claude", ".credentials.json")
		legacyCfg := filepath.Join(home, ".claude.json")
		authReady = nonEmptyJSONFile(credFile) ||
			jsonFileHasAnyKey(legacyCfg, "oauthAccount", "primaryApiKey", "claudeAiOauth", "apiKeyHelper")
	}

	installCmd := "curl -fsSL https://claude.ai/install.sh | bash"
	if scannerGOOS(opts) == "windows" {
		installCmd = "irm https://claude.ai/install.ps1 | iex"
	}

	version := probeCLIVersionWithOpts(ctx, binPath, opts)
	info := ComputeEngineInfo{
		ID:             "claude-cli",
		Label:          "Claude Code (官方 CLI)",
		Kind:           "cli",
		Tier:           "strong",
		SupportsVision: EngineSupportsVision("claude-cli", ""),
		Installed:      binPath != "",
		AuthReady:      authReady,
		Ready:          binPath != "" && authReady,
		CommandPath:    binPath,
		BinaryPath:     binPath,
		Version:        version,
		InstallCmd:     installCmd,
		LoginCmd:       "claude",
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

func probeCodexCLI(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := ResolveCLIBinaryPathWithOptions("codex", opts, "")
	home := strings.TrimSpace(env.UserProfile)
	authReady := getEnvWithOverride(opts, "OPENAI_API_KEY") != ""
	if !authReady && home != "" {
		authFile := filepath.Join(home, ".codex", "auth.json")
		authReady = nonEmptyJSONFile(authFile)
	}

	info := ComputeEngineInfo{
		ID:             "codex-cli",
		Label:          "OpenAI Codex (官方 CLI)",
		Kind:           "cli",
		Tier:           "strong",
		SupportsVision: EngineSupportsVision("codex-cli", ""),
		Installed:      binPath != "",
		AuthReady:      authReady,
		Ready:          binPath != "" && authReady,
		CommandPath:    binPath,
		BinaryPath:     binPath,
		Version:        probeCLIVersionWithOpts(ctx, binPath, opts),
		InstallCmd:     "npm i -g @openai/codex",
		LoginCmd:       "codex",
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

func probeGeminiCLI(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := ResolveCLIBinaryPathWithOptions("gemini", opts, "")
	home := strings.TrimSpace(env.UserProfile)
	authReady := getEnvWithOverride(opts, "GEMINI_API_KEY") != "" ||
		getEnvWithOverride(opts, "GOOGLE_API_KEY") != ""
	if !authReady && home != "" {
		oauthFile := filepath.Join(home, ".gemini", "oauth_creds.json")
		acctFile := filepath.Join(home, ".gemini", "google_accounts.json")
		authReady = nonEmptyJSONFile(oauthFile) || nonEmptyJSONFile(acctFile)
	}

	info := ComputeEngineInfo{
		ID:             "gemini-cli",
		Label:          "Gemini CLI (官方 CLI)",
		Kind:           "cli",
		Tier:           "fast",
		SupportsVision: EngineSupportsVision("gemini-cli", ""),
		Installed:      binPath != "",
		AuthReady:      authReady,
		Ready:          binPath != "" && authReady,
		CommandPath:    binPath,
		BinaryPath:     binPath,
		Version:        probeCLIVersionWithOpts(ctx, binPath, opts),
		InstallCmd:     "npm i -g @google/gemini-cli",
		LoginCmd:       "gemini",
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

func probeCodeBuddyCLI(ctx context.Context, opts ComputeScannerOptions) ComputeEngineInfo {
	env := opts.Env
	binPath := ResolveCLIBinaryPathWithOptions("codebuddy", opts, "")
	if binPath == "" {
		binPath = ResolveCLIBinaryPathWithOptions("cbc", opts, "")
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

	installCmd := "npm i -g @tencent-ai/codebuddy-code"
	if scannerGOOS(opts) == "windows" {
		installCmd = "irm https://www.codebuddy.cn/cli/install.ps1 | iex"
	}

	info := ComputeEngineInfo{
		ID:             "codebuddy-cli",
		Label:          "CodeBuddy (官方 CLI)",
		Kind:           "cli",
		Tier:           "fast",
		Model:          defaultModel,
		Models:         discoveredModels,
		SupportsVision: EngineSupportsVision("codebuddy-cli", defaultModel),
		Installed:      binPath != "",
		AuthReady:      authReady,
		Ready:          binPath != "" && authReady,
		CommandPath:    binPath,
		BinaryPath:     binPath,
		InstallCmd:     installCmd,
		LoginCmd:       "codebuddy",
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

func discoverCodeBuddyModels(cfgDir, userProfile string) ([]string, string) {
	seen := make(map[string]struct{})
	var out []string
	addModel := func(raw string) {
		clean := SanitizeCodeBuddyModelID(raw)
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
		if err := json.Unmarshal(StripUTF8BOM(data), &m); err != nil {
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
				if clean := SanitizeCodeBuddyModelID(s); clean != "" {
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
	noRedirClient := *client
	noRedirClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	reqCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()

	modelsURL := CustomOpenAIEndpointURL(ep.BaseURL, "/models")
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
