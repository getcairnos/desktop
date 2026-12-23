package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

type ToolExecResult struct {
	OK                 bool                   `json:"ok"`
	Status             string                 `json:"status,omitempty"`
	Result             any                    `json:"result"`
	Error              string                 `json:"error"`
	ApprovalID         string                 `json:"approval_id,omitempty"`
	ApprovalTimeoutSec int                    `json:"approval_timeout_sec,omitempty"`
	RiskLevel          string                 `json:"risk_level,omitempty"`
	Summary            string                 `json:"summary,omitempty"`
	ActionPreview      string                 `json:"action_preview,omitempty"`
	WhiteBoxReceipt    *WhiteBoxActionReceipt `json:"whitebox_receipt,omitempty"`
}

type pendingBusApprovalEntry struct {
	InvocationID string
	ResultURL    string
	Token        string
	Client       *RouterClient
	ExpiresAt    time.Time
}

func GetToolBusDefinitions() []ToolDefinition {
	emptySchema := map[string]any{
		"type":       "object",
		"properties": map[string]any{},
		"required":   []string{},
	}
	return []ToolDefinition{
		{
			Name:        "check_network_env",
			Description: "执行本机完整只读网络环境体检（系统代理、环境变量代理、VPN/TUN 冲突、hosts、默认网关与 DNS 及路由器连通性）",
			InputSchema: emptySchema,
		},
		{
			Name:        "flush_dns",
			Description: "执行 ipconfig /flushdns 清理 Windows 本机 DNS 缓存",
			InputSchema: emptySchema,
		},
		{
			Name:        "scan_ai_tools",
			Description: "扫描本机已安装的 AI 开发工具（Antigravity / Claude Code / Claude Desktop / Cursor / VSCode / Codex）及 MCP/网关配置状态",
			InputSchema: emptySchema,
		},
		{
			Name:        "check_proxy_conflict",
			Description: "快速检查 Windows 系统代理残留、环境变量代理与第三方 VPN/TUN 虚拟网卡冲突并返回修复建议",
			InputSchema: emptySchema,
		},
		{
			Name:        "get_env_status",
			Description: "只读查询本机 Windows 时区、区域格式（Culture）、GeoID、系统显示语言（当前会话 vs 注销后生效）、已安装语言包、当前 AI 出口地区推荐时区及一致性状态",
			InputSchema: emptySchema,
		},
		{
			Name:        "sync_env_mode",
			Description: "一键对齐本机环境（domestic=国内办公 / overseas_standard=海外标准·保中文 / overseas_deep=海外深度·同步时区与系统语言）；绝不修改输入法、绝不切换 Wi-Fi 或路由",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode": map[string]any{
						"type":        "string",
						"enum":        []string{"domestic", "overseas_standard", "overseas_deep"},
						"description": "目标环境模式，默认 overseas_standard",
					},
					"target_region": map[string]any{
						"type":        "string",
						"enum":        []string{"auto", "US-Central", "US-West", "US-East", "GB", "JP", "SG"},
						"description": "可选目标地区覆盖，默认读取已保存配置（auto 自动跟随 AI 出口）",
					},
				},
				"required": []string{},
			},
		},
		{
			Name:        "mcp_manage",
			Description: "管理本机 AI 软件接入与 MCP 注入（action=overview/sync_all/inject/remove/client_apply）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":     map[string]any{"type": "string", "enum": []string{"overview", "sync_all", "inject", "remove", "client_apply"}},
					"client_key": map[string]any{"type": "string"},
					"payload":    map[string]any{"type": "object"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "compute_manage",
			Description: "查询或启停本机 AI 算力共享与本地算力网关（action=status/config/selftest）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":           map[string]any{"type": "string", "enum": []string{"status", "config", "selftest"}},
					"rescan":           map[string]any{"type": "boolean"},
					"authorized":       map[string]any{"type": "boolean"},
					"preferred_engine": map[string]any{"type": "string"},
					"gateway_enabled":  map[string]any{"type": "boolean"},
					"keep_awake":       map[string]any{"type": "boolean"},
					"engine":           map[string]any{"type": "string"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "workspace_manage",
			Description: "管理并启动本机多国独立身份浏览器工作舱（action=status/save/delete/launch）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"status", "save", "delete", "launch"}},
					"refresh": map[string]any{"type": "boolean"},
					"id":      map[string]any{"type": "string"},
					"profile": map[string]any{"type": "object"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "preflight_manage",
			Description: "管理本机客户端启动前环境安检开关并执行安检（action=status/config/check/dismiss）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"status", "config", "check", "dismiss"}},
					"enabled": map[string]any{"type": "boolean"},
					"app":     map[string]any{"type": "string"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "purity_manage",
			Description: "触发本机线路纯净度拨测或调整静默巡检开关（action=status/run/config）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":              map[string]any{"type": "string", "enum": []string{"status", "run", "config"}},
					"auto_patrol_enabled": map[string]any{"type": "boolean"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "process_telemetry_manage",
			Description: "查询或启停本机活跃进程静默上报（action=status/config）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"status", "config"}},
					"refresh": map[string]any{"type": "boolean"},
					"enabled": map[string]any{"type": "boolean"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "desktop_fs_table",
			Description: "在已授权本机工作区内安全浏览、检索、读写文本/CSV/JSON、汇总表格、导出标准 .xlsx 或审批删除文件（受安全护栏、自动快照与端侧脱敏盾保护）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":              map[string]any{"type": "string", "enum": []string{"list_dir", "search_files", "read_file", "summarize_table", "write_file", "export_xlsx", "delete_file"}},
					"dry_run":             map[string]any{"type": "boolean"},
					"path":                map[string]any{"type": "string"},
					"query":               map[string]any{"type": "string"},
					"content":             map[string]any{"type": "string"},
					"recursive":           map[string]any{"type": "boolean"},
					"max_depth":           map[string]any{"type": "integer"},
					"limit":               map[string]any{"type": "integer"},
					"overwrite_important": map[string]any{"type": "boolean"},
					"sheet_name":          map[string]any{"type": "string"},
					"headers":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"rows":                map[string]any{"type": "array"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "desktop_tool_exec",
			Description: "在已授权本机工作区内基于白名单与参数数组无黑框执行开发命令（高危子命令自动挂起红档人工审批）",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"run"}},
					"dry_run":     map[string]any{"type": "boolean"},
					"command":     map[string]any{"type": "string"},
					"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"cwd":         map[string]any{"type": "string"},
					"timeout_sec": map[string]any{"type": "integer"},
				},
				"required": []string{"command", "cwd"},
			},
		},
		{
			Name:        "desktop_synergy",
			Description: "本机桌面协同原语：读写剪贴板（写入自动快照可撤回）、发托盘气泡通知、安全打开授权工作区文件或目录",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"clipboard_read", "clipboard_write", "notify_tray", "open_workspace_item"}},
					"dry_run": map[string]any{"type": "boolean"},
					"text":    map[string]any{"type": "string"},
					"title":   map[string]any{"type": "string"},
					"message": map[string]any{"type": "string"},
					"path":    map[string]any{"type": "string"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "desktop_recipe_run",
			Description: "校验并执行 cairn.desktop.skill/v1 声明式 JSON 配方，支持 Dry-Run 试跑预览与逐档安全护栏",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"run"}},
					"dry_run": map[string]any{"type": "boolean"},
					"recipe":  map[string]any{"type": "object"},
				},
				"required": []string{"recipe"},
			},
		},
	}
}

