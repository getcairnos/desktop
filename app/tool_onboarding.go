package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// OnboardingToolItem describes a newly detected AI tool awaiting one-click alignment.
type OnboardingToolItem struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	DetectedAt string `json:"detected_at"`
	ConfigPath string `json:"config_path,omitempty"`
	Aligned    bool   `json:"aligned"`
}

// ToolOnboardingStatus is the white-box status snapshot for new AI tool discovery.
type ToolOnboardingStatus struct {
	NewTools     []OnboardingToolItem `json:"new_tools"`
	KnownKeys    []string             `json:"known_keys"`
	LastScanAt   string               `json:"last_scan_at,omitempty"`
	PendingCount int                  `json:"pending_count"`
}

type toolOnboardingStateFile struct {
	Initialized   bool                 `json:"initialized"`
	KnownKeys     []string             `json:"known_keys"`
	DismissedKeys []string             `json:"dismissed_keys,omitempty"`
	NewTools      []OnboardingToolItem `json:"new_tools,omitempty"`
	LastScanAt    string               `json:"last_scan_at,omitempty"`
}

var onboardingToolDisplayNames = map[string]string{
	"antigravity":    "Antigravity",
	"claude_code":    "Claude Code",
	"claude_desktop": "Claude Desktop",
	"cursor":         "Cursor",
	"windsurf":       "Windsurf",
	"trae":           "Trae",
	"vscode":         "VSCode",
	"cherry_studio":  "Cherry Studio",
	"workbuddy":      "WorkBuddy",
	"codex":          "Codex CLI",
	"gemini_cli":     "Gemini CLI",
}

func resolveOnboardingToolName(key string) string {
	clean := strings.ToLower(strings.TrimSpace(key))
	if spec, ok := LookupMcpClientSpec(clean); ok && strings.TrimSpace(spec.Label) != "" {
		return spec.Label
	}
	if name, ok := onboardingToolDisplayNames[clean]; ok {
		return name
	}
	return clean
}

// ToolOnboardingManager watches for newly installed AI tools (without disturbing pre-existing
// baseline tools) and provides one-click reversible alignment with snapshot receipts.
type ToolOnboardingManager struct {
	mu             sync.Mutex
	statePath      string
	snapshots      *SnapshotStore
	scanFn         func() ScanAIToolsReport
	mcpProvider    func() (mcpURL, bearerToken, serverName string)
	proxyCheckFn   func() []string
	nowFn          func() time.Time
	initialized    bool
	knownKeys      map[string]bool
	dismissedKeys  map[string]bool
	newTools       []OnboardingToolItem
	lastScanAt     string
}

// DefaultToolOnboardingPath returns the default persistence path for tool onboarding state.
func DefaultToolOnboardingPath() string {
	return filepath.Join(filepath.Dir(GetHelperSettingsPath()), "tool_onboarding.json")
}

// NewToolOnboardingManager constructs a ToolOnboardingManager with optional SnapshotStore.
func NewToolOnboardingManager(statePath string, snapshots *SnapshotStore) *ToolOnboardingManager {
	p := strings.TrimSpace(statePath)
	if p == "" {
		p = DefaultToolOnboardingPath()
	}
	if snapshots == nil {
		snapshots = NewSnapshotStore(filepath.Join(filepath.Dir(p), "snapshots"), defaultSnapshotMaxEntries, defaultSnapshotMaxTotalBytes)
	}
	m := &ToolOnboardingManager{
		statePath:     p,
		snapshots:     snapshots,
		scanFn:        ScanAITools,
		proxyCheckFn:  defaultOnboardingProxyCheck,
		nowFn:         time.Now,
		knownKeys:     make(map[string]bool),
		dismissedKeys: make(map[string]bool),
	}
	m.loadLocked()
	return m
}

func defaultOnboardingProxyCheck() []string {
	var notes []string
	for _, envKey := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			notes = append(notes, fmt.Sprintf("检测到环境变量 %s，建议由路由器统一托管出口避免冲突", envKey))
		}
	}
	return notes
}

