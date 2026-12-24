package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	DefaultWorkBuddyOpeningPrompt = "帮我按成蹊 10 分钟极速开箱引导配置我的路由器"
)

type OnboardToolCapability struct {
	Key              string `json:"key"`
	Name             string `json:"name"`
	Installed        bool   `json:"installed"`
	Tier             string `json:"tier"`       // "full_auto" | "manual_mcp" | "unsupported"
	TierLabel        string `json:"tier_label"` // e.g. "全自动托管 · 推荐"
	SupportsLocalMCP bool   `json:"supports_local_mcp"`
	Recommended      bool   `json:"recommended"`
	Configured       bool   `json:"configured"`
}

type OnboardWorkBuddyState struct {
	Installed           bool   `json:"installed"`
	McpConfigured       bool   `json:"mcp_configured"`
	McpApproved         bool   `json:"mcp_approved"`
	RouterMcpConfigured bool   `json:"router_mcp_configured"`
	RouterMcpApproved   bool   `json:"router_mcp_approved"`
	SkillInstalled      bool   `json:"skill_installed"`
	SkillUpToDate       bool   `json:"skill_up_to_date"`
	Ready               bool   `json:"ready"`
	CapabilityTier      string `json:"capability_tier"`
	CapabilityLabel     string `json:"capability_label"`
	McpConfigDisplay    string `json:"mcp_config_display"`
	SkillDisplay        string `json:"skill_display"`
}

type OnboardStatusReport struct {
	OK            bool                    `json:"ok"`
	Paired        bool                    `json:"paired"`
	DetectedCount int                     `json:"detected_count"`
	WorkBuddy     OnboardWorkBuddyState   `json:"workbuddy"`
	Tools         []OnboardToolCapability `json:"tools"`
	OpeningPrompt string                  `json:"opening_prompt"`
}

type OnboardBootstrapHTTPResult struct {
	OK              bool                 `json:"ok"`
	ServerName      string               `json:"server_name"`
	McpAction       string               `json:"mcp_action,omitempty"`
	SkillAction     string               `json:"skill_action,omitempty"`
	RegisteredTools []string             `json:"registered_tools,omitempty"`
	OpeningPrompt   string               `json:"opening_prompt"`
	Message         string               `json:"message,omitempty"`
	Error           string               `json:"error,omitempty"`
	Status          *OnboardStatusReport `json:"status,omitempty"`
}

func BuildOnboardStatusReportWithEnv(env PathsEnv, paired bool) OnboardStatusReport {
	scan := ScanAIToolsWithEnv(env)
	wbInfo := scan.Tools["workbuddy"]

	home := strings.TrimSpace(env.UserProfile)
	wbMcpPath := filepath.Join(home, ".workbuddy", "mcp.json")
	if strings.TrimSpace(wbInfo.ConfigPath) != "" && fileExists(wbInfo.ConfigPath) && !fileExists(wbMcpPath) {
		wbMcpPath = wbInfo.ConfigPath
	}
	wbSkillPath := filepath.Join(home, ".workbuddy", "skills", WorkBuddyOnboardSkillDirName, "SKILL.md")

	mcpConfigured := home != "" && hasMcpConfigured(wbMcpPath, WorkBuddyDesktopMcpServerName)
	mcpApproved := home != "" && HasWorkBuddyMcpApproval(home, WorkBuddyDesktopMcpServerName)
	routerMcpConfigured := wbInfo.CairnMcpConfigured
	routerMcpApproved := home != "" && HasWorkBuddyMcpApproval(home, DefaultServerName)
	skillInstalled := false
	skillUpToDate := false
	if home != "" {
		if raw, err := os.ReadFile(wbSkillPath); err == nil && len(bytes.TrimSpace(raw)) > 0 {
			skillInstalled = true
			skillUpToDate = bytes.Equal(raw, embeddedCairnOnboardSkill)
		}
	}

	wbState := OnboardWorkBuddyState{
		Installed:           wbInfo.Installed,
		McpConfigured:       mcpConfigured,
		McpApproved:         mcpApproved,
		RouterMcpConfigured: routerMcpConfigured,
		RouterMcpApproved:   routerMcpApproved,
		SkillInstalled:      skillInstalled,
		SkillUpToDate:       skillUpToDate,
		Ready:               mcpConfigured && skillInstalled && mcpApproved,
		CapabilityTier:      "full_auto",
		CapabilityLabel:     "全自动托管 · 推荐",
		McpConfigDisplay:    "~/.workbuddy/mcp.json",
		SkillDisplay:        "~/.workbuddy/skills/cairn-onboard/SKILL.md",
	}

	type toolMeta struct {
		key              string
		name             string
		tier             string
		tierLabel        string
		supportsLocalMCP bool
		recommended      bool
	}
	catalog := []toolMeta{
		{key: "workbuddy", name: "WorkBuddy", tier: "full_auto", tierLabel: "全自动托管 · 推荐", supportsLocalMCP: true, recommended: true},
		{key: "cursor", name: "Cursor", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "claude_desktop", name: "Claude Desktop", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "claude_code", name: "Claude Code", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "windsurf", name: "Windsurf", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "trae", name: "Trae", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "vscode", name: "VS Code", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "cherry_studio", name: "Cherry Studio", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "antigravity", name: "Antigravity", tier: "manual_mcp", tierLabel: "配对后可同步 MCP", supportsLocalMCP: true},
		{key: "codex", name: "Codex CLI", tier: "unsupported", tierLabel: "暂不支持本地 MCP 托管", supportsLocalMCP: false},
	}

	tools := make([]OnboardToolCapability, 0, len(catalog))
	detectedCount := 0
	for _, meta := range catalog {
		info := scan.Tools[meta.key]
		if info.Installed {
			detectedCount++
		}
		configured := info.CairnMcpConfigured
		if meta.key == "workbuddy" {
			configured = wbState.Ready
		}
		tools = append(tools, OnboardToolCapability{
			Key:              meta.key,
			Name:             meta.name,
			Installed:        info.Installed,
			Tier:             meta.tier,
			TierLabel:        meta.tierLabel,
			SupportsLocalMCP: meta.supportsLocalMCP,
			Recommended:      meta.recommended,
			Configured:       configured,
		})
	}

	return OnboardStatusReport{
		OK:            true,
		Paired:        paired,
		DetectedCount: detectedCount,
		WorkBuddy:     wbState,
		Tools:         tools,
		OpeningPrompt: DefaultWorkBuddyOpeningPrompt,
	}
}

