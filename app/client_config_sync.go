package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	ClientIDWorkBuddy = "workbuddy"

	ModelPackIDClaudeMember = "claude_member"
	ModelPackIDGeminiNative = "gemini_native"

	geminiNativeChatPath = "/api/plugins/ui/gemini-native-bridge/api/ext/v1/chat/completions"
)

var (
	defaultClaudeMemberModels = []string{
		"🧠 Claude 最强 · Fable 5.2",
		"⭐ Claude 主力 · Opus 5.5",
		"💻 Claude 均衡 · Sonnet 5.5",
		"⚡ Claude 快速 · Haiku 5.5",
	}
	defaultGeminiNativeModels = []string{
		"🧠 Gemini 最强 · 4 Carbon",
		"⭐ Gemini 主力 · 4 Neon",
		"⚡ Gemini 快速 · 4 Hydrogen",
	}
)

// AIClientInfo describes a locally detected AI client that supports one-click model configuration sync.
type AIClientInfo struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Installed     bool     `json:"installed"`
	Running       bool     `json:"running"`
	ConfigPath    string   `json:"config_path"`
	DetectedPacks []string `json:"detected_packs"`
}

// AIModelPackInfo describes an available AI model pack that can be synced to local AI clients.
type AIModelPackInfo struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Available      bool     `json:"available"`
	LiveDiscovered bool     `json:"live_discovered,omitempty"`
	Models         []string `json:"models"`
	HasSavedKey    bool     `json:"has_saved_key"`
	Endpoint       string   `json:"endpoint,omitempty"`
}

// ClientSyncOverview is returned by GET /api/client-sync/overview.
type ClientSyncOverview struct {
	OK                  bool              `json:"ok"`
	Clients             []AIClientInfo    `json:"clients"`
	Packs               []AIModelPackInfo `json:"packs"`
	UnifiedProxyBaseURL string            `json:"unified_proxy_base_url"`
	LocalProxyPort      int               `json:"local_proxy_port"`
	RouterURL           string            `json:"router_url"`
}

// ClientSyncApplyRequest is the input for POST /api/client-sync/apply.
type ClientSyncApplyRequest struct {
	Clients         []string `json:"clients"`
	Packs           []string `json:"packs"`
	UseUnifiedProxy *bool    `json:"use_unified_proxy,omitempty"`
	ClaudeAPIKey    string   `json:"claude_api_key,omitempty"`
	GeminiAPIKey    string   `json:"gemini_api_key,omitempty"`
}

// ClientSyncClientResult describes the lossless merge result for a single AI client.
type ClientSyncClientResult struct {
	ClientID      string   `json:"client_id"`
	ClientName    string   `json:"client_name"`
	ConfigPath    string   `json:"config_path"`
	BackupPath    string   `json:"backup_path,omitempty"`
	Applied       bool     `json:"applied"`
	Running       bool     `json:"running"`
	UpdatedPacks  []string `json:"updated_packs,omitempty"`
	WrittenModels int      `json:"written_models"`
	TotalModels   int      `json:"total_models"`
	Error         string   `json:"error,omitempty"`
}

// ClientSyncApplyResponse is returned by POST /api/client-sync/apply and POST /api/client-sync/pair-complete.
type ClientSyncApplyResponse struct {
	OK               bool                     `json:"ok"`
	Applied          bool                     `json:"applied"`
	NeedPairApproval bool                     `json:"need_pair_approval,omitempty"`
	Status           string                   `json:"status,omitempty"`
	RequestID        string                   `json:"request_id,omitempty"`
	Code             string                   `json:"code,omitempty"`
	ExpiresIn        int                      `json:"expires_in,omitempty"`
	KeyName          string                   `json:"key_name,omitempty"`
	RouterURL        string                   `json:"router_url,omitempty"`
	Message          string                   `json:"message,omitempty"`
	Error            string                   `json:"error,omitempty"`
	Results          []ClientSyncClientResult `json:"results,omitempty"`
}

// ClientSyncPairCompleteRequest is the input for POST /api/client-sync/pair-complete.
type ClientSyncPairCompleteRequest struct {
	RequestID       string   `json:"request_id"`
	Clients         []string `json:"clients"`
	Packs           []string `json:"packs"`
	UseUnifiedProxy *bool    `json:"use_unified_proxy,omitempty"`
	GeminiAPIKey    string   `json:"gemini_api_key,omitempty"`
}

// PackWriteSpec holds the resolved models, endpoint URL, and API key for one model pack.
type PackWriteSpec struct {
	PackID   string
	URL      string
	APIKey   string
	Models   []string
}

