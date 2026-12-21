package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DesktopWorkspaceCandidate represents a quick-add workspace directory on the current host.
type DesktopWorkspaceCandidate struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Path   string `json:"path"`
	Added  bool   `json:"added"`
	Exists bool   `json:"exists"`
}

// DesktopGuardConfigUpdate carries partial updates for AI quota guard and local DLP shield settings.
type DesktopGuardConfigUpdate struct {
	HostFirstEnabled      *bool `json:"host_first_enabled,omitempty"`
	DailyShareSoftLimit   *int  `json:"daily_share_soft_limit,omitempty"`
	FastTierProtectStrong *bool `json:"fast_tier_protect_strong,omitempty"`
	DLPEnabled            *bool `json:"dlp_enabled,omitempty"`
	DLPAlwaysMaskSecrets  *bool `json:"dlp_always_mask_secrets,omitempty"`
	DLPMaskPII            *bool `json:"dlp_mask_pii,omitempty"`
	DLPMaskUserPaths      *bool `json:"dlp_mask_user_paths,omitempty"`
}

// DesktopGuardStatusSnapshot is the unified white-box status returned by GET /api/desktop/v1/guard/status.
type DesktopGuardStatusSnapshot struct {
	Workspaces        []string                    `json:"workspaces"`
	QuickCandidates   []DesktopWorkspaceCandidate `json:"quick_candidates"`
	PendingApprovals  []PendingApproval           `json:"pending_approvals"`
	PendingRedCount   int                         `json:"pending_red_count"`
	RecentReceipts    []WhiteBoxActionReceipt     `json:"recent_receipts"`
	Snapshots         []SnapshotEntry             `json:"snapshots"`
	DLP               LocalDLPStatus              `json:"dlp"`
	Quota             LocalAIQuotaSnapshot        `json:"quota"`
	RoamingSentinel   *RoamingSentinelStatus      `json:"roaming_sentinel,omitempty"`
	UpdatedAt         string                      `json:"updated_at"`
}

func (a *AppController) persistSettingsNow() error {
	a.mu.RLock()
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.RUnlock()
	if strings.TrimSpace(sPath) == "" {
		return nil
	}
	return SaveHelperSettingsAt(sPath, settings)
}

// QuickDesktopWorkspaceCandidates returns existing common user directories (Desktop / Documents).
func (a *AppController) QuickDesktopWorkspaceCandidates() []DesktopWorkspaceCandidate {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return []DesktopWorkspaceCandidate{}
	}
	existing := make(map[string]struct{})
	if a.safetyGuard != nil {
		for _, ws := range a.safetyGuard.Workspaces() {
			existing[canonicalPathKey(ws)] = struct{}{}
		}
	}

	candidates := []struct {
		key   string
		label string
		rel   string
	}{
		{key: "desktop", label: "桌面", rel: "Desktop"},
		{key: "documents", label: "文档", rel: "Documents"},
	}

	out := make([]DesktopWorkspaceCandidate, 0, len(candidates))
	for _, c := range candidates {
		dir := filepath.Join(home, c.rel)
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		resolved := dir
		if r, rerr := filepath.EvalSymlinks(dir); rerr == nil {
			resolved = filepath.Clean(r)
		}
		_, added := existing[canonicalPathKey(resolved)]
		out = append(out, DesktopWorkspaceCandidate{
			Key:    c.key,
			Label:  c.label,
			Path:   resolved,
			Added:  added,
			Exists: true,
		})
	}
	return out
}

