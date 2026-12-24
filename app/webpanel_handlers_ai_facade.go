package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

func (a *AppController) GetAIFacadeStatus() LocalAIFacadeStatus {
	if a.aiFacade == nil {
		base := "http://127.0.0.1:18621"
		return LocalAIFacadeStatus{
			OK:               false,
			Listening:        false,
			ListenAddr:       "127.0.0.1:18621",
			Port:             DefaultLocalAIFacadePort,
			BaseURL:          base,
			OpenAIBaseURL:    base + "/v1",
			AnthropicBaseURL: base,
			Mode:             LocalAIFacadeModeDisconnected,
			ModeLabel:        LocalAIFacadeModeLabel(LocalAIFacadeModeDisconnected),
		}
	}
	return a.aiFacade.Status()
}

func (a *AppController) ProbeAIFacadeNow(ctx context.Context) LocalAIFacadeStatus {
	if a.aiFacade == nil {
		return a.GetAIFacadeStatus()
	}
	return a.aiFacade.ProbeNow(ctx)
}

func (a *AppController) SetAIFacadePort(port int) (LocalAIFacadeStatus, error) {
	norm := NormalizeLocalAIFacadePort(port)
	a.mu.Lock()
	a.aiFacadePort = norm
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		_ = SaveHelperSettingsAt(sPath, settings)
	}
	if a.aiFacade == nil {
		return a.GetAIFacadeStatus(), nil
	}
	err := a.aiFacade.ReconfigurePort(norm)
	return a.aiFacade.Status(), err
}

func (a *AppController) GetAIToolsSwitchOverview() AIToolsSwitchOverview {
	if a.aiToolSwitch == nil {
		return AIToolsSwitchOverview{
			OK:     false,
			Facade: a.GetAIFacadeStatus(),
		}
	}
	return a.aiToolSwitch.GetOverview()
}

func (a *AppController) SwitchClaudeToolMode(ctx context.Context, req ClaudeModeSwitchRequest) ClaudeModeSwitchResponse {
	if a.aiToolSwitch == nil {
		return ClaudeModeSwitchResponse{OK: false, Error: "本机 AI 工具接入模块未初始化"}
	}
	return a.aiToolSwitch.SwitchClaudeMode(ctx, req)
}

func (a *AppController) RestoreClaudeToolConfig(ctx context.Context) ClaudeModeSwitchResponse {
	if a.aiToolSwitch == nil {
		return ClaudeModeSwitchResponse{OK: false, Error: "本机 AI 工具接入模块未初始化"}
	}
	return a.aiToolSwitch.RestoreClaudeConfig(ctx)
}

func (a *AppController) ConnectWorkBuddyTool(ctx context.Context, req WorkBuddyConnectRequest) WorkBuddyConnectResponse {
	if a.aiToolSwitch == nil {
		return WorkBuddyConnectResponse{OK: false, Error: "本机 AI 工具接入模块未初始化"}
	}
	return a.aiToolSwitch.ConnectWorkBuddy(ctx, req)
}

func (a *AppController) RestoreWorkBuddyTool(ctx context.Context) WorkBuddyConnectResponse {
	if a.aiToolSwitch == nil {
		return WorkBuddyConnectResponse{OK: false, Error: "本机 AI 工具接入模块未初始化"}
	}
	return a.aiToolSwitch.RestoreWorkBuddy(ctx)
}

func (wp *WebPanelServer) handleAIFacadeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetAIFacadeStatus())
}

func (wp *WebPanelServer) handleAIFacadeProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st := wp.app.ProbeAIFacadeNow(ctx)
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleAIFacadeConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		Port int `json:"port"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效: " + err.Error()})
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "端口必须在 1-65535 之间"})
		return
	}
	st, err := wp.app.SetAIFacadePort(req.Port)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "facade": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "facade": st})
}

func (wp *WebPanelServer) handleAIToolsSwitchStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetAIToolsSwitchOverview())
}

func (wp *WebPanelServer) handleAIToolsSwitchClaudeMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req ClaudeModeSwitchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求格式无效: " + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := wp.app.SwitchClaudeToolMode(ctx, req)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleAIToolsSwitchClaudeRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := wp.app.RestoreClaudeToolConfig(ctx)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleAIToolsSwitchWorkBuddyConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req WorkBuddyConnectRequest
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := wp.app.ConnectWorkBuddyTool(ctx, req)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleAIToolsSwitchWorkBuddyRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	res := wp.app.RestoreWorkBuddyTool(ctx)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}
