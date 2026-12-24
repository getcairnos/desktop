package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	DefaultOnboardFirmwareManifestURL = "https://cairn-test-1251061640.cos.ap-guangzhou.myqcloud.com/firmware/manifest.json"
	onboardFlashSubdirName            = "cairn-flash"
	onboardFlashDownloadsSubdir       = "CairnOS-Firmware"
	onboardMaxFirmwareBytes           = 256 * 1024 * 1024 // 256 MiB safety cap
	onboardMaxManifestBytes           = 1 * 1024 * 1024   // 1 MiB safety cap
)

var (
	onboardDeviceModelRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)
	onboardBoardMatchRegex  = regexp.MustCompile(`^[a-z0-9][a-z0-9,._-]{1,63}$`)
)

// OnboardMCPToolNames returns the canonical names of the 11 onboarding MCP tools.
func OnboardMCPToolNames() []string {
	return []string{
		"onboard_net_inspect",
		"onboard_router_fingerprint",
		"onboard_firmware_fetch",
		"onboard_flash_cudy_stock",
		"onboard_flash_watch",
		"onboard_finalize_mcp",
		"onboard_post_setup_check",
		"onboard_progress",
		"onboard_env_audit",
		"onboard_diag_summary",
		"onboard_notify_user",
	}
}

type OnboardNICInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type"`   // "wifi" | "ethernet" | "usb"
	Status      string `json:"status"` // "up" | "down"
	IPv4        string `json:"ipv4,omitempty"`
	Gateway     string `json:"gateway,omitempty"`
	InternetOK  bool   `json:"internet_ok"`
}

type OnboardDirectRouterVerdict struct {
	DirectConnected          bool   `json:"direct_connected"`
	MatchedAdapter           string `json:"matched_adapter,omitempty"`
	MatchedAdapterIP         string `json:"matched_adapter_ip,omitempty"`
	TargetGateway            string `json:"target_gateway,omitempty"`
	DetectedStageHint        string `json:"detected_stage_hint,omitempty"`
	UpstreamModemConflict    bool   `json:"upstream_modem_conflict_risk"`
	RecommendedWiringMode    string `json:"recommended_wiring_mode"`
	Reason                   string `json:"reason"`
}

type OnboardNetInspectResult struct {
	OK                    bool                       `json:"ok"`
	Adapters              []OnboardNICInfo           `json:"adapters"`
	RefreshedEthernetNICs []string                   `json:"refreshed_ethernet_nics,omitempty"`
	DisconnectRisk        bool                       `json:"disconnect_risk"`
	DisconnectWarning     string                     `json:"disconnect_warning,omitempty"`
	DirectRouterVerdict   OnboardDirectRouterVerdict `json:"direct_router_verdict"`
}

type OnboardFingerprintResult struct {
	OK                   bool   `json:"ok"`
	GatewayIP            string `json:"gateway_ip"`
	Port                 int    `json:"port"`
	Stage                string `json:"stage"` // "cudy_stock" | "openwrt_clean" | "istoreos_easepi" | "cairnos_ready" | "unknown_http" | "unreachable"
	DeviceModel          string `json:"device_model,omitempty"`
	RawDeviceModel       string `json:"raw_device_model,omitempty"`
	CairnVersion         string `json:"cairn_version,omitempty"`
	Initialized          *bool  `json:"initialized,omitempty"`
	NeedsOnboarding      *bool  `json:"needs_onboarding,omitempty"`
	UsingInitialPasscode *bool  `json:"using_initial_passcode,omitempty"`
	HTTPStatus           int    `json:"http_status,omitempty"`
	Detail               string `json:"detail,omitempty"`
	Error                string `json:"error,omitempty"`
}

type OnboardFirmwareArtifactManifest struct {
	Version     string `json:"version,omitempty"`
	Type        string `json:"type,omitempty"`
	Filename    string `json:"filename"`
	URL         string `json:"url"`
	FallbackURL string `json:"fallback_url,omitempty"`
	SHA256      string `json:"sha256"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
}

type OnboardStockRecoveryManifest struct {
	Version      string `json:"version,omitempty"`
	Type         string `json:"type,omitempty"`
	Filename     string `json:"filename"`
	URL          string `json:"url"`
	FallbackURL  string `json:"fallback_url,omitempty"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes,omitempty"`
	TFTPFilename string `json:"tftp_filename,omitempty"`
	TFTPServerIP string `json:"tftp_server_ip,omitempty"`
	TFTPClientIP string `json:"tftp_client_ip,omitempty"`
}

type OnboardDeviceManifest struct {
	Status         string                           `json:"status"`
	DisplayName    string                           `json:"display_name"`
	FlashMode      string                           `json:"flash_mode"`
	BoardNameMatch string                           `json:"board_name_match,omitempty"`
	DefaultLANIP   string                           `json:"default_lan_ip,omitempty"`
	StockLANIP     string                           `json:"stock_lan_ip,omitempty"`
	OpenWrtLANIP   string                           `json:"openwrt_lan_ip,omitempty"`
	HasWiFi        bool                             `json:"has_wifi"`
	FallbackURL    string                           `json:"fallback_url,omitempty"`
	Intermediate   *OnboardFirmwareArtifactManifest `json:"intermediate,omitempty"`
	CairnOS        *OnboardFirmwareArtifactManifest `json:"cairnos,omitempty"`
	StockRecovery  *OnboardStockRecoveryManifest    `json:"stock_recovery,omitempty"`
}

type OnboardFirmwareManifest struct {
	SchemaVersion int                              `json:"schema_version"`
	UpdatedAt     string                           `json:"updated_at,omitempty"`
	Environment   string                           `json:"environment,omitempty"`
	Devices       map[string]OnboardDeviceManifest `json:"devices"`
}

