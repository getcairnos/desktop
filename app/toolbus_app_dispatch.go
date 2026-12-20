package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func argStr(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func argBoolPtr(args map[string]any, key string) *bool {
	if args == nil {
		return nil
	}
	if v, ok := args[key].(bool); ok {
		b := v
		return &b
	}
	return nil
}

func argIntPtr(args map[string]any, key string) *int {
	if args == nil {
		return nil
	}
	switch v := args[key].(type) {
	case float64:
		n := int(v)
		return &n
	case int:
		n := v
		return &n
	}
	return nil
}

func (a *AppController) dispatchBusTool(ctx context.Context, toolName string, args map[string]any, routerIP string, routerPort int) ToolExecResult {
	switch strings.TrimSpace(toolName) {
	case "mcp_manage":
		return a.dispatchMCPManage(ctx, args)
	case "compute_manage":
		return a.dispatchComputeManage(ctx, args)
	case "workspace_manage":
		return a.dispatchWorkspaceManage(ctx, args)
	case "preflight_manage":
		return a.dispatchPreflightManage(ctx, args)
	case "purity_manage":
		return a.dispatchPurityManage(ctx, args)
	case "process_telemetry_manage":
		return a.dispatchProcessTelemetryManage(ctx, args)
	case "desktop_fs_table":
		return a.dispatchDesktopPrimitiveTool(ctx, PrimitiveFSTable, "", args)
	case "desktop_tool_exec":
		return a.dispatchDesktopPrimitiveTool(ctx, PrimitiveToolExec, "run", args)
	case "desktop_synergy":
		return a.dispatchDesktopPrimitiveTool(ctx, PrimitiveDesktopSynergy, "", args)
	case "desktop_recipe_run":
		return a.dispatchDesktopPrimitiveTool(ctx, PrimitiveRecipeRun, "run", args)
	default:
		return DispatchBusTool(ctx, toolName, args, routerIP, routerPort)
	}
}

func (a *AppController) dispatchDesktopPrimitiveTool(ctx context.Context, primitive, defaultAction string, args map[string]any) ToolExecResult {
	if a.desktopPrimitives == nil {
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: "桌面原语引擎未初始化"}
	}
	req := extractDesktopPrimitiveReq(primitive, defaultAction, args)
	req.SanitizeForAI = true
	resp := a.desktopPrimitives.Execute(ctx, req)
	ok := resp.OK || resp.Status == "pending_approval"
	out := ToolExecResult{
		OK:              ok,
		Status:          resp.Status,
		Result:          resp,
		Error:           resp.Error,
		RiskLevel:       string(resp.RiskLevel),
		WhiteBoxReceipt: resp.Receipt,
	}
	if resp.Receipt != nil {
		out.Summary = resp.Receipt.Summary
	}
	if resp.Status == "pending_approval" {
		out.ApprovalTimeoutSec = 300
		if resp.Approval != nil {
			out.ApprovalID = resp.Approval.ID
			out.Summary = firstNonEmptyStr(resp.Approval.Summary, out.Summary)
			out.ActionPreview = firstNonEmptyStr(resp.Approval.TargetPath, resp.Approval.Action)
		}
	}
	return out
}

func (a *AppController) dispatchMCPManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "overview"
	}
	switch action {
	case "overview":
		return ToolExecResult{
			OK: true,
			Result: map[string]any{
				"ai_tools":    ScanAITools(),
				"client_sync": a.GetClientSyncOverview(ctx),
			},
		}
	case "sync_all":
		res, err := a.SyncMcpNow()
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: err.Error()}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"clients": res}}
	case "inject":
		key := strings.ToLower(argStr(args, "client_key"))
		if key == "" || key == "all" {
			res, err := a.SyncMcpNow()
			if err != nil {
				return ToolExecResult{OK: false, Result: map[string]any{}, Error: err.Error()}
			}
			return ToolExecResult{OK: true, Result: map[string]any{"clients": res}}
		}
		res, err := a.InjectMcpClient(key)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"result": res}, Error: err.Error()}
		}
		if !res.Applied {
			return ToolExecResult{OK: false, Result: map[string]any{"result": res}, Error: firstNonEmptyStr(res.Error, "写入配置文件失败")}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"result": res}}
	case "remove":
		key := strings.ToLower(argStr(args, "client_key"))
		if key == "" {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "请指定 client_key"}
		}
		res, err := a.RemoveMcpClient(key)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"result": res}, Error: err.Error()}
		}
		if !res.Applied {
			return ToolExecResult{OK: false, Result: map[string]any{"result": res}, Error: firstNonEmptyStr(res.Error, "移除配置失败")}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"result": res}}
	case "client_apply":
		var req ClientSyncApplyRequest
		rawObj := args["payload"]
		if rawObj == nil {
			rawObj = args
		}
		b, _ := json.Marshal(rawObj)
		if err := json.Unmarshal(b, &req); err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "解析接入参数失败: " + err.Error()}
		}
		resp := a.ApplyClientSync(ctx, req)
		return ToolExecResult{OK: resp.OK, Result: resp, Error: resp.Error}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 mcp_manage action: %s", action)}
	}
}