// GetDesktopGuardStatus aggregates workspace allowlists, pending Red approvals, receipts/snapshots,
// local DLP metrics, AI quota protection, and proactive roaming anti-ban sentinel status.
func (a *AppController) GetDesktopGuardStatus() DesktopGuardStatusSnapshot {
	var workspaces []string
	var pending []PendingApproval
	if a.safetyGuard != nil {
		workspaces = a.safetyGuard.Workspaces()
		pending = a.safetyGuard.ListPendingApprovals()
	} else {
		workspaces = []string{}
		pending = []PendingApproval{}
	}

	var receipts []WhiteBoxActionReceipt
	var snaps []SnapshotEntry
	if a.snapshotStore != nil {
		receipts = a.snapshotStore.ListReceipts(20)
		snaps = a.snapshotStore.ListSnapshots(20)
	} else {
		receipts = []WhiteBoxActionReceipt{}
		snaps = []SnapshotEntry{}
	}

	dlpSt := LocalDLPStatus{
		Enabled:           true,
		AlwaysMaskSecrets: true,
		MaskPII:           true,
		MaskUserPaths:     true,
	}
	if a.dlpShield != nil {
		dlpSt = a.dlpShield.Status()
	}

	var quotaSnap LocalAIQuotaSnapshot
	if a.aiPool != nil {
		quotaSnap = a.aiPool.QuotaSnapshot()
	}

	var sentinelSt *RoamingSentinelStatus
	if a.roamingSentinel != nil {
		st := a.roamingSentinel.Status()
		if st.CheckedAt == "" && a.autopilot != nil {
			autoSt := a.autopilot.Status()
			if autoSt.RoamingSentinel != nil {
				cp := *autoSt.RoamingSentinel
				sentinelSt = &cp
			}
		} else {
			cp := st
			sentinelSt = &cp
		}
	}

	return DesktopGuardStatusSnapshot{
		Workspaces:       workspaces,
		QuickCandidates:  a.QuickDesktopWorkspaceCandidates(),
		PendingApprovals: pending,
		PendingRedCount:  len(pending),
		RecentReceipts:   receipts,
		Snapshots:        snaps,
		DLP:              dlpSt,
		Quota:            quotaSnap,
		RoamingSentinel:  sentinelSt,
		UpdatedAt:        time.Now().UTC().Format(time.RFC3339),
	}
}

// AddDesktopWorkspace validates, authorizes, and persists a workspace directory.
func (a *AppController) AddDesktopWorkspace(dir string) ([]string, error) {
	if a.safetyGuard == nil {
		return nil, errors.New("安全工作区护栏未初始化")
	}
	list, err := a.safetyGuard.AddWorkspace(dir)
	if err != nil {
		return list, err
	}
	_ = a.persistSettingsNow()
	return list, nil
}

// RemoveDesktopWorkspace removes an authorized workspace directory and persists settings.
func (a *AppController) RemoveDesktopWorkspace(dir string) []string {
	if a.safetyGuard == nil {
		return []string{}
	}
	list := a.safetyGuard.RemoveWorkspace(dir)
	_ = a.persistSettingsNow()
	return list
}

// ExecuteDesktopPrimitive runs or dry-runs a D1~D4 desktop primitive through DesktopPrimitivesEngine.
func (a *AppController) ExecuteDesktopPrimitive(ctx context.Context, req DesktopPrimitiveRequest) DesktopPrimitiveResponse {
	if a.desktopPrimitives == nil {
		return failResp(req.Primitive, req.Action, RiskGreen, "桌面原语引擎未初始化")
	}
	return a.desktopPrimitives.Execute(ctx, req)
}

// DecideDesktopApproval approves or rejects a pending Red-tier action.
func (a *AppController) DecideDesktopApproval(ctx context.Context, id string, approve bool) (PendingApproval, WhiteBoxActionReceipt, error) {
	if a.desktopPrimitives == nil {
		return PendingApproval{}, WhiteBoxActionReceipt{}, errors.New("桌面原语引擎未初始化")
	}
	pa, rcpt, err := a.desktopPrimitives.ApprovePending(ctx, strings.TrimSpace(id), approve)
	if a.sentinel != nil {
		okFlag := approve && err == nil && pa.Status == ApprovalStatusApproved
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		var wbPtr *WhiteBoxActionReceipt
		if strings.TrimSpace(rcpt.ReceiptID) != "" || strings.TrimSpace(rcpt.Summary) != "" {
			wbPtr = &rcpt
		}
		_ = a.sentinel.CompletePendingApproval(ctx, strings.TrimSpace(id), approve, okFlag, wbPtr, errMsg)
	}
	return pa, rcpt, err
}

// RollbackDesktopSnapshot rolls back a file or clipboard snapshot by ID.
func (a *AppController) RollbackDesktopSnapshot(id string) (WhiteBoxActionReceipt, error) {
	if a.desktopPrimitives == nil {
		return WhiteBoxActionReceipt{}, errors.New("桌面原语引擎未初始化")
	}
	return a.desktopPrimitives.RollbackSnapshot(strings.TrimSpace(id))
}

