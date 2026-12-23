package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

const (
	localMCPProtocolVersion = "2024-11-05"
	localMCPServerName      = "cairn-desktop-local"
)

type localMCPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type localMCPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type localMCPResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *localMCPError  `json:"error,omitempty"`
}

type localMCPToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type localMCPToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// LocalMCPServer exposes D1~D4 desktop primitives and workspace/rollback utilities
// over standard MCP JSON-RPC 2.0 (both Streamable HTTP /mcp/local and --mcp-local-stdio).
type LocalMCPServer struct {
	engine   *DesktopPrimitivesEngine
	onboard  *onboardToolDeps
	offline  *onboardOfflineDeps
	app         *AppController
	envAudit    func(ctx context.Context) LocalAIEnvAuditReport
	diagSummary func(ctx context.Context) OnboardDiagSummaryResult
}

// NewLocalMCPServer creates a LocalMCPServer backed by the provided DesktopPrimitivesEngine.
func NewLocalMCPServer(engine *DesktopPrimitivesEngine) *LocalMCPServer {
	if engine == nil {
		engine = NewDesktopPrimitivesEngine(nil, nil, nil)
	}
	return &LocalMCPServer{
		engine:  engine,
		onboard: defaultOnboardToolDeps(),
	}
}

func (s *LocalMCPServer) listTools() []localMCPToolSpec {
	tools := []localMCPToolSpec{
		{
			Name:        "desktop_fs_table",
			Description: "在已授权工作区目录内执行文件浏览、检索、读写文本/CSV/JSON、汇总表格、导出标准 .xlsx 与审批删除（自动过端侧脱敏盾与快照护栏）。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"list_dir", "search_files", "read_file", "summarize_table", "write_file", "export_xlsx", "delete_file"},
					},
					"dry_run":             map[string]any{"type": "boolean"},
					"path":                map[string]any{"type": "string"},
					"query":               map[string]any{"type": "string"},
					"content":             map[string]any{"type": "string"},
					"recursive":           map[string]any{"type": "boolean"},
					"max_depth":           map[string]any{"type": "integer", "maximum": maxFSListDepth},
					"limit":               map[string]any{"type": "integer", "maximum": maxFSListItems},
					"overwrite_important": map[string]any{"type": "boolean"},
					"sheet_name":          map[string]any{"type": "string"},
					"headers":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"rows":                map[string]any{"type": "array"},
					"args":                map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:        "desktop_tool_exec",
			Description: "在已授权工作区目录内按白名单与参数数组无黑框执行受控命令行工具（高危子命令自动挂起红档人工审批）。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"command", "cwd"},
				"properties": map[string]any{
					"action":      map[string]any{"type": "string", "enum": []string{"run"}},
					"dry_run":     map[string]any{"type": "boolean"},
					"command":     map[string]any{"type": "string"},
					"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"cwd":         map[string]any{"type": "string"},
					"timeout_sec": map[string]any{"type": "integer", "minimum": 1, "maximum": 60},
				},
			},
		},
		{
			Name:        "desktop_synergy",
			Description: "桌面协同原语：读写系统剪贴板（写入自动快照可撤回）、发送系统托盘通知、安全打开授权工作区文件或目录。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"clipboard_read", "clipboard_write", "notify_tray", "open_workspace_item"},
					},
					"dry_run": map[string]any{"type": "boolean"},
					"text":    map[string]any{"type": "string"},
					"title":   map[string]any{"type": "string"},
					"message": map[string]any{"type": "string"},
					"path":    map[string]any{"type": "string"},
					"args":    map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:        "desktop_recipe_run",
			Description: "校验并执行 cairn.desktop.skill/v1 声明式 JSON 配方，支持 Dry-Run 零副作用试跑预览与逐档安全护栏。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"recipe"},
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": []string{"run"}},
					"dry_run": map[string]any{"type": "boolean"},
					"recipe":  map[string]any{"type": "object"},
				},
			},
		},
		{
			Name:        "desktop_list_workspaces",
			Description: "只读查询当前本机已授权的工作区目录白名单与待确认红档任务数量。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "desktop_rollback_snapshot",
			Description: "按 snapshot_id 一键撤回最近一次文件修改或剪贴板覆盖，返回标准化白盒回执。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"snapshot_id"},
				"properties": map[string]any{
					"snapshot_id": map[string]any{"type": "string"},
				},
			},
		},
	}
	return append(tools, onboardMCPToolSpecs()...)
}

