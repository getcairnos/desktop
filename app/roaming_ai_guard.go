package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// ADR-014 three-state machine (+ UNPAIRED bootstrap state)
	GuardStateUnpaired          = "UNPAIRED"
	GuardStateLANGuard          = "LAN_GUARD"
	GuardStateRoamingConnected  = "ROAMING_CONNECTED"
	GuardStateRoamingFailClosed = "ROAMING_FAIL_CLOSED"

	// ADR-014 roaming split-routing modes
	RoamingSplitModeAIFocus     = "ai_focus"
	RoamingSplitModeAllOverseas = "all_overseas"

	// Route evaluation actions
	RouteActionDirectLocal     = "direct_local"
	RouteActionHomeRouter      = "home_router"
	RouteActionBlockFailClosed = "block_fail_closed"

	// ADR-004 mandatory attribution for DB-IP GeoIP data
	DBIPAttribution = "IP Geolocation by DB-IP"

	maxFailClosedAuditEntries = 20
)

// NormalizeRoamingSplitMode validates and normalizes the roaming split-routing mode.
// Defaults to "ai_focus" (AI 专注护航) per ADR-014.
func NormalizeRoamingSplitMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RoamingSplitModeAllOverseas, "all", "global_overseas":
		return RoamingSplitModeAllOverseas
	default:
		return RoamingSplitModeAIFocus
	}
}

// RoamingSplitModeLabel returns the human-readable Chinese label for the split mode.
func RoamingSplitModeLabel(mode string) string {
	if NormalizeRoamingSplitMode(mode) == RoamingSplitModeAllOverseas {
		return "全海外回连"
	}
	return "AI 专注护航"
}

// AIProcessFingerprint defines a protected AI desktop client or CLI runtime fingerprint.
// Command-line token matching is performed strictly in memory; full command lines are NEVER logged or uploaded.
type AIProcessFingerprint struct {
	AppID         string   `json:"app_id"`
	DisplayName   string   `json:"display_name"`
	Category      string   `json:"category"` // "ai_desktop" | "ai_ide" | "ai_cli"
	RiskLevel     string   `json:"risk_level"`
	EcosystemIDs  []string `json:"ecosystem_ids"`
	ProbeDomain   string   `json:"probe_domain,omitempty"`
	WinExes       []string `json:"win_exe,omitempty"`
	CmdlineTokens []string `json:"cmdline_tokens,omitempty"`
}

