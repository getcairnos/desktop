package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// HandoffLocalPayloadThresholdBytes is the size threshold (256 KiB) above which same-machine
	// callers should prefer the direct loopback handoff channel instead of router relay.
	HandoffLocalPayloadThresholdBytes = 256 * 1024
	// HandoffMaxLocalPayloadBytes caps incoming same-machine direct handoff payloads at 8 MiB.
	HandoffMaxLocalPayloadBytes = 8 * 1024 * 1024

	// RunnerModeDesktopPrimitive routes handoff tasks to the sandboxed D1~D4 desktop primitives engine.
	RunnerModeDesktopPrimitive = "desktop_primitive"

	handoffChannelLocal      = "local"
	handoffChannelRemotePoll = "remote_poll"

	handoffStatusCompleted       = "completed"
	handoffStatusPendingApproval = "pending_approval"
	handoffStatusRejected        = "rejected"
	handoffStatusFailed          = "failed"

	defaultHandoffPollInterval = 5 * time.Second
	defaultHandoffMaxReceipts  = 50
)

// HandoffTask represents a cross-end handoff task arriving either via local direct loopback
// or via router lightweight task polling.
type HandoffTask struct {
	TaskID              string         `json:"task_id"`
	Source              string         `json:"source,omitempty"`
	SourceIP            string         `json:"source_ip,omitempty"`
	RunnerMode          string         `json:"runner_mode,omitempty"` // "desktop_primitive" | "local_agent_cli"
	CLIMode             string         `json:"cli_mode,omitempty"`
	Primitive           string         `json:"primitive,omitempty"`
	Action              string         `json:"action,omitempty"`
	Args                map[string]any `json:"args,omitempty"`
	DryRun              bool           `json:"dry_run,omitempty"`
	SanitizeForAI       bool           `json:"sanitize_for_ai,omitempty"`
	HasUntrustedWebData bool           `json:"has_untrusted_web_data,omitempty"`
	Payload             string         `json:"payload,omitempty"`
	PayloadBytes        int            `json:"payload_bytes,omitempty"`
	CreatedAt           string         `json:"created_at,omitempty"`
}

// HandoffReceipt is the lightweight, sanitized execution receipt reported back to the router.
// Raw large payloads are never included in HandoffReceipt.
type HandoffReceipt struct {
	TaskID       string                 `json:"task_id"`
	Status       string                 `json:"status"` // "completed" | "pending_approval" | "rejected" | "failed"
	RunnerMode   string                 `json:"runner_mode"`
	Channel      string                 `json:"channel"` // "local" | "remote_poll"
	ApprovalID   string                 `json:"approval_id,omitempty"`
	Receipt      *WhiteBoxActionReceipt `json:"receipt,omitempty"`
	PayloadBytes int                    `json:"payload_bytes,omitempty"`
	Error        string                 `json:"error,omitempty"`
	CompletedAt  string                 `json:"completed_at"`
}

// HandoffStatusSnapshot summarizes the current state of HandoffReceiver.
type HandoffStatusSnapshot struct {
	Running               bool              `json:"running"`
	LocalCount            int               `json:"local_count"`
	RemoteCount           int               `json:"remote_count"`
	PendingRemoteApproval map[string]string `json:"pending_remote_approvals"`
	LastPollAt            string            `json:"last_poll_at,omitempty"`
	LastPollError         string            `json:"last_poll_error,omitempty"`
	RecentReceipts        []HandoffReceipt  `json:"recent_receipts"`
}

// HandoffRouterClientFn resolves the active RouterClient and host-helper bearer token.
type HandoffRouterClientFn func() (client *RouterClient, mcpToken string, err error)

// HandoffLocalCLIFn executes a verified local_agent_cli handoff task on the host.
type HandoffLocalCLIFn func(ctx context.Context, task HandoffTask) (WhiteBoxActionReceipt, error)

