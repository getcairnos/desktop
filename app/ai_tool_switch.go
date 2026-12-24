package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	ClaudeSwitchModeOfficial = "official"
	ClaudeSwitchModeCairnBus = "cairn_bus"

	workBuddyFacadeMarkerKey = "_cairn_facade"
)

// ToolBaselineMeta stores immutable metadata for a tool's original pre-switch configuration.
// Once created, it is NEVER overwritten while the tool is in cairn_bus / connected mode.
type ToolBaselineMeta struct {
	SnapshotID    string `json:"snapshot_id"`
	Tool          string `json:"tool"`
	ConfigKey     string `json:"config_key"`
	TargetPath    string `json:"target_path"`
	ExistedBefore bool   `json:"existed_before"`
	SHA256        string `json:"sha256,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// FacadeProbeResult describes the lightweight liveness check performed after switching a tool.
type FacadeProbeResult struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Mode      string `json:"mode,omitempty"`
	ModeLabel string `json:"mode_label,omitempty"`
	Message   string `json:"message"`
}

// ClaudeToolSwitchStatus describes the detected state of Claude Code's ~/.claude/settings.json.
type ClaudeToolSwitchStatus struct {
	Installed           bool                   `json:"installed"`
	ConfigExists        bool                   `json:"config_exists"`
	ConfigPath          string                 `json:"config_path"`
	Mode                string                 `json:"mode"` // "official" | "cairn_bus"
	ModeLabel           string                 `json:"mode_label"`
	CurrentBaseURL      string                 `json:"current_base_url,omitempty"`
	HasBaselineSnapshot bool                   `json:"has_baseline_snapshot"`
	BaselineSnapshotID  string                 `json:"baseline_snapshot_id,omitempty"`
	BaselineCreatedAt   string                 `json:"baseline_created_at,omitempty"`
	LastReceipt         *WhiteBoxActionReceipt `json:"last_receipt,omitempty"`
}

// WorkBuddyToolSwitchStatus describes the detected state of WorkBuddy's mcp.json and models.json.
type WorkBuddyToolSwitchStatus struct {
	Installed           bool                   `json:"installed"`
	McpConfigPath       string                 `json:"mcp_config_path"`
	McpConnected        bool                   `json:"mcp_connected"`
	ModelsConfigPath    string                 `json:"models_config_path"`
	ModelsConnected     bool                   `json:"models_connected"`
	Connected           bool                   `json:"connected"`
	ProviderBaseURL     string                 `json:"provider_base_url,omitempty"`
	HasBaselineSnapshot bool                   `json:"has_baseline_snapshot"`
	BaselineSnapshotID  string                 `json:"baseline_snapshot_id,omitempty"`
	LastReceipt         *WhiteBoxActionReceipt `json:"last_receipt,omitempty"`
}

// AIToolsSwitchOverview aggregates facade status + Claude Code + WorkBuddy states for WebUI.
type AIToolsSwitchOverview struct {
	OK        bool                      `json:"ok"`
	Facade    LocalAIFacadeStatus       `json:"facade"`
	Claude    ClaudeToolSwitchStatus    `json:"claude"`
	WorkBuddy WorkBuddyToolSwitchStatus `json:"workbuddy"`
}

// ClaudeModeSwitchRequest is the request payload for POST /api/ai-tools-switch/claude/mode.
type ClaudeModeSwitchRequest struct {
	Mode   string `json:"mode"` // "official" | "cairn_bus"
	APIKey string `json:"api_key,omitempty"`
}

// ClaudeModeSwitchResponse is returned by Claude mode switch and restore APIs.
type ClaudeModeSwitchResponse struct {
	OK      bool                   `json:"ok"`
	Status  ClaudeToolSwitchStatus `json:"status"`
	Probe   *FacadeProbeResult     `json:"probe,omitempty"`
	Receipt WhiteBoxActionReceipt  `json:"receipt"`
	Error   string                 `json:"error,omitempty"`
}

// WorkBuddyConnectRequest is the request payload for POST /api/ai-tools-switch/workbuddy/connect.
type WorkBuddyConnectRequest struct {
	APIKey string `json:"api_key,omitempty"`
}

// WorkBuddyConnectResponse is returned by WorkBuddy connect and restore APIs.
type WorkBuddyConnectResponse struct {
	OK      bool                      `json:"ok"`
	Status  WorkBuddyToolSwitchStatus `json:"status"`
	Probe   *FacadeProbeResult        `json:"probe,omitempty"`
	Receipt WhiteBoxActionReceipt     `json:"receipt"`
	Error   string                    `json:"error,omitempty"`
}

// AIToolSwitchManager handles safe atomic switching, anti-overwrite baseline snapshots,
// white-box receipts, and auto-probing for local AI tools (Claude Code & WorkBuddy).
type AIToolSwitchManager struct {
	mu           sync.Mutex
	getFacade    func() *LocalAIFacadeServer
	getAuthToken func() string

	// Testable overrides
	homeDirFn  func() string
	stateDirFn func() string
	exePathFn  func() string
	httpClient *http.Client

	lastClaudeReceipt    *WhiteBoxActionReceipt
	lastWorkBuddyReceipt *WhiteBoxActionReceipt
}

func NewAIToolSwitchManager(getFacade func() *LocalAIFacadeServer, getAuthToken func() string) *AIToolSwitchManager {
	return &AIToolSwitchManager{
		getFacade:    getFacade,
		getAuthToken: getAuthToken,
		httpClient: &http.Client{
			Timeout: 2500 * time.Millisecond,
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: (&net.Dialer{
					Timeout: 1500 * time.Millisecond,
				}).DialContext,
				DisableKeepAlives: true,
			},
		},
	}
}

func (m *AIToolSwitchManager) resolveHomeDir() string {
	if m.homeDirFn != nil {
		if d := strings.TrimSpace(m.homeDirFn()); d != "" {
			return d
		}
	}
	if envHome := strings.TrimSpace(os.Getenv("CAIRN_AI_TOOLS_HOME")); envHome != "" {
		return envHome
	}
	return resolveUserHomeDir()
}

func (m *AIToolSwitchManager) resolveStateDir() string {
	if m.stateDirFn != nil {
		if d := strings.TrimSpace(m.stateDirFn()); d != "" {
			return d
		}
	}
	if envCfg := strings.TrimSpace(os.Getenv("CAIRN_CONFIG_DIR")); envCfg != "" {
		return filepath.Join(envCfg, "tool-switches")
	}
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		base = filepath.Join(m.resolveHomeDir(), "AppData", "Local")
	}
	return filepath.Join(base, "Cairn", "tool-switches")
}

func (m *AIToolSwitchManager) resolveFacadeBaseURL() string {
	if m.getFacade != nil {
		if f := m.getFacade(); f != nil {
			return f.BaseURL()
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", DefaultLocalAIFacadePort)
}

func (m *AIToolSwitchManager) resolveFacadePort() int {
	if m.getFacade != nil {
		if f := m.getFacade(); f != nil {
			return f.Port()
		}
	}
	return DefaultLocalAIFacadePort
}

func (m *AIToolSwitchManager) resolveEffectiveToken(explicitKey string) string {
	if k := strings.TrimSpace(explicitKey); k != "" {
		return k
	}
	if m.getAuthToken != nil {
		if k := strings.TrimSpace(m.getAuthToken()); k != "" {
			return k
		}
	}
	return LocalAIFacadeSentinelToken
}

func (m *AIToolSwitchManager) isLocalFacadeURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host != "127.0.0.1" && host != "localhost" {
		return false
	}
	portStr := u.Port()
	return portStr == fmt.Sprintf("%d", m.resolveFacadePort())
}

// ============================================================================
// Baseline Snapshot Store (Anti-Overwrite Protected)
// ============================================================================

func (m *AIToolSwitchManager) baselinePaths(tool, key string) (origDataPath, origMetaPath, historyDir string) {
	dir := filepath.Join(m.resolveStateDir(), tool)
	origDataPath = filepath.Join(dir, fmt.Sprintf("%s-%s.orig.json", tool, key))
	origMetaPath = filepath.Join(dir, fmt.Sprintf("%s-%s.orig.meta.json", tool, key))
	historyDir = filepath.Join(dir, "history")
	return origDataPath, origMetaPath, historyDir
}

func (m *AIToolSwitchManager) readBaselineMeta(tool, key string) (ToolBaselineMeta, bool) {
	_, metaPath, _ := m.baselinePaths(tool, key)
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return ToolBaselineMeta{}, false
	}
	var meta ToolBaselineMeta
	if err := json.Unmarshal(stripUTF8BOM(raw), &meta); err != nil {
		return ToolBaselineMeta{}, false
	}
	return meta, true
}

// recordHistoryCopy appends a timestamped backup copy to history/ without touching .orig.json.
func (m *AIToolSwitchManager) recordHistoryCopy(tool, key, targetPath string) {
	_, _, historyDir := m.baselinePaths(tool, key)
	st, err := os.Stat(targetPath)
	if err != nil || st.IsDir() {
		return
	}
	b, rErr := os.ReadFile(targetPath)
	if rErr != nil {
		return
	}
	if mkErr := os.MkdirAll(historyDir, 0o700); mkErr != nil {
		return
	}
	histName := fmt.Sprintf("%s-%s.%s.json", tool, key, time.Now().Format("20060102_150405.000"))
	_ = writeFileAtomic(filepath.Join(historyDir, histName), b, 0o600)
}

// captureBaselineIfAbsent creates the immutable baseline snapshot ONLY if one does not already exist.
// Also appends a timestamped history copy whenever targetPath exists.
func (m *AIToolSwitchManager) captureBaselineIfAbsent(tool, key, targetPath string) (ToolBaselineMeta, error) {
	origDataPath, origMetaPath, historyDir := m.baselinePaths(tool, key)
	if err := os.MkdirAll(filepath.Dir(origMetaPath), 0o700); err != nil {
		return ToolBaselineMeta{}, fmt.Errorf("创建快照目录失败: %w", err)
	}
	if err := os.MkdirAll(historyDir, 0o700); err != nil {
		return ToolBaselineMeta{}, fmt.Errorf("创建历史快照目录失败: %w", err)
	}

	var curData []byte
	existed := false
	if st, err := os.Stat(targetPath); err == nil && !st.IsDir() {
		b, rErr := os.ReadFile(targetPath)
		if rErr != nil {
			return ToolBaselineMeta{}, fmt.Errorf("读取待备份文件失败: %w", rErr)
		}
		curData = b
		existed = true
		histName := fmt.Sprintf("%s-%s.%s.json", tool, key, time.Now().Format("20060102_150405.000"))
		_ = writeFileAtomic(filepath.Join(historyDir, histName), curData, 0o600)
	}

	// Anti-overwrite guard: if baseline snapshot already exists, NEVER overwrite it!
	if existingMeta, ok := m.readBaselineMeta(tool, key); ok {
		return existingMeta, nil
	}

	meta := ToolBaselineMeta{
		SnapshotID:    newShortID("orig"),
		Tool:          tool,
		ConfigKey:     key,
		TargetPath:    targetPath,
		ExistedBefore: existed,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	if existed {
		sum := sha256.Sum256(curData)
		meta.SHA256 = hex.EncodeToString(sum[:])
		if err := writeFileAtomic(origDataPath, curData, 0o600); err != nil {
			return ToolBaselineMeta{}, fmt.Errorf("写入原始基准快照失败: %w", err)
		}
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return ToolBaselineMeta{}, err
	}
	metaBytes = append(metaBytes, '\n')
	if err := writeFileAtomic(origMetaPath, metaBytes, 0o600); err != nil {
		return ToolBaselineMeta{}, fmt.Errorf("写入基准快照元数据失败: %w", err)
	}
	return meta, nil
}

func (m *AIToolSwitchManager) restoreBaseline(tool, key, targetPath string) (meta ToolBaselineMeta, restored bool, err error) {
	origDataPath, origMetaPath, _ := m.baselinePaths(tool, key)
	existingMeta, ok := m.readBaselineMeta(tool, key)
	if !ok {
		return ToolBaselineMeta{}, false, nil
	}
	if existingMeta.ExistedBefore {
		raw, rErr := os.ReadFile(origDataPath)
		if rErr != nil {
			return existingMeta, false, fmt.Errorf("读取原始基准快照失败: %w", rErr)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return existingMeta, false, fmt.Errorf("创建目标目录失败: %w", err)
		}
		if err := writeFileAtomic(targetPath, raw, 0o600); err != nil {
			return existingMeta, false, fmt.Errorf("原子恢复原文件失败: %w", err)
		}
	} else {
		if rmErr := os.Remove(targetPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return existingMeta, false, fmt.Errorf("清理新建配置文件失败: %w", rmErr)
		}
	}
	// Clear active baseline after successful restore so next future switch captures a fresh official baseline.
	_ = os.Remove(origMetaPath)
	_ = os.Remove(origDataPath)
	return existingMeta, true, nil
}

// ============================================================================
// Overview & Facade Probe
// ============================================================================

func (m *AIToolSwitchManager) GetOverview() AIToolsSwitchOverview {
	m.mu.Lock()
	defer m.mu.Unlock()

	var facadeSt LocalAIFacadeStatus
	if m.getFacade != nil {
		if f := m.getFacade(); f != nil {
			facadeSt = f.Status()
		}
	} else {
		base := m.resolveFacadeBaseURL()
		facadeSt = LocalAIFacadeStatus{
			BaseURL:          base,
			OpenAIBaseURL:    base + "/v1",
			AnthropicBaseURL: base,
			Mode:             LocalAIFacadeModeDisconnected,
			ModeLabel:        LocalAIFacadeModeLabel(LocalAIFacadeModeDisconnected),
		}
	}

	return AIToolsSwitchOverview{
		OK:        true,
		Facade:    facadeSt,
		Claude:    m.detectClaudeLocked(),
		WorkBuddy: m.detectWorkBuddyLocked(),
	}
}

func (m *AIToolSwitchManager) probeLocalFacade(ctx context.Context, token string) FacadeProbeResult {
	base := m.resolveFacadeBaseURL()
	probeURL := base + "/v1/models"
	reqCtx, cancel := context.WithTimeout(ctx, 2200*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		return FacadeProbeResult{OK: false, Message: "构造探活请求失败: " + err.Error()}
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}

	start := time.Now()
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return FacadeProbeResult{
			OK:      false,
			Message: fmt.Sprintf("本机固定入口探活失败（%s）: %v", base, err),
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16*1024))
	resp.Body.Close()

	latMs := time.Since(start).Milliseconds()
	if latMs < 1 {
		latMs = 1
	}
	mode := strings.TrimSpace(resp.Header.Get("X-Cairn-Facade-Mode"))
	if mode == "" && m.getFacade != nil {
		if f := m.getFacade(); f != nil {
			mode = f.Status().Mode
		}
	}
	modeLabel := LocalAIFacadeModeLabel(mode)

	if resp.StatusCode == http.StatusOK {
		return FacadeProbeResult{
			OK:        true,
			Status:    resp.StatusCode,
			LatencyMs: latMs,
			Mode:      mode,
			ModeLabel: modeLabel,
			Message:   fmt.Sprintf("链路探活就绪（%s · %d ms）", modeLabel, latMs),
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return FacadeProbeResult{
			OK:        true,
			Status:    resp.StatusCode,
			LatencyMs: latMs,
			Mode:      mode,
			ModeLabel: modeLabel,
			Message:   fmt.Sprintf("入口已连通（%s · HTTP %d，如需子 Key 请在路由器端授权）", modeLabel, resp.StatusCode),
		}
	}
	return FacadeProbeResult{
		OK:        false,
		Status:    resp.StatusCode,
		LatencyMs: latMs,
		Mode:      mode,
		ModeLabel: modeLabel,
		Message:   fmt.Sprintf("入口已响应但上游暂不可用（HTTP %d · %s）", resp.StatusCode, modeLabel),
	}
}

// ============================================================================
// Claude Code Dual-Mode Switch (~/.claude/settings.json)
// ============================================================================

func (m *AIToolSwitchManager) claudeSettingsPath() string {
	return filepath.Join(m.resolveHomeDir(), ".claude", "settings.json")
}

func (m *AIToolSwitchManager) detectClaudeLocked() ClaudeToolSwitchStatus {
	cfgPath := m.claudeSettingsPath()
	claudeDir := filepath.Dir(cfgPath)
	configExists := fileExists(cfgPath)
	installed := configExists
	if !installed {
		if st, err := os.Stat(claudeDir); err == nil && st.IsDir() {
			installed = true
		}
	}
	if !installed {
		if _, err := exec.LookPath("claude"); err == nil {
			installed = true
		}
	}

	mode := ClaudeSwitchModeOfficial
	currentBaseURL := ""
	if configExists {
		if root, err := readJSONObjectFile(cfgPath); err == nil {
			if envMap, ok := root["env"].(map[string]any); ok {
				if v, ok := envMap["ANTHROPIC_BASE_URL"].(string); ok {
					currentBaseURL = strings.TrimSpace(v)
					if m.isLocalFacadeURL(currentBaseURL) {
						mode = ClaudeSwitchModeCairnBus
					}
				}
			}
		}
	}

	st := ClaudeToolSwitchStatus{
		Installed:      installed,
		ConfigExists:   configExists,
		ConfigPath:     cfgPath,
		Mode:           mode,
		ModeLabel:      claudeModeLabel(mode),
		CurrentBaseURL: currentBaseURL,
	}
	if meta, ok := m.readBaselineMeta("claude", "settings"); ok {
		st.HasBaselineSnapshot = true
		st.BaselineSnapshotID = meta.SnapshotID
		st.BaselineCreatedAt = meta.CreatedAt
	}
	if m.lastClaudeReceipt != nil {
		cp := *m.lastClaudeReceipt
		st.LastReceipt = &cp
	}
	return st
}

func claudeModeLabel(mode string) string {
	if mode == ClaudeSwitchModeCairnBus {
		return "路由器总线 / 家里算力"
	}
	return "官方原配置"
}

// SwitchClaudeMode switches Claude Code between "official" and "cairn_bus".
func (m *AIToolSwitchManager) SwitchClaudeMode(ctx context.Context, req ClaudeModeSwitchRequest) ClaudeModeSwitchResponse {
	targetMode := strings.ToLower(strings.TrimSpace(req.Mode))
	switch targetMode {
	case ClaudeSwitchModeOfficial, "restore", "default":
		return m.RestoreClaudeConfig(ctx)
	case ClaudeSwitchModeCairnBus, "bus", "router", "facade":
		return m.switchClaudeToCairnBus(ctx, req.APIKey)
	default:
		m.mu.Lock()
		st := m.detectClaudeLocked()
		m.mu.Unlock()
		return ClaudeModeSwitchResponse{
			OK:     false,
			Status: st,
			Error:  fmt.Sprintf("不支持的切换档位 %q（仅支持 official / cairn_bus）", req.Mode),
		}
	}
}

func (m *AIToolSwitchManager) switchClaudeToCairnBus(ctx context.Context, explicitKey string) ClaudeModeSwitchResponse {
	m.mu.Lock()
	cfgPath := m.claudeSettingsPath()
	beforeSt := m.detectClaudeLocked()

	var root map[string]any
	if fileExists(cfgPath) {
		parsed, err := readJSONObjectFile(cfgPath)
		if err != nil {
			m.mu.Unlock()
			return ClaudeModeSwitchResponse{
				OK:     false,
				Status: beforeSt,
				Error:  fmt.Sprintf("现有 %s 不是有效的 JSON 对象，已中止写入以保护原配置: %v", cfgPath, err),
			}
		}
		root = parsed
	} else {
		root = map[string]any{}
	}

	var envMap map[string]any
	if existingEnv, ok := root["env"]; ok && existingEnv != nil {
		casted, ok := existingEnv.(map[string]any)
		if !ok {
			m.mu.Unlock()
			return ClaudeModeSwitchResponse{
				OK:     false,
				Status: beforeSt,
				Error:  "现有 settings.json 的 env 字段不是 JSON 对象，已中止写入以保护原配置。",
			}
		}
		envMap = casted
	} else {
		envMap = map[string]any{}
	}

	// Anti-overwrite protection: if already in cairn_bus mode, NEVER create or overwrite the official baseline!
	var snapID string
	if beforeSt.Mode == ClaudeSwitchModeCairnBus {
		if meta, ok := m.readBaselineMeta("claude", "settings"); ok {
			snapID = meta.SnapshotID
		}
		m.recordHistoryCopy("claude", "settings", cfgPath)
	} else {
		meta, err := m.captureBaselineIfAbsent("claude", "settings", cfgPath)
		if err != nil {
			m.mu.Unlock()
			return ClaudeModeSwitchResponse{
				OK:     false,
				Status: beforeSt,
				Error:  "创建原始配置快照失败，已中止写入: " + err.Error(),
			}
		}
		snapID = meta.SnapshotID
	}

	facadeBase := m.resolveFacadeBaseURL()
	token := m.resolveEffectiveToken(explicitKey)

	envMap["ANTHROPIC_BASE_URL"] = facadeBase
	envMap["ANTHROPIC_AUTH_TOKEN"] = token
	envMap["ANTHROPIC_API_KEY"] = token
	root["env"] = envMap

	if err := writeJSONObjectAtomic(cfgPath, root); err != nil {
		m.mu.Unlock()
		return ClaudeModeSwitchResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "原子写入 Claude Code settings.json 失败: " + err.Error(),
		}
	}

	beforeSummary := fmt.Sprintf("档位: %s", beforeSt.ModeLabel)
	if beforeSt.CurrentBaseURL != "" {
		beforeSummary += fmt.Sprintf(" (%s)", beforeSt.CurrentBaseURL)
	}
	afterSummary := fmt.Sprintf("档位: %s (%s)", claudeModeLabel(ClaudeSwitchModeCairnBus), facadeBase)

	receipt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     "ai_tool_switch",
		Action:        "claude_switch_bus",
		RiskLevel:     RiskGreen,
		Status:        "executed",
		Summary:       fmt.Sprintf("已将 Claude Code 切换至本机固定入口 %s", facadeBase),
		TargetPath:    cfgPath,
		BeforeSummary: beforeSummary,
		AfterSummary:  afterSummary,
		SnapshotID:    snapID,
		CanRollback:   true,
		Detail: map[string]any{
			"mode":               ClaudeSwitchModeCairnBus,
			"anthropic_base_url": facadeBase,
			"token_masked":       FormatMaskedToken(token),
		},
	}
	m.lastClaudeReceipt = &receipt
	afterSt := m.detectClaudeLocked()
	m.mu.Unlock()

	probe := m.probeLocalFacade(ctx, token)
	return ClaudeModeSwitchResponse{
		OK:      true,
		Status:  afterSt,
		Probe:   &probe,
		Receipt: receipt,
	}
}

// RestoreClaudeConfig restores ~/.claude/settings.json from the immutable official baseline snapshot
// (or precisely strips local facade env keys if no baseline exists).
func (m *AIToolSwitchManager) RestoreClaudeConfig(ctx context.Context) ClaudeModeSwitchResponse {
	m.mu.Lock()
	defer m.mu.Unlock()

	cfgPath := m.claudeSettingsPath()
	beforeSt := m.detectClaudeLocked()

	meta, restored, err := m.restoreBaseline("claude", "settings", cfgPath)
	if err != nil {
		return ClaudeModeSwitchResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "恢复 Claude Code 原始快照失败: " + err.Error(),
		}
	}

	summary := ""
	snapID := meta.SnapshotID
	if restored {
		if meta.ExistedBefore {
			summary = "已从原始基准快照无损还原 Claude Code 配置"
		} else {
			summary = "已清理新增的 settings.json，恢复为切换前状态"
		}
	} else if fileExists(cfgPath) {
		root, rErr := readJSONObjectFile(cfgPath)
		if rErr != nil {
			return ClaudeModeSwitchResponse{
				OK:     false,
				Status: beforeSt,
				Error:  "读取 settings.json 失败: " + rErr.Error(),
			}
		}
		changed := false
		if envMap, ok := root["env"].(map[string]any); ok {
			if base, ok := envMap["ANTHROPIC_BASE_URL"].(string); ok && m.isLocalFacadeURL(base) {
				delete(envMap, "ANTHROPIC_BASE_URL")
				delete(envMap, "ANTHROPIC_AUTH_TOKEN")
				delete(envMap, "ANTHROPIC_API_KEY")
				if len(envMap) == 0 {
					delete(root, "env")
				} else {
					root["env"] = envMap
				}
				changed = true
			}
		}
		if changed {
			if wErr := writeJSONObjectAtomic(cfgPath, root); wErr != nil {
				return ClaudeModeSwitchResponse{
					OK:     false,
					Status: beforeSt,
					Error:  "写入还原后的 settings.json 失败: " + wErr.Error(),
				}
			}
			summary = "已精准移除本机入口注入字段，恢复为官方原配置"
		} else {
			summary = "当前已是官方原配置，无需还原"
		}
	} else {
		summary = "当前已是官方原配置，无需还原"
	}

	receipt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     "ai_tool_switch",
		Action:        "claude_restore_official",
		RiskLevel:     RiskGreen,
		Status:        "rolled_back",
		Summary:       summary,
		TargetPath:    cfgPath,
		BeforeSummary: fmt.Sprintf("档位: %s", beforeSt.ModeLabel),
		AfterSummary:  fmt.Sprintf("档位: %s", claudeModeLabel(ClaudeSwitchModeOfficial)),
		SnapshotID:    snapID,
		CanRollback:   false,
		RolledBack:    true,
	}
	m.lastClaudeReceipt = &receipt
	afterSt := m.detectClaudeLocked()
	return ClaudeModeSwitchResponse{
		OK:      true,
		Status:  afterSt,
		Receipt: receipt,
	}
}

// ============================================================================
// WorkBuddy Unified Connect & Restore (~/.workbuddy/mcp.json + models.json)
// ============================================================================

func (m *AIToolSwitchManager) workBuddyPaths() (mcpPath, modelsPath string) {
	home := m.resolveHomeDir()
	mcpPath = filepath.Join(home, ".workbuddy", "mcp.json")
	modelsPath = filepath.Join(home, ".workbuddy", "models.json")
	return mcpPath, modelsPath
}

func (m *AIToolSwitchManager) detectWorkBuddyLocked() WorkBuddyToolSwitchStatus {
	mcpPath, modelsPath := m.workBuddyPaths()
	wbDir := filepath.Dir(mcpPath)
	installed := fileExists(mcpPath) || fileExists(modelsPath)
	if !installed {
		if st, err := os.Stat(wbDir); err == nil && st.IsDir() {
			installed = true
		}
	}

	mcpConnected := false
	if root, err := readJSONObjectFile(mcpPath); err == nil {
		if servers, ok := root["mcpServers"].(map[string]any); ok {
			if _, ok := servers[WorkBuddyDesktopMcpServerName]; ok {
				mcpConnected = true
			} else if _, ok := servers[DefaultServerName]; ok {
				mcpConnected = true
			}
		}
	}

	modelsConnected := false
	providerBase := ""
	if entries, err := readWorkBuddyModelsArray(modelsPath); err == nil {
		for _, item := range entries {
			if m.isWorkBuddyFacadeModelEntry(item) {
				modelsConnected = true
				providerBase = m.resolveFacadeBaseURL() + "/v1"
				break
			}
		}
	}

	st := WorkBuddyToolSwitchStatus{
		Installed:        installed,
		McpConfigPath:    mcpPath,
		McpConnected:     mcpConnected,
		ModelsConfigPath: modelsPath,
		ModelsConnected:  modelsConnected,
		Connected:        mcpConnected && modelsConnected,
		ProviderBaseURL:  providerBase,
	}
	if meta, ok := m.readBaselineMeta("workbuddy", "models"); ok {
		st.HasBaselineSnapshot = true
		st.BaselineSnapshotID = meta.SnapshotID
	} else if meta, ok := m.readBaselineMeta("workbuddy", "mcp"); ok {
		st.HasBaselineSnapshot = true
		st.BaselineSnapshotID = meta.SnapshotID
	}
	if m.lastWorkBuddyReceipt != nil {
		cp := *m.lastWorkBuddyReceipt
		st.LastReceipt = &cp
	}
	return st
}

func (m *AIToolSwitchManager) isWorkBuddyFacadeModelEntry(item map[string]any) bool {
	if item == nil {
		return false
	}
	if marked, ok := item[workBuddyFacadeMarkerKey].(bool); ok && marked {
		return true
	}
	rawURL := strings.TrimSpace(firstString(item, "url", "baseURL", "base_url"))
	return m.isLocalFacadeURL(rawURL)
}

// ConnectWorkBuddy preserves/registers ~/.workbuddy/mcp.json AND injects the local fixed facade
// provider (http://127.0.0.1:<port>/v1/chat/completions) into ~/.workbuddy/models.json with
// anti-overwrite baseline snapshots and a white-box receipt.
func (m *AIToolSwitchManager) ConnectWorkBuddy(ctx context.Context, req WorkBuddyConnectRequest) WorkBuddyConnectResponse {
	m.mu.Lock()
	home := m.resolveHomeDir()
	mcpPath, modelsPath := m.workBuddyPaths()
	beforeSt := m.detectWorkBuddyLocked()

	// 0. Pre-validate BOTH existing files BEFORE creating snapshots or mutating either file (no partial writes).
	if fileExists(mcpPath) {
		if _, rErr := readJSONObjectFile(mcpPath); rErr != nil {
			m.mu.Unlock()
			return WorkBuddyConnectResponse{
				OK:     false,
				Status: beforeSt,
				Error:  fmt.Sprintf("现有 %s JSON 格式异常，已中止写入以保护原配置: %v", mcpPath, rErr),
			}
		}
	}
	var existing []map[string]any
	if fileExists(modelsPath) {
		parsed, rErr := readWorkBuddyModelsArray(modelsPath)
		if rErr != nil {
			m.mu.Unlock()
			return WorkBuddyConnectResponse{
				OK:     false,
				Status: beforeSt,
				Error:  fmt.Sprintf("现有 %s JSON 格式异常，已中止写入以保护原配置: %v", modelsPath, rErr),
			}
		}
		existing = parsed
	} else {
		if mkErr := os.MkdirAll(filepath.Dir(modelsPath), 0o755); mkErr != nil {
			m.mu.Unlock()
			return WorkBuddyConnectResponse{
				OK:     false,
				Status: beforeSt,
				Error:  "创建 WorkBuddy 配置目录失败: " + mkErr.Error(),
			}
		}
	}

	// 1. Capture baseline snapshots (anti-overwrite protected) for both mcp.json and models.json.
	mcpMeta, err := m.captureBaselineIfAbsent("workbuddy", "mcp", mcpPath)
	if err != nil {
		m.mu.Unlock()
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "备份 WorkBuddy mcp.json 基准快照失败: " + err.Error(),
		}
	}
	modelsMeta, err := m.captureBaselineIfAbsent("workbuddy", "models", modelsPath)
	if err != nil {
		m.mu.Unlock()
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "备份 WorkBuddy models.json 基准快照失败: " + err.Error(),
		}
	}

	// 2. Ensure ~/.workbuddy/mcp.json has the cairn-desktop MCP entry (preserving all existing MCP servers).
	exePath := ""
	if m.exePathFn != nil {
		exePath = strings.TrimSpace(m.exePathFn())
	}
	env := DefaultPathsEnv()
	env.UserProfile = home
	wbRes, wbErr := BootstrapWorkBuddyOnboardingWithEnv(env, exePath)
	if wbErr != nil || !wbRes.OK {
		errMsg := "写入 WorkBuddy MCP 配置失败"
		if wbErr != nil {
			errMsg += ": " + wbErr.Error()
		}
		m.mu.Unlock()
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  errMsg,
		}
	}

	// 3. Losslessly inject local fixed facade OpenAI-compatible provider into ~/.workbuddy/models.json.

	// Keep all non-facade user models untouched.
	merged := make([]map[string]any, 0, len(existing)+2)
	for _, item := range existing {
		if m.isWorkBuddyFacadeModelEntry(item) {
			continue
		}
		merged = append(merged, item)
	}

	facadeBase := m.resolveFacadeBaseURL()
	chatEndpoint := facadeBase + "/v1/chat/completions"
	token := m.resolveEffectiveToken(req.APIKey)

	facadeEntry := buildWorkBuddyModelEntry("cairn-auto", chatEndpoint, token)
	facadeEntry["name"] = "路由器统一总线 (cairn-auto)"
	facadeEntry[workBuddyFacadeMarkerKey] = true
	merged = append(merged, facadeEntry)

	encoded, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		m.mu.Unlock()
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "序列化 WorkBuddy models.json 失败: " + err.Error(),
		}
	}
	encoded = append(encoded, '\n')
	if err := writeFileAtomic(modelsPath, encoded, 0o600); err != nil {
		m.mu.Unlock()
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "原子写入 WorkBuddy models.json 失败: " + err.Error(),
		}
	}

	receipt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     "ai_tool_switch",
		Action:        "workbuddy_connect",
		RiskLevel:     RiskGreen,
		Status:        "executed",
		Summary:       fmt.Sprintf("已为 WorkBuddy 接入本机 MCP 与统一模型入口 %s/v1", facadeBase),
		TargetPath:    modelsPath,
		BeforeSummary: fmt.Sprintf("MCP=%v, 模型入口=%v", beforeSt.McpConnected, beforeSt.ModelsConnected),
		AfterSummary:  fmt.Sprintf("MCP=已接入, 模型入口=%s/v1", facadeBase),
		SnapshotID:    modelsMeta.SnapshotID,
		CanRollback:   true,
		Detail: map[string]any{
			"mcp_config_path":    mcpPath,
			"mcp_snapshot_id":    mcpMeta.SnapshotID,
			"models_config_path": modelsPath,
			"models_snapshot_id": modelsMeta.SnapshotID,
			"provider_base_url":  facadeBase + "/v1",
		},
	}
	m.lastWorkBuddyReceipt = &receipt
	afterSt := m.detectWorkBuddyLocked()
	m.mu.Unlock()

	probe := m.probeLocalFacade(ctx, token)
	return WorkBuddyConnectResponse{
		OK:      true,
		Status:  afterSt,
		Probe:   &probe,
		Receipt: receipt,
	}
}

// RestoreWorkBuddy atomically restores WorkBuddy's models.json and mcp.json from baseline snapshots
// (or precisely strips our injected entries if no baseline exists).
func (m *AIToolSwitchManager) RestoreWorkBuddy(ctx context.Context) WorkBuddyConnectResponse {
	m.mu.Lock()
	defer m.mu.Unlock()

	mcpPath, modelsPath := m.workBuddyPaths()
	beforeSt := m.detectWorkBuddyLocked()

	modelsMeta, modelsRestored, err := m.restoreBaseline("workbuddy", "models", modelsPath)
	if err != nil {
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "恢复 WorkBuddy models.json 快照失败: " + err.Error(),
		}
	}
	if !modelsRestored && fileExists(modelsPath) {
		if existing, rErr := readWorkBuddyModelsArray(modelsPath); rErr == nil {
			filtered := make([]map[string]any, 0, len(existing))
			removed := false
			for _, item := range existing {
				if m.isWorkBuddyFacadeModelEntry(item) {
					removed = true
					continue
				}
				filtered = append(filtered, item)
			}
			if removed {
				enc, mErr := json.MarshalIndent(filtered, "", "  ")
				if mErr == nil {
					enc = append(enc, '\n')
					_ = writeFileAtomic(modelsPath, enc, 0o600)
				}
			}
		}
	}

	mcpMeta, mcpRestored, err := m.restoreBaseline("workbuddy", "mcp", mcpPath)
	if err != nil {
		return WorkBuddyConnectResponse{
			OK:     false,
			Status: beforeSt,
			Error:  "恢复 WorkBuddy mcp.json 快照失败: " + err.Error(),
		}
	}
	if !mcpRestored && fileExists(mcpPath) {
		_ = RemoveMcpJSONConfig("WorkBuddy", mcpPath, WorkBuddyDesktopMcpServerName)
	}

	snapID := modelsMeta.SnapshotID
	if snapID == "" {
		snapID = mcpMeta.SnapshotID
	}
	receipt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     "ai_tool_switch",
		Action:        "workbuddy_restore",
		RiskLevel:     RiskGreen,
		Status:        "rolled_back",
		Summary:       "已还原 WorkBuddy 模型入口与 MCP 配置至接入前状态",
		TargetPath:    modelsPath,
		BeforeSummary: fmt.Sprintf("MCP=%v, 模型入口=%v", beforeSt.McpConnected, beforeSt.ModelsConnected),
		AfterSummary:  "已恢复至原始配置",
		SnapshotID:    snapID,
		CanRollback:   false,
		RolledBack:    true,
	}
	m.lastWorkBuddyReceipt = &receipt
	afterSt := m.detectWorkBuddyLocked()
	return WorkBuddyConnectResponse{
		OK:      true,
		Status:  afterSt,
		Receipt: receipt,
	}
}

// ============================================================================
// Safe JSON Object File Helpers
// ============================================================================

func readJSONObjectFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(stripUTF8BOM(raw))
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("JSON 根节点为 null，非对象")
	}
	return obj, nil
}

func writeJSONObjectAtomic(path string, obj map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	// Validate serialized JSON before atomic replace.
	var check map[string]any
	if err := json.Unmarshal(encoded, &check); err != nil {
		return fmt.Errorf("JSON 校验失败: %w", err)
	}
	return writeFileAtomic(path, encoded, 0o600)
}
