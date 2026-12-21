package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// HostLANToolsDevice matches router GET /api/host/lan-tools devices[].
type HostLANToolsDevice struct {
	Hostname   string `json:"hostname"`
	IP         string `json:"ip"`
	MAC        string `json:"mac"`
	Online     bool   `json:"online"`
	DeviceType string `json:"device_type"`
	Note       string `json:"note"`
	WolCapable bool   `json:"wol_capable"`
}

// HostLANQuickService matches router GET /api/host/lan-tools quick_services[].
type HostLANQuickService struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Target   string `json:"target"`
	Builtin  bool   `json:"builtin"`
}

// HostLANInstalledTools matches router GET /api/host/lan-tools installed_tools.
type HostLANInstalledTools struct {
	Wol           bool   `json:"wol"`
	QuickDrop     bool   `json:"quick_drop"`
	ClipBoard     bool   `json:"clip_board"`
	QuickDropURL  string `json:"quick_drop_url"`
	ClipBoardURL  string `json:"clip_board_url"`
}

// HostLANToolsResponse is returned by GET /api/tools/lan.
type HostLANToolsResponse struct {
	OK             bool                  `json:"ok"`
	Devices        []HostLANToolsDevice  `json:"devices"`
	QuickServices  []HostLANQuickService `json:"quick_services"`
	InstalledTools HostLANInstalledTools `json:"installed_tools"`
	Role           string                `json:"role,omitempty"`
	CanWrite       bool                  `json:"can_write"`
	Error          string                `json:"error,omitempty"`
}

var (
	ErrLANToolsNotPaired  = errors.New("尚未连接路由器，请先完成接入配对")
	ErrLANToolsForbidden  = errors.New("当前为普通成员（只读）权限，仅管理员可执行远程开机操作")
	strictMACRegex        = regexp.MustCompile(`^[0-9a-fA-F]{2}([:-][0-9a-fA-F]{2}){5}$`)
	safeHostLabelRegex    = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	hexLiteralRegex       = regexp.MustCompile(`^0[xX][0-9a-fA-F]+$`)
	allDigitsRegex        = regexp.MustCompile(`^[0-9]+$`)
	safeSMBSharePathRegex = regexp.MustCompile(`^[a-zA-Z0-9._-]+(\\[a-zA-Z0-9._-]+)*$`)

	// Testable OS launcher hooks.
	launchRDPCmdFn = defaultLaunchRDPCmd
	// launchRoamingRDPCmdFn launches RDP in roaming mode using a temporary low-bandwidth .rdp profile.
	launchRoamingRDPCmdFn = defaultLaunchRoamingRDPCmd
	execMSTSCFileFn       = func(rdpFilePath string) error {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("一键远程桌面仅支持 Windows 系统")
		}
		cmd := exec.Command("mstsc.exe", rdpFilePath)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("启动系统远程桌面失败: %w", err)
		}
		if cmd.Process != nil {
			_ = cmd.Process.Release()
		}
		return nil
	}
	roamingRDPProfileCleanupDelay = 2 * time.Minute
	openBrowserServiceFn = func(rawURL string) error {
		OpenURLInBrowser(rawURL)
		return nil
	}
	openSMBServiceFn = func(uncPath string) error {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("SMB 共享目录直达仅支持 Windows 系统")
		}
		cmd := exec.Command("explorer.exe", uncPath)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("打开共享目录失败: %w", err)
		}
		if cmd.Process != nil {
			_ = cmd.Process.Release()
		}
		return nil
	}
	openSSHServiceFn = func(target string) error {
		if runtime.GOOS != "windows" {
			return fmt.Errorf("SSH 快速终端仅支持 Windows 系统")
		}
		host, port, _ := splitHostPortOptional(target)
		args := []string{host}
		if port != "" {
			args = []string{"-p", port, host}
		}
		cmd := exec.Command("ssh.exe", args...)
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("启动 SSH 终端失败: %w", err)
		}
		if cmd.Process != nil {
			_ = cmd.Process.Release()
		}
		return nil
	}
)

// NormalizeAndValidateMAC validates a 48-bit MAC address and returns canonical lower-case colon form.
func NormalizeAndValidateMAC(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !strictMACRegex.MatchString(s) {
		return "", fmt.Errorf("MAC 地址格式不正确（示例：aa:bb:cc:dd:ee:ff）")
	}
	return strings.ToLower(strings.ReplaceAll(s, "-", ":")), nil
}

func hasUnsafeShellChars(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case ';', '|', '&', '$', '`', '>', '<', '"', '\'', '(', ')', '{', '}', '!', '*', '?', '^', '%':
			return true
		}
	}
	return false
}