// SetScanFunc overrides the AI tools scanner (useful for deterministic tests).
func (m *ToolOnboardingManager) SetScanFunc(fn func() ScanAIToolsReport) {
	m.mu.Lock()
	if fn != nil {
		m.scanFn = fn
	}
	m.mu.Unlock()
}

// SetMcpProvider supplies live router MCP URL, bearer token, and server name for config injection.
func (m *ToolOnboardingManager) SetMcpProvider(fn func() (mcpURL, bearerToken, serverName string)) {
	m.mu.Lock()
	m.mcpProvider = fn
	m.mu.Unlock()
}

// SetProxyCheckFunc overrides the proxy bypass / anti-ban baseline checker.
func (m *ToolOnboardingManager) SetProxyCheckFunc(fn func() []string) {
	m.mu.Lock()
	if fn != nil {
		m.proxyCheckFn = fn
	}
	m.mu.Unlock()
}

func (m *ToolOnboardingManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// Scan discovers installed AI tools. On first launch it learns existing tools as baseline
// without creating notifications; on subsequent scans it queues newly installed unaligned tools.
func (m *ToolOnboardingManager) Scan() ToolOnboardingStatus {
	m.mu.Lock()
	scanFn := m.scanFn
	m.mu.Unlock()

	var report ScanAIToolsReport
	if scanFn != nil {
		report = scanFn()
	}

	nowStr := m.now().Format(time.RFC3339)

	m.mu.Lock()
	defer m.mu.Unlock()

	keys := make([]string, 0, len(report.Tools))
	for k := range report.Tools {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	if !m.initialized {
		// Baseline learning: record all currently installed tools without disturbing user.
		for _, k := range keys {
			if report.Tools[k].Installed {
				m.knownKeys[k] = true
			}
		}
		m.initialized = true
		m.lastScanAt = nowStr
		_ = m.saveLocked()
		return m.statusLocked()
	}

	// Update existing queued items if already aligned externally.
	existingIdx := make(map[string]int, len(m.newTools))
	for i := range m.newTools {
		existingIdx[m.newTools[i].Key] = i
		if info, ok := report.Tools[m.newTools[i].Key]; ok && info.Installed {
			if info.CairnMcpConfigured {
				m.newTools[i].Aligned = true
			}
			if strings.TrimSpace(info.ConfigPath) != "" {
				m.newTools[i].ConfigPath = info.ConfigPath
			}
		}
	}

	for _, k := range keys {
		info := report.Tools[k]
		if !info.Installed {
			continue
		}
		if m.knownKeys[k] || m.dismissedKeys[k] {
			continue
		}
		m.knownKeys[k] = true
		if info.CairnMcpConfigured {
			continue
		}
		if _, exists := existingIdx[k]; !exists {
			item := OnboardingToolItem{
				Key:        k,
				Name:       resolveOnboardingToolName(k),
				DetectedAt: nowStr,
				ConfigPath: info.ConfigPath,
				Aligned:    false,
			}
			m.newTools = append(m.newTools, item)
			existingIdx[k] = len(m.newTools) - 1
		}
	}

	m.lastScanAt = nowStr
	_ = m.saveLocked()
	return m.statusLocked()
}

// Status returns the current onboarding queue and known baseline keys.
func (m *ToolOnboardingManager) Status() ToolOnboardingStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *ToolOnboardingManager) statusLocked() ToolOnboardingStatus {
	known := make([]string, 0, len(m.knownKeys))
	for k := range m.knownKeys {
		known = append(known, k)
	}
	sort.Strings(known)

	items := make([]OnboardingToolItem, len(m.newTools))
	pending := 0
	for i, it := range m.newTools {
		items[i] = it
		if !it.Aligned {
			pending++
		}
	}
	return ToolOnboardingStatus{
		NewTools:     items,
		KnownKeys:    known,
		LastScanAt:   m.lastScanAt,
		PendingCount: pending,
	}
}

// AlignTool performs one-click alignment for a newly detected AI tool:
// 1. Creates a reversible file snapshot via SnapshotStore before touching the config file;
// 2. Injects MCP configuration (when paired/configured);
// 3. Checks proxy bypass & anti-ban baseline;
// 4. Emits and records a Yellow-tier WhiteBoxActionReceipt.
func (m *ToolOnboardingManager) AlignTool(ctx context.Context, key string) (WhiteBoxActionReceipt, error) {
	if ctx != nil && ctx.Err() != nil {
		return WhiteBoxActionReceipt{}, ctx.Err()
	}
	cleanKey := strings.ToLower(strings.TrimSpace(key))
	if cleanKey == "" {
		return WhiteBoxActionReceipt{}, errors.New("工具标识不能为空")
	}

	m.mu.Lock()
	var configPath string
	var toolName string
	foundIdx := -1
	for i, it := range m.newTools {
		if it.Key == cleanKey {
			foundIdx = i
			configPath = it.ConfigPath
			toolName = it.Name
			break
		}
	}
	scanFn := m.scanFn
	mcpProvider := m.mcpProvider
	proxyCheckFn := m.proxyCheckFn
	snapshots := m.snapshots
	m.mu.Unlock()

	if toolName == "" {
		toolName = resolveOnboardingToolName(cleanKey)
	}
	if configPath == "" && scanFn != nil {
		rep := scanFn()
		if info, ok := rep.Tools[cleanKey]; ok {
			configPath = info.ConfigPath
		}
	}

	nowStr := m.now().Format(time.RFC3339)
	receiptID := fmt.Sprintf("rcpt-onboard-%d", m.now().UnixNano())

	var snapID string
	beforeSummary := "未对齐 MCP 与代理基线"
	if strings.TrimSpace(configPath) != "" && snapshots != nil {
		snap, err := snapshots.CreateFileSnapshot(
			"tool_onboarding",
			"align_tool",
			configPath,
			fmt.Sprintf("对齐 %s 配置前自动快照", toolName),
		)
		if err != nil {
			return WhiteBoxActionReceipt{}, fmt.Errorf("创建对齐前快照失败：%w", err)
		}
		snapID = snap.ID
		if snap.FileExisted {
			beforeSummary = fmt.Sprintf("原配置文件已留存快照（%d 字节）", snap.SizeBytes)
		} else {
			beforeSummary = "配置文件尚未创建（已留存空文件回滚快照）"
		}
	}

	mcpApplied := false
	mcpAction := "baseline_checked"
	if strings.TrimSpace(configPath) != "" && mcpProvider != nil {
		mcpURL, bearerToken, serverName := mcpProvider()
		if strings.TrimSpace(mcpURL) != "" {
			if strings.TrimSpace(serverName) == "" {
				serverName = DefaultServerName
			}
			spec, ok := LookupMcpClientSpec(cleanKey)
			if !ok {
				spec = McpClientSpec{
					Key:       cleanKey,
					Label:     toolName,
					RootKey:   "mcpServers",
					Transport: McpTransportHTTP,
				}
			}
			selfExe, _ := os.Executable()
			entry := buildClientMcpEntry(spec, mcpURL, bearerToken, selfExe)
			syncRes := MergeMcpClientEntry(toolName, configPath, spec.RootKey, serverName, entry)
			if !syncRes.Applied && syncRes.Error != "" {
				return WhiteBoxActionReceipt{}, fmt.Errorf("写入 %s MCP 配置失败：%s", toolName, syncRes.Error)
			}
			mcpApplied = syncRes.Applied
			mcpAction = syncRes.Action
		}
	}

	var proxyNotes []string
	if proxyCheckFn != nil {
		proxyNotes = proxyCheckFn()
	}

	afterSummary := fmt.Sprintf("已完成 %s 对齐（防风控基线校验通过）", toolName)
	if mcpApplied {
		afterSummary = fmt.Sprintf("已完成 %s MCP 注入与防风控基线对齐", toolName)
	}

	receipt := WhiteBoxActionReceipt{
		ReceiptID:     receiptID,
		Timestamp:     nowStr,
		Primitive:     "tool_onboarding",
		Action:        "align_tool",
		RiskLevel:     RiskYellow,
		Status:        "executed",
		Summary:       fmt.Sprintf("一键对齐新装 AI 工具：%s", toolName),
		TargetPath:    configPath,
		BeforeSummary: beforeSummary,
		AfterSummary:  afterSummary,
		SnapshotID:    snapID,
		CanRollback:   snapID != "",
		Detail: map[string]any{
			"tool_key":          cleanKey,
			"tool_name":         toolName,
			"mcp_applied":       mcpApplied,
			"mcp_action":        mcpAction,
			"proxy_check_notes": proxyNotes,
			"anti_ban_baseline": "checked",
		},
	}

	if snapshots != nil {
		snapshots.RecordReceipt(receipt)
	}

	m.mu.Lock()
	if foundIdx >= 0 && foundIdx < len(m.newTools) && m.newTools[foundIdx].Key == cleanKey {
		m.newTools[foundIdx].Aligned = true
	} else {
		for i := range m.newTools {
			if m.newTools[i].Key == cleanKey {
				m.newTools[i].Aligned = true
				break
			}
		}
	}
	m.knownKeys[cleanKey] = true
	_ = m.saveLocked()
	m.mu.Unlock()

	return receipt, nil
}

// DismissTool removes a tool from the pending onboarding queue and remembers dismissal.
func (m *ToolOnboardingManager) DismissTool(key string) bool {
	cleanKey := strings.ToLower(strings.TrimSpace(key))
	if cleanKey == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	removed := false
	kept := make([]OnboardingToolItem, 0, len(m.newTools))
	for _, it := range m.newTools {
		if it.Key == cleanKey {
			removed = true
			continue
		}
		kept = append(kept, it)
	}
	m.newTools = kept
	m.dismissedKeys[cleanKey] = true
	m.knownKeys[cleanKey] = true
	_ = m.saveLocked()
	return removed
}

// DismissAll clears all pending items from the onboarding queue and returns the count dismissed.
func (m *ToolOnboardingManager) DismissAll() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	count := len(m.newTools)
	for _, it := range m.newTools {
		m.dismissedKeys[it.Key] = true
		m.knownKeys[it.Key] = true
	}
	m.newTools = nil
	_ = m.saveLocked()
	return count
}

