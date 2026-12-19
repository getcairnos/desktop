package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	IsolationPortMin = 20001
	IsolationPortMax = 29999
)

var (
	isolationProfileIDCleanRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
	windowsReservedNames      = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true, "com5": true, "com6": true, "com7": true, "com8": true, "com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	}
)

// IsolationPortItem represents one router LAN SOCKS5 isolation port entry (20001-29999).
type IsolationPortItem struct {
	SlotID       string `json:"slot_id"`
	Label        string `json:"label"`
	Port         int    `json:"port"`
	RouterIP     string `json:"router_ip"`
	ProxyURI     string `json:"proxy_uri"`
	PinnedExitIP string `json:"pinned_exit_ip,omitempty"`
	PinTripped   string `json:"pin_tripped,omitempty"`
	HealthState  string `json:"health_state,omitempty"`
	HealthError  string `json:"health_error,omitempty"`
	GeoLabel     string `json:"geo_label,omitempty"`
	Expired      bool   `json:"expired"`
	Healthy      bool   `json:"healthy"`
	BlockReason  string `json:"block_reason,omitempty"`
}

// IsolationPortsResponse is returned by GET /api/isolation/ports.
type IsolationPortsResponse struct {
	OK       bool                `json:"ok"`
	Paired   bool                `json:"paired"`
	Enabled  bool                `json:"enabled"`
	RouterIP string              `json:"router_ip,omitempty"`
	Ports    []IsolationPortItem `json:"ports"`
	Message  string              `json:"message,omitempty"`
}

// IsolationLaunchRequest is accepted by POST /api/isolation/launch.
type IsolationLaunchRequest struct {
	Port      int    `json:"port"`
	ProfileID string `json:"profile_id"`
	Label     string `json:"label,omitempty"`
}

// IsolationLaunchResult is returned by POST /api/isolation/launch.
type IsolationLaunchResult struct {
	OK         bool   `json:"ok"`
	Port       int    `json:"port,omitempty"`
	ProfileID  string `json:"profile_id,omitempty"`
	ProfileDir string `json:"profile_dir,omitempty"`
	ProxyURI   string `json:"proxy_uri,omitempty"`
	Browser    string `json:"browser,omitempty"`
	PID        int    `json:"pid,omitempty"`
	Message    string `json:"message,omitempty"`
	Error      string `json:"error,omitempty"`
	Code       string `json:"code,omitempty"`
}

type routerStatusIsolationPayload struct {
	FingerprintPortPoolEnabled bool `json:"fingerprint_port_pool_enabled"`
	Slots                      []struct {
		ID             string `json:"id"`
		Label          string `json:"label"`
		LANSocksPort   int    `json:"lan_socks_port"`
		LANSocksURI    string `json:"lan_socks_uri"`
		PinnedExitIP   string `json:"pinned_exit_ip"`
		PinTripped     string `json:"pin_tripped"`
		Health         string `json:"health"`
		HealthState    string `json:"health_state"`
		HealthError    string `json:"health_error"`
		LastGeoCountry string `json:"last_geo_country"`
		LastGeoCity    string `json:"last_geo_city"`
		Expired        bool   `json:"expired"`
	} `json:"slots"`
}

// Testable hooks.
var (
	isolationProfilesBaseDirFn = defaultIsolationProfilesBaseDir
	isolationBrowserFindFn     = findPanelAppBrowser
	isolationLaunchCmdFn       = defaultIsolationLaunchCmd
)

func defaultIsolationProfilesBaseDir() string {
	return filepath.Join(filepath.Dir(GetPairingCachePath()), "IsolationProfiles")
}

func defaultIsolationLaunchCmd(browserPath string, args []string) (int, error) {
	cmd := exec.Command(browserPath, args...)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
		_ = cmd.Process.Release()
	}
	return pid, nil
}

func isValidIsolationPort(port int) bool {
	return port >= IsolationPortMin && port <= IsolationPortMax
}

// sanitizeIsolationProfileID returns a path-safe profile folder name strictly matching ^[a-z0-9_-]{1,48}$.
func sanitizeIsolationProfileID(raw string, port int) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "..") || strings.ContainsAny(s, `/\:`) {
		return "", errors.New("隔离配置 ID 包含非法路径字符")
	}
	clean := strings.ToLower(isolationProfileIDCleanRe.ReplaceAllString(s, "-"))
	clean = strings.Trim(clean, "-_")
	if len(clean) > 48 {
		clean = clean[:48]
		clean = strings.TrimRight(clean, "-_")
	}
	if clean == "" {
		clean = fmt.Sprintf("port-%d", port)
	}
	if windowsReservedNames[clean] {
		clean = "p-" + clean
	}
	return clean, nil
}

func resolveSafeIsolationProfileDir(baseDir, safeID string) (string, error) {
	baseAbs, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	targetAbs, err := filepath.Abs(filepath.Join(baseAbs, safeID))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", errors.New("隔离配置目录越界，已拒绝启动")
	}
	return targetAbs, nil
}