func splitHostPortOptional(raw string) (host, port string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", fmt.Errorf("目标地址不能为空")
	}
	if strings.Count(s, ":") == 1 {
		h, p, splitErr := net.SplitHostPort(s)
		if splitErr != nil {
			return "", "", fmt.Errorf("目标地址端口格式无效")
		}
		pn, convErr := strconv.Atoi(p)
		if convErr != nil || pn < 1 || pn > 65535 {
			return "", "", fmt.Errorf("端口号必须在 1~65535 之间")
		}
		return h, strconv.Itoa(pn), nil
	}
	if strings.Contains(s, ":") {
		return "", "", fmt.Errorf("目标地址格式不支持")
	}
	return s, "", nil
}

func hasUnsafeURLPartChars(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case ';', '|', '`', '>', '<', '"', '\'', '{', '}', '^', '\\':
			return true
		}
	}
	return false
}

func validatePrivateHostOrSafeHostname(host string) (string, error) {
	h := strings.TrimSpace(host)
	if h == "" || len(h) > 253 || hasUnsafeShellChars(h) {
		return "", fmt.Errorf("目标地址包含非法字符")
	}
	if strings.HasPrefix(h, "-") || strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") || strings.Contains(h, "..") {
		return "", fmt.Errorf("目标地址格式不合法")
	}
	// Reject hexadecimal/decimal integer IP literals (e.g. 0x08080808, 0x7f000001, 2130706433).
	if hexLiteralRegex.MatchString(h) || allDigitsRegex.MatchString(h) {
		return "", fmt.Errorf("不允许使用十六进制或纯数字形式的主机地址")
	}
	// If it parses as an IPv4 literal, enforce strict canonical private/LAN/Mesh IPv4.
	if ip := net.ParseIP(h); ip != nil {
		v4 := ip.To4()
		if v4 == nil || v4.String() != h {
			return "", fmt.Errorf("仅支持标准内网 IPv4 地址或局域网主机名")
		}
		if !isPrivateOrMeshIPv4(v4) {
			return "", fmt.Errorf("出于安全限制，仅允许访问局域网或组网内网地址")
		}
		return v4.String(), nil
	}
	// Safe LAN hostname: single label (e.g. OFFICE-PC, nas) or local domain (.local/.lan/.home/.internal).
	labels := strings.Split(h, ".")
	allNumericOrHex := true
	for _, lb := range labels {
		if !safeHostLabelRegex.MatchString(lb) {
			return "", fmt.Errorf("主机名格式不合法")
		}
		// Reject octal/hex IPv4 obfuscation labels such as 0177.0.0.1 or 0x7f.0.0.1.
		if hexLiteralRegex.MatchString(lb) {
			return "", fmt.Errorf("主机名包含非法的十六进制片段")
		}
		if len(lb) > 1 && lb[0] == '0' && allDigitsRegex.MatchString(lb) {
			return "", fmt.Errorf("主机名包含非法的八进制数字片段")
		}
		if !allDigitsRegex.MatchString(lb) {
			allNumericOrHex = false
		}
	}
	if allNumericOrHex {
		return "", fmt.Errorf("无效的 IPv4 地址格式")
	}
	if len(labels) > 1 {
		tld := strings.ToLower(labels[len(labels)-1])
		switch tld {
		case "local", "lan", "home", "internal":
		default:
			return "", fmt.Errorf("出于安全限制，仅允许局域网主机名或 .local/.lan 内网域名")
		}
	}
	return h, nil
}

// ValidateSafeRDPTarget validates target as private IPv4 or safe LAN hostname (with optional :port).
func ValidateSafeRDPTarget(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if hasUnsafeShellChars(s) {
		return "", fmt.Errorf("远程桌面目标包含非法字符")
	}
	host, port, err := splitHostPortOptional(s)
	if err != nil {
		return "", err
	}
	validHost, err := validatePrivateHostOrSafeHostname(host)
	if err != nil {
		return "", err
	}
	if port != "" {
		return validHost + ":" + port, nil
	}
	return validHost, nil
}

func defaultLaunchRDPCmd(target string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("一键远程桌面仅支持 Windows 系统")
	}
	cmd := exec.Command("mstsc.exe", "/v:"+target)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动系统远程桌面失败: %w", err)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