func (a *AppController) dispatchComputeManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		rescan := false
		if b := argBoolPtr(args, "rescan"); b != nil {
			rescan = *b
		}
		return ToolExecResult{
			OK: true,
			Result: map[string]any{
				"status":         a.GetComputeStatus(ctx, rescan),
				"gateway_status": a.GetComputeGatewayStatus(ctx),
			},
		}
	case "config":
		authPtr := argBoolPtr(args, "authorized")
		var prefPtr *string
		if p := argStr(args, "preferred_engine"); p != "" {
			prefPtr = &p
		}
		var st ComputeBridgeStatus
		if authPtr != nil || prefPtr != nil {
			st = a.SetComputeConfig(ctx, authPtr, prefPtr)
		} else {
			st = a.GetComputeStatus(ctx, false)
		}
		gwEnabled := argBoolPtr(args, "gateway_enabled")
		gwPort := argIntPtr(args, "gateway_port")
		disableTools := argBoolPtr(args, "disable_tools")
		sessionCache := argBoolPtr(args, "session_cache")
		keepAwake := argBoolPtr(args, "keep_awake")
		var gwSt ComputeGatewayStatus
		if gwEnabled != nil || gwPort != nil || disableTools != nil || sessionCache != nil || keepAwake != nil {
			var err error
			gwSt, err = a.SetComputeGatewayConfig(ctx, gwEnabled, gwPort, disableTools, sessionCache, keepAwake)
			if err != nil {
				return ToolExecResult{
					OK:     false,
					Result: map[string]any{"status": st, "gateway_status": gwSt},
					Error:  err.Error(),
				}
			}
			st = a.GetComputeStatus(ctx, false)
		} else {
			gwSt = a.GetComputeGatewayStatus(ctx)
		}
		return ToolExecResult{
			OK: true,
			Result: map[string]any{
				"status":         st,
				"gateway_status": gwSt,
			},
		}
	case "selftest":
		res, st := a.RunComputeSelfTest(ctx, argStr(args, "engine"))
		return ToolExecResult{
			OK:     res.OK,
			Result: map[string]any{"result": res, "status": st},
			Error:  res.Error,
		}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 compute_manage action: %s", action)}
	}
}

func (a *AppController) dispatchWorkspaceManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		refresh := false
		if b := argBoolPtr(args, "refresh"); b != nil {
			refresh = *b
		}
		return ToolExecResult{OK: true, Result: a.GetWorkspaceStatus(ctx, refresh)}
	case "save":
		var prof WorkspaceProfile
		rawObj := args["profile"]
		if rawObj == nil {
			rawObj = args
		}
		b, _ := json.Marshal(rawObj)
		if err := json.Unmarshal(b, &prof); err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "解析工作舱参数失败: " + err.Error()}
		}
		saved, st, err := a.SaveWorkspace(ctx, prof)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"status": st}, Error: err.Error()}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"workspace": saved, "status": st}}
	case "delete":
		id := argStr(args, "id")
		if id == "" {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "请指定工作舱 id"}
		}
		st, err := a.DeleteWorkspace(ctx, id)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"status": st}, Error: err.Error()}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"status": st}}
	case "launch":
		id := argStr(args, "id")
		if id == "" {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "请指定工作舱 id"}
		}
		item, st, err := a.LaunchWorkspace(ctx, id)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"status": st}, Error: err.Error()}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"launched": item, "status": st}}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 workspace_manage action: %s", action)}
	}
}

func (a *AppController) dispatchPreflightManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		return ToolExecResult{OK: true, Result: a.GetPreflightStatus()}
	case "config":
		en := argBoolPtr(args, "enabled")
		if en == nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "缺少 enabled 参数"}
		}
		return ToolExecResult{OK: true, Result: a.SetPreflightGuardEnabled(*en)}
	case "check":
		res, st := a.RunPreflightCheckNow(ctx, argStr(args, "app"))
		return ToolExecResult{OK: true, Result: map[string]any{"result": res, "status": st}}
	case "dismiss":
		return ToolExecResult{OK: true, Result: a.DismissPreflightAlert()}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 preflight_manage action: %s", action)}
	}
}

func (a *AppController) dispatchPurityManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		return ToolExecResult{OK: true, Result: a.GetSlotPurityStatus()}
	case "config":
		en := argBoolPtr(args, "auto_patrol_enabled")
		if en == nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "缺少 auto_patrol_enabled 参数"}
		}
		return ToolExecResult{OK: true, Result: a.SetAutoPurityPatrolEnabled(*en)}
	case "run":
		st, err := a.RunSlotPurityCheck(ctx)
		if err != nil {
			return ToolExecResult{OK: false, Result: map[string]any{"status": st}, Error: err.Error()}
		}
		return ToolExecResult{OK: true, Result: map[string]any{"status": st}}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 purity_manage action: %s", action)}
	}
}

func (a *AppController) dispatchProcessTelemetryManage(ctx context.Context, args map[string]any) ToolExecResult {
	action := strings.ToLower(argStr(args, "action"))
	if action == "" {
		action = "status"
	}
	switch action {
	case "status":
		refresh := false
		if b := argBoolPtr(args, "refresh"); b != nil {
			refresh = *b
		}
		return ToolExecResult{OK: true, Result: a.GetProcessTelemetryStatus(ctx, refresh)}
	case "config":
		en := argBoolPtr(args, "enabled")
		if en == nil {
			return ToolExecResult{OK: false, Result: map[string]any{}, Error: "缺少 enabled 参数"}
		}
		return ToolExecResult{OK: true, Result: a.SetProcessTelemetryEnabled(ctx, *en)}
	default:
		return ToolExecResult{OK: false, Result: map[string]any{}, Error: fmt.Sprintf("不支持的 process_telemetry_manage action: %s", action)}
	}
}