func isStrictSameOriginHost(rawURL, expectedHost string, strictOrigin bool) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	if u.User != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if strings.TrimSpace(u.Host) == "" {
		return false
	}
	if strictOrigin && (u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
		return false
	}
	return strings.EqualFold(u.Host, expectedHost)
}

// requireOnboardSameOrigin enforces strict loopback + Origin/Referer same-origin protection
// for tokenless local onboarding endpoints so no third-party webpage can probe local AI tools
// or trigger writes to ~/.workbuddy/mcp.json via CSRF / DNS rebinding / form-post.
func (wp *WebPanelServer) requireOnboardSameOrigin(w http.ResponseWriter, r *http.Request, isWrite bool) bool {
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "仅允许本机 127.0.0.1 环回访问开箱引导接口"})
		return false
	}
	host := strings.TrimSpace(r.Host)
	if host == "" || !isLoopbackRemoteAddr(host) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自非本机 Host 的请求"})
		return false
	}
	secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if secFetchSite != "" && secFetchSite != "same-origin" && secFetchSite != "none" {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝跨站请求（Sec-Fetch-Site 校验未通过）"})
		return false
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if strings.EqualFold(origin, "null") || !isStrictSameOriginHost(origin, host, true) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自外部 Origin 的开箱引导请求"})
			return false
		}
	}

	referer := strings.TrimSpace(r.Header.Get("Referer"))
	if referer != "" {
		if !isStrictSameOriginHost(referer, host, false) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自外部 Referer 的开箱引导请求"})
			return false
		}
	}

	if isWrite {
		// Write requests MUST carry a verified same-origin Origin or Referer so cross-site
		// Referrer-Policy: no-referrer or raw form posts cannot trigger ~/.workbuddy writes.
		if origin == "" && referer == "" {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "缺少同源 Origin/Referer 校验头，已拒绝写入本机配置"})
			return false
		}
		// Whitelist application/json so browser CORS preflight is enforced and empty/simple Content-Types are rejected.
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		mediaType := strings.TrimSpace(strings.Split(ct, ";")[0])
		if mediaType != "application/json" {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "不支持的请求内容类型，仅允许同源 application/json 请求"})
			return false
		}
	}
	return true
}

func (wp *WebPanelServer) resolveOnboardEnv() PathsEnv {
	if wp != nil && wp.onboardEnvFn != nil {
		return wp.onboardEnvFn()
	}
	return DefaultPathsEnv()
}

func (wp *WebPanelServer) isAppPaired() bool {
	if wp == nil || wp.app == nil {
		return false
	}
	snap := wp.app.StatusSnapshot()
	if !(snap.Paired || snap.HasCreds) {
		return false
	}
	cached, err := ReadPairingCacheAt(GetPairingCachePath())
	return err == nil && cached != nil && cached.RouterIP != "" && cached.McpToken != ""
}