func DispatchBusTool(ctx context.Context, toolName string, args map[string]any, routerIP string, routerPort int) ToolExecResult {
	switch strings.TrimSpace(toolName) {
	case "check_network_env":
		return ToolExecResult{
			OK:     true,
			Result: RunNetworkDoctor(ctx, routerIP, routerPort),
		}
	case "flush_dns":
		res := FlushDNS(ctx)
		errMsg := ""
		if !res.OK {
			errMsg = fmt.Sprintf("ipconfig /flushdns failed (exit=%d)", res.ExitCode)
		}
		return ToolExecResult{
			OK:     res.OK,
			Result: res,
			Error:  errMsg,
		}
	case "scan_ai_tools":
		return ToolExecResult{
			OK:     true,
			Result: ScanAITools(),
		}
	case "check_proxy_conflict":
		return ToolExecResult{
			OK:     true,
			Result: RunProxyConflictCheck(),
		}
	case "get_env_status":
		cached, _ := ReadPairingCacheAt(GetPairingCachePath())
		settings := ReadHelperSettingsAt(GetHelperSettingsPath())
		return ToolExecResult{
			OK:     true,
			Result: GetEnvSyncStatusWithOptions(ctx, routerIP, routerPort, cached, settings.TargetRegion, true),
		}
	case "sync_env_mode":
		modeRaw := ""
		regionRaw := ""
		if args != nil {
			if s, ok := args["mode"].(string); ok {
				modeRaw = s
			}
			if r, ok := args["target_region"].(string); ok {
				regionRaw = r
			}
		}
		mode, err := ParseEnvSyncMode(modeRaw)
		if err != nil {
			return ToolExecResult{
				OK:     false,
				Result: map[string]any{},
				Error:  err.Error(),
			}
		}
		settingsPath := GetHelperSettingsPath()
		useRegion := ReadHelperSettingsAt(settingsPath).TargetRegion
		if strings.TrimSpace(regionRaw) != "" {
			normRegion, regErr := NormalizeTargetRegion(regionRaw)
			if regErr != nil {
				return ToolExecResult{
					OK:     false,
					Result: map[string]any{},
					Error:  regErr.Error(),
				}
			}
			useRegion = normRegion
			_ = SaveHelperSettingsAt(settingsPath, HelperSettings{TargetRegion: normRegion})
		}
		cached, _ := ReadPairingCacheAt(GetPairingCachePath())
		res := ApplyEnvSyncModeWithOptions(ctx, mode, useRegion, routerIP, routerPort, cached, true)
		return ToolExecResult{
			OK:     res.OK,
			Result: res,
			Error:  res.Error,
		}
	default:
		return ToolExecResult{
			OK:     false,
			Result: map[string]any{},
			Error:  fmt.Sprintf("unsupported tool: %s", toolName),
		}
	}
}