// HandoffReceiver implements the dual-channel cross-end handoff receiver:
// 1. Same-machine large-payload direct loopback channel (POST /api/handoff/local)
// 2. Cross-machine lightweight router polling channel (GET /api/handoff/tasks/poll & POST /api/handoff/tasks/update)
type HandoffReceiver struct {
	mu                    sync.Mutex
	engine                *DesktopPrimitivesEngine
	routerClientFn        HandoffRouterClientFn
	localCLIFn            HandoffLocalCLIFn
	pollInterval          time.Duration
	clientID              string
	running               bool
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	pendingTaskByApproval map[string]string
	recentReceipts        []HandoffReceipt
	localCount            int
	remoteCount           int
	lastPollAt            string
	lastPollError         string
}

// NewHandoffReceiver creates a HandoffReceiver backed by engine and routerClientFn.
func NewHandoffReceiver(engine *DesktopPrimitivesEngine, routerClientFn HandoffRouterClientFn) *HandoffReceiver {
	return &HandoffReceiver{
		engine:                engine,
		routerClientFn:        routerClientFn,
		pollInterval:          defaultHandoffPollInterval,
		pendingTaskByApproval: make(map[string]string),
	}
}

// SetPollInterval configures the router polling interval.
func (h *HandoffReceiver) SetPollInterval(d time.Duration) {
	if d <= 0 {
		d = defaultHandoffPollInterval
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pollInterval = d
}

// SetClientID sets the host client identifier sent during router task polling.
func (h *HandoffReceiver) SetClientID(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clientID = strings.TrimSpace(id)
}

// SetLocalCLIFunc configures the local_agent_cli executor hook for verified loopback tasks.
func (h *HandoffReceiver) SetLocalCLIFunc(fn HandoffLocalCLIFn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.localCLIFn = fn
}

// Start launches the background lightweight task polling loop.
func (h *HandoffReceiver) Start(ctx context.Context) {
	h.mu.Lock()
	if h.running {
		h.mu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	h.cancel = cancel
	h.running = true
	interval := h.pollInterval
	h.wg.Add(1)
	h.mu.Unlock()

	go func() {
		defer h.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				pollCtx, pollCancel := context.WithTimeout(runCtx, 15*time.Second)
				_, _ = h.PollOnce(pollCtx)
				pollCancel()
			}
		}
	}()
}

// Stop terminates the background task polling loop and waits for it to exit cleanly.
func (h *HandoffReceiver) Stop() {
	h.mu.Lock()
	cancel := h.cancel
	h.cancel = nil
	h.running = false
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	h.wg.Wait()
}

// Status returns a thread-safe snapshot of HandoffReceiver metrics and recent receipts.
func (h *HandoffReceiver) Status() HandoffStatusSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	pendingCopy := make(map[string]string, len(h.pendingTaskByApproval))
	for k, v := range h.pendingTaskByApproval {
		pendingCopy[k] = v
	}
	receiptsCopy := make([]HandoffReceipt, len(h.recentReceipts))
	copy(receiptsCopy, h.recentReceipts)
	return HandoffStatusSnapshot{
		Running:               h.running,
		LocalCount:            h.localCount,
		RemoteCount:           h.remoteCount,
		PendingRemoteApproval: pendingCopy,
		LastPollAt:            h.lastPollAt,
		LastPollError:         h.lastPollError,
		RecentReceipts:        receiptsCopy,
	}
}

// ExecuteLocalTask runs a same-machine direct loopback handoff task, enforcing runner_mode
// security boundaries and reporting only a lightweight sanitized receipt to the router.
func (h *HandoffReceiver) ExecuteLocalTask(ctx context.Context, task HandoffTask, remoteAddr string) HandoffReceipt {
	if strings.TrimSpace(task.TaskID) == "" {
		task.TaskID = newShortID("hoff")
	}
	runnerMode := normalizeHandoffRunnerMode(task.RunnerMode)
	payloadBytes := task.PayloadBytes
	if len(task.Payload) > payloadBytes {
		payloadBytes = len(task.Payload)
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)

	// Hard security guard: even on local endpoint, a task declaring a non-loopback SourceIP
	// is treated as cross-machine and strictly prohibited from local_agent_cli / agentic_action.
	if err := validateCrossMachineTaskPolicy(task, remoteAddr, false); err != nil {
		rec := HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusRejected,
			RunnerMode:   runnerMode,
			Channel:      handoffChannelLocal,
			PayloadBytes: payloadBytes,
			Error:        err.Error(),
			CompletedAt:  nowStr,
		}
		h.recordReceipt(rec, true)
		_ = h.reportLocalReceipt(ctx, rec)
		return rec
	}

	var rec HandoffReceipt
	switch runnerMode {
	case RunnerModeLocalAgentCLI:
		rec = h.executeLocalAgentCLI(ctx, task, remoteAddr, payloadBytes)
	default:
		rec = h.executeDesktopPrimitive(ctx, task, handoffChannelLocal, payloadBytes)
	}

	h.recordReceipt(rec, true)
	_ = h.reportLocalReceipt(ctx, rec)
	return rec
}