func (wp *WebPanelServer) handleOnboardStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	rep := BuildOnboardStatusReportWithEnv(wp.resolveOnboardEnv(), wp.isAppPaired())
	writeJSON(w, http.StatusOK, rep)
}

func (wp *WebPanelServer) handleOnboardBootstrapWorkBuddy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}

	env := wp.resolveOnboardEnv()
	exePath := ""
	if wp != nil {
		exePath = wp.onboardExePath
	}

	bootRes, err := BootstrapWorkBuddyOnboardingWithEnv(env, exePath)
	statusRep := BuildOnboardStatusReportWithEnv(env, wp.isAppPaired())
	if err != nil || !bootRes.OK {
		errMsg := bootRes.Error
		if strings.TrimSpace(errMsg) == "" && err != nil {
			errMsg = err.Error()
		}
		writeJSON(w, http.StatusInternalServerError, OnboardBootstrapHTTPResult{
			OK:            false,
			ServerName:    WorkBuddyDesktopMcpServerName,
			McpAction:     bootRes.McpAction,
			SkillAction:   bootRes.SkillAction,
			OpeningPrompt: DefaultWorkBuddyOpeningPrompt,
			Error:         errMsg,
			Status:        &statusRep,
		})
		return
	}

	bootMsg := "WorkBuddy 已配置就绪（cairn-desktop MCP 与开箱 Skill 已同步），复制下方开场指令发送给 WorkBuddy 即可开始 10 分钟极速装机"
	if !statusRep.WorkBuddy.McpApproved {
		bootMsg = "已写入 cairn-desktop MCP 与开箱 Skill！请点「重启/打开 WorkBuddy」→ 左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 cairn-desktop 点信任 → 新开对话"
	}
	writeJSON(w, http.StatusOK, OnboardBootstrapHTTPResult{
		OK:              true,
		ServerName:      bootRes.ServerName,
		McpAction:       bootRes.McpAction,
		SkillAction:     bootRes.SkillAction,
		RegisteredTools: bootRes.RegisteredTools,
		OpeningPrompt:   DefaultWorkBuddyOpeningPrompt,
		Message:         bootMsg,
		Status:          &statusRep,
	})
}

func (wp *WebPanelServer) handleOnboardRelaunchWorkBuddy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	res := RelaunchWorkBuddy()
	status := http.StatusOK
	if !res.OK && res.Action == "error" {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, res)
}

func (wp *WebPanelServer) handleOnboardNotice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	notice, active := ReadActiveOnboardCopilotNoticeAt(GetOnboardCopilotNoticePath(), time.Now())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"active": active,
		"notice": notice,
	})
}

func (wp *WebPanelServer) handleOnboardNoticeDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if err := DismissOnboardCopilotNoticeAt(GetOnboardCopilotNoticePath()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wp *WebPanelServer) handleOnboardProgress(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rep := CollectOnboardProgressLive(ctx, wp.resolveOnboardEnv(), wp.app, defaultOnboardOfflineDeps())
	writeJSON(w, http.StatusOK, rep)
}

func (wp *WebPanelServer) handleOnboardOfflineProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := defaultOnboardOfflineDeps().RunOfflineRouterProbe(ctx, wp.isAppPaired())
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleOnboardOfflineStaticIP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardStaticIPRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, OnboardNICActionResult{OK: false, Action: "set_static_ip", Error: "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, OnboardNICActionResult{OK: false, Action: "set_static_ip", Error: "请求 JSON 格式不正确"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res := defaultOnboardOfflineDeps().SetEthernetStaticIP(ctx, req)
	status := http.StatusOK
	if !res.OK {
		status = http.StatusBadRequest
		if res.NeedsAdminHint || !res.Supported {
			status = http.StatusOK
		}
	}
	writeJSON(w, status, res)
}

func (wp *WebPanelServer) handleOnboardOfflineRestoreDHCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardRestoreDHCPRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, OnboardNICActionResult{OK: false, Action: "restore_dhcp", Error: "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, OnboardNICActionResult{OK: false, Action: "restore_dhcp", Error: "请求 JSON 格式不正确"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	res := defaultOnboardOfflineDeps().RestoreEthernetDHCP(ctx, req)
	status := http.StatusOK
	if !res.OK {
		status = http.StatusBadRequest
		if res.NeedsAdminHint || !res.Supported {
			status = http.StatusOK
		}
	}
	writeJSON(w, status, res)
}

func (wp *WebPanelServer) handleOnboardEnvAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rep := RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(wp.app))
	writeJSON(w, http.StatusOK, rep)
}

