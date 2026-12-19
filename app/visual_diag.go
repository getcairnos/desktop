package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type VisualDiagnoseInput struct {
	TargetURLOrDomain string `json:"target_url_or_domain"`
	ErrorHint         string `json:"error_hint"`
	ImageBase64       string `json:"image_base64,omitempty"`
	ImageMimeType     string `json:"image_mime_type,omitempty"`
}

type VisualHostSnapshot struct {
	WindowsTZ        string `json:"windows_tz,omitempty"`
	IANATZ           string `json:"iana_tz,omitempty"`
	UILanguage       string `json:"ui_language,omitempty"`
	Locale           string `json:"locale,omitempty"`
	HasSystemProxy   bool   `json:"has_system_proxy,omitempty"`
	SystemProxy      string `json:"system_proxy,omitempty"`
	HasVpnTun        bool   `json:"has_vpn_tun,omitempty"`
	VpnTunNames      string `json:"vpn_tun_names,omitempty"`
	HasHostsOverride bool   `json:"has_hosts_override,omitempty"`
}

type VisualRemediationButton struct {
	Kind        string         `json:"kind"` // "router_action" | "local_env_sync" | "local_flush_dns" | "launch_workspace"
	Label       string         `json:"label"`
	Style       string         `json:"style"` // "primary" | "warn" | "soft"
	Action      string         `json:"action,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
	WorkspaceID string         `json:"workspace_id,omitempty"`
}

type VisualDiagnoseResult struct {
	OK              bool                      `json:"ok"`
	DiagnosedAt     string                    `json:"diagnosed_at"`
	DiagnosisSource string                    `json:"diagnosis_source"`
	DiagnosisLabel  string                    `json:"diagnosis_label"`
	RootCause       string                    `json:"root_cause"`
	RootCauseLabel  string                    `json:"root_cause_label"`
	Confidence      float64                   `json:"confidence"`
	Explanation     string                    `json:"explanation"`
	TargetDomain    string                    `json:"target_domain,omitempty"`
	ScreenEvidence  string                    `json:"screen_evidence"`
	HostEvidence    string                    `json:"host_evidence"`
	RouterEvidence  string                    `json:"router_evidence"`
	Evidence        []string                  `json:"evidence"`
	Remediations    []VisualRemediationButton `json:"remediations"`
	Jump            DesktopJumpTarget         `json:"jump"`
}

func ExtractCleanDomain(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	if strings.Contains(val, "://") {
		if u, err := url.Parse(val); err == nil && u.Host != "" {
			val = u.Host
		}
	} else if idx := strings.IndexByte(val, '/'); idx > 0 {
		val = val[:idx]
	}
	if h, _, err := net.SplitHostPort(val); err == nil && h != "" {
		val = h
	}
	val = strings.ToLower(strings.TrimSpace(val))
	val = strings.TrimPrefix(val, "*.")
	val = strings.Trim(val, ".")
	if !strings.Contains(val, ".") || strings.ContainsAny(val, " \t\r\n") {
		return ""
	}
	return val
}

func inferDomainFromHintText(targetInput, hint string) string {
	if dom := ExtractCleanDomain(targetInput); dom != "" {
		return dom
	}
	low := strings.ToLower(targetInput + " " + hint)
	known := []struct {
		kw  string
		dom string
	}{
		{"sora", "sora.com"},
		{"claude", "claude.ai"},
		{"anthropic", "anthropic.com"},
		{"chatgpt", "chatgpt.com"},
		{"openai", "openai.com"},
		{"gemini", "gemini.google.com"},
		{"aistudio", "aistudio.google.com"},
		{"notebooklm", "notebooklm.google.com"},
		{"cursor", "cursor.com"},
		{"windsurf", "windsurf.com"},
		{"grok", "grok.com"},
		{"perplexity", "perplexity.ai"},
		{"copilot", "copilot.microsoft.com"},
		{"github", "github.com"},
	}
	for _, k := range known {
		if strings.Contains(low, k.kw) {
			return k.dom
		}
	}
	return ""
}

func windowsTZToApproxIANA(winTZ string) string {
	switch strings.ToLower(strings.TrimSpace(winTZ)) {
	case "china standard time":
		return "Asia/Shanghai"
	case "central standard time":
		return "America/Chicago"
	case "pacific standard time":
		return "America/Los_Angeles"
	case "eastern standard time":
		return "America/New_York"
	case "gmt standard time":
		return "Europe/London"
	case "tokyo standard time":
		return "Asia/Tokyo"
	case "singapore standard time":
		return "Asia/Singapore"
	default:
		return ""
	}
}

func formatRootCauseLabel(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "gateway_disabled":
		return "路由器全局代理已暂停"
	case "device_blocked":
		return "当前终端处于暂停阻断名单"
	case "device_unmanaged_direct":
		return "终端未纳管（宽带直连裸奔）"
	case "domain_unrouted_direct":
		return "目标域名漏分流（直连撞墙）"
	case "slot_unhealthy_or_timeout":
		return "命中海外线路故障或超时熔断"
	case "region_blocked_wrong_egress":
		return "出口地区不支持（如香港节点撞车）"
	case "exit_ip_challenged_or_rate_limited":
		return "出口 IP 触发站点 403/429 风控盾"
	case "connection_or_dns_failure":
		return "连接超时重置或 DNS 解析污染"
	case "host_env_timezone_mismatch":
		return "本机系统时区与海外出口错配"
	case "local_proxy_or_vpn_conflict":
		return "本机系统代理 / VPN 虚拟网卡抢道冲突"
	case "healthy_route_inspect_app":
		return "路由器链路正常 · 建议锁定纯净身份舱"
	default:
		if strings.TrimSpace(code) == "" {
			return "综合端网协同诊断结论"
		}
		return code
	}
}

func formatDiagnosisSourceLabel(src string) string {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "multimodal_ai":
		return "成蹊多模态视觉 AI + 路由器实时流表"
	case "desktop_compute":
		return "本机 AI 算力协处理器 + 路由器实时流表"
	case "cloud_llm":
		return "成蹊 AI 引擎 + 路由器实时流表"
	case "deterministic_engine":
		return "成蹊三维确定性归因引擎"
	case "local_fallback":
		return "电脑助手本机离线诊断引擎"
	default:
		return firstNonEmptyStr(src, "成蹊三维诊断")
	}
}

func collectVisualHostSnapshot(ctx context.Context, routerIP string, routerPort int) (VisualHostSnapshot, DoctorReport, localEnvSnapshot) {
	local := readLocalEnvSnapshot()
	doc := RunNetworkDoctor(ctx, routerIP, routerPort)

	hs := VisualHostSnapshot{
		WindowsTZ:        local.Timezone,
		IANATZ:           windowsTZToApproxIANA(local.Timezone),
		UILanguage:       firstNonEmptyStr(local.CurrentSessionUILanguage, local.PrimaryUserLanguage),
		Locale:           local.Culture,
		HasSystemProxy:   doc.SystemProxy.HasConflict,
		SystemProxy:      firstNonEmptyStr(doc.SystemProxy.ProxyServer, doc.SystemProxy.AutoConfigURL),
		HasVpnTun:        doc.VpnTun.HasConflict,
		HasHostsOverride: doc.HostsFile.HasAIOverride,
	}
	if len(doc.VpnTun.VpnTunAdapters) > 0 {
		names := make([]string, 0, len(doc.VpnTun.VpnTunAdapters))
		for _, a := range doc.VpnTun.VpnTunAdapters {
			if a.Name != "" {
				names = append(names, a.Name)
			}
		}
		hs.VpnTunNames = strings.Join(names, ", ")
	}
	return hs, doc, local
}

func formatHostEvidenceLine(hs VisualHostSnapshot) string {
	parts := []string{
		fmt.Sprintf("时区 %s", firstNonEmptyStr(hs.WindowsTZ, "未知")),
		fmt.Sprintf("界面语言 %s / 区域 %s", firstNonEmptyStr(hs.UILanguage, "-"), firstNonEmptyStr(hs.Locale, "-")),
	}
	if hs.HasSystemProxy {
		parts = append(parts, "系统代理冲突("+hs.SystemProxy+")")
	}
	if hs.HasVpnTun {
		parts = append(parts, "虚拟网卡活跃("+hs.VpnTunNames+")")
	}
	if !hs.HasSystemProxy && !hs.HasVpnTun {
		parts = append(parts, "无系统代理抢道")
	}
	return strings.Join(parts, " · ")
}

func formatScreenEvidenceLine(in VisualDiagnoseInput, hasImage bool) string {
	var parts []string
	if hasImage {
		mime := firstNonEmptyStr(in.ImageMimeType, "image/png")
		parts = append(parts, fmt.Sprintf("已附带报错截图 (%s)", mime))
	} else {
		parts = append(parts, "未附截图（基于域名/报错文本排障）")
	}
	if strings.TrimSpace(in.TargetURLOrDomain) != "" {
		parts = append(parts, "目标: "+strings.TrimSpace(in.TargetURLOrDomain))
	}
	if strings.TrimSpace(in.ErrorHint) != "" {
		parts = append(parts, "特征: "+summarizeSingleLine(in.ErrorHint, 60))
	}
	return strings.Join(parts, " · ")
}

// RunVisualDiagnose performs 3D end-to-router visual troubleshooting:
// Screen screenshot/hint + Local Windows OS/network snapshot + Router 60s flow & domain route simulation.
func RunVisualDiagnose(
	ctx context.Context,
	in VisualDiagnoseInput,
	routerIP string,
	routerPort int,
	creds *PairingCache,
	clientOverride *RouterClient,
	defaultWorkspaceID string,
) VisualDiagnoseResult {
	hasImg := strings.TrimSpace(in.ImageBase64) != ""
	if hasImg && strings.TrimSpace(in.ImageMimeType) == "" {
		if strings.HasPrefix(strings.TrimSpace(in.ImageBase64), "data:") {
			raw := strings.TrimSpace(in.ImageBase64)
			if semi := strings.IndexByte(raw, ';'); semi > 5 {
				in.ImageMimeType = raw[5:semi]
			}
		}
		if in.ImageMimeType == "" {
			in.ImageMimeType = "image/png"
		}
	}

	hs, doc, _ := collectVisualHostSnapshot(ctx, routerIP, routerPort)
	hostEv := formatHostEvidenceLine(hs)
	screenEv := formatScreenEvidenceLine(in, hasImg)

	rc := clientOverride
	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}
	baseURL := rc.baseURL()

	// 1. Prefer router-side POST /api/ai-butler/visual-diagnose when paired
	if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
		diagURL := baseURL + "/api/ai-butler/visual-diagnose"
		payload := map[string]any{
			"target_url_or_domain": strings.TrimSpace(in.TargetURLOrDomain),
			"error_hint":           strings.TrimSpace(in.ErrorHint),
			"image_base64":         strings.TrimSpace(in.ImageBase64),
			"image_mime_type":      strings.TrimSpace(in.ImageMimeType),
			"host_snapshot": map[string]any{
				"windows_tz":  hs.WindowsTZ,
				"iana_tz":     hs.IANATZ,
				"ui_language": hs.UILanguage,
				"locale":      hs.Locale,
			},
		}
		parsed, _, _, err := rc.doJSON(ctx, http.MethodPost, diagURL, creds.McpToken, payload, 35*time.Second)
		if err == nil && parsed != nil {
			return parseRouterVisualDiagnose(parsed, in, hs, doc, screenEv, hostEv, baseURL, defaultWorkspaceID)
		}
	}

	// 2. Graceful local fallback when unpaired, router unreachable, or router runs older pre-P3 firmware
	return runLocalFallbackVisualDiagnose(ctx, in, hs, doc, screenEv, hostEv, routerIP, routerPort, creds, baseURL, defaultWorkspaceID)
}

func parseRouterVisualDiagnose(
	raw map[string]any,
	in VisualDiagnoseInput,
	hs VisualHostSnapshot,
	doc DoctorReport,
	screenEv string,
	hostEv string,
	routerBaseURL string,
	defaultWorkspaceID string,
) VisualDiagnoseResult {
	inner := nestedPayload(raw)
	src := firstNonEmptyStr(firstString(inner, "diagnosis_source"), "deterministic_engine")
	cause := firstNonEmptyStr(firstString(inner, "root_cause"), "healthy_route_inspect_app")
	conf := 0.85
	if f, ok := inner["confidence"].(float64); ok && f > 0 {
		conf = f
	}
	targetDom := firstNonEmptyStr(firstString(inner, "target_domain"), inferDomainFromHintText(in.TargetURLOrDomain, in.ErrorHint))
	explanation := firstString(inner, "explanation", "summary", "message")
	evList := mapStringSlice(inner, "evidence")
	jump := parseJumpTarget(inner, routerBaseURL)

	// Extract concise 1-line router trace summary from diag_trace
	routerEv := "已联动成蹊路由器三维流表与分流模拟器"
	exitCC := ""
	if dt, ok := inner["diag_trace"].(map[string]any); ok && dt != nil {
		var rParts []string
		if devObj, ok := dt["device"].(map[string]any); ok {
			devIP := firstString(devObj, "ip")
			mode := firstString(devObj, "mode")
			slotName := firstString(devObj, "bound_slot_name")
			if devIP != "" {
				if slotName != "" {
					rParts = append(rParts, fmt.Sprintf("终端 %s (%s · %s)", devIP, mode, slotName))
				} else {
					rParts = append(rParts, fmt.Sprintf("终端 %s (策略 %s)", devIP, mode))
				}
			}
		}
		if simObj, ok := dt["domain_simulation"].(map[string]any); ok && len(simObj) > 0 {
			dom := firstString(simObj, "domain")
			dMode := firstString(simObj, "decision_mode")
			eSlot := firstString(simObj, "effective_slot_name", "effective_slot_id")
			eCC := firstString(simObj, "effective_country_code")
			if eCC != "" {
				exitCC = eCC
			}
			if dom != "" {
				if eSlot != "" {
					rParts = append(rParts, fmt.Sprintf("%s -> %s [%s %s]", dom, dMode, eSlot, eCC))
				} else {
					rParts = append(rParts, fmt.Sprintf("%s -> %s", dom, dMode))
				}
			}
		} else if egObj, ok := dt["env_geo"].(map[string]any); ok {
			sName := firstString(egObj, "slot_name", "slot_id")
			cc := firstString(egObj, "country_code")
			exitCC = cc
			if sName != "" || cc != "" {
				rParts = append(rParts, fmt.Sprintf("AI 出口 %s (%s)", firstNonEmptyStr(sName, "默认"), firstNonEmptyStr(cc, "-")))
			}
		}
		if fails := mapSliceOfMaps(dt, "recent_failures"); len(fails) > 0 {
			rParts = append(rParts, fmt.Sprintf("近期失败连接 %d 条", len(fails)))
		}
		if len(rParts) > 0 {
			routerEv = strings.Join(rParts, " · ")
		}
	}

	var rems []VisualRemediationButton
	for idx, actMap := range mapSliceOfMaps(inner, "recommended_actions", "actions") {
		style := "primary"
		if idx > 0 {
			style = "soft"
		}
		if btn, ok := parseSingleActionObj(actMap, style); ok {
			rems = append(rems, VisualRemediationButton{
				Kind:   "router_action",
				Label:  btn.Label,
				Style:  btn.Style,
				Action: btn.Action,
				Params: btn.Params,
			})
		}
	}

	// Augment with host-side self-healing buttons when host timezone or DNS/workspace isolation helps!
	tzConflict := strings.EqualFold(hs.WindowsTZ, "China Standard Time") && exitCC != "" && exitCC != "CN" && exitCC != "HK"
	if cause == "host_env_timezone_mismatch" || tzConflict {
		if defaultWorkspaceID != "" {
			wsStyle := "soft"
			if len(rems) == 0 {
				wsStyle = "primary"
			}
			rems = append(rems, VisualRemediationButton{
				Kind:        "launch_workspace",
				Label:       "免注销启动独立海外身份工作舱",
				Style:       wsStyle,
				WorkspaceID: defaultWorkspaceID,
			})
		}
		rems = append(rems, VisualRemediationButton{
			Kind:  "local_env_sync",
			Label: "一键对齐本机时区（海外标准）",
			Style: "warn",
		})
	}
	if cause == "connection_or_dns_failure" || doc.HostsFile.HasAIOverride {
		rems = append(rems, VisualRemediationButton{
			Kind:  "local_flush_dns",
			Label: "清理本机 DNS 缓存",
			Style: "soft",
		})
	}
	if hs.HasSystemProxy {
		evList = append(evList, fmt.Sprintf("注意：本机同时开启了 Windows 系统代理 (%s)，可能劫持流量绕过成蹊路由器分流", hs.SystemProxy))
	}

	return VisualDiagnoseResult{
		OK:              true,
		DiagnosedAt:     time.Now().Format("15:04:05"),
		DiagnosisSource: src,
		DiagnosisLabel:  formatDiagnosisSourceLabel(src),
		RootCause:       cause,
		RootCauseLabel:  formatRootCauseLabel(cause),
		Confidence:      conf,
		Explanation:     explanation,
		TargetDomain:    targetDom,
		ScreenEvidence:  screenEv,
		HostEvidence:    hostEv,
		RouterEvidence:  routerEv,
		Evidence:        evList,
		Remediations:    rems,
		Jump:            jump,
	}
}

func runLocalFallbackVisualDiagnose(
	ctx context.Context,
	in VisualDiagnoseInput,
	hs VisualHostSnapshot,
	doc DoctorReport,
	screenEv string,
	hostEv string,
	routerIP string,
	routerPort int,
	creds *PairingCache,
	routerBaseURL string,
	defaultWorkspaceID string,
) VisualDiagnoseResult {
	eg := DetectExitGeo(ctx, routerIP, routerPort, creds)
	targetDom := inferDomainFromHintText(in.TargetURLOrDomain, in.ErrorHint)
	combined := strings.ToLower(in.TargetURLOrDomain + " " + in.ErrorHint)

	res := VisualDiagnoseResult{
		OK:              true,
		DiagnosedAt:     time.Now().Format("15:04:05"),
		DiagnosisSource: "local_fallback",
		DiagnosisLabel:  formatDiagnosisSourceLabel("local_fallback"),
		RootCause:       "healthy_route_inspect_app",
		Confidence:      0.82,
		TargetDomain:    targetDom,
		ScreenEvidence:  screenEv,
		HostEvidence:    hostEv,
		RouterEvidence:  "未连接成蹊路由器 P3 视觉排障接口（已使用本机出口与网络体检离线归因）",
		Evidence:        []string{},
		Remediations:    []VisualRemediationButton{},
		Jump: DesktopJumpTarget{
			Tab:     "overview",
			JumpURL: BuildRouterJumpURL(routerBaseURL, DesktopJumpTarget{Tab: "overview"}),
		},
	}

	if eg.Detected {
		res.RouterEvidence = fmt.Sprintf("本机当前实测 AI 出口：%s (%s · %s)",
			firstNonEmptyStr(eg.CountryName, eg.CountryCode), firstNonEmptyStr(eg.IP, "-"), firstNonEmptyStr(eg.IANATZ, "-"))
	}

	switch {
	case hs.HasSystemProxy || hs.HasVpnTun:
		res.RootCause = "local_proxy_or_vpn_conflict"
		res.Explanation = "检测到本机开启了第三方 Windows 系统代理或 VPN/TUN 虚拟网卡，可能抢占成蹊路由器透明分流并导致节点地区混乱。建议关闭本机第三方代理软件或使用成蹊独立身份工作舱。"
		if hs.HasSystemProxy {
			res.Evidence = append(res.Evidence, "Windows 系统代理已启用："+hs.SystemProxy)
		}
		if hs.HasVpnTun {
			res.Evidence = append(res.Evidence, "检测到第三方虚拟网卡："+hs.VpnTunNames)
		}
	case !eg.Detected || strings.EqualFold(eg.CountryCode, "CN") || strings.EqualFold(eg.CountryCode, "HK"):
		res.RootCause = "region_blocked_wrong_egress"
		res.Explanation = fmt.Sprintf("检测到当前出口位于受限地区（%s），访问海外 AI 平台会触发地区不可用或 403 拦截。请配对连接成蹊路由器并将该站点绑定至美/日/英等支持区线路。", firstNonEmptyStr(eg.CountryCode, "未识别海外出口"))
		res.Evidence = append(res.Evidence, "实测出口地区："+firstNonEmptyStr(eg.CountryCode, "未识别"))
	case strings.Contains(combined, "dns") || strings.Contains(combined, "resolved"):
		res.RootCause = "connection_or_dns_failure"
		res.Explanation = "报错特征指向 DNS 解析异常或本地缓存污染，建议先一键清理本机 DNS 缓存。"
		res.Remediations = append(res.Remediations, VisualRemediationButton{
			Kind:  "local_flush_dns",
			Label: "一键清理本机 DNS 缓存",
			Style: "primary",
		})
	case isTimezoneConflictWithExit(hs.WindowsTZ, eg.CountryCode, eg.IANATZ):
		res.RootCause = "host_env_timezone_mismatch"
		res.Explanation = fmt.Sprintf("当前海外出口已就绪（%s · %s），但本机时区仍为 %s，容易触发网页前端指纹校验异常。可免注销启动独立海外身份工作舱或一键同步本机时区。",
			firstNonEmptyStr(eg.CountryName, eg.CountryCode), firstNonEmptyStr(eg.IANATZ, "-"), hs.WindowsTZ)
	default:
		res.Explanation = "本机网络出口与时区环境未发现明显阻断项；建议使用成蹊独立身份工作舱打开目标站点以获得纯净浏览器指纹。"
	}

	if defaultWorkspaceID != "" {
		style := "soft"
		if len(res.Remediations) == 0 {
			style = "primary"
		}
		res.Remediations = append(res.Remediations, VisualRemediationButton{
			Kind:        "launch_workspace",
			Label:       "免注销启动独立海外身份工作舱",
			Style:       style,
			WorkspaceID: defaultWorkspaceID,
		})
	}
	if isTimezoneConflictWithExit(hs.WindowsTZ, eg.CountryCode, eg.IANATZ) {
		res.Remediations = append(res.Remediations, VisualRemediationButton{
			Kind:  "local_env_sync",
			Label: "一键对齐本机时区（海外标准）",
			Style: "warn",
		})
	}
	res.RootCauseLabel = formatRootCauseLabel(res.RootCause)
	return res
}