// PollOnce polls the router for pending cross-machine handoff tasks via GET /api/handoff/tasks/poll,
// executes each task under strict cross-machine security guardrails, and updates the router via
// POST /api/handoff/tasks/update.
func (h *HandoffReceiver) PollOnce(ctx context.Context) ([]HandoffReceipt, error) {
	rc, tok, err := h.resolveRouterClient()
	if err != nil {
		h.setPollMeta(err)
		return nil, err
	}

	pollURL := rc.baseURL() + "/api/handoff/tasks/poll?claim=1"
	h.mu.Lock()
	cid := h.clientID
	h.mu.Unlock()
	if cid != "" {
		pollURL += "&client_id=" + url.QueryEscape(cid)
	}

	respMap, _, _, err := rc.doJSON(ctx, http.MethodGet, pollURL, tok, nil, 10*time.Second)
	if err != nil {
		h.setPollMeta(err)
		return nil, err
	}
	h.setPollMeta(nil)

	tasks := extractPolledHandoffTasks(respMap)
	if len(tasks) == 0 {
		return []HandoffReceipt{}, nil
	}

	results := make([]HandoffReceipt, 0, len(tasks))
	for _, task := range tasks {
		rec := h.handleRemoteTask(ctx, task)
		results = append(results, rec)
	}
	return results, nil
}

// CompletePendingApproval resolves a Red-tier pending approval for a cross-machine handoff task
// and reports the final completed/rejected status back to POST /api/handoff/tasks/update.
func (h *HandoffReceiver) CompletePendingApproval(ctx context.Context, approvalID string, approve bool) (HandoffReceipt, error) {
	id := strings.TrimSpace(approvalID)
	if id == "" {
		return HandoffReceipt{}, errors.New("approval_id 不能为空")
	}
	if h.engine == nil {
		return HandoffReceipt{}, errors.New("桌面原语引擎未初始化")
	}

	h.mu.Lock()
	taskID := h.pendingTaskByApproval[id]
	h.mu.Unlock()

	pa, wbReceipt, err := h.engine.ApprovePending(ctx, id, approve)
	nowStr := time.Now().UTC().Format(time.RFC3339)

	status := handoffStatusCompleted
	if !approve || pa.Status == ApprovalStatusRejected || pa.Status == ApprovalStatusExpired {
		status = handoffStatusRejected
	} else if err != nil {
		status = handoffStatusFailed
	}

	sanitized := sanitizeReceiptForRouter(&wbReceipt, h.engine.DLP())
	rec := HandoffReceipt{
		TaskID:      firstNonEmptyStr(taskID, id),
		Status:      status,
		RunnerMode:  RunnerModeDesktopPrimitive,
		Channel:     handoffChannelRemotePoll,
		ApprovalID:  id,
		Receipt:     sanitized,
		CompletedAt: nowStr,
	}
	if err != nil {
		rec.Error = err.Error()
	}

	h.mu.Lock()
	delete(h.pendingTaskByApproval, id)
	h.mu.Unlock()

	h.recordReceipt(rec, false)
	if taskID != "" {
		_ = h.reportRemoteTaskUpdate(ctx, rec)
	}
	return rec, err
}