// DefaultAIProcessCatalog returns the built-in Windows AI client & CLI fingerprint catalog.
func DefaultAIProcessCatalog() []AIProcessFingerprint {
	return []AIProcessFingerprint{
		{
			AppID:        "claude_desktop",
			DisplayName:  "Claude Desktop",
			Category:     "ai_desktop",
			RiskLevel:    "high",
			EcosystemIDs: []string{"anthropic"},
			ProbeDomain:  "claude.ai",
			WinExes:      []string{"claude.exe"},
		},
		{
			AppID:        "chatgpt_desktop",
			DisplayName:  "ChatGPT Desktop",
			Category:     "ai_desktop",
			RiskLevel:    "high",
			EcosystemIDs: []string{"openai"},
			ProbeDomain:  "chatgpt.com",
			WinExes:      []string{"chatgpt.exe"},
		},
		{
			AppID:        "cursor_ide",
			DisplayName:  "Cursor",
			Category:     "ai_ide",
			RiskLevel:    "high",
			EcosystemIDs: []string{"cursor", "openai", "anthropic"},
			ProbeDomain:  "api2.cursor.sh",
			WinExes:      []string{"cursor.exe"},
		},
		{
			AppID:        "windsurf_ide",
			DisplayName:  "Windsurf",
			Category:     "ai_ide",
			RiskLevel:    "high",
			EcosystemIDs: []string{"windsurf", "openai", "anthropic"},
			ProbeDomain:  "codeium.com",
			WinExes:      []string{"windsurf.exe"},
		},
		{
			AppID:        "antigravity_ide",
			DisplayName:  "Antigravity",
			Category:     "ai_ide",
			RiskLevel:    "high",
			EcosystemIDs: []string{"google", "anthropic"},
			ProbeDomain:  "generativelanguage.googleapis.com",
			WinExes:      []string{"antigravity.exe"},
		},
		{
			AppID:         "claude_code_cli",
			DisplayName:   "Claude Code CLI",
			Category:      "ai_cli",
			RiskLevel:     "high",
			EcosystemIDs:  []string{"anthropic"},
			ProbeDomain:   "api.anthropic.com",
			WinExes:       []string{"claude.exe"},
			CmdlineTokens: []string{"@anthropic-ai/claude-code", "claude-code"},
		},
		{
			AppID:         "codex_cli",
			DisplayName:   "Codex CLI",
			Category:      "ai_cli",
			RiskLevel:     "high",
			EcosystemIDs:  []string{"openai"},
			ProbeDomain:   "api.openai.com",
			WinExes:       []string{"codex.exe"},
			CmdlineTokens: []string{"@openai/codex", "openai-codex"},
		},
		{
			AppID:         "gemini_cli",
			DisplayName:   "Gemini CLI",
			Category:      "ai_cli",
			RiskLevel:     "high",
			EcosystemIDs:  []string{"google"},
			ProbeDomain:   "generativelanguage.googleapis.com",
			WinExes:       []string{"gemini.exe"},
			CmdlineTokens: []string{"@google/gemini-cli", "gemini-cli"},
		},
		{
			AppID:         "aider_cli",
			DisplayName:   "Aider CLI",
			Category:      "ai_cli",
			RiskLevel:     "high",
			EcosystemIDs:  []string{"anthropic", "openai"},
			ProbeDomain:   "api.anthropic.com",
			WinExes:       []string{"aider.exe"},
			CmdlineTokens: []string{"aider-chat", "aider.main"},
		},
	}
}

// DefaultHighRiskEcosystemDomains maps ecosystem IDs to their complete associated domain families
// so business, auth, and static asset domains always share the same home-router fixed egress IP (ADR-011).
func DefaultHighRiskEcosystemDomains() map[string][]string {
	return map[string][]string{
		"anthropic": {
			"anthropic.com",
			"claude.ai",
			"claude.com",
			"claudeusercontent.com",
		},
		"openai": {
			"openai.com",
			"chatgpt.com",
			"oaistatic.com",
			"oaiusercontent.com",
			"auth0.openai.com",
		},
		"google": {
			"gemini.google.com",
			"aistudio.google.com",
			"generativelanguage.googleapis.com",
			"ai.google.dev",
			"accounts.google.com",
			"apis.google.com",
			"gstatic.com",
			"googleapis.com",
		},
		"cursor": {
			"cursor.sh",
			"cursor.com",
			"cursor-cdn.com",
		},
		"windsurf": {
			"codeium.com",
			"windsurf.com",
			"codeiumdata.com",
		},
	}
}

// defaultCaptivePortalHosts are OS/browser connectivity check & captive portal probe domains
// that MUST stay on local direct so hotel/airport Wi-Fi login portals never deadlock in Fail-Closed mode.
var defaultCaptivePortalHosts = []string{
	"msftconnecttest.com",
	"msftncsi.com",
	"captive.apple.com",
	"connectivitycheck.gstatic.com",
	"clients3.google.com",
	"detectportal.firefox.com",
	"nmcheck.gnome.org",
}

// defaultDomesticDomainSuffixes are common China mainland domain suffixes routed directly over local NIC
// to protect home broadband upload bandwidth.
var defaultDomesticDomainSuffixes = []string{
	"cn",
	"weixin.qq.com",
	"qq.com",
	"wechat.com",
	"tencent.com",
	"meeting.tencent.com",
	"dingtalk.com",
	"feishu.cn",
	"larkoffice.com",
	"aliyun.com",
	"alicdn.com",
	"taobao.com",
	"tmall.com",
	"alipay.com",
	"baidu.com",
	"bdstatic.com",
	"jd.com",
	"bilibili.com",
	"hdslb.com",
	"zhihu.com",
	"163.com",
	"126.com",
	"sina.com.cn",
	"weibo.com",
	"meituan.com",
	"douyin.com",
	"toutiao.com",
	"bytedance.com",
	"xiaomi.com",
	"huawei.com",
}