// HandleRPC processes a single JSON-RPC 2.0 request. Returns (resp, hasResp).
// Notifications (requests without ID) return hasResp=false.
func (s *LocalMCPServer) HandleRPC(ctx context.Context, raw []byte) (*localMCPResponse, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	var req localMCPRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &localMCPResponse{
			JSONRPC: "2.0",
			Error:   &localMCPError{Code: -32700, Message: "Parse error: " + err.Error()},
		}, true
	}

	isNotification := len(strings.TrimSpace(string(req.ID))) == 0
	method := strings.TrimSpace(req.Method)
	if method == "" {
		if isNotification {
			return nil, false
		}
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &localMCPError{Code: -32600, Message: "Invalid Request: missing method"},
		}, true
	}

	switch method {
	case "notifications/initialized":
		return nil, false
	case "initialize":
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": localMCPProtocolVersion,
				"capabilities": map[string]any{
					"tools": map[string]any{
						"listChanged": false,
					},
				},
				"serverInfo": map[string]any{
					"name":    localMCPServerName,
					"version": AppVersion,
				},
			},
		}, true
	case "ping":
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{},
		}, true
	case "tools/list":
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"tools": s.listTools(),
			},
		}, true
	case "tools/call":
		var params localMCPToolCallParams
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &params); err != nil {
				return &localMCPResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Error:   &localMCPError{Code: -32602, Message: "Invalid params: " + err.Error()},
				}, true
			}
		}
		if strings.TrimSpace(params.Name) == "" {
			return &localMCPResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &localMCPError{Code: -32602, Message: "Invalid params: tool name is required"},
			}, true
		}
		payload, isErr := s.callTool(ctx, strings.TrimSpace(params.Name), params.Arguments)
		encoded, _ := json.Marshal(payload)
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]any{
					{
						"type": "text",
						"text": string(encoded),
					},
				},
				"isError": isErr,
			},
		}, true
	default:
		if isNotification {
			return nil, false
		}
		return &localMCPResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &localMCPError{Code: -32601, Message: fmt.Sprintf("Method not found: %s", method)},
		}, true
	}
}

func extractDesktopPrimitiveReq(primitive string, defaultAction string, arguments map[string]any) DesktopPrimitiveRequest {
	args := make(map[string]any)
	action := defaultAction
	dryRun := false
	sanitize := true

	if arguments != nil {
		if a, ok := arguments["action"].(string); ok && strings.TrimSpace(a) != "" {
			action = strings.TrimSpace(a)
		}
		if dr, ok := arguments["dry_run"].(bool); ok {
			dryRun = dr
		}
		if nested, ok := arguments["args"].(map[string]any); ok && primitive != PrimitiveToolExec {
			for k, v := range nested {
				args[k] = v
			}
		}
		for k, v := range arguments {
			if k == "action" || k == "dry_run" || k == "sanitize_for_ai" {
				continue
			}
			if k == "args" && primitive != PrimitiveToolExec {
				if _, isMap := v.(map[string]any); isMap {
					continue
				}
			}
			args[k] = v
		}
	}

	return DesktopPrimitiveRequest{
		Primitive:     primitive,
		Action:        action,
		Args:          args,
		DryRun:        dryRun,
		SanitizeForAI: sanitize,
	}
}

