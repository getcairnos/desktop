package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (wp *WebPanelServer) handleRoamingStatus(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.GetRoamingStatus(ctx, refresh))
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
		AutoTunnelEnabled *bool `json:"auto_tunnel_enabled"`
		TunModeEnabled    *bool `json:"tun_mode_enabled"`
		LocalProxyPort    *int  `json:"local_proxy_port"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	st, err := wp.app.SetRoamingTunnelConfig(req.AutoTunnelEnabled, req.TunModeEnabled, req.LocalProxyPort)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handleRoamingServiceInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st, err := wp.app.InstallRoamingService()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "message": "CairnRoamingSvc 原 IP 透明直连服务已安装并开启，离家将自动拉起 TUN 虚拟网卡接管内网路由。"})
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

func (wp *WebPanelServer) handleRoamingServiceUninstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st, err := wp.app.UninstallRoamingService()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "message": "已彻底卸载轻量系统服务，离家将平滑降级为零驱动模式。"})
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

func (wp *WebPanelServer) handleRemoteAssistStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetRemoteAssistStatus())
}

func (wp *WebPanelServer) handleRemoteAssistConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效"})
		return
	}
	st, err := wp.app.ConnectRemoteAssist(req.Code)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st, "open_url": st.OpenURL})
}

func (wp *WebPanelServer) handleRemoteAssistDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st := wp.app.DisconnectRemoteAssist()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

func (wp *WebPanelServer) handleUniversalCodeApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	res := wp.app.ApplyUniversalCode(ctx, req.Code)
	statusCode := http.StatusOK
	if !res.OK {
		statusCode = http.StatusBadRequest
	}
	writeJSON(w, statusCode, res)
}

func (wp *WebPanelServer) handleExitShareStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetExitShareStatus())
}

func (wp *WebPanelServer) handleExitShareStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var cfg ExitShareStartConfig
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&cfg)
	}
	st, err := wp.app.StartExitShareServer(cfg)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "server": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "server": st})
}

func (wp *WebPanelServer) handleExitShareStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st := wp.app.StopExitShareServer()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "server": st})
}

func (wp *WebPanelServer) handleExitShareConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效"})
		return
	}
	st, err := wp.app.ConnectExitShare(req.Code)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "client": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client": st})
}

func (wp *WebPanelServer) handleExitShareDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	st := wp.app.DisconnectExitShare()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "client": st})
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
	_, _ = w.Write([]byte(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>使用说明</title></head><body style="font-family:'Microsoft YaHei UI',sans-serif;max-width:680px;margin:48px auto;padding:0 20px;line-height:1.7;color:#0f172a"><h2>暂未在程序同级目录找到「使用说明.html」</h2><p>请返回成蹊电脑助手控制面板，点击右上角「检查更新」并执行「一键更新并重启」，助手将自动从成蹊路由器完整绿色包同步最新图文版《使用说明.html》。</p></body></html>`))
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
	validIP, err := LaunchWindowsRDP(req.IP)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"ip":      validIP,
		"message": "已拉起系统远程桌面连接 " + validIP,
	})
}