// defaultDomesticSampleCIDRs provides built-in well-known CN DNS / backbone CIDRs as a baseline
// when an external DB-IP CN CIDR dataset has not yet been loaded.
var defaultDomesticSampleCIDRs = []string{
	"114.114.114.0/24",
	"223.5.5.0/24",
	"223.6.6.0/24",
	"119.29.29.0/24",
	"180.76.76.0/24",
}

// RouteEvalRequest describes an outbound connection candidate evaluated by RoamingAIGuardEngine.
type RouteEvalRequest struct {
	ProcessName string // e.g. "Cursor.exe", "node.exe", "chrome.exe"
	ProcessPath string // optional full path
	Cmdline     string // optional in-memory command line for CLI matching (NEVER logged/stored)
	Domain      string // optional domain or FakeIP-resolved hostname
	DestIP      string // optional destination IPv4/IPv6
	DestPort    int
}

// RouteDecision is the deterministic routing verdict for an outbound connection.
type RouteDecision struct {
	Action          string `json:"action"` // "direct_local" | "home_router" | "block_fail_closed"
	Layer           string `json:"layer"`  // "LAN" | "L0_LOCAL" | "L1_PROTECTED_AI" | "L2_DOMESTIC" | "L3_OVERSEAS"
	GuardState      string `json:"guard_state"`
	SplitMode       string `json:"split_mode"`
	MatchedAppID    string `json:"matched_app_id,omitempty"`
	MatchedEcoID    string `json:"matched_ecosystem_id,omitempty"`
	MatchedDomestic bool   `json:"matched_domestic,omitempty"`
	Reason          string `json:"reason"`
}

// FailClosedBlockEvent is a sanitized white-box audit entry recorded when Fail-Closed blocks a connection.
type FailClosedBlockEvent struct {
	Time    string `json:"time"`
	AppID   string `json:"app_id,omitempty"`
	Process string `json:"process,omitempty"`
	Domain  string `json:"domain,omitempty"`
	DestIP  string `json:"dest_ip,omitempty"`
	Reason  string `json:"reason"`
}

// RoamingAIGuardStatus is the white-box status snapshot exposed to the local WebUI, tray, and DeviceEnvSnapshot.
type RoamingAIGuardStatus struct {
	GuardState             string                 `json:"guard_state"`
	GuardStateLabel        string                 `json:"guard_state_label"`
	SplitMode              string                 `json:"split_mode"`
	SplitModeLabel         string                 `json:"split_mode_label"`
	FailClosedEnabled      bool                   `json:"fail_closed_enabled"`
	SlotPinTripped         bool                   `json:"slot_pin_tripped"`
	PowerResumeCount       int                    `json:"power_resume_count"`
	LastPowerResumeAt      string                 `json:"last_power_resume_at,omitempty"`
	FailClosedBlockedCount int64                  `json:"fail_closed_blocked_count"`
	RecentBlocks           []FailClosedBlockEvent `json:"recent_blocks"`
	ProtectedAppCount      int                    `json:"protected_app_count"`
	ProtectedEcoCount      int                    `json:"protected_ecosystem_count"`
	DomesticCIDRCount      int                    `json:"domestic_cidr_count"`
	GeoIPAttribution       string                 `json:"geoip_attribution"`
	WFPStatus              WFPGuardStatus         `json:"wfp_status"`
	AlertBanner            string                 `json:"alert_banner,omitempty"`
	UpdatedAt              string                 `json:"updated_at"`
}

// RoamingAIGuardEngine implements the ADR-014 three-state machine, AI process/ecosystem matching,
// 3-layer split routing ("ai_focus" default vs "all_overseas"), power-resume 0ms pessimistic Fail-Closed lock,
// and white-box Fail-Closed audit logging.
type RoamingAIGuardEngine struct {
	mu sync.RWMutex

	guardState        string
	splitMode         string
	failClosedEnabled bool
	slotPinTripped    bool

	catalog          []AIProcessFingerprint
	customExes       map[string]struct{}
	ecosystemDomains map[string][]string
	domesticCIDRs    []*net.IPNet
	domesticSuffixes []string

	powerResumeCount       int
	lastPowerResumeAt      string
	failClosedBlockedCount int64
	recentBlocks           []FailClosedBlockEvent
	lastWFPStatus          WFPGuardStatus
	updatedAt              string
}