type BusState string

const (
	BusStateDisconnected BusState = "disconnected"
	BusStateConnecting   BusState = "connecting"
	BusStateConnected    BusState = "connected"
	BusStateAuthExpired  BusState = "auth_expired"
)

type BusInvocation struct {
	InvocationID string         `json:"invocation_id"`
	Tool         string         `json:"tool"`
	Args         map[string]any `json:"args"`
}

type ToolBusSentinel struct {
	mu               sync.Mutex
	cancel           context.CancelFunc
	done             chan struct{}
	reconnectCh      chan struct{}
	reqCancel        context.CancelFunc
	activeClient     *RouterClient
	reconnectPending bool
	pendingApprovals map[string]pendingBusApprovalEntry
	clientID         string
	clientName       string
	pollTimeout      int
	dispatcher       func(ctx context.Context, toolName string, args map[string]any, routerIP string, routerPort int) ToolExecResult
	busBaseResolver  func() string
	onState          func(state BusState, detail string)
	onInvocation     func(toolName string, ok bool)
}

func NewToolBusSentinel(clientID, clientName string, onState func(BusState, string), onInvocation func(string, bool)) *ToolBusSentinel {
	if strings.TrimSpace(clientID) == "" {
		clientID = DefaultClientID()
	}
	if strings.TrimSpace(clientName) == "" {
		clientName = HostDisplayName()
	}
	return &ToolBusSentinel{
		reconnectCh:  make(chan struct{}, 1),
		clientID:     clientID,
		clientName:   clientName,
		pollTimeout:  DefaultPollSec,
		dispatcher:   DispatchBusTool,
		onState:      onState,
		onInvocation: onInvocation,
	}
}

