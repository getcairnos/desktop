package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	RiskGreen  = "green"
	RiskYellow = "yellow"
	RiskRed    = "red"

	ApprovalStatusPending  = "pending"
	ApprovalStatusApproved = "approved"
	ApprovalStatusRejected = "rejected"
	ApprovalStatusExpired  = "expired"

	defaultApprovalTTL = 5 * time.Minute
	defaultMaxAudits   = 200
)

// PendingApproval represents a Red-tier action waiting for explicit human approval.
type PendingApproval struct {
	ID          string                 `json:"id"`
	CreatedAt   string                 `json:"created_at"`
	ExpiresAt   string                 `json:"expires_at"`
	Primitive   string                 `json:"primitive"`
	Action      string                 `json:"action"`
	TargetPath  string                 `json:"target_path,omitempty"`
	RiskLevel   string                 `json:"risk_level"`
	Summary     string                 `json:"summary"`
	ImpactScope string                 `json:"impact_scope,omitempty"`
	Args        map[string]any         `json:"args,omitempty"`
	Status      string                 `json:"status"` // "pending" | "approved" | "rejected" | "expired"
	DecidedAt   string                 `json:"decided_at,omitempty"`
	Receipt     *WhiteBoxActionReceipt `json:"receipt,omitempty"`

	expiresAtTime time.Time
	inFlight      bool
}

// AuditEntry is a bounded, non-sensitive audit log record of desktop primitive activity.
type AuditEntry struct {
	Timestamp  string `json:"timestamp"`
	Primitive  string `json:"primitive"`
	Action     string `json:"action"`
	RiskLevel  string `json:"risk_level"`
	Status     string `json:"status"`
	TargetPath string `json:"target_path,omitempty"`
	Summary    string `json:"summary"`
}

var (
	hardBlacklistSegments = map[string]struct{}{
		"windows":             {},
		"program files":       {},
		"program files (x86)": {},
		"programdata":         {},
		"system32":            {},
		"syswow64":            {},
		".ssh":                {},
		".aws":                {},
		".gnupg":              {},
		"user data":           {},
		"credentials":         {},
	}

	hardBlacklistExactFiles = map[string]struct{}{
		".env":          {},
		"id_rsa":        {},
		"id_ed25519":    {},
		"pairing.json":  {},
		"settings.json": {},
	}

	hardBlacklistExts = map[string]struct{}{
		".pem":  {},
		".key":  {},
		".pfx":  {},
		".p12":  {},
		".kdbx": {},
	}
)

// SafetyGuard enforces workspace allowlisting, symlink anti-escape, permanent blacklists,
// Red-tier human approval queues, and bounded non-sensitive audit logging.
type SafetyGuard struct {
	mu           sync.Mutex
	workspaces   []string
	approvals    []*PendingApproval
	audits       []AuditEntry
	approvalTTL  time.Duration
	nowFn        func() time.Time
	onRedPending func(PendingApproval)
}

// NewSafetyGuard creates a SafetyGuard. By default (when workspaces is empty),
// zero host directories are authorized.
func NewSafetyGuard(workspaces []string) *SafetyGuard {
	g := &SafetyGuard{
		approvalTTL: defaultApprovalTTL,
		nowFn:       time.Now,
	}
	if len(workspaces) > 0 {
		g.SetWorkspaces(workspaces)
	}
	return g
}

// SetOnRedPending registers an optional callback invoked whenever a Red-tier approval is queued.
func (g *SafetyGuard) SetOnRedPending(fn func(PendingApproval)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onRedPending = fn
}

// SetApprovalTTL overrides the approval expiration duration (default 5 minutes).
func (g *SafetyGuard) SetApprovalTTL(d time.Duration) {
	if d <= 0 {
		d = defaultApprovalTTL
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.approvalTTL = d
}

// SetNowFunc overrides the clock function (primarily for deterministic testing).
func (g *SafetyGuard) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.nowFn = fn
}

// Workspaces returns a copy of the currently authorized workspace directories.
func (g *SafetyGuard) Workspaces() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.workspaces))
	copy(out, g.workspaces)
	return out
}