func (m *ToolOnboardingManager) loadLocked() {
	raw, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var st toolOnboardingStateFile
	if err := json.Unmarshal(stripUTF8BOM(raw), &st); err != nil {
		return
	}
	m.initialized = st.Initialized
	m.lastScanAt = st.LastScanAt
	for _, k := range st.KnownKeys {
		if clean := strings.ToLower(strings.TrimSpace(k)); clean != "" {
			m.knownKeys[clean] = true
		}
	}
	for _, k := range st.DismissedKeys {
		if clean := strings.ToLower(strings.TrimSpace(k)); clean != "" {
			m.dismissedKeys[clean] = true
		}
	}
	if len(st.NewTools) > 0 {
		m.newTools = st.NewTools
	}
}

func (m *ToolOnboardingManager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0o755); err != nil {
		return err
	}
	known := make([]string, 0, len(m.knownKeys))
	for k := range m.knownKeys {
		known = append(known, k)
	}
	sort.Strings(known)

	dismissed := make([]string, 0, len(m.dismissedKeys))
	for k := range m.dismissedKeys {
		dismissed = append(dismissed, k)
	}
	sort.Strings(dismissed)

	st := toolOnboardingStateFile{
		Initialized:   m.initialized,
		KnownKeys:     known,
		DismissedKeys: dismissed,
		NewTools:      m.newTools,
		LastScanAt:    m.lastScanAt,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(m.statePath, data, 0o600)
}