// SetBusBaseResolver sets an optional dynamic resolver that returns an alternate
// bus base URL (e.g. "http://127.0.0.1:18080/api/ai-butler/bus") when a roaming
// tunnel is active so ToolBus heartbeats do not stall on an unreachable LAN IP.
func (s *ToolBusSentinel) SetBusBaseResolver(fn func() string) {
	s.mu.Lock()
	s.busBaseResolver = fn
	s.mu.Unlock()
}

// SetDispatcher overrides the default stateless tool dispatcher so AppController
// can handle stateful local host-helper tools (MCP, compute, workspaces, preflight, purity).
func (s *ToolBusSentinel) SetDispatcher(fn func(ctx context.Context, toolName string, args map[string]any, routerIP string, routerPort int) ToolExecResult) {
	s.mu.Lock()
	if fn != nil {
		s.dispatcher = fn
	} else {
		s.dispatcher = DispatchBusTool
	}
	s.mu.Unlock()
}

// TriggerReconnect immediately aborts any in-flight register/poll HTTP request,
// drops idle transport connections, and wakes runLoop out of any retry backoff so
// it reconnects immediately via the newly active LAN or roaming tunnel route.
func (s *ToolBusSentinel) TriggerReconnect() {
	s.mu.Lock()
	ch := s.reconnectCh
	reqCancel := s.reqCancel
	rc := s.activeClient
	s.reconnectPending = true
	s.mu.Unlock()

	if reqCancel != nil {
		reqCancel()
	}
	if rc != nil && rc.HTTP != nil {
		rc.HTTP.CloseIdleConnections()
	}
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *ToolBusSentinel) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	done := s.done
	s.cancel = nil
	s.done = nil
	s.pendingApprovals = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *ToolBusSentinel) Start(creds PairingCache, clientOverride *RouterClient) {
	s.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	s.mu.Lock()
	s.cancel = cancel
	s.done = done
	s.mu.Unlock()

	go func() {
		defer close(done)
		s.runLoop(ctx, creds, clientOverride)
	}()
}

func (s *ToolBusSentinel) emitState(st BusState, detail string) {
	if s.onState != nil {
		s.onState(st, detail)
	}
}