// SetWorkspaces replaces the workspace allowlist with all valid, non-blacklisted directories from dirs.
func (g *SafetyGuard) SetWorkspaces(dirs []string) []string {
	valid := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		norm, err := validateWorkspaceDirCandidate(d)
		if err != nil {
			continue
		}
		key := canonicalPathKey(norm)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		valid = append(valid, norm)
	}
	g.mu.Lock()
	g.workspaces = valid
	out := make([]string, len(g.workspaces))
	copy(out, g.workspaces)
	g.mu.Unlock()
	return out
}

// AddWorkspace validates and adds a single directory to the workspace allowlist.
func (g *SafetyGuard) AddWorkspace(dir string) ([]string, error) {
	norm, err := validateWorkspaceDirCandidate(dir)
	if err != nil {
		return g.Workspaces(), err
	}
	key := canonicalPathKey(norm)

	g.mu.Lock()
	defer g.mu.Unlock()
	for _, existing := range g.workspaces {
		if canonicalPathKey(existing) == key {
			out := make([]string, len(g.workspaces))
			copy(out, g.workspaces)
			return out, nil
		}
	}
	g.workspaces = append(g.workspaces, norm)
	out := make([]string, len(g.workspaces))
	copy(out, g.workspaces)
	return out, nil
}

// RemoveWorkspace removes a directory from the workspace allowlist.
func (g *SafetyGuard) RemoveWorkspace(dir string) []string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return g.Workspaces()
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		abs = filepath.Clean(trimmed)
	}
	targetKey := canonicalPathKey(abs)
	resolvedKey := targetKey
	if resolved, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		resolvedKey = canonicalPathKey(resolved)
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	kept := make([]string, 0, len(g.workspaces))
	for _, ws := range g.workspaces {
		k := canonicalPathKey(ws)
		if k == targetKey || k == resolvedKey {
			continue
		}
		kept = append(kept, ws)
	}
	g.workspaces = kept
	out := make([]string, len(g.workspaces))
	copy(out, g.workspaces)
	return out
}

// ValidateWorkspacePath verifies that rawPath is safe, free of traversal/symlink escapes,
// not matching any permanent hard blacklist rule, and strictly inside an authorized workspace.
func (g *SafetyGuard) ValidateWorkspacePath(rawPath string) (string, error) {
	if err := rejectUnsafeRawPath(rawPath); err != nil {
		return "", err
	}

	cleaned := filepath.Clean(strings.TrimSpace(rawPath))
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return "", fmt.Errorf("无法解析路径：%w", err)
	}
	absPath = filepath.Clean(absPath)

	// Check blacklist on the logical path before symlink resolution.
	if err := checkHardBlacklist(absPath); err != nil {
		return "", err
	}

	// Resolve symlinks (including for not-yet-created target files via nearest existing ancestor).
	resolvedPath, err := resolvePathWithAncestorSymlinks(absPath)
	if err != nil {
		return "", fmt.Errorf("无法解析真实路径：%w", err)
	}

	// Re-check blacklist on the symlink-resolved real path.
	if err := checkHardBlacklist(resolvedPath); err != nil {
		return "", err
	}

	workspaces := g.Workspaces()
	if len(workspaces) == 0 {
		return "", errors.New("尚未配置授权工作区目录，已拒绝访问本机路径")
	}

	for _, ws := range workspaces {
		resolvedWS, rerr := filepath.EvalSymlinks(ws)
		if rerr != nil {
			resolvedWS = ws
		}
		if isPathWithinDir(resolvedWS, resolvedPath) {
			return resolvedPath, nil
		}
	}

	return "", fmt.Errorf("路径超出已授权工作区范围：%s", rawPath)
}

