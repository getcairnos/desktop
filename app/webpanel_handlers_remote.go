package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func isLoopbackRemoteAddr(remoteAddr string) bool {
	addr := strings.TrimSpace(remoteAddr)
	if addr == "" {
		return false
	}
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (wp *WebPanelServer) requireLocalControlOrigin(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "仅允许本机控制面板执行系统服务操作"})
		return false
	}
	// Reject DNS rebinding attacks where Host is a non-loopback domain pointing to 127.0.0.1.
	host := strings.TrimSpace(r.Host)
	if host != "" && !isLoopbackRemoteAddr(host) {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自非本机域名的系统服务操作请求"})
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		lowOrigin := strings.ToLower(origin)
		lowHost := strings.ToLower(host)
		if lowHost == "" || (lowOrigin != "http://"+lowHost && lowOrigin != "https://"+lowHost) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "拒绝来自外部页面或第三方扩展的系统服务操作请求"})
			return false
		}
	}
	return true
}

func (wp *WebPanelServer) handleRoamingStatus(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetRoamingStatus(ctx, refresh))
}

func (wp *WebPanelServer) handleRoamingRebindHome(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	_, _, creds := wp.app.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":    false,
			"error": "尚未配对路由器，请先完成配对",
		})
		return
	}
	if !creds.EffectiveCanWrite() {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_READONLY",
			"error": readOnlyForbiddenMsg,
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8*1024)
	var req struct {
		Confirm *bool `json:"confirm"`
	}
	if r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Confirm != nil && !*req.Confirm {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": "必须经管理员确认后才允许重新绑定家庭路由器指纹",
			})
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	st, err := wp.app.RebindHomeRouter(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":             false,
			"error":          err.Error(),
			"roaming_status": st,
			"alerts":         wp.app.GetAntiRiskAlerts(),
		})
		return
	}
	msg := "已重新绑定当前路由器身份并完成内网核验。"
	if !st.LANVerified && strings.TrimSpace(st.LANMismatchReason) != "" {
		msg = "已更新家庭路由器档案，但当前内网核验仍未通过：" + st.LANMismatchReason
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"message":        msg,
		"roaming_status": st,
		"guard":          wp.app.GetRoamingGuardStatus(),
		"alerts":         wp.app.GetAntiRiskAlerts(),
		"status":         wp.app.StatusSnapshot(),
	})
}

func (wp *WebPanelServer) handleRoamingSyncFromRouter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	res, roamingSt, tunnelSt, err := wp.app.SyncRoamingConfigFromRouter(ctx)
	if err != nil {
		statusCode := http.StatusBadRequest
		errCode := ""
		var syncErr *RoamingSyncError
		if errors.As(err, &syncErr) {
			if syncErr.StatusCode >= 400 {
				statusCode = syncErr.StatusCode
			}
			errCode = syncErr.Code
		}
		writeJSON(w, statusCode, map[string]any{
			"ok":             false,
			"code":           errCode,
			"error":          err.Error(),
			"roaming_status": roamingSt,
			"tunnel_status":  tunnelSt,
			"status":         wp.app.StatusSnapshot(),
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"message":             res.Message,
		"router_name":         res.RouterName,
		"network_name":        res.NetworkName,
		"router_mesh_ip":      res.RouterMeshIP,
		"peers_count":         res.PeersCount,
		"enable_kcp":          res.EnableKCP,
		"auto_tunnel_enabled": res.AutoTunnelEnabled,
		"roaming_status":      roamingSt,
		"tunnel_status":       tunnelSt,
		"status":              wp.app.StatusSnapshot(),
	})
}

func (wp *WebPanelServer) handleRoamingGuardStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetRoamingGuardStatus())
}

func (wp *WebPanelServer) handleRoamingGuardConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	var req struct {
		SplitMode         *string `json:"split_mode"`
		FailClosedEnabled *bool   `json:"fail_closed_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	st, err := wp.app.SetRoamingGuardConfig(req.SplitMode, req.FailClosedEnabled)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "guard": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "guard": st})
}

func (wp *WebPanelServer) handleRoamingAwayPromptDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	promptSt, _ := wp.app.DismissAwayAIPrompt()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"away_ai_prompt": promptSt,
		"status":         wp.app.StatusSnapshot(),
	})
}

func (wp *WebPanelServer) handleRoamingInviteApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
	var req struct {
		InviteCode string `json:"invite_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()

	res, err := wp.app.ApplyRoamingInviteCode(ctx, req.InviteCode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":             false,
			"error":          err.Error(),
			"roaming_result": res,
			"status":         wp.app.StatusSnapshot(),
			"roaming_status": wp.app.GetRoamingStatus(r.Context(), false),
			"tunnel_status":  wp.app.GetRoamingTunnelStatus(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"connected_via":  res.ConnectedVia,
		"router_name":    res.RouterName,
		"proxy_base_url": res.ProxyBaseURL,
		"message":        res.Message,
		"result":         res,
		"status":         wp.app.StatusSnapshot(),
		"roaming_status": wp.app.GetRoamingStatus(r.Context(), false),
		"tunnel_status":  wp.app.GetRoamingTunnelStatus(),
	})
}