func (h *HandoffReceiver) handleRemoteTask(ctx context.Context, task HandoffTask) HandoffReceipt {
	if strings.TrimSpace(task.TaskID) == "" {
		task.TaskID = newShortID("rtask")
	}
	runnerMode := normalizeHandoffRunnerMode(task.RunnerMode)
	payloadBytes := task.PayloadBytes
	if len(task.Payload) > payloadBytes {
		payloadBytes = len(task.Payload)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339)

	// Hard security iron law: cross-machine / router-polled tasks are STRICTLY forbidden
	// from triggering local_agent_cli or agentic_action.
	if err := validateCrossMachineTaskPolicy(task, task.SourceIP, true); err != nil {
		rec := HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusRejected,
			RunnerMode:   runnerMode,
			Channel:      handoffChannelRemotePoll,
			PayloadBytes: payloadBytes,
			Error:        err.Error(),
			CompletedAt:  nowStr,
		}
		h.recordReceipt(rec, false)
		_ = h.reportRemoteTaskUpdate(ctx, rec)
		return rec
	}

	rec := h.executeDesktopPrimitive(ctx, task, handoffChannelRemotePoll, payloadBytes)
	if rec.Status == handoffStatusPendingApproval && rec.ApprovalID != "" {
		h.mu.Lock()
		h.pendingTaskByApproval[rec.ApprovalID] = task.TaskID
		h.mu.Unlock()
	}

	h.recordReceipt(rec, false)
	_ = h.reportRemoteTaskUpdate(ctx, rec)
	return rec
}

func (h *HandoffReceiver) executeDesktopPrimitive(ctx context.Context, task HandoffTask, channel string, payloadBytes int) HandoffReceipt {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if h.engine == nil {
		return HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusFailed,
			RunnerMode:   RunnerModeDesktopPrimitive,
			Channel:      channel,
			PayloadBytes: payloadBytes,
			Error:        "桌面原语引擎未初始化",
			CompletedAt:  nowStr,
		}
	}

	args := make(map[string]any, len(task.Args)+1)
	for k, v := range task.Args {
		args[k] = v
	}
	if task.Payload != "" {
		if _, exists := args["content"]; !exists {
			args["content"] = task.Payload
		}
	}

	resp := h.engine.Execute(ctx, DesktopPrimitiveRequest{
		Primitive:     strings.TrimSpace(task.Primitive),
		Action:        strings.TrimSpace(task.Action),
		Args:          args,
		DryRun:        task.DryRun,
		SanitizeForAI: task.SanitizeForAI,
	})

	status := handoffStatusCompleted
	switch resp.Status {
	case "pending_approval":
		status = handoffStatusPendingApproval
	case "rejected":
		status = handoffStatusRejected
	case "failed":
		status = handoffStatusFailed
	case "executed", "dry_run":
		status = handoffStatusCompleted
	default:
		if !resp.OK {
			status = handoffStatusFailed
		}
	}

	approvalID := ""
	if resp.Approval != nil {
		approvalID = resp.Approval.ID
	} else if resp.Receipt != nil {
		approvalID = resp.Receipt.ApprovalID
	}

	return HandoffReceipt{
		TaskID:       task.TaskID,
		Status:       status,
		RunnerMode:   RunnerModeDesktopPrimitive,
		Channel:      channel,
		ApprovalID:   approvalID,
		Receipt:      sanitizeReceiptForRouter(resp.Receipt, h.engine.DLP()),
		PayloadBytes: payloadBytes,
		Error:        resp.Error,
		CompletedAt:  nowStr,
	}
}