// SubmitRedApproval queues a Red-tier action for explicit human approval.
func (g *SafetyGuard) SubmitRedApproval(primitive, action, targetPath, summary, impactScope string, args map[string]any) (PendingApproval, WhiteBoxActionReceipt) {
	g.mu.Lock()
	now := g.nowFn().UTC()
	exp := now.Add(g.approvalTTL)
	pa := &PendingApproval{
		ID:            newShortID("appr"),
		CreatedAt:     now.Format(time.RFC3339),
		ExpiresAt:     exp.Format(time.RFC3339),
		Primitive:     primitive,
		Action:        action,
		TargetPath:    targetPath,
		RiskLevel:     RiskRed,
		Summary:       summary,
		ImpactScope:   impactScope,
		Args:          cloneArgsMap(args),
		Status:        ApprovalStatusPending,
		expiresAtTime: exp,
	}
	g.approvals = append(g.approvals, pa)
	if len(g.approvals) > defaultMaxAudits {
		g.approvals = g.approvals[len(g.approvals)-defaultMaxAudits:]
	}
	cb := g.onRedPending
	paCopy := *pa
	g.recordAuditLocked(AuditEntry{
		Timestamp:  now.Format(time.RFC3339),
		Primitive:  primitive,
		Action:     action,
		RiskLevel:  RiskRed,
		Status:     "pending_approval",
		TargetPath: targetPath,
		Summary:    summary,
	})
	g.mu.Unlock()

	receipt := WhiteBoxActionReceipt{
		ReceiptID:   newShortID("rcpt"),
		Timestamp:   now.Format(time.RFC3339),
		Primitive:   primitive,
		Action:      action,
		RiskLevel:   RiskRed,
		Status:      "pending_approval",
		Summary:     summary,
		TargetPath:  targetPath,
		ApprovalID:  paCopy.ID,
		CanRollback: false,
	}

	if cb != nil {
		cb(paCopy)
	}
	return paCopy, receipt
}

// DecideApproval atomically approves or rejects a pending Red-tier approval.
// Prevents duplicate approvals and automatically rejects expired approvals.
func (g *SafetyGuard) DecideApproval(id string, approve bool, execFn func(PendingApproval) (WhiteBoxActionReceipt, error)) (PendingApproval, WhiteBoxActionReceipt, error) {
	if strings.TrimSpace(id) == "" {
		return PendingApproval{}, WhiteBoxActionReceipt{}, errors.New("approval_id is required")
	}

	g.mu.Lock()
	now := g.nowFn().UTC()
	var target *PendingApproval
	for _, pa := range g.approvals {
		if pa.ID == id {
			target = pa
			break
		}
	}
	if target == nil {
		g.mu.Unlock()
		return PendingApproval{}, WhiteBoxActionReceipt{}, fmt.Errorf("未找到待审批请求：%s", id)
	}
	if target.inFlight || target.Status != ApprovalStatusPending {
		cp := *target
		g.mu.Unlock()
		return cp, WhiteBoxActionReceipt{}, fmt.Errorf("审批请求 %s 已处理（当前状态：%s）", id, cp.Status)
	}
	if now.After(target.expiresAtTime) {
		target.Status = ApprovalStatusExpired
		target.DecidedAt = now.Format(time.RFC3339)
		cp := *target
		g.recordAuditLocked(AuditEntry{
			Timestamp:  now.Format(time.RFC3339),
			Primitive:  target.Primitive,
			Action:     target.Action,
			RiskLevel:  RiskRed,
			Status:     ApprovalStatusExpired,
			TargetPath: target.TargetPath,
			Summary:    "审批已超时自动失效：" + target.Summary,
		})
		g.mu.Unlock()
		return cp, WhiteBoxActionReceipt{}, fmt.Errorf("审批请求 %s 已超时失效", id)
	}

	if !approve {
		target.Status = ApprovalStatusRejected
		target.DecidedAt = now.Format(time.RFC3339)
		receipt := WhiteBoxActionReceipt{
			ReceiptID:   newShortID("rcpt"),
			Timestamp:   now.Format(time.RFC3339),
			Primitive:   target.Primitive,
			Action:      target.Action,
			RiskLevel:   RiskRed,
			Status:      "rejected",
			Summary:     "用户已拒绝高危操作：" + target.Summary,
			TargetPath:  target.TargetPath,
			ApprovalID:  target.ID,
			CanRollback: false,
		}
		target.Receipt = &receipt
		cp := *target
		g.recordAuditLocked(AuditEntry{
			Timestamp:  now.Format(time.RFC3339),
			Primitive:  target.Primitive,
			Action:     target.Action,
			RiskLevel:  RiskRed,
			Status:     "rejected",
			TargetPath: target.TargetPath,
			Summary:    receipt.Summary,
		})
		g.mu.Unlock()
		return cp, receipt, nil
	}

	// Mark in-flight atomically so concurrent DecideApproval calls cannot double-execute.
	target.inFlight = true
	snapshotCopy := *target
	snapshotCopy.Args = cloneArgsMap(target.Args)
	g.mu.Unlock()

	var (
		receipt WhiteBoxActionReceipt
		execErr error
	)
	if execFn != nil {
		receipt, execErr = execFn(snapshotCopy)
	} else {
		receipt = WhiteBoxActionReceipt{
			ReceiptID:  newShortID("rcpt"),
			Timestamp:  now.Format(time.RFC3339),
			Primitive:  snapshotCopy.Primitive,
			Action:     snapshotCopy.Action,
			RiskLevel:  RiskRed,
			Status:     "executed",
			Summary:    "已批准执行：" + snapshotCopy.Summary,
			TargetPath: snapshotCopy.TargetPath,
			ApprovalID: snapshotCopy.ID,
		}
	}
	if receipt.ApprovalID == "" {
		receipt.ApprovalID = snapshotCopy.ID
	}
	if receipt.ReceiptID == "" {
		receipt.ReceiptID = newShortID("rcpt")
	}
	if receipt.Timestamp == "" {
		receipt.Timestamp = g.nowFn().UTC().Format(time.RFC3339)
	}
	if execErr != nil && receipt.Status == "" {
		receipt.Status = "failed"
		receipt.Summary = "批准后执行失败：" + execErr.Error()
	}

	g.mu.Lock()
	target.inFlight = false
	target.Status = ApprovalStatusApproved
	target.DecidedAt = g.nowFn().UTC().Format(time.RFC3339)
	rcptCopy := receipt
	target.Receipt = &rcptCopy
	cp := *target
	auditStatus := receipt.Status
	if auditStatus == "" {
		auditStatus = "executed"
	}
	g.recordAuditLocked(AuditEntry{
		Timestamp:  target.DecidedAt,
		Primitive:  target.Primitive,
		Action:     target.Action,
		RiskLevel:  RiskRed,
		Status:     auditStatus,
		TargetPath: target.TargetPath,
		Summary:    receipt.Summary,
	})
	g.mu.Unlock()

	return cp, receipt, execErr
}