func NewRoamingAIGuardEngine(splitMode string, failClosedEnabled bool) *RoamingAIGuardEngine {
	e := &RoamingAIGuardEngine{
		guardState:        GuardStateUnpaired,
		splitMode:         NormalizeRoamingSplitMode(splitMode),
		failClosedEnabled: failClosedEnabled,
		catalog:           DefaultAIProcessCatalog(),
		customExes:        make(map[string]struct{}),
		ecosystemDomains:  DefaultHighRiskEcosystemDomains(),
		domesticSuffixes:  append([]string(nil), defaultDomesticDomainSuffixes...),
		recentBlocks:      make([]FailClosedBlockEvent, 0, maxFailClosedAuditEntries),
		updatedAt:         time.Now().Format("15:04:05"),
	}
	_ = e.SetDomesticCIDRs(defaultDomesticSampleCIDRs)
	return e
}

// SetDomesticCIDRs replaces the DB-IP CN CIDR list used for L2 domestic direct routing.
// Attribution: IP Geolocation by DB-IP (CC BY 4.0).
func (e *RoamingAIGuardEngine) SetDomesticCIDRs(cidrs []string) int {
	parsed := make([]*net.IPNet, 0, len(cidrs))
	for _, raw := range cidrs {
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		_, ipNet, err := net.ParseCIDR(s)
		if err == nil && ipNet != nil {
			parsed = append(parsed, ipNet)
		}
	}
	e.mu.Lock()
	e.domesticCIDRs = parsed
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
	return len(parsed)
}

// LoadDomesticCIDRsFromReader loads a newline-delimited DB-IP China mainland CIDR dataset
// (comments starting with '#' and blank lines are skipped). Attribution: IP Geolocation by DB-IP.
func (e *RoamingAIGuardEngine) LoadDomesticCIDRsFromReader(r io.Reader) (int, error) {
	if r == nil {
		return 0, nil
	}
	scanner := bufio.NewScanner(r)
	var cidrs []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line != "" {
			cidrs = append(cidrs, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	if len(cidrs) == 0 {
		return 0, nil
	}
	return e.SetDomesticCIDRs(cidrs), nil
}

// LoadDomesticCIDRsFromFile loads a cached/external DB-IP China mainland CIDR list file.
// Attribution: IP Geolocation by DB-IP (CC BY 4.0).
func (e *RoamingAIGuardEngine) LoadDomesticCIDRsFromFile(path string) (int, error) {
	f, err := os.Open(strings.TrimSpace(path))
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return e.LoadDomesticCIDRsFromReader(f)
}

// UpdateEcosystemDomains hot-reloads the high-risk AI ecosystem domain families synced from the router.
// Always preserves built-in defaults for any ecosystem not explicitly overridden when mergeWithDefaults is true.
func (e *RoamingAIGuardEngine) UpdateEcosystemDomains(ecos map[string][]string, mergeWithDefaults bool) {
	next := make(map[string][]string)
	if mergeWithDefaults {
		for k, v := range DefaultHighRiskEcosystemDomains() {
			next[k] = append([]string(nil), v...)
		}
	}
	for rawID, domains := range ecos {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if id == "" {
			continue
		}
		cleaned := make([]string, 0, len(domains))
		seen := make(map[string]struct{}, len(domains))
		for _, d := range domains {
			norm := normalizeDomainHost(d)
			if norm == "" {
				continue
			}
			if _, dup := seen[norm]; dup {
				continue
			}
			seen[norm] = struct{}{}
			cleaned = append(cleaned, norm)
		}
		if len(cleaned) > 0 {
			next[id] = cleaned
		}
	}
	if len(next) == 0 {
		return
	}
	e.mu.Lock()
	e.ecosystemDomains = next
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
}

// IsDomesticDomain reports whether host matches the L2 China mainland domain suffix table.
func (e *RoamingAIGuardEngine) IsDomesticDomain(host string) bool {
	clean := normalizeDomainHost(host)
	if clean == "" {
		return false
	}
	e.mu.RLock()
	suffixes := e.domesticSuffixes
	e.mu.RUnlock()
	for _, sfx := range suffixes {
		if domainMatchesSuffix(clean, sfx) {
			return true
		}
	}
	return false
}

// SetCustomProtectedExes updates additional user-configured protected executable names (synced from router).
func (e *RoamingAIGuardEngine) SetCustomProtectedExes(exes []string) {
	next := make(map[string]struct{}, len(exes))
	for _, raw := range exes {
		base := strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(raw))))
		if base != "" && base != "." && base != string(filepath.Separator) {
			next[base] = struct{}{}
		}
	}
	e.mu.Lock()
	e.customExes = next
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
}