func (h *HandoffReceiver) executeLocalAgentCLI(ctx context.Context, task HandoffTask, remoteAddr string, payloadBytes int) HandoffReceipt {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	if err := ValidateCLIModeAccess(CLIModeAgenticAction, task.RunnerMode, remoteAddr); err != nil {
		return HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusRejected,
			RunnerMode:   RunnerModeLocalAgentCLI,
			Channel:      handoffChannelLocal,
			PayloadBytes: payloadBytes,
			Error:        err.Error(),
			CompletedAt:  nowStr,
		}
	}
	if ResolveEffectiveDisableTools(CLIModeAgenticAction, false, task.HasUntrustedWebData) {
		return HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusRejected,
			RunnerMode:   RunnerModeLocalAgentCLI,
			Channel:      handoffChannelLocal,
			PayloadBytes: payloadBytes,
			Error:        "安全策略拒绝：包含不可信外部网页数据时禁止启用 local_agent_cli 工具执行",
			CompletedAt:  nowStr,
		}
	}

	h.mu.Lock()
	fn := h.localCLIFn
	h.mu.Unlock()
	if fn == nil {
		return HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusFailed,
			RunnerMode:   RunnerModeLocalAgentCLI,
			Channel:      handoffChannelLocal,
			PayloadBytes: payloadBytes,
			Error:        "本机 local_agent_cli 执行器未配置",
			CompletedAt:  nowStr,
		}
	}

	wbReceipt, err := fn(ctx, task)
	var dlp *LocalDLPShield
	if h.engine != nil {
		dlp = h.engine.DLP()
	}
	sanitized := sanitizeReceiptForRouter(&wbReceipt, dlp)
	if err != nil {
		return HandoffReceipt{
			TaskID:       task.TaskID,
			Status:       handoffStatusFailed,
			RunnerMode:   RunnerModeLocalAgentCLI,
			Channel:      handoffChannelLocal,
			Receipt:      sanitized,
			PayloadBytes: payloadBytes,
			Error:        err.Error(),
			CompletedAt:  nowStr,
		}
	}
	return HandoffReceipt{
		TaskID:       task.TaskID,
		Status:       handoffStatusCompleted,
		RunnerMode:   RunnerModeLocalAgentCLI,
		Channel:      handoffChannelLocal,
		Receipt:      sanitized,
		PayloadBytes: payloadBytes,
		CompletedAt:  nowStr,
	}
}

func validateCrossMachineTaskPolicy(task HandoffTask, remoteAddr string, isRemotePoll bool) error {
	wantsCLI := strings.EqualFold(strings.TrimSpace(task.RunnerMode), RunnerModeLocalAgentCLI)
	wantsAgentic := NormalizeCLIMode(task.CLIMode) == CLIModeAgenticAction

	if isRemotePoll {
		if wantsCLI || wantsAgentic {
			return errors.New("安全铁律拒绝：跨机/路由器轮询任务严禁触发 local_agent_cli 或 agentic_action 模式")
		}
		return nil
	}

	if srcIP := strings.TrimSpace(task.SourceIP); srcIP != "" && !isLoopbackRemoteAddr(srcIP) {
		if wantsCLI || wantsAgentic {
			return fmt.Errorf("安全铁律拒绝：跨 IP 任务 (%s) 严禁触发 local_agent_cli 或 agentic_action 模式", srcIP)
		}
	}
	if wantsCLI || wantsAgentic {
		if err := ValidateCLIModeAccess(CLIModeAgenticAction, task.RunnerMode, remoteAddr); err != nil {
			return err
		}
	}
	return nil
}

func normalizeHandoffRunnerMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case RunnerModeLocalAgentCLI:
		return RunnerModeLocalAgentCLI
	default:
		return RunnerModeDesktopPrimitive
	}
}

// sanitizeReceiptForRouter returns a lightweight, router-safe copy of WhiteBoxActionReceipt
// with raw payload content stripped and optional DLP redaction applied.
func sanitizeReceiptForRouter(r *WhiteBoxActionReceipt, dlp *LocalDLPShield) *WhiteBoxActionReceipt {
	if r == nil {
		return nil
	}
	cp := *r
	// Never forward arbitrary Detail maps that might contain large file/payload bodies to the router.
	cp.Detail = nil
	if dlp != nil {
		cp.Summary, _ = dlp.SanitizeText(cp.Summary)
		cp.BeforeSummary, _ = dlp.SanitizeText(cp.BeforeSummary)
		cp.AfterSummary, _ = dlp.SanitizeText(cp.AfterSummary)
		cp.TargetPath, _ = dlp.SanitizeText(cp.TargetPath)
	}
	return &cp
}