// AIClientConfigAdapter defines the extensible adapter contract for future AI clients (3~10+ clients).
type AIClientConfigAdapter interface {
	ID() string
	Name() string
	Detect(homeDir string, runningProcs []RunningProcessInfo) AIClientInfo
	ExtractSavedKeys(homeDir string) (claudeKey, geminiKey string)
	ApplyPacks(homeDir string, packs map[string]PackWriteSpec, runningProcs []RunningProcessInfo) ClientSyncClientResult
}

// ClientConfigSyncManager orchestrates client detection, dynamic pack discovery, device-pair key
// issuance, and lossless config writing across all registered AI client adapters.
type ClientConfigSyncManager struct {
	mu             sync.RWMutex
	getRouterConn  func() (string, int, *PairingCache)
	getRoamingPort func() int
	adapters       []AIClientConfigAdapter

	// Testable hooks
	homeDirFn      func() (string, error)
	runningProcsFn func() ([]RunningProcessInfo, error)
	httpClient     *http.Client
	routerURLOvr   string
	computerNameFn func() string
}

func NewClientConfigSyncManager(
	getRouterConn func() (string, int, *PairingCache),
	getRoamingPort func() int,
) *ClientConfigSyncManager {
	return &ClientConfigSyncManager{
		getRouterConn:  getRouterConn,
		getRoamingPort: getRoamingPort,
		adapters: []AIClientConfigAdapter{
			&workBuddyConfigAdapter{},
		},
		homeDirFn:      os.UserHomeDir,
		runningProcsFn: snapshotRunningProcesses,
		computerNameFn: defaultDeviceComputerName,
	}
}

func defaultDeviceComputerName() string {
	if v := strings.TrimSpace(os.Getenv("COMPUTERNAME")); v != "" {
		return v
	}
	if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
		return strings.TrimSpace(h)
	}
	return "Windows-PC"
}

func (m *ClientConfigSyncManager) homeDir() string {
	m.mu.RLock()
	fn := m.homeDirFn
	m.mu.RUnlock()
	if fn != nil {
		if d, err := fn(); err == nil && strings.TrimSpace(d) != "" {
			return d
		}
	}
	if d, err := os.UserHomeDir(); err == nil {
		return d
	}
	return os.Getenv("USERPROFILE")
}

func (m *ClientConfigSyncManager) runningProcs() []RunningProcessInfo {
	m.mu.RLock()
	fn := m.runningProcsFn
	m.mu.RUnlock()
	if fn == nil {
		return nil
	}
	procs, err := fn()
	if err != nil {
		return nil
	}
	return procs
}

func (m *ClientConfigSyncManager) localProxyPort() int {
	m.mu.RLock()
	fn := m.getRoamingPort
	m.mu.RUnlock()
	if fn != nil {
		return NormalizeRoamingLocalProxyPort(fn())
	}
	return DefaultRoamingLocalProxyPort
}

func (m *ClientConfigSyncManager) routerBaseURL() string {
	m.mu.RLock()
	ovr := strings.TrimRight(strings.TrimSpace(m.routerURLOvr), "/")
	getConn := m.getRouterConn
	m.mu.RUnlock()
	if ovr != "" {
		return ovr
	}
	ip := DefaultRouterIP
	port := DefaultRouterPort
	if getConn != nil {
		rip, rport, _ := getConn()
		if strings.TrimSpace(rip) != "" {
			ip = strings.TrimSpace(rip)
		}
		if rport > 0 {
			port = rport
		}
	}
	return RouterBaseURL(ip, port)
}

func (m *ClientConfigSyncManager) candidateBaseURLs() []string {
	m.mu.RLock()
	ovr := strings.TrimRight(strings.TrimSpace(m.routerURLOvr), "/")
	m.mu.RUnlock()
	if ovr != "" {
		return []string{ovr}
	}
	routerURL := m.routerBaseURL()
	proxyURL := fmt.Sprintf("http://127.0.0.1:%d", m.localProxyPort())
	return []string{routerURL, proxyURL}
}

func (m *ClientConfigSyncManager) apiHTTPClient() *http.Client {
	m.mu.RLock()
	hc := m.httpClient
	m.mu.RUnlock()
	if hc != nil {
		return hc
	}
	return &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 2 * time.Second,
			}).DialContext,
		},
	}
}

func (m *ClientConfigSyncManager) adapterByID(id string) AIClientConfigAdapter {
	low := strings.ToLower(strings.TrimSpace(id))
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, a := range m.adapters {
		if strings.EqualFold(a.ID(), low) {
			return a
		}
	}
	return nil
}