type OnboardDownloadedFile struct {
	Role      string `json:"role"` // "intermediate" | "cairnos"
	Filename  string `json:"filename"`
	LocalPath string `json:"local_path"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
	Cached    bool   `json:"cached"`
	Version   string `json:"version,omitempty"`
	Type      string `json:"type,omitempty"`
}

type OnboardFirmwareFetchResult struct {
	OK                 bool                    `json:"ok"`
	DeviceModel        string                  `json:"device_model"`
	DisplayName        string                  `json:"display_name,omitempty"`
	Status             string                  `json:"status"` // "ready" | "coming_soon" | "error"
	FlashMode          string                  `json:"flash_mode,omitempty"`
	BoardNameMatch     string                  `json:"board_name_match,omitempty"`
	DefaultLANIP       string                  `json:"default_lan_ip,omitempty"`
	HasWiFi            bool                    `json:"has_wifi"`
	FallbackURL        string                  `json:"fallback_url,omitempty"`
	FlashDir           string                  `json:"flash_dir,omitempty"`
	CopyPastePath      string                  `json:"copy_paste_path,omitempty"`
	RevealedInExplorer bool                    `json:"revealed_in_explorer,omitempty"`
	Files              []OnboardDownloadedFile `json:"files,omitempty"`
	Message            string                  `json:"message,omitempty"`
	Error              string                  `json:"error,omitempty"`
}

type OnboardFlashWatchResult struct {
	OK                    bool                      `json:"ok"`
	Action                string                    `json:"action"` // "poll" | "install_tarball"
	GatewayIP             string                    `json:"gateway_ip,omitempty"`
	WatchStatus           string                    `json:"watch_status"` // "waiting_reboot" | "cudy_stock" | "openwrt_ready" | "istoreos_ready" | "cairnos_ready" | "tarball_installed" | "error"
	RefreshedEthernetNICs []string                  `json:"refreshed_ethernet_nics,omitempty"`
	Fingerprint           *OnboardFingerprintResult `json:"fingerprint,omitempty"`
	BoardName             string                    `json:"board_name,omitempty"`
	InstallSteps          []string                  `json:"install_steps,omitempty"`
	Message               string                    `json:"message,omitempty"`
	Error                 string                    `json:"error,omitempty"`
}

type OnboardFinalizeMcpResult struct {
	OK               bool     `json:"ok"`
	GatewayIP        string   `json:"gateway_ip"`
	RouterURL        string   `json:"router_url,omitempty"`
	ConnectionStatus string   `json:"connection_status,omitempty"`
	ReloadHint       string   `json:"reload_hint,omitempty"`
	ServerName       string   `json:"server_name"`
	ConfigPath       string   `json:"config_path,omitempty"`
	BackupPath       string   `json:"backup_path,omitempty"`
	Action           string   `json:"action,omitempty"`
	PairingMode      string   `json:"pairing_mode,omitempty"` // "cached" | "pair_code" | "web_approval"
	MaskedToken      string   `json:"masked_token,omitempty"`
	McpURLMasked     string   `json:"mcp_url_masked,omitempty"`
	NextSteps        []string `json:"next_steps,omitempty"`
	Error            string   `json:"error,omitempty"`
}

type OnboardPostSetupCheckResult struct {
	OK               bool     `json:"ok"`
	GatewayIP        string   `json:"gateway_ip"`
	Port             int      `json:"port"`
	RouterURL        string   `json:"router_url,omitempty"`
	PairedCacheFound bool     `json:"paired_cache_found"`
	MaskedToken      string   `json:"masked_token,omitempty"`
	SessionReachable bool     `json:"session_reachable"`
	CairnVersion     string   `json:"cairn_version,omitempty"`
	DeviceModel      string   `json:"device_model,omitempty"`
	NeedsOnboarding  *bool    `json:"needs_onboarding,omitempty"`
	HealthHTTPStatus int      `json:"health_http_status,omitempty"`
	HealthLevel      string   `json:"health_level,omitempty"`
	HealthHeadline   string   `json:"health_headline,omitempty"`
	HealthReasons    []string `json:"health_reasons,omitempty"`
	NetworkOK        bool     `json:"network_ok"`
	Summary          string   `json:"summary"`
	ReloadHint       string   `json:"reload_hint,omitempty"`
	Error            string   `json:"error,omitempty"`
}

type onboardSSHClient interface {
	Run(ctx context.Context, cmd string) (string, error)
	UploadFile(ctx context.Context, localPath, remotePath string) error
	Close() error
}

type pureGoOpenWrtSSHClient struct {
	client *ssh.Client
}

func dialOpenWrtSSH(ctx context.Context, host string, port int, user, password string) (onboardSSHClient, error) {
	if port <= 0 {
		port = 22
	}
	if strings.TrimSpace(user) == "" {
		user = "root"
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("TCP 连接 %s 失败: %w", addr, err)
	}
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{
			ssh.Password(password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				ans := make([]string, len(questions))
				for i := range questions {
					ans[i] = password
				}
				return ans, nil
			}),
		},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // RFC1918 local flashing LAN only
		Timeout:         10 * time.Second,
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("SSH 握手/认证失败 (%s@%s): %w", user, addr, err)
	}
	_ = rawConn.SetDeadline(time.Time{})
	return &pureGoOpenWrtSSHClient{client: ssh.NewClient(c, chans, reqs)}, nil
}

func (c *pureGoOpenWrtSSHClient) Run(ctx context.Context, cmd string) (string, error) {
	sess, err := c.client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = sess.Close()
		case <-done:
		}
	}()

	out, err := sess.CombinedOutput(cmd)
	if err != nil && ctx.Err() != nil {
		return string(out), fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	return string(out), err
}

func (c *pureGoOpenWrtSSHClient) UploadFile(ctx context.Context, localPath, remotePath string) error {
	f, err := os.Open(localPath)
	if err != nil {
		return fmt.Errorf("打开本地安装包失败: %w", err)
	}
	defer f.Close()

	sess, err := c.client.NewSession()
	if err != nil {
		return fmt.Errorf("创建 SSH 上传会话失败: %w", err)
	}
	defer sess.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = sess.Close()
		case <-done:
		}
	}()

	stdin, err := sess.StdinPipe()
	if err != nil {
		return fmt.Errorf("打开远端标准输入失败: %w", err)
	}
	var errBuf strings.Builder
	sess.Stderr = &errBuf

	// Only allow constant safe target paths /tmp/cairn-install.tar.gz or /tmp/cairn-install.run
	var remoteCmd string
	switch remotePath {
	case "/tmp/cairn-install.tar.gz":
		remoteCmd = "cat > /tmp/cairn-install.tar.gz"
	case "/tmp/cairn-install.run":
		remoteCmd = "cat > /tmp/cairn-install.run"
	default:
		return fmt.Errorf("安全限制：拒绝写入非受控远端路径 %q", remotePath)
	}
	if err := sess.Start(remoteCmd); err != nil {
		return fmt.Errorf("启动远端接收流失败: %w", err)
	}
	_, copyErr := io.Copy(stdin, f)
	closeErr := stdin.Close()
	waitErr := sess.Wait()
	if copyErr != nil {
		return fmt.Errorf("流式写入安装包失败: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("结束上传流失败: %w", closeErr)
	}
	if waitErr != nil {
		return fmt.Errorf("远端写入失败: %w (%s)", waitErr, strings.TrimSpace(errBuf.String()))
	}
	return nil
}

func (c *pureGoOpenWrtSSHClient) Close() error {
	if c == nil || c.client == nil {
		return nil
	}
	return c.client.Close()
}

// isExpectedSubnetSwitchSSHDisconnect returns true when `sh install.sh` has
// already reached the install/network-restart stage (ADR-068 / 192.168.123.1)
// and the SSH session drops without an exit status because the router switched
// its LAN IP and restarted networking.
func isExpectedSubnetSwitchSSHDisconnect(err error, output string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return false
	}
	isDisconnect := false
	var exitMissing *ssh.ExitMissingError
	if errors.As(err, &exitMissing) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		isDisconnect = true
	} else {
		low := strings.ToLower(err.Error())
		for _, needle := range []string{
			"eof",
			"connection reset",
			"use of closed network connection",
			"broken pipe",
			"wsarecv",
			"forcibly closed",
			"exited without exit status",
		} {
			if strings.Contains(low, needle) {
				isDisconnect = true
				break
			}
		}
	}
	if !isDisconnect {
		return false
	}
	up := strings.ToUpper(output)
	for _, marker := range []string{
		"[2/6]",
		"[3/6]",
		"[4/6]",
		"[5/6]",
		"[6/6]",
		"ADR-068",
		"192.168.123.1",
		"192.168.103.1",
		"CAIRNOS",
		"/ETC/INIT.D/NETWORK",
		"NETWORK RESTART",
		"REBOOT",
	} {
		if strings.Contains(up, marker) {
			return true
		}
	}
	return false
}

type onboardToolDeps struct {
	collectNICs          func(ctx context.Context) []OnboardNICInfo
	refreshDHCP          func(ctx context.Context, ethernetNames []string) []string
	lanTransport         http.RoundTripper // nil => &http.Transport{Proxy: nil}
	confirmClientFactory func(timeout time.Duration, localIP net.IP) *http.Client
	cosHTTPClient        *http.Client // nil => standard HTTPS client
	runCmd               func(ctx context.Context, name string, args ...string) (string, error)
	dialSSH              func(ctx context.Context, host string, port int, user, password string) (onboardSSHClient, error)
	revealInExplorer     func(path string) error
	pathsEnv             func() PathsEnv
	pairingPath          func() string
	flashBaseDir         func() string
	internalCacheDir     func() string
}

func defaultOnboardToolDeps() *onboardToolDeps {
	return &onboardToolDeps{
		collectNICs:      collectPhysicalNICsPlatform,
		refreshDHCP:      refreshEthernetDHCPPlatform,
		runCmd:           runHiddenCmd,
		dialSSH:          dialOpenWrtSSH,
		revealInExplorer: revealInExplorerPlatform,
		pathsEnv:         DefaultPathsEnv,
		pairingPath:      GetPairingCachePath,
	}
}

func defaultFlashBaseDir(env PathsEnv) string {
	if up := strings.TrimSpace(env.UserProfile); up != "" {
		downloadsDir := filepath.Join(up, "Downloads")
		if st, err := os.Stat(downloadsDir); err == nil && st.IsDir() {
			return filepath.Join(downloadsDir, onboardFlashDownloadsSubdir)
		}
	}
	return filepath.Join(os.TempDir(), onboardFlashSubdirName)
}

func (d *onboardToolDeps) resolvedFlashBaseDir() string {
	if d.flashBaseDir != nil {
		if p := strings.TrimSpace(d.flashBaseDir()); p != "" {
			return p
		}
	}
	var env PathsEnv
	if d.pathsEnv != nil {
		env = d.pathsEnv()
	} else {
		env = DefaultPathsEnv()
	}
	return defaultFlashBaseDir(env)
}

func (d *onboardToolDeps) allowedFlashBaseDirs() []string {
	var dirs []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		for _, existing := range dirs {
			if runtime.GOOS == "windows" {
				if strings.EqualFold(existing, clean) {
					return
				}
			} else if existing == clean {
				return
			}
		}
		dirs = append(dirs, clean)
	}
	if d.flashBaseDir != nil {
		add(d.flashBaseDir())
	}
	add(d.resolvedInternalFirmwareCacheBaseDir())
	if d.pathsEnv != nil {
		env := d.pathsEnv()
		if up := strings.TrimSpace(env.UserProfile); up != "" {
			add(filepath.Join(up, "Downloads", onboardFlashDownloadsSubdir))
		}
		add(filepath.Join(os.TempDir(), onboardFlashSubdirName))
	} else if d.flashBaseDir == nil {
		env := DefaultPathsEnv()
		if up := strings.TrimSpace(env.UserProfile); up != "" {
			add(filepath.Join(up, "Downloads", onboardFlashDownloadsSubdir))
		}
		add(filepath.Join(os.TempDir(), onboardFlashSubdirName))
	}
	return dirs
}

func newDirectLANDialer(timeout time.Duration, localIP net.IP) *net.Dialer {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 15 * time.Second,
	}
	if localIP != nil {
		if v4 := localIP.To4(); v4 != nil {
			dialer.LocalAddr = &net.TCPAddr{IP: v4}
		}
	}
	return dialer
}

func (d *onboardToolDeps) newDirectLANClient(timeout time.Duration) *http.Client {
	return d.newDirectLANClientWithLocalIP(timeout, nil)
}

func (d *onboardToolDeps) newDirectLANClientWithLocalIP(timeout time.Duration, localIP net.IP) *http.Client {
	var rt http.RoundTripper
	if d != nil {
		rt = d.lanTransport
	}
	if rt == nil {
		rt = &http.Transport{
			Proxy:       nil, // Strict anti-hijack: never route RFC1918 router probes through system HTTP_PROXY
			DialContext: newDirectLANDialer(timeout, localIP).DialContext,
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return http.ErrUseLastResponse
			}
			// Never follow redirects off RFC1918 private IPs (SSRF protection)
			if _, err := validateRFC1918IP(req.URL.Hostname()); err != nil {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

func (d *onboardToolDeps) getCOSClient() *http.Client {
	if d.cosHTTPClient != nil {
		return d.cosHTTPClient
	}
	return &http.Client{
		Timeout: 120 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("安全限制：下载重定向次数过多")
			}
			if _, err := validateHTTPSURL(req.URL.String()); err != nil {
				return fmt.Errorf("安全限制：禁止重定向至非 HTTPS 地址: %w", err)
			}
			return nil
		},
	}
}

// validateRFC1918IP strictly permits only IPv4 RFC1918 private addresses:
// 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16.
// Loopback, link-local, public IPs, hostnames, and URLs are all rejected.
func validateRFC1918IP(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("gateway_ip 不能为空")
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return "", fmt.Errorf("gateway_ip %q 不是合法 IPv4 地址", s)
	}
	v4 := ip.To4()
	if v4 == nil {
		return "", fmt.Errorf("gateway_ip %q 必须为 IPv4 地址", s)
	}
	is10 := v4[0] == 10
	is172 := v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31
	is192 := v4[0] == 192 && v4[1] == 168
	if !is10 && !is172 && !is192 {
		return "", fmt.Errorf("安全限制：仅允许探测 RFC1918 局域网私网 IP，已拒绝 %q", s)
	}
	return v4.String(), nil
}

func validateOnboardPort(port int) (int, error) {
	if port == 0 {
		return 80, nil
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("port %d 超出合法范围 (1-65535)", port)
	}
	return port, nil
}

func validateFlashFilePath(baseDir, rawPath string) (string, error) {
	return validateFlashFilePathInDirs([]string{baseDir}, rawPath)
}

func validateFlashFilePathInDirs(baseDirs []string, rawPath string) (string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("tarball_path 不能为空")
	}
	absTarget, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("解析文件路径失败: %w", err)
	}
	st, err := os.Stat(absTarget)
	if err != nil {
		return "", fmt.Errorf("目标固件文件不存在: %w", err)
	}
	if st.IsDir() {
		return "", errors.New("tarball_path 不能是目录")
	}

	// Resolve symlinks to block symlink escape outside allowed firmware directories
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", fmt.Errorf("解析目标文件真实路径失败: %w", err)
	}

	allowed := false
	resolvedBases := make([]string, 0, len(baseDirs))
	for _, baseDir := range baseDirs {
		if strings.TrimSpace(baseDir) == "" {
			continue
		}
		absBase, bErr := filepath.Abs(baseDir)
		if bErr != nil {
			continue
		}
		realBase, sErr := filepath.EvalSymlinks(absBase)
		if sErr != nil {
			realBase = absBase
		}
		resolvedBases = append(resolvedBases, realBase)
		if isPathWithinBaseDir(realBase, realTarget) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("安全限制：tarball_path 必须位于允许的固件目录内（%s）", strings.Join(resolvedBases, " 或 "))
	}
	low := strings.ToLower(realTarget)
	if !strings.HasSuffix(low, ".tar.gz") && !strings.HasSuffix(low, ".tgz") && !strings.HasSuffix(low, ".run") {
		return "", errors.New("tarball_path 必须为 .tar.gz、.tgz 或 .run 安装包")
	}
	return realTarget, nil
}

func isPathWithinBaseDir(baseDir, targetPath string) bool {
	baseClean := filepath.Clean(baseDir)
	targetClean := filepath.Clean(targetPath)
	if runtime.GOOS == "windows" {
		baseClean = strings.ToLower(baseClean)
		targetClean = strings.ToLower(targetClean)
	}
	rel, err := filepath.Rel(baseClean, targetClean)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

func evaluateDirectRouterVerdict(nics []OnboardNICInfo) OnboardDirectRouterVerdict {
	var wifiInternet, wiredInternet, usbInternet bool
	var upstreamModemConflict bool

	// Pass 1: Strict own-IPv4 check for direct router connection (anti-optical-modem misjudgment)
	for _, nic := range nics {
		if nic.Status != "up" {
			continue
		}
		if nic.InternetOK {
			switch nic.Type {
			case "wifi":
				wifiInternet = true
			case "usb":
				usbInternet = true
			default:
				wiredInternet = true
			}
		}
		if nic.Gateway == "192.168.1.1" && nic.InternetOK {
			upstreamModemConflict = true
		}
	}

	// Prioritize wired ethernet direct-connect matches over Wi-Fi
	checkDirect := func(onlyEthernet bool) (OnboardDirectRouterVerdict, bool) {
		for _, nic := range nics {
			if nic.Status != "up" || nic.IPv4 == "" {
				continue
			}
			if onlyEthernet && nic.Type != "ethernet" {
				continue
			}
			ip := nic.IPv4
			switch {
			case strings.HasPrefix(ip, "192.168.123.") && ip != "192.168.123.1":
				return OnboardDirectRouterVerdict{
					DirectConnected:       true,
					MatchedAdapter:        nic.Name,
					MatchedAdapterIP:      ip,
					TargetGateway:         "192.168.123.1",
					DetectedStageHint:     "cairnos_ready",
					UpstreamModemConflict: upstreamModemConflict,
					RecommendedWiringMode: "already_connected",
					Reason:                fmt.Sprintf("物理网卡 %q 自身 IPv4 为 %s，已直连成蹊 CairnOS 默认网段 (192.168.123.1)。", nic.Name, ip),
				}, true
			case strings.HasPrefix(ip, "192.168.10.") && ip != "192.168.10.1":
				return OnboardDirectRouterVerdict{
					DirectConnected:       true,
					MatchedAdapter:        nic.Name,
					MatchedAdapterIP:      ip,
					TargetGateway:         "192.168.10.1",
					DetectedStageHint:     "cudy_stock",
					UpstreamModemConflict: upstreamModemConflict,
					RecommendedWiringMode: "already_connected",
					Reason:                fmt.Sprintf("物理网卡 %q 自身 IPv4 为 %s，已直连原厂 Cudy 路由器 (192.168.10.1)。", nic.Name, ip),
				}, true
			case strings.HasPrefix(ip, "192.168.103.") && ip != "192.168.103.1":
				return OnboardDirectRouterVerdict{
					DirectConnected:       true,
					MatchedAdapter:        nic.Name,
					MatchedAdapterIP:      ip,
					TargetGateway:         "192.168.103.1",
					DetectedStageHint:     "cairnos_ready",
					UpstreamModemConflict: upstreamModemConflict,
					RecommendedWiringMode: "already_connected",
					Reason:                fmt.Sprintf("物理网卡 %q 自身 IPv4 为 %s，已直连成蹊 CairnOS 兼容网段 (192.168.103.1)。", nic.Name, ip),
				}, true
			case strings.HasPrefix(ip, "192.168.100.") && ip != "192.168.100.1":
				return OnboardDirectRouterVerdict{
					DirectConnected:       true,
					MatchedAdapter:        nic.Name,
					MatchedAdapterIP:      ip,
					TargetGateway:         "192.168.100.1",
					DetectedStageHint:     "istoreos_easepi",
					UpstreamModemConflict: upstreamModemConflict,
					RecommendedWiringMode: "already_connected",
					Reason:                fmt.Sprintf("物理网卡 %q 自身 IPv4 为 %s，已直连 EasePi / iStoreOS 默认网段 (192.168.100.1)。", nic.Name, ip),
				}, true
			case strings.HasPrefix(ip, "192.168.1.") && ip != "192.168.1.1":
				// Note: If ethernet is 192.168.1.x while Wi-Fi/USB is not the same, still flag upstream risk if internet_ok
				return OnboardDirectRouterVerdict{
					DirectConnected:       true,
					MatchedAdapter:        nic.Name,
					MatchedAdapterIP:      ip,
					TargetGateway:         "192.168.1.1",
					DetectedStageHint:     "openwrt_clean",
					UpstreamModemConflict: upstreamModemConflict,
					RecommendedWiringMode: "already_connected",
					Reason:                fmt.Sprintf("物理网卡 %q 自身 IPv4 为 %s，处于 192.168.1.x 直连段；请紧接着调用 onboard_router_fingerprint(192.168.1.1) 确认是否为纯净 OpenWrt 而非上级光猫。", nic.Name, ip),
				}, true
			}
		}
		return OnboardDirectRouterVerdict{}, false
	}

	if v, ok := checkDirect(true); ok {
		return v
	}
	if v, ok := checkDirect(false); ok {
		return v
	}

	mode := "dual_network_isolation"
	reason := "当前物理网卡均未处于待刷路由器直连网段（192.168.123.x / 192.168.10.x / 192.168.1.x / 192.168.103.x / 192.168.100.x），严禁跨网段探测上级光猫。"
	switch {
	case wifiInternet:
		mode = "dual_network_isolation"
		reason += " 检测到 Wi-Fi 已正常联网，推荐走【双网隔离法】：保持 Wi-Fi 不断开，网线直连电脑网口与路由器 LAN 口。"
	case wiredInternet && !upstreamModemConflict:
		mode = "daisy_chain_wan_lan"
		reason += " 检测到有线已联网且默认网关非 192.168.1.1，推荐走【串接不断网法】：原网线插路由器 WAN 口，新网线连路由器 LAN 口与电脑。"
	case usbInternet:
		mode = "dual_network_isolation"
		reason += " 检测到 USB 网络共享已联网，推荐保持 USB 联网并用网线直连电脑网口与路由器 LAN 口。"
	default:
		mode = "usb_tether_or_wifi_isolation"
		if upstreamModemConflict {
			reason += " 当前默认网关为 192.168.1.1（与过渡固件同网段），推荐先连 Wi-Fi 或手机 USB 网络共享保持在线，再直连路由器 LAN 口。"
		} else {
			reason += " 请先确认本机联网通道，再使用网线直连路由器 LAN 口。"
		}
	}

	return OnboardDirectRouterVerdict{
		DirectConnected:       false,
		UpstreamModemConflict: upstreamModemConflict,
		RecommendedWiringMode: mode,
		Reason:                reason,
	}
}

// evaluateDisconnectRisk warns when the host ONLY has wired Ethernet internet
// without an active Wi-Fi or USB hotspot fallback, so unplugging Ethernet will
// interrupt the live WorkBuddy conversation.
func evaluateDisconnectRisk(nics []OnboardNICInfo) (bool, string) {
	var wiredInternet, wifiInternet, usbInternet bool
	for _, nic := range nics {
		if nic.Status != "up" || !nic.InternetOK {
			continue
		}
		switch nic.Type {
		case "wifi":
			wifiInternet = true
		case "usb":
			usbInternet = true
		default:
			wiredInternet = true
		}
	}
	if wiredInternet && !wifiInternet && !usbInternet {
		return true, "当前电脑仅靠有线网口上网，无活跃 Wi-Fi 或手机 USB 热点兜底；直接拔插网线会导致当前对话临时断线。建议先连手机热点或 Wi-Fi，再拔插路由器网线。"
	}
	return false, ""
}

// Tool 1: onboard_net_inspect
func (d *onboardToolDeps) runNetInspect(ctx context.Context, refreshDHCP bool) OnboardNetInspectResult {
	nics := d.collectNICs(ctx)
	var refreshed []string
	if refreshDHCP {
		ethNames := make([]string, 0, len(nics))
		for _, nic := range nics {
			if nic.Type == "ethernet" {
				ethNames = append(ethNames, nic.Name)
			}
		}
		if len(ethNames) > 0 {
			refreshed = d.refreshDHCP(ctx, ethNames)
			nics = d.collectNICs(ctx)
		}
	}
	verdict := evaluateDirectRouterVerdict(nics)
	disconnectRisk, disconnectWarning := evaluateDisconnectRisk(nics)
	return OnboardNetInspectResult{
		OK:                    true,
		Adapters:              nics,
		RefreshedEthernetNICs: refreshed,
		DisconnectRisk:        disconnectRisk,
		DisconnectWarning:     disconnectWarning,
		DirectRouterVerdict:   verdict,
	}
}

func normalizeCairnDeviceModel(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.Contains(low, "tr3600"):
		return "cudy_tr3600_v1"
	case strings.Contains(low, "tr3000"):
		return "cudy_tr3000_256mb_v1"
	case strings.Contains(low, "easepi") && (strings.Contains(low, "r1") || strings.Contains(low, "easepi-r1") || strings.Contains(low, "easepi_r1")):
		return "linkease_easepi_r1"
	case strings.Contains(low, "linkease,easepi"):
		return "linkease_easepi_r1"
	default:
		return ""
	}
}

// Tool 2: onboard_router_fingerprint
func (d *onboardToolDeps) runRouterFingerprint(ctx context.Context, gatewayIP string, port int) OnboardFingerprintResult {
	cleanIP, err := validateRFC1918IP(gatewayIP)
	if err != nil {
		return OnboardFingerprintResult{
			OK:        false,
			GatewayIP: strings.TrimSpace(gatewayIP),
			Stage:     "error",
			Error:     err.Error(),
		}
	}
	cleanPort, err := validateOnboardPort(port)
	if err != nil {
		return OnboardFingerprintResult{
			OK:        false,
			GatewayIP: cleanIP,
			Port:      port,
			Stage:     "error",
			Error:     err.Error(),
		}
	}

	baseURL := RouterBaseURL(cleanIP, cleanPort)
	client := d.newDirectLANClient(4 * time.Second)

	// Step 1: Probe CairnOS /api/session
	sessionReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/session", nil)
	if err == nil {
		sessionReq.Header.Set("Accept", "application/json")
		if resp, doErr := client.Do(sessionReq); doErr == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var parsed map[string]any
				if json.Unmarshal(stripUTF8BOM(raw), &parsed) == nil && parsed != nil {
					_, hasNeedsOnboard := parsed["needs_onboarding"]
					_, hasAuthEnabled := parsed["auth_enabled"]
					brandMap, _ := parsed["brand"].(map[string]any)
					brandName := ""
					if brandMap != nil {
						brandName = firstString(brandMap, "short_name", "product_name")
					}
					if hasNeedsOnboard || hasAuthEnabled || strings.EqualFold(brandName, "cairn") {
						rawModel := firstString(parsed, "device_model")
						ver := firstString(parsed, "version")
						var needsOnboardPtr, initPtr, initPassPtr *bool
						if b, ok := parsed["needs_onboarding"].(bool); ok {
							nb := b
							ib := !b
							needsOnboardPtr = &nb
							initPtr = &ib
						}
						if b, ok := parsed["using_initial_passcode"].(bool); ok {
							pb := b
							initPassPtr = &pb
						}
						return OnboardFingerprintResult{
							OK:                   true,
							GatewayIP:            cleanIP,
							Port:                 cleanPort,
							Stage:                "cairnos_ready",
							DeviceModel:          normalizeCairnDeviceModel(rawModel),
							RawDeviceModel:       rawModel,
							CairnVersion:         ver,
							Initialized:          initPtr,
							NeedsOnboarding:      needsOnboardPtr,
							UsingInitialPasscode: initPassPtr,
							HTTPStatus:           resp.StatusCode,
							Detail:               "检测到成蹊 CairnOS 管理接口 /api/session 正常响应",
						}
					}
				}
			}
		}
	}

	// Step 2: Probe root page / to fingerprint Cudy Stock / iStoreOS EasePi / Clean OpenWrt
	rootReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/", nil)
	if err != nil {
		return OnboardFingerprintResult{
			OK:        false,
			GatewayIP: cleanIP,
			Port:      cleanPort,
			Stage:     "error",
			Error:     err.Error(),
		}
	}
	resp, err := client.Do(rootReq)
	if err != nil {
		return OnboardFingerprintResult{
			OK:        true,
			GatewayIP: cleanIP,
			Port:      cleanPort,
			Stage:     "unreachable",
			Detail:    fmt.Sprintf("目标网关 %s 暂不可达（可能仍在重启或未直连）: %v", baseURL, err),
		}
	}
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	resp.Body.Close()

	finalPath := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalPath = resp.Request.URL.Path
	}
	parts := []string{
		finalPath,
		resp.Header.Get("Location"),
		resp.Header.Get("Server"),
		resp.Header.Get("Set-Cookie"),
		string(bodyBytes),
	}

	// Follow at most 1 same-origin <meta http-equiv="refresh" content="...; url=..."> hop
	// (Cudy stock root "/" returns HTTP 200 with meta refresh to cgi-bin/luci/).
	if metaTarget := extractMetaRefreshSameOriginURL(resp.Request, baseURL, string(bodyBytes)); metaTarget != "" {
		if metaReq, mErr := http.NewRequestWithContext(ctx, http.MethodGet, metaTarget, nil); mErr == nil {
			if metaResp, dErr := client.Do(metaReq); dErr == nil {
				metaBody, _ := io.ReadAll(io.LimitReader(metaResp.Body, 32*1024))
				metaResp.Body.Close()
				if metaResp.Request != nil && metaResp.Request.URL != nil {
					parts = append(parts, metaResp.Request.URL.Path)
				}
				parts = append(parts,
					metaResp.Header.Get("Location"),
					metaResp.Header.Get("Server"),
					metaResp.Header.Get("Set-Cookie"),
					string(metaBody),
				)
			}
		}
	}

	combined := strings.ToLower(strings.Join(parts, "\n"))

	hasIStoreOS := strings.Contains(combined, "istoreos") ||
		strings.Contains(combined, "/admin/quickstart") ||
		strings.Contains(combined, "istoreos-theme") ||
		(strings.Contains(combined, "linkease") && strings.Contains(combined, "istore"))
	hasEasePi := strings.Contains(combined, "easepi") || strings.Contains(combined, "linkease")
	hasPureOpenWrt := strings.Contains(combined, "powered by luci") ||
		strings.Contains(combined, "openwrt.org") ||
		strings.Contains(combined, "openwrt 2") ||
		strings.Contains(combined, "luci-static/bootstrap")
	hasCudyStockMarker := strings.Contains(combined, "luci-static/cudy") ||
		strings.Contains(combined, "luci-static/light") ||
		strings.Contains(combined, "cudyos") ||
		strings.Contains(combined, "cudy.com") ||
		(!hasPureOpenWrt && (strings.Contains(combined, "cudy router") ||
			strings.Contains(combined, "cudy_tr3000") ||
			strings.Contains(combined, "cudy_tr3600") ||
			strings.Contains(combined, "cudy tr3000") ||
			strings.Contains(combined, "cudy tr3600") ||
			strings.Contains(combined, "cudy")))

	detectedModel := normalizeCairnDeviceModel(combined)
	if detectedModel == "" && hasEasePi {
		detectedModel = "linkease_easepi_r1"
	}

	switch {
	case hasIStoreOS || (hasEasePi && !hasPureOpenWrt):
		return OnboardFingerprintResult{
			OK:          true,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			Stage:       "istoreos_easepi",
			DeviceModel: detectedModel,
			HTTPStatus:  resp.StatusCode,
			Detail:      "检测到 iStoreOS / EasePi 固件管理界面",
		}
	case hasCudyStockMarker || ((strings.Contains(combined, "tr3600") || strings.Contains(combined, "tr3000")) && !hasPureOpenWrt) || (cleanIP == "192.168.10.1" && !hasPureOpenWrt && (resp.StatusCode < 300 || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden)):
		detail := "检测到 Cudy 原厂固件管理界面"
		switch detectedModel {
		case "cudy_tr3000_256mb_v1":
			detail = "检测到 Cudy TR3000 原厂固件管理界面"
		case "cudy_tr3600_v1":
			detail = "检测到 Cudy TR3600 原厂固件管理界面"
		}
		return OnboardFingerprintResult{
			OK:          true,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			Stage:       "cudy_stock",
			DeviceModel: detectedModel,
			HTTPStatus:  resp.StatusCode,
			Detail:      detail,
		}
	case hasPureOpenWrt:
		detail := "检测到纯净 OpenWrt / LuCI 管理界面"
		if detectedModel == "linkease_easepi_r1" {
			detail = "检测到 EasePi R1 纯净 OpenWrt / LuCI 管理界面"
		} else if detectedModel == "cudy_tr3000_256mb_v1" {
			detail = "检测到 Cudy TR3000 纯净 OpenWrt / LuCI 管理界面"
		} else if detectedModel == "cudy_tr3600_v1" {
			detail = "检测到 Cudy TR3600 纯净 OpenWrt / LuCI 管理界面"
		}
		return OnboardFingerprintResult{
			OK:          true,
			GatewayIP:   cleanIP,
			Port:        cleanPort,
			Stage:       "openwrt_clean",
			DeviceModel: detectedModel,
			HTTPStatus:  resp.StatusCode,
			Detail:      detail,
		}
	default:
		return OnboardFingerprintResult{
			OK:         true,
			GatewayIP:  cleanIP,
			Port:       cleanPort,
			Stage:      "unknown_http",
			HTTPStatus: resp.StatusCode,
			Detail:     fmt.Sprintf("目标 %s 返回 HTTP %d，但未匹配已知路由器指纹", baseURL, resp.StatusCode),
		}
	}
}

var (
	metaTagRegex        = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	metaHttpEquivRegex  = regexp.MustCompile(`(?is)\bhttp-equiv\s*=\s*(?:"refresh"|'refresh'|refresh\b)`)
	metaContentAttrRe   = regexp.MustCompile(`(?is)\bcontent\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	metaRefreshURLRegex = regexp.MustCompile(`(?is)\burl\s*=\s*(?:'([^']+)'|"([^"]+)"|([^;\s"']+))`)
)

