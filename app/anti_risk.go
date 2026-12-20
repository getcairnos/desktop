package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const DefaultAntiRiskSnoozeDuration = 30 * time.Minute

// AntiRiskCardAction describes a safe, user-confirmed action button on an interactive anti-risk card.
// ADR-011: Actions NEVER propose switching or rotating a high-risk website's fixed landing exit IP.
type AntiRiskCardAction struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Kind     string `json:"kind"` // "repair" | "jump" | "recheck" | "enable_roaming" | "rebind_home"
	Style    string `json:"style,omitempty"` // "primary" | "soft"
	Endpoint string `json:"endpoint,omitempty"`
	JumpURL  string `json:"jump_url,omitempty"`
}

// AntiRiskAlertCard is a structured interactive risk card exposed by GET /api/anti-risk/alerts.
type AntiRiskAlertCard struct {
	ID              string               `json:"id"`
	Category        string               `json:"category"` // "vpn_tun" | "system_proxy" | "env_proxy" | "dns_hosts" | "ipv6_leak" | "residential_risk" | "lan_mismatch"
	Severity        string               `json:"severity"` // "critical" | "warn" | "info"
	Title           string               `json:"title"`
	RiskExplanation string               `json:"risk_explanation"`
	Guidance        string               `json:"guidance"`
	ActiveRiskApps  []string             `json:"active_risk_apps,omitempty"`
	Ecosystems      []string             `json:"ecosystems,omitempty"`
	Actions         []AntiRiskCardAction `json:"actions,omitempty"`
	CreatedAt       string               `json:"created_at"`
}

// AntiRiskAlertsResponse is the payload returned by GET /api/anti-risk/alerts.
type AntiRiskAlertsResponse struct {
	CheckedAt         string              `json:"checked_at"`
	ActiveRiskApps    []string            `json:"active_risk_apps"`
	MatchedProcesses  []MatchedAIProcess  `json:"matched_processes,omitempty"`
	LANVerified       bool                `json:"lan_verified"`
	LANMismatchReason string              `json:"lan_mismatch_reason,omitempty"`
	HasRepairBackup   bool                `json:"has_repair_backup"`
	Alerts            []AntiRiskAlertCard `json:"alerts"`
	SnoozedCount      int                 `json:"snoozed_count"`
	DismissedCount    int                 `json:"dismissed_count"`
}

// AntiRiskEvalInput aggregates all local + router state sources needed to compute anti-risk cards.
type AntiRiskEvalInput struct {
	RouterBaseURL     string
	LocalConflicts    LocalOSConflictSnapshot
	RouterEnvAlerts   []DeviceEnvAlertNotice
	FeedAlerts        []DesktopAlertItem
	MatchedProcesses  []MatchedAIProcess
	ActiveRiskApps    []string
	LANVerified       bool
	LANMismatchReason string
	HasRepairBackup   bool
}

// AntiRiskGuardManager aggregates 5-class OS conflicts, router residential_risk / PinTripped alerts,
// LAN fingerprint mismatches, and active high-risk AI apps/CLIs into interactive alert cards with
// snooze and dismiss state.
type AntiRiskGuardManager struct {
	mu        sync.Mutex
	snoozed   map[string]time.Time
	dismissed map[string]bool
	nowFn     func() time.Time
}

func NewAntiRiskGuardManager() *AntiRiskGuardManager {
	return &AntiRiskGuardManager{
		snoozed:   make(map[string]time.Time),
		dismissed: make(map[string]bool),
		nowFn:     time.Now,
	}
}

func (m *AntiRiskGuardManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// Snooze suppresses an alert card ID for the given duration (defaults to 30 minutes).
func (m *AntiRiskGuardManager) Snooze(id string, duration time.Duration) time.Time {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return time.Time{}
	}
	if duration <= 0 {
		duration = DefaultAntiRiskSnoozeDuration
	}
	until := m.now().Add(duration)
	m.mu.Lock()
	m.snoozed[cleanID] = until
	delete(m.dismissed, cleanID)
	m.mu.Unlock()
	return until
}

// Dismiss hides an alert card ID until reset.
func (m *AntiRiskGuardManager) Dismiss(id string) {
	cleanID := strings.TrimSpace(id)
	if cleanID == "" {
		return
	}
	m.mu.Lock()
	m.dismissed[cleanID] = true
	delete(m.snoozed, cleanID)
	m.mu.Unlock()
}