// ListPendingApprovals expires stale requests and returns currently pending approvals (newest first).
func (g *SafetyGuard) ListPendingApprovals() []PendingApproval {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.nowFn().UTC()
	out := make([]PendingApproval, 0)
	for i := len(g.approvals) - 1; i >= 0; i-- {
		pa := g.approvals[i]
		if pa.Status == ApprovalStatusPending && !pa.inFlight && now.After(pa.expiresAtTime) {
			pa.Status = ApprovalStatusExpired
			pa.DecidedAt = now.Format(time.RFC3339)
			continue
		}
		if pa.Status == ApprovalStatusPending {
			cp := *pa
			cp.Args = cloneArgsMap(pa.Args)
			out = append(out, cp)
		}
	}
	return out
}

// RecordAudit appends a non-sensitive audit record (bounded to 200 entries).
func (g *SafetyGuard) RecordAudit(entry AuditEntry) {
	if entry.Timestamp == "" {
		entry.Timestamp = g.nowFn().UTC().Format(time.RFC3339)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recordAuditLocked(entry)
}

func (g *SafetyGuard) recordAuditLocked(entry AuditEntry) {
	g.audits = append(g.audits, entry)
	if len(g.audits) > defaultMaxAudits {
		g.audits = g.audits[len(g.audits)-defaultMaxAudits:]
	}
}

// ListAudit returns recent audit entries in reverse chronological order (newest first).
func (g *SafetyGuard) ListAudit(limit int) []AuditEntry {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := len(g.audits)
	if n == 0 {
		return []AuditEntry{}
	}
	if limit <= 0 || limit > n {
		limit = n
	}
	out := make([]AuditEntry, 0, limit)
	for i := n - 1; i >= n-limit; i-- {
		out = append(out, g.audits[i])
	}
	return out
}

func rejectUnsafeRawPath(rawPath string) error {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return errors.New("路径不能为空")
	}
	if strings.ContainsRune(trimmed, 0) {
		return errors.New("路径包含非法空字节")
	}
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) ||
		strings.HasPrefix(trimmed, `//?/`) || strings.HasPrefix(trimmed, `//./`) {
		return errors.New("禁止访问设备路径")
	}
	if strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `//`) {
		return errors.New("禁止访问 UNC 网络共享路径")
	}
	// Block Windows NTFS Alternate Data Streams (e.g. pairing.json::$DATA) and any
	// colon outside the canonical Windows drive-letter position (e.g. C:\...).
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ':' {
			if !(i == 1 && len(trimmed) >= 2 && isASCIIAlpha(trimmed[0])) {
				return errors.New("路径包含非法冒号或 NTFS 备用数据流语法")
			}
		}
	}
	return nil
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func normalizeBlacklistSegment(seg string) string {
	if idx := strings.IndexByte(seg, ':'); idx >= 0 {
		seg = seg[:idx]
	}
	seg = strings.TrimRight(seg, ". ")
	return strings.ToLower(seg)
}