// extractMetaRefreshSameOriginURL parses <meta http-equiv="refresh" content="0; url=...">
// and returns the resolved URL only if it stays strictly on the same origin as baseURL.
func extractMetaRefreshSameOriginURL(req *http.Request, baseURL, htmlBody string) string {
	base, err := url.Parse(strings.TrimRight(baseURL, "/") + "/")
	if err != nil {
		return ""
	}
	if req != nil && req.URL != nil {
		base = req.URL
	}
	for _, tag := range metaTagRegex.FindAllString(htmlBody, 8) {
		if !metaHttpEquivRegex.MatchString(tag) {
			continue
		}
		cm := metaContentAttrRe.FindStringSubmatch(tag)
		if len(cm) < 4 {
			continue
		}
		content := cm[1]
		if content == "" {
			content = cm[2]
		}
		if content == "" {
			content = cm[3]
		}
		um := metaRefreshURLRegex.FindStringSubmatch(content)
		if len(um) < 4 {
			continue
		}
		rawTarget := strings.TrimSpace(um[1])
		if rawTarget == "" {
			rawTarget = strings.TrimSpace(um[2])
		}
		if rawTarget == "" {
			rawTarget = strings.TrimSpace(um[3])
		}
		if rawTarget == "" {
			continue
		}
		rel, pErr := url.Parse(rawTarget)
		if pErr != nil {
			continue
		}
		resolved := base.ResolveReference(rel)
		if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) {
			return ""
		}
		if resolved.String() == base.String() {
			return ""
		}
		return resolved.String()
	}
	return ""
}