func buildRouterHandoffReceiptPayload(rec HandoffReceipt, transport string) map[string]any {
	risk := "green"
	snapID := ""
	summary := ""
	action := ""
	fieldLabel := ""
	beforeVal := ""
	afterVal := ""
	reversible := false

	if rec.Receipt != nil {
		if r := strings.ToLower(strings.TrimSpace(rec.Receipt.RiskLevel)); r != "" {
			risk = r
		}
		snapID = strings.TrimSpace(rec.Receipt.SnapshotID)
		summary = strings.TrimSpace(rec.Receipt.Summary)
		action = strings.TrimSpace(rec.Receipt.Action)
		fieldLabel = strings.TrimSpace(rec.Receipt.Primitive)
		beforeVal = strings.TrimSpace(rec.Receipt.BeforeSummary)
		afterVal = strings.TrimSpace(rec.Receipt.AfterSummary)
		reversible = rec.Receipt.CanRollback
	}
	if rec.Status == handoffStatusPendingApproval {
		risk = "red"
	}
	if action == "" {
		action = firstNonEmptyStr(rec.RunnerMode, "desktop_handoff")
	}
	if summary == "" {
		if strings.TrimSpace(rec.Error) != "" {
			summary = strings.TrimSpace(rec.Error)
		} else {
			summary = fmt.Sprintf("桌面端接力任务 %s 状态：%s", rec.TaskID, rec.Status)
		}
	}
	if fieldLabel == "" {
		fieldLabel = firstNonEmptyStr(action, "跨端协同接力任务")
	}
	return map[string]any{
		"risk_level":   risk,
		"snapshot_id":  snapID,
		"summary":      summary,
		"transport":    transport,
		"action":       action,
		"field_label":  fieldLabel,
		"before_value": beforeVal,
		"after_value":  afterVal,
		"reversible":   reversible,
	}
}

func (h *HandoffReceiver) reportLocalReceipt(ctx context.Context, rec HandoffReceipt) error {
	rc, tok, err := h.resolveRouterClient()
	if err != nil {
		return err
	}
	payload := buildRouterHandoffReceiptPayload(rec, "loopback_fastpath")
	payload["task_id"] = rec.TaskID
	payload["status"] = rec.Status
	payload["runner_mode"] = rec.RunnerMode
	payload["channel"] = rec.Channel
	if rec.PayloadBytes > 0 {
		payload["payload_bytes"] = rec.PayloadBytes
	}
	if rec.CompletedAt != "" {
		payload["completed_at"] = rec.CompletedAt
	}
	_, _, _, err = rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/handoff/receipts", tok, payload, 8*time.Second)
	return err
}

func (h *HandoffReceiver) reportRemoteTaskUpdate(ctx context.Context, rec HandoffReceipt) error {
	rc, tok, err := h.resolveRouterClient()
	if err != nil {
		return err
	}
	wb := buildRouterHandoffReceiptPayload(rec, "router_queue")
	payload := map[string]any{
		"task_id":          rec.TaskID,
		"status":           rec.Status,
		"runner_mode":      rec.RunnerMode,
		"channel":          rec.Channel,
		"whitebox_receipt": wb,
		"completed_at":     rec.CompletedAt,
	}
	if rec.ApprovalID != "" {
		payload["approval_id"] = rec.ApprovalID
	}
	if rec.Receipt != nil {
		payload["receipt"] = rec.Receipt
	}
	if strings.TrimSpace(rec.Error) != "" {
		payload["error"] = strings.TrimSpace(rec.Error)
	}
	if rec.Status == handoffStatusPendingApproval {
		prompt := ""
		if s, ok := wb["summary"].(string); ok && strings.TrimSpace(s) != "" {
			prompt = strings.TrimSpace(s)
		} else {
			prompt = "高危桌面操作待本机人工确认"
		}
		payload["approval_prompt"] = prompt
		payload["approval_timeout_sec"] = 300
		payload["progress_message"] = prompt
	}
	_, _, _, err = rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/handoff/tasks/update", tok, payload, 8*time.Second)
	return err
}

func (h *HandoffReceiver) resolveRouterClient() (*RouterClient, string, error) {
	if h.routerClientFn == nil {
		return nil, "", errors.New("路由器客户端未配置")
	}
	rc, tok, err := h.routerClientFn()
	if err != nil {
		return nil, "", err
	}
	if rc == nil || strings.TrimSpace(tok) == "" {
		return nil, "", errors.New("电脑助手尚未配对路由器")
	}
	return rc, strings.TrimSpace(tok), nil
}

func (h *HandoffReceiver) setPollMeta(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastPollAt = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		h.lastPollError = err.Error()
	} else {
		h.lastPollError = ""
	}
}