func uniqueEcosystems(matched []MatchedAIProcess) []string {
	if len(matched) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matched))
	out := make([]string, 0, len(matched))
	for _, p := range matched {
		eco := strings.ToLower(strings.TrimSpace(p.EcosystemID))
		if eco == "" {
			continue
		}
		if _, ok := seen[eco]; ok {
			continue
		}
		seen[eco] = struct{}{}
		out = append(out, eco)
	}
	sort.Strings(out)
	return out
}

func severityWithRiskApps(base string, hasActiveRiskApps bool) string {
	if hasActiveRiskApps && base == "warn" {
		return "critical"
	}
	return base
}

// EvaluateAlerts builds the current list of interactive anti-risk cards, applying snooze/dismiss filters.
// Strictly enforces ADR-011: never suggests or provides buttons to switch fixed landing exit IPs.
func (m *AntiRiskGuardManager) EvaluateAlerts(in AntiRiskEvalInput) AntiRiskAlertsResponse {
	now := m.now()
	nowStr := now.Format(time.RFC3339)

	riskApps := append([]string(nil), in.ActiveRiskApps...)
	if len(riskApps) == 0 && len(in.MatchedProcesses) > 0 {
		riskApps = CanonicalRiskAppLabels(in.MatchedProcesses)
	}
	if riskApps == nil {
		riskApps = []string{}
	}
	ecosystems := uniqueEcosystems(in.MatchedProcesses)
	hasRiskApps := len(riskApps) > 0

	var rawCards []AntiRiskAlertCard
	routerBase := strings.TrimRight(strings.TrimSpace(in.RouterBaseURL), "/")
	if routerBase == "" {
		routerBase = "http://" + DefaultRouterIP
	}

	// 1. Third-party VPN/TUN adapter conflict
	if len(in.LocalConflicts.ConflictingAdapters) > 0 {
		names := make([]string, 0, len(in.LocalConflicts.ConflictingAdapters))
		for _, ad := range in.LocalConflicts.ConflictingAdapters {
			if lbl := firstNonEmptyStr(ad.Name, ad.Description); lbl != "" {
				names = append(names, lbl)
			}
		}
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              "local:vpn_tun",
			Category:        "vpn_tun",
			Severity:        "critical",
			Title:           "检测到冲突 VPN / TUN 虚拟网卡",
			RiskExplanation: fmt.Sprintf("本机存在活跃虚拟网卡（%s），可能劫持路由并绕过成蹊路由器固定住宅出口，触发账号异地风控。", firstNonEmptyStr(strings.Join(names, "、"), "VPN/TUN")),
			Guidance:        "请打开 Windows 网络连接面板手动停用冲突的第三方 VPN 网卡或退出对应客户端（成蹊绝不强杀第三方进程）。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions: []AntiRiskCardAction{
				{
					ID:       "open_net_panel",
					Label:    "打开网络连接面板",
					Kind:     "repair",
					Style:    "primary",
					Endpoint: "/api/repair/open-net-panel",
				},
				{
					ID:    "recheck_alerts",
					Label: "重新检测",
					Kind:  "recheck",
					Style: "soft",
				},
			},
			CreatedAt: nowStr,
		})
	}

	// 2. Windows System Proxy / WinHTTP Proxy conflict
	if in.LocalConflicts.SystemProxy.HasConflict || in.LocalConflicts.WinHTTPProxy.Enabled {
		detail := firstNonEmptyStr(in.LocalConflicts.SystemProxy.ProxyServer, in.LocalConflicts.SystemProxy.AutoConfigURL, in.LocalConflicts.WinHTTPProxy.ProxyServer, "已启用")
		var actions []AntiRiskCardAction
		if in.LocalConflicts.SystemProxy.HasConflict {
			actions = append(actions, AntiRiskCardAction{
				ID:       "repair_proxy",
				Label:    "一键安全关闭系统代理（可还原）",
				Kind:     "repair",
				Endpoint: "/api/repair/proxy",
			})
		}
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              "local:system_proxy",
			Category:        "system_proxy",
			Severity:        severityWithRiskApps("warn", hasRiskApps),
			Title:           "检测到 Windows 系统代理 / WinHTTP 代理残留",
			RiskExplanation: fmt.Sprintf("本机系统代理处于开启状态（%s），可能导致浏览器与桌面 AI 客户端流量绕开成蹊路由器透明分流。", detail),
			Guidance:        "建议点击下方按钮自动备份并关闭 Windows 系统代理；如需恢复原有代理，可随时在修复中心一键还原。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions:         actions,
			CreatedAt:       nowStr,
		})
	}

	// 3. Environment variable proxy conflict
	if in.LocalConflicts.EnvProxy.HasConflict {
		var envNames []string
		for _, v := range in.LocalConflicts.EnvProxy.Variables {
			if v.Name != "NO_PROXY" {
				envNames = append(envNames, v.Name)
			}
		}
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              "local:env_proxy",
			Category:        "env_proxy",
			Severity:        severityWithRiskApps("warn", hasRiskApps),
			Title:           "检测到终端环境变量代理残留",
			RiskExplanation: fmt.Sprintf("检测到环境变量代理（%s），会导致 Claude Code / Codex CLI / Python / Node 等终端 AI 工具走错出口。", firstNonEmptyStr(strings.Join(envNames, ", "), "HTTP_PROXY/HTTPS_PROXY")),
			Guidance:        "建议点击下方按钮先备份再清理用户级环境变量代理，重启终端窗口后即刻生效。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions: []AntiRiskCardAction{
				{
					ID:       "repair_env_proxy",
					Label:    "一键备份并清理环境变量代理",
					Kind:     "repair",
					Endpoint: "/api/repair/env-proxy",
				},
			},
			CreatedAt: nowStr,
		})
	}

	// 4. DNS bypass / Hosts AI override conflict
	if in.LocalConflicts.DNSBypass || in.LocalConflicts.HostsFile.HasAIOverride {
		hasHosts := in.LocalConflicts.HostsFile.HasAIOverride
		hasDNS := in.LocalConflicts.DNSBypass
		var title string
		var reasons []string
		var guidance string
		var actions []AntiRiskCardAction

		if hasHosts && !hasDNS {
			title = "检测到本机 hosts 覆盖 AI 域名"
			reasons = append(reasons, fmt.Sprintf("hosts 文件包含 AI 域名覆盖（%s）", strings.Join(in.LocalConflicts.HostsOverrideDomains, ", ")))
			guidance = "点击「清理冲突 hosts（需授权）」将在系统授权后自动备份原 hosts 文件、仅注释冲突 AI 域名并刷新本机 DNS 缓存；也可打开 hosts 目录手动核查后点击「重新检测」。"
			actions = []AntiRiskCardAction{
				{
					ID:       "clean_hosts_conflicts",
					Label:    "清理冲突 hosts（需授权）",
					Kind:     "repair",
					Style:    "primary",
					Endpoint: "/api/anti-risk/clean-hosts",
				},
				{
					ID:       "open_hosts_dir",
					Label:    "打开 hosts 目录",
					Kind:     "repair",
					Style:    "soft",
					Endpoint: "/api/repair/open-hosts-dir",
				},
				{
					ID:    "recheck_alerts",
					Label: "重新检测",
					Kind:  "recheck",
					Style: "soft",
				},
			}
		} else {
			title = "检测到本机 DNS 未指向成蹊路由器"
			reasons = append(reasons, fmt.Sprintf("当前网卡 DNS（%s）未指向成蹊路由器", strings.Join(in.LocalConflicts.DNSServers, ", ")))
			guidance = "请点击「打开网络连接面板」将网卡 DNS 设为自动获取（DHCP）或指向成蹊路由器 IP，完成后可刷新 DNS 缓存并点击「重新检测」复核。"
			if hasHosts {
				title = "检测到本机 DNS 未指向成蹊路由器且 hosts 覆盖 AI 域名"
				reasons = append(reasons, fmt.Sprintf("hosts 文件包含 AI 域名覆盖（%s）", strings.Join(in.LocalConflicts.HostsOverrideDomains, ", ")))
				guidance = "建议先点击「清理冲突 hosts（需授权）」自动备份并注释冲突 AI 域名，再在网络连接面板将网卡 DNS 恢复为自动获取（DHCP），完成后点击「重新检测」复核。"
				actions = []AntiRiskCardAction{
					{
						ID:       "clean_hosts_conflicts",
						Label:    "清理冲突 hosts（需授权）",
						Kind:     "repair",
						Style:    "primary",
						Endpoint: "/api/anti-risk/clean-hosts",
					},
					{
						ID:       "open_net_panel",
						Label:    "打开网络连接面板",
						Kind:     "repair",
						Style:    "soft",
						Endpoint: "/api/repair/open-net-panel",
					},
					{
						ID:       "flush_dns",
						Label:    "刷新本机 DNS 缓存",
						Kind:     "repair",
						Style:    "soft",
						Endpoint: "/api/flush-dns",
					},
					{
						ID:       "open_hosts_dir",
						Label:    "打开 hosts 目录",
						Kind:     "repair",
						Style:    "soft",
						Endpoint: "/api/repair/open-hosts-dir",
					},
				}
			} else {
				actions = []AntiRiskCardAction{
					{
						ID:       "open_net_panel",
						Label:    "打开网络连接面板",
						Kind:     "repair",
						Style:    "primary",
						Endpoint: "/api/repair/open-net-panel",
					},
					{
						ID:       "flush_dns",
						Label:    "刷新本机 DNS 缓存",
						Kind:     "repair",
						Style:    "soft",
						Endpoint: "/api/flush-dns",
					},
				}
			}
			actions = append(actions, AntiRiskCardAction{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "soft",
			})
		}

		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              "local:dns_hosts",
			Category:        "dns_hosts",
			Severity:        severityWithRiskApps("warn", hasRiskApps),
			Title:           title,
			RiskExplanation: strings.Join(reasons, "；") + "，可能导致 AI 域名解析偏离成蹊智能 DNS 分流。",
			Guidance:        guidance,
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions:         actions,
			CreatedAt:       nowStr,
		})
	}

	// 5. IPv6 direct leak
	if in.LocalConflicts.IPv6DirectLeak {
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              "local:ipv6_leak",
			Category:        "ipv6_leak",
			Severity:        severityWithRiskApps("warn", hasRiskApps),
			Title:           "检测到本机网卡存在公网 IPv6 直连地址",
			RiskExplanation: "活跃物理网卡分配了全局公网 IPv6 地址，部分应用可能优先通过 IPv6 直连暴露真实位置或与固定 IPv4 住宅出口不一致。",
			Guidance:        "建议在「环境一致性同步」中关闭物理网卡 IPv6 绑定，确保 AI 流量统一经成蹊固定出口。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions: []AntiRiskCardAction{
				{
					ID:      "open_env_sync",
					Label:   "前往路由器 AI 防护设置",
					Kind:    "jump",
					JumpURL: BuildRouterJumpURL(routerBase, DesktopJumpTarget{Tab: "ai"}),
				},
			},
			CreatedAt: nowStr,
		})
	}

	// 6. Three-factor LAN fingerprint mismatch / verification alert (branched by lan_mismatch_reason)
	if !in.LANVerified && strings.TrimSpace(in.LANMismatchReason) != "" {
		rawCards = append(rawCards, buildLANMismatchAlertCard(routerBase, in.LANMismatchReason, nowStr, riskApps, ecosystems))
	}

	// 7. Router residential_risk / PinTripped / proxy_health alerts (deduplicated by ID)
	// ADR-011: Guidance NEVER suggests switching the fixed landing exit IP!
	seenRouterID := make(map[string]bool)
	for _, al := range in.RouterEnvAlerts {
		cat := strings.ToLower(strings.TrimSpace(al.Category))
		if cat != "residential_risk" && cat != "proxy_health" && cat != "pin_tripped" {
			continue
		}
		cardID := "router:" + strings.TrimSpace(al.ID)
		if seenRouterID[cardID] {
			continue
		}
		seenRouterID[cardID] = true
		sev := strings.ToLower(strings.TrimSpace(al.Severity))
		if sev == "" || sev == "error" {
			sev = "critical"
		}
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              cardID,
			Category:        "residential_risk",
			Severity:        sev,
			Title:           al.Title,
			RiskExplanation: firstNonEmptyStr(al.Summary, al.Title),
			Guidance:        "为保护账号安全，成蹊已锁死该固定住宅落地出口（绝不自动轮换其他落地 IP）。请暂停敏感 AI 操作，前往路由器排查前置中转链路或等待原固定出口恢复。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions: []AntiRiskCardAction{
				{
					ID:      "jump_router_lines",
					Label:   "前往路由器核查链路状态",
					Kind:    "jump",
					JumpURL: BuildRouterJumpURL(routerBase, DesktopJumpTarget{Tab: "routing"}),
				},
			},
			CreatedAt: nowStr,
		})
	}
	for _, fal := range in.FeedAlerts {
		kind := strings.ToLower(strings.TrimSpace(fal.Kind))
		idLow := strings.ToLower(strings.TrimSpace(fal.ID))
		if kind != "residential_risk" && kind != "pin_tripped" && !strings.Contains(idLow, "pin") && !strings.Contains(idLow, "residential") {
			continue
		}
		cardID := "router:" + strings.TrimSpace(fal.ID)
		if seenRouterID[cardID] {
			continue
		}
		seenRouterID[cardID] = true
		sev := strings.ToLower(strings.TrimSpace(fal.Severity))
		if sev == "" || sev == "error" {
			sev = "critical"
		}
		jumpURL := fal.Jump.JumpURL
		if jumpURL == "" {
			jumpURL = BuildRouterJumpURL(routerBase, DesktopJumpTarget{Tab: "routing"})
		}
		rawCards = append(rawCards, AntiRiskAlertCard{
			ID:              cardID,
			Category:        "residential_risk",
			Severity:        sev,
			Title:           fal.Title,
			RiskExplanation: firstNonEmptyStr(fal.Detail, fal.Title),
			Guidance:        "为保护账号安全，成蹊已锁定原固定落地出口（不会随意替换落地 IP）。请前往路由器核查前置中转稳定性或等待原出口恢复。",
			ActiveRiskApps:  riskApps,
			Ecosystems:      ecosystems,
			Actions: []AntiRiskCardAction{
				{
					ID:      "jump_router_lines",
					Label:   "前往路由器核查链路状态",
					Kind:    "jump",
					JumpURL: jumpURL,
				},
			},
			CreatedAt: firstNonEmptyStr(fal.CreatedAt, nowStr),
		})
	}

	// Filter snoozed and dismissed cards
	m.mu.Lock()
	visible := make([]AntiRiskAlertCard, 0, len(rawCards))
	snoozedCount := 0
	dismissedCount := 0
	for _, card := range rawCards {
		if m.dismissed[card.ID] {
			dismissedCount++
			continue
		}
		if until, ok := m.snoozed[card.ID]; ok {
			if now.Before(until) {
				snoozedCount++
				continue
			}
			delete(m.snoozed, card.ID)
		}
		visible = append(visible, card)
	}
	m.mu.Unlock()

	return AntiRiskAlertsResponse{
		CheckedAt:         nowStr,
		ActiveRiskApps:    riskApps,
		MatchedProcesses:  in.MatchedProcesses,
		LANVerified:       in.LANVerified,
		LANMismatchReason: in.LANMismatchReason,
		HasRepairBackup:   in.HasRepairBackup,
		Alerts:            visible,
		SnoozedCount:      snoozedCount,
		DismissedCount:    dismissedCount,
	}
}

