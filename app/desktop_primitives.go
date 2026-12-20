package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	PrimitiveFSTable        = "fs_table"
	PrimitiveToolExec       = "tool_exec"
	PrimitiveDesktopSynergy = "desktop_synergy"
	PrimitiveRecipeRun      = "recipe_run"

	DesktopSkillSchemaV1 = "cairn.desktop.skill/v1"

	maxFSListItems         = 200
	maxFSListDepth         = 3
	maxFSSearchResults     = 100
	maxFSReadBytes         = 512 * 1024 // 512KB
	redOverwriteSizeBytes  = 64 * 1024  // 64KB
	defaultToolExecTimeout = 15 * time.Second
	maxToolExecTimeout     = 60 * time.Second
	maxToolExecOutputBytes = 64 * 1024 // 64KB
	maxRecipeSteps         = 20
)

// DesktopActionSpec describes a single action within a desktop primitive.
type DesktopActionSpec struct {
	Name        string `json:"name"`
	RiskLevel   string `json:"risk_level"` // "green" | "yellow" | "red"
	Description string `json:"description"`
}

// DesktopPrimitiveSpec is the white-box capability descriptor for D1~D4 primitives.
type DesktopPrimitiveSpec struct {
	Name        string              `json:"name"`
	Title       string              `json:"title"`
	Description string              `json:"description"`
	Actions     []DesktopActionSpec `json:"actions"`
	InputSchema map[string]any      `json:"input_schema"`
}

// DesktopPrimitiveRequest is the unified invocation payload for DesktopPrimitivesEngine.Execute.
type DesktopPrimitiveRequest struct {
	Primitive     string         `json:"primitive"`
	Action        string         `json:"action"`
	Args          map[string]any `json:"args,omitempty"`
	DryRun        bool           `json:"dry_run,omitempty"`
	SanitizeForAI bool           `json:"sanitize_for_ai,omitempty"`
}

// DesktopPrimitiveResponse is the unified response returned by DesktopPrimitivesEngine.Execute.
type DesktopPrimitiveResponse struct {
	OK        bool                   `json:"ok"`
	Primitive string                 `json:"primitive"`
	Action    string                 `json:"action"`
	RiskLevel string                 `json:"risk_level"`
	Status    string                 `json:"status"` // "executed" | "dry_run" | "pending_approval" | "rejected" | "failed"
	Data      map[string]any         `json:"data,omitempty"`
	Receipt   *WhiteBoxActionReceipt `json:"receipt,omitempty"`
	Approval  *PendingApproval       `json:"approval,omitempty"`
	DLPHits   int                    `json:"dlp_hits,omitempty"`
	Error     string                 `json:"error,omitempty"`
}

