package main

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	WFPActionPermit = "permit"
	WFPActionBlock  = "block"

	WFPLayerALEConnectV4 = "ALE_AUTH_CONNECT_V4"
	WFPLayerALEConnectV6 = "ALE_AUTH_CONNECT_V6"

	wfpWeightPermitLocal = 100
	wfpWeightPermitTun   = 95
	wfpWeightBlockAI     = 50
)

// WFPGuardPolicy defines the declarative outbound guard state applied by CairnRoamingSvc.
type WFPGuardPolicy struct {
	GuardState        string   `json:"guard_state"` // LAN_GUARD | ROAMING_CONNECTED | ROAMING_FAIL_CLOSED
	SplitMode         string   `json:"split_mode"`  // ai_focus | all_overseas
	FailClosedEnabled bool     `json:"fail_closed_enabled"`
	ProtectedExePaths []string `json:"protected_exe_paths,omitempty"`
	TunInterfaceName  string   `json:"tun_interface_name,omitempty"`
	HomeRouterIP      string   `json:"home_router_ip,omitempty"`
	DryRun            bool     `json:"dry_run,omitempty"`
}

// WFPRuleSpec is a platform-neutral compiled firewall rule ready for atomic WFP transaction apply.
type WFPRuleSpec struct {
	Name          string `json:"name"`
	Layer         string `json:"layer"`  // ALE_AUTH_CONNECT_V4 | ALE_AUTH_CONNECT_V6
	Action        string `json:"action"` // permit | block
	Weight        uint8  `json:"weight"`
	AppPath       string `json:"app_path,omitempty"`
	CIDR          string `json:"cidr,omitempty"`
	InterfaceName string `json:"interface_name,omitempty"`
	Reason        string `json:"reason"`
}

// WFPApplyResult captures per-action counts and skipped executable paths from WFPBackend.ApplyRules.
type WFPApplyResult struct {
	TotalApplied    int
	PermitApplied   int
	BlockApplied    int
	SkippedAppPaths []string
}

func countWFPRuleActions(rules []WFPRuleSpec) (permitCount, blockCount int) {
	for _, r := range rules {
		switch r.Action {
		case WFPActionPermit:
			permitCount++
		case WFPActionBlock:
			blockCount++
		}
	}
	return permitCount, blockCount
}

// WFPGuardStatus is the white-box observability snapshot of the WFP outbound anti-race guard.
type WFPGuardStatus struct {
	BackendName     string   `json:"backend_name"`
	Armed           bool     `json:"armed"`
	DryRun          bool     `json:"dry_run,omitempty"`
	DynamicSession  bool     `json:"dynamic_session"`
	GuardState      string   `json:"guard_state"`
	SplitMode       string   `json:"split_mode"`
	RuleCount       int      `json:"rule_count"`
	PermitRuleCount int      `json:"permit_rule_count,omitempty"`
	BlockRuleCount  int      `json:"block_rule_count,omitempty"`
	SkippedAppPaths []string `json:"skipped_app_paths,omitempty"`
	ProtectedApps   int      `json:"protected_apps"`
	CleanupCount    int      `json:"cleanup_count"`
	LastAppliedAt   string   `json:"last_applied_at,omitempty"`
	LastCleanedAt   string   `json:"last_cleaned_at,omitempty"`
	LastHealthOK    bool     `json:"last_health_ok"`
	LastError       string   `json:"last_error,omitempty"`
}

// WFPBackend abstracts the low-level OS firewall engine so Windows fwpuclnt.dll and unit-test
// sandboxes share identical transactional semantics and cleanup guarantees.
type WFPBackend interface {
	Name() string
	IsDynamicSession() bool
	ApplyRules(rules []WFPRuleSpec, dryRun bool) (WFPApplyResult, error)
	ClearAll() error
	CleanupOrphans() error
	HealthCheck() error
	Close() error
}