// formatRoamingRDPProfile builds a low-bandwidth Windows .rdp profile for roaming sessions.
// Target is strictly checked against control/newline/shell characters to prevent directive injection.
func formatRoamingRDPProfile(target string) (string, error) {
	t := strings.TrimSpace(target)
	if t == "" || hasUnsafeShellChars(t) || strings.ContainsAny(t, "\r\n") {
		return "", fmt.Errorf("远程桌面目标包含非法字符")
	}
	lines := []string{
		"full address:s:" + t,
		"compression:i:1",
		"disable wallpaper:i:1",
		"disable full window drag:i:1",
		"disable menu anims:i:1",
		"disable themes:i:1",
	}
	return strings.Join(lines, "\r\n") + "\r\n", nil
}

func cleanupStaleRoamingRDPProfiles(dir string, maxAge time.Duration) {
	if strings.TrimSpace(dir) == "" || maxAge <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, "cairn-rdp-") || !strings.HasSuffix(name, ".rdp") {
			continue
		}
		if info, infoErr := e.Info(); infoErr == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

func writeRoamingRDPProfile(target string) (string, error) {
	content, err := formatRoamingRDPProfile(target)
	if err != nil {
		return "", err
	}
	tmpDir := os.TempDir()
	cleanupStaleRoamingRDPProfiles(tmpDir, 10*time.Minute)

	f, err := os.CreateTemp(tmpDir, "cairn-rdp-*.rdp")
	if err != nil {
		return "", fmt.Errorf("创建临时远程桌面配置文件失败: %w", err)
	}
	path := f.Name()
	_ = f.Chmod(0600)
	if _, wErr := f.WriteString(content); wErr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("写入临时远程桌面配置文件失败: %w", wErr)
	}
	if cErr := f.Close(); cErr != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("关闭临时远程桌面配置文件失败: %w", cErr)
	}
	return path, nil
}

func defaultLaunchRoamingRDPCmd(target string) error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("一键远程桌面仅支持 Windows 系统")
	}
	rdpPath, err := writeRoamingRDPProfile(target)
	if err != nil {
		return err
	}
	if err := execMSTSCFileFn(rdpPath); err != nil {
		_ = os.Remove(rdpPath)
		return err
	}
	delay := roamingRDPProfileCleanupDelay
	if delay <= 0 {
		delay = 2 * time.Minute
	}
	time.AfterFunc(delay, func() {
		_ = os.Remove(rdpPath)
	})
	return nil
}

// LaunchSafeRDPTarget validates target and launches mstsc.exe /v:<target> safely without a shell.
func LaunchSafeRDPTarget(raw string) (string, error) {
	target, err := ValidateSafeRDPTarget(raw)
	if err != nil {
		return "", err
	}
	if err := launchRDPCmdFn(target); err != nil {
		return target, err
	}
	return target, nil
}