// SetConfig updates splitMode and/or failClosedEnabled at runtime.
func (e *RoamingAIGuardEngine) SetConfig(splitMode *string, failClosedEnabled *bool) {
	e.mu.Lock()
	if splitMode != nil {
		e.splitMode = NormalizeRoamingSplitMode(*splitMode)
	}
	if failClosedEnabled != nil {
		e.failClosedEnabled = *failClosedEnabled
	}
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
}

// SetSlotPinTripped updates whether the router's anchored fixed egress slot has tripped its pin lock (ADR-011).
// When tripped while roaming, the engine immediately transitions to ROAMING_FAIL_CLOSED.
func (e *RoamingAIGuardEngine) SetSlotPinTripped(tripped bool) {
	e.mu.Lock()
	e.slotPinTripped = tripped
	if tripped && e.guardState == GuardStateRoamingConnected {
		e.guardState = GuardStateRoamingFailClosed
	}
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
}

// UpdateWFPStatus stores the latest white-box WFP status reported by CairnRoamingSvc.
func (e *RoamingAIGuardEngine) UpdateWFPStatus(st WFPGuardStatus) {
	e.mu.Lock()
	e.lastWFPStatus = st
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
}

// MapLegacyRoamingState maps RoamingGuardManager legacy state constants into the strict ADR-014 three-state model.
func MapLegacyRoamingState(legacyState string, tunnelConnected bool, slotPinTripped bool) string {
	switch strings.TrimSpace(legacyState) {
	case RoamingStateUnpaired, "":
		return GuardStateUnpaired
	case RoamingStateAtHomeLAN:
		return GuardStateLANGuard
	case RoamingStateRoamingTunnelHome:
		if slotPinTripped || !tunnelConnected {
			return GuardStateRoamingFailClosed
		}
		return GuardStateRoamingConnected
	case RoamingStateRoamingExposed:
		return GuardStateRoamingFailClosed
	default:
		return GuardStateRoamingFailClosed
	}
}

// UpdateGuardState updates the engine's canonical state.
func (e *RoamingAIGuardEngine) UpdateGuardState(nextState string) string {
	switch nextState {
	case GuardStateUnpaired, GuardStateLANGuard, GuardStateRoamingConnected, GuardStateRoamingFailClosed:
	default:
		nextState = GuardStateRoamingFailClosed
	}
	e.mu.Lock()
	if e.slotPinTripped && nextState == GuardStateRoamingConnected {
		nextState = GuardStateRoamingFailClosed
	}
	e.guardState = nextState
	e.updatedAt = time.Now().Format("15:04:05")
	e.mu.Unlock()
	return nextState
}

// OnPowerResume enforces ADR-014 §4.4 0ms pessimistic lock on sleep/resume or wake:
// unconditionally transitions paired states into ROAMING_FAIL_CLOSED until home LAN fingerprint
// or roaming tunnel health is freshly verified.
func (e *RoamingAIGuardEngine) OnPowerResume() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.powerResumeCount++
	e.lastPowerResumeAt = time.Now().Format("15:04:05")
	if e.guardState != GuardStateUnpaired {
		e.guardState = GuardStateRoamingFailClosed
	}
	e.updatedAt = e.lastPowerResumeAt
	return e.guardState
}