// SanitizeProtectedExePath validates a Windows executable path for WFP AppID binding.
// Rejects empty strings, control characters, quotes/shell metacharacters, path traversal,
// non-absolute paths, and non-.exe targets to prevent parameter/path injection.
func SanitizeProtectedExePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("可执行文件路径为空")
	}
	if len(p) > 320 {
		return "", errors.New("可执行文件路径过长")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("可执行文件路径包含非法控制字符")
		}
		switch r {
		case '"', '\'', '`', ';', '|', '&', '$', '<', '>', '*', '?', '\n', '\r':
			return "", fmt.Errorf("可执行文件路径包含非法字符 %q", r)
		}
	}
	// Reject UNC paths (\\host\share\...) so SYSTEM service never triggers remote SMB/NTLM lookups.
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
		return "", errors.New("可执行文件路径禁止使用网络共享 UNC 路径")
	}
	// Reject path traversal segments before cleaning.
	normalizedSlashes := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(normalizedSlashes, "/") {
		if seg == ".." {
			return "", errors.New("可执行文件路径禁止包含路径穿越 ..")
		}
	}
	// Require local Windows drive path (e.g. C:\...) on Windows; allow local absolute path on other OSes for tests.
	isWinDrive := len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	if runtime.GOOS == "windows" {
		if !isWinDrive {
			return "", errors.New("Windows 可执行文件路径必须为本地盘符绝对路径")
		}
	} else if !isWinDrive && !filepath.IsAbs(p) {
		return "", errors.New("可执行文件路径必须为绝对路径")
	}
	if !strings.HasSuffix(strings.ToLower(p), ".exe") {
		return "", errors.New("仅允许绑定 .exe 可执行文件")
	}
	return filepath.Clean(p), nil
}

// SanitizeProtectedExePaths deduplicates and validates a list of protected AI executable paths.
func SanitizeProtectedExePaths(paths []string) ([]string, error) {
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		clean, err := SanitizeProtectedExePath(raw)
		if err != nil {
			return nil, fmt.Errorf("非法受保护进程路径 %q: %w", raw, err)
		}
		key := strings.ToLower(clean)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	sort.Strings(out)
	return out, nil
}

