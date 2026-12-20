package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// L1AppFingerprint defines a direct desktop executable fingerprint (L1).
type L1AppFingerprint struct {
	ExeName     string `json:"exe_name"`
	AppID       string `json:"app_id"`
	DisplayName string `json:"display_name"`
	EcosystemID string `json:"ecosystem_id"`
}

// L2CLIFingerprint defines a managed runtime CLI fingerprint (L2) matched strictly in memory.
type L2CLIFingerprint struct {
	AppID        string   `json:"app_id"`
	DisplayName  string   `json:"display_name"`
	EcosystemID  string   `json:"ecosystem_id"`
	Runtimes     []string `json:"runtimes"`
	CmdSubstrings []string `json:"cmd_substrings"`
}

// AIProcessFingerprintCatalog is the tiered L1/L2/L3 process fingerprint catalog.
// Persisted locally at %LOCALAPPDATA%\Cairn\ai_process_catalog.json and incrementally
// refreshed from router GET /api/ext/process-catalog with ETag / If-None-Match.
type AIProcessFingerprintCatalog struct {
	SchemaVersion int                `json:"schema_version,omitempty"`
	Version       string             `json:"version"`
	ETag          string             `json:"etag,omitempty"`
	UpdatedAt     string             `json:"updated_at,omitempty"`
	Source        string             `json:"source,omitempty"` // "builtin" | "cache" | "router"
	L1Apps        []L1AppFingerprint `json:"l1_apps"`
	L2CLIs        []L2CLIFingerprint `json:"l2_clis"`
}

// MatchedAIProcess is the privacy-safe matched result emitted by MatchProcesses.
// It intentionally contains NO raw command line, NO arguments, and NO secrets.
type MatchedAIProcess struct {
	AppID       string `json:"app_id"`
	DisplayName string `json:"display_name"`
	ExeName     string `json:"exe_name"`
	Tier        string `json:"tier"` // "L1" | "L2"
	EcosystemID string `json:"ecosystem_id"`
}

// DefaultAIProcessFingerprintCatalog returns the pure-white built-in L1/L2/L3 catalog
// covering the Phase 1 Windows AI desktop/IDE & CLI baseline (plus Discord/Telegram).
func DefaultAIProcessFingerprintCatalog() AIProcessFingerprintCatalog {
	defaultRuntimes := []string{"node.exe", "python.exe", "python3.exe", "bun.exe", "uv.exe"}
	return AIProcessFingerprintCatalog{
		SchemaVersion: 1,
		Version:       "1.1.0",
		Source:        "builtin",
		L1Apps: []L1AppFingerprint{
			{ExeName: "Claude.exe", AppID: "claude_desktop", DisplayName: "Claude Desktop", EcosystemID: "anthropic"},
			{ExeName: "ChatGPT.exe", AppID: "chatgpt_desktop", DisplayName: "ChatGPT Desktop", EcosystemID: "openai"},
			{ExeName: "Cursor.exe", AppID: "cursor_ide", DisplayName: "Cursor", EcosystemID: "cursor"},
			{ExeName: "Windsurf.exe", AppID: "windsurf_ide", DisplayName: "Windsurf", EcosystemID: "windsurf"},
			{ExeName: "Antigravity.exe", AppID: "antigravity_ide", DisplayName: "Antigravity", EcosystemID: "google"},
			{ExeName: "Code.exe", AppID: "vscode_ide", DisplayName: "VS Code", EcosystemID: "github"},
			{ExeName: "Discord.exe", AppID: "discord", DisplayName: "Discord", EcosystemID: "discord"},
			{ExeName: "Telegram.exe", AppID: "telegram", DisplayName: "Telegram", EcosystemID: "telegram"},
		},
		L2CLIs: []L2CLIFingerprint{
			{
				AppID:         "claude-code",
				DisplayName:   "Claude Code CLI",
				EcosystemID:   "anthropic",
				Runtimes:      append([]string(nil), defaultRuntimes...),
				CmdSubstrings: []string{"@anthropic-ai/claude-code", "claude-code"},
			},
			{
				AppID:         "codex-cli",
				DisplayName:   "Codex CLI",
				EcosystemID:   "openai",
				Runtimes:      append([]string(nil), defaultRuntimes...),
				CmdSubstrings: []string{"@openai/codex", "codex"},
			},
			{
				AppID:         "gemini-cli",
				DisplayName:   "Gemini CLI",
				EcosystemID:   "google",
				Runtimes:      append([]string(nil), defaultRuntimes...),
				CmdSubstrings: []string{"@google/gemini-cli", "gemini-cli"},
			},
			{
				AppID:         "aider",
				DisplayName:   "Aider",
				EcosystemID:   "openai",
				Runtimes:      append([]string(nil), defaultRuntimes...),
				CmdSubstrings: []string{"aider"},
			},
		},
	}
}