// MatchProtectedProcess identifies whether a process belongs to a protected AI client or CLI.
// Command-line matching stays strictly in memory; only the normalized app_id is returned.
func (e *RoamingAIGuardEngine) MatchProtectedProcess(procName, procPath, cmdline string) (appID string, ecoIDs []string, matched bool) {
	e.mu.RLock()
	catalog := e.catalog
	customExes := e.customExes
	e.mu.RUnlock()

	exe := strings.ToLower(strings.TrimSpace(procName))
	if exe == "" && strings.TrimSpace(procPath) != "" {
		exe = strings.ToLower(strings.TrimSpace(filepath.Base(strings.TrimSpace(procPath))))
	}
	cmdLower := strings.ToLower(cmdline)

	// 1. Check CLI cmdline tokens first (so node.exe/python.exe running claude-code/codex/aider is identified accurately)
	if cmdLower != "" {
		for _, entry := range catalog {
			for _, tok := range entry.CmdlineTokens {
				if tok != "" && strings.Contains(cmdLower, strings.ToLower(tok)) {
					return entry.AppID, append([]string(nil), entry.EcosystemIDs...), true
				}
			}
		}
	}

	// 2. Check executable name match
	if exe != "" {
		for _, entry := range catalog {
			for _, wexe := range entry.WinExes {
				if strings.EqualFold(exe, wexe) {
					return entry.AppID, append([]string(nil), entry.EcosystemIDs...), true
				}
			}
		}
		if _, ok := customExes[exe]; ok {
			return "custom:" + exe, nil, true
		}
	}

	return "", nil, false
}