// BuildWFPRuleSpecs compiles a WFPGuardPolicy into a deterministic, non-lockout rule set.
//
// Safety invariant (Anti-Lockout):
//   - In LAN_GUARD, UNPAIRED, or when FailClosedEnabled==false: returns empty rules (fully disarmed).
//   - NEVER emits a system-wide block rule without an explicit AppPath; only protected AI executables
//     are prevented from leaking direct SYN packets over the physical NIC.
//   - Always permits loopback and private/LAN/CGNAT CIDRs at higher weight so local IPC and LAN
//     discovery remain reachable.
//   - In ROAMING_CONNECTED, permits traffic over the Wintun adapter (CairnGateway) at higher weight
//     while blocking direct physical NIC egress for protected AI executables.
//   - In ROAMING_FAIL_CLOSED, blocks all non-local public egress for protected AI executables (0ms
//     sleep/wake anti-race + strict disconnect Fail-Closed).
func BuildWFPRuleSpecs(policy WFPGuardPolicy) ([]WFPRuleSpec, error) {
	state := strings.TrimSpace(policy.GuardState)
	if state == "" || state == GuardStateUnpaired || state == GuardStateLANGuard || !policy.FailClosedEnabled {
		return nil, nil
	}
	if state != GuardStateRoamingConnected && state != GuardStateRoamingFailClosed {
		return nil, fmt.Errorf("不支持的护航状态: %q", state)
	}

	exePaths, err := SanitizeProtectedExePaths(policy.ProtectedExePaths)
	if err != nil {
		return nil, err
	}
	if len(exePaths) == 0 {
		// No protected AI process paths supplied: stay disarmed rather than risking a global block.
		return nil, nil
	}

	tunName := strings.TrimSpace(policy.TunInterfaceName)
	if tunName == "" {
		tunName = easyTierTunDevName
	}

	v4LocalCIDRs := []string{
		"127.0.0.0/8",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"192.168.0.0/16",
		"169.254.0.0/16",
		"100.64.0.0/10",
	}
	v6LocalCIDRs := []string{
		"::1/128",
		"fe80::/10",
		"fc00::/7",
	}

	rules := make([]WFPRuleSpec, 0, len(v4LocalCIDRs)+len(v6LocalCIDRs)+2+len(exePaths)*2)

	// 1. High-weight permits for loopback & private LAN/CGNAT ranges
	for _, cidr := range v4LocalCIDRs {
		if _, _, pErr := net.ParseCIDR(cidr); pErr != nil {
			continue
		}
		rules = append(rules, WFPRuleSpec{
			Name:   "CairnGuard Permit Local V4 " + cidr,
			Layer:  WFPLayerALEConnectV4,
			Action: WFPActionPermit,
			Weight: wfpWeightPermitLocal,
			CIDR:   cidr,
			Reason: "放行本地环回与私有局域网/组网段",
		})
	}
	for _, cidr := range v6LocalCIDRs {
		if _, _, pErr := net.ParseCIDR(cidr); pErr != nil {
			continue
		}
		rules = append(rules, WFPRuleSpec{
			Name:   "CairnGuard Permit Local V6 " + cidr,
			Layer:  WFPLayerALEConnectV6,
			Action: WFPActionPermit,
			Weight: wfpWeightPermitLocal,
			CIDR:   cidr,
			Reason: "放行本地 IPv6 环回与链路本地段",
		})
	}

	// 2. When ROAMING_CONNECTED, permit egress through Wintun adapter (CairnGateway)
	if state == GuardStateRoamingConnected {
		rules = append(rules,
			WFPRuleSpec{
				Name:          "CairnGuard Permit Wintun V4 " + tunName,
				Layer:         WFPLayerALEConnectV4,
				Action:        WFPActionPermit,
				Weight:        wfpWeightPermitTun,
				InterfaceName: tunName,
				Reason:        "允许受保护 AI 进程经 Wintun 隧道回连家庭/办公路由器",
			},
			WFPRuleSpec{
				Name:          "CairnGuard Permit Wintun V6 " + tunName,
				Layer:         WFPLayerALEConnectV6,
				Action:        WFPActionPermit,
				Weight:        wfpWeightPermitTun,
				InterfaceName: tunName,
				Reason:        "允许受保护 AI 进程经 Wintun 隧道回连家庭/办公路由器",
			},
		)
	}

	// 3. Lower-weight per-app outbound block for protected AI executables (prevents physical NIC direct leak)
	blockReason := "禁止受保护 AI 进程经物理网卡直连公网（防休眠唤醒与切网 0ms 抢跑泄露）"
	if state == GuardStateRoamingFailClosed {
		blockReason = "断链/唤醒 Fail-Closed 严格熔断：拦截受保护 AI 进程全部公网出站"
	}
	for _, exePath := range exePaths {
		base := filepath.Base(exePath)
		rules = append(rules,
			WFPRuleSpec{
				Name:    "CairnGuard Block AI Direct V4 " + base,
				Layer:   WFPLayerALEConnectV4,
				Action:  WFPActionBlock,
				Weight:  wfpWeightBlockAI,
				AppPath: exePath,
				Reason:  blockReason,
			},
			WFPRuleSpec{
				Name:    "CairnGuard Block AI Direct V6 " + base,
				Layer:   WFPLayerALEConnectV6,
				Action:  WFPActionBlock,
				Weight:  wfpWeightBlockAI,
				AppPath: exePath,
				Reason:  blockReason,
			},
		)
	}

	return rules, nil
}

