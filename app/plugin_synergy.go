package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"sync/atomic"
	"time"
)

const (
	PluginIDWolHub    = "native-wol-hub"
	PluginIDClipBoard = "native-clip-board"
	PluginIDQuickDrop = "native-quick-drop"

	MaxSynergyClipboardBytes      = 256 * 1024 // 256 KiB cap for clipboard synergy
	MaxSynergyQuickDropUploadSize = 64 << 20   // 64 MiB hard cap for QuickDrop upload
)

var (
	synergyClipboardReadFn  = ReadSystemClipboardText
	synergyClipboardWriteFn = WriteSystemClipboardText
	maxSynergyQuickDropSize = int64(MaxSynergyQuickDropUploadSize)
)

// SynergyPluginItem describes one installed & running router utility plugin eligible for desktop synergy.
type SynergyPluginItem struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Running bool   `json:"running"`
	UIURL   string `json:"ui_url"`
}

// SynergyWolDevice describes one saved device from native-wol-hub.
type SynergyWolDevice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MAC  string `json:"mac"`
}

// SynergyPluginsResponse is returned by GET /api/synergy/plugins.
type SynergyPluginsResponse struct {
	OK         bool                `json:"ok"`
	Paired     bool                `json:"paired"`
	RouterURL  string              `json:"router_url,omitempty"`
	Plugins    []SynergyPluginItem `json:"plugins"`
	WolDevices []SynergyWolDevice  `json:"wol_devices,omitempty"`
}

// SynergyActionResponse is returned by synergy POST endpoints.
type SynergyActionResponse struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message,omitempty"`
	Error   string         `json:"error,omitempty"`
	Code    string         `json:"code,omitempty"`
	Preview string         `json:"preview,omitempty"`
	Bytes   int            `json:"bytes,omitempty"`
	ClipID  string         `json:"clip_id,omitempty"`
	Detail  map[string]any `json:"detail,omitempty"`
}

type routerPluginRaw struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Running bool   `json:"running"`
	Status  string `json:"status"`
	State   string `json:"state"`
	Enabled bool   `json:"enabled"`
}

func isSynergySupportedPluginID(id string) bool {
	switch id {
	case PluginIDWolHub, PluginIDClipBoard, PluginIDQuickDrop:
		return true
	default:
		return false
	}
}

func defaultSynergyPluginDisplayName(id string) string {
	switch id {
	case PluginIDWolHub:
		return "局域网远程唤醒"
	case PluginIDClipBoard:
		return "局域网剪贴板"
	case PluginIDQuickDrop:
		return "局域网文件快传"
	default:
		return id
	}
}

func isRouterPluginRunning(p routerPluginRaw) bool {
	if p.Running {
		return true
	}
	st := strings.ToLower(strings.TrimSpace(p.Status))
	if st == "running" || st == "active" {
		return true
	}
	state := strings.ToLower(strings.TrimSpace(p.State))
	return state == "running" || state == "active"
}

func fetchRunningSynergyPlugins(ctx context.Context, baseURL, token string) ([]SynergyPluginItem, error) {
	reqURL := strings.TrimRight(baseURL, "/") + "/api/plugins"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	req.Header.Set("Accept", "application/json")

	client := newDirectRouterHTTPClient(5 * time.Second)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("router /api/plugins returned HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Plugins []routerPluginRaw `json:"plugins"`
		Items   []routerPluginRaw `json:"items"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	rawList := envelope.Plugins
	if len(rawList) == 0 && len(envelope.Items) > 0 {
		rawList = envelope.Items
	}

	out := make([]SynergyPluginItem, 0, 3)
	seen := map[string]bool{}
	cleanBase := strings.TrimRight(baseURL, "/")
	for _, p := range rawList {
		id := strings.TrimSpace(p.ID)
		if !isSynergySupportedPluginID(id) || seen[id] || !isRouterPluginRunning(p) {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = defaultSynergyPluginDisplayName(id)
		}
		out = append(out, SynergyPluginItem{
			ID:      id,
			Name:    name,
			Version: strings.TrimSpace(p.Version),
			Running: true,
			UIURL:   fmt.Sprintf("%s/api/plugins/%s/ui/", cleanBase, id),
		})
	}
	return out, nil
}

func hasRunningSynergyPlugin(plugins []SynergyPluginItem, targetID string) bool {
	for _, p := range plugins {
		if p.ID == targetID && p.Running {
			return true
		}
	}
	return false
}

func fetchWolDevicesBestEffort(ctx context.Context, baseURL, token string) []SynergyWolDevice {
	reqURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDWolHub + "/ui/api/devices"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	client := newDirectRouterHTTPClient(3 * time.Second)
	res, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil
	}
	var payload struct {
		Devices []SynergyWolDevice `json:"devices"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 256*1024)).Decode(&payload); err != nil {
		return nil
	}
	return payload.Devices
}