// UpdateDesktopGuardConfig updates and persists AI quota guard & local DLP shield settings.
func (a *AppController) UpdateDesktopGuardConfig(req DesktopGuardConfigUpdate) (DesktopGuardStatusSnapshot, error) {
	if req.DailyShareSoftLimit != nil && (*req.DailyShareSoftLimit < 0 || *req.DailyShareSoftLimit > 99999) {
		return a.GetDesktopGuardStatus(), errors.New("每日对外共享软上限必须在 0 到 99999 之间")
	}
	if a.aiPool != nil {
		qCfg := a.aiPool.QuotaConfig()
		if req.HostFirstEnabled != nil {
			qCfg.HostFirstEnabled = *req.HostFirstEnabled
		}
		if req.DailyShareSoftLimit != nil {
			qCfg.DailyShareSoftLimit = *req.DailyShareSoftLimit
		}
		if req.FastTierProtectStrong != nil {
			qCfg.FastTierProtectStrong = *req.FastTierProtectStrong
		}
		a.aiPool.SetQuotaConfig(qCfg)
	}
	if a.dlpShield != nil {
		dCfg := a.dlpShield.Config()
		if req.DLPEnabled != nil {
			dCfg.Enabled = *req.DLPEnabled
		}
		if req.DLPAlwaysMaskSecrets != nil {
			dCfg.AlwaysMaskSecrets = *req.DLPAlwaysMaskSecrets
		}
		if req.DLPMaskPII != nil {
			dCfg.MaskPII = *req.DLPMaskPII
		}
		if req.DLPMaskUserPaths != nil {
			dCfg.MaskUserPaths = *req.DLPMaskUserPaths
		}
		a.dlpShield.SetConfig(dCfg)
	}
	if err := a.persistSettingsNow(); err != nil {
		return a.GetDesktopGuardStatus(), err
	}
	return a.GetDesktopGuardStatus(), nil
}

// --- Loopback + Bearer Token Auth Gate for /api/desktop/v1/* and /mcp/local ---

func isDesktopOpenAPIPath(path string) bool {
	return path == "/mcp/local" || strings.HasPrefix(path, "/api/desktop/v1/")
}

func extractDesktopBearerToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

func constantTimeTokenEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (wp *WebPanelServer) hasValidLocalBearerToken(r *http.Request) bool {
	if wp == nil || wp.app == nil {
		return false
	}
	tok := extractDesktopBearerToken(r)
	if tok == "" {
		return false
	}
	wp.app.mu.RLock()
	var mcpTok string
	if wp.app.creds != nil {
		mcpTok = strings.TrimSpace(wp.app.creds.McpToken)
	}
	gwTok := strings.TrimSpace(wp.app.computeGwToken)
	wp.app.mu.RUnlock()

	return constantTimeTokenEqual(tok, mcpTok) || constantTimeTokenEqual(tok, gwTok)
}

// requireDesktopAPIAuth enforces loopback RemoteAddr + loopback Host + anti-CSRF Origin check,
// and allows either same-origin local WebPanel requests or local loopback clients carrying
// a valid paired Bearer Token (creds.McpToken or computeGwToken).
func (wp *WebPanelServer) requireDesktopAPIAuth(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "仅允许本机回环地址访问桌面开放接口"})
		return false
	}
	host := strings.TrimSpace(r.Host)
	if host != "" && !isLoopbackRemoteAddr(host) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自非本机域名的桌面开放接口请求"})
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		lowOrigin := strings.ToLower(origin)
		lowHost := strings.ToLower(host)
		if lowHost == "" || (lowOrigin != "http://"+lowHost && lowOrigin != "https://"+lowHost) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自跨站外部页面的桌面开放接口请求"})
			return false
		}
		return true
	}
	// When no Origin header is present (CLI / local agent / same-machine tool):
	// allow if a valid Bearer Token is presented OR fallback to requireLocalControlOrigin.
	if extractDesktopBearerToken(r) != "" {
		if !wp.hasValidLocalBearerToken(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "本机 Bearer Token 校验失败"})
			return false
		}
		return true
	}
	return wp.requireLocalControlOrigin(w, r)
}

// --- HTTP Handlers for /api/desktop/v1/* ---