func (s *ToolBusSentinel) runLoop(ctx context.Context, creds PairingCache, clientOverride *RouterClient) {
	rc := clientOverride
	if rc == nil {
		rc = NewRouterClientForCreds(creds)
	}
	s.mu.Lock()
	s.activeClient = rc
	s.reconnectPending = false
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.activeClient == rc {
			s.activeClient = nil
		}
		s.reqCancel = nil
		s.reconnectPending = false
		s.mu.Unlock()
	}()

	token := strings.TrimSpace(creds.McpToken)

	doAttemptJSON := func(method, targetURL string, body any, timeout time.Duration) (map[string]any, string, int, error, bool) {
		reqCtx, reqCancel := context.WithCancel(ctx)
		s.mu.Lock()
		s.reqCancel = reqCancel
		s.reconnectPending = false
		s.mu.Unlock()

		parsed, raw, status, err := rc.doJSON(reqCtx, method, targetURL, token, body, timeout)

		s.mu.Lock()
		s.reqCancel = nil
		aborted := s.reconnectPending || (reqCtx.Err() != nil && ctx.Err() == nil)
		s.reconnectPending = false
		s.mu.Unlock()
		reqCancel()
		return parsed, raw, status, err, aborted
	}
	drainReconnectCh := func() {
		select {
		case <-s.reconnectCh:
		default:
		}
	}
	defaultBusBase := strings.TrimRight(creds.BusURL, "/")
	if defaultBusBase == "" {
		defaultBusBase = rc.baseURL() + "/api/ai-butler/bus"
	}
	resolveBusBase := func() string {
		if clientOverride == nil {
			s.mu.Lock()
			resolver := s.busBaseResolver
			s.mu.Unlock()
			if resolver != nil {
				if ovr := strings.TrimRight(strings.TrimSpace(resolver()), "/"); ovr != "" {
					return ovr
				}
			}
		}
		return defaultBusBase
	}
	pollSec := s.pollTimeout
	if pollSec <= 0 {
		pollSec = DefaultPollSec
	}

	registerPayload := map[string]any{
		"client_id":   s.clientID,
		"client_type": "host",
		"client_name": s.clientName,
		"version":     AppVersion,
		"tools":       GetToolBusDefinitions(),
	}

	backoff := 2 * time.Second
	const maxBackoff = 30 * time.Second
	registered := false
	activeBusBase := ""
	bypassTunnelOnAuthErr := false

	s.emitState(BusStateConnecting, "正在连接路由器协同总线...")

	for {
		if ctx.Err() != nil {
			return
		}

		busBase := defaultBusBase
		if !bypassTunnelOnAuthErr {
			busBase = resolveBusBase()
		}
		usingTunnelOverride := !strings.EqualFold(busBase, defaultBusBase)
		if busBase != activeBusBase {
			activeBusBase = busBase
			registered = false
		}
		registerURL := busBase + "/register"
		pollURL := fmt.Sprintf("%s/poll?client_id=%s&timeout=%d", busBase, url.QueryEscape(s.clientID), pollSec)
		resultURL := busBase + "/result"

		if !registered {
			_, _, _, err, aborted := doAttemptJSON(http.MethodPost, registerURL, registerPayload, 10*time.Second)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if aborted {
					backoff = 2 * time.Second
					bypassTunnelOnAuthErr = false
					drainReconnectCh()
					continue
				}
				if IsHTTPStatus(err, http.StatusUnauthorized) {
					if usingTunnelOverride {
						// Tunnel override may point to a different router; fall back to direct LAN URL before declaring auth_expired.
						bypassTunnelOnAuthErr = true
						registered = false
						activeBusBase = ""
						backoff = 2 * time.Second
						continue
					}
					s.emitState(BusStateAuthExpired, "路由器凭证已失效（HTTP 401），请点击「一键连接路由器」重新配对")
					return
				}
				s.emitState(BusStateDisconnected, fmt.Sprintf("连接路由器失败（%s），%ds 后重试", err.Error(), int(backoff.Seconds())))
				ok, woken := sleepCtxOrWake(ctx, backoff, s.reconnectCh)
				if !ok {
					return
				}
				if woken {
					backoff = 2 * time.Second
					bypassTunnelOnAuthErr = false
				} else {
					backoff = minDuration(backoff*2, maxBackoff)
				}
				continue
			}

			registered = true
			backoff = 2 * time.Second
			s.emitState(BusStateConnected, fmt.Sprintf("已连接路由器 (%s)", creds.RouterIP))
		}

		parsed, raw, _, err, aborted := doAttemptJSON(http.MethodGet, pollURL, nil, time.Duration(pollSec+10)*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			registered = false
			if aborted {
				backoff = 2 * time.Second
				bypassTunnelOnAuthErr = false
				drainReconnectCh()
				continue
			}
			if IsHTTPStatus(err, http.StatusUnauthorized) {
				if usingTunnelOverride {
					// Tunnel override may point to a different router; fall back to direct LAN URL before declaring auth_expired.
					bypassTunnelOnAuthErr = true
					activeBusBase = ""
					backoff = 2 * time.Second
					continue
				}
				s.emitState(BusStateAuthExpired, "路由器凭证已失效（HTTP 401），请点击「一键连接路由器」重新配对")
				return
			}
			if IsHTTPStatus(err, http.StatusNotFound) {
				s.emitState(BusStateConnecting, "路由器会话已刷新，正在自动重连...")
				if ok, _ := sleepCtxOrWake(ctx, 2*time.Second, s.reconnectCh); !ok {
					return
				}
				continue
			}
			s.emitState(BusStateDisconnected, fmt.Sprintf("与路由器连接波动（%s），%ds 后重连", err.Error(), int(backoff.Seconds())))
			ok, woken := sleepCtxOrWake(ctx, backoff, s.reconnectCh)
			if !ok {
				return
			}
			if woken {
				backoff = 2 * time.Second
			} else {
				backoff = minDuration(backoff*2, maxBackoff)
			}
			continue
		}

		backoff = 2 * time.Second
		if parsed == nil {
			continue
		}

		if okVal, exists := parsed["ok"]; exists {
			if b, isBool := okVal.(bool); isBool && !b {
				registered = false
				s.emitState(BusStateConnecting, "路由器返回会话重置，正在重新注册...")
				if ok, _ := sleepCtxOrWake(ctx, 2*time.Second, s.reconnectCh); !ok {
					return
				}
				continue
			}
		}

		invs := parseBusInvocations(raw)
		for _, inv := range invs {
			if inv.InvocationID == "" && inv.Tool == "" {
				continue
			}
			execRes := s.dispatcher(ctx, inv.Tool, inv.Args, creds.RouterIP, creds.RouterPort)
			if s.onInvocation != nil {
				s.onInvocation(inv.Tool, execRes.OK)
			}

			isPendingApproval := strings.EqualFold(strings.TrimSpace(execRes.Status), "pending_approval") && strings.TrimSpace(execRes.ApprovalID) != ""
			approvalID := strings.TrimSpace(execRes.ApprovalID)
			if isPendingApproval {
				timeoutSec := execRes.ApprovalTimeoutSec
				if timeoutSec <= 0 {
					timeoutSec = 300
				}
				now := time.Now()
				s.mu.Lock()
				if s.pendingApprovals == nil {
					s.pendingApprovals = make(map[string]pendingBusApprovalEntry)
				}
				for k, v := range s.pendingApprovals {
					if !v.ExpiresAt.IsZero() && now.After(v.ExpiresAt) {
						delete(s.pendingApprovals, k)
					}
				}
				s.pendingApprovals[approvalID] = pendingBusApprovalEntry{
					InvocationID: inv.InvocationID,
					ResultURL:    resultURL,
					Token:        token,
					Client:       rc,
					ExpiresAt:    now.Add(time.Duration(timeoutSec+60) * time.Second),
				}
				s.mu.Unlock()
			}

			reportBody := buildBusResultReportBody(s.clientID, inv.InvocationID, execRes)
			if _, _, _, err := rc.doJSON(ctx, http.MethodPost, resultURL, token, reportBody, 15*time.Second); err != nil && isPendingApproval {
				s.mu.Lock()
				delete(s.pendingApprovals, approvalID)
				s.mu.Unlock()
			}
		}
	}
}