// GetOverview probes installed AI clients and dynamically discovers available model packs.
func (m *ClientConfigSyncManager) GetOverview(ctx context.Context) ClientSyncOverview {
	home := m.homeDir()
	procs := m.runningProcs()
	port := m.localProxyPort()
	routerURL := m.routerBaseURL()

	m.mu.RLock()
	adapters := append([]AIClientConfigAdapter(nil), m.adapters...)
	m.mu.RUnlock()

	clients := make([]AIClientInfo, 0, len(adapters))
	var savedClaudeKey, savedGeminiKey string
	for _, a := range adapters {
		info := a.Detect(home, procs)
		clients = append(clients, info)
		ck, gk := a.ExtractSavedKeys(home)
		if savedClaudeKey == "" && ck != "" {
			savedClaudeKey = ck
		}
		if savedGeminiKey == "" && gk != "" {
			savedGeminiKey = gk
		}
	}

	claudeModels, claudeLive := m.discoverClaudeModelsWithLiveFlag(ctx, savedClaudeKey)
	geminiModels, geminiLive := m.discoverGeminiModelsWithLiveFlag(ctx)

	unifiedBase := fmt.Sprintf("http://127.0.0.1:%d/v1", port)
	claudeEndpoint := fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port)
	geminiEndpoint := fmt.Sprintf("http://127.0.0.1:%d%s", port, geminiNativeChatPath)

	packs := []AIModelPackInfo{
		{
			ID:             ModelPackIDClaudeMember,
			Name:           "Claude 模型包",
			Description:    "走路由器统一网关入口，局域网直连与异地漫游保持同一本机地址",
			Available:      true,
			LiveDiscovered: claudeLive,
			Models:         claudeModels,
			HasSavedKey:    savedClaudeKey != "",
			Endpoint:       claudeEndpoint,
		},
		{
			ID:             ModelPackIDGeminiNative,
			Name:           "Gemini 原生模型包",
			Description:    "直通路由器原生桥接通道，自动同步当前启用模型清单",
			Available:      true,
			LiveDiscovered: geminiLive,
			Models:         geminiModels,
			HasSavedKey:    savedGeminiKey != "",
			Endpoint:       geminiEndpoint,
		},
	}

	return ClientSyncOverview{
		OK:                  true,
		Clients:             clients,
		Packs:               packs,
		UnifiedProxyBaseURL: unifiedBase,
		LocalProxyPort:      port,
		RouterURL:           routerURL,
	}
}

func (m *ClientConfigSyncManager) discoverClaudeModels(ctx context.Context, savedKey string) []string {
	models, _ := m.discoverClaudeModelsWithLiveFlag(ctx, savedKey)
	return models
}

func (m *ClientConfigSyncManager) discoverClaudeModelsWithLiveFlag(ctx context.Context, savedKey string) ([]string, bool) {
	client := m.apiHTTPClient()
	for _, base := range m.candidateBaseURLs() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
		if err != nil {
			continue
		}
		if strings.TrimSpace(savedKey) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(savedKey))
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		resp.Body.Close()
		if rErr != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		models := parseClaudeDisplayModels(body)
		if len(models) > 0 {
			return models, true
		}
	}
	out := make([]string, len(defaultClaudeMemberModels))
	copy(out, defaultClaudeMemberModels)
	return out, false
}

func parseClaudeDisplayModels(body []byte) []string {
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	seenDisplay := make(map[string]bool)
	displayOut := make([]string, 0, len(parsed.Data))
	seenReal := make(map[string]bool)
	realOut := make([]string, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if isStandardClaudeDisplayModel(id) && !seenDisplay[id] {
			seenDisplay[id] = true
			displayOut = append(displayOut, id)
		}
		low := strings.ToLower(id)
		if low != "default" && low != "cairn-auto" && !seenReal[id] {
			seenReal[id] = true
			realOut = append(realOut, id)
		}
	}
	if len(displayOut) > 0 {
		return displayOut
	}
	if len(realOut) > 0 {
		return realOut
	}
	return nil
}

func isStandardClaudeDisplayModel(id string) bool {
	if !strings.Contains(strings.ToLower(id), "claude") {
		return false
	}
	// Require Chinese display label to filter out short aliases and legacy default entries.
	if !containsHanRune(id) {
		return false
	}
	low := strings.ToLower(id)
	if strings.Contains(low, "默认") || strings.Contains(low, "default") {
		return false
	}
	return true
}

func containsHanRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func (m *ClientConfigSyncManager) discoverGeminiModels(ctx context.Context) []string {
	models, _ := m.discoverGeminiModelsWithLiveFlag(ctx)
	return models
}