func (wp *WebPanelServer) handleSynergyPlugins(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, SynergyPluginsResponse{OK: false, Plugins: []SynergyPluginItem{}})
		return
	}
	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusOK, SynergyPluginsResponse{
			OK:      true,
			Paired:  false,
			Plugins: []SynergyPluginItem{},
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	plugins, err := fetchRunningSynergyPlugins(ctx, baseURL, creds.McpToken)
	if err != nil {
		writeJSON(w, http.StatusOK, SynergyPluginsResponse{
			OK:        true,
			Paired:    true,
			RouterURL: baseURL,
			Plugins:   []SynergyPluginItem{},
		})
		return
	}

	resp := SynergyPluginsResponse{
		OK:        true,
		Paired:    true,
		RouterURL: baseURL,
		Plugins:   plugins,
	}
	if hasRunningSynergyPlugin(plugins, PluginIDWolHub) {
		resp.WolDevices = fetchWolDevicesBestEffort(ctx, baseURL, creds.McpToken)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (wp *WebPanelServer) requireRunningPluginForSynergy(ctx context.Context, pluginID string) (string, string, int, string) {
	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		return "", "", http.StatusUnauthorized, "请先配对成蹊路由器后再使用插件协同"
	}
	plugins, err := fetchRunningSynergyPlugins(ctx, baseURL, creds.McpToken)
	if err != nil {
		return "", "", http.StatusServiceUnavailable, "无法连接成蹊路由器检查插件运行状态"
	}
	if !hasRunningSynergyPlugin(plugins, pluginID) {
		return "", "", http.StatusConflict, fmt.Sprintf("路由器未安装或未运行 %s 插件", defaultSynergyPluginDisplayName(pluginID))
	}
	return baseURL, creds.McpToken, http.StatusOK, ""
}

func clipPreviewText(s string, maxRunes int) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", " "), "\n", " "))
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "…"
}

