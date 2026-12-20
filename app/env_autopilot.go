package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	SceneCompanyCairnLAN = "company_cairn_lan"
	SceneRoamingGuard    = "roaming_guard"
	SceneDomesticNetwork = "domestic_network"
	SceneOverseasNetwork = "overseas_network"

	LadderL0OfflineDeterministic = "L0_offline_deterministic"
	LadderL1OfflineLocalModel    = "L1_offline_local_model"
	LadderL2CloudAIPool          = "L2_cloud_ai_pool"

	autopilotChangeCooldown = 30 * time.Second
)

// AutopilotEnvSnapshot is a strictly sanitized (zero-credential) environment & network
// health snapshot passed to the local AI pool for plain-language diagnosis.
type AutopilotEnvSnapshot struct {
	CapturedAt          string   `json:"captured_at"`
	Scene               string   `json:"scene"`
	SceneLabel          string   `json:"scene_label"`
	SceneSummary        string   `json:"scene_summary"`
	RouterPaired        bool     `json:"router_paired"`
	RouterConnected     bool     `json:"router_connected"`
	LANVerified         bool     `json:"lan_verified"`
	LANMismatchReason   string   `json:"lan_mismatch_reason,omitempty"`
	RoamingTunnelActive bool     `json:"roaming_tunnel_active"`
	RoamingFailClosed   bool     `json:"roaming_fail_closed"`
	TargetRegion        string   `json:"target_region,omitempty"`
	SystemProxyConflict bool     `json:"system_proxy_conflict"`
	EnvProxyConflict    bool     `json:"env_proxy_conflict"`
	DevProxyIssues      int      `json:"dev_proxy_issues"`
	HostsConflictCount  int      `json:"hosts_conflict_count"`
	ThirdPartyVPNNames  []string `json:"third_party_vpn_names,omitempty"`
	EnvConsistent       bool     `json:"env_consistent"`
	EnvSummary          string   `json:"env_summary,omitempty"`
	IssueCount          int      `json:"issue_count"`
	IssueSummaries      []string `json:"issue_summaries,omitempty"`
}