// WFPGuardController manages the transactional lifecycle, health checks, and guaranteed cleanup
// of WFP anti-race rules inside CairnRoamingSvc.
type WFPGuardController struct {
	mu              sync.Mutex
	backend         WFPBackend
	lastPolicy      WFPGuardPolicy
	armed           bool
	dryRun          bool
	ruleCount       int
	permitRuleCount int
	blockRuleCount  int
	skippedAppPaths []string
	appCount        int
	cleanupCount    int
	lastApplied     string
	lastCleaned     string
	lastHealthOK    bool
	lastError       string
}

func NewWFPGuardController(backend WFPBackend) *WFPGuardController {
	if backend == nil {
		backend = newPlatformWFPBackend()
	}
	return &WFPGuardController{
		backend:      backend,
		lastHealthOK: true,
		lastPolicy: WFPGuardPolicy{
			GuardState:        GuardStateLANGuard,
			SplitMode:         RoamingSplitModeAIFocus,
			FailClosedEnabled: true,
		},
	}
}

// StartupSelfHeal removes any orphaned Cairn WFP sublayers/filters left over from an abnormal shutdown.
func (c *WFPGuardController) StartupSelfHeal() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.backend == nil {
		return nil
	}
	err := c.backend.CleanupOrphans()
	c.cleanupCount++
	c.lastCleaned = time.Now().Format("15:04:05")
	if err != nil {
		c.lastError = fmt.Sprintf("启动自愈清理 WFP 规则失败: %v", err)
		return err
	}
	c.lastError = ""
	return nil
}