func GetProcessCatalogCachePath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "ai_process_catalog.json")
}

func ReadProcessCatalogAt(path string) (*AIProcessFingerprintCatalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cat AIProcessFingerprintCatalog
	if err := json.Unmarshal(stripUTF8BOM(data), &cat); err != nil {
		return nil, err
	}
	if len(cat.L1Apps) == 0 && len(cat.L2CLIs) == 0 {
		return nil, fmt.Errorf("empty process catalog")
	}
	if cat.Source == "" {
		cat.Source = "cache"
	}
	return &cat, nil
}

func SaveProcessCatalogAtomic(path string, cat AIProcessFingerprintCatalog) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cat, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return os.WriteFile(path, raw, 0600)
	}
	return nil
}

// MatchProcesses matches running processes against L1 desktop apps and L2 managed runtime CLIs.
// For L2 runtimes, cmdLineReader is called ONLY in memory and its output is immediately discarded
// after substring matching — never stored, logged, or returned.
func (c AIProcessFingerprintCatalog) MatchProcesses(procs []RunningProcessInfo, cmdLineReader func(pid uint32) string) []MatchedAIProcess {
	l1ByExe := make(map[string]L1AppFingerprint, len(c.L1Apps))
	for _, app := range c.L1Apps {
		low := strings.ToLower(strings.TrimSpace(app.ExeName))
		if low != "" {
			l1ByExe[low] = app
		}
	}

	l2ByRuntime := make(map[string][]L2CLIFingerprint)
	for _, cli := range c.L2CLIs {
		for _, rt := range cli.Runtimes {
			low := strings.ToLower(strings.TrimSpace(rt))
			if low != "" {
				l2ByRuntime[low] = append(l2ByRuntime[low], cli)
			}
		}
	}

	seen := make(map[string]MatchedAIProcess)
	for _, p := range procs {
		lowExe := strings.ToLower(strings.TrimSpace(p.ExeName))
		if lowExe == "" {
			continue
		}
		if app, ok := l1ByExe[lowExe]; ok {
			key := "L1:" + strings.ToLower(app.AppID)
			if _, exists := seen[key]; !exists {
				seen[key] = MatchedAIProcess{
					AppID:       app.AppID,
					DisplayName: firstNonEmptyStr(app.DisplayName, app.ExeName),
					ExeName:     app.ExeName,
					Tier:        "L1",
					EcosystemID: app.EcosystemID,
				}
			}
			continue
		}
		candidates := l2ByRuntime[lowExe]
		if len(candidates) == 0 || cmdLineReader == nil {
			continue
		}
		// Read command line strictly into a local transient string for in-memory matching only.
		lowCmd := strings.ToLower(cmdLineReader(p.PID))
		if lowCmd == "" {
			continue
		}
		for _, cli := range candidates {
			if matchAnySubstring(lowCmd, cli.CmdSubstrings) {
				key := "L2:" + strings.ToLower(cli.AppID)
				if _, exists := seen[key]; !exists {
					seen[key] = MatchedAIProcess{
						AppID:       cli.AppID,
						DisplayName: firstNonEmptyStr(cli.DisplayName, cli.AppID),
						ExeName:     p.ExeName,
						Tier:        "L2",
						EcosystemID: cli.EcosystemID,
					}
				}
			}
		}
	}

	out := make([]MatchedAIProcess, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		return out[i].AppID < out[j].AppID
	})
	return out
}

func matchAnySubstring(haystackLower string, needles []string) bool {
	for _, n := range needles {
		clean := strings.ToLower(strings.TrimSpace(n))
		if clean != "" && strings.Contains(haystackLower, clean) {
			return true
		}
	}
	return false
}

// WatchedExeNames returns all L1 desktop executable names in the catalog.
func (c AIProcessFingerprintCatalog) WatchedExeNames() []string {
	out := make([]string, 0, len(c.L1Apps))
	for _, a := range c.L1Apps {
		if strings.TrimSpace(a.ExeName) != "" {
			out = append(out, strings.TrimSpace(a.ExeName))
		}
	}
	return out
}