func (wp *WebPanelServer) handleSynergyClipboardPush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SynergyActionResponse{OK: false, Error: "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	baseURL, token, status, errMsg := wp.requireRunningPluginForSynergy(ctx, PluginIDClipBoard)
	if errMsg != "" {
		writeJSON(w, status, SynergyActionResponse{OK: false, Error: errMsg})
		return
	}

	var req struct {
		Text  string `json:"text"`
		Title string `json:"title"`
		Pin   string `json:"pin"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, MaxSynergyClipboardBytes+4096)).Decode(&req)
	}

	text := req.Text
	if text == "" {
		var err error
		text, err = synergyClipboardReadFn()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, SynergyActionResponse{OK: false, Error: err.Error()})
			return
		}
	}
	if strings.TrimSpace(text) == "" {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "本机剪贴板为空，没有可推送的纯文本内容"})
		return
	}
	if len(text) > MaxSynergyClipboardBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, SynergyActionResponse{
			OK:    false,
			Error: fmt.Sprintf("剪贴板文本超过 %d KB 上限（当前 %d KB）", MaxSynergyClipboardBytes/1024, (len(text)+1023)/1024),
		})
		return
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "电脑剪贴板"
	}
	bodyBytes, _ := json.Marshal(map[string]any{
		"title":   title,
		"content": text,
	})
	targetURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDClipBoard + "/ui/api/clips"
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, SynergyActionResponse{OK: false, Error: err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Origin", strings.TrimRight(baseURL, "/"))
	if token != "" {
		upReq.Header.Set("Authorization", "Bearer "+token)
	}
	if pin := strings.TrimSpace(req.Pin); pin != "" {
		upReq.Header.Set("X-Clip-Pin", pin)
	}

	res, err := newDirectRouterHTTPClient(8 * time.Second).Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: fmt.Sprintf("推送至路由器剪贴板失败：%v", err)})
		return
	}
	defer res.Body.Close()

	respRaw, _ := io.ReadAll(io.LimitReader(res.Body, 64*1024))
	var parsed map[string]any
	_ = json.Unmarshal(respRaw, &parsed)
	if res.StatusCode != http.StatusOK {
		msg, _ := parsed["error"].(string)
		if msg == "" {
			msg = fmt.Sprintf("路由器剪贴板返回 HTTP %d", res.StatusCode)
		}
		writeJSON(w, res.StatusCode, SynergyActionResponse{OK: false, Error: msg, Detail: parsed})
		return
	}

	clipID := ""
	if clipObj, ok := parsed["clip"].(map[string]any); ok {
		clipID, _ = clipObj["id"].(string)
	}
	writeJSON(w, http.StatusOK, SynergyActionResponse{
		OK:      true,
		ClipID:  clipID,
		Bytes:   len(text),
		Preview: clipPreviewText(text, 48),
		Message: "已将本机剪贴板推送至路由器局域网剪贴板",
		Detail:  parsed,
	})
}

func (wp *WebPanelServer) handleSynergyClipboardPull(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SynergyActionResponse{OK: false, Error: "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	baseURL, token, status, errMsg := wp.requireRunningPluginForSynergy(ctx, PluginIDClipBoard)
	if errMsg != "" {
		writeJSON(w, status, SynergyActionResponse{OK: false, Error: errMsg})
		return
	}

	var req struct {
		ID  string `json:"id"`
		Pin string `json:"pin"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 8*1024)).Decode(&req)
	}

	client := newDirectRouterHTTPClient(8 * time.Second)
	clipID := strings.TrimSpace(req.ID)
	if clipID == "" {
		listURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDClipBoard + "/ui/api/clips"
		listReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if token != "" {
			listReq.Header.Set("Authorization", "Bearer "+token)
		}
		if pin := strings.TrimSpace(req.Pin); pin != "" {
			listReq.Header.Set("X-Clip-Pin", pin)
		}
		listRes, err := client.Do(listReq)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: fmt.Sprintf("拉取路由器剪贴板列表失败：%v", err)})
			return
		}
		defer listRes.Body.Close()
		if listRes.StatusCode != http.StatusOK {
			writeJSON(w, listRes.StatusCode, SynergyActionResponse{OK: false, Error: fmt.Sprintf("路由器剪贴板列表返回 HTTP %d", listRes.StatusCode)})
			return
		}
		var listPayload struct {
			Clips []struct {
				ID string `json:"id"`
			} `json:"clips"`
		}
		if err := json.NewDecoder(io.LimitReader(listRes.Body, 512*1024)).Decode(&listPayload); err != nil {
			writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: "解析路由器剪贴板列表失败"})
			return
		}
		if len(listPayload.Clips) == 0 {
			writeJSON(w, http.StatusNotFound, SynergyActionResponse{OK: false, Error: "路由器局域网剪贴板暂无可用片段"})
			return
		}
		clipID = strings.TrimSpace(listPayload.Clips[0].ID)
	}

	readBody, _ := json.Marshal(map[string]string{"id": clipID})
	readURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDClipBoard + "/ui/api/read"
	readReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, readURL, bytes.NewReader(readBody))
	readReq.Header.Set("Content-Type", "application/json")
	readReq.Header.Set("Origin", strings.TrimRight(baseURL, "/"))
	if token != "" {
		readReq.Header.Set("Authorization", "Bearer "+token)
	}
	if pin := strings.TrimSpace(req.Pin); pin != "" {
		readReq.Header.Set("X-Clip-Pin", pin)
	}

	readRes, err := client.Do(readReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: fmt.Sprintf("读取路由器剪贴板片段失败：%v", err)})
		return
	}
	defer readRes.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(readRes.Body, MaxSynergyClipboardBytes+16*1024))
	if readRes.StatusCode != http.StatusOK {
		var errDoc map[string]any
		_ = json.Unmarshal(rawResp, &errDoc)
		msg, _ := errDoc["error"].(string)
		if msg == "" {
			msg = fmt.Sprintf("读取路由器剪贴板返回 HTTP %d", readRes.StatusCode)
		}
		writeJSON(w, readRes.StatusCode, SynergyActionResponse{OK: false, Error: msg})
		return
	}

	var readPayload struct {
		OK   bool `json:"ok"`
		Clip struct {
			ID      string `json:"id"`
			Content string `json:"content"`
		} `json:"clip"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(rawResp, &readPayload); err != nil {
		writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: "解析路由器剪贴板片段失败"})
		return
	}
	content := readPayload.Clip.Content
	if content == "" {
		content = readPayload.Content
	}
	if len(content) > MaxSynergyClipboardBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, SynergyActionResponse{OK: false, Error: "拉取的剪贴板内容超过 256 KB 上限"})
		return
	}
	if err := synergyClipboardWriteFn(content); err != nil {
		writeJSON(w, http.StatusInternalServerError, SynergyActionResponse{OK: false, Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, SynergyActionResponse{
		OK:      true,
		ClipID:  clipID,
		Bytes:   len(content),
		Preview: clipPreviewText(content, 48),
		Message: "已拉取最新剪贴板内容并写入本机剪贴板",
	})
}

func (wp *WebPanelServer) handleSynergyWolWake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SynergyActionResponse{OK: false, Error: "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	baseURL, token, status, errMsg := wp.requireRunningPluginForSynergy(ctx, PluginIDWolHub)
	if errMsg != "" {
		writeJSON(w, status, SynergyActionResponse{OK: false, Error: errMsg})
		return
	}

	var req struct {
		ID          string `json:"id"`
		MAC         string `json:"mac"`
		BroadcastIP string `json:"broadcast_ip,omitempty"`
		Port        int    `json:"port,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "唤醒参数格式无效"})
		return
	}
	if strings.TrimSpace(req.ID) == "" && strings.TrimSpace(req.MAC) == "" {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "请提供目标设备 ID 或 MAC 地址"})
		return
	}

	payloadBytes, _ := json.Marshal(req)
	wakeURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDWolHub + "/ui/api/wake"
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, wakeURL, bytes.NewReader(payloadBytes))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, SynergyActionResponse{OK: false, Error: err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Origin", strings.TrimRight(baseURL, "/"))
	if token != "" {
		upReq.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := newDirectRouterHTTPClient(8 * time.Second).Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: fmt.Sprintf("转发远程唤醒请求失败：%v", err)})
		return
	}
	defer res.Body.Close()
	rawResp, _ := io.ReadAll(io.LimitReader(res.Body, 32*1024))
	var parsed map[string]any
	_ = json.Unmarshal(rawResp, &parsed)
	if res.StatusCode != http.StatusOK {
		msg, _ := parsed["error"].(string)
		if msg == "" {
			msg = fmt.Sprintf("路由器远程唤醒插件返回 HTTP %d", res.StatusCode)
		}
		writeJSON(w, res.StatusCode, SynergyActionResponse{OK: false, Error: msg, Detail: parsed})
		return
	}
	writeJSON(w, http.StatusOK, SynergyActionResponse{
		OK:      true,
		Message: "已通过路由器发送局域网唤醒魔术包",
		Detail:  parsed,
	})
}