// MatchHighRiskEcosystemDomain checks whether host belongs to any ADR-011 high-risk AI ecosystem family.
func (e *RoamingAIGuardEngine) MatchHighRiskEcosystemDomain(host string) (ecoID string, matched bool) {
	clean := normalizeDomainHost(host)
	if clean == "" {
		return "", false
	}
	// Never treat Captive Portal probes as high-risk AI traffic even if under google/gstatic subdomains.
	if isCaptivePortalHost(clean) {
		return "", false
	}
	e.mu.RLock()
	ecos := e.ecosystemDomains
	e.mu.RUnlock()

	// Deterministic iteration order
	keys := make([]string, 0, len(ecos))
	for k := range ecos {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, id := range keys {
		for _, suffix := range ecos[id] {
			if domainMatchesSuffix(clean, suffix) {
				return id, true
			}
		}
	}
	return "", false
}

// EvaluateConnection executes the ADR-014 3-layer split-routing decision tree.
func (e *RoamingAIGuardEngine) EvaluateConnection(req RouteEvalRequest) RouteDecision {
	e.mu.RLock()
	state := e.guardState
	splitMode := e.splitMode
	failClosedEnabled := e.failClosedEnabled
	slotPinTripped := e.slotPinTripped
	domCIDRs := e.domesticCIDRs
	domSuffixes := e.domesticSuffixes
	e.mu.RUnlock()

	// In LAN_GUARD (or UNPAIRED), PC runs zero-TUN / zero-WFP; traffic goes directly to local LAN router.
	if state == GuardStateLANGuard || state == GuardStateUnpaired {
		return RouteDecision{
			Action:     RouteActionDirectLocal,
			Layer:      "LAN",
			GuardState: state,
			SplitMode:  splitMode,
			Reason:     "位于成蹊局域网（或未配对），零 TUN 直达本地网关",
		}
	}

	host := normalizeDomainHost(req.Domain)
	ip := parseTrimmedIP(req.DestIP)

	// L0: Loopback, private/LAN/CGNAT/link-local IPs, and Captive Portal hosts MUST stay local direct.
	if isLocalOrPrivateIP(ip) || isCaptivePortalHost(host) || strings.HasSuffix(host, ".local") || host == "localhost" {
		return RouteDecision{
			Action:     RouteActionDirectLocal,
			Layer:      "L0_LOCAL",
			GuardState: state,
			SplitMode:  splitMode,
			Reason:     "本地环回 / 局域网私有段 / 酒店 Wi-Fi 认证页直连放行",
		}
	}

	isDomestic := isDomesticTarget(host, ip, domSuffixes, domCIDRs)
	appID, _, isProtectedApp := e.MatchProtectedProcess(req.ProcessName, req.ProcessPath, req.Cmdline)
	ecoID, isHighRiskEco := e.MatchHighRiskEcosystemDomain(host)

	// L1: Protected AI process (non-domestic target) OR high-risk AI ecosystem domain family.
	if isHighRiskEco || (isProtectedApp && !isDomestic) {
		if state == GuardStateRoamingConnected && !slotPinTripped {
			return RouteDecision{
				Action:       RouteActionHomeRouter,
				Layer:        "L1_PROTECTED_AI",
				GuardState:   state,
				SplitMode:    splitMode,
				MatchedAppID: appID,
				MatchedEcoID: ecoID,
				Reason:       "受保护 AI 进程/高风控生态域名族强制回连自家成蹊路由器固定落地 IP",
			}
		}
		if failClosedEnabled {
			reason := "与自家成蹊路由器断链，触发 Fail-Closed 严格熔断，禁止经公网直连防 IP 漂移"
			if slotPinTripped {
				reason = "路由器锚定固定落地槽位已触发锁定熔断（PinTripped），禁止降级直连"
			}
			e.recordFailClosedBlock(appID, sanitizeProcLabel(req.ProcessName, req.ProcessPath), host, strings.TrimSpace(req.DestIP), reason)
			return RouteDecision{
				Action:       RouteActionBlockFailClosed,
				Layer:        "L1_PROTECTED_AI",
				GuardState:   GuardStateRoamingFailClosed,
				SplitMode:    splitMode,
				MatchedAppID: appID,
				MatchedEcoID: ecoID,
				Reason:       reason,
			}
		}
		return RouteDecision{
			Action:       RouteActionDirectLocal,
			Layer:        "L1_PROTECTED_AI",
			GuardState:   state,
			SplitMode:    splitMode,
			MatchedAppID: appID,
			MatchedEcoID: ecoID,
			Reason:       "用户已显式关闭 Fail-Closed 熔断，降级本地直连",
		}
	}

	// L2: Domestic traffic (DB-IP CN CIDRs or domestic domain suffixes) -> local direct to protect home upload.
	if isDomestic {
		return RouteDecision{
			Action:          RouteActionDirectLocal,
			Layer:           "L2_DOMESTIC",
			GuardState:      state,
			SplitMode:       splitMode,
			MatchedDomestic: true,
			Reason:          "命中中国大陆直连集（DB-IP / 国内域名），本地高速直连保护家宽上行",
		}
	}

	// L3: Remaining unclassified overseas traffic.
	if splitMode == RoamingSplitModeAllOverseas && state == GuardStateRoamingConnected && !slotPinTripped {
		return RouteDecision{
			Action:     RouteActionHomeRouter,
			Layer:      "L3_OVERSEAS",
			GuardState: state,
			SplitMode:  splitMode,
			Reason:     "全海外回连模式：普通海外流量回连自家成蹊路由器",
		}
	}
	return RouteDecision{
		Action:     RouteActionDirectLocal,
		Layer:      "L3_OVERSEAS",
		GuardState: state,
		SplitMode:  splitMode,
		Reason:     "AI 专注护航默认档位：普通非 AI 流量本地直连以保护家宽上行",
	}
}

func (e *RoamingAIGuardEngine) recordFailClosedBlock(appID, proc, domain, destIP, reason string) {
	ev := FailClosedBlockEvent{
		Time:    time.Now().Format("15:04:05"),
		AppID:   appID,
		Process: proc,
		Domain:  domain,
		DestIP:  destIP,
		Reason:  reason,
	}
	e.mu.Lock()
	e.failClosedBlockedCount++
	if len(e.recentBlocks) >= maxFailClosedAuditEntries {
		copy(e.recentBlocks, e.recentBlocks[1:])
		e.recentBlocks[len(e.recentBlocks)-1] = ev
	} else {
		e.recentBlocks = append(e.recentBlocks, ev)
	}
	e.updatedAt = ev.Time
	e.mu.Unlock()
}

// GuardStateLabel returns the Chinese white-box label for an ADR-014 state.
func GuardStateLabel(state string) string {
	switch state {
	case GuardStateLANGuard:
		return "局域网守护（零 TUN）"
	case GuardStateRoamingConnected:
		return "出差护航已连通 · 复用自家固定 IP"
	case GuardStateRoamingFailClosed:
		return "断链熔断保护中（Fail-Closed）"
	default:
		return "待配对绑定"
	}
}

// Status returns a deep-copied white-box snapshot of the AI guard engine.
func (e *RoamingAIGuardEngine) Status() RoamingAIGuardStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()

	blocks := make([]FailClosedBlockEvent, len(e.recentBlocks))
	copy(blocks, e.recentBlocks)

	alert := ""
	if e.guardState == GuardStateRoamingFailClosed && e.failClosedEnabled {
		if e.slotPinTripped {
			alert = "自家成蹊路由器锚定固定落地槽位异常（PinTripped），已自动熔断保护受保护 AI 客户端，绝不降级直连。"
		} else {
			alert = "与自家成蹊路由器断链或网络刚唤醒，已自动熔断保护 Claude/Cursor 等 AI 客户端，防止真实 IP 泄露；国内网站与酒店认证页仍可正常访问。"
		}
	}

	return RoamingAIGuardStatus{
		GuardState:             e.guardState,
		GuardStateLabel:        GuardStateLabel(e.guardState),
		SplitMode:              e.splitMode,
		SplitModeLabel:         RoamingSplitModeLabel(e.splitMode),
		FailClosedEnabled:      e.failClosedEnabled,
		SlotPinTripped:         e.slotPinTripped,
		PowerResumeCount:       e.powerResumeCount,
		LastPowerResumeAt:      e.lastPowerResumeAt,
		FailClosedBlockedCount: e.failClosedBlockedCount,
		RecentBlocks:           blocks,
		ProtectedAppCount:      len(e.catalog) + len(e.customExes),
		ProtectedEcoCount:      len(e.ecosystemDomains),
		DomesticCIDRCount:      len(e.domesticCIDRs),
		GeoIPAttribution:       DBIPAttribution,
		WFPStatus:              e.lastWFPStatus,
		AlertBanner:            alert,
		UpdatedAt:              e.updatedAt,
	}
}