// ApplyPolicy compiles and atomically applies the requested WFP guard policy.
// Switching to LAN_GUARD or disabling FailClosed immediately disarms and cleans up all WFP rules.
func (c *WFPGuardController) ApplyPolicy(policy WFPGuardPolicy) (WFPGuardStatus, error) {
	policy.SplitMode = NormalizeRoamingSplitMode(policy.SplitMode)
	if strings.TrimSpace(policy.GuardState) == "" {
		policy.GuardState = GuardStateLANGuard
	}

	rules, err := BuildWFPRuleSpecs(policy)
	if err != nil {
		c.mu.Lock()
		c.lastError = err.Error()
		st := c.statusLocked()
		c.mu.Unlock()
		return st, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.backend == nil {
		return c.statusLocked(), errors.New("WFP 后端未初始化")
	}

	// Empty rule set -> disarm cleanly (idempotent), while preserving validated ProtectedExePaths
	// in lastPolicy when in LAN_GUARD so 0ms power-resume Fail-Closed knows which AI apps to lock.
	if len(rules) == 0 {
		var nextProtectedExes []string
		if len(policy.ProtectedExePaths) > 0 {
			cleanExes, sErr := SanitizeProtectedExePaths(policy.ProtectedExePaths)
			if sErr != nil {
				c.lastError = sErr.Error()
				return c.statusLocked(), sErr
			}
			nextProtectedExes = cleanExes
		} else if len(c.lastPolicy.ProtectedExePaths) > 0 {
			// Preserve previously validated protected paths when disarming without supplying a new list.
			nextProtectedExes = append([]string(nil), c.lastPolicy.ProtectedExePaths...)
		}

		clearErr := c.backend.ClearAll()
		c.armed = false
		c.dryRun = policy.DryRun
		c.ruleCount = 0
		c.permitRuleCount = 0
		c.blockRuleCount = 0
		c.skippedAppPaths = nil
		policy.ProtectedExePaths = nextProtectedExes
		c.appCount = 0
		c.lastPolicy = policy
		c.cleanupCount++
		c.lastCleaned = time.Now().Format("15:04:05")
		if clearErr != nil {
			c.lastError = fmt.Sprintf("清理 WFP 规则失败: %v", clearErr)
			c.lastHealthOK = false
			return c.statusLocked(), clearErr
		}
		c.lastError = ""
		c.lastHealthOK = true
		return c.statusLocked(), nil
	}

	_, expectedBlockRules := countWFPRuleActions(rules)
	applyRes, applyErr := c.backend.ApplyRules(rules, policy.DryRun)
	if applyErr != nil {
		// Safety rollback: ensure no partial rules remain armed on error
		_ = c.backend.ClearAll()
		c.armed = false
		c.dryRun = policy.DryRun
		c.ruleCount = 0
		c.permitRuleCount = 0
		c.blockRuleCount = 0
		c.skippedAppPaths = append([]string(nil), applyRes.SkippedAppPaths...)
		c.lastError = fmt.Sprintf("下发 WFP 规则失败并已回滚: %v", applyErr)
		c.lastHealthOK = false
		return c.statusLocked(), applyErr
	}
	if expectedBlockRules > 0 && applyRes.BlockApplied == 0 {
		// Never report armed=true when only LAN/Wintun permit rules succeeded and ZERO AI block rules applied.
		_ = c.backend.ClearAll()
		c.armed = false
		c.dryRun = policy.DryRun
		c.ruleCount = 0
		c.permitRuleCount = 0
		c.blockRuleCount = 0
		c.skippedAppPaths = append([]string(nil), applyRes.SkippedAppPaths...)
		skippedDetail := "无可用受保护 AI 进程路径"
		if len(applyRes.SkippedAppPaths) > 0 {
			skippedDetail = "跳过的路径: " + strings.Join(applyRes.SkippedAppPaths, ", ")
		}
		zeroBlockErr := fmt.Errorf("WFP 护航降级告警：期望阻断 %d 条受保护 AI 规则但实际生效 0 条（仅放行规则 %d 条，%s），已拒绝误报 armed=true 并回滚", expectedBlockRules, applyRes.PermitApplied, skippedDetail)
		c.lastError = zeroBlockErr.Error()
		c.lastHealthOK = false
		return c.statusLocked(), zeroBlockErr
	}

	cleanExes, _ := SanitizeProtectedExePaths(policy.ProtectedExePaths)
	c.lastPolicy = policy
	c.armed = !policy.DryRun && applyRes.TotalApplied > 0 && (expectedBlockRules == 0 || applyRes.BlockApplied > 0)
	c.dryRun = policy.DryRun
	c.ruleCount = applyRes.TotalApplied
	c.permitRuleCount = applyRes.PermitApplied
	c.blockRuleCount = applyRes.BlockApplied
	c.skippedAppPaths = append([]string(nil), applyRes.SkippedAppPaths...)
	c.appCount = len(cleanExes)
	c.lastApplied = time.Now().Format("15:04:05")
	c.lastError = ""
	c.lastHealthOK = true
	return c.statusLocked(), nil
}

// TriggerPowerResumeFailClosed immediately switches the last known protected app policy into
// ROAMING_FAIL_CLOSED at 0ms upon system suspend/resume.
func (c *WFPGuardController) TriggerPowerResumeFailClosed() (WFPGuardStatus, error) {
	c.mu.Lock()
	pol := c.lastPolicy
	c.mu.Unlock()

	if !pol.FailClosedEnabled || len(pol.ProtectedExePaths) == 0 {
		return c.Status(), nil
	}
	pol.GuardState = GuardStateRoamingFailClosed
	return c.ApplyPolicy(pol)
}

// DisarmAndCleanup idempotently removes all active rules, cleans up orphans, and closes the WFP session.
// MUST be called on service stop, reload, panic recovery, and uninstall.
func (c *WFPGuardController) DisarmAndCleanup() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.backend == nil {
		c.armed = false
		c.ruleCount = 0
		return nil
	}
	err1 := c.backend.ClearAll()
	err2 := c.backend.CleanupOrphans()
	err3 := c.backend.Close()

	c.armed = false
	c.ruleCount = 0
	c.permitRuleCount = 0
	c.blockRuleCount = 0
	c.skippedAppPaths = nil
	c.appCount = 0
	c.lastPolicy.GuardState = GuardStateLANGuard
	c.cleanupCount++
	c.lastCleaned = time.Now().Format("15:04:05")

	for _, e := range []error{err1, err2, err3} {
		if e != nil {
			c.lastError = e.Error()
			return e
		}
	}
	c.lastError = ""
	c.lastHealthOK = true
	return nil
}