func evaluateIsolationSlotHealth(expired bool, pinTripped, healthState, healthErr string) (bool, string) {
	if expired {
		return false, "该固定出口线路已过期，已拦截启动以防流量异常（绝不自动切换出口 IP）"
	}
	if strings.TrimSpace(pinTripped) != "" {
		return false, fmt.Sprintf("该固定出口 IP 锁已触发熔断（%s），为保护账号安全已拒绝启动，绝不自动切换出口 IP", strings.TrimSpace(pinTripped))
	}
	hs := strings.ToLower(strings.TrimSpace(healthState))
	// Strict Fail-Closed allowlist: only explicitly healthy states (or unset legacy field) are allowed.
	switch hs {
	case "", "healthy", "ok", "ready", "online":
		return true, ""
	default:
		detail := hs
		if strings.TrimSpace(healthErr) != "" {
			detail = strings.TrimSpace(healthErr)
		}
		return false, fmt.Sprintf("该隔离端口对应的固定出口线路当前状态异常（%s），已拦截启动，绝不自动切换出口 IP", detail)
	}
}

func newDirectRouterHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy: nil, // Always connect directly to LAN router; never route through system/env proxy.
			DialContext: (&net.Dialer{
				Timeout:   4 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: timeout,
		},
		Timeout: timeout,
	}
}

func extractRouterHost(baseURL, fallbackIP string) string {
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return strings.TrimSpace(fallbackIP)
}

func fetchRouterIsolationPorts(ctx context.Context, baseURL, token, fallbackRouterIP string) (IsolationPortsResponse, error) {
	respOut := IsolationPortsResponse{
		OK:       true,
		Paired:   true,
		RouterIP: extractRouterHost(baseURL, fallbackRouterIP),
		Ports:    []IsolationPortItem{},
	}

	reqURL := strings.TrimRight(baseURL, "/") + "/api/status"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return respOut, err
	}
	if strings.TrimSpace(token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	}
	req.Header.Set("Accept", "application/json")

	client := newDirectRouterHTTPClient(5 * time.Second)
	res, err := client.Do(req)
	if err != nil {
		return respOut, err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return respOut, fmt.Errorf("router /api/status returned HTTP %d", res.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return respOut, err
	}

	var payload routerStatusIsolationPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return respOut, err
	}

	respOut.Enabled = payload.FingerprintPortPoolEnabled
	if !payload.FingerprintPortPoolEnabled {
		return respOut, nil
	}

	routerHost := respOut.RouterIP
	for _, sl := range payload.Slots {
		if !isValidIsolationPort(sl.LANSocksPort) {
			continue
		}
		hState := strings.TrimSpace(sl.HealthState)
		if hState == "" {
			hState = strings.TrimSpace(sl.Health)
		}
		healthy, blockReason := evaluateIsolationSlotHealth(sl.Expired, sl.PinTripped, hState, sl.HealthError)
		proxyURI := strings.TrimSpace(sl.LANSocksURI)
		if proxyURI == "" && routerHost != "" {
			proxyURI = fmt.Sprintf("socks5://%s:%d", routerHost, sl.LANSocksPort)
		}
		geoParts := make([]string, 0, 2)
		if c := strings.TrimSpace(sl.LastGeoCountry); c != "" {
			geoParts = append(geoParts, c)
		}
		if city := strings.TrimSpace(sl.LastGeoCity); city != "" {
			geoParts = append(geoParts, city)
		}
		label := strings.TrimSpace(sl.Label)
		if label == "" {
			label = sl.ID
		}
		respOut.Ports = append(respOut.Ports, IsolationPortItem{
			SlotID:       sl.ID,
			Label:        label,
			Port:         sl.LANSocksPort,
			RouterIP:     routerHost,
			ProxyURI:     proxyURI,
			PinnedExitIP: strings.TrimSpace(sl.PinnedExitIP),
			PinTripped:   strings.TrimSpace(sl.PinTripped),
			HealthState:  hState,
			HealthError:  strings.TrimSpace(sl.HealthError),
			GeoLabel:     strings.Join(geoParts, " · "),
			Expired:      sl.Expired,
			Healthy:      healthy,
			BlockReason:  blockReason,
		})
	}
	return respOut, nil
}