func (h *HandoffReceiver) recordReceipt(rec HandoffReceipt, isLocal bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if isLocal {
		h.localCount++
	} else {
		h.remoteCount++
	}
	h.recentReceipts = append(h.recentReceipts, rec)
	if len(h.recentReceipts) > defaultHandoffMaxReceipts {
		h.recentReceipts = h.recentReceipts[len(h.recentReceipts)-defaultHandoffMaxReceipts:]
	}
}

func extractPolledHandoffTasks(resp map[string]any) []HandoffTask {
	if resp == nil {
		return nil
	}
	inner := nestedPayload(resp)
	var rawTasks any
	for _, m := range []map[string]any{inner, resp} {
		if m == nil {
			continue
		}
		if v, ok := m["tasks"]; ok && v != nil {
			rawTasks = v
			break
		}
	}
	if rawTasks == nil {
		return nil
	}
	b, err := json.Marshal(rawTasks)
	if err != nil {
		return nil
	}
	var rawItems []map[string]any
	if err := json.Unmarshal(b, &rawItems); err != nil {
		return nil
	}
	tasks := make([]HandoffTask, 0, len(rawItems))
	for _, item := range rawItems {
		if item == nil {
			continue
		}
		t := HandoffTask{
			TaskID:              firstString(item, "task_id", "id"),
			Source:              firstString(item, "source", "creator_owner"),
			SourceIP:            firstString(item, "source_ip", "creator_ip"),
			RunnerMode:          firstString(item, "runner_mode"),
			CLIMode:             firstString(item, "cli_mode", "agent_mode"),
			Primitive:           firstString(item, "primitive"),
			Action:              firstString(item, "action"),
			CreatedAt:           firstString(item, "created_at"),
			PayloadBytes:        extractIntField(item, "payload_bytes"),
			DryRun:              extractBoolField(item, "dry_run"),
			SanitizeForAI:       extractBoolField(item, "sanitize_for_ai"),
			HasUntrustedWebData: extractBoolField(item, "has_untrusted_web_data"),
		}
		if rawArgs, ok := item["args"].(map[string]any); ok && rawArgs != nil {
			t.Args = make(map[string]any, len(rawArgs))
			for k, v := range rawArgs {
				t.Args[k] = v
			}
		}
		switch pv := item["payload"].(type) {
		case string:
			t.Payload = pv
		case map[string]any:
			if t.Primitive == "" {
				t.Primitive = firstString(pv, "primitive")
			}
			if subAct := firstString(pv, "action"); subAct != "" {
				// Prefer explicit primitive sub-action when outer action is generic.
				if t.Action == "" || t.Action == "desktop_primitive" || t.Action == t.Primitive {
					t.Action = subAct
				}
			}
			if !t.DryRun && extractBoolField(pv, "dry_run") {
				t.DryRun = true
			}
			if !t.SanitizeForAI && extractBoolField(pv, "sanitize_for_ai") {
				t.SanitizeForAI = true
			}
			if !t.HasUntrustedWebData && extractBoolField(pv, "has_untrusted_web_data") {
				t.HasUntrustedWebData = true
			}
			if subArgs, ok := pv["args"].(map[string]any); ok && subArgs != nil {
				if t.Args == nil {
					t.Args = make(map[string]any, len(subArgs))
				}
				for k, v := range subArgs {
					if _, exists := t.Args[k]; !exists {
						t.Args[k] = v
					}
				}
			}
			if content, ok := pv["content"].(string); ok && t.Payload == "" {
				t.Payload = content
			}
			for k, v := range pv {
				switch k {
				case "primitive", "action", "args", "dry_run", "sanitize_for_ai", "has_untrusted_web_data":
					continue
				default:
					if t.Args == nil {
						t.Args = make(map[string]any)
					}
					if _, exists := t.Args[k]; !exists {
						t.Args[k] = v
					}
				}
			}
		}
		tasks = append(tasks, t)
	}
	return tasks
}

func extractBoolField(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	if b, ok := m[key].(bool); ok {
		return b
	}
	return false
}

// --- AppController Registry for WebPanelServer Handlers ---

var (
	handoffReceiverRegistryMu sync.Mutex
	handoffReceiverRegistry   = make(map[*AppController]*HandoffReceiver)
)