// HealthCheck verifies the active WFP session health; if armed and degraded, attempts one self-healing reapply.
func (c *WFPGuardController) HealthCheck() error {
	c.mu.Lock()
	armed := c.armed
	pol := c.lastPolicy
	backend := c.backend
	c.mu.Unlock()

	if backend == nil || !armed {
		c.mu.Lock()
		c.lastHealthOK = true
		c.mu.Unlock()
		return nil
	}

	if err := backend.HealthCheck(); err != nil {
		// Attempt atomic self-heal reapply
		if _, reapplyErr := c.ApplyPolicy(pol); reapplyErr != nil {
			c.mu.Lock()
			c.lastHealthOK = false
			c.lastError = fmt.Sprintf("WFP 健康自愈失败: %v", reapplyErr)
			c.mu.Unlock()
			return reapplyErr
		}
	}
	c.mu.Lock()
	c.lastHealthOK = true
	c.mu.Unlock()
	return nil
}

func (c *WFPGuardController) Status() WFPGuardStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusLocked()
}

func (c *WFPGuardController) statusLocked() WFPGuardStatus {
	bName := "none"
	dyn := false
	if c.backend != nil {
		bName = c.backend.Name()
		dyn = c.backend.IsDynamicSession()
	}
	var skippedCopy []string
	if len(c.skippedAppPaths) > 0 {
		skippedCopy = append([]string(nil), c.skippedAppPaths...)
	}
	return WFPGuardStatus{
		BackendName:     bName,
		Armed:           c.armed,
		DryRun:          c.dryRun,
		DynamicSession:  dyn,
		GuardState:      c.lastPolicy.GuardState,
		SplitMode:       c.lastPolicy.SplitMode,
		RuleCount:       c.ruleCount,
		PermitRuleCount: c.permitRuleCount,
		BlockRuleCount:  c.blockRuleCount,
		SkippedAppPaths: skippedCopy,
		ProtectedApps:   c.appCount,
		CleanupCount:    c.cleanupCount,
		LastAppliedAt:   c.lastApplied,
		LastCleanedAt:   c.lastCleaned,
		LastHealthOK:    c.lastHealthOK,
		LastError:       c.lastError,
	}
}

// isWindowsPlatform is a small helper for tests and diagnostics.
func isWindowsPlatform() bool {
	return runtime.GOOS == "windows"
}

// DiscoverProtectedAIExePaths locates existing Windows executables for built-in protected AI clients
// (Claude Desktop, Cursor, Windsurf, ChatGPT Desktop) under standard per-user/system install paths.
// Only paths that currently exist as regular files and pass SanitizeProtectedExePath are returned.
func DiscoverProtectedAIExePaths(localAppData, programFiles string) []string {
	var candidates []string
	if la := strings.TrimSpace(localAppData); la != "" {
		candidates = append(candidates,
			filepath.Join(la, "AnthropicClaude", "Claude.exe"),
			filepath.Join(la, "Programs", "claude", "Claude.exe"),
			filepath.Join(la, "Programs", "cursor", "Cursor.exe"),
			filepath.Join(la, "Programs", "Windsurf", "Windsurf.exe"),
			filepath.Join(la, "Programs", "Antigravity", "Antigravity.exe"),
		)
	}
	if pf := strings.TrimSpace(programFiles); pf != "" {
		candidates = append(candidates,
			filepath.Join(pf, "Cursor", "Cursor.exe"),
			filepath.Join(pf, "Windsurf", "Windsurf.exe"),
			filepath.Join(pf, "Claude", "Claude.exe"),
		)
	}
	existing := make([]string, 0, len(candidates))
	for _, p := range candidates {
		if isRegularFile(p) {
			existing = append(existing, p)
		}
	}
	clean, err := SanitizeProtectedExePaths(existing)
	if err != nil {
		return nil
	}
	return clean
}