func (wp *WebPanelServer) handleIsolationPorts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, IsolationPortsResponse{OK: false, Ports: []IsolationPortItem{}, Message: "method not allowed"})
		return
	}
	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		// Unpaired: gracefully return empty list with HTTP 200 so UI stays clean and zero-noise.
		writeJSON(w, http.StatusOK, IsolationPortsResponse{
			OK:     true,
			Paired: false,
			Ports:  []IsolationPortItem{},
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	out, err := fetchRouterIsolationPorts(ctx, baseURL, creds.McpToken, creds.RouterIP)
	if err != nil {
		// Router unreachable or unsupported: gracefully return empty list with HTTP 200.
		writeJSON(w, http.StatusOK, IsolationPortsResponse{
			OK:       true,
			Paired:   true,
			Enabled:  false,
			RouterIP: extractRouterHost(baseURL, creds.RouterIP),
			Ports:    []IsolationPortItem{},
			Message:  "暂未获取到路由器隔离端口池",
		})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (wp *WebPanelServer) handleIsolationLaunch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, IsolationLaunchResult{OK: false, Error: "method not allowed"})
		return
	}
	var req IsolationLaunchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, IsolationLaunchResult{OK: false, Code: "BAD_REQUEST", Error: "请求参数格式无效"})
		return
	}
	if !isValidIsolationPort(req.Port) {
		writeJSON(w, http.StatusBadRequest, IsolationLaunchResult{
			OK:    false,
			Code:  "INVALID_PORT",
			Error: fmt.Sprintf("隔离端口 %d 超出合法范围（%d-%d）", req.Port, IsolationPortMin, IsolationPortMax),
		})
		return
	}

	safeID, err := sanitizeIsolationProfileID(req.ProfileID, req.Port)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, IsolationLaunchResult{OK: false, Code: "INVALID_PROFILE_ID", Error: err.Error()})
		return
	}

	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, IsolationLaunchResult{OK: false, Code: "UNPAIRED", Error: "请先配对成蹊路由器后再使用隔离启动器"})
		return
	}

	// Fail-Closed live health check against the router BEFORE launching any browser window.
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	portsResp, err := fetchRouterIsolationPorts(ctx, baseURL, creds.McpToken, creds.RouterIP)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, IsolationLaunchResult{
			OK:    false,
			Code:  "ROUTER_UNREACHABLE",
			Error: "无法校验路由器固定出口健康状态，已按安全拦截策略拒绝启动，绝不放行未校验流量",
		})
		return
	}
	if !portsResp.Enabled {
		writeJSON(w, http.StatusConflict, IsolationLaunchResult{
			OK:    false,
			Code:  "POOL_DISABLED",
			Error: "路由器未开启局域网隔离端口池，已拒绝启动",
		})
		return
	}

	var matched *IsolationPortItem
	for i := range portsResp.Ports {
		if portsResp.Ports[i].Port == req.Port {
			item := portsResp.Ports[i]
			matched = &item
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusConflict, IsolationLaunchResult{
			OK:    false,
			Code:  "PORT_NOT_FOUND",
			Error: fmt.Sprintf("路由器当前不存在隔离端口 %d 对应的固定出口槽位，已拒绝启动", req.Port),
		})
		return
	}
	if !matched.Healthy {
		reason := matched.BlockReason
		if reason == "" {
			reason = "该固定出口槽位当前不健康，已拒绝启动，绝不自动切换出口 IP"
		}
		writeJSON(w, http.StatusConflict, IsolationLaunchResult{
			OK:    false,
			Code:  "SLOT_UNHEALTHY",
			Port:  req.Port,
			Error: reason,
		})
		return
	}

	profileDir, err := resolveSafeIsolationProfileDir(isolationProfilesBaseDirFn(), safeID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, IsolationLaunchResult{OK: false, Code: "INVALID_PROFILE_DIR", Error: err.Error()})
		return
	}
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, IsolationLaunchResult{OK: false, Code: "MKDIR_FAILED", Error: fmt.Sprintf("创建隔离配置目录失败：%v", err)})
		return
	}

	browserPath := strings.TrimSpace(isolationBrowserFindFn())
	if browserPath == "" {
		writeJSON(w, http.StatusPreconditionFailed, IsolationLaunchResult{
			OK:    false,
			Code:  "NO_BROWSER",
			Error: "未检测到本机 Microsoft Edge 或 Google Chrome 浏览器",
		})
		return
	}

	if strings.TrimSpace(matched.RouterIP) == "" {
		writeJSON(w, http.StatusServiceUnavailable, IsolationLaunchResult{
			OK:    false,
			Code:  "MISSING_ROUTER_IP",
			Error: "未能确定路由器局域网地址，已拒绝启动",
		})
		return
	}
	proxyURI := "socks5://" + net.JoinHostPort(strings.TrimSpace(matched.RouterIP), strconv.Itoa(matched.Port))
	args := []string{
		"--user-data-dir=" + profileDir,
		"--proxy-server=" + proxyURI,
		"--no-first-run",
		"--no-default-browser-check",
	}
	pid, err := isolationLaunchCmdFn(browserPath, args)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, IsolationLaunchResult{
			OK:    false,
			Code:  "LAUNCH_FAILED",
			Error: fmt.Sprintf("拉起隔离浏览器失败：%v", err),
		})
		return
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = matched.Label
	}
	writeJSON(w, http.StatusOK, IsolationLaunchResult{
		OK:         true,
		Port:       matched.Port,
		ProfileID:  safeID,
		ProfileDir: profileDir,
		ProxyURI:   proxyURI,
		Browser:    filepath.Base(browserPath),
		PID:        pid,
		Message:    fmt.Sprintf("已为「%s」启动独立隔离浏览器（%s）", label, proxyURI),
	})
}