func lanMismatchReasonCode(reason string) string {
	trimmed := strings.TrimSpace(reason)
	if trimmed == "" {
		return ""
	}
	if idx := strings.IndexByte(trimmed, ':'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func buildLANMismatchAlertCard(
	routerBase string,
	reason string,
	nowStr string,
	riskApps []string,
	ecosystems []string,
) AntiRiskAlertCard {
	code := lanMismatchReasonCode(reason)
	card := AntiRiskAlertCard{
		ID:             "local:lan_mismatch",
		Category:       "lan_mismatch",
		Severity:       "critical",
		ActiveRiskApps: riskApps,
		Ecosystems:     ecosystems,
		CreatedAt:      nowStr,
	}

	switch {
	case code == "router_identity_unsupported":
		card.Severity = "warn"
		card.Title = "当前成蹊路由器固件较旧（暂不支持网关身份核验）"
		card.RiskExplanation = reason + "。当前路由器固件尚未提供新版网关身份挑战接口，无法完成三因子防伪核验。"
		card.Guidance = "建议升级成蹊路由器至最新固件以启用完整三因子内网身份校验；升级完成后点击「重新检测」即可恢复绿灯。"
		card.Actions = []AntiRiskCardAction{
			{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "primary",
			},
			{
				ID:      "upgrade_router_firmware",
				Label:   "前往升级固件",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: BuildRouterJumpURL(routerBase, DesktopJumpTarget{Tab: "settings", SubTab: "system"}),
			},
		}

	case code == "hmac_challenge_unauthorized":
		card.Severity = "critical"
		card.Title = "路由器身份核验未授权（配对凭证可能已失效）"
		card.RiskExplanation = reason + "。当前路由器拒绝了本机配对令牌，可能是路由器已重置、换绑或重新生成了配对凭证。"
		card.Guidance = "请先点击「重新检测」复核；若仍提示未授权，请点击「切换/重新配对」重新连接您的成蹊路由器。"
		card.Actions = []AntiRiskCardAction{
			{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "primary",
			},
			{
				ID:      "repair_re_pair",
				Label:   "切换/重新配对",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: "#pairDrawerCard",
			},
			{
				ID:      "open_roaming",
				Label:   "查看随身成蹊状态",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: "#popoverRoamingCard",
			},
		}

	case code == "hmac_challenge_error" ||
		code == "hmac_challenge_empty_response" ||
		code == "hmac_challenge_entropy_error" ||
		code == "hmac_challenge_nonce_mismatch" ||
		code == "hmac_challenge_invalid_input" ||
		strings.HasPrefix(code, "hmac_challenge_missing_") ||
		code == "gateway_mac_unresolved":
		card.Severity = "warn"
		card.Title = "网关身份核验暂时异常（路由器可能正在重启或切换网络）"
		card.RiskExplanation = reason + "。本次网关身份核验未能正常完成，可能因路由器重启、升级或网络刚切换所致。"
		card.Guidance = "系统将自动进行短间隔重试；您也可以点击「重新检测」立即重新核验，通过后将自动解除熔断保护。"
		card.Actions = []AntiRiskCardAction{
			{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "primary",
			},
			{
				ID:      "open_roaming",
				Label:   "查看随身成蹊状态",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: "#popoverRoamingCard",
			},
		}

	case code == "gateway_id_mismatch":
		card.Severity = "critical"
		card.Title = "检测到成蹊路由器身份 ID 变更（可能已更换或重置路由器）"
		card.RiskExplanation = reason + "。当前局域网网关是一台成蹊路由器，但其身份 ID 与此前绑定的家庭路由器不一致。"
		card.Guidance = "若您确实更换了新路由器或执行过恢复出厂，管理员可点击「确认是我的路由器并重新绑定」更新家庭指纹；否则请勿直接访问高风控 AI 账号。"
		card.Actions = []AntiRiskCardAction{
			{
				ID:       "rebind_home_router",
				Label:    "确认是我的路由器并重新绑定",
				Kind:     "rebind_home",
				Style:    "primary",
				Endpoint: "/api/roaming/rebind-home",
			},
			{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "soft",
			},
			{
				ID:      "open_roaming",
				Label:   "查看随身成蹊状态",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: "#popoverRoamingCard",
			},
		}

	default:
		card.Severity = "critical"
		card.Title = "检测到同网段外部网络撞车（非家庭成蹊路由器）"
		card.RiskExplanation = reason + "。当前虽处于相同私网网段，但并非您绑定的家庭成蹊路由器，直接访问 AI 存在裸连风险。"
		card.Guidance = "请勿在未连回家庭隧道时使用高风控 AI 账号，建议立即开启「随身成蹊」异地组网安全连回家庭路由器。"
		card.Actions = []AntiRiskCardAction{
			{
				ID:    "enable_roaming_guard",
				Label: "立即开启随身成蹊护航",
				Kind:  "enable_roaming",
				Style: "primary",
			},
			{
				ID:    "recheck_alerts",
				Label: "重新检测",
				Kind:  "recheck",
				Style: "soft",
			},
			{
				ID:      "open_roaming",
				Label:   "查看随身成蹊状态",
				Kind:    "jump",
				Style:   "soft",
				JumpURL: "#popoverRoamingCard",
			},
		}
	}

	return card
}