func validateHTTPSURL(raw string) (string, error) {
	uStr := strings.TrimSpace(raw)
	u, err := url.Parse(uStr)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("无效 URL: %q", uStr)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("安全限制：仅允许 HTTPS 下载源，已拒绝 %q", uStr)
	}
	return uStr, nil
}

func onboardComputeFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (d *onboardToolDeps) downloadAndVerifyArtifact(ctx context.Context, destDir, role string, art *OnboardFirmwareArtifactManifest) (OnboardDownloadedFile, error) {
	if art == nil {
		return OnboardDownloadedFile{}, errors.New("artifact manifest is nil")
	}
	expectedHash := strings.ToLower(strings.TrimSpace(art.SHA256))
	if decoded, decErr := hex.DecodeString(expectedHash); decErr != nil || len(decoded) != sha256.Size {
		return OnboardDownloadedFile{}, fmt.Errorf("%s 缺少合法 64 位十六进制 SHA-256 校验值，已中止下载", role)
	}
	rawName := strings.TrimSpace(art.Filename)
	if rawName == "" || rawName == "." || rawName == ".." || strings.Contains(rawName, "..") || strings.ContainsAny(rawName, `/\`) || filepath.Base(rawName) != rawName {
		return OnboardDownloadedFile{}, fmt.Errorf("%s 文件名非法（禁止路径分隔符或遍历）: %q", role, art.Filename)
	}
	safeName := rawName
	dlURL, err := validateHTTPSURL(art.URL)
	if err != nil {
		return OnboardDownloadedFile{}, fmt.Errorf("%s 下载地址非法: %w", role, err)
	}

	destPath := filepath.Join(destDir, safeName)
	if !isPathWithinBaseDir(destDir, destPath) {
		return OnboardDownloadedFile{}, fmt.Errorf("目标路径越界: %s", destPath)
	}

	// Reuse existing cached file ONLY if SHA-256 matches exactly
	if fileExists(destPath) {
		gotHash, gotSize, hashErr := onboardComputeFileSHA256(destPath)
		if hashErr == nil && strings.EqualFold(gotHash, expectedHash) {
			return OnboardDownloadedFile{
				Role:      role,
				Filename:  safeName,
				LocalPath: destPath,
				SHA256:    gotHash,
				SizeBytes: gotSize,
				Cached:    true,
				Version:   art.Version,
				Type:      art.Type,
			}, nil
		}
		// Existing file hash mismatch: remove stale/corrupt file immediately
		_ = os.Remove(destPath)
	}

	urls := []string{dlURL}
	if fb := strings.TrimSpace(art.FallbackURL); fb != "" && !strings.EqualFold(fb, dlURL) {
		if validFB, fbErr := validateHTTPSURL(fb); fbErr == nil {
			urls = append(urls, validFB)
		}
	}

	var lastErr error
	for idx, curURL := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, curURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		resp, err := d.getCOSClient().Do(req)
		if err != nil {
			lastErr = fmt.Errorf("下载 %s 失败: %w", safeName, err)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			lastErr = fmt.Errorf("下载 %s 返回 HTTP %d", safeName, resp.StatusCode)
			continue
		}

		partPath := destPath + ".part"
		_ = os.Remove(partPath)
		f, err := os.OpenFile(partPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
		if err != nil {
			resp.Body.Close()
			return OnboardDownloadedFile{}, fmt.Errorf("创建临时文件失败: %w", err)
		}

		h := sha256.New()
		limited := io.LimitReader(resp.Body, onboardMaxFirmwareBytes+1)
		written, copyErr := io.Copy(io.MultiWriter(f, h), limited)
		closeErr := f.Close()
		resp.Body.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(partPath)
			if copyErr != nil {
				lastErr = fmt.Errorf("写入 %s 失败: %w", safeName, copyErr)
			} else {
				lastErr = fmt.Errorf("关闭 %s 失败: %w", safeName, closeErr)
			}
			continue
		}
		if written > onboardMaxFirmwareBytes {
			_ = os.Remove(partPath)
			lastErr = fmt.Errorf("文件 %s 超出安全大小上限 (%d bytes)", safeName, onboardMaxFirmwareBytes)
			continue
		}

		gotHash := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(gotHash, expectedHash) {
			// Mandatory: delete mismatched file immediately
			_ = os.Remove(partPath)
			_ = os.Remove(destPath)
			lastErr = fmt.Errorf("SHA-256 校验失败（已自动删除异常文件）：期望 %s，实际 %s", expectedHash, gotHash)
			if idx+1 < len(urls) {
				continue
			}
			return OnboardDownloadedFile{}, lastErr
		}

		if err := atomicReplaceFile(partPath, destPath); err != nil {
			_ = os.Remove(partPath)
			return OnboardDownloadedFile{}, fmt.Errorf("落盘 %s 失败: %w", safeName, err)
		}

		return OnboardDownloadedFile{
			Role:      role,
			Filename:  safeName,
			LocalPath: destPath,
			SHA256:    gotHash,
			SizeBytes: written,
			Cached:    false,
			Version:   art.Version,
			Type:      art.Type,
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("下载 %s 失败", safeName)
	}
	return OnboardDownloadedFile{}, lastErr
}

// Tool 3: onboard_firmware_fetch
func (d *onboardToolDeps) runFirmwareFetch(ctx context.Context, deviceModel, manifestURL string, revealInExplorer bool) OnboardFirmwareFetchResult {
	model := strings.ToLower(strings.TrimSpace(deviceModel))
	if !onboardDeviceModelRegex.MatchString(model) {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("不支持或非法的 device_model %q（示例: cudy_tr3600_v1）", deviceModel),
		}
	}
	mURL := strings.TrimSpace(manifestURL)
	if mURL == "" {
		mURL = DefaultOnboardFirmwareManifestURL
	}
	mURL, err := validateHTTPSURL(mURL)
	if err != nil {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       err.Error(),
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mURL, nil)
	if err != nil {
		return OnboardFirmwareFetchResult{OK: false, DeviceModel: model, Status: "error", Error: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := d.getCOSClient().Do(req)
	if err != nil {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("拉取固件清单失败: %v", err),
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("拉取固件清单返回 HTTP %d", resp.StatusCode),
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, onboardMaxManifestBytes))
	if err != nil {
		return OnboardFirmwareFetchResult{OK: false, DeviceModel: model, Status: "error", Error: err.Error()}
	}

	var manifest OnboardFirmwareManifest
	if err := json.Unmarshal(stripUTF8BOM(raw), &manifest); err != nil {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("固件清单 JSON 解析失败: %v", err),
		}
	}
	dev, ok := manifest.Devices[model]
	if !ok {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("固件清单中未找到机型 %q", model),
		}
	}

	if strings.EqualFold(strings.TrimSpace(dev.Status), "coming_soon") {
		return OnboardFirmwareFetchResult{
			OK:             true,
			DeviceModel:    model,
			DisplayName:    dev.DisplayName,
			Status:         "coming_soon",
			FlashMode:      dev.FlashMode,
			BoardNameMatch: dev.BoardNameMatch,
			DefaultLANIP:   dev.DefaultLANIP,
			HasWiFi:        dev.HasWiFi,
			FallbackURL:    dev.FallbackURL,
			Message:        fmt.Sprintf("%s 正式可出货固件正在筹备中（coming_soon），暂不执行自动刷机；可关注官方发布页获取最新进度。", firstNonEmptyStr(dev.DisplayName, model)),
		}
	}

	flashDir := filepath.Join(d.resolvedFlashBaseDir(), model)
	if err := os.MkdirAll(flashDir, 0755); err != nil {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			Status:      "error",
			Error:       fmt.Sprintf("创建固件缓存目录失败: %v", err),
		}
	}

	var files []OnboardDownloadedFile
	if dev.Intermediate != nil {
		fInfo, dlErr := d.downloadAndVerifyArtifact(ctx, flashDir, "intermediate", dev.Intermediate)
		if dlErr != nil {
			return OnboardFirmwareFetchResult{
				OK:          false,
				DeviceModel: model,
				DisplayName: dev.DisplayName,
				Status:      "error",
				FlashMode:   dev.FlashMode,
				FlashDir:    flashDir,
				Error:       dlErr.Error(),
			}
		}
		files = append(files, fInfo)
	}
	if dev.CairnOS != nil {
		cairnDestDir := flashDir
		if dev.Intermediate != nil {
			// Two-step flash mode (e.g. Cudy TR3600): store background scp .tar.gz in internal cache
			// so user-visible Downloads\CairnOS-Firmware\<model>\ only contains the single .bin transition image.
			cairnDestDir = filepath.Join(d.resolvedInternalFirmwareCacheBaseDir(), model)
			if err := os.MkdirAll(cairnDestDir, 0755); err != nil {
				return OnboardFirmwareFetchResult{
					OK:          false,
					DeviceModel: model,
					DisplayName: dev.DisplayName,
					Status:      "error",
					FlashMode:   dev.FlashMode,
					FlashDir:    flashDir,
					Error:       fmt.Sprintf("创建内部固件缓存目录失败: %v", err),
				}
			}
			// Clean up any stale .tar.gz previously downloaded into user-visible Downloads folder
			if staleName := strings.TrimSpace(dev.CairnOS.Filename); staleName != "" && filepath.Base(staleName) == staleName {
				stalePath := filepath.Join(flashDir, staleName)
				if isPathWithinBaseDir(flashDir, stalePath) {
					_ = os.Remove(stalePath)
				}
			}
		}
		fInfo, dlErr := d.downloadAndVerifyArtifact(ctx, cairnDestDir, "cairnos", dev.CairnOS)
		if dlErr != nil {
			return OnboardFirmwareFetchResult{
				OK:          false,
				DeviceModel: model,
				DisplayName: dev.DisplayName,
				Status:      "error",
				FlashMode:   dev.FlashMode,
				FlashDir:    flashDir,
				Error:       dlErr.Error(),
			}
		}
		files = append(files, fInfo)
	}
	if len(files) == 0 {
		return OnboardFirmwareFetchResult{
			OK:          false,
			DeviceModel: model,
			DisplayName: dev.DisplayName,
			Status:      "error",
			Error:       "清单中该机型未配置可下载的固件条目",
		}
	}
	d.saveOnboardManifestSidecar(model, dev)

	copyPastePath := files[0].LocalPath
	revealed := false
	if revealInExplorer && copyPastePath != "" {
		revealFn := d.revealInExplorer
		if revealFn == nil {
			revealFn = revealInExplorerPlatform
		}
		absDir, _ := filepath.Abs(flashDir)
		realDir, errDir := filepath.EvalSymlinks(absDir)
		if errDir != nil {
			realDir = absDir
		}
		absTarget, _ := filepath.Abs(copyPastePath)
		if realTarget, errTarget := filepath.EvalSymlinks(absTarget); errTarget == nil && isPathWithinBaseDir(realDir, realTarget) {
			if rErr := revealFn(realTarget); rErr == nil {
				revealed = true
			}
		}
	}

	return OnboardFirmwareFetchResult{
		OK:                 true,
		DeviceModel:        model,
		DisplayName:        dev.DisplayName,
		Status:             "ready",
		FlashMode:          dev.FlashMode,
		BoardNameMatch:     dev.BoardNameMatch,
		DefaultLANIP:       dev.DefaultLANIP,
		HasWiFi:            dev.HasWiFi,
		FallbackURL:        dev.FallbackURL,
		FlashDir:           flashDir,
		CopyPastePath:      copyPastePath,
		RevealedInExplorer: revealed,
		Files:              files,
		Message:            fmt.Sprintf("已下载并强校验通过 %d 份固件文件（%s），可直接复制 copy_paste_path 粘贴上传。", len(files), flashDir),
	}
}

// Tool 4: onboard_flash_watch
func (d *onboardToolDeps) runFlashWatch(ctx context.Context, action, gatewayIP string, port int, refreshDHCP bool, tarballPath, expectedBoardMatch string) OnboardFlashWatchResult {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		act = "poll"
	}

	switch act {
	case "poll":
		var refreshed []string
		targetIP := strings.TrimSpace(gatewayIP)
		if refreshDHCP || targetIP == "" {
			netRes := d.runNetInspect(ctx, refreshDHCP)
			refreshed = netRes.RefreshedEthernetNICs
			if targetIP == "" && netRes.DirectRouterVerdict.DirectConnected {
				targetIP = netRes.DirectRouterVerdict.TargetGateway
			}
		}
		if targetIP == "" {
			return OnboardFlashWatchResult{
				OK:                    true,
				Action:                "poll",
				WatchStatus:           "waiting_reboot",
				RefreshedEthernetNICs: refreshed,
				Message:               "暂未检测到直连待刷路由器网段，路由器可能仍在重启中。",
			}
		}
		fp := d.runRouterFingerprint(ctx, targetIP, port)
		if !fp.OK {
			return OnboardFlashWatchResult{
				OK:          false,
				Action:      "poll",
				GatewayIP:   targetIP,
				WatchStatus: "error",
				Error:       fp.Error,
			}
		}
		watchStatus := "waiting_reboot"
		switch fp.Stage {
		case "cairnos_ready":
			watchStatus = "cairnos_ready"
		case "openwrt_clean":
			watchStatus = "openwrt_ready"
		case "cudy_stock":
			watchStatus = "cudy_stock"
		case "istoreos_easepi":
			watchStatus = "istoreos_ready"
		default:
			watchStatus = "waiting_reboot"
		}
		return OnboardFlashWatchResult{
			OK:                    true,
			Action:                "poll",
			GatewayIP:             fp.GatewayIP,
			WatchStatus:           watchStatus,
			RefreshedEthernetNICs: refreshed,
			Fingerprint:           &fp,
			Message:               fp.Detail,
		}

	case "install_tarball", "install_run":
		cleanIP, err := validateRFC1918IP(gatewayIP)
		if err != nil {
			return OnboardFlashWatchResult{OK: false, Action: act, WatchStatus: "error", Error: err.Error()}
		}
		validTarball, err := validateFlashFilePathInDirs(d.allowedFlashBaseDirs(), tarballPath)
		if err != nil {
			return OnboardFlashWatchResult{OK: false, Action: act, GatewayIP: cleanIP, WatchStatus: "error", Error: err.Error()}
		}
		boardMatch := strings.ToLower(strings.TrimSpace(expectedBoardMatch))
		if boardMatch == "" {
			boardMatch = "cudy,tr3600"
		}
		if !onboardBoardMatchRegex.MatchString(boardMatch) {
			return OnboardFlashWatchResult{
				OK:          false,
				Action:      act,
				GatewayIP:   cleanIP,
				WatchStatus: "error",
				Error:       fmt.Sprintf("非法的 expected_board_match %q", expectedBoardMatch),
			}
		}

		steps := []string{}
		isRunInstaller := act == "install_run" || strings.HasSuffix(strings.ToLower(validTarball), ".run")
		remoteTarballPath := "/tmp/cairn-install.tar.gz"
		remoteInstallCmd := "rm -rf /tmp/cairn-install && mkdir -p /tmp/cairn-install && tar -xzf /tmp/cairn-install.tar.gz -C /tmp/cairn-install && cd /tmp/cairn-install && sh install.sh"
		if isRunInstaller {
			remoteTarballPath = "/tmp/cairn-install.run"
			remoteInstallCmd = "trap 'rm -f /tmp/cairn-install.run' EXIT; chmod +x /tmp/cairn-install.run && sh /tmp/cairn-install.run"
		}

		// Prefer pure-Go golang.org/x/crypto/ssh (avoids Windows external ssh.exe BatchMode exit 255 on empty-password Dropbear).
		// Legacy runCmd path is only used when unit tests inject a custom runCmd mock without dialSSH.
		usePureGoSSH := d.dialSSH != nil || d.runCmd == nil
		if usePureGoSSH {
			dialFn := d.dialSSH
			if dialFn == nil {
				dialFn = dialOpenWrtSSH
			}
			sshCli, dialErr := dialFn(ctx, cleanIP, 22, "root", "")
			if dialErr != nil {
				return OnboardFlashWatchResult{
					OK:          false,
					Action:      act,
					GatewayIP:   cleanIP,
					WatchStatus: "error",
					Error:       fmt.Sprintf("纯 Go SSH 连接 %s:22 失败，已中止安装: %v", cleanIP, dialErr),
				}
			}
			defer sshCli.Close()

			// Step 1: Verify /tmp/sysinfo/board_name matches expected device board
			boardOut, err := sshCli.Run(ctx, "cat /tmp/sysinfo/board_name")
			if err != nil {
				return OnboardFlashWatchResult{
					OK:          false,
					Action:      act,
					GatewayIP:   cleanIP,
					WatchStatus: "error",
					Error:       fmt.Sprintf("SSH 读取 /tmp/sysinfo/board_name 失败，已中止安装: %v (%s)", err, strings.TrimSpace(boardOut)),
				}
			}
			boardName := strings.TrimSpace(boardOut)
			if !strings.Contains(strings.ToLower(boardName), boardMatch) {
				return OnboardFlashWatchResult{
					OK:          false,
					Action:      act,
					GatewayIP:   cleanIP,
					WatchStatus: "error",
					BoardName:   boardName,
					Error:       fmt.Sprintf("板型校验失败（已安全中止）：期望包含 %q，实际读取到 %q", boardMatch, boardName),
				}
			}
			steps = append(steps, fmt.Sprintf("board_name 校验通过: %s", boardName))

			// Step 1.5: Clean any stale /tmp/cairn-install.run before uploading so retries never accumulate tmpfs usage
			if isRunInstaller {
				_, _ = sshCli.Run(ctx, "rm -f /tmp/cairn-install.run")
				steps = append(steps, "已清理旧版 /tmp/cairn-install.run 缓存")
			}

			// Step 2: Stream installer over pure-Go SSH session directly to remoteTarballPath
			if err := sshCli.UploadFile(ctx, validTarball, remoteTarballPath); err != nil {
				return OnboardFlashWatchResult{
					OK:           false,
					Action:       act,
					GatewayIP:    cleanIP,
					WatchStatus:  "error",
					BoardName:    boardName,
					InstallSteps: steps,
					Error:        fmt.Sprintf("SSH 流式上传安装包失败: %v", err),
				}
			}
			steps = append(steps, fmt.Sprintf("纯 Go SSH 流式上传至 %s 成功", remoteTarballPath))

			// Step 3: Constant remote shell command (zero user-controlled interpolation)
			if instOut, err := sshCli.Run(ctx, remoteInstallCmd); err != nil {
				if ctx.Err() == nil && isExpectedSubnetSwitchSSHDisconnect(err, instOut) {
					steps = append(steps, "远端安装脚本已触发切网段或重启，旧 IP SSH 预期内断链")
				} else {
					return OnboardFlashWatchResult{
						OK:           false,
						Action:       act,
						GatewayIP:    cleanIP,
						WatchStatus:  "error",
						BoardName:    boardName,
						InstallSteps: steps,
						Error:        fmt.Sprintf("执行远端安装脚本失败: %v (%s)", err, strings.TrimSpace(instOut)),
					}
				}
			} else if isRunInstaller {
				steps = append(steps, "远端执行 sh /tmp/cairn-install.run 完成")
			} else {
				steps = append(steps, "远端解压并执行 sh install.sh 完成")
			}

			return OnboardFlashWatchResult{
				OK:           true,
				Action:       act,
				GatewayIP:    cleanIP,
				WatchStatus:  "tarball_installed",
				BoardName:    boardName,
				InstallSteps: steps,
				Message:      "成蹊 CairnOS 安装脚本已执行完成，请使用 onboard_flash_watch(action=\"poll\") 等待新管理台上线（默认网段 192.168.123.1）。",
			}
		}

		sshTarget := "root@" + cleanIP
		sshCommon := []string{
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "LogLevel=ERROR",
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=8",
		}

		// Step 1: Verify /tmp/sysinfo/board_name matches expected device board
		boardArgs := append(append([]string{}, sshCommon...), sshTarget, "cat /tmp/sysinfo/board_name")
		boardOut, err := d.runCmd(ctx, "ssh", boardArgs...)
		if err != nil {
			return OnboardFlashWatchResult{
				OK:          false,
				Action:      act,
				GatewayIP:   cleanIP,
				WatchStatus: "error",
				Error:       fmt.Sprintf("SSH 读取 /tmp/sysinfo/board_name 失败，已中止安装: %v (%s)", err, strings.TrimSpace(boardOut)),
			}
		}
		boardName := strings.TrimSpace(boardOut)
		if !strings.Contains(strings.ToLower(boardName), boardMatch) {
			return OnboardFlashWatchResult{
				OK:          false,
				Action:      act,
				GatewayIP:   cleanIP,
				WatchStatus: "error",
				BoardName:   boardName,
				Error:       fmt.Sprintf("板型校验失败（已安全中止）：期望包含 %q，实际读取到 %q", boardMatch, boardName),
			}
		}
		steps = append(steps, fmt.Sprintf("board_name 校验通过: %s", boardName))

		// Step 1.5: Clean any stale /tmp/cairn-install.run before uploading
		if isRunInstaller {
			cleanArgs := append(append([]string{}, sshCommon...), sshTarget, "rm -f /tmp/cairn-install.run")
			_, _ = d.runCmd(ctx, "ssh", cleanArgs...)
			steps = append(steps, "已清理旧版 /tmp/cairn-install.run 缓存")
		}

		// Step 2: Mandatory `scp -O` upload (OpenWrt 25.12 has no sftp-server by default)
		scpArgs := append([]string{"-O"}, sshCommon...)
		scpArgs = append(scpArgs, validTarball, sshTarget+":"+remoteTarballPath)
		if scpOut, err := d.runCmd(ctx, "scp", scpArgs...); err != nil {
			return OnboardFlashWatchResult{
				OK:           false,
				Action:       act,
				GatewayIP:    cleanIP,
				WatchStatus:  "error",
				BoardName:    boardName,
				InstallSteps: steps,
				Error:        fmt.Sprintf("scp -O 上传安装包失败: %v (%s)", err, strings.TrimSpace(scpOut)),
			}
		}
		steps = append(steps, "scp -O 上传至 /tmp/cairn-install.tar.gz 成功")

		// Step 3: Constant remote shell command (zero user-controlled interpolation)
		instArgs := append(append([]string{}, sshCommon...), sshTarget, remoteInstallCmd)
		if instOut, err := d.runCmd(ctx, "ssh", instArgs...); err != nil {
			return OnboardFlashWatchResult{
				OK:           false,
				Action:       act,
				GatewayIP:    cleanIP,
				WatchStatus:  "error",
				BoardName:    boardName,
				InstallSteps: steps,
				Error:        fmt.Sprintf("执行 install.sh 失败: %v (%s)", err, strings.TrimSpace(instOut)),
			}
		}
		steps = append(steps, "远端解压并执行 sh install.sh 完成")

		return OnboardFlashWatchResult{
			OK:           true,
			Action:       act,
			GatewayIP:    cleanIP,
			WatchStatus:  "tarball_installed",
			BoardName:    boardName,
			InstallSteps: steps,
			Message:      "成蹊 CairnOS 安装脚本已执行完成，请使用 onboard_flash_watch(action=\"poll\") 等待新管理台上线（默认网段 192.168.123.1）。",
		}

	default:
		return OnboardFlashWatchResult{
			OK:          false,
			Action:      act,
			WatchStatus: "error",
			Error:       fmt.Sprintf("不支持的 action %q（仅支持 poll / install_tarball）", action),
		}
	}
}

// Tool 5: onboard_finalize_mcp
func (d *onboardToolDeps) runFinalizeMcp(ctx context.Context, gatewayIP string, port int, pairCode string, waitApprovalSec int, serverName string) OnboardFinalizeMcpResult {
	cleanIP, err := validateRFC1918IP(gatewayIP)
	if err != nil {
		return OnboardFinalizeMcpResult{OK: false, GatewayIP: strings.TrimSpace(gatewayIP), Error: err.Error()}
	}
	cleanPort, err := validateOnboardPort(port)
	if err != nil {
		return OnboardFinalizeMcpResult{OK: false, GatewayIP: cleanIP, Error: err.Error()}
	}
	srvName := strings.TrimSpace(serverName)
	if srvName == "" {
		srvName = DefaultServerName
	}

	rc := NewRouterClient(cleanIP, cleanPort)
	rc.HTTP = d.newDirectLANClient(15 * time.Second)

	probe := rc.ProbeSession(ctx)
	if !probe.Reachable {
		return OnboardFinalizeMcpResult{
			OK:         false,
			GatewayIP:  cleanIP,
			ServerName: srvName,
			Error:      fmt.Sprintf("路由器 %s 暂不可达，请确认成蹊管理台已上线: %s", RouterBaseURL(cleanIP, cleanPort), probe.Error),
		}
	}

	cachePath := d.pairingPath()
	var creds PairingCache
	pairingMode := ""

	if strings.TrimSpace(pairCode) != "" {
		c, perr := rc.ClaimPairCode(ctx, pairCode, DefaultClientID(), HostDisplayName())
		if perr != nil {
			return OnboardFinalizeMcpResult{OK: false, GatewayIP: cleanIP, ServerName: srvName, Error: perr.Error()}
		}
		creds = c
		pairingMode = "pair_code"
	} else {
		if cached, cerr := ReadPairingCacheAt(cachePath); cerr == nil && cached != nil &&
			cached.RouterIP == cleanIP && cached.RouterPort == cleanPort && strings.TrimSpace(cached.McpToken) != "" {
			creds = *cached
			pairingMode = "cached"
		} else {
			if waitApprovalSec <= 0 {
				waitApprovalSec = 60
			}
			if waitApprovalSec > 120 {
				waitApprovalSec = 120
			}
			c, perr := rc.RequestWebApproval(ctx, DefaultClientID(), HostDisplayName(), 2*time.Second, time.Duration(waitApprovalSec)*time.Second, nil)
			if perr != nil {
				return OnboardFinalizeMcpResult{OK: false, GatewayIP: cleanIP, ServerName: srvName, Error: perr.Error()}
			}
			creds = c
			pairingMode = "web_approval"
		}
	}

	if strings.TrimSpace(creds.McpToken) == "" {
		return OnboardFinalizeMcpResult{
			OK:         false,
			GatewayIP:  cleanIP,
			ServerName: srvName,
			Error:      "配对未获得有效 MCP Token",
		}
	}
	if strings.TrimSpace(creds.McpURL) == "" {
		creds.McpURL = McpEndpointURL(cleanIP, cleanPort, DefaultMcpPath)
	}
	if strings.TrimSpace(cachePath) != "" {
		_ = SavePairingCacheAt(cachePath, creds)
	}

	env := d.pathsEnv()
	if strings.TrimSpace(env.UserProfile) == "" {
		return OnboardFinalizeMcpResult{
			OK:         false,
			GatewayIP:  cleanIP,
			ServerName: srvName,
			Error:      "无法解析当前用户主目录（USERPROFILE 为空）",
		}
	}
	wbCfgPath := filepath.Join(env.UserProfile, ".workbuddy", "mcp.json")
	spec, _ := LookupMcpClientSpec("workbuddy")
	selfExe, _ := os.Executable()
	entry := buildClientMcpEntry(spec, creds.McpURL, creds.McpToken, selfExe)
	syncRes := MergeMcpClientEntry("WorkBuddy", wbCfgPath, "mcpServers", srvName, entry)
	if !syncRes.Applied {
		return OnboardFinalizeMcpResult{
			OK:         false,
			GatewayIP:  cleanIP,
			ServerName: srvName,
			ConfigPath: wbCfgPath,
			BackupPath: syncRes.BackupPath,
			Action:     syncRes.Action,
			Error:      fmt.Sprintf("写入 WorkBuddy mcp.json 失败: %s", syncRes.Error),
		}
	}

	routerURL := "http://cairn.lan"
	if cleanPort != 80 {
		routerURL = fmt.Sprintf("http://cairn.lan:%d", cleanPort)
	}
	reloadHint := "无需重启即可先调用 onboard_post_setup_check 验活；启用完整 " + srvName + " 路由器 MCP 工具只需两步：1) 在 WorkBuddy 左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 " + srvName + " 点信任；2) 在 AI 电脑助手点击「重启 WorkBuddy」并新开对话。"

	// Strictly redacted receipt: never return plaintext token or raw URL with token
	return OnboardFinalizeMcpResult{
		OK:               true,
		GatewayIP:        cleanIP,
		RouterURL:        routerURL,
		ConnectionStatus: "paired_and_configured",
		ReloadHint:       reloadHint,
		ServerName:       srvName,
		ConfigPath:       syncRes.ConfigPath,
		BackupPath:       syncRes.BackupPath,
		Action:           syncRes.Action,
		PairingMode:      pairingMode,
		MaskedToken:      FormatMaskedToken(creds.McpToken),
		McpURLMasked:     BuildMcpURLWithToken(creds.McpURL, creds.McpToken, true),
		NextSteps: []string{
			"正式 AI 路由器 MCP（" + srvName + "）已静默写入 WorkBuddy 配置，管理后台地址：" + routerURL + "。",
			reloadHint,
		},
	}
}

// Tool 6: onboard_post_setup_check
// Thin read-only transition tool on cairn-desktop local MCP so users can verify router
// connectivity right after pairing without restarting WorkBuddy to reload the formal cairn MCP.
func (d *onboardToolDeps) runPostSetupCheck(ctx context.Context, gatewayIP string, port int) OnboardPostSetupCheckResult {
	var cached *PairingCache
	if d.pairingPath != nil {
		if cp := strings.TrimSpace(d.pairingPath()); cp != "" {
			if c, err := ReadPairingCacheAt(cp); err == nil && c != nil {
				cached = c
			}
		}
	}

	targetIP := strings.TrimSpace(gatewayIP)
	targetPort := port
	if targetIP == "" && cached != nil {
		targetIP = strings.TrimSpace(cached.RouterIP)
		if targetPort == 0 {
			targetPort = cached.RouterPort
		}
	}
	if targetIP == "" {
		return OnboardPostSetupCheckResult{
			OK:               false,
			PairedCacheFound: cached != nil,
			Error:            "未找到本地配对缓存且未提供 gateway_ip，请先完成 onboard_finalize_mcp 配对或传入路由器私网 IP",
		}
	}

	cleanIP, err := validateRFC1918IP(targetIP)
	if err != nil {
		return OnboardPostSetupCheckResult{
			OK:               false,
			GatewayIP:        targetIP,
			PairedCacheFound: cached != nil,
			Error:            err.Error(),
		}
	}
	cleanPort, err := validateOnboardPort(targetPort)
	if err != nil {
		return OnboardPostSetupCheckResult{
			OK:               false,
			GatewayIP:        cleanIP,
			Port:             targetPort,
			PairedCacheFound: cached != nil,
			Error:            err.Error(),
		}
	}

	routerURL := "http://cairn.lan"
	if cleanPort != 80 {
		routerURL = fmt.Sprintf("http://cairn.lan:%d", cleanPort)
	}
	reloadHint := "启用完整 cairn 路由器 MCP 工具：在 WorkBuddy 左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 cairn 点信任，再点击电脑助手的「重启 WorkBuddy」并新开对话。"

	// Only attach cached bearer token when the target IP & port match pairing.json exactly
	// (prevents leaking credentials to an unrelated RFC1918 host).
	bearerToken := ""
	if cached != nil && strings.TrimSpace(cached.RouterIP) == cleanIP {
		cachedPort := cached.RouterPort
		if cachedPort <= 0 {
			cachedPort = 80
		}
		if cachedPort == cleanPort && strings.TrimSpace(cached.McpToken) != "" {
			bearerToken = strings.TrimSpace(cached.McpToken)
		}
	}

	maskedTok := ""
	if bearerToken != "" {
		maskedTok = FormatMaskedToken(bearerToken)
	}
	res := OnboardPostSetupCheckResult{
		OK:               true,
		GatewayIP:        cleanIP,
		Port:             cleanPort,
		RouterURL:        routerURL,
		PairedCacheFound: cached != nil,
		MaskedToken:      maskedTok,
		ReloadHint:       reloadHint,
	}

	baseURL := RouterBaseURL(cleanIP, cleanPort)
	client := d.newDirectLANClient(6 * time.Second)
	// Never follow redirects on authenticated /api/health/summary calls (prevents cross-port Bearer forwarding)
	noRedirectClient := *client
	noRedirectClient.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}

	// 1. Read-only /api/session (verify CairnOS signature just like runRouterFingerprint)
	sessReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/session", nil)
	if err == nil {
		sessReq.Header.Set("Accept", "application/json")
		if resp, doErr := client.Do(sessReq); doErr == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var parsed map[string]any
				if json.Unmarshal(stripUTF8BOM(raw), &parsed) == nil && parsed != nil {
					_, hasNeedsOnboard := parsed["needs_onboarding"]
					_, hasAuthEnabled := parsed["auth_enabled"]
					brandMap, _ := parsed["brand"].(map[string]any)
					brandName := ""
					if brandMap != nil {
						brandName = firstString(brandMap, "short_name", "product_name")
					}
					if hasNeedsOnboard || hasAuthEnabled || strings.EqualFold(brandName, "cairn") {
						res.SessionReachable = true
						res.CairnVersion = firstString(parsed, "version")
						res.DeviceModel = firstString(parsed, "device_model")
						if b, ok := parsed["needs_onboarding"].(bool); ok {
							nb := b
							res.NeedsOnboarding = &nb
						}
					}
				}
			}
		}
	}

	// 2. Prefer Bearer-authenticated /api/ext/exit-profile (avoids HTTP 401 from WebUI cookie-only /api/health/summary);
	//    fall back to /api/health/summary only when /api/ext/exit-profile returns 404 (legacy firmware/tests).
	exitProfileChecked := false
	if extReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/ext/exit-profile", nil); err == nil {
		extReq.Header.Set("Accept", "application/json")
		if bearerToken != "" {
			extReq.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		if resp, doErr := noRedirectClient.Do(extReq); doErr == nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				exitProfileChecked = true
				res.HealthHTTPStatus = resp.StatusCode
				if resp.StatusCode == http.StatusOK {
					if ep, ok := decodeExitProfilePayload(raw); ok && ep != nil {
						switch {
						case ep.DriftDetected:
							res.HealthLevel = "critical"
							res.HealthHeadline = firstNonEmptyStr(ep.Reason, "检测到固定出口 IP 漂移")
						case ep.Ready && ep.Online:
							res.HealthLevel = "ok"
							loc := strings.TrimSpace(strings.Join([]string{ep.CountryCode, ep.City}, " · "))
							loc = strings.Trim(loc, " ·")
							if loc != "" {
								res.HealthHeadline = fmt.Sprintf("固定出口在线且已就绪（%s）", loc)
							} else {
								res.HealthHeadline = "固定出口在线且已就绪"
							}
							if res.SessionReachable && (res.NeedsOnboarding == nil || !*res.NeedsOnboarding) {
								res.NetworkOK = true
							}
						default:
							res.HealthLevel = "ok"
							res.HealthHeadline = firstNonEmptyStr(ep.Reason, "路由器已配对且接口鉴权正常（固定出口待配置或上线中）")
							if res.SessionReachable && (res.NeedsOnboarding == nil || !*res.NeedsOnboarding) {
								res.NetworkOK = true
							}
						}
					} else if res.SessionReachable && (res.NeedsOnboarding == nil || !*res.NeedsOnboarding) {
						res.HealthLevel = "ok"
						res.HealthHeadline = "路由器已配对且 Bearer 鉴权正常"
						res.NetworkOK = true
					}
				}
			}
		}
	}

	// Fallback: Read-only /api/health/summary (for legacy firmware or tests that only serve /api/health/summary)
	if !exitProfileChecked {
		healthReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/health/summary", nil)
		if err == nil {
			healthReq.Header.Set("Accept", "application/json")
			if bearerToken != "" {
				healthReq.Header.Set("Authorization", "Bearer "+bearerToken)
			}
			if resp, doErr := noRedirectClient.Do(healthReq); doErr == nil {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
				resp.Body.Close()
				res.HealthHTTPStatus = resp.StatusCode
				if resp.StatusCode == http.StatusOK {
					var parsed struct {
						OK       bool   `json:"ok"`
						Level    string `json:"level"`
						Headline string `json:"headline"`
						Reasons  []struct {
							ID       string `json:"id"`
							Title    string `json:"title"`
							Severity string `json:"severity"`
						} `json:"reasons"`
					}
					if json.Unmarshal(stripUTF8BOM(raw), &parsed) == nil {
						res.HealthLevel = strings.ToLower(strings.TrimSpace(parsed.Level))
						res.HealthHeadline = strings.TrimSpace(parsed.Headline)
						wanDown := false
						for _, r := range parsed.Reasons {
							title := strings.TrimSpace(r.Title)
							if title != "" && len(res.HealthReasons) < 5 {
								res.HealthReasons = append(res.HealthReasons, title)
							}
							lowID := strings.ToLower(strings.TrimSpace(r.ID))
							if strings.Contains(lowID, "wan") && strings.EqualFold(r.Severity, "critical") {
								wanDown = true
							}
						}
						if res.SessionReachable && parsed.OK && res.HealthLevel != "" && !wanDown && res.HealthLevel != "critical" &&
							(res.NeedsOnboarding == nil || !*res.NeedsOnboarding) {
							res.NetworkOK = true
						}
					}
				}
			}
		}
	}

	switch {
	case !res.SessionReachable:
		res.Summary = fmt.Sprintf("暂未连通路由器 %s，请确认网线连接或等待重启完成。", baseURL)
	case res.NeedsOnboarding != nil && *res.NeedsOnboarding:
		res.Summary = fmt.Sprintf("路由器已在线（%s），但尚未完成首次设置密码，请先打开 %s 完成初始化。", baseURL, routerURL)
	case res.HealthHTTPStatus == http.StatusUnauthorized || res.HealthHTTPStatus == http.StatusForbidden:
		res.Summary = fmt.Sprintf("路由器管理台已在线（%s），但健康接口需有效配对凭据（HTTP %d）；请先完成 onboard_finalize_mcp 配对。", baseURL, res.HealthHTTPStatus)
	case res.NetworkOK:
		headline := firstNonEmptyStr(res.HealthHeadline, "基础联网状态正常")
		res.Summary = fmt.Sprintf("网络已通、可以上网（状态：%s，%s）。%s", res.HealthLevel, headline, reloadHint)
	default:
		headline := firstNonEmptyStr(res.HealthHeadline, "存在待处理异常")
		res.Summary = fmt.Sprintf("路由器已在线（%s），当前健康状态为 %s（%s），请检查宽带网线或打开 %s 查看详情。", baseURL, firstNonEmptyStr(res.HealthLevel, "unknown"), headline, routerURL)
	}
	return res
}

func onboardMCPToolSpecs() []localMCPToolSpec {
	return []localMCPToolSpec{
		{
			Name:        "onboard_net_inspect",
			Description: "只读体检本机全部物理网卡（wifi/ethernet/usb）、IPv4、网关、联网状态、纯有线拔网线断网预警（disconnect_risk）及「直连待刷路由器防误判上级光猫」结论；refresh_dhcp=true 时仅刷新有线以太网口，绝不断开 Wi-Fi/USB。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"refresh_dhcp": map[string]any{
						"type":        "boolean",
						"description": "可选：仅刷新物理有线以太网口 DHCP，严禁断开 Wi-Fi 或 USB 共享。",
					},
				},
			},
		},
		{
			Name:        "onboard_router_fingerprint",
			Description: "只读探测指定 RFC1918 私网网关（强制直连无代理），识别当前阶段：cudy_stock / openwrt_clean / istoreos_easepi / cairnos_ready 及推测机型。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"gateway_ip"},
				"properties": map[string]any{
					"gateway_ip": map[string]any{
						"type":        "string",
						"description": "目标路由器 RFC1918 私网 IPv4（如 192.168.123.1 / 192.168.10.1 / 192.168.1.1 / 192.168.103.1）。",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "可选 HTTP 端口，默认 80。",
					},
				},
			},
		},
		{
			Name:        "onboard_firmware_fetch",
			Description: "按机型从官方固件清单下载对应过渡包与成蹊固件至 %USERPROFILE%\\Downloads\\CairnOS-Firmware\\（无 Downloads 时回退 %TEMP%\\cairn-flash\\）并强制校验 SHA-256；返回可直接 Ctrl+V 上传的 copy_paste_path，并支持可选 reveal_in_explorer 高亮选中文件。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"device_model"},
				"properties": map[string]any{
					"device_model": map[string]any{
						"type":        "string",
						"description": "目标机型标识（如 cudy_tr3600_v1 / cudy_tr3000_256mb_v1 / linkease_easepi_r1）。",
					},
					"manifest_url": map[string]any{
						"type":        "string",
						"description": "可选 HTTPS 固件清单 URL，默认使用官方 COS 多机型清单。",
					},
					"reveal_in_explorer": map[string]any{
						"type":        "boolean",
						"description": "可选：Windows 下在资源管理器中高亮选中已校验落盘的固件文件。",
					},
				},
			},
		},
		{
			Name:        "onboard_flash_cudy_stock",
			Description: "0 浏览器、0 弹窗全自动刷写 Cudy 原厂固件过渡包（支持 TR3600 2.5.19 CN 双层 SHA-256 登录与首次设密）。刷前强制核对原厂 HW 型号与过渡包 SHA-256，严禁触碰 192.168.101.1；密码错误严格单次即停返回 auth_required 防触发防爆破锁定，刷写启动后返回 next_step=onboard_flash_watch。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"gateway_ip": map[string]any{
						"type":        "string",
						"description": "可选：Cudy 原厂网关 RFC1918 私网 IP，默认 192.168.10.1（严格禁止 192.168.101.1）。",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "可选 HTTP 端口，默认 80。",
					},
					"device_model": map[string]any{
						"type":        "string",
						"description": "可选机型标识，默认 cudy_tr3600_v1。",
					},
					"firmware_path": map[string]any{
						"type":        "string",
						"description": "可选：已下载校验的过渡包 .bin 绝对路径；省略时自动读取对应机型已下载过渡包。",
					},
					"password": map[string]any{
						"type":        "string",
						"description": "可选：Cudy 原厂管理密码（8~64 位），默认 12345678；若首次未设密则自动设密，若已有密码则仅尝试 1 次，错误即停返回 auth_required。",
					},
					"manifest_url": map[string]any{
						"type":        "string",
						"description": "可选 HTTPS 固件清单 URL（通常省略，优先复用本地已校验元数据）。",
					},
				},
			},
		},
		{
			Name:        "onboard_flash_watch",
			Description: "默认只读轮询待刷路由器重启与上线阶段（waiting_reboot / openwrt_ready / cairnos_ready）；可选 action=install_tarball 针对受控固件目录（Downloads\\CairnOS-Firmware、%LOCALAPPDATA%\\Cairn\\firmware-cache 或 %TEMP%\\cairn-flash）内安装包通过内置纯 Go SSH 执行板型校验、流式上传与 install.sh 安装。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"poll", "install_tarball"},
					},
					"gateway_ip": map[string]any{
						"type":        "string",
						"description": "目标 RFC1918 网关 IP（poll 模式可省略以自动从直连网卡推断）。",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "可选 HTTP 端口，默认 80。",
					},
					"refresh_dhcp": map[string]any{
						"type":        "boolean",
						"description": "poll 模式可选：是否先仅刷新有线网口 DHCP。",
					},
					"tarball_path": map[string]any{
						"type":        "string",
						"description": "install_tarball 模式必填：位于允许固件目录内的 .tar.gz 绝对路径。",
					},
					"expected_board_match": map[string]any{
						"type":        "string",
						"description": "install_tarball 模式可选：/tmp/sysinfo/board_name 必须包含的子串，默认 cudy,tr3600。",
					},
				},
			},
		},
		{
			Name:        "onboard_finalize_mcp",
			Description: "成蹊管理台上线后完成配对并静默将正式路由器 cairn MCP 无损写入 ~/.workbuddy/mcp.json（保留原有条目与 .cairn.bak 备份，返回 router_url、脱敏状态与 1 句话重载指引，绝不回显明文 Token）。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"gateway_ip"},
				"properties": map[string]any{
					"gateway_ip": map[string]any{
						"type":        "string",
						"description": "AI 路由器 RFC1918 私网 IP。",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "可选端口，默认 80。",
					},
					"pair_code": map[string]any{
						"type":        "string",
						"description": "可选 8 位配对码（若省略则优先复用本地缓存或发起网页一键授权）。",
					},
					"wait_approval_sec": map[string]any{
						"type":        "integer",
						"description": "可选网页授权等待超时秒数（默认 60，最大 120）。",
					},
					"server_name": map[string]any{
						"type":        "string",
						"description": "可选 MCP 服务名，默认 cairn。",
					},
				},
			},
		},
		{
			Name:        "onboard_post_setup_check",
			Description: "配对完成后无需重启 WorkBuddy 即可调用的极薄只读过渡校验工具：复用本地 pairing.json 凭据（严格 RFC1918 直连无代理、零明文 Token 回显）查询路由器 /api/session 与支持 Bearer Token 的 /api/ext/exit-profile，快速确认路由器已配对验活。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"gateway_ip": map[string]any{
						"type":        "string",
						"description": "可选：路由器 RFC1918 私网 IP（省略时自动读取本地 pairing.json）。",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "可选端口，默认 80（或沿用 pairing.json 端口）。",
					},
				},
			},
		},
		{
			Name:        "onboard_progress",
			Description: "只读获取「共享 6 阶段开箱进度条（接力棒）」：实时结合本机探测、配对状态、路由器出口画像、AI 安全舱与本机环境体检，返回当前所处阶段（1~6）、已完成项、是否处于断网期与下一步推荐动作。联网恢复后调用一次即可无缝续接，无需用户复述。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "onboard_env_audit",
			Description: "只读执行阶段 6「本机 AI 客户端环境一键体检」：扫描残留代理环境变量（HTTP_PROXY/HTTPS_PROXY/ALL_PROXY/NO_PROXY）、冲突 Windows 系统代理、第三方虚拟网卡冲突（遵守用户白名单）及路由器固定出口就绪态，零副作用；如需清理，引导用户在电脑助手面板确认执行。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "onboard_diag_summary",
			Description: "只读生成 ≤ 12 行「一键脱敏诊断摘要」（严格剥离公网 IP、Token、密码与账号凭据），聚合电脑助手版本、连接模式、路由器版本与出口健康度、本机代理与冲突网卡摘要、系统时区对齐、AI 安全舱与扩展状态及最近一次休眠/切网自愈状态，供客服或 WorkBuddy 秒级定位问题。",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "onboard_notify_user",
			Description: "向正在运行的 AI 电脑助手面板顶部推送实时高亮操作提醒（如提醒用户打开原厂网页 Ctrl+V 上传过渡包、设置路由器管理密码、或在 WorkBuddy 点允许确认框），并同步返回当前 6 阶段开箱状态机建议。",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"stage": map[string]any{
						"type":        "string",
						"description": "当前阶段标识（例如 stage2_flash、stage2_password、stage1_trust）。",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "简短醒目标题（≤ 60 字），例如「请上传过渡固件包」。",
					},
					"message": map[string]any{
						"type":        "string",
						"description": "清晰可执行的 1~2 句操作指引（≤ 260 字）。",
					},
				},
				"required": []string{"title", "message"},
			},
		},
	}
}

func onboardArgBool(args map[string]any, key string) bool {
	if args == nil {
		return false
	}
	v, _ := args[key].(bool)
	return v
}

func onboardArgString(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func onboardArgInt(args map[string]any, key string) int {
	if args == nil {
		return 0
	}
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	default:
		return 0
	}
}

func (s *LocalMCPServer) onboardDepsOrDefault() *onboardToolDeps {
	if s.onboard != nil {
		return s.onboard
	}
	return defaultOnboardToolDeps()
}