// buildBusResultReportBody maps ToolExecResult to the router's POST /api/ai-butler/bus/result contract,
// supporting both intermediate status:"pending_approval" timer extension and final whitebox_receipt pass-through.
func buildBusResultReportBody(clientID, invocationID string, execRes ToolExecResult) map[string]any {
	statusNorm := strings.ToLower(strings.TrimSpace(execRes.Status))
	if statusNorm == "pending_approval" {
		timeoutSec := execRes.ApprovalTimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = 300
		}
		risk := strings.ToLower(strings.TrimSpace(execRes.RiskLevel))
		if risk == "" {
			risk = "red"
		}
		summary := strings.TrimSpace(execRes.Summary)
		if summary == "" && execRes.WhiteBoxReceipt != nil {
			summary = strings.TrimSpace(execRes.WhiteBoxReceipt.Summary)
		}
		if summary == "" {
			summary = "高危桌面操作待本机人工确认"
		}
		body := map[string]any{
			"client_id":            clientID,
			"invocation_id":        invocationID,
			"status":               "pending_approval",
			"risk_level":           risk,
			"summary":              summary,
			"approval_timeout_sec": timeoutSec,
		}
		if strings.TrimSpace(execRes.ActionPreview) != "" {
			body["action_preview"] = strings.TrimSpace(execRes.ActionPreview)
		}
		return body
	}

	body := map[string]any{
		"client_id":     clientID,
		"invocation_id": invocationID,
		"ok":            execRes.OK,
		"result":        execRes.Result,
		"error":         execRes.Error,
	}
	if statusNorm != "" {
		body["status"] = statusNorm
	}
	if strings.TrimSpace(execRes.RiskLevel) != "" {
		body["risk_level"] = strings.ToLower(strings.TrimSpace(execRes.RiskLevel))
	}
	if strings.TrimSpace(execRes.Summary) != "" {
		body["summary"] = strings.TrimSpace(execRes.Summary)
	}
	if execRes.WhiteBoxReceipt != nil {
		wb := map[string]any{
			"executed":     execRes.OK,
			"risk_level":   strings.ToLower(strings.TrimSpace(execRes.WhiteBoxReceipt.RiskLevel)),
			"snapshot_id":  strings.TrimSpace(execRes.WhiteBoxReceipt.SnapshotID),
			"summary":      strings.TrimSpace(execRes.WhiteBoxReceipt.Summary),
			"field_label":  firstNonEmptyStr(execRes.WhiteBoxReceipt.Primitive, execRes.WhiteBoxReceipt.Action),
			"before_value": strings.TrimSpace(execRes.WhiteBoxReceipt.BeforeSummary),
			"after_value":  strings.TrimSpace(execRes.WhiteBoxReceipt.AfterSummary),
			"reversible":   execRes.WhiteBoxReceipt.CanRollback,
		}
		body["whitebox_receipt"] = wb
		if body["risk_level"] == nil && wb["risk_level"] != "" {
			body["risk_level"] = wb["risk_level"]
		}
		if body["summary"] == nil && wb["summary"] != "" {
			body["summary"] = wb["summary"]
		}
	}
	return body
}

