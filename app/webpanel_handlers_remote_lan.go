package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

func (wp *WebPanelServer) handleRemoteLanStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, wp.app.GetRemoteLanStatus())
}

func (wp *WebPanelServer) handleRemoteLanPair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		RouterURL string `json:"router_url"`
		PairCode  string `json:"pair_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	snap, err := wp.app.PairRemoteLanRouter(ctx, req.RouterURL, req.PairCode)
	if err != nil {
		status := http.StatusBadRequest
		code := ""
		var apiErr *RemoteLanAPIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode >= 400 {
				status = apiErr.StatusCode
			}
			code = apiErr.Code
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error(), "status": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		RouterID string `json:"router_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	snap, err := wp.app.ConnectRemoteLanRouter(ctx, req.RouterID)
	if err != nil {
		status := http.StatusBadRequest
		code := ""
		var apiErr *RemoteLanAPIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode >= 400 {
				status = apiErr.StatusCode
			}
			code = apiErr.Code
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error(), "status": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	snap := wp.app.DisconnectRemoteLanRouter()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanUnbind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		RouterID string `json:"router_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	snap, err := wp.app.UnbindRemoteLanRouter(req.RouterID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanTrafficMode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		TrafficMode string `json:"traffic_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	snap, err := wp.app.SetRemoteLanTrafficMode(ctx, req.TrafficMode)
	if err != nil {
		status := http.StatusBadRequest
		code := ""
		var apiErr *RemoteLanAPIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode >= 400 {
				status = apiErr.StatusCode
			}
			code = apiErr.Code
		}
		writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": err.Error(), "status": snap})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanAutoConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	snap := wp.app.SetRemoteLanAutoConnectLast(req.Enabled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": snap})
}

func (wp *WebPanelServer) handleRemoteLanQuickServiceLaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		ServiceID string `json:"service_id"`
		Protocol  string `json:"protocol"`
		Target    string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	msg, err := wp.app.LaunchRemoteLanQuickService(req.ServiceID, req.Protocol, req.Target)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}