// ValidateAndOpenLanService strictly validates protocol & target and dispatches to the safe OS handler.
func ValidateAndOpenLanService(protocol, rawTarget string) (string, error) {
	proto := strings.ToLower(strings.TrimSpace(protocol))
	target := strings.TrimSpace(rawTarget)
	if target == "" {
		return "", fmt.Errorf("服务地址不能为空")
	}

	switch proto {
	case "http", "https":
		rawURL := target
		lower := strings.ToLower(rawURL)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			rawURL = proto + "://" + rawURL
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			return "", fmt.Errorf("内网服务 URL 格式无效")
		}
		if !strings.EqualFold(u.Scheme, proto) {
			return "", fmt.Errorf("服务协议与地址前缀不匹配")
		}
		if u.User != nil {
			return "", fmt.Errorf("服务地址不允许包含内嵌凭据")
		}
		validHost, err := validatePrivateHostOrSafeHostname(u.Hostname())
		if err != nil {
			return "", err
		}
		port := u.Port()
		if port != "" {
			pn, convErr := strconv.Atoi(port)
			if convErr != nil || pn < 1 || pn > 65535 {
				return "", fmt.Errorf("端口号必须在 1~65535 之间")
			}
			port = strconv.Itoa(pn)
		}
		if strings.Contains(u.Path, "..") || hasUnsafeURLPartChars(u.Path) {
			return "", fmt.Errorf("服务路径包含不安全字符")
		}
		if hasUnsafeURLPartChars(u.RawQuery) || hasUnsafeURLPartChars(u.Fragment) {
			return "", fmt.Errorf("服务查询参数包含不安全字符")
		}
		cleanURL := &url.URL{
			Scheme:   proto,
			Host:     validHost,
			Path:     u.Path,
			RawQuery: u.RawQuery,
			Fragment: u.Fragment,
		}
		if port != "" {
			cleanURL.Host = net.JoinHostPort(validHost, port)
		}
		full := cleanURL.String()
		if err := openBrowserServiceFn(full); err != nil {
			return full, err
		}
		return full, nil

	case "rdp":
		if hasUnsafeShellChars(target) {
			return "", fmt.Errorf("服务地址包含非法字符")
		}
		return LaunchSafeRDPTarget(target)

	case "ssh":
		if hasUnsafeShellChars(target) {
			return "", fmt.Errorf("服务地址包含非法字符")
		}
		validTarget, err := ValidateSafeRDPTarget(target)
		if err != nil {
			return "", err
		}
		if err := openSSHServiceFn(validTarget); err != nil {
			return validTarget, err
		}
		return validTarget, nil

	case "smb":
		if hasUnsafeShellChars(target) {
			return "", fmt.Errorf("服务地址包含非法字符")
		}
		cleaned := strings.TrimPrefix(strings.TrimPrefix(target, `\\`), `//`)
		cleaned = strings.ReplaceAll(cleaned, `/`, `\`)
		if strings.Contains(cleaned, "..") {
			return "", fmt.Errorf("共享路径包含非法片段")
		}
		parts := strings.SplitN(cleaned, `\`, 2)
		validHost, err := validatePrivateHostOrSafeHostname(parts[0])
		if err != nil {
			return "", err
		}
		unc := `\\` + validHost
		if len(parts) == 2 && parts[1] != "" {
			if !safeSMBSharePathRegex.MatchString(parts[1]) {
				return "", fmt.Errorf("SMB 共享目录名称包含非法字符")
			}
			unc += `\` + parts[1]
		}
		if err := openSMBServiceFn(unc); err != nil {
			return unc, err
		}
		return unc, nil

	default:
		return "", fmt.Errorf("不支持的服务协议（仅支持 http/https/rdp/ssh/smb）")
	}
}

func sanitizeHostLANToolURL(raw, baseURL string) string {
	s := strings.TrimSpace(raw)
	if s == "" || hasUnsafeURLPartChars(s) || strings.ContainsAny(s, "\r\n\t ") {
		return ""
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		if baseURL != "" {
			return baseURL + s
		}
		return s
	}
	return ""
}

// parseHostLANInstalledTools parses router GET /api/host/lan-tools installed_tools
// supporting both the current router array format ([]struct{ID, Installed, EntryPath})
// and the legacy object format (HostLANInstalledTools).
func parseHostLANInstalledTools(raw json.RawMessage, routerBaseURL string) (HostLANInstalledTools, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return HostLANInstalledTools{}, nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(routerBaseURL), "/")

	switch trimmed[0] {
	case '[':
		var items []struct {
			ID        string `json:"id"`
			Installed bool   `json:"installed"`
			EntryPath string `json:"entry_path"`
		}
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return HostLANInstalledTools{}, err
		}
		var out HostLANInstalledTools
		for _, item := range items {
			if !item.Installed {
				continue
			}
			entryURL := sanitizeHostLANToolURL(item.EntryPath, baseURL)
			switch strings.ToLower(strings.TrimSpace(item.ID)) {
			case "native-wol", "native-wol-hub", "wol":
				out.Wol = true
			case "native-quick-drop", "quick-drop", "quick_drop":
				out.QuickDrop = true
				if entryURL != "" {
					out.QuickDropURL = entryURL
				}
			case "native-clip-board", "clip-board", "clip_board":
				out.ClipBoard = true
				if entryURL != "" {
					out.ClipBoardURL = entryURL
				}
			}
		}
		return out, nil

	case '{':
		var out HostLANInstalledTools
		if err := json.Unmarshal(trimmed, &out); err != nil {
			return HostLANInstalledTools{}, err
		}
		out.QuickDropURL = sanitizeHostLANToolURL(out.QuickDropURL, baseURL)
		out.ClipBoardURL = sanitizeHostLANToolURL(out.ClipBoardURL, baseURL)
		return out, nil

	default:
		return HostLANInstalledTools{}, fmt.Errorf("unexpected installed_tools JSON token")
	}
}

func (a *AppController) FetchHostLANTools(ctx context.Context) HostLANToolsResponse {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return HostLANToolsResponse{
			OK:            false,
			Devices:       []HostLANToolsDevice{},
			QuickServices: []HostLANQuickService{},
			Error:         ErrLANToolsNotPaired.Error(),
		}
	}

	rc := NewRouterClientForCreds(*creds)
	endpoint := rc.baseURL() + "/api/host/lan-tools"
	_, raw, _, err := rc.doJSON(ctx, http.MethodGet, endpoint, creds.McpToken, nil, 6*time.Second)
	if err != nil {
		return HostLANToolsResponse{
			OK:            false,
			Devices:       []HostLANToolsDevice{},
			QuickServices: []HostLANQuickService{},
			Role:          creds.EffectiveRole(),
			CanWrite:      creds.EffectiveCanWrite(),
			Error:         "暂未连上路由器，连上路由器后可使用局域网效率工具",
		}
	}

	var parsed struct {
		Devices        []HostLANToolsDevice  `json:"devices"`
		QuickServices  []HostLANQuickService `json:"quick_services"`
		InstalledTools json.RawMessage       `json:"installed_tools"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return HostLANToolsResponse{
			OK:            false,
			Devices:       []HostLANToolsDevice{},
			QuickServices: []HostLANQuickService{},
			Role:          creds.EffectiveRole(),
			CanWrite:      creds.EffectiveCanWrite(),
			Error:         fmt.Sprintf("解析局域网工具数据失败：%v", err),
		}
	}
	installedTools, err := parseHostLANInstalledTools(parsed.InstalledTools, rc.baseURL())
	if err != nil {
		return HostLANToolsResponse{
			OK:            false,
			Devices:       []HostLANToolsDevice{},
			QuickServices: []HostLANQuickService{},
			Role:          creds.EffectiveRole(),
			CanWrite:      creds.EffectiveCanWrite(),
			Error:         fmt.Sprintf("解析局域网工具数据失败：%v", err),
		}
	}
	if parsed.Devices == nil {
		parsed.Devices = []HostLANToolsDevice{}
	}
	if parsed.QuickServices == nil {
		parsed.QuickServices = []HostLANQuickService{}
	}

	return HostLANToolsResponse{
		OK:             true,
		Devices:        parsed.Devices,
		QuickServices:  parsed.QuickServices,
		InstalledTools: installedTools,
		Role:           creds.EffectiveRole(),
		CanWrite:       creds.EffectiveCanWrite(),
	}
}