func (wp *WebPanelServer) handleRoamingTunnelStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, wp.app.GetRoamingTunnelStatus())
}

func (wp *WebPanelServer) handleRoamingTunnelConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		AutoTunnelEnabled *bool   `json:"auto_tunnel_enabled"`
		TunModeEnabled    *bool   `json:"tun_mode_enabled"`
		LocalProxyPort    *int    `json:"local_proxy_port"`
		SplitMode         *string `json:"split_mode"`
		FailClosedEnabled *bool   `json:"fail_closed_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	if req.SplitMode != nil || req.FailClosedEnabled != nil {
		_, _ = wp.app.SetRoamingGuardConfig(req.SplitMode, req.FailClosedEnabled)
	}
	st, err := wp.app.SetRoamingTunnelConfig(req.AutoTunnelEnabled, req.TunModeEnabled, req.LocalProxyPort)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "guard": wp.app.GetRoamingGuardStatus()})
}

func (wp *WebPanelServer) handleRoamingServiceInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	st, err := wp.app.InstallRoamingService()
	guardSt := wp.app.GetRoamingGuardStatus()
	if err != nil {
		code := http.StatusBadRequest
		cancelled := false
		if errors.Is(err, ErrRoamingServiceOpInProgress) {
			code = http.StatusConflict
		} else if errors.Is(err, ErrRoamingServiceElevationCancelled) {
			cancelled = true
		}
		writeJSON(w, code, map[string]any{
			"ok":        false,
			"cancelled": cancelled,
			"error":     err.Error(),
			"status":    st,
			"guard":     guardSt,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"status":  st,
		"guard":   guardSt,
		"message": "护航服务已开启，出差连热点时将自动防抢跑护航。",
	})
}

func (wp *WebPanelServer) handleRoamingServiceToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled        *bool `json:"enabled"`
		TunModeEnabled *bool `json:"tun_mode_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	var target *bool
	if req.Enabled != nil {
		target = req.Enabled
	} else if req.TunModeEnabled != nil {
		target = req.TunModeEnabled
	}
	if target == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 enabled 参数"})
		return
	}
	st, err := wp.app.ToggleRoamingServiceTun(*target)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	msg := "已开启原 IP 透明直连（离家自动拉起 TUN 虚拟网卡）。"
	if !*target {
		msg = "已暂停原 IP 透明直连（离家将平滑降级为零驱动模式）。"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "message": msg})
}

func (wp *WebPanelServer) handleRoamingServiceRetry(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st, err := wp.app.RetryRoamingTun()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	msg := "已完成实时网络探测并重试拉起 TUN 虚拟网卡。"
	if st.TunActive {
		msg = "TUN 虚拟网卡已激活运行中。"
	} else if st.TunFallbackError != "" {
		msg = st.TunFallbackError
	} else if st.RoamingState == RoamingStateAtHomeLAN {
		msg = "当前检测到位于公司局域网，TUN 虚拟网卡自动保持休眠；离家连热点后将秒级唤醒。"
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "message": msg})
}

func (wp *WebPanelServer) handleRoamingUpgradeFullTunnel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	res, err := wp.app.UpgradeToFullTunnel(ctx)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, ErrRoamingServiceOpInProgress) {
			code = http.StatusConflict
		}
		writeJSON(w, code, res)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRoamingServiceUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	st, err := wp.app.UninstallRoamingService()
	guardSt := wp.app.GetRoamingGuardStatus()
	if err != nil {
		code := http.StatusBadRequest
		cancelled := false
		if errors.Is(err, ErrRoamingServiceOpInProgress) {
			code = http.StatusConflict
		} else if errors.Is(err, ErrRoamingServiceElevationCancelled) {
			cancelled = true
		}
		writeJSON(w, code, map[string]any{
			"ok":        false,
			"cancelled": cancelled,
			"error":     err.Error(),
			"status":    st,
			"guard":     guardSt,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"status":  st,
		"guard":   guardSt,
		"message": "已停用并清理护航服务，电脑网络已恢复默认状态。",
	})
}