func (wp *WebPanelServer) handleSynergyQuickDropUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SynergyActionResponse{OK: false, Error: "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()

	baseURL, token, status, errMsg := wp.requireRunningPluginForSynergy(ctx, PluginIDQuickDrop)
	if errMsg != "" {
		writeJSON(w, status, SynergyActionResponse{OK: false, Error: errMsg})
		return
	}

	maxBytes := maxSynergyQuickDropSize
	if maxBytes <= 0 {
		maxBytes = MaxSynergyQuickDropUploadSize
	}
	// Cap total multipart request body (file + 1 MiB framing overhead).
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+(1<<20))

	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "请使用 multipart/form-data 上传文件"})
		return
	}

	var filePart *multipart.Part
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if strings.Contains(err.Error(), "http: request body too large") || errorsAsMaxBytes(err, &maxErr) {
				writeJSON(w, http.StatusRequestEntityTooLarge, SynergyActionResponse{OK: false, Error: "文件超过 64 MiB 上限"})
				return
			}
			writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: fmt.Sprintf("读取上传文件失败：%v", err)})
			return
		}
		if p.FileName() != "" {
			filePart = p
			break
		}
		_ = p.Close()
	}
	if filePart == nil {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "未检测到上传文件"})
		return
	}
	defer filePart.Close()

	safeName := strings.TrimSpace(path.Base(strings.ReplaceAll(filePart.FileName(), "\\", "/")))
	if safeName == "" || safeName == "." || safeName == ".." || safeName == "/" {
		writeJSON(w, http.StatusBadRequest, SynergyActionResponse{OK: false, Error: "上传文件名非法"})
		return
	}

	pr, pw := io.Pipe()
	defer pr.Close()
	mw := multipart.NewWriter(pw)
	var copied atomic.Int64
	var tooLarge atomic.Bool
	copyDone := make(chan struct{})

	go func() {
		defer close(copyDone)
		fw, err := mw.CreateFormFile("file", safeName)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		limited := io.LimitReader(filePart, maxBytes+1)
		n, copyErr := io.Copy(fw, limited)
		copied.Store(n)
		if n > maxBytes {
			tooLarge.Store(true)
			_ = pw.CloseWithError(fmt.Errorf("file exceeds %d bytes limit", maxBytes))
			return
		}
		if copyErr != nil {
			_ = pw.CloseWithError(copyErr)
			return
		}
		if closeErr := mw.Close(); closeErr != nil {
			_ = pw.CloseWithError(closeErr)
			return
		}
		_ = pw.Close()
	}()

	uploadURL := strings.TrimRight(baseURL, "/") + "/api/plugins/" + PluginIDQuickDrop + "/ui/api/upload"
	upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, pr)
	if err != nil {
		_ = pr.Close()
		<-copyDone
		writeJSON(w, http.StatusInternalServerError, SynergyActionResponse{OK: false, Error: err.Error()})
		return
	}
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("Origin", strings.TrimRight(baseURL, "/"))
	if token != "" {
		upReq.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := newPluginPushHTTPClient(120 * time.Second).Do(upReq)
	_ = pr.Close()
	<-copyDone
	if err != nil {
		if tooLarge.Load() {
			writeJSON(w, http.StatusRequestEntityTooLarge, SynergyActionResponse{OK: false, Error: "文件超过 64 MiB 上限，已中止上传"})
			return
		}
		writeJSON(w, http.StatusBadGateway, SynergyActionResponse{OK: false, Error: fmt.Sprintf("流式上传至路由器文件快传失败：%v", err)})
		return
	}
	defer res.Body.Close()

	rawResp, _ := io.ReadAll(io.LimitReader(res.Body, 64*1024))
	var parsed map[string]any
	_ = json.Unmarshal(rawResp, &parsed)
	if res.StatusCode != http.StatusOK {
		msg, _ := parsed["error"].(string)
		if msg == "" {
			msg = fmt.Sprintf("路由器文件快传返回 HTTP %d", res.StatusCode)
		}
		writeJSON(w, res.StatusCode, SynergyActionResponse{OK: false, Error: msg, Detail: parsed})
		return
	}
	writeJSON(w, http.StatusOK, SynergyActionResponse{
		OK:      true,
		Bytes:   int(copied.Load()),
		Message: fmt.Sprintf("已将「%s」上传至路由器文件快传", safeName),
		Detail:  parsed,
	})
}

func errorsAsMaxBytes(err error, target **http.MaxBytesError) bool {
	if err == nil {
		return false
	}
	if m, ok := err.(*http.MaxBytesError); ok {
		*target = m
		return true
	}
	return false
}