func (wp *WebPanelServer) handleDesktopV1Primitives(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("format")), "openai") {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"tools": ExportDesktopOpenAITools(),
		})
		return
	}
	var specs []DesktopPrimitiveSpec
	if wp.app.desktopPrimitives != nil {
		specs = wp.app.desktopPrimitives.ListPrimitives()
	} else {
		specs = []DesktopPrimitiveSpec{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"primitives": specs,
	})
}

func (wp *WebPanelServer) handleDesktopV1OpenAITools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"tools": ExportDesktopOpenAITools(),
	})
}

func (wp *WebPanelServer) handleDesktopV1Execute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2*1024*1024)
	var req DesktopPrimitiveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	resp := wp.app.ExecuteDesktopPrimitive(ctx, req)
	writeJSON(w, http.StatusOK, resp)
}

func (wp *WebPanelServer) handleDesktopV1Workspaces(w http.ResponseWriter, r *http.Request) {
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		var ws []string
		if wp.app.safetyGuard != nil {
			ws = wp.app.safetyGuard.Workspaces()
		} else {
			ws = []string{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"workspaces":       ws,
			"quick_candidates": wp.app.QuickDesktopWorkspaceCandidates(),
		})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		var req struct {
			Action string `json:"action"`
			Path   string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
			return
		}
		action := strings.ToLower(strings.TrimSpace(req.Action))
		switch action {
		case "add":
			list, err := wp.app.AddDesktopWorkspace(req.Path)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"ok":               false,
					"error":            err.Error(),
					"workspaces":       list,
					"quick_candidates": wp.app.QuickDesktopWorkspaceCandidates(),
				})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               true,
				"workspaces":       list,
				"quick_candidates": wp.app.QuickDesktopWorkspaceCandidates(),
			})
		case "remove":
			list := wp.app.RemoveDesktopWorkspace(req.Path)
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":               true,
				"workspaces":       list,
				"quick_candidates": wp.app.QuickDesktopWorkspaceCandidates(),
			})
		default:
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "action 仅支持 add 或 remove"})
		}
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (wp *WebPanelServer) handleDesktopV1Approvals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	var pending []PendingApproval
	if wp.app.safetyGuard != nil {
		pending = wp.app.safetyGuard.ListPendingApprovals()
	} else {
		pending = []PendingApproval{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"pending_approvals": pending,
		"pending_red_count": len(pending),
	})
}

func (wp *WebPanelServer) handleDesktopV1ApprovalsDecide(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	var req struct {
		ApprovalID string `json:"approval_id"`
		Approve    bool   `json:"approve"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ApprovalID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供有效的 approval_id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	pa, receipt, err := wp.app.DecideDesktopApproval(ctx, req.ApprovalID, req.Approve)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":       false,
			"error":    err.Error(),
			"approval": pa,
			"receipt":  receipt,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"approval": pa,
		"receipt":  receipt,
		"guard":    wp.app.GetDesktopGuardStatus(),
	})
}

func (wp *WebPanelServer) handleDesktopV1Snapshots(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	var snaps []SnapshotEntry
	var receipts []WhiteBoxActionReceipt
	if wp.app.snapshotStore != nil {
		snaps = wp.app.snapshotStore.ListSnapshots(30)
		receipts = wp.app.snapshotStore.ListReceipts(30)
	} else {
		snaps = []SnapshotEntry{}
		receipts = []WhiteBoxActionReceipt{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"snapshots": snaps,
		"receipts":  receipts,
	})
}

func (wp *WebPanelServer) handleDesktopV1SnapshotsRollback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.SnapshotID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供有效的 snapshot_id"})
		return
	}
	receipt, err := wp.app.RollbackDesktopSnapshot(req.SnapshotID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"receipt": receipt,
		"guard":   wp.app.GetDesktopGuardStatus(),
	})
}

func (wp *WebPanelServer) handleDesktopV1GuardStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"guard": wp.app.GetDesktopGuardStatus(),
	})
}

func (wp *WebPanelServer) handleDesktopV1GuardConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireDesktopAPIAuth(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req DesktopGuardConfigUpdate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "配置参数解析失败：" + err.Error()})
		return
	}
	st, err := wp.app.UpdateDesktopGuardConfig(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"guard": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"guard": st,
	})
}