func (wp *WebPanelServer) handleRoamingServiceDiagnoseRDP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req RDPDiagnoseRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), defaultRDPDiagnoseBudget)
	defer cancel()
	res, err := wp.app.DiagnoseRDP(ctx, req.TargetIP, req.Port)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleRoamingTunnelDownloadEngine(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	savedPath, st, err := wp.app.DownloadEasyTierCoreFromRouter(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": savedPath, "status": st})
}

func (wp *WebPanelServer) handleUniversalCodeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		Code     string `json:"code"`
		RouterIP string `json:"router_ip"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxConnectFileBytes+4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	res := wp.app.ApplyUniversalCodeWithRouter(ctx, req.Code, req.RouterIP)
	statusCode := http.StatusOK
	if !res.OK {
		statusCode = http.StatusBadRequest
	}
	writeJSON(w, statusCode, res)
}

func (wp *WebPanelServer) handleConnectImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	if reqToken := strings.TrimSpace(r.Header.Get(PanelIPCTokenHeader)); reqToken != "" && wp.ipcToken != "" {
		if subtle.ConstantTimeCompare([]byte(reqToken), []byte(wp.ipcToken)) != 1 {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "本地 IPC 校验令牌无效"})
			return
		}
	}
	var req struct {
		Code         string `json:"code"`
		ErrorMessage string `json:"error_message"`
		Source       string `json:"source"`
		OpenPanel    *bool  `json:"open_panel"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxConnectFileBytes+4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效"})
		return
	}
	openPanel := true
	if req.OpenPanel != nil {
		openPanel = *req.OpenPanel
	}
	if errMsg := strings.TrimSpace(req.ErrorMessage); errMsg != "" {
		errMsg = strings.ReplaceAll(errMsg, "\r", " ")
		errMsg = strings.ReplaceAll(errMsg, "\n", " ")
		runes := []rune(errMsg)
		if len(runes) > 400 {
			errMsg = string(runes[:400]) + "..."
		}
		wp.app.ReportConnectImportError(errMsg, openPanel)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":             true,
			"reported_error": true,
			"message":        "已记录导入错误并提示用户",
		})
		return
	}
	parsed := ParseUnifiedConnectInput(req.Code)
	if parsed.Kind == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": DiagnoseConnectInputError(req.Code)})
		return
	}
	wp.app.ImportConnectCodeAsync(req.Code, strings.TrimSpace(req.Source), openPanel)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok":        true,
		"code_type": parsed.Kind,
		"message":   "已接收连接请求并开始自动连接",
	})
}

func (wp *WebPanelServer) handleAutoStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	var (
		state bool
		err   error
	)
	if req.Enabled != nil {
		err = SetAutoStart(*req.Enabled)
		state = *req.Enabled
		if err == nil {
			wp.app.mu.RLock()
			tray := wp.app.tray
			wp.app.mu.RUnlock()
			if tray != nil {
				tray.RequestUpdate("", "")
			}
		}
	} else {
		state, err = wp.app.ToggleAutoStart()
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auto_start": state})
}

func (wp *WebPanelServer) handleEnvStatus(w http.ResponseWriter, r *http.Request) {
	regionOverride := strings.TrimSpace(r.URL.Query().Get("target_region"))
	if regionOverride != "" {
		if _, err := NormalizeTargetRegion(regionOverride); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	status := wp.app.GetEnvStatusWithRegion(ctx, regionOverride)
	writeJSON(w, http.StatusOK, status)
}

func (wp *WebPanelServer) handleEnvRegion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		TargetRegion string `json:"target_region"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	norm, err := wp.app.SetTargetRegion(req.TargetRegion)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	status := wp.app.GetEnvStatusWithRegion(ctx, norm)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"target_region": norm,
		"status":        status,
	})
}

func (wp *WebPanelServer) handleEnvSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Mode         string `json:"mode"`
		TargetRegion string `json:"target_region"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	mode, err := ParseEnvSyncMode(req.Mode)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if strings.TrimSpace(req.TargetRegion) != "" {
		if _, regErr := NormalizeTargetRegion(req.TargetRegion); regErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": regErr.Error()})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res := wp.app.SyncEnvModeWithRegion(ctx, mode, req.TargetRegion)
	code := http.StatusOK
	if !res.OK && !res.Cancelled {
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleEnvOpenLangSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	OpenWindowsLanguageSettings()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wp *WebPanelServer) handleEnvSignOut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "必须经用户二次确认（confirm=true）后才允许执行 Windows 注销会话",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "正在注销当前 Windows 登录会话，请重新登录以应用新的系统显示语言...",
	})
	go func() {
		time.Sleep(350 * time.Millisecond)
		_ = TriggerWindowsSignOut()
	}()
}

