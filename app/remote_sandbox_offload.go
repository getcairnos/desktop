package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// RouterSandboxOffloadPath is the router AI bus endpoint for zero-setup remote sandbox offloading.
	RouterSandboxOffloadPath = "/api/ai-bus/sandbox-offload"

	// DefaultSandboxExecTimeout is the default execution timeout for an ephemeral sandbox job.
	DefaultSandboxExecTimeout = 15 * time.Second
	// MaxSandboxExecTimeout is the hard execution timeout ceiling for an ephemeral sandbox job.
	MaxSandboxExecTimeout = 30 * time.Second

	// MaxSandboxFileSizeBytes limits the size of any single input/output file in the ephemeral sandbox.
	MaxSandboxFileSizeBytes = 1 * 1024 * 1024 // 1MB
	// MaxSandboxFileCount limits the number of input/output files per sandbox job.
	MaxSandboxFileCount = 20
	// MaxSandboxTotalBytes limits the combined size of all files in a sandbox job.
	MaxSandboxTotalBytes = 4 * 1024 * 1024 // 4MB
)

// OffloadTaskRequest is submitted by an initiator host that wants to offload a processing task
// without installing heavy local runtimes, keeping all sensitive values redacted off-device.
type OffloadTaskRequest struct {
	Goal             string            `json:"goal"`
	InputText        string            `json:"input_text,omitempty"`
	InputFiles       map[string]string `json:"input_files,omitempty"`
	Command          string            `json:"command,omitempty"`
	Args             []string          `json:"args,omitempty"`
	OutputDir        string            `json:"output_dir,omitempty"`
	WriteToWorkspace bool              `json:"write_to_workspace,omitempty"`
	DryRun           bool              `json:"dry_run,omitempty"`
	TimeoutSec       int               `json:"timeout_sec,omitempty"`
}

// OffloadTaskResult is returned to the initiator host after local 1:1 DLP restoration
// and optional Yellow/Red-guarded workspace write-back with snapshot support.
type OffloadTaskResult struct {
	OK              bool                    `json:"ok"`
	Status          string                  `json:"status"` // "completed" | "dry_run" | "pending_approval" | "failed"
	UsedRemoteNode  string                  `json:"used_remote_node,omitempty"`
	DLPHits         int                     `json:"dlp_hits"`
	OutputText      string                  `json:"output_text,omitempty"`
	RestoredFiles   map[string]string       `json:"restored_files,omitempty"`
	WrittenPaths    []string                `json:"written_paths,omitempty"`
	Receipt         *WhiteBoxActionReceipt  `json:"receipt,omitempty"`
	Receipts        []WhiteBoxActionReceipt `json:"receipts,omitempty"`
	PendingApproval *PendingApproval        `json:"pending_approval,omitempty"`
	DurationMs      int64                   `json:"duration_ms"`
	Error           string                  `json:"error,omitempty"`
}

// SandboxExecRequest is the sanitized payload dispatched to a team_shared ephemeral sandbox node.
type SandboxExecRequest struct {
	JobID      string            `json:"job_id,omitempty"`
	Goal       string            `json:"goal,omitempty"`
	InputText  string            `json:"input_text,omitempty"`
	InputFiles map[string]string `json:"input_files,omitempty"`
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
}

// SandboxExecResult is returned by an ephemeral sandbox worker after execution and temp-dir burn.
type SandboxExecResult struct {
	OK             bool              `json:"ok"`
	JobID          string            `json:"job_id,omitempty"`
	NodeID         string            `json:"node_id,omitempty"`
	Stdout         string            `json:"stdout,omitempty"`
	Stderr         string            `json:"stderr,omitempty"`
	ExitCode       int               `json:"exit_code"`
	OutputText     string            `json:"output_text,omitempty"`
	OutputFiles    map[string]string `json:"output_files,omitempty"`
	SandboxCleaned bool              `json:"sandbox_cleaned"`
	DurationMs     int64             `json:"duration_ms"`
	Error          string            `json:"error,omitempty"`
}