func normalizeDomainHost(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimSuffix(s, ".")
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = strings.Trim(h, "[]")
	}
	return s
}

func domainMatchesSuffix(host, suffix string) bool {
	host = normalizeDomainHost(host)
	suffix = normalizeDomainHost(suffix)
	if host == "" || suffix == "" {
		return false
	}
	return host == suffix || strings.HasSuffix(host, "."+suffix)
}

func isCaptivePortalHost(host string) bool {
	if host == "" {
		return false
	}
	for _, h := range defaultCaptivePortalHosts {
		if domainMatchesSuffix(host, h) {
			return true
		}
	}
	return false
}

func parseTrimmedIP(raw string) net.IP {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = strings.Trim(h, "[]")
	}
	return net.ParseIP(s)
}

var cgnatNet = func() *net.IPNet {
	_, n, _ := net.ParseCIDR("100.64.0.0/10")
	return n
}()

func isLocalOrPrivateIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil && cgnatNet != nil && cgnatNet.Contains(ip4) {
		return true
	}
	return false
}

func isDomesticTarget(host string, ip net.IP, suffixes []string, cidrs []*net.IPNet) bool {
	if host != "" {
		for _, sfx := range suffixes {
			if domainMatchesSuffix(host, sfx) {
				return true
			}
		}
	}
	if ip != nil {
		for _, cidr := range cidrs {
			if cidr != nil && cidr.Contains(ip) {
				return true
			}
		}
	}
	return false
}

func sanitizeProcLabel(procName, procPath string) string {
	if p := strings.TrimSpace(procName); p != "" {
		return filepath.Base(p)
	}
	if p := strings.TrimSpace(procPath); p != "" {
		return filepath.Base(p)
	}
	return ""
}