// SetHandoffReceiver binds a specific HandoffReceiver instance to an AppController.
func SetHandoffReceiver(app *AppController, hr *HandoffReceiver) {
	handoffReceiverRegistryMu.Lock()
	defer handoffReceiverRegistryMu.Unlock()
	if hr == nil {
		delete(handoffReceiverRegistry, app)
		return
	}
	handoffReceiverRegistry[app] = hr
}

// GetHandoffReceiver returns the HandoffReceiver associated with app, lazily initializing one if needed.
func GetHandoffReceiver(app *AppController) *HandoffReceiver {
	handoffReceiverRegistryMu.Lock()
	defer handoffReceiverRegistryMu.Unlock()
	if hr, ok := handoffReceiverRegistry[app]; ok && hr != nil {
		return hr
	}
	var engine *DesktopPrimitivesEngine
	var clientID string
	if app != nil {
		engine = app.desktopPrimitives
		app.mu.RLock()
		clientID = app.clientID
		app.mu.RUnlock()
	}
	hr := NewHandoffReceiver(engine, func() (*RouterClient, string, error) {
		if app == nil {
			return nil, "", errors.New("应用控制器未初始化")
		}
		_, _, creds := app.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return nil, "", errors.New("电脑助手尚未配对路由器")
		}
		return NewRouterClientForCreds(*creds), strings.TrimSpace(creds.McpToken), nil
	})
	hr.SetClientID(clientID)
	handoffReceiverRegistry[app] = hr
	return hr
}

// requireHandoffLocalAuth enforces loopback RemoteAddr + loopback Host AND either:
// 1) exact OfficialBrowserExtensionOrigin, or
// 2) valid local control same-origin or valid constant-time Bearer Token.
func (wp *WebPanelServer) requireHandoffLocalAuth(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "仅允许本机回环地址访问同机接力直收通道",
		})
		return false
	}
	host := strings.TrimSpace(r.Host)
	if host != "" && !isLoopbackRemoteAddr(host) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "拒绝来自非本机 Host 的接力直收请求",
		})
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if IsOfficialBrowserExtensionOrigin(origin) {
			return true
		}
		lowOrigin := strings.ToLower(origin)
		lowHost := strings.ToLower(host)
		if lowHost != "" && (lowOrigin == "http://"+lowHost || lowOrigin == "https://"+lowHost) {
			return true
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "拒绝来自未授权 Origin 的接力直收请求",
		})
		return false
	}

	if extractDesktopBearerToken(r) != "" {
		if !wp.hasValidLocalBearerToken(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"ok":    false,
				"error": "本机 Bearer Token 校验失败",
			})
			return false
		}
		return true
	}

	return wp.requireLocalControlOrigin(w, r)
}

// handleHandoffLocal handles POST /api/handoff/local for same-machine large-payload handoff.
func (wp *WebPanelServer) handleHandoffLocal(w http.ResponseWriter, r *http.Request) {
	setOfficialExtensionCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		if !isLoopbackRemoteAddr(r.RemoteAddr) || !IsOfficialBrowserExtensionOrigin(r.Header.Get("Origin")) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "forbidden"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireHandoffLocalAuth(w, r) {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, HandoffMaxLocalPayloadBytes)
	var task HandoffTask
	if err := json.NewDecoder(r.Body).Decode(&task); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "接力任务载荷解析失败：" + err.Error(),
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	hr := GetHandoffReceiver(wp.app)
	rec := hr.ExecuteLocalTask(ctx, task, r.RemoteAddr)

	statusCode := http.StatusOK
	ok := true
	switch rec.Status {
	case handoffStatusRejected:
		statusCode = http.StatusForbidden
		ok = false
	case handoffStatusFailed:
		statusCode = http.StatusBadRequest
		ok = false
	case handoffStatusPendingApproval:
		statusCode = http.StatusAccepted
		ok = true
	}
	writeJSON(w, statusCode, map[string]any{
		"ok":      ok,
		"status":  rec.Status,
		"receipt": rec,
	})
}

// handleHandoffStatus handles GET /api/handoff/status for the local control panel.
func (wp *WebPanelServer) handleHandoffStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	hr := GetHandoffReceiver(wp.app)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"handoff": hr.Status(),
	})
}
