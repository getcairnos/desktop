package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	FullDiagTimeout        = 3 * time.Second
	RouterExtDeviceEnvPath = "/api/ext/device-env"
	RouterDiagBundlePath   = "/api/diag/bundle?preview=1&format=text"
)

var (
	reDiagCRNDCode   = regexp.MustCompile(`\bCRND-\d{8}-[A-Za-z0-9]{4,16}\b`)
	reDiagPEMKey     = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reDiagBearer     = regexp.MustCompile(`(?i)\b(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	reDiagSKKey      = regexp.MustCompile(`\bsk-(?:ant-|proj-|cairn-|live-|test-)?[A-Za-z0-9_-]{12,}\b`)
	reDiagJWT        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	reDiagWinUser    = regexp.MustCompile(`(?i)([A-Z]:(?:\\|\\\\|/)Users(?:\\|\\\\|/))([^\\/\s"'<>|]+)((?:\\|\\\\|/))`)
	reDiagUnixUser   = regexp.MustCompile(`(/(?:Users|home)/)([^/\s"'<>|]+)(/)`)
	reDiagKVSecret   = regexp.MustCompile(`(?i)("?(?:mcp_token|access_token|refresh_token|api_key|apikey|network_secret|auth_token|token|password|passwd|secret)"?\s*[:=]\s*"?)([^\s"',;}\]]{6,})("?)`)
	reDiagCLISecret  = regexp.MustCompile(`(?i)(--?(?:token|api-key|apikey|password|passwd|secret|network-secret|auth|bearer)(?:=|\s+))([^\s"';]+)`)
	reDiagURLCreds   = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)://[^:/\s@]+:)([^/\s@]+)(@)`)
)

// SanitizeDiagText scrubs secrets, tokens, private keys, JWTs, CLI secret flags, and local
// OS username paths so diagnostic reports can be safely copied or sent to AI without leakage.
func SanitizeDiagText(raw string) string {
	if raw == "" {
		return ""
	}
	s := raw
	s = reDiagPEMKey.ReplaceAllString(s, "<REDACTED_PRIVATE_KEY>")
	s = reDiagJWT.ReplaceAllString(s, "<REDACTED_JWT>")
	s = reDiagBearer.ReplaceAllString(s, "${1}<REDACTED>")
	s = reDiagSKKey.ReplaceAllString(s, "sk-<REDACTED>")
	s = reDiagURLCreds.ReplaceAllString(s, "${1}<REDACTED>${3}")
	s = reDiagCLISecret.ReplaceAllString(s, "${1}<REDACTED>")
	s = reDiagKVSecret.ReplaceAllStringFunc(s, func(match string) string {
		parts := reDiagKVSecret.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		val := strings.TrimSpace(parts[2])
		if val == "<REDACTED>" || strings.EqualFold(val, "true") || strings.EqualFold(val, "false") || strings.EqualFold(val, "null") {
			return match
		}
		return parts[1] + "<REDACTED>" + parts[3]
	})
	s = reDiagWinUser.ReplaceAllStringFunc(s, func(match string) string {
		parts := reDiagWinUser.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		u := strings.ToLower(parts[2])
		if u == "public" || u == "default" || u == "all users" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>" + parts[3]
	})
	s = reDiagUnixUser.ReplaceAllStringFunc(s, func(match string) string {
		parts := reDiagUnixUser.FindStringSubmatch(match)
		if len(parts) < 4 {
			return match
		}
		u := strings.ToLower(parts[2])
		if u == "shared" || u == "<redacted>" {
			return match
		}
		return parts[1] + "<REDACTED>" + parts[3]
	})
	return s
}

// sanitizeDoctorReport scrubs any embedded credentials or sensitive tokens from DoctorReport fields
// before returning it inside FullDiagReport.
func sanitizeDoctorReport(doc DoctorReport) DoctorReport {
	doc.SystemProxy.ProxyServer = SanitizeDiagText(doc.SystemProxy.ProxyServer)
	doc.SystemProxy.AutoConfigURL = SanitizeDiagText(doc.SystemProxy.AutoConfigURL)
	if len(doc.EnvProxy.Variables) > 0 {
		vars := make([]EnvProxyVar, len(doc.EnvProxy.Variables))
		for i, v := range doc.EnvProxy.Variables {
			v.Process = SanitizeDiagText(v.Process)
			v.User = SanitizeDiagText(v.User)
			v.Machine = SanitizeDiagText(v.Machine)
			vars[i] = v
		}
		doc.EnvProxy.Variables = vars
	}
	doc.RouterNetwork.RouterError = SanitizeDiagText(doc.RouterNetwork.RouterError)
	if len(doc.Issues) > 0 {
		issues := make([]string, len(doc.Issues))
		for i, s := range doc.Issues {
			issues[i] = SanitizeDiagText(s)
		}
		doc.Issues = issues
	}
	if len(doc.Recommendations) > 0 {
		recs := make([]string, len(doc.Recommendations))
		for i, s := range doc.Recommendations {
			recs[i] = SanitizeDiagText(s)
		}
		doc.Recommendations = recs
	}
	return doc
}

// ExtractCRNDCode locates the first CRND-YYYYMMDD-XXXXXX diagnostic code in text.
func ExtractCRNDCode(text string) string {
	return reDiagCRNDCode.FindString(text)
}

type FullDiagIssue struct {
	Severity  string `json:"severity"` // "err" | "warn" | "info"
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	FixAction string `json:"fix_action,omitempty"`
}

type FullDiagReport struct {
	OK                bool            `json:"ok"`
	CheckedAt         string          `json:"checked_at"`
	DurationMs        int64           `json:"duration_ms"`
	OverallStatus     string          `json:"overall_status"` // "ok" | "warn" | "err"
	Summary           string          `json:"summary"`
	RouterDiagCode    string          `json:"router_diag_code,omitempty"`
	RouterReachable   bool            `json:"router_reachable"`
	RouterLatencyMs   int64           `json:"router_latency_ms"`
	LANVerified       bool            `json:"lan_verified"`
	LANMismatchReason string          `json:"lan_mismatch_reason,omitempty"`
	RoamingGuardState string          `json:"roaming_guard_state,omitempty"`
	RoamingSplitMode  string          `json:"roaming_split_mode,omitempty"`
	RoamingFailClosed bool            `json:"roaming_fail_closed"`
	RoamingWFPArmed   bool            `json:"roaming_wfp_armed"`
	Role              string          `json:"role,omitempty"`
	CanWrite          bool            `json:"can_write"`
	RouterEnvSummary  string          `json:"router_env_summary,omitempty"`
	RouterBundleOK    bool            `json:"router_bundle_ok"`
	RouterBundleNote  string          `json:"router_bundle_note,omitempty"`
	Issues            []FullDiagIssue `json:"issues"`
	Doctor            DoctorReport    `json:"doctor"`
	ReportText        string          `json:"report_text"`
}

type routerBundleFetchResult struct {
	OK       bool
	DiagCode string
	Text     string
	Note     string
}

type routerDeviceEnvFetchResult struct {
	OK      bool
	Summary string
	Raw     map[string]any
	Note    string
}

func fetchRouterDiagBundle(ctx context.Context, baseURL, token string) routerBundleFetchResult {
	if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(token) == "" {
		return routerBundleFetchResult{Note: "未配对路由器，已跳过路由器诊断摘要"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+RouterDiagBundlePath, nil)
	if err != nil {
		return routerBundleFetchResult{Note: "构造路由器诊断请求失败"}
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Accept", "text/plain, application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	client := newAIDirectHTTPClient(FullDiagTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return routerBundleFetchResult{Note: "路由器诊断接口暂不可达（已优雅降级为纯本机体检）"}
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	raw := strings.TrimSpace(string(stripUTF8BOM(bodyBytes)))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return routerBundleFetchResult{Note: fmt.Sprintf("路由器诊断摘要权限受限 (HTTP %d)，已保留本机体检结论", resp.StatusCode)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return routerBundleFetchResult{Note: fmt.Sprintf("路由器暂未提供诊断摘要接口 (HTTP %d)", resp.StatusCode)}
	}

	// Support both text/plain and JSON wrapped responses.
	textOut := raw
	code := ExtractCRNDCode(raw)
	if strings.HasPrefix(raw, "{") {
		var parsed map[string]any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			inner := nestedPayload(parsed)
			if c := firstString(inner, "diag_code", "code", "id"); c != "" && strings.HasPrefix(strings.ToUpper(c), "CRND-") {
				code = c
			} else if c := firstString(parsed, "diag_code", "code", "id"); c != "" && strings.HasPrefix(strings.ToUpper(c), "CRND-") {
				code = c
			}
			if t := firstString(inner, "text", "report", "summary", "bundle"); t != "" {
				textOut = t
			} else if t := firstString(parsed, "text", "report", "summary", "bundle"); t != "" {
				textOut = t
			}
			if code == "" {
				code = ExtractCRNDCode(textOut)
			}
		}
	}
	if hdrCode := strings.TrimSpace(resp.Header.Get("X-Cairn-Diag-Code")); hdrCode != "" && code == "" {
		code = hdrCode
	}
	return routerBundleFetchResult{
		OK:       true,
		DiagCode: code,
		Text:     SanitizeDiagText(textOut),
	}
}

func fetchRouterDeviceEnv(ctx context.Context, baseURL, token string) routerDeviceEnvFetchResult {
	if strings.TrimSpace(baseURL) == "" || strings.TrimSpace(token) == "" {
		return routerDeviceEnvFetchResult{Note: "未配对路由器"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+RouterExtDeviceEnvPath, nil)
	if err != nil {
		return routerDeviceEnvFetchResult{Note: "构造状态中枢请求失败"}
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	client := newAIDirectHTTPClient(FullDiagTimeout)
	resp, err := client.Do(req)
	if err != nil {
		return routerDeviceEnvFetchResult{Note: "路由器状态中枢暂不可达"}
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return routerDeviceEnvFetchResult{Note: fmt.Sprintf("路由器状态中枢返回 HTTP %d", resp.StatusCode)}
	}
	var parsed map[string]any
	if err := json.Unmarshal(stripUTF8BOM(bodyBytes), &parsed); err != nil {
		return routerDeviceEnvFetchResult{Note: "路由器状态中枢响应格式异常"}
	}
	inner := nestedPayload(parsed)
	parts := make([]string, 0, 4)
	if slot := firstString(inner, "slot_name", "exit_slot", "policy_group"); slot != "" {
		parts = append(parts, "绑定出口槽位: "+slot)
	}
	if region := firstString(inner, "exit_region", "region", "country"); region != "" {
		parts = append(parts, "出口区域: "+region)
	}
	if state := firstString(inner, "health", "status", "exit_status"); state != "" {
		parts = append(parts, "链路状态: "+state)
	}
	summary := strings.Join(parts, " · ")
	if summary == "" {
		summary = "已同步路由器状态中枢"
	}
	return routerDeviceEnvFetchResult{
		OK:      true,
		Summary: SanitizeDiagText(summary),
		Raw:     inner,
	}
}

// BuildFullDiagReport runs a fast (<= 3s) full-chain diagnostic combining:
//  1. Local multi-NIC / default gateway / 5-class OS conflict check (RunNetworkDoctor)
//  2. Three-factor LAN fingerprint status (zero redundant public IP probe on LAN per ADR-012)
//  3. Router state hub (/api/ext/device-env) + Router diagnostic bundle (/api/diag/bundle?preview=1&format=text)
//  4. Mandatory SanitizeDiagText scrubbing across all output text.
func (a *AppController) BuildFullDiagReport(ctx context.Context) FullDiagReport {
	start := time.Now()
	dctx, cancel := context.WithTimeout(ctx, FullDiagTimeout)
	defer cancel()

	snap := a.StatusSnapshot()
	routerIP := snap.RouterIP
	routerPort := snap.RouterPort

	var baseURL, token string
	if u, creds, err := a.resolveRouterEndpointForAI(); err == nil {
		baseURL = u
		token = creds.McpToken
	}

	var (
		wg        sync.WaitGroup
		doc       DoctorReport
		envRes    routerDeviceEnvFetchResult
		bundleRes routerBundleFetchResult
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		doc = RunNetworkDoctor(dctx, routerIP, routerPort)
	}()

	if baseURL != "" && token != "" {
		wg.Add(2)
		go func() {
			defer wg.Done()
			envRes = fetchRouterDeviceEnv(dctx, baseURL, token)
		}()
		go func() {
			defer wg.Done()
			bundleRes = fetchRouterDiagBundle(dctx, baseURL, token)
		}()
	} else {
		envRes.Note = "未配对路由器，已跳过路由器状态中枢查询"
		bundleRes.Note = "未配对路由器，已跳过路由器诊断摘要"
	}

	wg.Wait()

	issues := make([]FullDiagIssue, 0, 8)
	hasErr := false
	hasWarn := false

	if !doc.RouterNetwork.RouterReachable {
		hasErr = true
		issues = append(issues, FullDiagIssue{
			Severity: "err",
			Title:    "无法连通路由器",
			Detail:   SanitizeDiagText(fmt.Sprintf("目标 %s 探测失败：%s", doc.RouterNetwork.TargetRouterIP, doc.RouterNetwork.RouterError)),
		})
	}
	if doc.RouterNetwork.RouterReachable && !doc.RouterNetwork.GatewayPointsToRouter {
		hasWarn = true
		issues = append(issues, FullDiagIssue{
			Severity: "warn",
			Title:    "默认网关未指向路由器",
			Detail:   fmt.Sprintf("当前默认网关：%s（目标路由器：%s）", strings.Join(doc.RouterNetwork.DefaultGateways, ", "), doc.RouterNetwork.TargetRouterIP),
		})
	}
	if doc.RouterNetwork.RouterReachable && !doc.RouterNetwork.DNSPointsToRouter {
		hasWarn = true
		issues = append(issues, FullDiagIssue{
			Severity:  "warn",
			Title:     "本机 DNS 未指向路由器",
			Detail:    fmt.Sprintf("当前 DNS：%s（可能导致域名分流失效或 DNS 旁路）", strings.Join(doc.RouterNetwork.DNSServers, ", ")),
			FixAction: "flush_dns",
		})
	}
	if doc.SystemProxy.HasConflict {
		hasWarn = true
		detail := "系统代理已开启"
		if doc.SystemProxy.ProxyServer != "" {
			detail += " (" + doc.SystemProxy.ProxyServer + ")"
		}
		if doc.SystemProxy.AutoConfigURL != "" {
			detail += " PAC: " + doc.SystemProxy.AutoConfigURL
		}
		issues = append(issues, FullDiagIssue{
			Severity:  "warn",
			Title:     "Windows 系统代理冲突",
			Detail:    SanitizeDiagText(detail),
			FixAction: "repair_proxy",
		})
	}
	if doc.EnvProxy.HasConflict {
		hasWarn = true
		names := make([]string, 0, len(doc.EnvProxy.Variables))
		for _, v := range doc.EnvProxy.Variables {
			if v.Name != "NO_PROXY" {
				names = append(names, v.Name)
			}
		}
		issues = append(issues, FullDiagIssue{
			Severity:  "warn",
			Title:     "终端环境变量代理冲突",
			Detail:    fmt.Sprintf("检测到残留变量：%s（CLI 工具可能绕过路由器直连）", strings.Join(names, ", ")),
			FixAction: "repair_env_proxy",
		})
	}
	if doc.VpnTun.HasConflict {
		adNames := make([]string, 0, len(doc.VpnTun.VpnTunAdapters))
		for _, ad := range doc.VpnTun.VpnTunAdapters {
			if !ad.HijacksPublicRoute && ad.RouteScope == RouteScopePrivateOnly {
				continue
			}
			adNames = append(adNames, ad.Name)
		}
		if len(adNames) > 0 {
			hasWarn = true
			issues = append(issues, FullDiagIssue{
				Severity:  "warn",
				Title:     "检测到第三方 VPN / TUN 虚拟网卡",
				Detail:    SanitizeDiagText(fmt.Sprintf("活跃冲突网卡：%s（容易与路由器分流和固定出口冲突）", strings.Join(adNames, ", "))),
				FixAction: "open_net_panel",
			})
		}
	}
	if doc.HostsFile.HasAIOverride {
		hasWarn = true
		domains := make([]string, 0, len(doc.HostsFile.AIDomainOverrides))
		for _, h := range doc.HostsFile.AIDomainOverrides {
			domains = append(domains, h.Domain)
		}
		issues = append(issues, FullDiagIssue{
			Severity: "warn",
			Title:    "hosts 文件包含 AI 域名手工覆写",
			Detail:   SanitizeDiagText(fmt.Sprintf("涉及域名：%s", strings.Join(domains, ", "))),
		})
	}
	if snap.Paired && !snap.LANVerified && strings.TrimSpace(snap.LANMismatchReason) != "" {
		hasWarn = true
		issues = append(issues, FullDiagIssue{
			Severity: "warn",
			Title:    "内网指纹未通过校验",
			Detail:   SanitizeDiagText(snap.LANMismatchReason),
		})
	}
	guardSnap := a.GetRoamingGuardStatus()
	if guardSnap.GuardState == GuardStateRoamingFailClosed {
		hasWarn = true
		detail := guardSnap.AlertBanner
		if strings.TrimSpace(detail) == "" {
			detail = "当前处于出差漫游 Fail-Closed 熔断保护态，已阻断高风控 AI 客户端直连泄露，等待安全通道恢复。"
		}
		issues = append(issues, FullDiagIssue{
			Severity: "warn",
			Title:    "出差漫游已触发 Fail-Closed 熔断保护",
			Detail:   SanitizeDiagText(detail),
		})
	}

	overall := "ok"
	summary := "全链路体检通过：本机网络、DNS、代理与路由器链路均正常，未发现冲突。"
	if hasErr {
		overall = "err"
		summary = fmt.Sprintf("发现 %d 项异常（包含路由器连通故障），请优先检查网关与网线/Wi-Fi 连接。", len(issues))
	} else if hasWarn {
		overall = "warn"
		titles := make([]string, 0, len(issues))
		for _, it := range issues {
			titles = append(titles, it.Title)
		}
		summary = fmt.Sprintf("发现 %d 项潜在冲突：%s。", len(issues), strings.Join(titles, "、"))
	}

	// Build unified plain-text sanitized diagnostic report
	var sb strings.Builder
	sb.WriteString("=== AI 电脑助手 · 全链路脱敏诊断报告 ===\n")
	sb.WriteString(fmt.Sprintf("体检时间: %s\n", time.Now().Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf("助手版本: %s | 角色权限: %s (can_write=%v)\n", snap.VersionDisplay, snap.Role, snap.CanWrite))
	if bundleRes.DiagCode != "" {
		sb.WriteString(fmt.Sprintf("路由器诊断码: %s\n", bundleRes.DiagCode))
	}
	sb.WriteString(fmt.Sprintf("综合结论: [%s] %s\n\n", strings.ToUpper(overall), summary))

	sb.WriteString("--- 1. 本机网络与 5 类 OS 冲突 ---\n")
	sb.WriteString(fmt.Sprintf("目标路由器: %s (可达=%v, 延迟=%dms)\n", doc.RouterNetwork.TargetRouterIP, doc.RouterNetwork.RouterReachable, doc.RouterNetwork.RouterLatencyMs))
	sb.WriteString(fmt.Sprintf("默认网关: %s (指向路由器=%v)\n", strings.Join(doc.RouterNetwork.DefaultGateways, ", "), doc.RouterNetwork.GatewayPointsToRouter))
	sb.WriteString(fmt.Sprintf("本机 DNS: %s (指向路由器=%v)\n", strings.Join(doc.RouterNetwork.DNSServers, ", "), doc.RouterNetwork.DNSPointsToRouter))
	sb.WriteString(fmt.Sprintf("系统代理冲突: %v | 环境变量代理冲突: %v | VPN/TUN冲突: %v | hosts覆写: %v\n",
		doc.SystemProxy.HasConflict, doc.EnvProxy.HasConflict, doc.VpnTun.HasConflict, doc.HostsFile.HasAIOverride))
	sb.WriteString(fmt.Sprintf("三因子内网指纹: 已校验=%v", snap.LANVerified))
	if snap.LANMismatchReason != "" {
		sb.WriteString(" (" + snap.LANMismatchReason + ")")
	}
	sb.WriteString("\n")
	sb.WriteString(fmt.Sprintf("出差漫游守卫: 状态=%s | 分流模式=%s | Fail-Closed=%v | WFP防抢跑=%v\n\n",
		guardSnap.GuardState, guardSnap.SplitMode, guardSnap.FailClosedEnabled, guardSnap.WFPStatus.Armed))

	if len(issues) > 0 {
		sb.WriteString("--- 2. 检出问题清单 ---\n")
		for i, it := range issues {
			sb.WriteString(fmt.Sprintf("%d. [%s] %s: %s\n", i+1, strings.ToUpper(it.Severity), it.Title, it.Detail))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("--- 3. 路由器状态中枢与诊断摘要 ---\n")
	if envRes.OK {
		sb.WriteString("状态中枢: " + envRes.Summary + "\n")
	} else if envRes.Note != "" {
		sb.WriteString("状态中枢: " + envRes.Note + "\n")
	}
	if bundleRes.OK && bundleRes.Text != "" {
		sb.WriteString("路由器脱敏摘要:\n")
		bundleText := bundleRes.Text
		if len(bundleText) > 4000 {
			bundleText = bundleText[:4000] + "\n...(已截断)"
		}
		sb.WriteString(bundleText + "\n")
	} else if bundleRes.Note != "" {
		sb.WriteString("路由器摘要: " + bundleRes.Note + "\n")
	}

	reportText := SanitizeDiagText(sb.String())
	cleanDoc := sanitizeDoctorReport(doc)

	return FullDiagReport{
		OK:                true,
		CheckedAt:         time.Now().Format(time.RFC3339),
		DurationMs:        time.Since(start).Milliseconds(),
		OverallStatus:     overall,
		Summary:           SanitizeDiagText(summary),
		RouterDiagCode:    bundleRes.DiagCode,
		RouterReachable:   cleanDoc.RouterNetwork.RouterReachable,
		RouterLatencyMs:   cleanDoc.RouterNetwork.RouterLatencyMs,
		LANVerified:       snap.LANVerified,
		LANMismatchReason: SanitizeDiagText(snap.LANMismatchReason),
		RoamingGuardState: guardSnap.GuardState,
		RoamingSplitMode:  guardSnap.SplitMode,
		RoamingFailClosed: guardSnap.FailClosedEnabled && guardSnap.GuardState == GuardStateRoamingFailClosed,
		RoamingWFPArmed:   guardSnap.WFPStatus.Armed,
		Role:              snap.Role,
		CanWrite:          snap.CanWrite,
		RouterEnvSummary:  envRes.Summary,
		RouterBundleOK:    bundleRes.OK,
		RouterBundleNote:  bundleRes.Note,
		Issues:            issues,
		Doctor:            cleanDoc,
		ReportText:        reportText,
	}
}

func (wp *WebPanelServer) handleDiagFullReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	report := wp.app.BuildFullDiagReport(r.Context())
	writeJSON(w, http.StatusOK, report)
}