func (m *ClientConfigSyncManager) discoverGeminiModelsWithLiveFlag(ctx context.Context) ([]string, bool) {
	client := m.apiHTTPClient()
	paths := []string{
		"/api/plugins/ui/gemini-native-bridge/api/ext/client-config",
		"/api/plugins/ui/gemini-native-bridge/client-config",
		"/client-config",
	}
	for _, base := range m.candidateBaseURLs() {
		for _, p := range paths {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+p, nil)
			if err != nil {
				continue
			}
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			body, rErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
			resp.Body.Close()
			if rErr != nil || resp.StatusCode != http.StatusOK {
				continue
			}
			models := parseGeminiClientConfigModels(body)
			if len(models) > 0 {
				return models, true
			}
		}
	}
	out := make([]string, len(defaultGeminiNativeModels))
	copy(out, defaultGeminiNativeModels)
	return out, false
}

func parseGeminiClientConfigModels(body []byte) []string {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var candidates []string
	collectModelNames := func(arr []any) {
		for _, item := range arr {
			switch v := item.(type) {
			case string:
				candidates = append(candidates, v)
			case map[string]any:
				if name := firstString(v, "name", "id", "label"); name != "" {
					candidates = append(candidates, name)
				}
			}
		}
	}
	switch v := raw.(type) {
	case []any:
		collectModelNames(v)
	case map[string]any:
		for _, key := range []string{"models", "data", "items"} {
			if sub, ok := v[key].([]any); ok {
				collectModelNames(sub)
			}
		}
	}
	seenMainline := make(map[string]bool)
	mainlineOut := make([]string, 0, len(candidates))
	seenReal := make(map[string]bool)
	realOut := make([]string, 0, len(candidates))
	for _, name := range candidates {
		id := strings.TrimSpace(name)
		if id == "" {
			continue
		}
		if isMainlineGeminiModel(id) && !seenMainline[id] {
			seenMainline[id] = true
			mainlineOut = append(mainlineOut, id)
		}
		if strings.Contains(strings.ToLower(id), "gemini") && !seenReal[id] {
			seenReal[id] = true
			realOut = append(realOut, id)
		}
	}
	if len(mainlineOut) > 0 {
		return mainlineOut
	}
	if len(realOut) > 0 {
		return realOut
	}
	return nil
}

func isMainlineGeminiModel(id string) bool {
	low := strings.ToLower(id)
	if !strings.Contains(low, "gemini") {
		return false
	}
	// Skip legacy Flash / Flash Lite / budget entries.
	if strings.Contains(low, "flash") || strings.Contains(low, "lite") || strings.Contains(low, "省钱") {
		return false
	}
	if !containsHanRune(id) {
		return false
	}
	return true
}

// ApplyConfig writes the selected model packs into the selected AI clients losslessly.
// If claude_member is selected and no Claude sub-key is saved or supplied, it automatically
// initiates a device-pair request on the router and returns the 6-digit approval code.
func (m *ClientConfigSyncManager) ApplyConfig(ctx context.Context, req ClientSyncApplyRequest) ClientSyncApplyResponse {
	clients := normalizeUniqueList(req.Clients)
	if len(clients) == 0 {
		clients = []string{ClientIDWorkBuddy}
	}
	packs := normalizeUniqueList(req.Packs)
	if len(packs) == 0 {
		return ClientSyncApplyResponse{
			OK:    false,
			Error: "请至少勾选 1 个模型包（如 Claude 会员组或 Gemini 4 原生组）",
		}
	}

	useUnified := true
	if req.UseUnifiedProxy != nil {
		useUnified = *req.UseUnifiedProxy
	}

	home := m.homeDir()
	procs := m.runningProcs()

	wantClaude := false
	wantGemini := false
	for _, p := range packs {
		switch p {
		case ModelPackIDClaudeMember:
			wantClaude = true
		case ModelPackIDGeminiNative:
			wantGemini = true
		}
	}
	if !wantClaude && !wantGemini {
		return ClientSyncApplyResponse{
			OK:    false,
			Error: "未识别所选模型包，请刷新页面后重试",
		}
	}

	// Collect existing saved keys from selected adapters.
	claudeKey := strings.TrimSpace(req.ClaudeAPIKey)
	geminiKey := strings.TrimSpace(req.GeminiAPIKey)
	for _, cid := range clients {
		ad := m.adapterByID(cid)
		if ad == nil {
			continue
		}
		ck, gk := ad.ExtractSavedKeys(home)
		if claudeKey == "" && ck != "" {
			claudeKey = ck
		}
		if geminiKey == "" && gk != "" {
			geminiKey = gk
		}
	}

	// If Claude pack is selected and no sub-key is available yet, trigger device-pair request.
	if wantClaude && claudeKey == "" {
		clientLabel := "WorkBuddy"
		if len(clients) > 0 {
			if ad := m.adapterByID(clients[0]); ad != nil {
				clientLabel = ad.Name()
			}
		}
		reqID, code, expiresIn, routerUsed, err := m.requestClaudeDevicePair(ctx, clientLabel)
		if err != nil {
			return ClientSyncApplyResponse{
				OK:    false,
				Error: fmt.Sprintf("尚未保存 Claude 子 Key，向路由器发起设备授权失败：%v", err),
			}
		}
		return ClientSyncApplyResponse{
			OK:               true,
			Applied:          false,
			NeedPairApproval: true,
			Status:           "pending",
			RequestID:        reqID,
			Code:             code,
			ExpiresIn:        expiresIn,
			RouterURL:        routerUsed,
			Message:          fmt.Sprintf("已向路由器申请子 Key，确认码 %s，请在路由器后台顶部点击「允许」后自动完成写入...", code),
		}
	}

	if geminiKey == "" {
		geminiKey = "router"
	}

	return m.writeSelectedPacks(ctx, home, procs, clients, wantClaude, wantGemini, useUnified, claudeKey, geminiKey)
}