// CanonicalRiskAppLabels merges L1 desktop apps (ExeName) and L2 CLI apps (AppID) into a
// deduplicated, sorted slice suitable for DeviceEnvSnapshot.ActiveRiskApps.
func CanonicalRiskAppLabels(matched []MatchedAIProcess) []string {
	if len(matched) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matched))
	out := make([]string, 0, len(matched))
	for _, m := range matched {
		label := m.ExeName
		if m.Tier == "L2" {
			label = m.AppID
		}
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		low := strings.ToLower(label)
		if _, ok := seen[low]; ok {
			continue
		}
		seen[low] = struct{}{}
		out = append(out, label)
	}
	sort.Strings(out)
	return out
}

// ProcessCatalogManager manages the local cached AIProcessFingerprintCatalog,
// in-memory process matching, and ETag-based hot-updates from the router.
type ProcessCatalogManager struct {
	mu            sync.RWMutex
	cachePath     string
	catalog       AIProcessFingerprintCatalog
	cmdLineReader func(pid uint32) string
	lastMatched   []MatchedAIProcess
}

func NewProcessCatalogManager(cachePath string) *ProcessCatalogManager {
	if strings.TrimSpace(cachePath) == "" {
		cachePath = GetProcessCatalogCachePath()
	}
	cat := DefaultAIProcessFingerprintCatalog()
	if cached, err := ReadProcessCatalogAt(cachePath); err == nil && cached != nil {
		cat = *cached
	}
	return &ProcessCatalogManager{
		cachePath:     cachePath,
		catalog:       cat,
		cmdLineReader: readProcessCommandLineInMemory,
	}
}

func (m *ProcessCatalogManager) Catalog() AIProcessFingerprintCatalog {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.catalog
}

func (m *ProcessCatalogManager) MatchProcesses(procs []RunningProcessInfo) []MatchedAIProcess {
	m.mu.RLock()
	cat := m.catalog
	reader := m.cmdLineReader
	m.mu.RUnlock()

	matched := cat.MatchProcesses(procs, reader)
	m.mu.Lock()
	m.lastMatched = matched
	m.mu.Unlock()
	return matched
}

func (m *ProcessCatalogManager) LastMatched() []MatchedAIProcess {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]MatchedAIProcess, len(m.lastMatched))
	copy(out, m.lastMatched)
	return out
}

// SyncFromRouter fetches GET /api/ext/process-catalog with If-None-Match (ETag).
// 304 Not Modified keeps the current catalog; 404 silently degrades to built-in/cached catalog.
func (m *ProcessCatalogManager) SyncFromRouter(ctx context.Context, rc *RouterClient, token string) (updated bool, err error) {
	if rc == nil {
		return false, nil
	}
	m.mu.RLock()
	curETag := strings.TrimSpace(m.catalog.ETag)
	cachePath := m.cachePath
	m.mu.RUnlock()

	fullURL := rc.baseURL() + "/api/ext/process-catalog"
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fullURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	if curETag != "" {
		req.Header.Set("If-None-Match", curETag)
	}

	client := rc.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return false, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		// Graceful degradation: router firmware does not serve dynamic process catalog yet.
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("process-catalog HTTP %d", resp.StatusCode)
	}

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return false, err
	}
	var cat AIProcessFingerprintCatalog
	cleanBytes := stripUTF8BOM(rawBytes)
	if err := json.Unmarshal(cleanBytes, &cat); err != nil {
		return false, err
	}
	// Support envelope responses such as {"ok":true,"catalog":{...}} or {"data":{...}}.
	if len(cat.L1Apps) == 0 && len(cat.L2CLIs) == 0 {
		var envelope struct {
			Catalog *AIProcessFingerprintCatalog `json:"catalog"`
			Data    *AIProcessFingerprintCatalog `json:"data"`
		}
		if err := json.Unmarshal(cleanBytes, &envelope); err == nil {
			if envelope.Catalog != nil && (len(envelope.Catalog.L1Apps) > 0 || len(envelope.Catalog.L2CLIs) > 0) {
				cat = *envelope.Catalog
			} else if envelope.Data != nil && (len(envelope.Data.L1Apps) > 0 || len(envelope.Data.L2CLIs) > 0) {
				cat = *envelope.Data
			}
		}
	}
	if len(cat.L1Apps) == 0 && len(cat.L2CLIs) == 0 {
		return false, nil
	}
	if cat.SchemaVersion <= 0 {
		cat.SchemaVersion = 1
	}
	if et := strings.TrimSpace(resp.Header.Get("ETag")); et != "" {
		cat.ETag = et
	}
	cat.Source = "router"
	cat.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	m.mu.Lock()
	m.catalog = cat
	m.mu.Unlock()

	if strings.TrimSpace(cachePath) != "" && ctx.Err() == nil {
		_ = SaveProcessCatalogAtomic(cachePath, cat)
	}
	return true, nil
}