// CompletePendingApproval submits the final decision and WhiteBoxActionReceipt to the router Tool Bus
// for an invocation that previously entered status:"pending_approval".
func (s *ToolBusSentinel) CompletePendingApproval(ctx context.Context, approvalID string, approved, okFlag bool, wbReceipt *WhiteBoxActionReceipt, errMsg string) error {
	if s == nil {
		return nil
	}
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return nil
	}
	now := time.Now()
	s.mu.Lock()
	for k, v := range s.pendingApprovals {
		if !v.ExpiresAt.IsZero() && now.After(v.ExpiresAt) {
			delete(s.pendingApprovals, k)
		}
	}
	entry, exists := s.pendingApprovals[id]
	if exists {
		delete(s.pendingApprovals, id)
	}
	clientID := s.clientID
	s.mu.Unlock()
	if !exists || entry.Client == nil || entry.ResultURL == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	status := "completed"
	if !approved {
		status = "rejected"
	} else if !okFlag {
		status = "failed"
	}
	res := ToolExecResult{
		OK:              okFlag,
		Status:          status,
		Result:          map[string]any{"ok": okFlag, "approval_id": id, "status": status},
		Error:           strings.TrimSpace(errMsg),
		WhiteBoxReceipt: wbReceipt,
	}
	if wbReceipt != nil {
		res.RiskLevel = wbReceipt.RiskLevel
		res.Summary = wbReceipt.Summary
	}
	reportBody := buildBusResultReportBody(clientID, entry.InvocationID, res)
	_, _, _, err := entry.Client.doJSON(ctx, http.MethodPost, entry.ResultURL, entry.Token, reportBody, 15*time.Second)
	return err
}

func parseBusInvocations(raw string) []BusInvocation {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var wrap struct {
		Invocations []BusInvocation `json:"invocations"`
	}
	if err := json.Unmarshal([]byte(raw), &wrap); err != nil {
		return nil
	}
	return wrap.Invocations
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func sleepCtxOrWake(ctx context.Context, d time.Duration, wakeCh <-chan struct{}) (ok bool, woken bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false, false
	case <-wakeCh:
		return true, true
	case <-t.C:
		return true, false
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