func (m *ClientConfigSyncManager) writeSelectedPacks(
	ctx context.Context,
	home string,
	procs []RunningProcessInfo,
	clients []string,
	wantClaude, wantGemini, useUnified bool,
	claudeKey, geminiKey string,
) ClientSyncApplyResponse {
	baseHost := m.routerBaseURL()
	if useUnified {
		baseHost = fmt.Sprintf("http://127.0.0.1:%d", m.localProxyPort())
	}

	packSpecs := make(map[string]PackWriteSpec)
	if wantClaude {
		packSpecs[ModelPackIDClaudeMember] = PackWriteSpec{
			PackID: ModelPackIDClaudeMember,
			URL:    baseHost + "/v1/chat/completions",
			APIKey: claudeKey,
			Models: m.discoverClaudeModels(ctx, claudeKey),
		}
	}
	if wantGemini {
		packSpecs[ModelPackIDGeminiNative] = PackWriteSpec{
			PackID: ModelPackIDGeminiNative,
			URL:    baseHost + geminiNativeChatPath,
			APIKey: geminiKey,
			Models: m.discoverGeminiModels(ctx),
		}
	}

	results := make([]ClientSyncClientResult, 0, len(clients))
	appliedCount := 0
	var firstErr string
	for _, cid := range clients {
		ad := m.adapterByID(cid)
		if ad == nil {
			res := ClientSyncClientResult{
				ClientID: cid,
				Applied:  false,
				Error:    "暂不支持的客户端适配器: " + cid,
			}
			results = append(results, res)
			if firstErr == "" {
				firstErr = res.Error
			}
			continue
		}
		res := ad.ApplyPacks(home, packSpecs, procs)
		results = append(results, res)
		if res.Applied {
			appliedCount++
		} else if firstErr == "" && res.Error != "" {
			firstErr = res.Error
		}
	}

	if appliedCount == 0 {
		if firstErr == "" {
			firstErr = "写入配置失败"
		}
		return ClientSyncApplyResponse{
			OK:      false,
			Applied: false,
			Error:   firstErr,
			Results: results,
		}
	}

	msg := fmt.Sprintf("已无损写入 %d 个客户端配置（原配置已自动备份）。", appliedCount)
	for _, r := range results {
		if r.Applied && r.Running {
			msg += " 检测到 " + r.ClientName + " 正在运行，请重启客户端以立即加载新模型列表。"
			break
		}
	}
	return ClientSyncApplyResponse{
		OK:      true,
		Applied: true,
		Status:  "applied",
		Message: msg,
		Results: results,
	}
}

