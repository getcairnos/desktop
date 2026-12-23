package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

func (wp *WebPanelServer) hasValidVaultIPCToken(r *http.Request) bool {
	if wp == nil || strings.TrimSpace(wp.ipcToken) == "" {
		return false
	}
	provided := strings.TrimSpace(r.Header.Get(PanelIPCTokenHeader))
	if provided == "" || len(provided) != len(wp.ipcToken) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(wp.ipcToken)) == 1
}

func (wp *WebPanelServer) handleVaultsStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.VaultManager().StatusSnapshot(ctx))
}

func (wp *WebPanelServer) handleVaultsCreate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req VaultCreateReq
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	vault, err := wp.app.VaultManager().CreateVault(ctx, req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	snap := wp.app.VaultManager().StatusSnapshot(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"vault":   vault,
		"message": "安全舱已创建，桌面快捷图标已生成",
		"status":  snap,
	})
}

func (wp *WebPanelServer) handleVaultsUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req VaultUpdateReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的更新请求"})
		return
	}
	vault, err := wp.app.VaultManager().UpdateVault(req)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"vault":  vault,
		"status": wp.app.VaultManager().StatusSnapshot(ctx),
	})
}

func (wp *WebPanelServer) handleVaultsDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的删除请求"})
		return
	}
	if err := wp.app.VaultManager().DeleteVault(req.ID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "已移除安全舱入口（本地浏览器数据目录保留，避免误删凭据）",
		"status":  wp.app.VaultManager().StatusSnapshot(ctx),
	})
}

func (wp *WebPanelServer) handleVaultsRebuildShortcut(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的重建图标请求"})
		return
	}
	vault, err := wp.app.VaultManager().RebuildShortcut(req.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"vault":   vault,
		"message": "桌面快捷图标已重建",
		"status":  wp.app.VaultManager().StatusSnapshot(ctx),
	})
}

func (wp *WebPanelServer) handleVaultsLaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if strings.TrimSpace(r.Header.Get(PanelIPCTokenHeader)) != "" {
		if !wp.hasValidVaultIPCToken(r) {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "本地 IPC 令牌校验失败"})
			return
		}
	} else if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		VaultID          string `json:"vault_id"`
		ID               string `json:"id"`
		OpenPanelOnBlock bool   `json:"open_panel_on_block"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的启动请求"})
		return
	}
	vid := firstNonEmptyStr(strings.TrimSpace(req.VaultID), strings.TrimSpace(req.ID))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	res := wp.app.VaultManager().LaunchVault(ctx, vid, req.OpenPanelOnBlock)
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleVaultsOpenAdditionalClocks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	if err := OpenWindowsAdditionalClocksSettings(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "已打开 Windows「附加时钟」设置，可勾选并添加「(UTC+08:00) 北京」时钟",
	})
}

func (wp *WebPanelServer) handleVaultsSelfHealTZ(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	resp := wp.app.VaultManager().SelfHealTimezoneOnStartup(ctx)
	writeJSON(w, http.StatusOK, resp)
}

func (wp *WebPanelServer) handleVaultsPrepareExtension(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	res := wp.app.VaultManager().PreparePureBrowserExtension(ctx)
	status := wp.app.VaultManager().StatusSnapshot(ctx)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadGateway
	}
	writeJSON(w, code, map[string]any{
		"ok":                   res.OK,
		"version":              res.Version,
		"sha256":               res.SHA256,
		"source":               res.Source,
		"extract_dir":          res.ExtractDir,
		"extensions_page_url":  res.ExtensionsPageURL,
		"revealed_in_explorer": res.RevealedInExplorer,
		"message":              res.Message,
		"error":                res.Error,
		"status":               status,
	})
}
