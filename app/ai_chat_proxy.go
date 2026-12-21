package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	AIMaxRequestBodyBytes       = 6 * 1024 * 1024 // 6 MiB raw HTTP body limit
	AIMaxAttachmentDecodedBytes = 4 * 1024 * 1024 // 4 MiB total decoded media limit
	AIMaxTotalFrames            = 6               // max 6 images / video keyframes per request

	RouterExtAIChatPath        = "/api/ext/ai-chat"
	RouterExtAIPlanConfirmPath = "/api/ext/ai-plan/confirm"
	RouterExtAIRollbackPath    = "/api/ext/rollback"

	readOnlyForbiddenMsg = "当前为普通成员（只读）模式，无权修改路由器配置，如需修改请联系管理员"
)

// ValidateAIChatRequestPayload enforces ADR-017 client-side limits in RAM (zero disk writes):
//   - raw request body <= 6 MiB
//   - decoded images / video keyframes <= 4 MiB total
//   - total frame/image count <= 6
//   - raw video blobs (data:video/*) are rejected; clients must extract keyframes first
func ValidateAIChatRequestPayload(rawBody []byte) (bool, error) {
	if len(rawBody) == 0 {
		return false, fmt.Errorf("请求内容不能为空")
	}
	if len(rawBody) > AIMaxRequestBodyBytes {
		return false, fmt.Errorf("请求负载超过上限（最大 6 MiB），请减少图片数量或降低清晰度后重试")
	}

	var parsed map[string]any
	if err := json.Unmarshal(rawBody, &parsed); err != nil {
		return false, fmt.Errorf("请求体不是有效的 JSON")
	}

	stream, _ := mapBool(parsed, "stream")

	totalFrames := 0
	totalDecodedBytes := 0

	inspectItem := func(item any) error {
		var dataStr string
		switch v := item.(type) {
		case string:
			dataStr = strings.TrimSpace(v)
		case map[string]any:
			for _, k := range []string{"data_url", "data", "base64", "content", "url"} {
				if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
					dataStr = strings.TrimSpace(s)
					break
				}
			}
			if mime, ok := v["mime_type"].(string); ok && strings.HasPrefix(strings.ToLower(strings.TrimSpace(mime)), "video/") {
				return fmt.Errorf("不支持直接上传原始视频，请使用前端关键帧抽取（4~6 帧）后再发送")
			}
		default:
			return nil
		}
		if dataStr == "" {
			return nil
		}
		lower := strings.ToLower(dataStr)
		if strings.HasPrefix(lower, "data:video/") {
			return fmt.Errorf("不支持直接上传原始视频，请使用前端关键帧抽取（4~6 帧）后再发送")
		}
		totalFrames++
		if totalFrames > AIMaxTotalFrames {
			return fmt.Errorf("单次最多支持 %d 张图片或视频关键帧", AIMaxTotalFrames)
		}
		b64Payload := dataStr
		if strings.HasPrefix(lower, "data:") {
			idx := strings.IndexByte(dataStr, ',')
			if idx < 0 {
				return fmt.Errorf("图片 DataURL 格式无效")
			}
			b64Payload = strings.TrimSpace(dataStr[idx+1:])
		}
		decodedLen := estimateBase64DecodedLen(b64Payload)
		if decodedLen <= 0 && b64Payload != "" {
			if raw, err := base64.StdEncoding.DecodeString(b64Payload); err == nil {
				decodedLen = len(raw)
			}
		}
		totalDecodedBytes += decodedLen
		if totalDecodedBytes > AIMaxAttachmentDecodedBytes {
			return fmt.Errorf("图片附件解码后总大小超过 4 MiB 上限，请压缩后再发送")
		}
		return nil
	}

	for _, field := range []string{"images", "video_frames", "frames", "attachments"} {
		if arr, ok := parsed[field].([]any); ok {
			for _, item := range arr {
				if err := inspectItem(item); err != nil {
					return stream, err
				}
			}
		}
	}

	return stream, nil
}

func estimateBase64DecodedLen(b64 string) int {
	clean := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, b64)
	n := len(clean)
	if n == 0 {
		return 0
	}
	padding := 0
	if strings.HasSuffix(clean, "==") {
		padding = 2
	} else if strings.HasSuffix(clean, "=") {
		padding = 1
	}
	return (n*3)/4 - padding
}

// resolveRouterEndpointForAI returns the active router base URL (preferring the local
// unified roaming proxy when connected, then creds loopback override, then LAN IP) and creds.
func (a *AppController) resolveRouterEndpointForAI() (string, PairingCache, error) {
	ip, port, c := a.getRouterConnSnapshot()
	if c == nil || strings.TrimSpace(c.McpToken) == "" {
		return "", PairingCache{}, fmt.Errorf("尚未配对路由器，请先完成配对后再使用 AI 诊断")
	}
	cp := *c
	if cp.RouterIP == "" {
		cp.RouterIP = ip
	}
	if cp.RouterPort <= 0 {
		cp.RouterPort = port
	}
	if a.roamingTunnel != nil {
		if entry := strings.TrimRight(strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL()), "/"); entry != "" {
			return entry, cp, nil
		}
	}
	rc := NewRouterClientForCreds(cp)
	return rc.baseURL(), cp, nil
}

func newAIDirectHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil, // direct LAN/loopback to Cairn router, never hijacked by OS proxy
		},
	}
}

func readLimitedRequestBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("payload_too_large")
	}
	return data, nil
}

// handleAIChat proxies POST /api/ai/chat to router POST /api/ext/ai-chat with Bearer McpToken,
// enforcing ADR-017 in-memory payload limits and zero-buffer SSE flushing when stream=true.
func (wp *WebPanelServer) handleAIChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}

	rawBody, err := readLimitedRequestBody(r, AIMaxRequestBodyBytes)
	if err != nil {
		if err.Error() == "payload_too_large" {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
				"ok":    false,
				"error": "请求负载超过 6 MiB 上限，请减少附件后再发送",
			})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败: " + err.Error()})
		return
	}

	wantStream, err := ValidateAIChatRequestPayload(rawBody)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	targetURL := baseURL + RouterExtAIChatPath
	reqCtx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()

	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, targetURL, bytes.NewReader(rawBody))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "构造转发请求失败: " + err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	upReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.McpToken))
	upReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	if wantStream {
		upReq.Header.Set("Accept", "text/event-stream, application/json")
	} else {
		upReq.Header.Set("Accept", "application/json")
	}

	// Timeout=0 on client because reqCtx manages streaming lifetime without cutting off SSE reads.
	client := newAIDirectHTTPClient(0)
	resp, err := client.Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": "连接路由器 AI 助手失败，请确认路由器在线：" + err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		if resp.StatusCode >= 400 {
			w.Header().Set("X-Cairn-AI-Source", "router_ai")
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)

		flusher, hasFlusher := w.(http.Flusher)
		if hasFlusher {
			flusher.Flush()
		}
		buf := make([]byte, 4096)
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				if hasFlusher {
					flusher.Flush()
				}
			}
			if rerr != nil {
				return
			}
		}
	}

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "读取路由器 AI 响应失败: " + err.Error()})
		return
	}
	if resp.StatusCode == http.StatusForbidden {
		w.Header().Set("X-Cairn-AI-Source", "router_ai")
		// Ensure clear read-only message if router rejected with 403.
		var parsed map[string]any
		if json.Unmarshal(respBytes, &parsed) == nil {
			if firstString(parsed, "error", "message") == "" {
				parsed["error"] = readOnlyForbiddenMsg
				writeJSON(w, http.StatusForbidden, parsed)
				return
			}
		}
	}
	if respCT := resp.Header.Get("Content-Type"); respCT != "" {
		w.Header().Set("Content-Type", respCT)
	} else {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	if resp.StatusCode >= 400 {
		w.Header().Set("X-Cairn-AI-Source", "router_ai")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
}

// handleAICaptureScreen captures the current Windows desktop screen into an in-memory JPEG data URL.
func (wp *WebPanelServer) handleAICaptureScreen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Mode string `json:"mode"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	}
	res, err := CaptureDesktopScreen(req.Mode)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleAIPlanConfirm forwards POST /api/ai/plan/confirm to router POST /api/ext/ai-plan/confirm.
// Enforces local RBAC pre-check (403 when !creds.EffectiveCanWrite()).
func (wp *WebPanelServer) handleAIPlanConfirm(w http.ResponseWriter, r *http.Request) {
	wp.proxyAIWriteAction(w, r, RouterExtAIPlanConfirmPath)
}

// handleAIRollback forwards POST /api/ai/rollback to router POST /api/ext/rollback.
// Enforces local RBAC pre-check (403 when !creds.EffectiveCanWrite()).
func (wp *WebPanelServer) handleAIRollback(w http.ResponseWriter, r *http.Request) {
	wp.proxyAIWriteAction(w, r, RouterExtAIRollbackPath)
}

func (wp *WebPanelServer) proxyAIWriteAction(w http.ResponseWriter, r *http.Request, routerPath string) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}

	rawBody, err := readLimitedRequestBody(r, 1*1024*1024)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求负载过大或读取失败"})
		return
	}

	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	// Local RBAC double-lock: member / read-only mode is blocked before even hitting the router.
	if !creds.EffectiveCanWrite() {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_READONLY",
			"error": readOnlyForbiddenMsg,
		})
		return
	}

	reqCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	upReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+routerPath, bytes.NewReader(rawBody))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "构造转发请求失败: " + err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	upReq.Header.Set("Accept", "application/json")
	upReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.McpToken))
	upReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	client := newAIDirectHTTPClient(35 * time.Second)
	resp, err := client.Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": "连接路由器执行操作失败：" + err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "读取路由器响应失败: " + err.Error()})
		return
	}
	if resp.StatusCode == http.StatusForbidden {
		w.Header().Set("X-Cairn-AI-Source", "router_ai")
		var parsed map[string]any
		if json.Unmarshal(respBytes, &parsed) == nil {
			if firstString(parsed, "error", "message") == "" {
				parsed["error"] = readOnlyForbiddenMsg
			}
			writeJSON(w, http.StatusForbidden, parsed)
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"code":  "FORBIDDEN_READONLY",
			"error": readOnlyForbiddenMsg,
		})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if resp.StatusCode >= 400 {
		w.Header().Set("X-Cairn-AI-Source", "router_ai")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
}