func validateWorkspaceDirCandidate(dir string) (string, error) {
	if err := rejectUnsafeRawPath(dir); err != nil {
		return "", err
	}
	cleaned := filepath.Clean(strings.TrimSpace(dir))
	absDir, err := filepath.Abs(cleaned)
	if err != nil {
		return "", fmt.Errorf("无法解析工作区目录：%w", err)
	}
	absDir = filepath.Clean(absDir)

	if isFilesystemRoot(absDir) {
		return "", fmt.Errorf("禁止将系统根目录设为授权工作区：%s", absDir)
	}
	if err := checkHardBlacklist(absDir); err != nil {
		return "", err
	}

	info, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("授权工作区目录不存在或不可访问：%w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("授权工作区必须是目录：%s", absDir)
	}

	resolved, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("无法解析工作区真实路径：%w", err)
	}
	resolved = filepath.Clean(resolved)
	if isFilesystemRoot(resolved) {
		return "", fmt.Errorf("禁止将系统根目录设为授权工作区：%s", resolved)
	}
	if err := checkHardBlacklist(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func isFilesystemRoot(absPath string) bool {
	cleaned := filepath.Clean(absPath)
	parent := filepath.Dir(cleaned)
	return parent == cleaned
}

func checkHardBlacklist(path string) error {
	norm := filepath.ToSlash(filepath.Clean(path))
	parts := strings.Split(norm, "/")
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		lower := normalizeBlacklistSegment(seg)
		if lower == "" {
			continue
		}
		if _, blocked := hardBlacklistSegments[lower]; blocked {
			return fmt.Errorf("命中永久安全黑名单路径段：%s", seg)
		}
	}

	rawBase := filepath.Base(path)
	base := normalizeBlacklistSegment(rawBase)
	if _, blocked := hardBlacklistExactFiles[base]; blocked {
		return fmt.Errorf("命中永久安全黑名单敏感文件：%s", rawBase)
	}
	if strings.HasPrefix(base, ".env.") {
		return fmt.Errorf("命中永久安全黑名单环境密钥文件：%s", rawBase)
	}
	ext := strings.ToLower(filepath.Ext(base))
	if _, blocked := hardBlacklistExts[ext]; blocked {
		return fmt.Errorf("命中永久安全黑名单证书/密钥文件：%s", rawBase)
	}
	return nil
}

func resolvePathWithAncestorSymlinks(absPath string) (string, error) {
	resolved, err := filepath.EvalSymlinks(absPath)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}

	// Walk up to the nearest existing ancestor and resolve symlinks there.
	curr := absPath
	var trailing []string
	for {
		parent := filepath.Dir(curr)
		if parent == curr {
			return "", fmt.Errorf("no existing ancestor for path: %s", absPath)
		}
		trailing = append(trailing, filepath.Base(curr))
		curr = parent
		if ancResolved, aerr := filepath.EvalSymlinks(curr); aerr == nil {
			parts := make([]string, 0, len(trailing)+1)
			parts = append(parts, ancResolved)
			for i := len(trailing) - 1; i >= 0; i-- {
				parts = append(parts, trailing[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		} else if !os.IsNotExist(aerr) {
			return "", aerr
		}
	}
}

func isPathWithinDir(baseDir, targetPath string) bool {
	b := filepath.Clean(baseDir)
	t := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		b = strings.ToLower(b)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(b, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func canonicalPathKey(p string) string {
	cleaned := filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

func cloneArgsMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