// RemoteSandboxDispatchFunc dispatches a sanitized SandboxExecRequest to a remote worker or router bus.
type RemoteSandboxDispatchFunc func(ctx context.Context, req SandboxExecRequest) (SandboxExecResult, error)

// RemoteSandboxOffloader orchestrates initiator-side reversible DLP redaction, remote dispatch,
// local 1:1 restoration, and Yellow-guarded snapshot write-back.
type RemoteSandboxOffloader struct {
	dlp              *LocalDLPShield
	primitives       *DesktopPrimitivesEngine
	routerEndpointFn func() (string, PairingCache, error)
	dispatchFn       RemoteSandboxDispatchFunc
	httpClient       *http.Client
}

// NewRemoteSandboxOffloader constructs a RemoteSandboxOffloader.
func NewRemoteSandboxOffloader(
	dlp *LocalDLPShield,
	primitives *DesktopPrimitivesEngine,
	routerEndpointFn func() (string, PairingCache, error),
) *RemoteSandboxOffloader {
	if dlp == nil {
		if primitives != nil && primitives.DLP() != nil {
			dlp = primitives.DLP()
		} else {
			dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
		}
	}
	o := &RemoteSandboxOffloader{
		dlp:              dlp,
		primitives:       primitives,
		routerEndpointFn: routerEndpointFn,
		httpClient: &http.Client{
			Timeout: MaxSandboxExecTimeout + 10*time.Second,
			Transport: &http.Transport{
				Proxy: nil,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	o.dispatchFn = o.defaultRouterDispatch
	return o
}

// SetDispatchFunc overrides the remote sandbox transport (useful for testing or direct LAN peer offload).
func (o *RemoteSandboxOffloader) SetDispatchFunc(fn RemoteSandboxDispatchFunc) {
	if fn != nil {
		o.dispatchFn = fn
	}
}

// OffloadToRemoteSandbox performs the complete zero-setup offload loop:
// 1) In-memory reversible DLP redaction of goal, input text, and all input files;
// 2) Dispatch strictly sanitized payload to remote sandbox endpoint;
// 3) 1:1 local restoration of returned text and files using the in-memory DLPSession;
// 4) Optional write-back to authorized workspace via DesktopPrimitivesEngine (Yellow guardrail + snapshot).
func (o *RemoteSandboxOffloader) OffloadToRemoteSandbox(ctx context.Context, req OffloadTaskRequest) OffloadTaskResult {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	res := OffloadTaskResult{
		Status: "failed",
	}
	if o == nil || o.dispatchFn == nil {
		res.Error = "远端沙盒代工客户端未初始化"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	if strings.TrimSpace(req.Goal) == "" && strings.TrimSpace(req.InputText) == "" && len(req.InputFiles) == 0 {
		res.Error = "代工任务内容不能为空"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	if err := validateSandboxInputFiles(req.InputFiles); err != nil {
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// 1. Reversible in-memory DLP session (never serialized or written to disk).
	sess := NewDLPSession()
	maskedGoal := req.Goal
	maskedInputText := req.InputText
	maskedFiles := make(map[string]string, len(req.InputFiles))

	if o.dlp != nil {
		var h int
		maskedGoal, h = o.dlp.SanitizeWithSession(req.Goal, sess)
		res.DLPHits += h
		maskedInputText, h = o.dlp.SanitizeWithSession(req.InputText, sess)
		res.DLPHits += h

		keys := sortedMapKeys(req.InputFiles)
		for _, name := range keys {
			out, fh := o.dlp.SanitizeWithSession(req.InputFiles[name], sess)
			maskedFiles[name] = out
			res.DLPHits += fh
		}
	} else {
		for k, v := range req.InputFiles {
			maskedFiles[k] = v
		}
	}

	// 2. Dispatch strictly sanitized payload to remote sandbox.
	sandboxReq := SandboxExecRequest{
		JobID:      newShortID("sbox"),
		Goal:       maskedGoal,
		InputText:  maskedInputText,
		InputFiles: maskedFiles,
		Command:    strings.TrimSpace(req.Command),
		Args:       req.Args,
		TimeoutSec: req.TimeoutSec,
	}

	remoteRes, err := o.dispatchFn(ctx, sandboxReq)
	if err != nil {
		res.Error = fmt.Sprintf("远端沙盒代工调用失败：%v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.UsedRemoteNode = remoteRes.NodeID
	if !remoteRes.OK {
		res.Error = firstNonEmptyStr(remoteRes.Error, "远端沙盒代工执行失败")
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// 3. 1:1 local restoration using the in-memory DLPSession.
	res.OutputText = sess.Restore(remoteRes.OutputText)
	res.RestoredFiles = sess.RestoreFiles(remoteRes.OutputFiles)

	// 4. Optional write-back to authorized local workspace via DesktopPrimitivesEngine (Yellow guardrail + snapshot).
	if req.WriteToWorkspace && len(res.RestoredFiles) > 0 {
		outDir := strings.TrimSpace(req.OutputDir)
		if outDir == "" {
			res.Error = "启用落盘写入时必须指定已授权工作区输出目录 output_dir"
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		if o.primitives == nil {
			res.Error = "桌面原语引擎未初始化，无法执行受控落盘"
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}

		outKeys := sortedMapKeys(res.RestoredFiles)
		for _, relName := range outKeys {
			if err := validateSandboxRelativePath(relName); err != nil {
				res.Error = fmt.Sprintf("远端返回非法输出文件名 %q：%v", relName, err)
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}
			targetPath := filepath.Join(outDir, filepath.FromSlash(relName))
			writeResp := o.primitives.Execute(ctx, DesktopPrimitiveRequest{
				Primitive: PrimitiveFSTable,
				Action:    "write_file",
				DryRun:    req.DryRun,
				Args: map[string]any{
					"path":    targetPath,
					"content": res.RestoredFiles[relName],
				},
			})
			if writeResp.Receipt != nil {
				res.Receipts = append(res.Receipts, *writeResp.Receipt)
				cp := *writeResp.Receipt
				res.Receipt = &cp
			}
			if writeResp.Status == "pending_approval" {
				res.OK = false
				res.Status = "pending_approval"
				res.PendingApproval = writeResp.Approval
				res.Error = "落盘覆盖大文件已触发红档人工审批，已暂停写入"
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}
			if !writeResp.OK {
				res.OK = false
				res.Status = "failed"
				res.Error = firstNonEmptyStr(writeResp.Error, "受控落盘写入失败")
				res.DurationMs = time.Since(start).Milliseconds()
				return res
			}
			res.WrittenPaths = append(res.WrittenPaths, targetPath)
		}
	}

	res.OK = true
	if req.DryRun && req.WriteToWorkspace {
		res.Status = "dry_run"
	} else {
		res.Status = "completed"
	}
	if res.Receipt == nil {
		rcpt := WhiteBoxActionReceipt{
			ReceiptID: newShortID("rcpt"),
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Primitive: "remote_sandbox_offload",
			Action:    "offload_execute",
			RiskLevel: RiskGreen,
			Status:    res.Status,
			Summary:   fmt.Sprintf("远端代工完成（脱敏拦截 %d 处，已在本机 1:1 还原 %d 个文件）", res.DLPHits, len(res.RestoredFiles)),
			Detail: map[string]any{
				"remote_node": res.UsedRemoteNode,
				"dlp_hits":    res.DLPHits,
				"file_count":  len(res.RestoredFiles),
			},
		}
		res.Receipt = &rcpt
		res.Receipts = append(res.Receipts, rcpt)
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func (o *RemoteSandboxOffloader) defaultRouterDispatch(ctx context.Context, req SandboxExecRequest) (SandboxExecResult, error) {
	if o.routerEndpointFn == nil {
		return SandboxExecResult{}, errors.New("尚未配对路由器，无法连接远端代工节点")
	}
	baseURL, creds, err := o.routerEndpointFn()
	if err != nil {
		return SandboxExecResult{}, err
	}
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return SandboxExecResult{}, err
	}
	endpoint := strings.TrimRight(baseURL, "/") + RouterSandboxOffloadPath
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return SandboxExecResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(creds.McpToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := o.httpClient.Do(httpReq)
	if err != nil {
		return SandboxExecResult{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxSandboxTotalBytes+512*1024))
	if err != nil {
		return SandboxExecResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return SandboxExecResult{}, fmt.Errorf("远端沙盒端点 HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 120))
	}
	var out SandboxExecResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return SandboxExecResult{}, fmt.Errorf("解析远端沙盒结果失败：%w", err)
	}
	return out, nil
}

// ========================= Ephemeral Worker Sandbox (team_shared, Burn-After-Compute) =========================

// EphemeralSandboxRunner executes sanitized offload jobs strictly inside a single-use
// temporary directory on a team_shared node and unconditionally destroys the directory before returning.
type EphemeralSandboxRunner struct {
	mu             sync.Mutex
	nodeID         string
	shareScopeFn   func() string
	onDirCreated   func(dir string)
	execOverrideFn func(ctx context.Context, sandboxDir string, req SandboxExecRequest) (stdout, stderr string, exitCode int, err error)
}

// NewEphemeralSandboxRunner constructs a burn-after-compute sandbox runner gated by shareScopeFn.
func NewEphemeralSandboxRunner(nodeID string, shareScopeFn func() string) *EphemeralSandboxRunner {
	if strings.TrimSpace(nodeID) == "" {
		nodeID = "local-sandbox-node"
	}
	return &EphemeralSandboxRunner{
		nodeID:       strings.TrimSpace(nodeID),
		shareScopeFn: shareScopeFn,
	}
}

// SetOnDirCreated registers an optional observer invoked right after the temporary sandbox directory
// is created (primarily used by tests to assert burn-after-compute zero-residue removal).
func (r *EphemeralSandboxRunner) SetOnDirCreated(fn func(dir string)) {
	r.mu.Lock()
	r.onDirCreated = fn
	r.mu.Unlock()
}

// SetExecOverride injects a custom execution handler inside the ephemeral sandbox directory for testing.
func (r *EphemeralSandboxRunner) SetExecOverride(fn func(ctx context.Context, sandboxDir string, req SandboxExecRequest) (string, string, int, error)) {
	r.mu.Lock()
	r.execOverrideFn = fn
	r.mu.Unlock()
}

// RunEphemeral runs a single sanitized job inside an isolated os.MkdirTemp directory and guarantees
// os.RemoveAll cleanup on success, failure, panic, or timeout.
func (r *EphemeralSandboxRunner) RunEphemeral(ctx context.Context, req SandboxExecRequest) (res SandboxExecResult) {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	res = SandboxExecResult{
		JobID:  firstNonEmptyStr(strings.TrimSpace(req.JobID), newShortID("sbox")),
		NodeID: r.nodeID,
	}

	// 1. Strict team_shared authorization gate: never accept offload jobs on self_only nodes.
	scope := ComputeShareScopeSelfOnly
	if r != nil && r.shareScopeFn != nil {
		scope = NormalizeComputeShareScope(r.shareScopeFn(), false)
	}
	if scope != ComputeShareScopeTeamShared {
		res.Error = "当前节点未开启团队算力共享（team_shared），已拒绝代工沙盒执行"
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// 2. Validate input files (no traversal, no absolute paths, bounded size and file count).
	if err := validateSandboxInputFiles(req.InputFiles); err != nil {
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// 3. Validate command allowlist when an external command is requested.
	cmdName := strings.TrimSpace(req.Command)
	if cmdName != "" {
		if err := validateSandboxCommand(cmdName, req.Args); err != nil {
			res.Error = err.Error()
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	// 4. Enforce execution timeout (default 15s, hard cap 30s).
	timeout := DefaultSandboxExecTimeout
	if req.TimeoutSec > 0 {
		timeout = time.Duration(req.TimeoutSec) * time.Second
	}
	if timeout > MaxSandboxExecTimeout {
		timeout = MaxSandboxExecTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// 5. Create isolated single-use temporary directory and guarantee burn-after-compute cleanup.
	tmpDir, err := os.MkdirTemp("", "cairn-sandbox-*")
	if err != nil {
		res.Error = fmt.Sprintf("创建临时沙盒目录失败：%v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	defer func() {
		_ = os.RemoveAll(tmpDir)
		if _, statErr := os.Stat(tmpDir); os.IsNotExist(statErr) {
			res.SandboxCleaned = true
		}
	}()

	r.mu.Lock()
	onDir := r.onDirCreated
	execOverride := r.execOverrideFn
	r.mu.Unlock()
	if onDir != nil {
		onDir(tmpDir)
	}

	outDir := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		res.Error = fmt.Sprintf("初始化沙盒输出目录失败：%v", err)
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}

	// Write sanitized input files strictly inside tmpDir.
	for _, relName := range sortedMapKeys(req.InputFiles) {
		destPath := filepath.Join(tmpDir, filepath.FromSlash(relName))
		if !isPathWithinDir(tmpDir, destPath) {
			res.Error = fmt.Sprintf("输入文件路径越界：%s", relName)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
			res.Error = fmt.Sprintf("创建输入子目录失败：%v", err)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		if err := os.WriteFile(destPath, []byte(req.InputFiles[relName]), 0o600); err != nil {
			res.Error = fmt.Sprintf("写入沙盒输入文件失败：%v", err)
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
	}

	// 6. Execute inside tmpDir (never touching host personal or workspace directories).
	if execOverride != nil {
		stdout, stderr, exitCode, execErr := execOverride(runCtx, tmpDir, req)
		res.Stdout = stdout
		res.Stderr = stderr
		res.ExitCode = exitCode
		if execErr != nil {
			res.Error = execErr.Error()
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		res.OutputText = strings.TrimSpace(stdout)
	} else if cmdName != "" {
		cmd := exec.CommandContext(runCtx, cmdName, req.Args...)
		cmd.Dir = tmpDir
		applyNoWindowSysProcAttr(cmd)
		cmd.Env = minimalSandboxEnv(tmpDir)
		cmd.Cancel = func() error {
			if cmd.Process != nil {
				killProcessTree(cmd.Process.Pid)
				return cmd.Process.Kill()
			}
			return nil
		}
		cmd.WaitDelay = 2 * time.Second

		stdoutBuf := &boundedOutputBuffer{max: maxToolExecOutputBytes}
		stderrBuf := &boundedOutputBuffer{max: maxToolExecOutputBytes}
		cmd.Stdout = stdoutBuf
		cmd.Stderr = stderrBuf

		runErr := cmd.Run()
		res.Stdout = stdoutBuf.String()
		res.Stderr = stderrBuf.String()
		if runErr != nil {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				res.ExitCode = exitErr.ExitCode()
			} else {
				res.ExitCode = -1
			}
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				res.Error = "沙盒代工执行超时，已强制终止并销毁临时目录"
			} else {
				res.Error = fmt.Sprintf("沙盒命令执行失败（退出码 %d）：%s", res.ExitCode, summarizeSingleLine(firstNonEmptyStr(res.Stderr, runErr.Error()), 160))
			}
			res.DurationMs = time.Since(start).Milliseconds()
			return res
		}
		res.OutputText = strings.TrimSpace(res.Stdout)
	} else {
		// Pure-Go built-in zero-dependency sandbox processing when no external command is specified.
		var summary strings.Builder
		if strings.TrimSpace(req.Goal) != "" {
			summary.WriteString("Goal: ")
			summary.WriteString(strings.TrimSpace(req.Goal))
			summary.WriteString("\n")
		}
		if strings.TrimSpace(req.InputText) != "" {
			summary.WriteString(strings.TrimSpace(req.InputText))
			summary.WriteString("\n")
		}
		for _, relName := range sortedMapKeys(req.InputFiles) {
			content := req.InputFiles[relName]
			outFile := filepath.Join(outDir, filepath.Base(relName))
			_ = os.WriteFile(outFile, []byte(content), 0o600)
			summary.WriteString(fmt.Sprintf("Processed %s (%d bytes)\n", relName, len(content)))
		}
		res.OutputText = strings.TrimSpace(summary.String())
	}

	// 7. Collect produced files from tmpDir/out (strictly bounded).
	collected, collectErr := collectSandboxOutputFiles(outDir)
	if collectErr != nil {
		res.Error = collectErr.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	res.OutputFiles = collected
	res.OK = true
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func validateSandboxInputFiles(files map[string]string) error {
	if len(files) > MaxSandboxFileCount {
		return fmt.Errorf("沙盒输入文件数量超过上限（最多 %d 个）", MaxSandboxFileCount)
	}
	var totalBytes int64
	for _, name := range sortedMapKeys(files) {
		if err := validateSandboxRelativePath(name); err != nil {
			return fmt.Errorf("非法沙盒文件名 %q：%w", name, err)
		}
		sz := int64(len(files[name]))
		if sz > MaxSandboxFileSizeBytes {
			return fmt.Errorf("沙盒输入文件 %q 超过单文件大小上限（%d 字节）", name, MaxSandboxFileSizeBytes)
		}
		totalBytes += sz
		if totalBytes > MaxSandboxTotalBytes {
			return fmt.Errorf("沙盒输入文件总大小超过上限（%d 字节）", MaxSandboxTotalBytes)
		}
	}
	return nil
}

func hasDotGitSegment(raw string) bool {
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/")
	for _, seg := range strings.Split(normalized, "/") {
		if strings.EqualFold(strings.TrimSpace(seg), ".git") {
			return true
		}
	}
	return false
}

func validateSandboxRelativePath(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("文件名不能为空")
	}
	if strings.ContainsRune(trimmed, 0) {
		return errors.New("文件名包含非法空字节")
	}
	if strings.ContainsRune(trimmed, ':') {
		return errors.New("禁止使用盘符或冒号路径")
	}
	if filepath.IsAbs(trimmed) || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, `\`) {
		return errors.New("禁止使用绝对路径")
	}
	if hasParentTraversalSegment(trimmed) {
		return errors.New("禁止路径穿越（..）")
	}
	if hasDotGitSegment(trimmed) {
		return errors.New("沙盒禁止访问或写入 .git 目录")
	}
	if err := checkHardBlacklist(trimmed); err != nil {
		return err
	}
	return nil
}

func validateSandboxCommand(command string, args []string) error {
	cmdLower := strings.ToLower(strings.TrimSpace(command))
	if cmdLower == "" {
		return errors.New("命令不能为空")
	}
	if strings.ContainsAny(cmdLower, `/\:`) {
		return fmt.Errorf("禁止使用路径形式的可执行文件：%s", command)
	}
	// Block all shell interpreters unconditionally.
	switch cmdLower {
	case "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe",
		"sh", "bash", "zsh", "dash", "ksh", "wscript", "cscript", "mshta", "rundll32":
		return fmt.Errorf("沙盒安全护栏禁止执行 Shell 解释器：%s", command)
	}

	// Strictly inspect all arguments for traversal, drive-relative/colon paths, absolute paths,
	// .git access, and hard-blacklist patterns.
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return errors.New("命令参数包含非法空字节")
		}
		if strings.ContainsRune(a, ':') {
			return fmt.Errorf("沙盒命令参数禁止包含盘符或冒号：%s", a)
		}
		if hasParentTraversalSegment(a) {
			return fmt.Errorf("沙盒命令参数禁止路径穿越：%s", a)
		}
		if hasDotGitSegment(a) {
			return fmt.Errorf("沙盒命令参数禁止访问 .git 目录：%s", a)
		}
		if isAbsOrRootedPathArg(strings.TrimSpace(a)) {
			return fmt.Errorf("沙盒命令参数禁止绝对路径：%s", a)
		}
		if eq := strings.IndexByte(a, '='); eq >= 0 {
			if isAbsOrRootedPathArg(strings.TrimSpace(a[eq+1:])) {
				return fmt.Errorf("沙盒命令参数值禁止绝对路径：%s", a)
			}
		}
		if err := checkHardBlacklist(a); err != nil {
			return fmt.Errorf("沙盒命令参数命中敏感黑名单：%v", err)
		}
	}

	// Controlled command allowlist inside ephemeral sandbox (strictly zero-RCE: no go test/vet/fmt,
	// no git repo subcommands that execute .git/config hooks or fsmonitor/diff external commands).
	switch cmdLower {
	case "go":
		if len(args) == 1 && strings.EqualFold(strings.TrimSpace(args[0]), "version") {
			return nil
		}
		return errors.New("沙盒安全策略仅允许 go version，已拦截潜在代码执行子命令")
	case "git":
		if len(args) == 1 && strings.EqualFold(strings.TrimSpace(args[0]), "version") {
			return nil
		}
		return errors.New("沙盒安全策略仅允许 git version，已拦截仓库钩子执行子命令")
	case "sort":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "-o" || low == "/o" || strings.HasPrefix(low, "-o") || strings.HasPrefix(low, "--output") || strings.HasPrefix(low, "/o") {
				return fmt.Errorf("沙盒禁止 sort 输出重定向参数：%s", a)
			}
		}
		return nil
	case "findstr":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if strings.HasPrefix(low, "/f") || strings.HasPrefix(low, "/g") || strings.HasPrefix(low, "/d") {
				return fmt.Errorf("沙盒禁止 findstr 文件列表或目录遍历参数：%s", a)
			}
		}
		return nil
	case "jq":
		for _, a := range args {
			low := strings.ToLower(strings.TrimSpace(a))
			if low == "-f" || low == "--from-file" || low == "--argfile" || low == "--rawfile" || low == "--slurpfile" ||
				strings.HasPrefix(low, "--from-file=") || strings.HasPrefix(low, "--argfile=") ||
				strings.HasPrefix(low, "--rawfile=") || strings.HasPrefix(low, "--slurpfile=") {
				return fmt.Errorf("沙盒禁止 jq 外部文件加载参数：%s", a)
			}
		}
		return nil
	case "wc":
		return nil
	case "where":
		if len(args) == 1 && reSafeBinaryName.MatchString(args[0]) {
			return nil
		}
		return errors.New("where 仅允许传入单个安全命令名")
	default:
		return fmt.Errorf("命令不在沙盒安全白名单内：%s", command)
	}
}

func minimalSandboxEnv(tmpDir string) []string {
	env := []string{
		"TEMP=" + tmpDir,
		"TMP=" + tmpDir,
		"TMPDIR=" + tmpDir,
	}
	for _, key := range []string{"PATH", "Path", "SystemRoot", "SYSTEMROOT", "COMSPEC"} {
		if val := os.Getenv(key); val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func collectSandboxOutputFiles(outDir string) (map[string]string, error) {
	files := make(map[string]string)
	var totalBytes int64
	err := filepath.WalkDir(outDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == outDir {
			return nil
		}
		if d.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if len(files) >= MaxSandboxFileCount {
			return fmt.Errorf("沙盒输出文件数量超过上限（最多 %d 个）", MaxSandboxFileCount)
		}
		rel, rerr := filepath.Rel(outDir, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if err := validateSandboxRelativePath(relSlash); err != nil {
			return err
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if info.Size() > MaxSandboxFileSizeBytes {
			return fmt.Errorf("沙盒输出文件 %q 超过单文件大小上限", relSlash)
		}
		totalBytes += info.Size()
		if totalBytes > MaxSandboxTotalBytes {
			return fmt.Errorf("沙盒输出文件总大小超过上限")
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[relSlash] = string(data)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