func (m *ClientConfigSyncManager) requestClaudeDevicePair(ctx context.Context, clientLabel string) (string, string, int, string, error) {
	m.mu.RLock()
	nameFn := m.computerNameFn
	m.mu.RUnlock()
	devName := defaultDeviceComputerName()
	if nameFn != nil {
		if v := strings.TrimSpace(nameFn()); v != "" {
			devName = v
		}
	}
	payload, _ := json.Marshal(map[string]string{
		"device_name": devName,
		"client":      clientLabel,
	})
	client := m.apiHTTPClient()
	var lastErr error
	for _, base := range m.candidateBaseURLs() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/ai-gateway/device-pair/request", bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
		resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("路由器返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			continue
		}
		var out struct {
			OK        bool   `json:"ok"`
			RequestID string `json:"request_id"`
			Code      string `json:"code"`
			ExpiresIn int    `json:"expires_in"`
			Error     string `json:"error"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			lastErr = err
			continue
		}
		if !out.OK || strings.TrimSpace(out.RequestID) == "" {
			if out.Error != "" {
				lastErr = errors.New(out.Error)
			} else {
				lastErr = errors.New("路由器未返回有效的授权 request_id")
			}
			continue
		}
		return strings.TrimSpace(out.RequestID), strings.TrimSpace(out.Code), out.ExpiresIn, base, nil
	}
	if lastErr == nil {
		lastErr = errors.New("无法连接成蹊路由器")
	}
	return "", "", 0, "", lastErr
}

type routerDevicePairPollResult struct {
	OK        bool   `json:"ok"`
	Status    string `json:"status"`
	APIKey    string `json:"api_key,omitempty"`
	KeyName   string `json:"key_name,omitempty"`
	KeyID     string `json:"key_id,omitempty"`
	ExpiresIn int    `json:"expires_in,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (m *ClientConfigSyncManager) pollClaudeDevicePair(ctx context.Context, requestID string) (routerDevicePairPollResult, error) {
	reqID := strings.TrimSpace(requestID)
	if reqID == "" {
		return routerDevicePairPollResult{}, errors.New("缺少 request_id 参数")
	}
	client := m.apiHTTPClient()
	var lastErr error
	for _, base := range m.candidateBaseURLs() {
		u := base + "/api/ai-gateway/device-pair/poll?request_id=" + url.QueryEscape(reqID)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rErr := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
		resp.Body.Close()
		if rErr != nil {
			lastErr = rErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("路由器返回 HTTP %d", resp.StatusCode)
			continue
		}
		var out routerDevicePairPollResult
		if err := json.Unmarshal(body, &out); err != nil {
			lastErr = err
			continue
		}
		return out, nil
	}
	if lastErr == nil {
		lastErr = errors.New("无法连接成蹊路由器")
	}
	return routerDevicePairPollResult{}, lastErr
}

// PollDevicePair checks the current approval status of a device-pair request once.
func (m *ClientConfigSyncManager) PollDevicePair(ctx context.Context, requestID string) (routerDevicePairPollResult, error) {
	return m.pollClaudeDevicePair(ctx, requestID)
}

// CompleteDevicePairAndApply polls the router once for approval; when approved, it immediately
// writes the selected packs using the issued Claude sub-key.
func (m *ClientConfigSyncManager) CompleteDevicePairAndApply(ctx context.Context, req ClientSyncPairCompleteRequest) ClientSyncApplyResponse {
	pollRes, err := m.pollClaudeDevicePair(ctx, req.RequestID)
	if err != nil {
		return ClientSyncApplyResponse{
			OK:    false,
			Error: "轮询路由器授权状态失败：" + err.Error(),
		}
	}
	switch strings.ToLower(strings.TrimSpace(pollRes.Status)) {
	case "pending":
		return ClientSyncApplyResponse{
			OK:               true,
			Applied:          false,
			NeedPairApproval: true,
			Status:           "pending",
			RequestID:        req.RequestID,
			ExpiresIn:        pollRes.ExpiresIn,
			Message:          "等待路由器网页点击「允许」...",
		}
	case "approved":
		apiKey := strings.TrimSpace(pollRes.APIKey)
		if apiKey == "" {
			return ClientSyncApplyResponse{
				OK:     false,
				Status: "approved",
				Error:  "路由器已批准但未返回子 Key，请重试",
			}
		}
		applyResp := m.ApplyConfig(ctx, ClientSyncApplyRequest{
			Clients:         req.Clients,
			Packs:           req.Packs,
			UseUnifiedProxy: req.UseUnifiedProxy,
			ClaudeAPIKey:    apiKey,
			GeminiAPIKey:    req.GeminiAPIKey,
		})
		applyResp.Status = "approved"
		applyResp.KeyName = pollRes.KeyName
		if applyResp.OK && applyResp.Applied {
			applyResp.Message = "路由器授权通过，已自动获取子 Key 并无损写入本机配置！"
		}
		return applyResp
	case "rejected":
		return ClientSyncApplyResponse{
			OK:     false,
			Status: "rejected",
			Error:  "路由器端已拒绝本次授权请求，请重新发起。",
		}
	case "consumed":
		return ClientSyncApplyResponse{
			OK:     false,
			Status: "consumed",
			Error:  "该授权子 Key 已被领取，请重新点击写入或刷新状态。",
		}
	default:
		return ClientSyncApplyResponse{
			OK:     false,
			Status: "expired",
			Error:  "授权确认码已过期，请重新点击「一键写入已选配置」获取新确认码。",
		}
	}
}

func normalizeUniqueList(in []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(in))
	for _, s := range in {
		t := strings.ToLower(strings.TrimSpace(s))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

// ============================================================================
// Adapter #1: WorkBuddy (%USERPROFILE%\.workbuddy\models.json)
// ============================================================================

type workBuddyConfigAdapter struct{}

func (w *workBuddyConfigAdapter) ID() string   { return ClientIDWorkBuddy }
func (w *workBuddyConfigAdapter) Name() string { return "WorkBuddy" }

func (w *workBuddyConfigAdapter) configPath(homeDir string) string {
	return filepath.Join(homeDir, ".workbuddy", "models.json")
}

func (w *workBuddyConfigAdapter) isRunning(procs []RunningProcessInfo) bool {
	for _, p := range procs {
		low := strings.ToLower(strings.TrimSpace(p.ExeName))
		if low == "workbuddy.exe" || low == "workbuddy" ||
			low == "workbuddy-app.exe" || low == "workbuddy-app" ||
			strings.HasPrefix(low, "workbuddy") {
			return true
		}
	}
	return false
}

func (w *workBuddyConfigAdapter) Detect(homeDir string, runningProcs []RunningProcessInfo) AIClientInfo {
	cfgPath := w.configPath(homeDir)
	dirPath := filepath.Dir(cfgPath)
	installed := false
	if st, err := os.Stat(dirPath); err == nil && st.IsDir() {
		installed = true
	} else if _, err := os.Stat(cfgPath); err == nil {
		installed = true
	}

	detectedPacks := []string{}
	if entries, err := readWorkBuddyModelsArray(cfgPath); err == nil {
		hasClaude, hasGemini := false, false
		for _, item := range entries {
			switch classifyWorkBuddyModelEntry(item) {
			case ModelPackIDClaudeMember:
				hasClaude = true
			case ModelPackIDGeminiNative:
				hasGemini = true
			}
		}
		if hasClaude {
			detectedPacks = append(detectedPacks, ModelPackIDClaudeMember)
		}
		if hasGemini {
			detectedPacks = append(detectedPacks, ModelPackIDGeminiNative)
		}
	}

	return AIClientInfo{
		ID:            w.ID(),
		Name:          w.Name(),
		Installed:     installed,
		Running:       w.isRunning(runningProcs),
		ConfigPath:    cfgPath,
		DetectedPacks: detectedPacks,
	}
}

func (w *workBuddyConfigAdapter) ExtractSavedKeys(homeDir string) (string, string) {
	entries, err := readWorkBuddyModelsArray(w.configPath(homeDir))
	if err != nil {
		return "", ""
	}
	var claudeKey, geminiKey string
	for _, item := range entries {
		key := strings.TrimSpace(firstString(item, "apiKey", "api_key"))
		if key == "" {
			continue
		}
		switch classifyWorkBuddyModelEntry(item) {
		case ModelPackIDClaudeMember:
			if claudeKey == "" && !strings.EqualFold(key, "router") {
				claudeKey = key
			}
		case ModelPackIDGeminiNative:
			if geminiKey == "" {
				geminiKey = key
			}
		}
	}
	return claudeKey, geminiKey
}

func (w *workBuddyConfigAdapter) ApplyPacks(homeDir string, packs map[string]PackWriteSpec, runningProcs []RunningProcessInfo) ClientSyncClientResult {
	cfgPath := w.configPath(homeDir)
	res := ClientSyncClientResult{
		ClientID:   w.ID(),
		ClientName: w.Name(),
		ConfigPath: cfgPath,
		Running:    w.isRunning(runningProcs),
	}

	// Read existing entries if present.
	var existing []map[string]any
	if _, statErr := os.Stat(cfgPath); statErr == nil {
		parsed, err := readWorkBuddyModelsArray(cfgPath)
		if err != nil {
			res.Error = fmt.Sprintf("读取现有 models.json 失败（为保护数据安全已中止写入）: %v", err)
			return res
		}
		existing = parsed
		// Create timestamped backup before modifying.
		bakPath := cfgPath + ".bak_" + time.Now().Format("20060102_150405")
		rawOrig, rErr := os.ReadFile(cfgPath)
		if rErr != nil {
			res.Error = fmt.Sprintf("备份原 models.json 失败: %v", rErr)
			return res
		}
		if wErr := os.WriteFile(bakPath, rawOrig, 0600); wErr != nil {
			res.Error = fmt.Sprintf("写入备份文件失败: %v", wErr)
			return res
		}
		res.BackupPath = bakPath
	} else {
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0755); err != nil {
			res.Error = fmt.Sprintf("创建配置目录失败: %v", err)
			return res
		}
	}

	// Keep all entries NOT belonging to the packs being updated (preserves other packs & user custom models).
	merged := make([]map[string]any, 0, len(existing)+10)
	for _, item := range existing {
		packTag := classifyWorkBuddyModelEntry(item)
		if packTag != "" {
			if _, updating := packs[packTag]; updating {
				continue
			}
		}
		merged = append(merged, item)
	}

	// Append newly generated entries in deterministic order: claude_member first, then gemini_native.
	written := 0
	orderedPackIDs := []string{ModelPackIDClaudeMember, ModelPackIDGeminiNative}
	for _, pid := range orderedPackIDs {
		spec, ok := packs[pid]
		if !ok {
			continue
		}
		res.UpdatedPacks = append(res.UpdatedPacks, pid)
		for _, modelName := range spec.Models {
			name := strings.TrimSpace(modelName)
			if name == "" {
				continue
			}
			merged = append(merged, buildWorkBuddyModelEntry(name, spec.URL, spec.APIKey))
			written++
		}
	}

	// Serialize as clean UTF-8 (no BOM), write to .tmp, validate JSON array, then atomically replace.
	encoded, err := json.MarshalIndent(merged, "", "  ")
	if err != nil {
		res.Error = fmt.Sprintf("序列化 models.json 失败: %v", err)
		return res
	}
	encoded = append(encoded, '\n')

	tmpPath := cfgPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0600); err != nil {
		res.Error = fmt.Sprintf("写入临时文件失败: %v", err)
		return res
	}
	verifyRaw, err := os.ReadFile(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		res.Error = fmt.Sprintf("校验临时文件失败: %v", err)
		return res
	}
	var verifyArr []any
	if err := json.Unmarshal(verifyRaw, &verifyArr); err != nil {
		_ = os.Remove(tmpPath)
		res.Error = fmt.Sprintf("生成的 JSON 数组校验未通过: %v", err)
		return res
	}

	if err := atomicReplaceFile(tmpPath, cfgPath); err != nil {
		_ = os.Remove(tmpPath)
		res.Error = fmt.Sprintf("原子替换 models.json 失败: %v", err)
		return res
	}

	res.Applied = true
	res.WrittenModels = written
	res.TotalModels = len(merged)
	return res
}