func (wp *WebPanelServer) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	auto := r.URL.Query().Get("auto") == "1" || strings.EqualFold(r.URL.Query().Get("auto"), "true")
	if auto {
		wp.app.TriggerBackgroundSelfUpdateCheck(defaultSelfUpdateAutoTriggerMinGap)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": wp.app.SelfUpdateStatus(),
	})
}

func (wp *WebPanelServer) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	st, err := wp.app.CheckSelfUpdate(ctx, true)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": st,
	})
}

func (wp *WebPanelServer) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	if err := wp.app.ApplySelfUpdate(ctx); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"status": wp.app.SelfUpdateStatus(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "新版已完成校验并原地替换，正在自动重启打开新面板...",
		"status":  wp.app.SelfUpdateStatus(),
	})
}

func (wp *WebPanelServer) handleManual(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var candidates []string
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		if resolved, rErr := filepath.EvalSymlinks(exePath); rErr == nil && resolved != "" {
			exePath = resolved
		}
		exeDir := filepath.Dir(exePath)
		candidates = append(candidates,
			filepath.Join(exeDir, "使用说明.html"),
			filepath.Join(exeDir, "..", "使用说明.html"),
		)
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates,
			filepath.Join(wd, "使用说明.html"),
			filepath.Join(wd, "..", "使用说明.html"),
		)
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err == nil && len(data) > 0 {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(data)
			}
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>使用说明</title></head><body style="font-family:'Microsoft YaHei UI',sans-serif;max-width:680px;margin:48px auto;padding:0 20px;line-height:1.7;color:#0f172a"><h2>暂未在程序同级目录找到「使用说明.html」</h2><p>请返回 AI 电脑助手控制面板，点击右上角「检查更新」并执行「一键更新并重启」，助手将自动从路由器完整绿色包同步最新图文版《使用说明.html》。</p></body></html>`))
}

func (wp *WebPanelServer) handleClientSyncOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetClientSyncOverview(ctx))
}

func (wp *WebPanelServer) handleClientSyncApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req ClientSyncApplyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	resp := wp.app.ApplyClientSync(ctx, req)
	code := http.StatusOK
	if !resp.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, resp)
}

func (wp *WebPanelServer) handleClientSyncPairPoll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	requestID := strings.TrimSpace(r.URL.Query().Get("request_id"))
	if requestID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 request_id 参数"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	res, err := wp.app.PollClientSyncPair(ctx, requestID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleClientSyncPairComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req ClientSyncPairCompleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	resp := wp.app.CompleteClientSyncPair(ctx, req)
	code := http.StatusOK
	if !resp.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, resp)
}

func (wp *WebPanelServer) handleSavedRoutersList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"routers": wp.app.ListSavedRouters(),
	})
}

func (wp *WebPanelServer) handleSavedRouterSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	snap, err := wp.app.SwitchSavedRouter(req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": snap})
		return
	}
	wp.clearRouterAdminCookies("")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap, "routers": snap.SavedRouters})
}

func (wp *WebPanelServer) handleSavedRouterDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	routers, err := wp.app.DeleteSavedRouter(req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "routers": routers})
		return
	}
	wp.clearRouterAdminCookies("")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "routers": routers})
}

func (wp *WebPanelServer) handleLanDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.FetchLANDevices(ctx))
}

func (wp *WebPanelServer) handleLaunchRDP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		IP string `json:"ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	target, bridged, localAddr, err := wp.app.LaunchRDPSmart(req.IP)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	msg := "已拉起系统远程桌面连接 " + target
	if bridged {
		msg = "已通过安全通道本地桥接启动远程桌面连接 " + target + "（本地映射 " + localAddr + "）"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"ip":         target,
		"bridged":    bridged,
		"local_addr": localAddr,
		"message":    msg,
	})
}