func (wp *WebPanelServer) handleOnboardDiagSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := BuildOnboardDiagSummary(ctx, buildOnboardDiagSummaryDeps(wp.app))
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleOnboardEnvAuditClean(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req LocalAIEnvCleanRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, LocalAIEnvCleanResult{OK: false, Error: "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, LocalAIEnvCleanResult{OK: false, Error: "请求 JSON 格式不正确"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	res := CleanLocalAIEnv(ctx, wp.app, req)
	status := http.StatusOK
	if !res.OK && !req.Confirmed {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, res)
}

type OnboardCudyFlashHTTPReq struct {
	Action      string `json:"action"` // "cache_only" | "flash_now"
	Password    string `json:"password"`
	GatewayIP   string `json:"gateway_ip,omitempty"`
	DeviceModel string `json:"device_model,omitempty"`
}

func (wp *WebPanelServer) handleOnboardCudyFlash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardCudyFlashHTTPReq
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	switch action {
	case "", "cache_only":
		if err := CacheCudyStockPassword(req.Password); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"action":  "cache_only",
			"message": "原厂密码已安全暂存在本机内存（零落盘、15 分钟自动失效，绕开对话脱敏）；请回到 WorkBuddy 告诉它“密码已填入电脑助手，请继续刷机”。",
		})
		return
	case "flash_now":
		if len(req.Password) < 8 || len(req.Password) > 64 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Cudy 原厂管理密码长度必须在 8~64 位之间"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		gw := strings.TrimSpace(req.GatewayIP)
		if gw == "" {
			gw = defaultCudyStockGatewayIP
		}
		model := strings.TrimSpace(req.DeviceModel)
		if model == "" {
			model = "cudy_tr3600_v1"
		}
		res := defaultOnboardToolDeps().runFlashCudyStock(ctx, gw, 80, model, "", req.Password, "")
		if res.OK {
			ClearCachedCudyStockPassword()
		}
		status := http.StatusOK
		if !res.OK && res.Status == "error" {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, res)
		return
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "不支持的 action（仅允许 cache_only 或 flash_now）"})
		return
	}
}

// -----------------------------------------------------------------------------
// Built-in Pure-Go TFTP Stock Recovery Wizard Handlers (loopback + same-origin)
// -----------------------------------------------------------------------------

func (wp *WebPanelServer) resetWizardIfNotRunning() {
	if wp == nil {
		return
	}
	wp.wizardEngine().ResetToIdle()
}

func (wp *WebPanelServer) tftpRecoveryEngine() *TFTPRecoveryEngine {
	wp.tftpOnce.Do(func() {
		if wp.tftpRecovery == nil {
			wp.tftpRecovery = NewTFTPRecoveryEngine()
		}
		wp.tftpRecovery.SetOnStockRestored(func() {
			wp.resetWizardIfNotRunning()
		})
	})
	return wp.tftpRecovery
}

func (wp *WebPanelServer) handleOnboardTFTPStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st := wp.tftpRecoveryEngine().Status(ctx)
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardTFTPPrepare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req TFTPRecoveryPrepareRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	st := wp.tftpRecoveryEngine().PrepareFirmware(ctx, req)
	status := http.StatusOK
	if !st.OK {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, st)
}

func (wp *WebPanelServer) handleOnboardTFTPNetPrep(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req TFTPRecoveryNetRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	st := wp.tftpRecoveryEngine().PrepNetwork(ctx, req.AdapterName)
	status := http.StatusOK
	if !st.OK && !st.ManualFallback {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, st)
}

func (wp *WebPanelServer) handleOnboardTFTPStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	wp.resetWizardIfNotRunning()
	st := wp.tftpRecoveryEngine().StartServer(ctx)
	status := http.StatusOK
	if !st.OK {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, st)
}

func (wp *WebPanelServer) handleOnboardTFTPStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	st := wp.tftpRecoveryEngine().StopServer()
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardTFTPNetRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req TFTPRecoveryNetRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	wp.resetWizardIfNotRunning()
	st := wp.tftpRecoveryEngine().RestoreNetwork(ctx, req.AdapterName)
	status := http.StatusOK
	if !st.OK {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, st)
}

func (wp *WebPanelServer) handleOnboardTFTPOneClick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req TFTPRecoveryOneClickRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
	defer cancel()
	wp.resetWizardIfNotRunning()
	st := wp.tftpRecoveryEngine().OneClickStart(ctx, req)
	status := http.StatusOK
	if !st.OK && !st.ManualFallback {
		status = http.StatusBadRequest
	}
	writeJSON(w, status, st)
}