func (s *LocalMCPServer) callTool(ctx context.Context, name string, arguments map[string]any) (any, bool) {
	switch name {
	case "desktop_fs_table":
		req := extractDesktopPrimitiveReq(PrimitiveFSTable, "", arguments)
		resp := s.engine.Execute(ctx, req)
		isErr := !resp.OK && resp.Status != "pending_approval"
		return resp, isErr

	case "desktop_tool_exec":
		req := extractDesktopPrimitiveReq(PrimitiveToolExec, "run", arguments)
		resp := s.engine.Execute(ctx, req)
		isErr := !resp.OK && resp.Status != "pending_approval"
		return resp, isErr

	case "desktop_synergy":
		req := extractDesktopPrimitiveReq(PrimitiveDesktopSynergy, "", arguments)
		resp := s.engine.Execute(ctx, req)
		isErr := !resp.OK && resp.Status != "pending_approval"
		return resp, isErr

	case "desktop_recipe_run":
		req := extractDesktopPrimitiveReq(PrimitiveRecipeRun, "run", arguments)
		resp := s.engine.Execute(ctx, req)
		isErr := !resp.OK && resp.Status != "pending_approval"
		return resp, isErr

	case "desktop_list_workspaces":
		ws := s.engine.Guard().Workspaces()
		pending := s.engine.Guard().ListPendingApprovals()
		return map[string]any{
			"ok":                true,
			"workspaces":        ws,
			"pending_red_count": len(pending),
			"dlp_enabled":       s.engine.DLP().Status().Enabled,
		}, false

	case "desktop_rollback_snapshot":
		snapID := ""
		if arguments != nil {
			if id, ok := arguments["snapshot_id"].(string); ok {
				snapID = strings.TrimSpace(id)
			}
		}
		if snapID == "" {
			return map[string]any{"ok": false, "error": "snapshot_id is required"}, true
		}
		receipt, err := s.engine.RollbackSnapshot(snapID)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, true
		}
		return map[string]any{"ok": true, "receipt": receipt}, false

	case "onboard_net_inspect":
		res := s.onboardDepsOrDefault().runNetInspect(ctx, onboardArgBool(arguments, "refresh_dhcp"))
		return res, !res.OK

	case "onboard_router_fingerprint":
		res := s.onboardDepsOrDefault().runRouterFingerprint(ctx, onboardArgString(arguments, "gateway_ip"), onboardArgInt(arguments, "port"))
		return res, !res.OK

	case "onboard_firmware_fetch":
		res := s.onboardDepsOrDefault().runFirmwareFetch(
			ctx,
			onboardArgString(arguments, "device_model"),
			onboardArgString(arguments, "manifest_url"),
			onboardArgBool(arguments, "reveal_in_explorer"),
		)
		return res, !res.OK

	case "onboard_flash_cudy_stock":
		res := s.onboardDepsOrDefault().runFlashCudyStock(
			ctx,
			onboardArgString(arguments, "gateway_ip"),
			onboardArgInt(arguments, "port"),
			onboardArgString(arguments, "device_model"),
			onboardArgString(arguments, "firmware_path"),
			onboardArgString(arguments, "password"),
			onboardArgString(arguments, "manifest_url"),
		)
		return res, !res.OK

	case "onboard_flash_watch":
		res := s.onboardDepsOrDefault().runFlashWatch(
			ctx,
			onboardArgString(arguments, "action"),
			onboardArgString(arguments, "gateway_ip"),
			onboardArgInt(arguments, "port"),
			onboardArgBool(arguments, "refresh_dhcp"),
			onboardArgString(arguments, "tarball_path"),
			onboardArgString(arguments, "expected_board_match"),
		)
		return res, !res.OK

	case "onboard_finalize_mcp":
		res := s.onboardDepsOrDefault().runFinalizeMcp(
			ctx,
			onboardArgString(arguments, "gateway_ip"),
			onboardArgInt(arguments, "port"),
			onboardArgString(arguments, "pair_code"),
			onboardArgInt(arguments, "wait_approval_sec"),
			onboardArgString(arguments, "server_name"),
		)
		return res, !res.OK

	case "onboard_post_setup_check":
		res := s.onboardDepsOrDefault().runPostSetupCheck(
			ctx,
			onboardArgString(arguments, "gateway_ip"),
			onboardArgInt(arguments, "port"),
		)
		return res, !res.OK

	case "onboard_progress":
		offline := s.offline
		if offline == nil {
			offline = defaultOnboardOfflineDeps()
			if s.onboard != nil {
				offline.onboard = s.onboard
			}
		}
		env := DefaultPathsEnv()
		if s.onboard != nil && s.onboard.pathsEnv != nil {
			env = s.onboard.pathsEnv()
		}
		res := CollectOnboardProgressLive(ctx, env, s.app, offline)
		return res, !res.OK

	case "onboard_env_audit":
		if s.envAudit != nil {
			res := s.envAudit(ctx)
			return res, !res.OK
		}
		res := RunLocalAIEnvAudit(ctx, buildLocalAIEnvAuditDeps(s.app))
		return res, !res.OK

	case "onboard_diag_summary":
		if s.diagSummary != nil {
			res := s.diagSummary(ctx)
			return res, !res.OK
		}
		res := BuildOnboardDiagSummary(ctx, buildOnboardDiagSummaryDeps(s.app))
		return res, !res.OK

	case "onboard_notify_user":
		res := s.runOnboardNotifyUser(
			ctx,
			onboardArgString(arguments, "stage"),
			onboardArgString(arguments, "title"),
			onboardArgString(arguments, "message"),
		)
		return res, !res.OK

	default:
		return map[string]any{"ok": false, "error": fmt.Sprintf("unknown tool: %s", name)}, true
	}
}