func (a *AppController) SendHostWOL(ctx context.Context, rawMAC string) (string, int, error) {
	a.mu.RLock()
	var creds *PairingCache
	if a.creds != nil {
		cp := *a.creds
		creds = &cp
	}
	a.mu.RUnlock()

	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return "", http.StatusUnauthorized, ErrLANToolsNotPaired
	}
	if !creds.EffectiveCanWrite() {
		return "", http.StatusForbidden, ErrLANToolsForbidden
	}
	mac, err := NormalizeAndValidateMAC(rawMAC)
	if err != nil {
		return "", http.StatusBadRequest, err
	}

	rc := NewRouterClientForCreds(*creds)
	endpoint := rc.baseURL() + "/api/host/wol"
	parsed, _, status, err := rc.doJSON(ctx, http.MethodPost, endpoint, creds.McpToken, map[string]any{
		"mac": mac,
	}, 6*time.Second)
	if err != nil {
		if status <= 0 {
			status = http.StatusBadGateway
		}
		return "", status, fmt.Errorf("远程开机请求失败：%w", err)
	}
	msg := firstString(nestedPayload(parsed), "message", "msg")
	if msg == "" {
		msg = firstString(parsed, "message", "msg")
	}
	if msg == "" {
		msg = fmt.Sprintf("已向设备 %s 发送远程开机唤醒包", mac)
	}
	return msg, http.StatusOK, nil
}

func (wp *WebPanelServer) handleToolsLan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, wp.app.FetchHostLANTools(ctx))
}

func (wp *WebPanelServer) handleToolsWOL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		MAC string `json:"mac"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	msg, status, err := wp.app.SendHostWOL(ctx, req.MAC)
	if err != nil {
		writeJSON(w, status, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": msg})
}

func (wp *WebPanelServer) handleToolsRDP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Target string `json:"target"`
		IP     string `json:"ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	raw := strings.TrimSpace(req.Target)
	if raw == "" {
		raw = strings.TrimSpace(req.IP)
	}
	target, bridged, localAddr, err := wp.app.LaunchRDPSmart(raw)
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
		"target":     target,
		"bridged":    bridged,
		"local_addr": localAddr,
		"message":    msg,
	})
}

func (wp *WebPanelServer) handleToolsOpenService(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req struct {
		Protocol string `json:"protocol"`
		Target   string `json:"target"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}
	opened, err := ValidateAndOpenLanService(req.Protocol, req.Target)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"target":  opened,
		"message": "已打开内网服务 " + opened,
	})
}