func buildWorkBuddyModelEntry(modelName, endpointURL, apiKey string) map[string]any {
	return map[string]any{
		"id":                modelName,
		"name":              modelName,
		"vendor":            "Custom",
		"url":               endpointURL,
		"apiKey":            apiKey,
		"supportsToolCall":  true,
		"supportsImages":    true,
		"supportsReasoning": true,
		"useCustomProtocol": false,
		"maxInputTokens":    200000,
		"maxOutputTokens":   32768,
	}
}

func readWorkBuddyModelsArray(path string) ([]map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimSpace(stripUTF8BOM(raw))
	if len(raw) == 0 {
		return []map[string]any{}, nil
	}
	var arr []map[string]any
	if err := json.Unmarshal(raw, &arr); err != nil {
		return nil, err
	}
	return arr, nil
}

// classifyWorkBuddyModelEntry identifies whether a WorkBuddy model entry belongs to
// our managed claude_member or gemini_native pack. User custom models return "".
func classifyWorkBuddyModelEntry(item map[string]any) string {
	u := strings.ToLower(strings.TrimSpace(firstString(item, "url", "baseURL", "base_url")))
	id := strings.ToLower(strings.TrimSpace(firstString(item, "id", "name")))

	// Gemini native bridge entries (including legacy flash / flash-lite / budget items on the same bridge).
	if strings.Contains(u, "gemini-native-bridge") {
		return ModelPackIDGeminiNative
	}

	// Claude member entries pointing to router or local roaming proxy /v1/chat/completions.
	if isRouterOrLocalGatewayURL(u) {
		if strings.Contains(id, "claude") || strings.Contains(id, "cairn-auto") ||
			strings.Contains(id, "opus") || strings.Contains(id, "sonnet") ||
			strings.Contains(id, "haiku") || strings.Contains(id, "fable") {
			return ModelPackIDClaudeMember
		}
	}
	return ""
}

func isRouterOrLocalGatewayURL(lowURL string) bool {
	if !strings.Contains(lowURL, "/v1/chat/completions") {
		return false
	}
	if strings.Contains(lowURL, "gemini-native-bridge") {
		return false
	}
	parsed, err := url.Parse(lowURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "127.0.0.1" || host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsPrivate() || ip.IsLoopback()
}

func atomicReplaceFile(tmpPath, destPath string) error {
	if err := os.Rename(tmpPath, destPath); err == nil {
		return nil
	}
	// On Windows, os.Rename may fail if destPath exists on older Go/FS combinations; remove and retry.
	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return err
	}
	if err := os.WriteFile(destPath, data, 0600); err != nil {
		return err
	}
	_ = os.Remove(tmpPath)
	return nil
}