// AutopilotRepairAction describes a recommended or executed whitelisted safe repair step.
type AutopilotRepairAction struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Reason  string `json:"reason,omitempty"`
	Applied bool   `json:"applied"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
}

// AutopilotDiagResult is the white-box plain-language diagnosis and repair receipt.
type AutopilotDiagResult struct {
	OK                 bool                    `json:"ok"`
	Trigger            string                  `json:"trigger"`
	Scene              string                  `json:"scene"`
	SceneLabel         string                  `json:"scene_label"`
	SceneSummary       string                  `json:"scene_summary"`
	Diagnosis          string                  `json:"diagnosis"`
	RootCause          string                  `json:"root_cause,omitempty"`
	RecommendedActions []AutopilotRepairAction `json:"recommended_actions"`
	ExecutedActions    []AutopilotRepairAction `json:"executed_actions,omitempty"`
	FixedCount         int                     `json:"fixed_count"`
	RemainingIssues    int                     `json:"remaining_issues"`
	ReceiptMessage     string                  `json:"receipt_message,omitempty"`
	AISource           string                  `json:"ai_source"` // "local_pool" | "router_fallback" | "local_rules"
	EngineUsed         string                  `json:"engine_used,omitempty"`
	LadderLevel        string                  `json:"ladder_level"` // "L0_offline_deterministic" | "L1_offline_local_model" | "L2_cloud_ai_pool"
	LadderTrail        []string                `json:"ladder_trail,omitempty"`
	OfflineRescued     bool                    `json:"offline_rescued,omitempty"`
	DurationMs         int64                   `json:"duration_ms"`
	UpdatedAt          string                  `json:"updated_at"`
}

// AutopilotStatusSnapshot is returned by GET /api/autopilot/status for the top WebPanel card.
type AutopilotStatusSnapshot struct {
	Scene           string                 `json:"scene"`
	SceneLabel      string                 `json:"scene_label"`
	SceneSummary    string                 `json:"scene_summary"`
	IssueCount      int                    `json:"issue_count"`
	IssueSummaries  []string               `json:"issue_summaries,omitempty"`
	Running         bool                   `json:"running"`
	LastResult      *AutopilotDiagResult   `json:"last_result,omitempty"`
	RoamingSentinel *RoamingSentinelStatus `json:"roaming_sentinel,omitempty"`
}

// EnvAutopilotManager coordinates environment change sensing, L0->L1->L2 offline-resilient
// diagnosis, proactive roaming anti-ban sentinel checks, and whitelisted safe self-healing actions.
type EnvAutopilotManager struct {
	mu               sync.Mutex
	app              *AppController
	pool             *LocalAIPool
	sentinel         *RoamingSentinel
	nowFn            func() time.Time
	isOfflineFn      func() bool
	collectConflicts func(routerIP string, connected, ownRoaming bool) LocalOSConflictSnapshot
	scanDevProxies   func() DevProxyReport
	flushDNS         func(ctx context.Context) FlushDNSResult

	running      bool
	lastSceneSig string
	lastAutoAt   time.Time
	lastResult   *AutopilotDiagResult
}

func NewEnvAutopilotManager(app *AppController, pool *LocalAIPool) *EnvAutopilotManager {
	return &EnvAutopilotManager{
		app:              app,
		pool:             pool,
		sentinel:         NewRoamingSentinel(nil),
		nowFn:            time.Now,
		collectConflicts: CollectLocalOSConflicts,
		scanDevProxies:   ScanDevProxies,
		flushDNS:         FlushDNS,
	}
}

func (m *EnvAutopilotManager) SetRoamingSentinel(s *RoamingSentinel) {
	m.mu.Lock()
	m.sentinel = s
	m.mu.Unlock()
}

func (m *EnvAutopilotManager) RoamingSentinel() *RoamingSentinel {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sentinel
}

func (m *EnvAutopilotManager) isOffline(snap AutopilotEnvSnapshot) bool {
	if m.isOfflineFn != nil {
		return m.isOfflineFn()
	}
	return snap.RoamingFailClosed
}

func (m *EnvAutopilotManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// DetectEnvironmentScene classifies the current network context into one of 4 plain-language scenes.
func DetectEnvironmentScene(paired, connected, lanVerified, roamingActive, roamingFailClosed bool, targetRegion string) (scene, label, summary string) {
	switch {
	case roamingFailClosed:
		return SceneRoamingGuard, "外出护航 · 熔断保护", "已离开路由器局域网，外出防抢跑保护生效中"
	case roamingActive:
		return SceneRoamingGuard, "外出移动 · 随身护航", "外出移动网络，正通过随身 AI 护航安全回连路由器"
	case paired && connected && lanVerified:
		return SceneCompanyCairnLAN, "内网直连 · 守护中", "当前位于路由器局域网，网络直连稳定护航中"
	case paired && connected:
		return SceneCompanyCairnLAN, "已连路由器", "已连接路由器，本机网络环境正常"
	case strings.EqualFold(strings.TrimSpace(targetRegion), "US") ||
		strings.EqualFold(strings.TrimSpace(targetRegion), "JP") ||
		strings.EqualFold(strings.TrimSpace(targetRegion), "SG") ||
		strings.EqualFold(strings.TrimSpace(targetRegion), "GB"):
		if !paired {
			return SceneOverseasNetwork, "海外网络环境", "当前处于海外/独立网络环境，尚未配对路由器"
		}
		return SceneOverseasNetwork, "离网 · 海外环境", "已离开路由器局域网，如需固定出口可开启随身 AI 护航"
	default:
		if paired {
			return SceneDomesticNetwork, "离网 · 国内网络", "当前不在路由器局域网内，可按需开启随身 AI 护航"
		}
		return SceneDomesticNetwork, "国内直连网络", "本机直连网络运行中，配对路由器后可获得全链路护航"
	}
}

// CollectSnapshot gathers a fast, strictly sanitized (zero-credential) snapshot of the current scene & anomalies.
func (m *EnvAutopilotManager) CollectSnapshot() AutopilotEnvSnapshot {
	a := m.app
	var routerIP, targetRegion, lanMismatch string
	var paired, connected, lanVerified, roamingActive, roamingFailClosed bool

	if a != nil {
		a.mu.RLock()
		routerIP = a.routerIP
		targetRegion = a.targetRegion
		paired = a.creds != nil && strings.TrimSpace(a.creds.McpToken) != ""
		connected = a.busState == BusStateConnected
		a.mu.RUnlock()

		if a.roaming != nil {
			rst := a.roaming.Status()
			lanVerified = rst.State == RoamingStateAtHomeLAN
			if rst.State == RoamingStateRoamingExposed {
				lanMismatch = "已离开路由器局域网"
			}
		}
		if a.roamingTunnel != nil {
			q := a.roamingTunnel.QuickState()
			roamingActive = q.TunnelConnected || q.TunActive
		}
		if a.aiGuard != nil {
			gst := a.aiGuard.Status()
			roamingFailClosed = gst.GuardState == GuardStateRoamingFailClosed
		}
	}

	scene, label, summary := DetectEnvironmentScene(paired, connected, lanVerified, roamingActive, roamingFailClosed, targetRegion)

	snap := AutopilotEnvSnapshot{
		CapturedAt:          m.now().Format(time.RFC3339),
		Scene:               scene,
		SceneLabel:          label,
		SceneSummary:        summary,
		RouterPaired:        paired,
		RouterConnected:     connected,
		LANVerified:         lanVerified,
		LANMismatchReason:   lanMismatch,
		RoamingTunnelActive: roamingActive,
		RoamingFailClosed:   roamingFailClosed,
		TargetRegion:        targetRegion,
		EnvConsistent:       true,
	}

	if m.collectConflicts != nil {
		raw := m.collectConflicts(routerIP, connected, roamingActive)
		sf := summarizeConflictsForAutoFix(raw)
		snap.SystemProxyConflict = sf.SystemProxyConflict
		snap.EnvProxyConflict = sf.EnvProxyConflict
		snap.HostsConflictCount = sf.HostsConflictCount
		snap.ThirdPartyVPNNames = sf.ThirdPartyVPNNames
		if sf.SystemProxyConflict {
			snap.IssueSummaries = append(snap.IssueSummaries, "系统代理存在残留或冲突配置")
		}
		if sf.EnvProxyConflict {
			snap.IssueSummaries = append(snap.IssueSummaries, "终端环境变量存在代理残留（HTTP_PROXY/HTTPS_PROXY）")
		}
		if sf.HostsConflictCount > 0 {
			snap.IssueSummaries = append(snap.IssueSummaries, fmt.Sprintf("hosts 文件存在 %d 条 AI 域名冲突指向", sf.HostsConflictCount))
		}
		if sf.ThirdPartyVPNCount > 0 {
			snap.IssueSummaries = append(snap.IssueSummaries, fmt.Sprintf("检测到其他代理软件运行中（%s）", strings.Join(sf.ThirdPartyVPNNames, "、")))
		}
	}

	if m.scanDevProxies != nil {
		devRep := m.scanDevProxies()
		if len(devRep.Entries) > 0 {
			snap.DevProxyIssues = len(devRep.Entries)
			snap.IssueSummaries = append(snap.IssueSummaries, fmt.Sprintf("开发工具配置存在 %d 处本地代理残留", len(devRep.Entries)))
		}
	}

	// Do not duplicate roaming fail-closed alert into local autopilot IssueSummaries when
	// no local OS proxy/hosts/VPN conflicts exist; the Roaming card already owns tunnel state.
	snap.IssueCount = len(snap.IssueSummaries)
	if snap.IssueCount > 0 {
		snap.SceneSummary = fmt.Sprintf("%s · 发现 %d 项本机异常，点击一键诊断修复", label, snap.IssueCount)
	}
	return snap
}

func (m *EnvAutopilotManager) Status() AutopilotStatusSnapshot {
	snap := m.CollectSnapshot()
	m.mu.Lock()
	running := m.running
	sentinel := m.sentinel
	var lastCopy *AutopilotDiagResult
	if m.lastResult != nil {
		cp := *m.lastResult
		lastCopy = &cp
	}
	m.mu.Unlock()

	var sentinelCopy *RoamingSentinelStatus
	if sentinel != nil {
		rst := sentinel.EvaluateFromSnapshot(snap)
		sentinelCopy = &rst
	}

	return AutopilotStatusSnapshot{
		Scene:           snap.Scene,
		SceneLabel:      snap.SceneLabel,
		SceneSummary:    snap.SceneSummary,
		IssueCount:      snap.IssueCount,
		IssueSummaries:  snap.IssueSummaries,
		Running:         running,
		LastResult:      lastCopy,
		RoamingSentinel: sentinelCopy,
	}
}

// OnEnvironmentChanged is called asynchronously when network/power state changes.
// It evaluates the proactive roaming anti-ban sentinel, debounces rapid changes,
// and triggers background AI diagnosis when anomalies are detected.
func (m *EnvAutopilotManager) OnEnvironmentChanged(trigger string) {
	snap := m.CollectSnapshot()
	m.mu.Lock()
	sentinel := m.sentinel
	m.mu.Unlock()
	if sentinel != nil {
		_ = sentinel.EvaluateFromSnapshot(snap)
	}
	sig := fmt.Sprintf("%s|%d|%v|%v|%v", snap.Scene, snap.IssueCount, snap.SystemProxyConflict, snap.EnvProxyConflict, snap.RoamingFailClosed)

	m.mu.Lock()
	now := m.now()
	if m.running || (sig == m.lastSceneSig && now.Sub(m.lastAutoAt) < autopilotChangeCooldown) {
		m.mu.Unlock()
		return
	}
	if snap.IssueCount == 0 {
		m.lastSceneSig = sig
		m.mu.Unlock()
		return
	}
	m.lastSceneSig = sig
	m.lastAutoAt = now
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = m.RunDiagnosis(ctx, trigger, false)
}

func buildDeterministicAutopilotPlan(snap AutopilotEnvSnapshot) (diagnosis, rootCause string, actions []AutopilotRepairAction) {
	if snap.SystemProxyConflict {
		actions = append(actions, AutopilotRepairAction{
			Key:    "clean_system_proxy",
			Title:  "清理失效系统代理",
			Reason: "系统代理残留可能导致 AI 工具连接超时或走错通道",
		})
	}
	if snap.EnvProxyConflict {
		actions = append(actions, AutopilotRepairAction{
			Key:    "clean_env_proxy",
			Title:  "清理终端环境变量代理",
			Reason: "HTTP_PROXY / HTTPS_PROXY 环境变量残留会劫持 CLI 与开发工具流量",
		})
	}
	if snap.DevProxyIssues > 0 {
		actions = append(actions, AutopilotRepairAction{
			Key:    "clean_dev_proxy",
			Title:  "清理开发工具代理残留",
			Reason: fmt.Sprintf("检测到 %d 处 Git/npm/pip 等本机代理残留", snap.DevProxyIssues),
		})
	}
	if snap.HostsConflictCount > 0 {
		actions = append(actions, AutopilotRepairAction{
			Key:    "clean_hosts",
			Title:  "清理冲突 hosts 域名指向",
			Reason: fmt.Sprintf("检测到 %d 条 AI 域名被本机 hosts 强行覆盖", snap.HostsConflictCount),
		})
	}
	if snap.IssueCount > 0 {
		actions = append(actions, AutopilotRepairAction{
			Key:    "flush_dns",
			Title:  "刷新本机 DNS 缓存",
			Reason: "清理陈旧解析记录，确保变更立即生效",
		})
	}

	if snap.IssueCount == 0 {
		return fmt.Sprintf("当前处于「%s」，本机代理、环境变量、hosts 与 DNS 均无冲突异常，可以安心使用 AI 工具。", snap.SceneLabel),
			"未发现本机网络或环境异常",
			actions
	}

	diagnosis = fmt.Sprintf("当前处于「%s」，检测到 %d 项环境异常：%s。建议一键执行下方安全修复。",
		snap.SceneLabel, snap.IssueCount, strings.Join(snap.IssueSummaries, "；"))
	rootCause = strings.Join(snap.IssueSummaries, "；")
	return diagnosis, rootCause, actions
}

func parseAutopilotAIResponse(raw string) (diagnosis, rootCause string, recommendedKeys []string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", nil, false
	}
	// Extract JSON object if wrapped in markdown fences
	start := strings.Index(trimmed, "{")
	end := strings.LastIndex(trimmed, "}")
	if start >= 0 && end > start {
		var parsed struct {
			Diagnosis string   `json:"diagnosis"`
			RootCause string   `json:"root_cause"`
			Actions   []string `json:"actions"`
		}
		if err := json.Unmarshal([]byte(trimmed[start:end+1]), &parsed); err == nil && strings.TrimSpace(parsed.Diagnosis) != "" {
			return strings.TrimSpace(parsed.Diagnosis), strings.TrimSpace(parsed.RootCause), parsed.Actions, true
		}
	}
	// Plain text fallback: use concise single-paragraph diagnosis
	return summarizeSingleLine(trimmed, 240), "", nil, true
}

var allowedAutopilotActionKeys = map[string]string{
	"clean_system_proxy":   "清理失效系统代理",
	"clean_env_proxy":      "清理终端环境变量代理",
	"clean_dev_proxy":      "清理开发工具代理残留",
	"clean_hosts":          "清理冲突 hosts 域名指向",
	"flush_dns":            "刷新本机 DNS 缓存",
	"sync_env_domestic":    "切回国内办公环境（北京时间+中文）",
	"sync_env_overseas":    "对齐海外标准环境（同步时区·保中文）",
	"enable_roaming_guard": "开启无感随身 AI 护航",
}

// Diagnose runs the L0 -> L1 -> L2 diagnostic ladder without applying repairs.
func (m *EnvAutopilotManager) Diagnose(ctx context.Context, trigger string) AutopilotDiagResult {
	return m.RunDiagnosis(ctx, trigger, false)
}

// DiagnoseAndFix runs L0 deterministic quick-fix first to restore network & AI connectivity,
// re-samples the environment, and escalates through L1 (offline local model) / L2 (cloud AI pool).
func (m *EnvAutopilotManager) DiagnoseAndFix(ctx context.Context, trigger string) AutopilotDiagResult {
	return m.RunDiagnosis(ctx, trigger, true)
}

// RunDiagnosis executes the offline-resilient L0 -> L1 -> L2 self-rescue ladder:
//   - L0 (0 Token, works offline): deterministic checks & quick-fix (proxy conflicts, stale ports,
//     DNS/Hosts conflicts, roaming fail-closed). When autoFix is true, L0 runs FIRST to unblock
//     connectivity before re-sampling and escalating.
//   - L1 (offline local model): when offline/fail-closed or cloud AI is unavailable, falls back to
//     pure local models (Ollama / LM Studio / loopback custom endpoints) to explain the snapshot.
//   - L2 (cloud AI pool): when online, delegates deep diagnosis to the local AI pool / router API.
func (m *EnvAutopilotManager) RunDiagnosis(ctx context.Context, trigger string, autoFix bool) AutopilotDiagResult {
	start := time.Now()
	if strings.TrimSpace(trigger) == "" {
		trigger = "manual"
	}

	m.mu.Lock()
	if m.running {
		var cached *AutopilotDiagResult
		if m.lastResult != nil {
			cp := *m.lastResult
			cached = &cp
		}
		m.mu.Unlock()
		if cached != nil {
			return *cached
		}
		return AutopilotDiagResult{
			OK:          true,
			Trigger:     trigger,
			Diagnosis:   "正在进行环境诊断，请稍候...",
			AISource:    "local_rules",
			LadderLevel: LadderL0OfflineDeterministic,
			LadderTrail: []string{"L0:in_progress"},
			UpdatedAt:   m.now().Format(time.RFC3339),
		}
	}
	m.running = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
	}()

	// =========================================================================
	// L0: Zero-dependency deterministic offline inspection & quick-fix
	// =========================================================================
	trail := []string{"L0:deterministic_scan"}
	snap := m.CollectSnapshot()
	detDiag, detRoot, detActions := buildDeterministicAutopilotPlan(snap)

	res := AutopilotDiagResult{
		OK:                 true,
		Trigger:            trigger,
		Scene:              snap.Scene,
		SceneLabel:         snap.SceneLabel,
		SceneSummary:       snap.SceneSummary,
		Diagnosis:          detDiag,
		RootCause:          detRoot,
		RecommendedActions: detActions,
		RemainingIssues:    snap.IssueCount,
		AISource:           "local_rules",
		LadderLevel:        LadderL0OfflineDeterministic,
		UpdatedAt:          m.now().Format(time.RFC3339),
	}

	// In DiagnoseAndFix mode, execute L0 deterministic quick-fix FIRST to unblock
	// network and AI channels, then re-sample the environment snapshot.
	l0Fixed := false
	if autoFix {
		keys := make([]string, 0, len(detActions))
		for _, act := range detActions {
			keys = append(keys, act.Key)
		}
		if len(keys) == 0 {
			keys = []string{"flush_dns"}
		}
		fixed := m.executeSafeActionsInternal(ctx, keys, false)
		res.ExecutedActions = fixed.ExecutedActions
		res.FixedCount = fixed.FixedCount
		res.RemainingIssues = fixed.RemainingIssues
		res.ReceiptMessage = fixed.ReceiptMessage
		res.OK = fixed.OK
		l0Fixed = fixed.FixedCount > 0 || (fixed.OK && len(fixed.ExecutedActions) > 0)
		trail = append(trail, fmt.Sprintf("L0:quick_fix(applied=%d,fixed=%d)", len(fixed.ExecutedActions), fixed.FixedCount))

		// Re-sample environment after L0 quick-fix
		snap = m.CollectSnapshot()
		detDiag, detRoot, detActions = buildDeterministicAutopilotPlan(snap)
		res.Scene = snap.Scene
		res.SceneLabel = snap.SceneLabel
		res.SceneSummary = snap.SceneSummary
		res.RecommendedActions = detActions
		res.RemainingIssues = snap.IssueCount
		if res.ReceiptMessage != "" {
			res.Diagnosis = res.ReceiptMessage
		} else {
			res.Diagnosis = detDiag
		}
		res.RootCause = detRoot
		trail = append(trail, "L0:post_fix_resample")
	}

	// Helper to apply parsed AI diagnosis and merge whitelisted safe actions
	applyAIResponse := func(aiRes LocalAIPoolResult) bool {
		if !aiRes.OK || strings.TrimSpace(aiRes.Content) == "" {
			return false
		}
		diag, root, keys, parsedOK := parseAutopilotAIResponse(aiRes.Content)
		if !parsedOK || diag == "" {
			return false
		}
		res.Diagnosis = diag
		if root != "" {
			res.RootCause = root
		}
		res.AISource = aiRes.Source
		res.EngineUsed = aiRes.EngineUsed
		existing := make(map[string]bool, len(res.RecommendedActions))
		for _, a := range res.RecommendedActions {
			existing[a.Key] = true
		}
		for _, k := range keys {
			k = strings.ToLower(strings.TrimSpace(k))
			if title, valid := allowedAutopilotActionKeys[k]; valid && !existing[k] {
				if k == "enable_roaming_guard" && (!snap.RouterPaired || snap.LANVerified || snap.RoamingTunnelActive) {
					continue
				}
				existing[k] = true
				res.RecommendedActions = append(res.RecommendedActions, AutopilotRepairAction{
					Key:    k,
					Title:  title,
					Reason: "AI 诊断推荐执行",
				})
			}
		}
		return true
	}

	// =========================================================================
	// L1 (Offline Local Model) & L2 (Cloud AI Pool / Router Light API)
	// =========================================================================
	offline := m.isOffline(snap)
	if m.pool != nil {
		snapJSON, _ := json.Marshal(snap)
		aiReq := LocalAIPoolRequest{
			Tier:                LocalAITierFast,
			AllowRouterFallback: !offline,
			Timeout:             18 * time.Second,
			SystemPrompt: "你是「AI 电脑助手」内置的环境诊断引擎。请根据提供的脱敏环境快照，用简洁大白话输出诊断结论和建议的安全修复动作。只返回严格 JSON：{\"diagnosis\":\"一句话白话结论(不超过80字)\",\"root_cause\":\"简短原因\",\"actions\":[\"可选动作key\"]}。合法动作key仅限：clean_system_proxy, clean_env_proxy, clean_dev_proxy, clean_hosts, flush_dns, enable_roaming_guard。不要提及底层模型名，不要编造不存在的问题，严禁建议更换或轮换落地出口 IP。",
			Prompt:              "脱敏环境快照：\n" + string(snapJSON),
		}

		if offline {
			// Offline / fail-closed path: try L1 pure local model (Ollama / LM Studio / loopback custom)
			if m.pool.HasPureLocalModel(ctx) {
				trail = append(trail, "L1:local_model_try")
				aiRes := m.pool.ExecuteLocalOnly(ctx, aiReq)
				if applyAIResponse(aiRes) {
					res.LadderLevel = LadderL1OfflineLocalModel
					res.OfflineRescued = true
					trail = append(trail, "L1:local_model_ok("+aiRes.EngineUsed+")")
				} else {
					res.LadderLevel = LadderL0OfflineDeterministic
					res.OfflineRescued = true
					trail = append(trail, "L1:local_model_failed->L0_fallback")
				}
			} else {
				res.LadderLevel = LadderL0OfflineDeterministic
				res.OfflineRescued = true
				trail = append(trail, "L1:no_local_model->L0_fallback")
			}
		} else {
			// Online path: try L2 cloud AI pool (with transparent failover to local model / router fallback)
			trail = append(trail, "L2:cloud_ai_pool_try")
			aiRes := m.pool.Execute(ctx, aiReq)
			if applyAIResponse(aiRes) {
				var engs []ComputeEngineInfo
				if m.pool.getEnginesFn != nil {
					engs = m.pool.getEnginesFn(ctx)
				}
				if aiRes.Source == "local_pool" && isPureLocalModelEngineID(aiRes.EngineUsed, engs) &&
					(len(aiRes.FailoverTrail) > 0 || !m.pool.HasCloudEngine(ctx)) {
					res.LadderLevel = LadderL1OfflineLocalModel
					res.OfflineRescued = true
					trail = append(trail, "L1:local_model_rescued("+aiRes.EngineUsed+")")
				} else {
					res.LadderLevel = LadderL2CloudAIPool
					trail = append(trail, "L2:cloud_ai_ok("+aiRes.EngineUsed+")")
				}
			} else {
				res.LadderLevel = LadderL0OfflineDeterministic
				res.OfflineRescued = true
				trail = append(trail, "L2:unavailable->L0_fallback")
			}
		}
	} else {
		res.LadderLevel = LadderL0OfflineDeterministic
		res.OfflineRescued = offline || l0Fixed
		trail = append(trail, "L0:deterministic_only")
	}

	res.LadderTrail = trail
	res.DurationMs = time.Since(start).Milliseconds()
	res.UpdatedAt = m.now().Format(time.RFC3339)

	m.mu.Lock()
	cp := res
	m.lastResult = &cp
	m.mu.Unlock()
	return res
}

// ExecuteSafeActions executes a whitelisted list of safe repair actions and returns a plain-language receipt.
func (m *EnvAutopilotManager) ExecuteSafeActions(ctx context.Context, actionKeys []string) AutopilotDiagResult {
	return m.executeSafeActionsInternal(ctx, actionKeys, true)
}

func (m *EnvAutopilotManager) executeSafeActionsInternal(ctx context.Context, actionKeys []string, saveLastResult bool) AutopilotDiagResult {
	start := time.Now()
	before := m.CollectSnapshot()

	if len(actionKeys) == 0 {
		_, _, det := buildDeterministicAutopilotPlan(before)
		for _, a := range det {
			actionKeys = append(actionKeys, a.Key)
		}
		if len(actionKeys) == 0 {
			actionKeys = []string{"flush_dns"}
		}
	}

	seen := make(map[string]bool)
	executed := make([]AutopilotRepairAction, 0, len(actionKeys))
	failed := 0

	for _, rawKey := range actionKeys {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		title, allowed := allowedAutopilotActionKeys[key]
		if !allowed || seen[key] {
			continue
		}
		seen[key] = true

		act := AutopilotRepairAction{
			Key:     key,
			Title:   title,
			Applied: true,
		}
		switch key {
		case "clean_system_proxy":
			if m.app != nil {
				r, err := m.app.RepairSystemProxy()
				if err != nil {
					act.OK = false
					act.Detail = err.Error()
				} else {
					act.OK = r.OK
					act.Detail = r.Message
				}
			}
		case "clean_env_proxy":
			if m.app != nil {
				r, err := m.app.RepairEnvProxy()
				if err != nil {
					act.OK = false
					act.Detail = err.Error()
				} else {
					act.OK = r.OK
					act.Detail = r.Message
				}
			}
		case "clean_dev_proxy":
			cRes := CleanDevProxies()
			act.OK = cRes.OK
			act.Detail = firstNonEmptyStr(cRes.Message, fmt.Sprintf("已清理 %d 项开发工具代理残留", cRes.CleanedCount))
		case "clean_hosts":
			if m.app != nil {
				hRes, err := m.app.CleanHostsConflicts()
				if err != nil {
					act.OK = false
					act.Detail = err.Error()
				} else {
					act.OK = hRes.OK
					act.Detail = hRes.Message
				}
			}
		case "flush_dns":
			dnsCtx, cancel := context.WithTimeout(ctx, diagFlushDNSTimeout)
			r := m.flushDNS(dnsCtx)
			cancel()
			act.OK = r.OK
			if r.OK {
				act.Detail = "已刷新本机 DNS 缓存"
			} else {
				act.Detail = "刷新 DNS 失败：" + strings.TrimSpace(r.Output)
			}
		case "sync_env_domestic":
			if m.app != nil {
				r := m.app.SyncEnvMode(ctx, EnvModeDomestic)
				act.OK = r.OK
				act.Detail = firstNonEmptyStr(r.Error, "已切回国内办公环境")
			}
		case "sync_env_overseas":
			if m.app != nil {
				r := m.app.SyncEnvMode(ctx, EnvModeOverseasStandard)
				act.OK = r.OK
				act.Detail = firstNonEmptyStr(r.Error, "已对齐海外标准环境")
			}
		case "enable_roaming_guard":
			if m.app != nil {
				on := true
				_, err := m.app.SetRoamingTunnelConfig(&on, nil, nil)
				if err != nil {
					act.OK = false
					act.Detail = err.Error()
				} else {
					act.OK = true
					act.Detail = "已开启无感随身 AI 护航"
				}
			}
		}
		if !act.OK {
			failed++
		}
		executed = append(executed, act)
	}

	after := m.CollectSnapshot()
	fixedCount := before.IssueCount - after.IssueCount
	if fixedCount < 0 {
		fixedCount = 0
	}

	var receipt string
	switch {
	case failed > 0:
		receipt = fmt.Sprintf("已执行 %d 项修复（%d 项未完成），请查看明细后重试。", len(executed), failed)
	case before.IssueCount == 0 && after.IssueCount == 0:
		receipt = "本机网络环境干净，已顺便刷新 DNS 缓存。"
	case after.IssueCount == 0:
		receipt = fmt.Sprintf("已自动修复 %d 项环境异常并复测通过，当前网络恢复正常。", max(fixedCount, 1))
	default:
		receipt = fmt.Sprintf("已完成 %d 项安全修复，仍有 %d 项异常需手动处理（如退出第三方代理软件）。", len(executed), after.IssueCount)
	}

	res := AutopilotDiagResult{
		OK:              failed == 0,
		Trigger:         "fix",
		Scene:           after.Scene,
		SceneLabel:      after.SceneLabel,
		SceneSummary:    after.SceneSummary,
		Diagnosis:       receipt,
		ExecutedActions: executed,
		FixedCount:      fixedCount,
		RemainingIssues: after.IssueCount,
		ReceiptMessage:  receipt,
		AISource:        "local_rules",
		LadderLevel:     LadderL0OfflineDeterministic,
		LadderTrail:     []string{"L0:safe_actions_fix"},
		OfflineRescued:  failed == 0,
		DurationMs:      time.Since(start).Milliseconds(),
		UpdatedAt:       m.now().Format(time.RFC3339),
	}

	if saveLastResult {
		m.mu.Lock()
		cp := res
		m.lastResult = &cp
		m.mu.Unlock()
	}
	return res
}
