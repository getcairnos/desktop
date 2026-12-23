package main

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type PathsEnv struct {
	UserProfile  string
	AppData      string
	LocalAppData string
}

func resolveUserHomeDir() string {
	home := strings.TrimSpace(os.Getenv("USERPROFILE"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return strings.TrimSpace(home)
}

func DefaultPathsEnv() PathsEnv {
	home := resolveUserHomeDir()
	appData := os.Getenv("APPDATA")
	if appData == "" && home != "" {
		appData = filepath.Join(home, "AppData", "Roaming")
	}
	localAppData := os.Getenv("LOCALAPPDATA")
	if localAppData == "" && home != "" {
		localAppData = filepath.Join(home, "AppData", "Local")
	}
	return PathsEnv{
		UserProfile:  home,
		AppData:      appData,
		LocalAppData: localAppData,
	}
}

// backupFileWithSuffix writes a backup copy next to configPath using the given suffix.
func backupFileWithSuffix(configPath, suffix string, rawBytes []byte) (string, error) {
	bakPath := configPath + suffix
	if err := os.WriteFile(bakPath, rawBytes, 0600); err != nil {
		return "", err
	}
	return bakPath, nil
}

// atomicReplaceFile moves tmpPath onto destPath with a Windows-safe fallback.
func atomicReplaceFile(tmpPath, destPath string) error {
	if err := os.Rename(tmpPath, destPath); err == nil {
		return nil
	}
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(destPath, data, 0600); err != nil {
		return err
	}
	_ = os.Remove(tmpPath)
	return nil
}

// writeFileAtomic writes data to a sibling .tmp file and atomically replaces destPath.
func writeFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	tmpPath := destPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, perm); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

type AIToolInfo struct {
	Installed          bool   `json:"installed"`
	CLIAvailable       bool   `json:"cli_available,omitempty"`
	CommandPath        string `json:"command_path,omitempty"`
	ConfigPath         string `json:"config_path,omitempty"`
	SettingsPath       string `json:"settings_path,omitempty"`
	SkillsDir          string `json:"skills_dir,omitempty"`
	CairnMcpConfigured bool   `json:"cairn_mcp_configured,omitempty"`
}

type ScanAIToolsReport struct {
	ScannedAt   string                `json:"scanned_at"`
	Hostname    string                `json:"hostname"`
	Tools       map[string]AIToolInfo `json:"tools"`
	Environment map[string]any        `json:"environment"`
}

type McpClientSyncResult struct {
	Client     string `json:"client"`
	ConfigPath string `json:"config_path"`
	Exists     bool   `json:"exists"`
	Action     string `json:"action"`
	Applied    bool   `json:"applied"`
	BackupPath string `json:"backup_path"`
	Error      string `json:"error"`
}

func pathExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

func fileExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func dirExists(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

type configCandidate struct {
	dir        string
	configPath string
}

// resolveCandidateConfig checks candidates in priority order and returns (configPath, installed).
// It only reports installed=true when the candidate's config file or parent directory actually exists.
func resolveCandidateConfig(candidates []configCandidate) (string, bool) {
	if len(candidates) == 0 {
		return "", false
	}
	for _, c := range candidates {
		if fileExists(c.configPath) {
			return c.configPath, true
		}
	}
	for _, c := range candidates {
		if dirExists(c.dir) {
			return c.configPath, true
		}
	}
	return candidates[0].configPath, false
}

func hasMcpConfigured(configPath string, serverKeys ...string) bool {
	if len(serverKeys) == 0 {
		serverKeys = []string{"cairn", "cairn-router"}
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return false
	}
	var root map[string]any
	if err := json.Unmarshal(stripUTF8BOM(data), &root); err != nil {
		return false
	}
	for _, topKey := range []string{"mcpServers", "servers"} {
		servers, ok := root[topKey].(map[string]any)
		if !ok || servers == nil {
			continue
		}
		for _, k := range serverKeys {
			if _, exists := servers[k]; exists {
				return true
			}
		}
	}
	return false
}

func ScanAITools() ScanAIToolsReport {
	return ScanAIToolsWithEnv(DefaultPathsEnv())
}

func ScanAIToolsWithEnv(env PathsEnv) ScanAIToolsReport {
	// 1. Antigravity
	agDir := filepath.Join(env.UserProfile, ".gemini")
	agConfigDir := filepath.Join(env.UserProfile, ".gemini", "config")
	agConfigPath := filepath.Join(agConfigDir, "mcp_config.json")
	agInstalled := pathExists(agConfigPath) || pathExists(agConfigDir) || pathExists(agDir)

	// 2. Claude Code
	claudeCmd, _ := exec.LookPath("claude")
	claudeConfigPath := filepath.Join(env.UserProfile, ".claude.json")
	claudeInstalled := claudeCmd != "" || pathExists(claudeConfigPath)

	// 3. Claude Desktop
	claudeDesktopDir := filepath.Join(env.AppData, "Claude")
	claudeDesktopCfg := filepath.Join(claudeDesktopDir, "claude_desktop_config.json")
	claudeDesktopExe1 := filepath.Join(env.LocalAppData, "AnthropicClaude", "claude.exe")
	claudeDesktopExe2 := filepath.Join(env.LocalAppData, "Programs", "claude-desktop", "Claude.exe")
	claudeDesktopInstalled := pathExists(claudeDesktopCfg) || pathExists(claudeDesktopDir) || pathExists(claudeDesktopExe1) || pathExists(claudeDesktopExe2)

	// 4. Cursor
	cursorCmd, _ := exec.LookPath("cursor")
	cursorExe := filepath.Join(env.LocalAppData, "Programs", "cursor", "Cursor.exe")
	cursorDir := filepath.Join(env.UserProfile, ".cursor")
	cursorMcpCfg := filepath.Join(cursorDir, "mcp.json")
	cursorInstalled := cursorCmd != "" || pathExists(cursorExe) || pathExists(cursorMcpCfg) || pathExists(cursorDir)
	cursorPath := cursorCmd
	if cursorPath == "" && pathExists(cursorExe) {
		cursorPath = cursorExe
	}

	// 5. Windsurf (only installed when .codeium\windsurf directory exists)
	windsurfDir := filepath.Join(env.UserProfile, ".codeium", "windsurf")
	windsurfMcpCfg := filepath.Join(windsurfDir, "mcp_config.json")
	windsurfInstalled := dirExists(windsurfDir)

	// 6. Trae (ByteDance): prefer %APPDATA%\Trae\User\mcp.json, fallback %USERPROFILE%\.trae\mcp.json
	traeMcpCfg, traeInstalled := resolveCandidateConfig([]configCandidate{
		{
			dir:        filepath.Join(env.AppData, "Trae", "User"),
			configPath: filepath.Join(env.AppData, "Trae", "User", "mcp.json"),
		},
		{
			dir:        filepath.Join(env.UserProfile, ".trae"),
			configPath: filepath.Join(env.UserProfile, ".trae", "mcp.json"),
		},
	})

	// 7. VSCode (Copilot / MCP): only installed when %APPDATA%\Code\User exists
	codeCmd, _ := exec.LookPath("code")
	codeExe := filepath.Join(env.LocalAppData, "Programs", "Microsoft VS Code", "Code.exe")
	codeUserDir := filepath.Join(env.AppData, "Code", "User")
	codeSettings := filepath.Join(codeUserDir, "settings.json")
	codeMcpCfg := filepath.Join(codeUserDir, "mcp.json")
	vscodeInstalled := dirExists(codeUserDir)
	vscodePath := codeCmd
	if vscodePath == "" && pathExists(codeExe) {
		vscodePath = codeExe
	}

	// 8. Cherry Studio: %APPDATA%\CherryStudio\mcp_config.json or %APPDATA%\cherry-studio\mcp_config.json
	cherryMcpCfg, cherryInstalled := resolveCandidateConfig([]configCandidate{
		{
			dir:        filepath.Join(env.AppData, "CherryStudio"),
			configPath: filepath.Join(env.AppData, "CherryStudio", "mcp_config.json"),
		},
		{
			dir:        filepath.Join(env.AppData, "cherry-studio"),
			configPath: filepath.Join(env.AppData, "cherry-studio", "mcp_config.json"),
		},
	})

	// 9. WorkBuddy / CodeBuddy: prefer ~/.workbuddy/mcp.json first so ~/.codebuddy/mcp.json never hijacks WorkBuddy
	workbuddySkillsDir := filepath.Join(env.UserProfile, ".workbuddy", "skills")
	workbuddyMcpCfg, workbuddyInstalled := resolveCandidateConfig([]configCandidate{
		{
			dir:        filepath.Join(env.UserProfile, ".workbuddy"),
			configPath: filepath.Join(env.UserProfile, ".workbuddy", "mcp.json"),
		},
		{
			dir:        filepath.Join(env.AppData, "WorkBuddy"),
			configPath: filepath.Join(env.AppData, "WorkBuddy", "mcp.json"),
		},
		{
			dir:        filepath.Join(env.UserProfile, ".codebuddy"),
			configPath: filepath.Join(env.UserProfile, ".codebuddy", "mcp.json"),
		},
	})

	// 10. Codex CLI
	codexCmd, _ := exec.LookPath("codex")

	hostname := os.Getenv("COMPUTERNAME")
	if hostname == "" {
		hostname, _ = os.Hostname()
	}

	openaiKeySet := strings.TrimSpace(os.Getenv("OPENAI_API_KEY")) != "" || readRegistryEnv(hkeyCurrentUser, "Environment", "OPENAI_API_KEY") != ""
	anthKeySet := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" || readRegistryEnv(hkeyCurrentUser, "Environment", "ANTHROPIC_API_KEY") != ""
	cairnTokSet := strings.TrimSpace(os.Getenv("CAIRN_MCP_TOKEN")) != "" || readRegistryEnv(hkeyCurrentUser, "Environment", "CAIRN_MCP_TOKEN") != ""

	return ScanAIToolsReport{
		ScannedAt: time.Now().Format(time.RFC3339),
		Hostname:  hostname,
		Tools: map[string]AIToolInfo{
			"antigravity": {
				Installed:          agInstalled,
				ConfigPath:         agConfigPath,
				CairnMcpConfigured: hasMcpConfigured(agConfigPath),
			},
			"claude_code": {
				Installed:          claudeInstalled,
				CLIAvailable:       claudeCmd != "",
				CommandPath:        claudeCmd,
				ConfigPath:         claudeConfigPath,
				CairnMcpConfigured: hasMcpConfigured(claudeConfigPath),
			},
			"claude_desktop": {
				Installed:          claudeDesktopInstalled,
				ConfigPath:         claudeDesktopCfg,
				CairnMcpConfigured: hasMcpConfigured(claudeDesktopCfg),
			},
			"cursor": {
				Installed:          cursorInstalled,
				CommandPath:        cursorPath,
				ConfigPath:         cursorMcpCfg,
				CairnMcpConfigured: hasMcpConfigured(cursorMcpCfg),
			},
			"windsurf": {
				Installed:          windsurfInstalled,
				ConfigPath:         windsurfMcpCfg,
				CairnMcpConfigured: hasMcpConfigured(windsurfMcpCfg),
			},
			"trae": {
				Installed:          traeInstalled,
				ConfigPath:         traeMcpCfg,
				CairnMcpConfigured: hasMcpConfigured(traeMcpCfg),
			},
			"vscode": {
				Installed:          vscodeInstalled,
				CommandPath:        vscodePath,
				ConfigPath:         codeMcpCfg,
				SettingsPath:       codeSettings,
				CairnMcpConfigured: hasMcpConfigured(codeMcpCfg),
			},
			"cherry_studio": {
				Installed:          cherryInstalled,
				ConfigPath:         cherryMcpCfg,
				CairnMcpConfigured: hasMcpConfigured(cherryMcpCfg),
			},
			"workbuddy": {
				Installed:          workbuddyInstalled,
				ConfigPath:         workbuddyMcpCfg,
				SkillsDir:          workbuddySkillsDir,
				CairnMcpConfigured: hasMcpConfigured(workbuddyMcpCfg),
			},
			"codex": {
				Installed:   codexCmd != "",
				CommandPath: codexCmd,
			},
		},
		Environment: map[string]any{
			"OPENAI_BASE_URL": map[string]string{
				"process": strings.TrimSpace(os.Getenv("OPENAI_BASE_URL")),
				"user":    readRegistryEnv(hkeyCurrentUser, "Environment", "OPENAI_BASE_URL"),
			},
			"ANTHROPIC_BASE_URL": map[string]string{
				"process": strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL")),
				"user":    readRegistryEnv(hkeyCurrentUser, "Environment", "ANTHROPIC_BASE_URL"),
			},
			"OPENAI_API_KEY_SET":    openaiKeySet,
			"ANTHROPIC_API_KEY_SET": anthKeySet,
			"CAIRN_MCP_TOKEN_SET":   cairnTokSet,
		},
	}
}

func BuildMcpURLWithToken(baseMcpURL, rawToken string, masked bool) string {
	cleanURL := strings.TrimSpace(baseMcpURL)
	u, err := url.Parse(cleanURL)
	if err != nil {
		sep := "?"
		if strings.Contains(cleanURL, "?") {
			sep = "&"
		}
		tokVal := url.QueryEscape(strings.TrimSpace(rawToken))
		if masked {
			tokVal = FormatMaskedToken(rawToken)
		}
		return cleanURL + sep + "token=" + tokVal
	}

	q := u.Query()
	q.Del("token")
	if masked {
		// Preserve literal masked string without percent-encoding '*'
		rawQ := q.Encode()
		u.RawQuery = ""
		if rawQ != "" {
			return u.String() + "?" + rawQ + "&token=" + FormatMaskedToken(rawToken)
		}
		return u.String() + "?token=" + FormatMaskedToken(rawToken)
	}
	q.Set("token", strings.TrimSpace(rawToken))
	u.RawQuery = q.Encode()
	return u.String()
}

// BuildStandardMcpJSON returns a copy-ready standard mcpServers.<serverName> JSON snippet.
func BuildStandardMcpJSON(serverName, mcpURL, bearerToken string) string {
	if strings.TrimSpace(serverName) == "" {
		serverName = DefaultServerName
	}
	tok := strings.TrimSpace(bearerToken)
	finalURL := BuildMcpURLWithToken(mcpURL, tok, false)
	doc := map[string]any{
		"mcpServers": map[string]any{
			serverName: map[string]any{
				"url": finalURL,
				"headers": map[string]any{
					"Authorization": "Bearer " + tok,
				},
			},
		},
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}

// MergeMcpJSONConfig safely backs up an existing JSON file to .bak.<timestamp> and merges mcpServers[serverName]
// without deleting any existing keys or other MCP servers (such as chrome-devtools).
func MergeMcpJSONConfig(clientLabel, configPath, serverName, mcpURL, bearerToken string) McpClientSyncResult {
	return MergeMcpJSONConfigWithKey(clientLabel, configPath, "mcpServers", serverName, mcpURL, bearerToken)
}

// MergeMcpJSONConfigWithKey safely backs up an existing JSON file to <filename>.cairn.bak and merges
// root[rootKey][serverName] (e.g. "mcpServers" for standard clients or "servers" for VSCode MCP)
// without deleting any existing keys or other MCP servers.
func MergeMcpJSONConfigWithKey(clientLabel, configPath, rootKey, serverName, mcpURL, bearerToken string) McpClientSyncResult {
	tok := strings.TrimSpace(bearerToken)
	finalURL := BuildMcpURLWithToken(mcpURL, tok, false)
	entry := map[string]any{
		"url": finalURL,
		"headers": map[string]any{
			"Authorization": "Bearer " + tok,
		},
	}
	if rootKey == "servers" {
		entry["type"] = "http"
	}
	return MergeMcpClientEntry(clientLabel, configPath, rootKey, serverName, entry)
}

func SyncAllDetectedClients(mcpURL, bearerToken, serverName string) []McpClientSyncResult {
	return SyncAllDetectedClientsWithEnv(DefaultPathsEnv(), mcpURL, bearerToken, serverName)
}

func SyncAllDetectedClientsWithEnv(env PathsEnv, mcpURL, bearerToken, serverName string) []McpClientSyncResult {
	scan := ScanAIToolsWithEnv(env)
	selfExe, _ := os.Executable()

	results := make([]McpClientSyncResult, 0, len(canonicalMcpClients))
	for _, spec := range canonicalMcpClients {
		info := scan.Tools[spec.Key]
		if !info.Installed {
			results = append(results, McpClientSyncResult{
				Client:     spec.Label,
				ConfigPath: info.ConfigPath,
				Exists:     false,
				Action:     "skipped_not_installed",
				Applied:    false,
			})
			continue
		}
		entry := buildClientMcpEntry(spec, mcpURL, bearerToken, selfExe)
		res := MergeMcpClientEntry(spec.Label, info.ConfigPath, spec.RootKey, serverName, entry)
		results = append(results, res)
	}
	return results
}