// ServeHTTP handles Streamable HTTP JSON-RPC 2.0 requests on /mcp/local.
func (s *LocalMCPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*1024*1024)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, &localMCPResponse{
			JSONRPC: "2.0",
			Error:   &localMCPError{Code: -32700, Message: "failed to read body: " + err.Error()},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	resp, hasResp := s.HandleRPC(ctx, body)
	if !hasResp {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (wp *WebPanelServer) handleMCPLocal(w http.ResponseWriter, r *http.Request) {
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	srv := NewLocalMCPServer(wp.app.desktopPrimitives)
	srv.app = wp.app
	srv.ServeHTTP(w, r)
}

// RunLocalMcpStdio runs the local desktop MCP server over newline-delimited JSON-RPC 2.0 on in/out.
// It automatically loads the current user's HelperSettings (authorized workspaces, DLP config, snapshot store)
// and never writes non-JSON logs to out.
func RunLocalMcpStdio(ctx context.Context, in io.Reader, out io.Writer) int {
	return runLocalMcpStdioAt(ctx, in, out, GetHelperSettingsPath())
}

func runLocalMcpStdioAt(ctx context.Context, in io.Reader, out io.Writer, settingsPath string) int {
	if ctx == nil {
		ctx = context.Background()
	}
	saved := ReadHelperSettingsAt(settingsPath)
	dlp := NewLocalDLPShield(LocalDLPConfig{
		Enabled:           boolOrDefault(saved.LocalDLPEnabled, true),
		AlwaysMaskSecrets: boolOrDefault(saved.LocalDLPAlwaysMaskSecrets, true),
		MaskPII:           boolOrDefault(saved.LocalDLPMaskPII, true),
		MaskUserPaths:     boolOrDefault(saved.LocalDLPMaskUserPaths, true),
	})
	snapDir := ""
	if strings.TrimSpace(settingsPath) != "" {
		snapDir = filepath.Join(filepath.Dir(settingsPath), "desktop_snapshots")
	}
	snapshots := NewSnapshotStore(snapDir, defaultSnapshotMaxEntries, defaultSnapshotMaxTotalBytes)
	guard := NewSafetyGuard(saved.DesktopWorkspaces)
	engine := NewDesktopPrimitivesEngine(guard, snapshots, dlp)
	srv := NewLocalMCPServer(engine)

	reader := bufio.NewReaderSize(in, 256*1024)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)

	for {
		if ctx.Err() != nil {
			return 0
		}
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				resp, hasResp := srv.HandleRPC(ctx, []byte(trimmed))
				if hasResp && resp != nil {
					if werr := enc.Encode(resp); werr != nil {
						return 1
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return 0
			}
			return 1
		}
	}
}