// DesktopRecipe is the declarative JSON recipe schema ("cairn.desktop.skill/v1").
type DesktopRecipe struct {
	Schema      string              `json:"schema"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Steps       []DesktopRecipeStep `json:"steps"`
}

// DesktopRecipeStep defines one step in a DesktopRecipe.
type DesktopRecipeStep struct {
	ID        string         `json:"id"`
	Primitive string         `json:"primitive"`
	Action    string         `json:"action"`
	Args      map[string]any `json:"args,omitempty"`
}

// DesktopPrimitivesEngine orchestrates D1~D4 pure-white desktop primitives
// with SafetyGuard, SnapshotStore, and LocalDLPShield.
type DesktopPrimitivesEngine struct {
	mu               sync.RWMutex
	guard            *SafetyGuard
	snapshots        *SnapshotStore
	dlp              *LocalDLPShield
	readClipboardFn  func() (string, error)
	writeClipboardFn func(string) error
	notifyTrayFn     func(title, message string) error
	openPathFn       func(string) error
}

// NewDesktopPrimitivesEngine constructs a DesktopPrimitivesEngine with default OS bindings.
func NewDesktopPrimitivesEngine(guard *SafetyGuard, snapshots *SnapshotStore, dlp *LocalDLPShield) *DesktopPrimitivesEngine {
	if guard == nil {
		guard = NewSafetyGuard(nil)
	}
	if snapshots == nil {
		snapshots = NewSnapshotStore("", defaultSnapshotMaxEntries, defaultSnapshotMaxTotalBytes)
	}
	if dlp == nil {
		dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
	}
	return &DesktopPrimitivesEngine{
		guard:            guard,
		snapshots:        snapshots,
		dlp:              dlp,
		readClipboardFn:  ReadSystemClipboardText,
		writeClipboardFn: WriteSystemClipboardText,
		notifyTrayFn:     func(title, message string) error { return nil },
		openPathFn:       openLocalPathOS,
	}
}

// Guard returns the underlying SafetyGuard.
func (e *DesktopPrimitivesEngine) Guard() *SafetyGuard { return e.guard }

// Snapshots returns the underlying SnapshotStore.
func (e *DesktopPrimitivesEngine) Snapshots() *SnapshotStore { return e.snapshots }

// DLP returns the underlying LocalDLPShield.
func (e *DesktopPrimitivesEngine) DLP() *LocalDLPShield { return e.dlp }

// SetClipboardFuncs overrides clipboard read/write functions (useful for testing or custom integration).
func (e *DesktopPrimitivesEngine) SetClipboardFuncs(readFn func() (string, error), writeFn func(string) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if readFn != nil {
		e.readClipboardFn = readFn
	}
	if writeFn != nil {
		e.writeClipboardFn = writeFn
	}
}

// SetNotifyTrayFunc wires the system tray notification callback.
func (e *DesktopPrimitivesEngine) SetNotifyTrayFunc(fn func(title, message string) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fn != nil {
		e.notifyTrayFn = fn
	}
}

// SetOpenPathFunc overrides the OS file/folder opener function.
func (e *DesktopPrimitivesEngine) SetOpenPathFunc(fn func(string) error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if fn != nil {
		e.openPathFn = fn
	}
}

// ListPrimitives returns the white-box specifications and JSON schemas for D1~D4.
func (e *DesktopPrimitivesEngine) ListPrimitives() []DesktopPrimitiveSpec {
	return []DesktopPrimitiveSpec{
		{
			Name:        PrimitiveFSTable,
			Title:       "文件与表格读写",
			Description: "在已授权工作区目录内安全浏览、检索、读写文本/CSV/JSON、汇总表格、导出标准 .xlsx 与审批删除文件。",
			Actions: []DesktopActionSpec{
				{Name: "list_dir", RiskLevel: RiskGreen, Description: "列出授权目录文件（上限 200 项，递归深度上限 3）"},
				{Name: "search_files", RiskLevel: RiskGreen, Description: "按文件名或内容关键词检索授权目录（上限 100 命中）"},
				{Name: "read_file", RiskLevel: RiskGreen, Description: "读取文本/Markdown/CSV/JSON 文件（上限 512KB）"},
				{Name: "summarize_table", RiskLevel: RiskGreen, Description: "解析 CSV/JSON 表格并返回表头、数值列统计与前 10 行预览"},
				{Name: "write_file", RiskLevel: RiskYellow, Description: "写入文本/Markdown/CSV/JSON 并自动创建可撤回快照（覆盖大文件升级为红档）"},
				{Name: "export_xlsx", RiskLevel: RiskYellow, Description: "纯标准库生成标准 .xlsx 表格并自动创建可撤回快照"},
				{Name: "delete_file", RiskLevel: RiskRed, Description: "删除授权目录内文件（强制人工审批，删除前自动创建可撤回快照）"},
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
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
				},
			},
		},
		{
			Name:        PrimitiveToolExec,
			Title:       "受控命令行工具执行",
			Description: "基于命令白名单与参数数组在授权工作区内无黑框执行开发工具，严禁 shell 拼接。",
			Actions: []DesktopActionSpec{
				{Name: "run", RiskLevel: RiskGreen, Description: "执行白名单只读命令（git status/log/diff/branch/rev-parse, go version/vet/test 等）；高危子命令自动升红档审批"},
			},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"command", "cwd"},
				"properties": map[string]any{
					"command":     map[string]any{"type": "string"},
					"args":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"cwd":         map[string]any{"type": "string"},
					"timeout_sec": map[string]any{"type": "integer", "minimum": 1, "maximum": 60},
				},
			},
		},
		{
			Name:        PrimitiveDesktopSynergy,
			Title:       "桌面协同原语",
			Description: "读写系统剪贴板（写入自动快照可撤回）、发送托盘气泡通知、安全打开授权工作区文件或目录。",
			Actions: []DesktopActionSpec{
				{Name: "clipboard_read", RiskLevel: RiskGreen, Description: "读取系统剪贴板文本（可选过端侧 DLP 脱敏）"},
				{Name: "clipboard_write", RiskLevel: RiskYellow, Description: "先快照原剪贴板再写入新文本，支持一键撤回"},
				{Name: "notify_tray", RiskLevel: RiskGreen, Description: "发送系统托盘气泡通知"},
				{Name: "open_workspace_item", RiskLevel: RiskYellow, Description: "安全打开授权工作区内的文件或目录"},
			},
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"text":    map[string]any{"type": "string"},
					"title":   map[string]any{"type": "string"},
					"message": map[string]any{"type": "string"},
					"path":    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:        PrimitiveRecipeRun,
			Title:       "声明式技能配方执行",
			Description: "校验并执行 cairn.desktop.skill/v1 声明式 JSON 配方，支持 Dry-Run 预览、步骤变量传递与逐档安全护栏。",
			Actions: []DesktopActionSpec{
				{Name: "run", RiskLevel: RiskYellow, Description: "执行声明式配方（支持 dry_run 零副作用预览，遇红档立即挂起审批）"},
			},
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"recipe"},
				"properties": map[string]any{
					"recipe": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"schema":      map[string]any{"type": "string", "const": DesktopSkillSchemaV1},
							"name":        map[string]any{"type": "string"},
							"description": map[string]any{"type": "string"},
							"steps":       map[string]any{"type": "array", "maxItems": maxRecipeSteps},
						},
					},
				},
			},
		},
	}
}

// ExportDesktopOpenAITools exports D1~D4 desktop primitives as standard OpenAI function-calling tool schemas
// for Stage 3 lightweight ReAct borrow-brain loops.
func ExportDesktopOpenAITools() []map[string]any {
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "desktop_fs_table",
				"description": "在已授权工作区目录内执行文件浏览、检索、读写文本/CSV/JSON、汇总表格、导出标准 .xlsx 与审批删除（自动过端侧脱敏盾与快照护栏）。",
				"parameters": map[string]any{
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
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "desktop_tool_exec",
				"description": "在已授权工作区目录内按白名单与参数数组无黑框执行受控命令行工具（高危子命令自动挂起红档人工审批）。",
				"parameters": map[string]any{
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
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "desktop_synergy",
				"description": "桌面协同原语：读写系统剪贴板（写入自动快照可撤回）、发送系统托盘通知、安全打开授权工作区文件或目录。",
				"parameters": map[string]any{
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
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "desktop_recipe_run",
				"description": "校验并执行 cairn.desktop.skill/v1 声明式 JSON 配方，支持 Dry-Run 零副作用试跑预览与逐档安全护栏。",
				"parameters": map[string]any{
					"type":     "object",
					"required": []string{"recipe"},
					"properties": map[string]any{
						"action":  map[string]any{"type": "string", "enum": []string{"run"}},
						"dry_run": map[string]any{"type": "boolean"},
						"recipe":  map[string]any{"type": "object"},
					},
				},
			},
		},
	}
}

// ExecutePrimitiveWithGuard maps an OpenAI tool_call name and raw argument object into an internal
// D1~D4 DesktopPrimitiveRequest, enforcing Green/Yellow/Red safety guardrails and Local DLP
// (SanitizeForAI is unconditionally locked to true).
func (e *DesktopPrimitivesEngine) ExecutePrimitiveWithGuard(ctx context.Context, toolName string, rawArgs map[string]any) DesktopPrimitiveResponse {
	name := strings.ToLower(strings.TrimSpace(toolName))
	var primitive, defaultAction string
	switch name {
	case "desktop_fs_table", PrimitiveFSTable:
		primitive = PrimitiveFSTable
	case "desktop_tool_exec", PrimitiveToolExec:
		primitive = PrimitiveToolExec
		defaultAction = "run"
	case "desktop_synergy":
		primitive = PrimitiveDesktopSynergy
	case "desktop_recipe_run", PrimitiveRecipeRun:
		primitive = PrimitiveRecipeRun
		defaultAction = "run"
	default:
		return failResp(name, "", RiskGreen, fmt.Sprintf("不支持的桌面工具：%s", toolName))
	}

	req := extractDesktopPrimitiveReq(primitive, defaultAction, rawArgs)
	req.SanitizeForAI = true
	return e.Execute(ctx, req)
}

// Execute dispatches a desktop primitive request through safety guardrails, DLP, and snapshot tracking.
func (e *DesktopPrimitivesEngine) Execute(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Args == nil {
		req.Args = map[string]any{}
	}

	switch req.Primitive {
	case PrimitiveFSTable:
		return e.execFSTable(ctx, req)
	case PrimitiveToolExec:
		return e.execToolExec(ctx, req)
	case PrimitiveDesktopSynergy:
		return e.execDesktopSynergy(ctx, req)
	case PrimitiveRecipeRun:
		return e.execRecipeRun(ctx, req)
	default:
		return failResp(req.Primitive, req.Action, RiskGreen, fmt.Sprintf("不支持的原语类型：%s", req.Primitive))
	}
}

// ApprovePending approves or rejects a pending Red-tier action and executes it if approved.
func (e *DesktopPrimitivesEngine) ApprovePending(ctx context.Context, approvalID string, approve bool) (PendingApproval, WhiteBoxActionReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	pa, receipt, err := e.guard.DecideApproval(approvalID, approve, func(approved PendingApproval) (WhiteBoxActionReceipt, error) {
		return e.executeApprovedRedAction(ctx, approved)
	})
	if receipt.ReceiptID != "" {
		e.snapshots.RecordReceipt(receipt)
	}
	return pa, receipt, err
}

// RollbackSnapshot restores a file or clipboard snapshot by ID.
func (e *DesktopPrimitivesEngine) RollbackSnapshot(snapshotID string) (WhiteBoxActionReceipt, error) {
	if entry, ok := e.snapshots.GetSnapshot(snapshotID); ok && entry.Kind == SnapshotKindFile {
		if _, err := e.guard.ValidateWorkspacePath(entry.TargetPath); err != nil {
			return WhiteBoxActionReceipt{}, fmt.Errorf("回滚目标路径安全复验失败：%w", err)
		}
	}

	e.mu.RLock()
	writeClip := e.writeClipboardFn
	e.mu.RUnlock()

	receipt, err := e.snapshots.Rollback(snapshotID, writeClip)
	if err == nil {
		e.guard.RecordAudit(AuditEntry{
			Primitive:  receipt.Primitive,
			Action:     receipt.Action,
			RiskLevel:  receipt.RiskLevel,
			Status:     receipt.Status,
			TargetPath: receipt.TargetPath,
			Summary:    receipt.Summary,
		})
	}
	return receipt, err
}

func (e *DesktopPrimitivesEngine) executeApprovedRedAction(ctx context.Context, pa PendingApproval) (WhiteBoxActionReceipt, error) {
	switch pa.Primitive {
	case PrimitiveFSTable:
		resolved, err := e.guard.ValidateWorkspacePath(pa.TargetPath)
		if err != nil {
			return WhiteBoxActionReceipt{
				ReceiptID:  newShortID("rcpt"),
				Timestamp:  time.Now().UTC().Format(time.RFC3339),
				Primitive:  pa.Primitive,
				Action:     pa.Action,
				RiskLevel:  RiskRed,
				Status:     "failed",
				Summary:    "审批执行前路径安全复验失败：" + err.Error(),
				TargetPath: pa.TargetPath,
				ApprovalID: pa.ID,
			}, err
		}
		switch pa.Action {
		case "write_file":
			return e.performWriteFile(resolved, argString(pa.Args, "content"), RiskRed, pa.ID)
		case "export_xlsx":
			sheetName := argString(pa.Args, "sheet_name")
			if sheetName == "" {
				sheetName = "Sheet1"
			}
			headers := argStringSlice(pa.Args, "headers")
			rows, rerr := extractXLSXRows(pa.Args["rows"], headers)
			if rerr != nil {
				return WhiteBoxActionReceipt{}, fmt.Errorf("rows 参数格式错误：%w", rerr)
			}
			rcpt, _, err := e.performExportXLSX(resolved, sheetName, headers, rows, RiskRed, pa.ID)
			return rcpt, err
		case "delete_file":
			return e.performDeleteFile(resolved, pa.ID)
		}
	case PrimitiveToolExec:
		resolvedCwd, err := e.guard.ValidateWorkspacePath(pa.TargetPath)
		if err != nil {
			return WhiteBoxActionReceipt{
				ReceiptID:  newShortID("rcpt"),
				Timestamp:  time.Now().UTC().Format(time.RFC3339),
				Primitive:  pa.Primitive,
				Action:     pa.Action,
				RiskLevel:  RiskRed,
				Status:     "failed",
				Summary:    "审批执行前工作目录安全复验失败：" + err.Error(),
				TargetPath: pa.TargetPath,
				ApprovalID: pa.ID,
			}, err
		}
		return e.performToolExec(ctx, resolvedCwd, argString(pa.Args, "command"), argStringSlice(pa.Args, "args"), argInt(pa.Args, "timeout_sec", 15), RiskRed, pa.ID)
	case PrimitiveDesktopSynergy:
		if pa.TargetPath != "" {
			if _, err := e.guard.ValidateWorkspacePath(pa.TargetPath); err != nil {
				return WhiteBoxActionReceipt{
					ReceiptID:  newShortID("rcpt"),
					Timestamp:  time.Now().UTC().Format(time.RFC3339),
					Primitive:  pa.Primitive,
					Action:     pa.Action,
					RiskLevel:  RiskRed,
					Status:     "failed",
					Summary:    "审批执行前路径安全复验失败：" + err.Error(),
					TargetPath: pa.TargetPath,
					ApprovalID: pa.ID,
				}, err
			}
		}
	}
	return WhiteBoxActionReceipt{
		ReceiptID:  newShortID("rcpt"),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Primitive:  pa.Primitive,
		Action:     pa.Action,
		RiskLevel:  RiskRed,
		Status:     "failed",
		Summary:    "不支持的红档审批动作",
		TargetPath: pa.TargetPath,
		ApprovalID: pa.ID,
	}, fmt.Errorf("unsupported approved action: %s.%s", pa.Primitive, pa.Action)
}

// ========================= D1: fs_table =========================

func (e *DesktopPrimitivesEngine) execFSTable(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	switch req.Action {
	case "list_dir":
		return e.fsListDir(req)
	case "search_files":
		return e.fsSearchFiles(req)
	case "read_file":
		return e.fsReadFile(req)
	case "summarize_table":
		return e.fsSummarizeTable(req)
	case "write_file":
		return e.fsWriteFile(req)
	case "export_xlsx":
		return e.fsExportXLSX(req)
	case "delete_file":
		return e.fsDeleteFile(req)
	default:
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("不支持的 fs_table 动作：%s", req.Action))
	}
}

func (e *DesktopPrimitivesEngine) fsListDir(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, err.Error())
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("目录不存在或不可访问：%v", err))
	}
	if !info.IsDir() {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, "目标路径不是目录")
	}

	recursive := argBool(req.Args, "recursive", false)
	maxDepth := argInt(req.Args, "max_depth", maxFSListDepth)
	if maxDepth < 0 {
		maxDepth = 0
	}
	if maxDepth > maxFSListDepth {
		maxDepth = maxFSListDepth
	}
	if !recursive {
		maxDepth = 0
	}
	limit := argInt(req.Args, "limit", maxFSListItems)
	if limit <= 0 || limit > maxFSListItems {
		limit = maxFSListItems
	}

	if req.DryRun {
		return dryRunResp(PrimitiveFSTable, req.Action, RiskGreen, resolved, fmt.Sprintf("将列出目录 %s（深度上限 %d，最多 %d 项）", resolved, maxDepth, limit))
	}

	type dirItem struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		RelPath string `json:"rel_path"`
		IsDir   bool   `json:"is_dir"`
		Size    int64  `json:"size"`
		ModTime string `json:"mod_time"`
	}
	items := make([]dirItem, 0)
	truncated := false

	_ = filepath.WalkDir(resolved, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == resolved {
			return nil
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(resolved, p)
		if rerr != nil {
			return nil
		}
		depth := strings.Count(filepath.ToSlash(rel), "/")
		if checkHardBlacklist(p) != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if depth > maxDepth {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(items) >= limit {
			truncated = true
			return fs.SkipAll
		}
		var size int64
		var modTime string
		if fi, ferr := d.Info(); ferr == nil {
			size = fi.Size()
			modTime = fi.ModTime().UTC().Format(time.RFC3339)
		}
		items = append(items, dirItem{
			Name:    d.Name(),
			Path:    p,
			RelPath: filepath.ToSlash(rel),
			IsDir:   d.IsDir(),
			Size:    size,
			ModTime: modTime,
		})
		if d.IsDir() && depth >= maxDepth {
			return filepath.SkipDir
		}
		return nil
	})

	rcpt := e.recordGreenReceipt(PrimitiveFSTable, req.Action, resolved, fmt.Sprintf("列出目录 %d 项", len(items)))
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskGreen,
		Status:    "executed",
		Data: map[string]any{
			"path":      resolved,
			"count":     len(items),
			"truncated": truncated,
			"items":     items,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) fsSearchFiles(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	query := strings.TrimSpace(argString(req.Args, "query"))
	if query == "" {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, "缺少检索关键词 query")
	}
	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, err.Error())
	}
	searchContent := argBool(req.Args, "search_content", true)
	maxResults := argInt(req.Args, "max_results", maxFSSearchResults)
	if maxResults <= 0 || maxResults > maxFSSearchResults {
		maxResults = maxFSSearchResults
	}

	if req.DryRun {
		return dryRunResp(PrimitiveFSTable, req.Action, RiskGreen, resolved, fmt.Sprintf("将在 %s 内检索关键词 %q（上限 %d 命中）", resolved, query, maxResults))
	}

	type searchHit struct {
		Path      string `json:"path"`
		RelPath   string `json:"rel_path"`
		MatchType string `json:"match_type"` // "filename" | "content"
		Line      int    `json:"line,omitempty"`
		Snippet   string `json:"snippet,omitempty"`
	}

	lowerQuery := strings.ToLower(query)
	hits := make([]searchHit, 0)
	totalDLPHits := 0

	_ = filepath.WalkDir(resolved, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == resolved {
			return nil
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if checkHardBlacklist(p) != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if len(hits) >= maxResults {
			return fs.SkipAll
		}
		rel, _ := filepath.Rel(resolved, p)
		relSlash := filepath.ToSlash(rel)

		if strings.Contains(strings.ToLower(d.Name()), lowerQuery) {
			hits = append(hits, searchHit{
				Path:      p,
				RelPath:   relSlash,
				MatchType: "filename",
			})
			if len(hits) >= maxResults {
				return fs.SkipAll
			}
		}

		if d.IsDir() || !searchContent {
			return nil
		}
		realPath, verr := e.guard.ValidateWorkspacePath(p)
		if verr != nil {
			return nil
		}
		fi, ferr := os.Stat(realPath)
		if ferr != nil || fi.IsDir() || fi.Size() > maxFSReadBytes {
			return nil
		}
		data, rerr := os.ReadFile(realPath)
		if rerr != nil || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		for idx, line := range lines {
			if strings.Contains(strings.ToLower(line), lowerQuery) {
				snippet := strings.TrimSpace(line)
				if len(snippet) > 200 {
					snippet = snippet[:200] + "..."
				}
				if req.SanitizeForAI && e.dlp != nil {
					var dh int
					snippet, dh = e.dlp.SanitizeText(snippet)
					totalDLPHits += dh
				}
				hits = append(hits, searchHit{
					Path:      p,
					RelPath:   relSlash,
					MatchType: "content",
					Line:      idx + 1,
					Snippet:   snippet,
				})
				break
			}
		}
		return nil
	})

	rcpt := e.recordGreenReceipt(PrimitiveFSTable, req.Action, resolved, fmt.Sprintf("检索关键词命中 %d 处", len(hits)))
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskGreen,
		Status:    "executed",
		DLPHits:   totalDLPHits,
		Data: map[string]any{
			"path":    resolved,
			"query":   query,
			"count":   len(hits),
			"matches": hits,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) fsReadFile(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, err.Error())
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("文件不存在或不可访问：%v", err))
	}
	if info.IsDir() {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, "目标路径是目录而非文件")
	}
	if info.Size() > maxFSReadBytes {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("文件大小 %d 字节超过读取上限 %d 字节", info.Size(), maxFSReadBytes))
	}

	if req.DryRun {
		return dryRunResp(PrimitiveFSTable, req.Action, RiskGreen, resolved, fmt.Sprintf("将读取文件 %s（%d 字节）", resolved, info.Size()))
	}

	data, err := os.ReadFile(resolved)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("读取文件失败：%v", err))
	}
	content := string(data)
	dlpHits := 0
	if req.SanitizeForAI && e.dlp != nil {
		content, dlpHits = e.dlp.SanitizeText(content)
	}

	rcpt := e.recordGreenReceipt(PrimitiveFSTable, req.Action, resolved, fmt.Sprintf("读取文件 %d 字节", len(data)))
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskGreen,
		Status:    "executed",
		DLPHits:   dlpHits,
		Data: map[string]any{
			"path":       resolved,
			"size_bytes": len(data),
			"content":    content,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) fsSummarizeTable(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	inlineContent := argString(req.Args, "content")
	format := strings.ToLower(strings.TrimSpace(argString(req.Args, "format")))

	var (
		resolved string
		rawBytes []byte
	)
	if rawPath != "" {
		var err error
		resolved, err = e.guard.ValidateWorkspacePath(rawPath)
		if err != nil {
			return failResp(PrimitiveFSTable, req.Action, RiskGreen, err.Error())
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("表格文件不存在：%v", err))
		}
		if info.Size() > maxFSReadBytes {
			return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("表格文件超过 %d 字节上限", maxFSReadBytes))
		}
		if format == "" {
			ext := strings.ToLower(filepath.Ext(resolved))
			if ext == ".json" {
				format = "json"
			} else {
				format = "csv"
			}
		}
		if req.DryRun {
			return dryRunResp(PrimitiveFSTable, req.Action, RiskGreen, resolved, fmt.Sprintf("将汇总 %s 表格：%s", strings.ToUpper(format), resolved))
		}
		rawBytes, err = os.ReadFile(resolved)
		if err != nil {
			return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("读取表格文件失败：%v", err))
		}
	} else if inlineContent != "" {
		if format == "" {
			if strings.HasPrefix(strings.TrimSpace(inlineContent), "[") {
				format = "json"
			} else {
				format = "csv"
			}
		}
		if req.DryRun {
			return dryRunResp(PrimitiveFSTable, req.Action, RiskGreen, "", fmt.Sprintf("将汇总内联 %s 表格数据（%d 字节）", strings.ToUpper(format), len(inlineContent)))
		}
		rawBytes = []byte(inlineContent)
	} else {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, "需要提供 path 或 content 参数")
	}

	headers, rows, err := parseTableData(rawBytes, format)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskGreen, fmt.Sprintf("解析表格失败：%v", err))
	}

	type numericStats struct {
		Count int     `json:"count"`
		Sum   float64 `json:"sum"`
		Avg   float64 `json:"avg"`
		Min   float64 `json:"min"`
		Max   float64 `json:"max"`
	}
	numSummary := make(map[string]numericStats)
	for colIdx, h := range headers {
		count := 0
		sum := 0.0
		minVal := math.Inf(1)
		maxVal := math.Inf(-1)
		for _, row := range rows {
			if colIdx >= len(row) {
				continue
			}
			s := strings.TrimSpace(row[colIdx])
			if s == "" {
				continue
			}
			v, perr := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
			if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			count++
			sum += v
			if v < minVal {
				minVal = v
			}
			if v > maxVal {
				maxVal = v
			}
		}
		if count > 0 {
			numSummary[h] = numericStats{
				Count: count,
				Sum:   round4(sum),
				Avg:   round4(sum / float64(count)),
				Min:   round4(minVal),
				Max:   round4(maxVal),
			}
		}
	}

	previewLimit := 10
	if len(rows) < previewLimit {
		previewLimit = len(rows)
	}
	preview := make([][]string, 0, previewLimit)
	dlpHits := 0
	for i := 0; i < previewLimit; i++ {
		cp := make([]string, len(rows[i]))
		for j, cell := range rows[i] {
			if req.SanitizeForAI && e.dlp != nil {
				var dh int
				cell, dh = e.dlp.SanitizeText(cell)
				dlpHits += dh
			}
			cp[j] = cell
		}
		preview = append(preview, cp)
	}

	rcpt := e.recordGreenReceipt(PrimitiveFSTable, req.Action, resolved, fmt.Sprintf("汇总表格：%d 列，%d 行", len(headers), len(rows)))
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskGreen,
		Status:    "executed",
		DLPHits:   dlpHits,
		Data: map[string]any{
			"path":            resolved,
			"format":          format,
			"headers":         headers,
			"total_rows":      len(rows),
			"numeric_summary": numSummary,
			"preview_rows":    preview,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) fsWriteFile(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	content := argString(req.Args, "content")
	overwriteImportant := argBool(req.Args, "overwrite_important", false)

	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, err.Error())
	}

	risk := RiskYellow
	existed := false
	var oldSize int64
	if info, serr := os.Stat(resolved); serr == nil {
		if info.IsDir() {
			return failResp(PrimitiveFSTable, req.Action, RiskYellow, "目标路径是目录，不能覆盖为文件")
		}
		existed = true
		oldSize = info.Size()
		if overwriteImportant || oldSize > redOverwriteSizeBytes {
			risk = RiskRed
		}
	}

	if req.DryRun {
		desc := fmt.Sprintf("将新建文件 %s（%d 字节）", resolved, len(content))
		if existed {
			desc = fmt.Sprintf("将覆盖文件 %s（原 %d 字节 -> 新 %d 字节）", resolved, oldSize, len(content))
		}
		return dryRunResp(PrimitiveFSTable, req.Action, risk, resolved, desc)
	}

	if risk == RiskRed {
		summary := fmt.Sprintf("覆盖重要/大文件 %s（原 %d 字节 -> 新 %d 字节）", filepath.Base(resolved), oldSize, len(content))
		pa, rcpt := e.guard.SubmitRedApproval(PrimitiveFSTable, req.Action, resolved, summary, resolved, map[string]any{
			"path":                resolved,
			"content":             content,
			"overwrite_important": overwriteImportant,
		})
		e.snapshots.RecordReceipt(rcpt)
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveFSTable,
			Action:    req.Action,
			RiskLevel: RiskRed,
			Status:    "pending_approval",
			Approval:  &pa,
			Receipt:   &rcpt,
			Data: map[string]any{
				"approval_id": pa.ID,
				"path":        resolved,
			},
		}
	}

	rcpt, err := e.performWriteFile(resolved, content, RiskYellow, "")
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, err.Error())
	}
	e.snapshots.RecordReceipt(rcpt)
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskYellow,
		Status:    "executed",
		Data: map[string]any{
			"path":        resolved,
			"bytes":       len(content),
			"snapshot_id": rcpt.SnapshotID,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) performWriteFile(resolvedPath, content, riskLevel, approvalID string) (WhiteBoxActionReceipt, error) {
	snap, err := e.snapshots.CreateFileSnapshot(PrimitiveFSTable, "write_file", resolvedPath, "写入文件 "+filepath.Base(resolvedPath))
	if err != nil {
		return WhiteBoxActionReceipt{}, fmt.Errorf("创建写入前快照失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(resolvedPath), 0o755); err != nil {
		return WhiteBoxActionReceipt{}, fmt.Errorf("创建父目录失败：%w", err)
	}
	if err := atomicWriteFile(resolvedPath, []byte(content), 0o644); err != nil {
		return WhiteBoxActionReceipt{}, fmt.Errorf("写入文件失败：%w", err)
	}

	beforeSummary := "文件不存在"
	if snap.FileExisted {
		beforeSummary = fmt.Sprintf("原文件大小 %d 字节", snap.SizeBytes)
	}
	rcpt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     PrimitiveFSTable,
		Action:        "write_file",
		RiskLevel:     riskLevel,
		Status:        "executed",
		Summary:       fmt.Sprintf("已写入文件 %s（%d 字节）", filepath.Base(resolvedPath), len(content)),
		TargetPath:    resolvedPath,
		BeforeSummary: beforeSummary,
		AfterSummary:  fmt.Sprintf("新文件大小 %d 字节", len(content)),
		SnapshotID:    snap.ID,
		ApprovalID:    approvalID,
		CanRollback:   true,
	}
	e.guard.RecordAudit(AuditEntry{
		Timestamp:  rcpt.Timestamp,
		Primitive:  rcpt.Primitive,
		Action:     rcpt.Action,
		RiskLevel:  rcpt.RiskLevel,
		Status:     rcpt.Status,
		TargetPath: rcpt.TargetPath,
		Summary:    rcpt.Summary,
	})
	return rcpt, nil
}

func (e *DesktopPrimitivesEngine) fsExportXLSX(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	if rawPath == "" {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, "缺少导出路径 path")
	}
	if !strings.HasSuffix(strings.ToLower(rawPath), ".xlsx") {
		rawPath += ".xlsx"
	}
	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, err.Error())
	}

	sheetName := argString(req.Args, "sheet_name")
	if sheetName == "" {
		sheetName = "Sheet1"
	}
	headers := argStringSlice(req.Args, "headers")
	rows, err := extractXLSXRows(req.Args["rows"], headers)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, fmt.Sprintf("rows 参数格式错误：%v", err))
	}

	overwriteImportant := argBool(req.Args, "overwrite_important", false)
	risk := RiskYellow
	existed := false
	var oldSize int64
	if info, serr := os.Stat(resolved); serr == nil {
		if info.IsDir() {
			return failResp(PrimitiveFSTable, req.Action, RiskYellow, "目标路径是目录，不能覆盖为 .xlsx 文件")
		}
		existed = true
		oldSize = info.Size()
		if overwriteImportant || oldSize > redOverwriteSizeBytes {
			risk = RiskRed
		}
	}

	if req.DryRun {
		desc := fmt.Sprintf("将导出 .xlsx 表格 %s（%d 列，%d 行）", resolved, len(headers), len(rows))
		if existed {
			desc = fmt.Sprintf("将覆盖 .xlsx 表格 %s（原 %d 字节，%d 列，%d 行）", resolved, oldSize, len(headers), len(rows))
		}
		return dryRunResp(PrimitiveFSTable, req.Action, risk, resolved, desc)
	}

	if risk == RiskRed {
		summary := fmt.Sprintf("覆盖重要/大表格文件 %s（原 %d 字节）", filepath.Base(resolved), oldSize)
		pa, rcpt := e.guard.SubmitRedApproval(PrimitiveFSTable, req.Action, resolved, summary, resolved, map[string]any{
			"path":                resolved,
			"sheet_name":          sheetName,
			"headers":             headers,
			"rows":                rows,
			"overwrite_important": overwriteImportant,
		})
		e.snapshots.RecordReceipt(rcpt)
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveFSTable,
			Action:    req.Action,
			RiskLevel: RiskRed,
			Status:    "pending_approval",
			Approval:  &pa,
			Receipt:   &rcpt,
			Data: map[string]any{
				"approval_id": pa.ID,
				"path":        resolved,
			},
		}
	}

	rcpt, xlsxLen, err := e.performExportXLSX(resolved, sheetName, headers, rows, RiskYellow, "")
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskYellow, err.Error())
	}
	e.snapshots.RecordReceipt(rcpt)

	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskYellow,
		Status:    "executed",
		Data: map[string]any{
			"path":        resolved,
			"rows":        len(rows),
			"bytes":       xlsxLen,
			"snapshot_id": rcpt.SnapshotID,
		},
		Receipt: &rcpt,
	}
}

func (e *DesktopPrimitivesEngine) performExportXLSX(resolved, sheetName string, headers []string, rows [][]any, riskLevel, approvalID string) (WhiteBoxActionReceipt, int, error) {
	xlsxBytes, err := buildXLSXBytes(sheetName, headers, rows)
	if err != nil {
		return WhiteBoxActionReceipt{}, 0, fmt.Errorf("生成 .xlsx 失败：%w", err)
	}

	snap, err := e.snapshots.CreateFileSnapshot(PrimitiveFSTable, "export_xlsx", resolved, "导出表格 "+filepath.Base(resolved))
	if err != nil {
		return WhiteBoxActionReceipt{}, 0, fmt.Errorf("创建导出前快照失败：%w", err)
	}
	if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
		return WhiteBoxActionReceipt{}, 0, fmt.Errorf("创建父目录失败：%w", err)
	}
	if err := atomicWriteFile(resolved, xlsxBytes, 0o644); err != nil {
		return WhiteBoxActionReceipt{}, 0, fmt.Errorf("写入 .xlsx 文件失败：%w", err)
	}

	beforeSummary := "文件不存在"
	if snap.FileExisted {
		beforeSummary = fmt.Sprintf("原文件大小 %d 字节", snap.SizeBytes)
	}
	rcpt := WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     PrimitiveFSTable,
		Action:        "export_xlsx",
		RiskLevel:     riskLevel,
		Status:        "executed",
		Summary:       fmt.Sprintf("已导出 .xlsx：%s（%d 行）", filepath.Base(resolved), len(rows)),
		TargetPath:    resolved,
		BeforeSummary: beforeSummary,
		AfterSummary:  fmt.Sprintf("已写入 %d 字节", len(xlsxBytes)),
		SnapshotID:    snap.ID,
		ApprovalID:    approvalID,
		CanRollback:   true,
	}
	e.guard.RecordAudit(AuditEntry{
		Timestamp:  rcpt.Timestamp,
		Primitive:  rcpt.Primitive,
		Action:     rcpt.Action,
		RiskLevel:  rcpt.RiskLevel,
		Status:     rcpt.Status,
		TargetPath: rcpt.TargetPath,
		Summary:    rcpt.Summary,
	})
	return rcpt, len(xlsxBytes), nil
}

func (e *DesktopPrimitivesEngine) fsDeleteFile(req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	rawPath := argString(req.Args, "path")
	resolved, err := e.guard.ValidateWorkspacePath(rawPath)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskRed, err.Error())
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return failResp(PrimitiveFSTable, req.Action, RiskRed, fmt.Sprintf("待删除文件不存在：%v", err))
	}
	if info.IsDir() {
		return failResp(PrimitiveFSTable, req.Action, RiskRed, "不支持直接删除目录，仅允许删除单个文件")
	}

	if req.DryRun {
		return dryRunResp(PrimitiveFSTable, req.Action, RiskRed, resolved, fmt.Sprintf("将申请红档审批删除文件 %s（%d 字节）", resolved, info.Size()))
	}

	summary := fmt.Sprintf("删除文件 %s（%d 字节）", filepath.Base(resolved), info.Size())
	pa, rcpt := e.guard.SubmitRedApproval(PrimitiveFSTable, "delete_file", resolved, summary, resolved, map[string]any{
		"path": resolved,
	})
	e.snapshots.RecordReceipt(rcpt)

	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveFSTable,
		Action:    req.Action,
		RiskLevel: RiskRed,
		Status:    "pending_approval",
		Approval:  &pa,
		Receipt:   &rcpt,
		Data: map[string]any{
			"approval_id": pa.ID,
			"path":        resolved,
		},
	}
}

func (e *DesktopPrimitivesEngine) performDeleteFile(resolvedPath, approvalID string) (WhiteBoxActionReceipt, error) {
	snap, err := e.snapshots.CreateFileSnapshot(PrimitiveFSTable, "delete_file", resolvedPath, "删除文件 "+filepath.Base(resolvedPath))
	if err != nil {
		return WhiteBoxActionReceipt{}, fmt.Errorf("删除前创建可撤回快照失败：%w", err)
	}
	if err := os.Remove(resolvedPath); err != nil {
		return WhiteBoxActionReceipt{}, fmt.Errorf("删除文件失败：%w", err)
	}
	return WhiteBoxActionReceipt{
		ReceiptID:     newShortID("rcpt"),
		Timestamp:     time.Now().UTC().Format(time.RFC3339),
		Primitive:     PrimitiveFSTable,
		Action:        "delete_file",
		RiskLevel:     RiskRed,
		Status:        "executed",
		Summary:       fmt.Sprintf("已批准并删除文件 %s（已自动留存可撤回快照）", filepath.Base(resolvedPath)),
		TargetPath:    resolvedPath,
		BeforeSummary: fmt.Sprintf("原文件大小 %d 字节", snap.SizeBytes),
		AfterSummary:  "文件已删除，可通过快照一键恢复",
		SnapshotID:    snap.ID,
		ApprovalID:    approvalID,
		CanRollback:   true,
	}, nil
}

// ========================= D2: tool_exec =========================

var reSafeBinaryName = regexp.MustCompile(`^[A-Za-z0-9._\-]+$`)

func (e *DesktopPrimitivesEngine) execToolExec(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	if req.Action != "" && req.Action != "run" {
		return failResp(PrimitiveToolExec, req.Action, RiskGreen, fmt.Sprintf("不支持的 tool_exec 动作：%s", req.Action))
	}
	command := strings.TrimSpace(argString(req.Args, "command"))
	args := argStringSlice(req.Args, "args")
	rawCwd := argString(req.Args, "cwd")
	timeoutSec := argInt(req.Args, "timeout_sec", int(defaultToolExecTimeout.Seconds()))
	if timeoutSec <= 0 {
		timeoutSec = int(defaultToolExecTimeout.Seconds())
	}
	if timeoutSec > int(maxToolExecTimeout.Seconds()) {
		timeoutSec = int(maxToolExecTimeout.Seconds())
	}

	resolvedCwd, err := e.guard.ValidateWorkspacePath(rawCwd)
	if err != nil {
		return failResp(PrimitiveToolExec, "run", RiskGreen, fmt.Sprintf("工作目录校验失败：%v", err))
	}
	info, err := os.Stat(resolvedCwd)
	if err != nil || !info.IsDir() {
		return failResp(PrimitiveToolExec, "run", RiskGreen, "cwd 必须是已存在的授权目录")
	}

	risk, err := classifyToolExecCommand(command, args)
	if err != nil {
		return failResp(PrimitiveToolExec, "run", RiskRed, err.Error())
	}

	cmdDesc := command
	if len(args) > 0 {
		cmdDesc = command + " " + strings.Join(args, " ")
	}
	if req.DryRun {
		return dryRunResp(PrimitiveToolExec, "run", risk, resolvedCwd, fmt.Sprintf("将在 %s 执行白名单命令：%s", resolvedCwd, cmdDesc))
	}

	if risk == RiskRed {
		summary := fmt.Sprintf("在工作区执行高危命令：%s", cmdDesc)
		pa, rcpt := e.guard.SubmitRedApproval(PrimitiveToolExec, "run", resolvedCwd, summary, resolvedCwd, map[string]any{
			"command":     command,
			"args":        args,
			"cwd":         resolvedCwd,
			"timeout_sec": timeoutSec,
		})
		e.snapshots.RecordReceipt(rcpt)
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveToolExec,
			Action:    "run",
			RiskLevel: RiskRed,
			Status:    "pending_approval",
			Approval:  &pa,
			Receipt:   &rcpt,
			Data: map[string]any{
				"approval_id": pa.ID,
				"command":     command,
				"args":        args,
				"cwd":         resolvedCwd,
			},
		}
	}

	rcpt, runErr := e.performToolExec(ctx, resolvedCwd, command, args, timeoutSec, RiskGreen, "")
	e.snapshots.RecordReceipt(rcpt)

	stdout, _ := rcpt.Detail["stdout"].(string)
	stderr, _ := rcpt.Detail["stderr"].(string)
	dlpHits := 0
	if req.SanitizeForAI && e.dlp != nil {
		var h1, h2 int
		stdout, h1 = e.dlp.SanitizeText(stdout)
		stderr, h2 = e.dlp.SanitizeText(stderr)
		dlpHits = h1 + h2
	}

	data := map[string]any{
		"command":   command,
		"args":      args,
		"cwd":       resolvedCwd,
		"stdout":    stdout,
		"stderr":    stderr,
		"exit_code": rcpt.Detail["exit_code"],
		"truncated": rcpt.Detail["truncated"],
	}
	if runErr != nil {
		return DesktopPrimitiveResponse{
			OK:        false,
			Primitive: PrimitiveToolExec,
			Action:    "run",
			RiskLevel: RiskGreen,
			Status:    "failed",
			DLPHits:   dlpHits,
			Data:      data,
			Receipt:   &rcpt,
			Error:     runErr.Error(),
		}
	}
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveToolExec,
		Action:    "run",
		RiskLevel: RiskGreen,
		Status:    "executed",
		DLPHits:   dlpHits,
		Data:      data,
		Receipt:   &rcpt,
	}
}

func classifyToolExecCommand(command string, args []string) (string, error) {
	cmdLower := strings.ToLower(strings.TrimSpace(command))
	if cmdLower == "" {
		return "", errors.New("command 不能为空")
	}
	// Explicitly block shells and path-qualified executables.
	if strings.ContainsAny(cmdLower, `/\`) {
		return "", fmt.Errorf("禁止使用路径形式的可执行文件：%s", command)
	}
	switch cmdLower {
	case "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe", "sh", "bash", "zsh", "wscript", "cscript":
		return "", fmt.Errorf("安全护栏禁止执行 Shell 解释器：%s", command)
	}

	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return "", errors.New("命令参数包含非法空字节")
		}
		if hasParentTraversalSegment(a) {
			return "", fmt.Errorf("命令参数包含非法路径穿越：%s", a)
		}
		if err := checkHardBlacklist(a); err != nil {
			return "", fmt.Errorf("命令参数命中敏感黑名单：%v", err)
		}
	}

	switch cmdLower {
	case "git":
		if len(args) == 0 {
			return "", errors.New("git 命令必须指定子命令")
		}
		dangerousGitFlags := []string{
			"--config-env", "--no-index", "--output", "--ext-diff", "--textconv",
			"--paginate", "--git-dir", "--work-tree", "--exec-path",
			"--upload-pack", "--receive-pack", "--ssh-command",
		}
		for _, a := range args {
			trimmed := strings.TrimSpace(a)
			al := strings.ToLower(trimmed)
			if isAbsOrRootedPathArg(trimmed) {
				return "", fmt.Errorf("git 命令禁止传入绝对路径参数：%s", a)
			}
			if eq := strings.IndexByte(trimmed, '='); eq >= 0 {
				if isAbsOrRootedPathArg(strings.TrimSpace(trimmed[eq+1:])) {
					return "", fmt.Errorf("git 命令禁止在参数值中传入绝对路径：%s", a)
				}
			}
			// Block -c, -C, and attached forms like -cfoo=bar or -Cdir.
			if strings.HasPrefix(al, "-c") {
				return "", fmt.Errorf("禁止传递危险 git 参数：%s", a)
			}
			for _, f := range dangerousGitFlags {
				if al == f || strings.HasPrefix(al, f+"=") {
					return "", fmt.Errorf("禁止传递危险 git 覆盖参数：%s", a)
				}
			}
		}
		sub := strings.ToLower(strings.TrimSpace(args[0]))
		switch sub {
		case "status", "log", "diff", "rev-parse":
			return RiskGreen, nil
		case "branch":
			readOnlyBranchFlags := map[string]struct{}{
				"-a": {}, "--all": {}, "-r": {}, "--remotes": {},
				"-v": {}, "-vv": {}, "--list": {}, "--show-current": {}, "--no-color": {},
			}
			for _, a := range args[1:] {
				trimmed := strings.TrimSpace(a)
				if _, ok := readOnlyBranchFlags[trimmed]; !ok {
					return "", fmt.Errorf("git branch 仅允许纯只读参数，已拦截：%s", a)
				}
			}
			return RiskGreen, nil
		case "add", "commit", "checkout", "reset":
			return RiskRed, nil
		default:
			return "", fmt.Errorf("git 子命令不在白名单内：%s", sub)
		}
	case "go":
		if len(args) == 0 {
			return "", errors.New("go 命令必须指定子命令")
		}
		forbiddenGoFlags := map[string]struct{}{
			"exec": {}, "toolexec": {}, "vettool": {}, "o": {}, "c": {},
			"overlay": {}, "modfile": {}, "pkgdir": {}, "work": {},
			"ldflags": {}, "gcflags": {}, "asmflags": {}, "gccgoflags": {},
		}
		for _, a := range args {
			trimmed := strings.TrimSpace(a)
			if isAbsOrRootedPathArg(trimmed) {
				return "", fmt.Errorf("go 命令禁止传入绝对路径参数：%s", a)
			}
			if strings.HasPrefix(trimmed, "-") {
				flagPart := strings.TrimPrefix(trimmed, "--")
				if flagPart == trimmed {
					flagPart = strings.TrimPrefix(trimmed, "-")
				}
				if eq := strings.IndexByte(flagPart, '='); eq >= 0 {
					valPart := strings.TrimSpace(flagPart[eq+1:])
					if isAbsOrRootedPathArg(valPart) {
						return "", fmt.Errorf("go 命令禁止在参数值中传入绝对路径：%s", a)
					}
					flagPart = flagPart[:eq]
				}
				if _, blocked := forbiddenGoFlags[strings.ToLower(flagPart)]; blocked {
					return "", fmt.Errorf("go 命令禁止传递高危参数：%s", a)
				}
			}
		}
		sub := strings.ToLower(strings.TrimSpace(args[0]))
		switch sub {
		case "version", "vet", "test":
			return RiskGreen, nil
		case "build", "run":
			return RiskRed, nil
		default:
			return "", fmt.Errorf("go 子命令不在白名单内：%s", sub)
		}
	case "python", "python3", "node":
		if len(args) == 1 && args[0] == "--version" {
			return RiskGreen, nil
		}
		return "", fmt.Errorf("%s 仅允许执行 --version 只读查询", cmdLower)
	case "where":
		if len(args) == 1 && reSafeBinaryName.MatchString(args[0]) {
			return RiskGreen, nil
		}
		return "", errors.New("where 仅允许传入单个安全命令名")
	default:
		return "", fmt.Errorf("命令不在安全白名单内：%s", command)
	}
}

func isAbsOrRootedPathArg(s string) bool {
	if s == "" {
		return false
	}
	return filepath.IsAbs(s) || strings.HasPrefix(s, "/") || strings.HasPrefix(s, `\`)
}

func hasParentTraversalSegment(arg string) bool {
	check := func(s string) bool {
		parts := strings.FieldsFunc(s, func(r rune) bool {
			return r == '/' || r == '\\'
		})
		for _, p := range parts {
			if p == ".." {
				return true
			}
		}
		return false
	}
	if check(arg) {
		return true
	}
	if eq := strings.IndexByte(arg, '='); eq >= 0 {
		return check(arg[eq+1:])
	}
	return false
}

func (e *DesktopPrimitivesEngine) performToolExec(ctx context.Context, resolvedCwd, command string, args []string, timeoutSec int, riskLevel, approvalID string) (WhiteBoxActionReceipt, error) {
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	cmd := exec.CommandContext(runCtx, command, args...)
	cmd.Dir = resolvedCwd
	applyNoWindowSysProcAttr(cmd)

	stdoutBuf := &boundedOutputBuffer{max: maxToolExecOutputBytes}
	stderrBuf := &boundedOutputBuffer{max: maxToolExecOutputBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	status := "executed"
	summary := fmt.Sprintf("执行 %s 成功（退出码 %d）", command, exitCode)
	if err != nil {
		status = "failed"
		summary = fmt.Sprintf("执行 %s 失败（退出码 %d）", command, exitCode)
	}

	rcpt := WhiteBoxActionReceipt{
		ReceiptID:  newShortID("rcpt"),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Primitive:  PrimitiveToolExec,
		Action:     "run",
		RiskLevel:  riskLevel,
		Status:     status,
		Summary:    summary,
		TargetPath: resolvedCwd,
		ApprovalID: approvalID,
		Detail: map[string]any{
			"command":   command,
			"args":      args,
			"exit_code": exitCode,
			"stdout":    stdoutBuf.String(),
			"stderr":    stderrBuf.String(),
			"truncated": stdoutBuf.truncated || stderrBuf.truncated,
		},
	}
	e.guard.RecordAudit(AuditEntry{
		Timestamp:  rcpt.Timestamp,
		Primitive:  rcpt.Primitive,
		Action:     rcpt.Action,
		RiskLevel:  rcpt.RiskLevel,
		Status:     rcpt.Status,
		TargetPath: rcpt.TargetPath,
		Summary:    rcpt.Summary,
	})
	return rcpt, err
}

// ========================= D3: desktop_synergy =========================

func (e *DesktopPrimitivesEngine) execDesktopSynergy(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	e.mu.RLock()
	readClip := e.readClipboardFn
	writeClip := e.writeClipboardFn
	notifyTray := e.notifyTrayFn
	openPath := e.openPathFn
	e.mu.RUnlock()

	switch req.Action {
	case "clipboard_read":
		if req.DryRun {
			return dryRunResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, "", "将读取系统剪贴板文本")
		}
		if readClip == nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, "剪贴板读取器未初始化")
		}
		text, err := readClip()
		if err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, err.Error())
		}
		dlpHits := 0
		if req.SanitizeForAI && e.dlp != nil {
			text, dlpHits = e.dlp.SanitizeText(text)
		}
		rcpt := e.recordGreenReceipt(PrimitiveDesktopSynergy, req.Action, "", fmt.Sprintf("读取剪贴板（%d 字节）", len(text)))
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveDesktopSynergy,
			Action:    req.Action,
			RiskLevel: RiskGreen,
			Status:    "executed",
			DLPHits:   dlpHits,
			Data: map[string]any{
				"text": text,
			},
			Receipt: &rcpt,
		}

	case "clipboard_write":
		text := argString(req.Args, "text")
		if req.DryRun {
			return dryRunResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, "", fmt.Sprintf("将先快照原剪贴板，再写入 %d 字节文本", len(text)))
		}
		if writeClip == nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, "剪贴板写入器未初始化")
		}
		prev := ""
		if readClip != nil {
			if p, err := readClip(); err == nil {
				prev = p
			}
		}
		snap, err := e.snapshots.CreateClipboardSnapshot(PrimitiveDesktopSynergy, req.Action, prev, "写入系统剪贴板")
		if err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, fmt.Sprintf("创建剪贴板快照失败：%v", err))
		}
		if err := writeClip(text); err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, err.Error())
		}
		rcpt := WhiteBoxActionReceipt{
			ReceiptID:     newShortID("rcpt"),
			Timestamp:     time.Now().UTC().Format(time.RFC3339),
			Primitive:     PrimitiveDesktopSynergy,
			Action:        req.Action,
			RiskLevel:     RiskYellow,
			Status:        "executed",
			Summary:       fmt.Sprintf("已写入剪贴板（%d 字节，支持一键撤回）", len(text)),
			BeforeSummary: fmt.Sprintf("原剪贴板 %d 字节", len(prev)),
			AfterSummary:  fmt.Sprintf("新剪贴板 %d 字节", len(text)),
			SnapshotID:    snap.ID,
			CanRollback:   true,
		}
		e.snapshots.RecordReceipt(rcpt)
		e.guard.RecordAudit(AuditEntry{
			Timestamp: rcpt.Timestamp,
			Primitive: rcpt.Primitive,
			Action:    rcpt.Action,
			RiskLevel: rcpt.RiskLevel,
			Status:    rcpt.Status,
			Summary:   rcpt.Summary,
		})
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveDesktopSynergy,
			Action:    req.Action,
			RiskLevel: RiskYellow,
			Status:    "executed",
			Data: map[string]any{
				"bytes":       len(text),
				"snapshot_id": snap.ID,
			},
			Receipt: &rcpt,
		}

	case "notify_tray":
		title := argString(req.Args, "title")
		message := argString(req.Args, "message")
		if title == "" {
			title = "成蹊 CairnOS 电脑助手"
		}
		if req.DryRun {
			return dryRunResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, "", fmt.Sprintf("将发送托盘通知：%s", title))
		}
		if notifyTray != nil {
			if err := notifyTray(title, message); err != nil {
				return failResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, err.Error())
			}
		}
		rcpt := e.recordGreenReceipt(PrimitiveDesktopSynergy, req.Action, "", "已发送托盘通知："+title)
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveDesktopSynergy,
			Action:    req.Action,
			RiskLevel: RiskGreen,
			Status:    "executed",
			Data: map[string]any{
				"title":   title,
				"message": message,
			},
			Receipt: &rcpt,
		}

	case "open_workspace_item":
		rawPath := argString(req.Args, "path")
		resolved, err := e.guard.ValidateWorkspacePath(rawPath)
		if err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, err.Error())
		}
		if _, err := os.Stat(resolved); err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, fmt.Sprintf("目标路径不存在：%v", err))
		}
		if req.DryRun {
			return dryRunResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, resolved, "将在本机打开授权工作区项目："+resolved)
		}
		if openPath == nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, "本机打开器未初始化")
		}
		if err := openPath(resolved); err != nil {
			return failResp(PrimitiveDesktopSynergy, req.Action, RiskYellow, err.Error())
		}
		rcpt := WhiteBoxActionReceipt{
			ReceiptID:  newShortID("rcpt"),
			Timestamp:  time.Now().UTC().Format(time.RFC3339),
			Primitive:  PrimitiveDesktopSynergy,
			Action:     req.Action,
			RiskLevel:  RiskYellow,
			Status:     "executed",
			Summary:    "已打开工作区项目：" + filepath.Base(resolved),
			TargetPath: resolved,
		}
		e.snapshots.RecordReceipt(rcpt)
		e.guard.RecordAudit(AuditEntry{
			Timestamp:  rcpt.Timestamp,
			Primitive:  rcpt.Primitive,
			Action:     rcpt.Action,
			RiskLevel:  rcpt.RiskLevel,
			Status:     rcpt.Status,
			TargetPath: rcpt.TargetPath,
			Summary:    rcpt.Summary,
		})
		return DesktopPrimitiveResponse{
			OK:        true,
			Primitive: PrimitiveDesktopSynergy,
			Action:    req.Action,
			RiskLevel: RiskYellow,
			Status:    "executed",
			Data: map[string]any{
				"path": resolved,
			},
			Receipt: &rcpt,
		}

	default:
		return failResp(PrimitiveDesktopSynergy, req.Action, RiskGreen, fmt.Sprintf("不支持的 desktop_synergy 动作：%s", req.Action))
	}
}

// ========================= D4: recipe_run (cairn.desktop.skill/v1) =========================

var reRecipeStepVar = regexp.MustCompile(`\{\{steps\.([A-Za-z0-9_\-]+)\.([A-Za-z0-9_.\-]+)\}\}`)

func (e *DesktopPrimitivesEngine) execRecipeRun(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	recipe, err := parseDesktopRecipe(req.Args["recipe"])
	if err != nil {
		return failResp(PrimitiveRecipeRun, "run", RiskYellow, err.Error())
	}
	if recipe.Schema != DesktopSkillSchemaV1 {
		return failResp(PrimitiveRecipeRun, "run", RiskYellow, fmt.Sprintf("配方 schema 必须为 %s（当前为 %q）", DesktopSkillSchemaV1, recipe.Schema))
	}
	if len(recipe.Steps) == 0 {
		return failResp(PrimitiveRecipeRun, "run", RiskYellow, "配方至少需要包含 1 个步骤")
	}
	if len(recipe.Steps) > maxRecipeSteps {
		return failResp(PrimitiveRecipeRun, "run", RiskYellow, fmt.Sprintf("配方步骤数 %d 超过上限 %d", len(recipe.Steps), maxRecipeSteps))
	}

	seenIDs := make(map[string]struct{}, len(recipe.Steps))
	for i, step := range recipe.Steps {
		if strings.TrimSpace(step.ID) == "" {
			return failResp(PrimitiveRecipeRun, "run", RiskYellow, fmt.Sprintf("第 %d 步缺少 id", i+1))
		}
		if _, dup := seenIDs[step.ID]; dup {
			return failResp(PrimitiveRecipeRun, "run", RiskYellow, fmt.Sprintf("配方存在重复步骤 id：%s", step.ID))
		}
		seenIDs[step.ID] = struct{}{}
		if step.Primitive == PrimitiveRecipeRun {
			return failResp(PrimitiveRecipeRun, "run", RiskYellow, "禁止在配方内嵌套 recipe_run")
		}
	}

	stepOutputs := make(map[string]map[string]any, len(recipe.Steps))
	stepResults := make([]map[string]any, 0, len(recipe.Steps))
	highestRisk := RiskGreen

	for _, step := range recipe.Steps {
		resolvedArgs := resolveRecipeArgs(step.Args, stepOutputs)
		subResp := e.Execute(ctx, DesktopPrimitiveRequest{
			Primitive:     step.Primitive,
			Action:        step.Action,
			Args:          resolvedArgs,
			DryRun:        req.DryRun,
			SanitizeForAI: req.SanitizeForAI,
		})
		highestRisk = maxRiskLevel(highestRisk, subResp.RiskLevel)

		stepRec := map[string]any{
			"id":         step.ID,
			"primitive":  step.Primitive,
			"action":     step.Action,
			"risk_level": subResp.RiskLevel,
			"status":     subResp.Status,
			"ok":         subResp.OK,
		}
		if subResp.Error != "" {
			stepRec["error"] = subResp.Error
		}
		if subResp.Receipt != nil {
			stepRec["summary"] = subResp.Receipt.Summary
			stepRec["target_path"] = subResp.Receipt.TargetPath
			stepRec["snapshot_id"] = subResp.Receipt.SnapshotID
		}
		if subResp.Data != nil {
			stepOutputs[step.ID] = subResp.Data
		}
		stepResults = append(stepResults, stepRec)

		if !req.DryRun && subResp.Status == "pending_approval" {
			return DesktopPrimitiveResponse{
				OK:        true,
				Primitive: PrimitiveRecipeRun,
				Action:    "run",
				RiskLevel: RiskRed,
				Status:    "pending_approval",
				Approval:  subResp.Approval,
				Receipt:   subResp.Receipt,
				Data: map[string]any{
					"recipe_name":     recipe.Name,
					"halted_step_id":  step.ID,
					"completed_steps": stepResults,
				},
			}
		}
		if !subResp.OK {
			return DesktopPrimitiveResponse{
				OK:        false,
				Primitive: PrimitiveRecipeRun,
				Action:    "run",
				RiskLevel: highestRisk,
				Status:    "failed",
				Error:     fmt.Sprintf("步骤 %s 执行失败：%s", step.ID, subResp.Error),
				Data: map[string]any{
					"recipe_name":    recipe.Name,
					"failed_step_id": step.ID,
					"steps":          stepResults,
				},
			}
		}
	}

	status := "executed"
	summary := fmt.Sprintf("配方 %q 执行完成（共 %d 步）", recipe.Name, len(stepResults))
	if req.DryRun {
		status = "dry_run"
		summary = fmt.Sprintf("配方 %q Dry-Run 预览完成（共 %d 步，最高风险：%s）", recipe.Name, len(stepResults), highestRisk)
	}
	rcpt := WhiteBoxActionReceipt{
		ReceiptID: newShortID("rcpt"),
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Primitive: PrimitiveRecipeRun,
		Action:    "run",
		RiskLevel: highestRisk,
		Status:    status,
		Summary:   summary,
	}
	if !req.DryRun {
		e.snapshots.RecordReceipt(rcpt)
		e.guard.RecordAudit(AuditEntry{
			Timestamp: rcpt.Timestamp,
			Primitive: rcpt.Primitive,
			Action:    rcpt.Action,
			RiskLevel: rcpt.RiskLevel,
			Status:    rcpt.Status,
			Summary:   rcpt.Summary,
		})
	}

	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: PrimitiveRecipeRun,
		Action:    "run",
		RiskLevel: highestRisk,
		Status:    status,
		Data: map[string]any{
			"recipe_name":  recipe.Name,
			"schema":       recipe.Schema,
			"highest_risk": highestRisk,
			"steps":        stepResults,
		},
		Receipt: &rcpt,
	}
}

func parseDesktopRecipe(raw any) (DesktopRecipe, error) {
	if raw == nil {
		return DesktopRecipe{}, errors.New("缺少 recipe 参数")
	}
	switch v := raw.(type) {
	case DesktopRecipe:
		return v, nil
	case *DesktopRecipe:
		if v == nil {
			return DesktopRecipe{}, errors.New("recipe 不能为空")
		}
		return *v, nil
	case string:
		var r DesktopRecipe
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return DesktopRecipe{}, fmt.Errorf("解析配方 JSON 失败：%w", err)
		}
		return r, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return DesktopRecipe{}, fmt.Errorf("序列化配方参数失败：%w", err)
		}
		var r DesktopRecipe
		if err := json.Unmarshal(b, &r); err != nil {
			return DesktopRecipe{}, fmt.Errorf("解析配方对象失败：%w", err)
		}
		return r, nil
	}
}

func resolveRecipeArgs(args map[string]any, stepOutputs map[string]map[string]any) map[string]any {
	if args == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = resolveTemplateValue(v, stepOutputs)
	}
	return out
}

func resolveTemplateValue(val any, stepOutputs map[string]map[string]any) any {
	switch t := val.(type) {
	case string:
		return reRecipeStepVar.ReplaceAllStringFunc(t, func(m string) string {
			sub := reRecipeStepVar.FindStringSubmatch(m)
			if len(sub) != 3 {
				return m
			}
			stepData, ok := stepOutputs[sub[1]]
			if !ok {
				return m
			}
			resolved, found := lookupNestedField(stepData, sub[2])
			if !found {
				return m
			}
			return fmt.Sprintf("%v", resolved)
		})
	case []any:
		cp := make([]any, len(t))
		for i, item := range t {
			cp[i] = resolveTemplateValue(item, stepOutputs)
		}
		return cp
	case map[string]any:
		return resolveRecipeArgs(t, stepOutputs)
	default:
		return val
	}
}

func lookupNestedField(data map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	var curr any = data
	for _, p := range parts {
		m, ok := curr.(map[string]any)
		if !ok {
			return nil, false
		}
		v, exists := m[p]
		if !exists {
			return nil, false
		}
		curr = v
	}
	return curr, true
}

func maxRiskLevel(a, b string) string {
	rank := func(r string) int {
		switch r {
		case RiskRed:
			return 3
		case RiskYellow:
			return 2
		default:
			return 1
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	if a == "" {
		return RiskGreen
	}
	return a
}

// ========================= Pure Go Stdlib .xlsx Generator =========================

func buildXLSXBytes(sheetName string, headers []string, rows [][]any) ([]byte, error) {
	cleanSheet := sanitizeXLSXSheetName(sheetName)
	var sheetXML bytes.Buffer
	sheetXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheetXML.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)

	rowNum := 1
	if len(headers) > 0 {
		sheetXML.WriteString(fmt.Sprintf(`<row r="%d">`, rowNum))
		for colIdx, h := range headers {
			ref := excelCellRef(colIdx+1, rowNum)
			writeInlineStringCell(&sheetXML, ref, h)
		}
		sheetXML.WriteString(`</row>`)
		rowNum++
	}

	for _, row := range rows {
		sheetXML.WriteString(fmt.Sprintf(`<row r="%d">`, rowNum))
		for colIdx, cell := range row {
			ref := excelCellRef(colIdx+1, rowNum)
			if numStr, ok := formatExcelNumber(cell); ok {
				sheetXML.WriteString(fmt.Sprintf(`<c r="%s"><v>%s</v></c>`, ref, numStr))
			} else if cell != nil {
				writeInlineStringCell(&sheetXML, ref, fmt.Sprintf("%v", cell))
			}
		}
		sheetXML.WriteString(`</row>`)
		rowNum++
	}
	sheetXML.WriteString(`</sheetData></worksheet>`)

	var workbookXML bytes.Buffer
	workbookXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	workbookXML.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="`)
	_ = xml.EscapeText(&workbookXML, []byte(cleanSheet))
	workbookXML.WriteString(`" sheetId="1" r:id="rId1"/></sheets></workbook>`)

	const contentTypesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
		`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
		`</Types>`

	const rootRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`

	const workbookRelsXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>` +
		`</Relationships>`

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	files := []struct {
		name string
		body []byte
	}{
		{"[Content_Types].xml", []byte(contentTypesXML)},
		{"_rels/.rels", []byte(rootRelsXML)},
		{"xl/workbook.xml", workbookXML.Bytes()},
		{"xl/_rels/workbook.xml.rels", []byte(workbookRelsXML)},
		{"xl/worksheets/sheet1.xml", sheetXML.Bytes()},
	}
	for _, f := range files {
		w, err := zw.Create(f.name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := w.Write(f.body); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return zipBuf.Bytes(), nil
}

func writeInlineStringCell(buf *bytes.Buffer, ref, val string) {
	buf.WriteString(fmt.Sprintf(`<c r="%s" t="inlineStr"><is><t>`, ref))
	_ = xml.EscapeText(buf, []byte(val))
	buf.WriteString(`</t></is></c>`)
}

func formatExcelNumber(v any) (string, bool) {
	switch n := v.(type) {
	case int:
		return strconv.Itoa(n), true
	case int8:
		return strconv.FormatInt(int64(n), 10), true
	case int16:
		return strconv.FormatInt(int64(n), 10), true
	case int32:
		return strconv.FormatInt(int64(n), 10), true
	case int64:
		return strconv.FormatInt(n, 10), true
	case uint:
		return strconv.FormatUint(uint64(n), 10), true
	case uint32:
		return strconv.FormatUint(uint64(n), 10), true
	case uint64:
		return strconv.FormatUint(n, 10), true
	case float32:
		if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
			return "", false
		}
		return strconv.FormatFloat(float64(n), 'f', -1, 32), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return "", false
		}
		return strconv.FormatFloat(n, 'f', -1, 64), true
	case json.Number:
		if _, err := n.Float64(); err == nil {
			return n.String(), true
		}
	}
	return "", false
}

func excelCellRef(col1Based, row1Based int) string {
	var letters []byte
	c := col1Based
	for c > 0 {
		c--
		letters = append(letters, byte('A'+(c%26)))
		c /= 26
	}
	for i, j := 0, len(letters)-1; i < j; i, j = i+1, j-1 {
		letters[i], letters[j] = letters[j], letters[i]
	}
	return fmt.Sprintf("%s%d", string(letters), row1Based)
}

func sanitizeXLSXSheetName(name string) string {
	s := strings.TrimSpace(name)
	for _, bad := range []string{":", `\`, "/", "?", "*", "[", "]"} {
		s = strings.ReplaceAll(s, bad, "_")
	}
	if s == "" {
		return "Sheet1"
	}
	runes := []rune(s)
	if len(runes) > 31 {
		return string(runes[:31])
	}
	return s
}

func extractXLSXRows(raw any, headers []string) ([][]any, error) {
	if raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case [][]any:
		return v, nil
	case [][]string:
		out := make([][]any, len(v))
		for i, r := range v {
			row := make([]any, len(r))
			for j, c := range r {
				row[j] = c
			}
			out[i] = row
		}
		return out, nil
	case []any:
		out := make([][]any, 0, len(v))
		for _, item := range v {
			switch r := item.(type) {
			case []any:
				out = append(out, r)
			case map[string]any:
				row := make([]any, len(headers))
				for i, h := range headers {
					row[i] = r[h]
				}
				out = append(out, row)
			default:
				return nil, fmt.Errorf("unsupported row element type %T", item)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported rows type %T", raw)
	}
}

// ========================= Helpers =========================

func parseTableData(raw []byte, format string) ([]string, [][]string, error) {
	switch format {
	case "json":
		var records []map[string]any
		if err := json.Unmarshal(raw, &records); err != nil {
			return nil, nil, err
		}
		if len(records) == 0 {
			return []string{}, [][]string{}, nil
		}
		headerSet := make(map[string]struct{})
		for _, rec := range records {
			for k := range rec {
				headerSet[k] = struct{}{}
			}
		}
		headers := make([]string, 0, len(headerSet))
		for k := range headerSet {
			headers = append(headers, k)
		}
		sort.Strings(headers)
		rows := make([][]string, 0, len(records))
		for _, rec := range records {
			row := make([]string, len(headers))
			for i, h := range headers {
				if val, ok := rec[h]; ok && val != nil {
					row[i] = fmt.Sprintf("%v", val)
				}
			}
			rows = append(rows, row)
		}
		return headers, rows, nil
	default:
		r := csv.NewReader(bytes.NewReader(raw))
		r.FieldsPerRecord = -1
		all, err := r.ReadAll()
		if err != nil {
			return nil, nil, err
		}
		if len(all) == 0 {
			return []string{}, [][]string{}, nil
		}
		return all[0], all[1:], nil
	}
}

func (e *DesktopPrimitivesEngine) recordGreenReceipt(primitive, action, targetPath, summary string) WhiteBoxActionReceipt {
	rcpt := WhiteBoxActionReceipt{
		ReceiptID:  newShortID("rcpt"),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Primitive:  primitive,
		Action:     action,
		RiskLevel:  RiskGreen,
		Status:     "executed",
		Summary:    summary,
		TargetPath: targetPath,
	}
	e.snapshots.RecordReceipt(rcpt)
	e.guard.RecordAudit(AuditEntry{
		Timestamp:  rcpt.Timestamp,
		Primitive:  rcpt.Primitive,
		Action:     rcpt.Action,
		RiskLevel:  rcpt.RiskLevel,
		Status:     rcpt.Status,
		TargetPath: rcpt.TargetPath,
		Summary:    rcpt.Summary,
	})
	return rcpt
}

func failResp(primitive, action, risk, errMsg string) DesktopPrimitiveResponse {
	return DesktopPrimitiveResponse{
		OK:        false,
		Primitive: primitive,
		Action:    action,
		RiskLevel: risk,
		Status:    "failed",
		Error:     errMsg,
	}
}

func dryRunResp(primitive, action, risk, targetPath, summary string) DesktopPrimitiveResponse {
	rcpt := WhiteBoxActionReceipt{
		ReceiptID:  newShortID("rcpt"),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Primitive:  primitive,
		Action:     action,
		RiskLevel:  risk,
		Status:     "dry_run",
		Summary:    summary,
		TargetPath: targetPath,
	}
	return DesktopPrimitiveResponse{
		OK:        true,
		Primitive: primitive,
		Action:    action,
		RiskLevel: risk,
		Status:    "dry_run",
		Data: map[string]any{
			"target_path": targetPath,
			"summary":     summary,
		},
		Receipt: &rcpt,
	}
}

type boundedOutputBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (l *boundedOutputBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	remain := l.max - l.buf.Len()
	if remain <= 0 {
		l.truncated = true
		return origLen, nil
	}
	if len(p) > remain {
		p = p[:remain]
		l.truncated = true
	}
	_, _ = l.buf.Write(p)
	return origLen, nil
}

func (l *boundedOutputBuffer) String() string {
	return l.buf.String()
}

func argString(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func argBool(args map[string]any, key string, def bool) bool {
	if args == nil {
		return def
	}
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func argInt(args map[string]any, key string, def int) int {
	if args == nil {
		return def
	}
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return def
}

func argStringSlice(args map[string]any, key string) []string {
	if args == nil {
		return nil
	}
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	switch s := v.(type) {
	case []string:
		out := make([]string, len(s))
		copy(out, s)
		return out
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			out = append(out, fmt.Sprintf("%v", item))
		}
		return out
	}
	return nil
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
