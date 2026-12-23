package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	RoamingTunnelModeDirectLAN      = "direct_lan"
	RoamingTunnelModeExternalTunnel = "external_tunnel"
	RoamingTunnelModeTunnel         = "tunnel"
	RoamingTunnelModeEasyTierTun   = "easytier_tun"
	RoamingTunnelModeConnecting    = "connecting"
	RoamingTunnelModeMissingBinary = "missing_binary"
	RoamingTunnelModeNotConfigured = "not_configured"
	RoamingTunnelModeDisabled      = "disabled"
	RoamingTunnelModeUnavailable   = "unavailable"

	easyTierBinaryName      = "easytier-core.exe"
	easyTierPacketDLLName   = "Packet.dll"
	easyTierWintunDLLName   = "wintun.dll"
	easyTierTunDevName      = "CairnGateway"
	easyTierP2PListenerIPv4 = "udp://0.0.0.0:0"
	easyTierP2PListenerIPv6 = "udp://[::]:0"
	easyTierCompressionAlgo = "zstd"
	easyTierTunMTU          = "1360"

	defaultAutoPredownloadCooldown = 10 * time.Minute
	defaultConnectingDiagThreshold = 10 * time.Second
	defaultRelayProbeCacheTTL      = 5 * time.Second
	defaultRelayProbeDialTimeout   = 1200 * time.Millisecond
	defaultRelayFallbackThreshold  = 7 * time.Second
	defaultRelayFallbackCooldown   = 2 * time.Minute
	defaultRelayPoolFetchTimeout   = 3500 * time.Millisecond
)

var (
	defaultPublicRelayPoolURLs = []string{
		"https://raw.githubusercontent.com/getcairnos/apps/main/roaming/public-relays.json",
		"https://gh-proxy.org/https://raw.githubusercontent.com/getcairnos/apps/main/roaming/public-relays.json",
		"https://cdn.gh-proxy.com/https://raw.githubusercontent.com/getcairnos/apps/main/roaming/public-relays.json",
	}
	staticFallbackRelaySeeds = []string{
		"tcp://easytier.weiai.org.cn:11010",
		"tcp://183.230.36.171:11010",
	}
	defaultWintunMirrorZipURLs = []string{
		"https://github.com/EasyTier/EasyTier/releases/download/v2.6.4/easytier-windows-x86_64-v2.6.4.zip",
		"https://gh-proxy.org/https://github.com/EasyTier/EasyTier/releases/download/v2.6.4/easytier-windows-x86_64-v2.6.4.zip",
		"https://cdn.gh-proxy.com/https://github.com/EasyTier/EasyTier/releases/download/v2.6.4/easytier-windows-x86_64-v2.6.4.zip",
	}
)

func isObsoletePublicEasyTierPeer(uri string) bool {
	lower := strings.ToLower(strings.TrimSpace(uri))
	return strings.Contains(lower, "public.easytier.top") || strings.Contains(lower, "public.easytier.cn")
}

func isValidEasyTierPeerURI(uri string) bool {
	s := strings.TrimSpace(uri)
	if s == "" || strings.HasPrefix(s, "-") {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	lower := strings.ToLower(s)
	validSchemes := []string{"tcp://", "udp://", "ws://", "wss://", "wg://", "quic://", "faketcp://"}
	matched := false
	for _, sc := range validSchemes {
		if strings.HasPrefix(lower, sc) && len(s) > len(sc) {
			matched = true
			break
		}
	}
	return matched
}

// resolveEasyTierPeers returns trimmed, comma/whitespace-split, scheme-validated, deduplicated EasyTier relay peers.
// Never falls back to dead public domains (public.easytier.top / public.easytier.cn).
func resolveEasyTierPeers(configured []string) []string {
	seen := make(map[string]struct{}, len(configured))
	peers := make([]string, 0, len(configured))
	for _, raw := range configured {
		parts := strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\r' || r == '\n'
		})
		for _, p := range parts {
			t := strings.TrimSpace(p)
			if t == "" || isObsoletePublicEasyTierPeer(t) || !isValidEasyTierPeerURI(t) {
				continue
			}
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			peers = append(peers, t)
		}
	}
	if len(peers) == 0 {
		return nil
	}
	return peers
}

// parsePublicRelaysJSON parses official public-relays.json supporting:
//   - {"peers":[...]} / {"relays":[...]} / {"nodes":[...]}
//   - top-level JSON array
//   - each item as a string URI or object with uri/url/addr field.
func parsePublicRelaysJSON(raw []byte) []string {
	raw = stripUTF8BOM(raw)
	extractList := func(items []json.RawMessage) []string {
		out := make([]string, 0, len(items))
		for _, item := range items {
			var s string
			if err := json.Unmarshal(item, &s); err == nil {
				out = append(out, s)
				continue
			}
			var obj struct {
				URI  string `json:"uri"`
				URL  string `json:"url"`
				Addr string `json:"addr"`
			}
			if err := json.Unmarshal(item, &obj); err == nil {
				for _, cand := range []string{obj.URI, obj.URL, obj.Addr} {
					if strings.TrimSpace(cand) != "" {
						out = append(out, cand)
						break
					}
				}
			}
		}
		return resolveEasyTierPeers(out)
	}

	var topArr []json.RawMessage
	if err := json.Unmarshal(raw, &topArr); err == nil && len(topArr) > 0 {
		return extractList(topArr)
	}
	var topObj struct {
		Peers  []json.RawMessage `json:"peers"`
		Relays []json.RawMessage `json:"relays"`
		Nodes  []json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &topObj); err == nil {
		combined := make([]json.RawMessage, 0, len(topObj.Peers)+len(topObj.Relays)+len(topObj.Nodes))
		combined = append(combined, topObj.Peers...)
		combined = append(combined, topObj.Relays...)
		combined = append(combined, topObj.Nodes...)
		if len(combined) > 0 {
			return extractList(combined)
		}
	}
	return nil
}

// fetchPublicRelayPool fetches the latest free relay pool from official pure-white URLs
// (with domestic mirror fallbacks) and appends verified static fallback seeds on failure.
func fetchPublicRelayPool(ctx context.Context, client *http.Client, urls []string) []string {
	if len(urls) == 0 {
		urls = defaultPublicRelayPoolURLs
	}
	if client == nil {
		client = &http.Client{Timeout: defaultRelayPoolFetchTimeout}
	}
	for _, u := range urls {
		reqCtx, cancel := context.WithTimeout(ctx, defaultRelayPoolFetchTimeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			continue
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
		resp.Body.Close()
		cancel()
		if readErr != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		if peers := parsePublicRelaysJSON(body); len(peers) > 0 {
			return resolveEasyTierPeers(append(peers, staticFallbackRelaySeeds...))
		}
	}
	return resolveEasyTierPeers(staticFallbackRelaySeeds)
}

// RoamingTunnelStatus is the white-box status snapshot returned to the Web UI.
// It intentionally excludes EasyTier NetworkSecret so secrets never leak to the UI or logs.
type RoamingTunnelStatus struct {
	AutoTunnelEnabled   bool   `json:"auto_tunnel_enabled"`
	TunModeEnabled      bool   `json:"tun_mode_enabled"`
	TunActive           bool   `json:"tun_active"`
	TunDegraded         bool   `json:"tun_degraded,omitempty"`
	TunVirtualIP        string `json:"tun_virtual_ip,omitempty"`
	HomeLANIP           string `json:"home_lan_ip,omitempty"`
	ProxySubnet         string `json:"proxy_subnet,omitempty"`
	RoamingState        string `json:"roaming_state,omitempty"`
	WintunDLLFound      bool   `json:"wintun_dll_found"`
	ServiceInstalled    bool   `json:"service_installed"`
	ServiceRunning      bool   `json:"service_running"`
	ServiceSCMState     string `json:"service_scm_state,omitempty"`
	ServicePathMismatch bool   `json:"service_path_mismatch,omitempty"`
	ServiceNeedsRepair  bool   `json:"service_needs_repair,omitempty"`
	ServiceStatusText   string `json:"service_status_text,omitempty"`
	ServiceDiagTail     string `json:"service_diag_tail,omitempty"`
	ServiceLastError    string `json:"service_last_error,omitempty"`
	TunFallbackError    string `json:"tun_fallback_error,omitempty"`
	LocalProxyPort      int    `json:"local_proxy_port"`
	LocalProxyListening bool   `json:"local_proxy_listening"`
	LocalProxyListenErr string `json:"local_proxy_listen_err,omitempty"`
	LocalEntryURL       string `json:"local_entry_url"`
	LocalAIGatewayURL   string `json:"local_ai_gateway_url"`
	Mode                string `json:"mode"`
	ModeLabel           string `json:"mode_label"`
	ActiveTargetURL     string `json:"active_target_url,omitempty"`
	TunnelRunning       bool   `json:"tunnel_running"`
	TunnelConnected     bool   `json:"tunnel_connected"`
	TunnelForwardPort   int    `json:"tunnel_forward_port,omitempty"`
	TunnelLatencyMs     int64  `json:"tunnel_latency_ms,omitempty"`
	LinkMode            string `json:"link_mode,omitempty"` // "p2p" | "relay" | "direct_lan" | ""
	LinkLatencyMs       int64  `json:"link_latency_ms,omitempty"`
	BinaryFound         bool   `json:"binary_found"`
	BinaryPath          string `json:"binary_path,omitempty"`
	PacketDLLMissing    bool   `json:"packet_dll_missing,omitempty"`
	AutoDownloading     bool   `json:"auto_downloading,omitempty"`
	ExpectedInstallPath string `json:"expected_install_path"`
	EasyTierConfigured  bool   `json:"easytier_configured"`
	RouterDataPlaneDown bool   `json:"router_data_plane_down,omitempty"`
	EasyTierNetworkName string `json:"easytier_network_name,omitempty"`
	RouterMeshIP        string `json:"router_mesh_ip,omitempty"`
	DiagnosticHint      string `json:"diagnostic_hint,omitempty"`
	LastError           string `json:"last_error,omitempty"`
	UpdatedAt           string `json:"updated_at,omitempty"`
}

// GetEasyTierCoreInstallPath returns %LOCALAPPDATA%\Cairn\bin\easytier-core.exe.
func GetEasyTierCoreInstallPath() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "bin", easyTierBinaryName)
}

// FindEasyTierCoreBinary locates easytier-core.exe in priority order:
//  1. Same directory as CairnHelper.exe (portable bundle first)
//  2. %LOCALAPPDATA%\Cairn\bin\easytier-core.exe
//  3. System PATH
func FindEasyTierCoreBinary() string {
	exeDir := ""
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		exeDir = filepath.Dir(exePath)
	}
	return findEasyTierCoreBinaryIn(GetEasyTierCoreInstallPath(), exeDir, exec.LookPath)
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// hasEasyTierPacketDLL checks whether Packet.dll (case-insensitive) exists alongside binPath on Windows.
// Without Packet.dll, launching easytier-core.exe on Windows pops up a system DLL error dialog.
func hasEasyTierPacketDLL(binPath string) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	dir := filepath.Dir(binPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), easyTierPacketDLLName) {
			return true
		}
	}
	return false
}

func hasEasyTierWintunDLL(binPath string) bool {
	if strings.TrimSpace(binPath) == "" {
		return false
	}
	if runtime.GOOS != "windows" {
		return true
	}
	dir := filepath.Dir(binPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), easyTierWintunDLLName) {
			return true
		}
	}
	return false
}

func isEasyTierBinaryComplete(binPath string) bool {
	if strings.TrimSpace(binPath) == "" || !isRegularFile(binPath) {
		return false
	}
	return hasEasyTierPacketDLL(binPath)
}

func deriveSlash24Subnet(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
	if ip == nil {
		ip = net.ParseIP(DefaultRouterIP).To4()
	}
	if ip == nil {
		return "192.168.101.0/24"
	}
	return fmt.Sprintf("%d.%d.%d.0/24", ip[0], ip[1], ip[2])
}

func isEasyTierBinaryCompleteForTun(binPath string) bool {
	return isEasyTierBinaryComplete(binPath) && hasEasyTierWintunDLL(binPath)
}

func findEasyTierCoreBinaryIn(installPath, exeDir string, lookPath func(string) (string, error)) string {
	candidates := make([]string, 0, 2)
	if strings.TrimSpace(exeDir) != "" {
		candidates = append(candidates, filepath.Join(exeDir, easyTierBinaryName))
	}
	if strings.TrimSpace(installPath) != "" {
		candidates = append(candidates, installPath)
	}
	// First pass: prefer a directory that has easytier-core.exe + Packet.dll + wintun.dll (portable bundle first).
	for _, p := range candidates {
		if isEasyTierBinaryCompleteForTun(p) {
			return p
		}
	}
	// Second pass: fall back to any directory with easytier-core.exe + Packet.dll (sufficient for --no-tun).
	for _, p := range candidates {
		if isEasyTierBinaryComplete(p) {
			return p
		}
	}
	if lookPath != nil {
		if p, err := lookPath(easyTierBinaryName); err == nil && isEasyTierBinaryComplete(p) {
			return p
		}
		if p, err := lookPath("easytier-core"); err == nil && isEasyTierBinaryComplete(p) {
			return p
		}
	}
	return ""
}

func isUsableWebUIForwardHost(raw string) bool {
	h := strings.TrimSpace(raw)
	if h == "" {
		return false
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	return !ip.IsUnspecified() && !ip.IsLoopback()
}

// resolveWebUIForwardHost picks the primary WebUI :80 management forward target:
//  1. homeLANIP (e.g. 192.168.101.1) — cairn WebUI binds the router LAN IP, not 0.0.0.0 or RouterMeshIP
//  2. routerMeshIP — fallback only when homeLANIP is empty or unusable
// ADR-014 proxy forwarder addresses (roaming_forward_addr:roaming_forward_port) are strictly
// excluded here so they never hijack the WebUI /api/session management tunnel.
func resolveWebUIForwardHost(homeLANIP, routerMeshIP string) string {
	if isUsableWebUIForwardHost(homeLANIP) {
		return strings.TrimSpace(homeLANIP)
	}
	if isUsableWebUIForwardHost(routerMeshIP) {
		return strings.TrimSpace(routerMeshIP)
	}
	if h := strings.TrimSpace(homeLANIP); h != "" {
		return h
	}
	return strings.TrimSpace(routerMeshIP)
}

// buildEasyTierNoTunArgs constructs pure user-space zero-driver CLI arguments for easytier-core.exe.
// No TUN adapter, no kernel driver, no UAC elevation required.
// NetworkSecret is intentionally passed via ET_NETWORK_SECRET env var rather than CLI args.
// WebUI management --port-forward target priority:
//  1. homeLANIP:<routerPort> (primary — cairn binds homeLANIP:80)
//  2. cfg.RouterMeshIP:<routerPort> (fallback only when homeLANIP is empty/unusable)
func buildEasyTierNoTunArgs(cfg EasyTierRoamingConfig, homeLANIP string, internalForwardPort int, routerPort int) []string {
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	targetHost := resolveWebUIForwardHost(homeLANIP, cfg.RouterMeshIP)
	targetPort := routerPort
	args := []string{
		"--no-tun",
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--network-name", strings.TrimSpace(cfg.NetworkName),
	}
	for _, p := range resolveEasyTierPeers(cfg.Peers) {
		args = append(args, "-p", p)
	}
	args = append(args, "--compression", easyTierCompressionAlgo)
	if cfg.EnableKCP {
		args = append(args, "--enable-kcp-proxy")
	}
	forwardSpec := fmt.Sprintf("tcp://127.0.0.1:%d/%s:%d", internalForwardPort, targetHost, targetPort)
	args = append(args, "--port-forward", forwardSpec)
	return args
}

// writeEasyTierLoopbackSocks5Config writes a minimal, secret-free TOML config file
// instructing easytier-core to bind its built-in SOCKS5 proxy strictly to 127.0.0.1:<port>
// (whereas CLI `--socks5 <port>` binds 0.0.0.0:<port>).
func writeEasyTierLoopbackSocks5Config(socks5Port int) (string, error) {
	if socks5Port < 1 || socks5Port > 65535 {
		return "", fmt.Errorf("无效的本地 SOCKS5 端口: %d", socks5Port)
	}
	f, err := os.CreateTemp("", "cairn-et-socks5-*.toml")
	if err != nil {
		return "", err
	}
	path := f.Name()
	_ = f.Chmod(0600)
	content := fmt.Sprintf("socks5_proxy = \"socks5://127.0.0.1:%d\"\n", socks5Port)
	if _, wErr := f.WriteString(content); wErr != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", wErr
	}
	if cErr := f.Close(); cErr != nil {
		_ = os.Remove(path)
		return "", cErr
	}
	return path, nil
}

// buildEasyTierNoTunArgsWithSocks5 builds zero-driver EasyTier CLI arguments with an optional
// minimal loopback-only SOCKS5 TOML config file (preceding CLI flags, which override TOML).
func buildEasyTierNoTunArgsWithSocks5(cfg EasyTierRoamingConfig, homeLANIP string, internalForwardPort int, routerPort int, socks5CfgPath string) []string {
	base := buildEasyTierNoTunArgs(cfg, homeLANIP, internalForwardPort, routerPort)
	if strings.TrimSpace(socks5CfgPath) == "" {
		return base
	}
	args := make([]string, 0, len(base)+2)
	args = append(args, base...)
	args = append(args, "-c", strings.TrimSpace(socks5CfgPath))
	return args
}

// buildEasyTierTunArgs constructs full TUN virtual-adapter CLI arguments for easytier-core.exe
// managed by CairnRoamingSvc. Compared to buildEasyTierNoTunArgs, it omits --no-tun so EasyTier
// creates the Wintun adapter and injects the company router's LAN subnet route (e.g. 192.168.101.0/24),
// while retaining --port-forward so 127.0.0.1:<localProxyPort> continues to work seamlessly.
// NetworkSecret is intentionally passed via ET_NETWORK_SECRET env var rather than CLI args.
// WebUI management --port-forward target priority:
//  1. homeLANIP:<routerPort> (primary — cairn binds homeLANIP:80)
//  2. cfg.RouterMeshIP:<routerPort> (fallback only when homeLANIP is empty/unusable)
func buildEasyTierTunArgs(cfg EasyTierRoamingConfig, homeLANIP string, internalForwardPort int, routerPort int) []string {
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	targetHost := resolveWebUIForwardHost(homeLANIP, cfg.RouterMeshIP)
	targetPort := routerPort
	args := []string{
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--dev-name", easyTierTunDevName,
		"--network-name", strings.TrimSpace(cfg.NetworkName),
	}
	for _, p := range resolveEasyTierPeers(cfg.Peers) {
		args = append(args, "-p", p)
	}
	args = append(args, "--compression", easyTierCompressionAlgo, "--mtu", easyTierTunMTU)
	if cfg.EnableKCP {
		args = append(args, "--enable-kcp-proxy")
	}
	if internalForwardPort > 0 && targetHost != "" {
		forwardSpec := fmt.Sprintf("tcp://127.0.0.1:%d/%s:%d", internalForwardPort, targetHost, targetPort)
		args = append(args, "--port-forward", forwardSpec)
	}
	return args
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, fmt.Errorf("failed to allocate loopback port")
	}
	return addr.Port, nil
}

// RoamingTunnelManager manages:
//  1. A fixed loopback-only HTTP reverse proxy (default 127.0.0.1:18080) with SSE streaming support,
//     providing a permanent unified entry point for WorkBuddy and browsers at both office and home.
//  2. An automatic EasyTier --no-tun zero-driver child process that connects back to the office router
//     when RoamingGuardManager detects the laptop has left the office LAN.
type RoamingTunnelManager struct {
	lifecycleMu sync.Mutex
	mu          sync.RWMutex

	autoEnabled    bool
	tunModeEnabled bool
	localProxyPort int
	getRouterConn   func() (routerIP string, routerPort int, creds *PairingCache)
	onTunnelConn    func(endpoint string, latencyMs int64)
	onTunnelExited  func()
	onTunnelStopped func()
	onStateChanged  func()

	// Service IPC client & testable hooks
	svcClient          *RoamingServiceClient
	hasWintunFn        func(binPath string) bool
	svcInstalledFn     func() bool
	svcSCMStatusFn     func() RoamingServiceSCMStatus
	svcStatusFn        func(ctx context.Context) (RoamingSvcStatusResp, error)
	svcStartTunFn      func(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error)
	svcStopTunFn       func(ctx context.Context) (RoamingSvcStatusResp, error)
	findBinaryFn       func() string
	installPathFn      func() string
	downloadBaseURLOvr     string
	wintunMirrorZipURLs    []string
	directTargetOvr        string
	pickForwardPortFn      func() (int, error)
	pickSocks5PortFn       func() (int, error)
	probePortFn            func(ctx context.Context, port int) (bool, int64)
	probeRelayFn           func(ctx context.Context, peers []string) bool
	fetchRelayPoolFn       func(ctx context.Context) []string
	relayFallbackThreshold time.Duration
	relayFallbackCooldown  time.Duration
	startProcessFn         func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
	roamingForwardResolver func() (string, int)

	// Local unified reverse proxy state
	proxyLn             net.Listener
	proxyServer         *http.Server
	proxyListenErr      string
	proxyTransport      *http.Transport
	listenRetryAttempts int
	listenRetryDelay    time.Duration

	// Current routing target state
	activeMode         string
	activeTargetURL    string
	lastRoamingState   string
	lastHomeProfile    *RoamingHomeProfile
	tunnelRunning      bool
	tunnelConnected    bool
	tunActive          bool
	tunVirtualIP       string
	lastTunFallbackErr string
	tunnelForwardPort  int
	tunnelSocks5Port   int
	tunnelSocks5CfgPath string
	tunnelLatencyMs    int64
	tunnelGatewayFP    string
	tunnelCancel       context.CancelFunc
	tunnelDone         chan struct{}
	tunnelCmd          *exec.Cmd
	tunnelLogBuf       *limitedBuffer
	connectingSince        time.Time
	routerDataPlaneDownMsg string
	relayProbeAt           time.Time
	relayProbeKey          string
	relayProbeOK           bool
	relayFallbackAt        time.Time
	relayFallbackInFlight  bool
	lastError              string
	updatedAt          string
	started            bool

	// Engine download serialization & silent office-LAN pre-download guard
	downloadMu                 sync.Mutex
	autoPredownloadInFlight    bool
	autoPredownloadLastAttempt time.Time
	autoPredownloadCooldown    time.Duration
	autoPredownloadCancel      context.CancelFunc

	// Lifecycle cancel context for aborting in-flight service readiness waits & async downloads on Stop()
	mgrCtx    context.Context
	mgrCancel context.CancelFunc
	bgWG      sync.WaitGroup
	stopped   bool

	// Service readiness wait (eliminates self-update / SCM 1s restart race) & degraded->TUN auto-upgrade
	svcReadyWaitTimeout     time.Duration
	svcReadyPollInterval    time.Duration
	tunUpgradeInFlight      bool
	tunUpgradeNextAllowed   time.Time
	tunUpgradeFailCount     int
	tunUpgradeBaseBackoff   time.Duration
	tunUpgradeCheckCooldown time.Duration
	tunUpgradePollInterval  time.Duration
}

func NewRoamingTunnelManager(
	autoEnabled bool,
	localProxyPort int,
	getRouterConn func() (string, int, *PairingCache),
) *RoamingTunnelManager {
	svcClient := NewRoamingServiceClient("", "")
	m := &RoamingTunnelManager{
		autoEnabled:    autoEnabled,
		tunModeEnabled: true,
		localProxyPort: NormalizeRoamingLocalProxyPort(localProxyPort),
		getRouterConn:  getRouterConn,
		svcClient:      svcClient,
		hasWintunFn:    hasEasyTierWintunDLL,
		svcInstalledFn: IsRoamingServiceInstalled,
		svcSCMStatusFn: QueryRoamingServiceSCMStatus,
		svcStatusFn:    svcClient.Status,
		svcStartTunFn:  svcClient.StartTun,
		svcStopTunFn:   svcClient.StopTun,
		findBinaryFn:   FindEasyTierCoreBinary,
		installPathFn:  GetEasyTierCoreInstallPath,
		activeMode:     RoamingTunnelModeUnavailable,
		proxyTransport: &http.Transport{
			Proxy: nil, // Never inherit system/env HTTP proxy for LAN or loopback tunnel targets
			DialContext: (&net.Dialer{
				Timeout:   8 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:          64,
			IdleConnTimeout:       90 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 2 * time.Second,
		},
	}
	m.pickForwardPortFn = pickFreeLoopbackPort
	m.pickSocks5PortFn = pickFreeLoopbackPort
	m.probePortFn = defaultProbeLoopbackPort
	m.probeRelayFn = defaultProbeEasyTierRelayReachable
	m.startProcessFn = defaultStartEasyTierProcess
	m.autoPredownloadCooldown = defaultAutoPredownloadCooldown
	m.listenRetryAttempts = 8
	m.listenRetryDelay = 300 * time.Millisecond
	m.mgrCtx, m.mgrCancel = context.WithCancel(context.Background())
	m.svcReadyWaitTimeout = 4 * time.Second
	m.svcReadyPollInterval = 300 * time.Millisecond
	m.tunUpgradeBaseBackoff = 15 * time.Second
	m.tunUpgradeCheckCooldown = 5 * time.Second
	m.tunUpgradePollInterval = 10 * time.Second
	return m
}

func (m *RoamingTunnelManager) SetOnTunnelConnected(fn func(endpoint string, latencyMs int64)) {
	m.mu.Lock()
	m.onTunnelConn = fn
	m.mu.Unlock()
}

func (m *RoamingTunnelManager) SetOnTunnelExited(fn func()) {
	m.mu.Lock()
	m.onTunnelExited = fn
	m.mu.Unlock()
}

func (m *RoamingTunnelManager) notifyTunnelExited() {
	m.mu.RLock()
	fn := m.onTunnelExited
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (m *RoamingTunnelManager) SetOnTunnelStopped(fn func()) {
	m.mu.Lock()
	m.onTunnelStopped = fn
	m.mu.Unlock()
}

func (m *RoamingTunnelManager) notifyTunnelStopped() {
	m.mu.RLock()
	fn := m.onTunnelStopped
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// ActiveNoTunSocks5Addr returns "127.0.0.1:<port>" when currently connected via the
// zero-driver (--no-tun) roaming tunnel with local loopback SOCKS5 enabled.
// Returns "" when on direct LAN, full TUN mode, or disconnected.
func (m *RoamingTunnelManager) ActiveNoTunSocks5Addr() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.tunnelRunning || !m.tunnelConnected || m.tunActive {
		return ""
	}
	if m.activeMode != RoamingTunnelModeTunnel {
		return ""
	}
	if m.tunnelSocks5Port <= 0 {
		return ""
	}
	return fmt.Sprintf("127.0.0.1:%d", m.tunnelSocks5Port)
}

func (m *RoamingTunnelManager) SetOnStateChanged(fn func()) {
	m.mu.Lock()
	m.onStateChanged = fn
	m.mu.Unlock()
}

func (m *RoamingTunnelManager) notifyStateChanged() {
	m.mu.RLock()
	fn := m.onStateChanged
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// RoamingTunnelQuickState is a lock-only, zero-I/O snapshot safe to read from the Win32 UI thread.
type RoamingTunnelQuickState struct {
	Mode            string
	TunnelRunning   bool
	TunnelConnected bool
	TunActive       bool
	LocalProxyPort  int
	ProxyListening  bool
}

func (m *RoamingTunnelManager) QuickState() RoamingTunnelQuickState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return RoamingTunnelQuickState{
		Mode:            m.activeMode,
		TunnelRunning:   m.tunnelRunning,
		TunnelConnected: m.tunnelConnected,
		TunActive:       m.tunActive,
		LocalProxyPort:  m.localProxyPort,
		ProxyListening:  m.proxyLn != nil,
	}
}

// IsRoamingTunnelConnected reports whether the roaming tunnel (either full TUN or zero-driver --no-tun)
// is currently connected to the home router.
func (m *RoamingTunnelManager) IsRoamingTunnelConnected() bool {
	st := m.QuickState()
	if !st.TunnelConnected {
		return false
	}
	return st.TunActive || st.Mode == RoamingTunnelModeEasyTierTun || st.Mode == RoamingTunnelModeTunnel
}

// ActiveUnifiedEntryURL returns "http://127.0.0.1:<localProxyPort>" when the unified local
// proxy is listening and the home roaming tunnel (zero-driver or TUN) is connected.
func (m *RoamingTunnelManager) ActiveUnifiedEntryURL() string {
	st := m.QuickState()
	if !st.ProxyListening || st.LocalProxyPort <= 0 {
		return ""
	}
	if st.TunnelConnected && (st.Mode == RoamingTunnelModeTunnel || st.Mode == RoamingTunnelModeEasyTierTun || st.TunActive) {
		return fmt.Sprintf("http://127.0.0.1:%d", st.LocalProxyPort)
	}
	return ""
}

func (m *RoamingTunnelManager) LocalProxyPort() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.localProxyPort
}

func (m *RoamingTunnelManager) SetTunMode(enabled bool) {
	m.mu.Lock()
	m.tunModeEnabled = enabled
	m.mu.Unlock()
}

// SetRouterDataPlaneDown records or clears a router-reported EasyTier data-plane down warning
// so both manual sync and background LAN auto-sync surface it truthfully in Status().
func (m *RoamingTunnelManager) SetRouterDataPlaneDown(msg string) {
	m.mu.Lock()
	m.routerDataPlaneDownMsg = strings.TrimSpace(msg)
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()
	m.notifyStateChanged()
}

// ReevaluateCurrentState re-applies the latest roaming state (e.g. after installing/uninstalling CairnRoamingSvc).
func (m *RoamingTunnelManager) ReevaluateCurrentState() {
	m.mu.Lock()
	m.tunUpgradeFailCount = 0
	m.tunUpgradeNextAllowed = time.Time{}
	lastState := m.lastRoamingState
	lastProf := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	m.mu.Unlock()
	if lastState == "" {
		return
	}
	if lastState == RoamingStateRoamingExposed || lastState == RoamingStateRoamingTunnelHome {
		m.stopEasyTierTunnel()
		m.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, lastProf)
		return
	}
	m.OnRoamingStateChanged(RoamingStatus{State: lastState}, lastProf)
}

// ConnectWithProfile immediately launches the zero-driver EasyTier --no-tun tunnel using the supplied
// roaming profile and waits until the local loopback unified entry (http://127.0.0.1:<localProxyPort>)
// can reach the remote company router, or until waitTimeout / ctx expires.
func (m *RoamingTunnelManager) ConnectWithProfile(ctx context.Context, prof RoamingHomeProfile, waitTimeout time.Duration) (string, error) {
	if prof.EasyTierRoaming == nil || strings.TrimSpace(prof.EasyTierRoaming.NetworkName) == "" || strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP) == "" {
		return "", fmt.Errorf("漫游档案缺少有效的 EasyTier 组网配置")
	}
	binPath := m.findBinary()
	if binPath == "" {
		return "", fmt.Errorf("%s", MissingEasyTierBundleMessage)
	}
	if err := m.Start(); err != nil {
		return "", fmt.Errorf("启动本机漫游代理入口失败：%w", err)
	}
	if waitTimeout <= 0 {
		waitTimeout = DefaultRoamingInviteWaitWindow
	}

	// Restart any existing tunnel process so the newly supplied invite profile takes effect immediately.
	m.stopEasyTierTunnel()

	m.mu.Lock()
	m.autoEnabled = true
	m.lastRoamingState = RoamingStateRoamingExposed
	m.lastHomeProfile = cloneRoamingHomeProfile(&prof, false)
	m.lastError = ""
	m.updatedAt = time.Now().Format("15:04:05")
	proxyPort := m.localProxyPort
	m.mu.Unlock()

	m.ensureEasyTierTunnelStarted(binPath, *prof.EasyTierRoaming, prof.HomeLANIP, prof.HomeRouterPort, "")

	entryURL := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	probeRC := NewRouterClient(prof.HomeLANIP, prof.HomeRouterPort)
	probeRC.BaseURL = entryURL

	waitCtx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		m.mu.RLock()
		running := m.tunnelRunning
		connected := m.tunnelConnected
		mode := m.activeMode
		lastErr := m.lastError
		m.mu.RUnlock()

		if connected && (mode == RoamingTunnelModeTunnel || mode == RoamingTunnelModeEasyTierTun) {
			stepCtx, stepCancel := context.WithTimeout(waitCtx, 8*time.Second)
			res := probeRC.ProbeSession(stepCtx)
			stepCancel()
			if res.Reachable {
				return entryURL, nil
			}
		} else if !running && lastErr != "" {
			return "", fmt.Errorf("建立 EasyTier 零驱动隧道失败：%s", lastErr)
		}

		select {
		case <-waitCtx.Done():
			m.mu.RLock()
			errDetail := m.lastError
			logBuf := m.tunnelLogBuf
			m.mu.RUnlock()
			if errDetail != "" {
				return "", fmt.Errorf("等待 EasyTier 零驱动隧道连通公司路由器超时（%d 秒）：%s", int(waitTimeout.Seconds()), errDetail)
			}
			if diag := extractSanitizedEasyTierDiagLines(logBuf.String(), prof.EasyTierRoaming.NetworkSecret, 2); diag != "" {
				return "", fmt.Errorf("等待 EasyTier 零驱动隧道连通公司路由器超时（%d 秒），进程日志：%s", int(waitTimeout.Seconds()), diag)
			}
			return "", fmt.Errorf("等待 EasyTier 零驱动隧道连通公司路由器超时（%d 秒），请确认公司路由器已开启 EasyTier 异地组网且网络通畅", int(waitTimeout.Seconds()))
		case <-ticker.C:
		}
	}
}

var loopbackProbeHTTPClient = &http.Client{
	Timeout: 8000 * time.Millisecond,
	Transport: &http.Transport{
		Proxy:                 nil,
		DisableKeepAlives:     true,
		DialContext:           (&net.Dialer{Timeout: 4000 * time.Millisecond}).DialContext,
		ResponseHeaderTimeout: 6000 * time.Millisecond,
	},
}

// defaultProbeLoopbackPort verifies real end-to-end router reachability through
// EasyTier's local port-forward by issuing an HTTP GET /api/session instead of a
// TCP-only dial (which would false-positive as soon as EasyTier binds 127.0.0.1).
// Uses an 8s overall budget (4s dial / 6s response header) so cellular hotspot +
// CGNAT relay latency never false-fails while staying responsive to ctx cancellation.
func defaultProbeLoopbackPort(ctx context.Context, port int) (bool, int64) {
	if port <= 0 {
		return false, 0
	}
	start := time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, 8000*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/session", port), nil)
	if err != nil {
		return false, 0
	}
	req.Header.Set("Accept", "application/json")
	resp, err := loopbackProbeHTTPClient.Do(req)
	if err != nil {
		return false, 0
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 500 {
		return false, 0
	}
	ms := time.Since(start).Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return true, ms
}

func defaultStartEasyTierProcess(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW: zero console flash
	}
	outBuf := newLimitedBuffer(16384)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	if err := cmd.Start(); err != nil {
		return nil, outBuf, err
	}
	return cmd, outBuf, nil
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func newLimitedBuffer(max int) *limitedBuffer {
	if max <= 0 {
		max = 8192
	}
	return &limitedBuffer{max: max}
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l == nil {
		return len(p), nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.max <= 0 {
		return len(p), nil
	}
	if len(p) >= l.max {
		l.buf.Reset()
		_, _ = l.buf.Write(p[len(p)-l.max:])
		return len(p), nil
	}
	if l.buf.Len()+len(p) > l.max {
		excess := l.buf.Len() + len(p) - l.max
		_ = l.buf.Next(excess)
	}
	_, _ = l.buf.Write(p)
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

var (
	ansiEscapeRe     = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	secretKeyValueRe = regexp.MustCompile(`(?i)\b(et_network_secret|network[_-]?secret|secret)\s*([:=])\s*["']?([^\s"',;\}\]]+)["']?`)
	secretCLIFlagRe  = regexp.MustCompile(`(?i)(--network-secret)\s+\S+`)
	etLatencyRe      = regexp.MustCompile(`(?i)(?:lat(?:ency)?(?:_ms)?|rtt(?:_ms)?|cost_ms)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*(?:ms)?|([0-9]+(?:\.[0-9]+)?)\s*ms\b`)
)

// parseEasyTierLinkQuality extracts the latest link mode ("p2p" | "relay" | "") and latency (ms)
// from easytier-core stdout/stderr logs without invoking any external binaries.
// Returns ("", 0) gracefully when no recognizable signal is present.
func parseEasyTierLinkQuality(raw string) (string, int64) {
	if strings.TrimSpace(raw) == "" {
		return "", 0
	}
	cleaned := ansiEscapeRe.ReplaceAllString(raw, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = strings.ReplaceAll(cleaned, "\r", "\n")
	lines := strings.Split(cleaned, "\n")

	var mode string
	var latencyMs int64

	// Walk newest-to-oldest so the latest route/connection state wins.
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)

		if latencyMs == 0 {
			if m := etLatencyRe.FindStringSubmatch(line); len(m) >= 3 {
				numStr := m[1]
				if numStr == "" {
					numStr = m[2]
				}
				if v, err := strconv.ParseFloat(numStr, 64); err == nil && v > 0 && v < 10000 {
					ms := int64(math.Round(v))
					if ms < 1 {
						ms = 1
					}
					latencyMs = ms
				}
			}
		}

		if mode == "" {
			switch {
			case strings.Contains(lower, "hole_punch") && (strings.Contains(lower, "success") || strings.Contains(lower, "succeed") || strings.Contains(lower, "done") || strings.Contains(lower, "established")),
				strings.Contains(lower, "punch_hole") && (strings.Contains(lower, "success") || strings.Contains(lower, "succeed") || strings.Contains(lower, "established")),
				strings.Contains(lower, "conn_type=p2p"),
				strings.Contains(lower, "conn_type: p2p"),
				strings.Contains(lower, "direct p2p"),
				strings.Contains(lower, "p2p connected"),
				strings.Contains(lower, "p2p_direct"),
				strings.Contains(lower, "direct peer connection"):
				mode = "p2p"
			case strings.Contains(lower, "conn_type=relay"),
				strings.Contains(lower, "conn_type: relay"),
				strings.Contains(lower, "via relay"),
				strings.Contains(lower, "relay_peer"),
				strings.Contains(lower, "using relay"),
				strings.Contains(lower, "fallback to relay"),
				strings.Contains(lower, "proxy_peer"),
				strings.Contains(lower, "next_hop_peer"):
				mode = "relay"
			}
		}

		if mode != "" && latencyMs > 0 {
			break
		}
	}
	return mode, latencyMs
}

// extractSanitizedEasyTierDiagLines extracts the last maxLines non-empty diagnostic lines from
// easytier-core stdout/stderr and strips ANSI codes plus any network_secret values.
func extractSanitizedEasyTierDiagLines(raw string, networkSecret string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 2
	}
	cleaned := ansiEscapeRe.ReplaceAllString(raw, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = strings.ReplaceAll(cleaned, "\r", "\n")
	rawLines := strings.Split(cleaned, "\n")

	nonEmpty := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		t := strings.TrimSpace(line)
		if t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	if len(nonEmpty) == 0 {
		return ""
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}

	sec := strings.TrimSpace(networkSecret)
	sanitized := make([]string, 0, len(nonEmpty))
	for _, line := range nonEmpty {
		s := line
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
		s = secretKeyValueRe.ReplaceAllString(s, "${1}${2}***")
		s = secretCLIFlagRe.ReplaceAllString(s, "${1} ***")
		if len(s) > 240 {
			s = s[:240] + "..."
		}
		sanitized = append(sanitized, s)
	}
	return strings.Join(sanitized, " | ")
}

// Start launches the loopback-only unified HTTP reverse proxy on 127.0.0.1:<localProxyPort>.
func (m *RoamingTunnelManager) Start() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	m.stopped = false
	if m.mgrCtx == nil || m.mgrCtx.Err() != nil {
		m.mgrCtx, m.mgrCancel = context.WithCancel(context.Background())
	}
	if m.started && m.proxyLn != nil {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	port := m.localProxyPort
	m.mu.Unlock()

	return m.startProxyListener(port)
}

func (m *RoamingTunnelManager) startProxyListener(port int) error {
	m.stopProxyListener()

	m.mu.RLock()
	maxAttempts := m.listenRetryAttempts
	retryDelay := m.listenRetryDelay
	m.mu.RUnlock()
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	if retryDelay <= 0 {
		retryDelay = 300 * time.Millisecond
	}

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	var ln net.Listener
	var err error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		ln, err = net.Listen("tcp", addr)
		if err == nil {
			break
		}
		if port == 0 || attempt == maxAttempts {
			break
		}
		time.Sleep(retryDelay)
	}
	if err != nil {
		m.mu.Lock()
		m.proxyListenErr = fmt.Sprintf("无法监听 %s: %v", addr, err)
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
		return err
	}

	srv := &http.Server{
		Handler:           http.HandlerFunc(m.serveUnifiedProxy),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      0, // Explicitly disabled for long-running SSE streams
		IdleTimeout:       120 * time.Second,
	}

	m.mu.Lock()
	m.proxyLn = ln
	m.proxyServer = srv
	m.proxyListenErr = ""
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		m.localProxyPort = tcpAddr.Port
	}
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (m *RoamingTunnelManager) stopProxyListener() {
	m.mu.Lock()
	srv := m.proxyServer
	ln := m.proxyLn
	m.proxyServer = nil
	m.proxyLn = nil
	m.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

// Stop gracefully shuts down any running EasyTier child process (including CairnRoamingSvc TUN),
// background downloads/upgrades, and the local proxy listener.
func (m *RoamingTunnelManager) Stop() {
	m.stopWithOptions(true)
}

// StopForSelfUpdate releases local listeners and child handles during self-update handoff
// WITHOUT sending /svc/stop-tun to CairnRoamingSvc, so the newly spawned helper's roaming TUN
// tunnel is never accidentally killed by the exiting old process.
func (m *RoamingTunnelManager) StopForSelfUpdate() {
	m.stopWithOptions(false)
}

func (m *RoamingTunnelManager) stopWithOptions(stopServiceTun bool) {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()

	m.mu.Lock()
	m.stopped = true
	preCancel := m.autoPredownloadCancel
	m.autoPredownloadCancel = nil
	oldMgrCancel := m.mgrCancel
	m.mgrCancel = nil
	m.mu.Unlock()
	if preCancel != nil {
		preCancel()
	}
	if oldMgrCancel != nil {
		oldMgrCancel()
	}

	m.stopEasyTierTunnelWithOptions(stopServiceTun)
	m.stopProxyListener()
	m.bgWG.Wait()
	// Final sweep so no in-flight upgrade goroutine could leave an EasyTier tunnel running.
	m.stopEasyTierTunnelWithOptions(stopServiceTun)

	m.mu.Lock()
	m.started = false
	m.mgrCtx = nil
	m.mu.Unlock()
}

// ApplyConfig updates AutoTunnelEnabled and/or LocalProxyPort at runtime.
func (m *RoamingTunnelManager) ApplyConfig(autoEnabled *bool, proxyPort *int) error {
	return m.ApplyConfigWithTun(autoEnabled, nil, proxyPort)
}

// ApplyConfigWithTun updates AutoTunnelEnabled, TunModeEnabled, and/or LocalProxyPort at runtime.
func (m *RoamingTunnelManager) ApplyConfigWithTun(autoEnabled *bool, tunMode *bool, proxyPort *int) error {
	if proxyPort != nil && (*proxyPort < 1 || *proxyPort > 65535) {
		return fmt.Errorf("本地统一入口端口必须在 1 ~ 65535 之间")
	}

	m.mu.Lock()
	portChanged := false
	tunModeChanged := false
	if autoEnabled != nil {
		m.autoEnabled = *autoEnabled
	}
	if tunMode != nil && *tunMode != m.tunModeEnabled {
		m.tunModeEnabled = *tunMode
		tunModeChanged = true
		m.tunUpgradeFailCount = 0
		m.tunUpgradeNextAllowed = time.Time{}
		if !*tunMode {
			m.lastTunFallbackErr = ""
		}
	}
	if proxyPort != nil && *proxyPort != m.localProxyPort {
		m.localProxyPort = *proxyPort
		portChanged = true
	}
	started := m.started
	newPort := m.localProxyPort
	newAuto := m.autoEnabled
	lastState := m.lastRoamingState
	lastProf := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()

	var listenErr error
	if started && portChanged {
		listenErr = m.startProxyListener(newPort)
	}

	if !newAuto {
		m.stopEasyTierTunnel()
		m.mu.Lock()
		if m.activeMode == RoamingTunnelModeTunnel || m.activeMode == RoamingTunnelModeEasyTierTun || m.activeMode == RoamingTunnelModeConnecting || m.activeMode == RoamingTunnelModeMissingBinary {
			m.activeMode = RoamingTunnelModeDisabled
			m.activeTargetURL = ""
		}
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
	} else if tunModeChanged && (lastState == RoamingStateRoamingExposed || lastState == RoamingStateRoamingTunnelHome) {
		m.stopEasyTierTunnel()
		m.OnRoamingStateChanged(RoamingStatus{State: RoamingStateRoamingExposed}, lastProf)
	} else if lastState != "" {
		m.OnRoamingStateChanged(RoamingStatus{State: lastState}, lastProf)
	}

	return listenErr
}

// TunnelReachability is queried by RoamingGuardManager.CheckOnce so that while away from the office
// with the built-in EasyTier --no-tun tunnel connected, RoamingGuard stays in roaming_tunnel_home.
func (m *RoamingTunnelManager) TunnelReachability() (bool, string, int64) {
	m.mu.RLock()
	running := m.tunnelRunning
	connected := m.tunnelConnected
	tunActive := m.tunActive
	fwdPort := m.tunnelForwardPort
	lat := m.tunnelLatencyMs
	meshIP := ""
	if m.lastHomeProfile != nil && m.lastHomeProfile.EasyTierRoaming != nil {
		meshIP = m.lastHomeProfile.EasyTierRoaming.RouterMeshIP
	}
	probeFn := m.probePortFn
	m.mu.RUnlock()

	if !running || !connected || fwdPort <= 0 {
		return false, "", 0
	}
	if probeFn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 8000*time.Millisecond)
		ok, probeLat := probeFn(ctx, fwdPort)
		cancel()
		if !ok {
			return false, "", 0
		}
		if probeLat > 0 {
			lat = probeLat
		}
	}
	ep := fmt.Sprintf("127.0.0.1:%d", fwdPort)
	if meshIP != "" {
		if tunActive {
			ep = fmt.Sprintf("EasyTier 原IP直连 (%s)", meshIP)
		} else {
			ep = fmt.Sprintf("EasyTier 零驱动 (%s)", meshIP)
		}
	}
	return true, ep, lat
}

func (m *RoamingTunnelManager) closeProxyIdleConnections() {
	m.mu.RLock()
	tr := m.proxyTransport
	m.mu.RUnlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
}

// ForceReconnectAfterResume probes an active roaming tunnel after laptop sleep/wake or network change.
// If the machine is in away roaming mode and the EasyTier tunnel is stale (false-online) or disconnected,
// it silently tears down stale sockets/process and triggers a clean reconnect.
func (m *RoamingTunnelManager) ForceReconnectAfterResume(ctx context.Context, currentRoamingState RoamingStatus, profWithSecret *RoamingHomeProfile) (bool, string) {
	if m == nil {
		return false, "随身护航模块未初始化"
	}
	m.closeProxyIdleConnections()

	m.mu.RLock()
	autoOn := m.autoEnabled
	running := m.tunnelRunning
	connected := m.tunnelConnected
	fwdPort := m.tunnelForwardPort
	probeFn := m.probePortFn
	lastProf := m.lastHomeProfile
	m.mu.RUnlock()

	if !autoOn {
		return false, "随身护航未开启，跳过重连"
	}
	if currentRoamingState.State == RoamingStateAtHomeLAN {
		return false, "当前已回到路由器局域网，无需隧道重连"
	}
	prof := profWithSecret
	if prof == nil {
		prof = lastProf
	}
	if prof == nil || prof.EasyTierRoaming == nil || !prof.EasyTierRoaming.Enabled {
		return false, "未配置随身护航隧道参数"
	}

	// If tunnel reports running & connected, actively probe to detect sleep/wake false-online state.
	if running && connected && fwdPort > 0 && probeFn != nil {
		probeCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
		ok, _ := probeFn(probeCtx, fwdPort)
		cancel()
		if ok {
			return false, "随身护航隧道探活正常"
		}
	}

	// If an external (non-managed) roaming tunnel is already online, do not tear down or claim reconnect.
	if !running && currentRoamingState.State == RoamingStateRoamingTunnelHome {
		return false, "外部漫游隧道在线，无需重连"
	}

	// Tunnel is either disconnected or false-online: silently restart and reconnect via RoamingExposed transition
	// so OnRoamingStateChanged invokes ensureEasyTierTunnelStarted instead of treating it as external tunnel.
	m.stopEasyTierTunnelWithOptions(true)
	reconnectSt := currentRoamingState
	reconnectSt.State = RoamingStateRoamingExposed
	m.OnRoamingStateChanged(reconnectSt, prof)

	m.mu.RLock()
	restarted := m.tunnelRunning || m.activeMode == RoamingTunnelModeConnecting
	m.mu.RUnlock()
	if !restarted {
		return false, "当前网络条件未满足隧道重连（待网络恢复后自动重试）"
	}
	return true, "检测到随身护航隧道假在线/断连，已静默拉起重连"
}

// StopTunnelForHomeLAN immediately tears down an active EasyTier TUN / child process
// when RoamingGuardManager detects a physical home-LAN gateway or NIC IP, before
// probing the router LAN IP, so the TUN's /24 route never hijacks the Ethernet probe.
func (m *RoamingTunnelManager) StopTunnelForHomeLAN() bool {
	m.mu.Lock()
	active := m.tunnelRunning || m.tunnelConnected || m.tunActive
	m.relayFallbackAt = time.Time{}
	m.mu.Unlock()
	if !active {
		return false
	}
	m.stopEasyTierTunnel()
	return true
}

// ResetForRouterSwitch immediately stops any active roaming tunnel and clears cached
// home-profile state belonging to a previous router so switching or re-pairing never
// routes the new router's credentials through the old router's EasyTier tunnel.
func (m *RoamingTunnelManager) ResetForRouterSwitch() {
	m.stopEasyTierTunnel()
	m.mu.Lock()
	m.lastHomeProfile = nil
	m.routerDataPlaneDownMsg = ""
	m.relayFallbackAt = time.Time{}
	m.mu.Unlock()
	m.notifyStateChanged()
}

// OnRoamingStateChanged reacts to RoamingGuardManager state evaluations to switch the local unified
// proxy seamlessly between direct office LAN and the EasyTier --no-tun roaming tunnel.
func (m *RoamingTunnelManager) OnRoamingStateChanged(st RoamingStatus, profWithSecret *RoamingHomeProfile) {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.lastRoamingState = st.State
	if profWithSecret != nil {
		m.lastHomeProfile = cloneRoamingHomeProfile(profWithSecret, false)
		if et := profWithSecret.EasyTierRoaming; et != nil {
			if !et.Enabled {
				m.routerDataPlaneDownMsg = ""
			} else if et.IsRouterDataPlaneDown() {
				m.routerDataPlaneDownMsg = et.RouterDataPlaneDownMessage()
			} else if et.DataPlaneReady != nil || et.ChildRunning != nil || et.MeshReady != nil {
				m.routerDataPlaneDownMsg = ""
			}
		}
	}
	prof := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	autoEnabled := m.autoEnabled
	directOvr := m.directTargetOvr
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()

	homeLANIP := ""
	if prof != nil {
		homeLANIP = strings.TrimSpace(prof.HomeLANIP)
	}
	if homeLANIP == "" && m.getRouterConn != nil {
		if ip, _, _ := m.getRouterConn(); strings.TrimSpace(ip) != "" {
			homeLANIP = strings.TrimSpace(ip)
		}
	}

	gwFP := roamingGatewayFingerprint(st.LocalGateways, homeLANIP)
	hasExplicitEmptyGateways := st.LocalGateways != nil && len(filterValidGateways(st.LocalGateways)) == 0

	switch st.State {
	case RoamingStateAtHomeLAN:
		// Returned to office LAN: stop EasyTier child process (and service TUN if active) and switch unified proxy to direct LAN
		m.stopEasyTierTunnel()
		m.ensureServiceTunStoppedIfActive()
		target := m.resolveDirectTargetURL(prof, directOvr)
		m.mu.Lock()
		m.activeMode = RoamingTunnelModeDirectLAN
		m.activeTargetURL = target
		m.connectingSince = time.Time{}
		m.lastError = ""
		m.lastTunFallbackErr = ""
		m.tunVirtualIP = ""
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
		m.closeProxyIdleConnections()
		m.notifyStateChanged()
		// Silently pre-download zero-driver engine (easytier-core.exe + Packet.dll) while on office LAN
		m.maybeAutoPredownloadEngine(autoEnabled, prof)

	case RoamingStateRoamingTunnelHome:
		// If the external uplink gateway changed (e.g. Hotspot A -> Hotspot B) while EasyTier
		// is running, restart EasyTier immediately so it dials fresh on the new uplink with 0s backoff.
		// Ignore subset shrinkages (e.g. a stale secondary gateway disappearing while the active gateway stays).
		m.mu.Lock()
		needGatewayRestart := false
		if m.tunnelRunning && gwFP != "" && m.tunnelGatewayFP != "" && gwFP != m.tunnelGatewayFP {
			if isGatewaySubset(gwFP, m.tunnelGatewayFP) {
				m.tunnelGatewayFP = gwFP
			} else {
				needGatewayRestart = true
			}
		} else if m.tunnelRunning && gwFP != "" && m.tunnelGatewayFP == "" {
			m.tunnelGatewayFP = gwFP
		}
		m.mu.Unlock()
		if needGatewayRestart && autoEnabled && prof != nil && prof.EasyTierRoaming != nil &&
			prof.EasyTierRoaming.Enabled &&
			strings.TrimSpace(prof.EasyTierRoaming.NetworkName) != "" &&
			strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP) != "" {
			if binPath := m.findBinary(); binPath != "" {
				m.stopEasyTierTunnel()
				m.ensureEasyTierTunnelStarted(binPath, *prof.EasyTierRoaming, prof.HomeLANIP, prof.HomeRouterPort, gwFP)
				return
			}
		}

		// Either our built-in tunnel (TUN or zero-driver) is connected, or an external TUN/Mesh tunnel is active
		m.mu.Lock()
		m.routerDataPlaneDownMsg = ""
		if m.tunnelRunning && m.tunnelConnected && m.tunnelForwardPort > 0 {
			if m.tunActive {
				m.activeMode = RoamingTunnelModeEasyTierTun
			} else {
				m.activeMode = RoamingTunnelModeTunnel
			}
			m.activeTargetURL = fmt.Sprintf("http://127.0.0.1:%d", m.tunnelForwardPort)
			m.lastError = ""
		} else {
			// External mesh tunnel reachable (e.g. direct MeshTunnelIP or LAN IP over VPN)
			target := ""
			if st.ActiveEndpoint != "" {
				port := DefaultRouterPort
				if prof != nil && prof.HomeRouterPort > 0 {
					port = prof.HomeRouterPort
				}
				target = RouterBaseURL(st.ActiveEndpoint, port)
			} else {
				target = m.resolveDirectTargetURL(prof, directOvr)
			}
			m.activeMode = RoamingTunnelModeExternalTunnel
			m.activeTargetURL = target
		}
		m.updatedAt = time.Now().Format("15:04:05")
		needTunUpgrade := m.autoEnabled && m.tunModeEnabled && m.tunnelRunning && !m.tunActive
		m.mu.Unlock()
		m.notifyStateChanged()
		if needTunUpgrade {
			m.triggerDegradedTunUpgradeAsync()
		}

	case RoamingStateRoamingExposed:
		if !autoEnabled {
			m.stopEasyTierTunnel()
			m.mu.Lock()
			m.activeMode = RoamingTunnelModeDisabled
			m.activeTargetURL = ""
			m.lastError = ""
			m.updatedAt = time.Now().Format("15:04:05")
			m.mu.Unlock()
			return
		}
		if prof == nil || prof.EasyTierRoaming == nil || !prof.EasyTierRoaming.Enabled ||
			strings.TrimSpace(prof.EasyTierRoaming.NetworkName) == "" ||
			strings.TrimSpace(prof.EasyTierRoaming.RouterMeshIP) == "" {
			m.stopEasyTierTunnel()
			m.mu.Lock()
			m.activeMode = RoamingTunnelModeNotConfigured
			m.activeTargetURL = ""
			m.lastError = "路由器尚未开启或同步 EasyTier 异地组网配置"
			m.updatedAt = time.Now().Format("15:04:05")
			m.mu.Unlock()
			return
		}
		// Never launch EasyTier TUN when physical home-LAN topology (home gateway or
		// physical NIC IP in homeLANIP/24) is present — leave TUN stopped and let the
		// short transition retry re-probe the LAN once Ethernet/ARP settles.
		if homeLANIP != "" && hasHomeLANTopology(homeLANIP, st.LocalGateways, st.LocalPhysicalIPs) {
			m.stopEasyTierTunnel()
			m.mu.Lock()
			m.activeMode = RoamingTunnelModeUnavailable
			m.activeTargetURL = ""
			m.lastError = "检测到家庭/公司局域网物理拓扑，等待局域网直连就绪..."
			m.updatedAt = time.Now().Format("15:04:05")
			m.mu.Unlock()
			m.notifyStateChanged()
			return
		}
		// Transient offline gap (e.g. Ethernet unplugged before Wi-Fi DHCP finishes):
		// do NOT cold-start easytier-core.exe into an offline void (avoids 5-10s reconnect backoff).
		if hasExplicitEmptyGateways {
			m.mu.Lock()
			if !m.tunnelRunning {
				m.activeMode = RoamingTunnelModeUnavailable
				m.activeTargetURL = ""
				m.lastError = "当前网络切换中，等待外网默认网关就绪..."
				m.updatedAt = time.Now().Format("15:04:05")
			} else if !m.tunnelConnected {
				// Clear recorded gateway fingerprint so the next valid uplink gateway forces a fresh restart.
				m.tunnelGatewayFP = ""
			}
			m.mu.Unlock()
			return
		}
		binPath := m.findBinary()
		if binPath == "" {
			m.stopEasyTierTunnel()
			expectedPath := m.expectedInstallPath()
			incompletePath := m.findIncompleteBinaryPath()
			m.mu.Lock()
			m.activeMode = RoamingTunnelModeMissingBinary
			m.activeTargetURL = ""
			if incompletePath != "" {
				m.lastError = fmt.Sprintf("检测到 %s 缺少运行依赖 %s，已阻止启动避免系统报错，请在公司连路由器时重新获取零驱动引擎", easyTierBinaryName, easyTierPacketDLLName)
			} else {
				m.lastError = fmt.Sprintf("未检测到 %s（及 %s），请在公司连路由器时自动/一键下载或手动放入 %s", easyTierBinaryName, easyTierPacketDLLName, expectedPath)
			}
			m.updatedAt = time.Now().Format("15:04:05")
			m.mu.Unlock()
			return
		}
		// If EasyTier is already running but the external uplink gateway changed (e.g., offline -> hotspot,
		// hotspot A -> hotspot B, or new gateway appeared while not yet connected), restart it immediately
		// so it dials the relay/P2P fresh on the new uplink with 0s backoff.
		// Never restart if the new external gateway set is a non-empty subset of the previous one.
		m.mu.Lock()
		running := m.tunnelRunning
		connected := m.tunnelConnected
		prevGWFP := m.tunnelGatewayFP
		shouldRestart := false
		if running && gwFP != "" {
			if prevGWFP == "" {
				if !connected {
					shouldRestart = true
				} else {
					m.tunnelGatewayFP = gwFP
				}
			} else if gwFP != prevGWFP {
				if isGatewaySubset(gwFP, prevGWFP) {
					m.tunnelGatewayFP = gwFP
				} else {
					shouldRestart = true
				}
			}
		}
		m.mu.Unlock()
		if shouldRestart {
			m.stopEasyTierTunnel()
		}
		m.ensureEasyTierTunnelStarted(binPath, *prof.EasyTierRoaming, prof.HomeLANIP, prof.HomeRouterPort, gwFP)
		m.mu.RLock()
		needTunUpgrade := m.autoEnabled && m.tunModeEnabled && m.tunnelRunning && !m.tunActive
		m.mu.RUnlock()
		if needTunUpgrade {
			m.triggerDegradedTunUpgradeAsync()
		}

	default:
		// Unpaired
		m.stopEasyTierTunnel()
		m.mu.Lock()
		m.activeMode = RoamingTunnelModeUnavailable
		m.activeTargetURL = ""
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
	}
}

func (m *RoamingTunnelManager) resolveDirectTargetURL(prof *RoamingHomeProfile, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimRight(strings.TrimSpace(override), "/")
	}
	if prof != nil && strings.TrimSpace(prof.HomeLANIP) != "" {
		return RouterBaseURL(prof.HomeLANIP, prof.HomeRouterPort)
	}
	if m.getRouterConn != nil {
		ip, port, _ := m.getRouterConn()
		return RouterBaseURL(ip, port)
	}
	return RouterBaseURL(DefaultRouterIP, DefaultRouterPort)
}

func (m *RoamingTunnelManager) findBinary() string {
	m.mu.RLock()
	fn := m.findBinaryFn
	m.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return FindEasyTierCoreBinary()
}

func (m *RoamingTunnelManager) expectedInstallPath() string {
	m.mu.RLock()
	fn := m.installPathFn
	m.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return GetEasyTierCoreInstallPath()
}

func (m *RoamingTunnelManager) findIncompleteBinaryPath() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	candidates := make([]string, 0, 2)
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		candidates = append(candidates, filepath.Join(filepath.Dir(exePath), easyTierBinaryName))
	}
	if expected := strings.TrimSpace(m.expectedInstallPath()); expected != "" {
		if len(candidates) == 0 || !strings.EqualFold(candidates[0], expected) {
			candidates = append(candidates, expected)
		}
	}
	for _, p := range candidates {
		if isRegularFile(p) && !hasEasyTierPacketDLL(p) {
			return p
		}
	}
	return ""
}

// maybeAutoPredownloadEngine silently downloads easytier-core.exe + Packet.dll + wintun.dll in the background
// while the laptop is on the office LAN, auto-tunnel is enabled, EasyTier roaming is enabled on the
// router, and the local engine or wintun.dll is missing. Protected by in-flight and cooldown guards;
// failures stay silent so direct LAN usage is never disturbed.
func (m *RoamingTunnelManager) maybeAutoPredownloadEngine(autoEnabled bool, prof *RoamingHomeProfile) {
	if !autoEnabled {
		return
	}
	if prof == nil || prof.EasyTierRoaming == nil || !prof.EasyTierRoaming.Enabled {
		return
	}
	binPath := m.findBinary()
	needOnlyWintun := false
	if binPath != "" {
		if runtime.GOOS != "windows" || m.hasWintun(binPath) {
			return
		}
		needOnlyWintun = true
	}

	now := time.Now()
	m.mu.Lock()
	if m.stopped || m.autoPredownloadInFlight {
		m.mu.Unlock()
		return
	}
	cooldown := m.autoPredownloadCooldown
	if cooldown <= 0 {
		cooldown = defaultAutoPredownloadCooldown
	}
	if !m.autoPredownloadLastAttempt.IsZero() && now.Sub(m.autoPredownloadLastAttempt) < cooldown {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	m.autoPredownloadInFlight = true
	m.autoPredownloadLastAttempt = now
	m.autoPredownloadCancel = cancel
	m.bgWG.Add(1)
	m.mu.Unlock()

	go func() {
		defer m.bgWG.Done()
		defer func() {
			cancel()
			m.mu.Lock()
			m.autoPredownloadInFlight = false
			m.autoPredownloadCancel = nil
			m.mu.Unlock()
		}()
		if needOnlyWintun {
			_, _ = m.EnsureWintunDLLFromRouter(ctx, filepath.Dir(binPath))
			return
		}
		_, _ = m.DownloadEasyTierCoreFromRouter(ctx)
	}()
}

func (m *RoamingTunnelManager) hasWintun(binPath string) bool {
	m.mu.RLock()
	fn := m.hasWintunFn
	m.mu.RUnlock()
	if fn != nil {
		return fn(binPath)
	}
	return hasEasyTierWintunDLL(binPath)
}

func (m *RoamingTunnelManager) isServiceInstalled() bool {
	m.mu.RLock()
	fn := m.svcInstalledFn
	m.mu.RUnlock()
	if fn == nil {
		return false
	}
	return fn()
}

func (m *RoamingTunnelManager) queryServiceSCMStatus() RoamingServiceSCMStatus {
	m.mu.RLock()
	scmFn := m.svcSCMStatusFn
	instFn := m.svcInstalledFn
	m.mu.RUnlock()
	if scmFn != nil {
		st := scmFn()
		// Respect test overrides where svcInstalledFn is mocked explicitly without mocking svcSCMStatusFn.
		if instFn != nil {
			inst := instFn()
			if !inst {
				return RoamingServiceSCMStatus{Installed: false, State: "not_installed", BinaryMatches: true}
			}
			if !st.Installed {
				st.Installed = true
				st.State = "unknown"
				st.BinaryMatches = true
			}
		}
		return st
	}
	if instFn != nil && instFn() {
		return RoamingServiceSCMStatus{Installed: true, State: "unknown", BinaryMatches: true}
	}
	return RoamingServiceSCMStatus{Installed: false, State: "not_installed", BinaryMatches: true}
}

func (m *RoamingTunnelManager) queryServiceStatus() (RoamingSvcStatusResp, bool) {
	return m.queryServiceStatusWithContext(context.Background())
}

func (m *RoamingTunnelManager) queryServiceStatusWithContext(parent context.Context) (RoamingSvcStatusResp, bool) {
	m.mu.RLock()
	fn := m.svcStatusFn
	m.mu.RUnlock()
	if fn == nil {
		return RoamingSvcStatusResp{}, false
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 1500*time.Millisecond)
	defer cancel()
	st, err := fn(ctx)
	if err != nil || !st.Running {
		return RoamingSvcStatusResp{}, false
	}
	return st, true
}

// waitForServiceOnline checks CairnRoamingSvc readiness and smartly branches based on Windows SCM state:
//   - If service is not installed: return immediately with empty fallback reason.
//   - If service binary path mismatches current CairnHelper.exe or SCM state is STOPPED:
//     do NOT stall for 4s; fall back immediately with a clear white-box repair reason.
//   - If service is START_PENDING: allow up to 6s (or custom test timeout) for SCM startup.
//   - Otherwise (e.g. RUNNING but IPC still binding during hot-reload): poll up to 4s every 300ms.
func (m *RoamingTunnelManager) waitForServiceOnline(parent context.Context) (RoamingSvcStatusResp, bool, string) {
	if parent == nil {
		parent = context.Background()
	}
	m.mu.RLock()
	stopped := m.stopped
	curMgrCtx := m.mgrCtx
	m.mu.RUnlock()
	if stopped || (curMgrCtx != nil && curMgrCtx.Err() != nil) {
		return RoamingSvcStatusResp{}, false, ""
	}
	if st, ok := m.queryServiceStatusWithContext(parent); ok {
		return st, true, ""
	}
	scm := m.queryServiceSCMStatus()
	if !scm.Installed {
		return RoamingSvcStatusResp{}, false, ""
	}
	if scm.BinaryPath != "" && !scm.BinaryMatches {
		return RoamingSvcStatusResp{}, false, "已降级为零驱动模式：后台漫游服务路径与当前程序不一致，请点击「一键启动/修复服务」"
	}
	if scm.State == "stopped" {
		return RoamingSvcStatusResp{}, false, "已降级为零驱动模式：后台漫游服务未运行（已停止），请点击「一键启动/修复服务」"
	}

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return RoamingSvcStatusResp{}, false, ""
	}
	if m.mgrCtx == nil {
		m.mgrCtx, m.mgrCancel = context.WithCancel(context.Background())
	} else if m.mgrCtx.Err() != nil {
		m.mu.Unlock()
		return RoamingSvcStatusResp{}, false, ""
	}
	waitTimeout := m.svcReadyWaitTimeout
	pollInterval := m.svcReadyPollInterval
	mgrCtx := m.mgrCtx
	m.mu.Unlock()
	if waitTimeout <= 0 {
		waitTimeout = 4 * time.Second
	}
	// Give START_PENDING up to 6s in production (while respecting short custom timeouts in unit tests).
	if scm.State == "start_pending" && waitTimeout >= 4*time.Second && waitTimeout < 6*time.Second {
		waitTimeout = 6 * time.Second
	}
	if pollInterval <= 0 {
		pollInterval = 300 * time.Millisecond
	}

	waitCtx, cancel := context.WithTimeout(parent, waitTimeout)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			if parent.Err() != nil {
				return RoamingSvcStatusResp{}, false, ""
			}
			return RoamingSvcStatusResp{}, false, "已降级为零驱动模式：等待 CairnRoamingSvc 服务就绪超时，服务恢复后将自动切回原 IP 透传"
		case <-mgrCtx.Done():
			return RoamingSvcStatusResp{}, false, ""
		case <-ticker.C:
			if st, ok := m.queryServiceStatusWithContext(waitCtx); ok {
				return st, true, ""
			}
		}
	}
}

// triggerDegradedTunUpgradeAsync schedules a non-blocking upgrade check when running in degraded --no-tun mode.
func (m *RoamingTunnelManager) triggerDegradedTunUpgradeAsync() {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return
	}
	m.bgWG.Add(1)
	m.mu.Unlock()
	go func() {
		defer m.bgWG.Done()
		m.maybeUpgradeDegradedTunnelToTun()
	}()
}

// maybeUpgradeDegradedTunnelToTun checks whether CairnRoamingSvc has recovered while we are running
// in degraded --no-tun mode (tunModeEnabled && tunnelRunning && !tunActive). When confirmed online,
// it smoothly stops the --no-tun child process and upgrades back to full CairnRoamingSvc TUN mode,
// guarded by anti-reentrancy and exponential failure backoff.
func (m *RoamingTunnelManager) maybeUpgradeDegradedTunnelToTun() {
	now := time.Now()
	m.mu.Lock()
	if m.stopped || m.tunUpgradeInFlight || !m.autoEnabled || !m.tunModeEnabled || !m.tunnelRunning || m.tunActive {
		m.mu.Unlock()
		return
	}
	if m.lastRoamingState != RoamingStateRoamingExposed && m.lastRoamingState != RoamingStateRoamingTunnelHome {
		m.mu.Unlock()
		return
	}
	if m.lastHomeProfile == nil || m.lastHomeProfile.EasyTierRoaming == nil || !m.lastHomeProfile.EasyTierRoaming.Enabled ||
		strings.TrimSpace(m.lastHomeProfile.EasyTierRoaming.NetworkName) == "" ||
		strings.TrimSpace(m.lastHomeProfile.EasyTierRoaming.RouterMeshIP) == "" {
		m.mu.Unlock()
		return
	}
	if !m.tunUpgradeNextAllowed.IsZero() && now.Before(m.tunUpgradeNextAllowed) {
		m.mu.Unlock()
		return
	}
	prof := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	gwFP := m.tunnelGatewayFP
	baseBackoff := m.tunUpgradeBaseBackoff
	checkCooldown := m.tunUpgradeCheckCooldown
	m.tunUpgradeInFlight = true
	m.mu.Unlock()

	if baseBackoff <= 0 {
		baseBackoff = 15 * time.Second
	}
	if checkCooldown <= 0 {
		checkCooldown = 5 * time.Second
	}

	defer func() {
		m.mu.Lock()
		m.tunUpgradeInFlight = false
		m.mu.Unlock()
	}()

	binPath := m.findBinary()
	if binPath == "" || !m.hasWintun(binPath) {
		m.mu.Lock()
		m.tunUpgradeNextAllowed = time.Now().Add(baseBackoff)
		m.mu.Unlock()
		return
	}

	if _, svcOnline := m.queryServiceStatus(); !svcOnline {
		m.mu.Lock()
		m.tunUpgradeNextAllowed = time.Now().Add(checkCooldown)
		m.mu.Unlock()
		return
	}

	// Re-verify state before tearing down the working --no-tun tunnel.
	m.mu.RLock()
	stillEligible := !m.stopped && m.autoEnabled && m.tunModeEnabled && m.tunnelRunning && !m.tunActive &&
		(m.lastRoamingState == RoamingStateRoamingExposed || m.lastRoamingState == RoamingStateRoamingTunnelHome)
	m.mu.RUnlock()
	if !stillEligible {
		return
	}

	m.stopEasyTierTunnel()
	m.ensureEasyTierTunnelStarted(binPath, *prof.EasyTierRoaming, prof.HomeLANIP, prof.HomeRouterPort, gwFP)

	m.mu.Lock()
	if m.tunActive {
		m.tunUpgradeFailCount = 0
		m.tunUpgradeNextAllowed = time.Time{}
	} else {
		m.tunUpgradeFailCount++
		shift := m.tunUpgradeFailCount - 1
		if shift > 3 {
			shift = 3
		}
		backoff := baseBackoff << shift
		if backoff > 120*time.Second {
			backoff = 120 * time.Second
		}
		m.tunUpgradeNextAllowed = time.Now().Add(backoff)
	}
	m.mu.Unlock()
}

func (m *RoamingTunnelManager) ensureServiceTunStoppedIfActive() {
	st, ok := m.queryServiceStatus()
	if !ok || !st.TunActive {
		return
	}
	m.mu.RLock()
	stopFn := m.svcStopTunFn
	m.mu.RUnlock()
	if stopFn == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = stopFn(ctx)
}

// SetRoamingForwardResolver attaches an optional resolver for ADR-014 proxy/exit forwarding
// metadata from /api/remote-lan/client/bootstrap. WebUI :80 management --port-forward strictly
// uses homeLANIP:routerPort (falling back to RouterMeshIP:routerPort) and is never overridden here.
func (m *RoamingTunnelManager) SetRoamingForwardResolver(fn func() (string, int)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.roamingForwardResolver = fn
}

func (m *RoamingTunnelManager) ensureEasyTierTunnelStarted(binPath string, cfg EasyTierRoamingConfig, homeLANIP string, routerPort int, gwFP string) {
	m.mu.Lock()
	if m.stopped || m.tunnelRunning {
		m.mu.Unlock()
		return
	}
	tunModeEnabled := m.tunModeEnabled
	pickFn := m.pickForwardPortFn
	if pickFn == nil {
		pickFn = pickFreeLoopbackPort
	}
	startTunFn := m.svcStartTunFn
	probeFn := m.probePortFn
	m.mu.Unlock()

	effectiveCfg := cfg

	fwdPort, err := pickFn()
	if err != nil {
		m.mu.Lock()
		m.activeMode = RoamingTunnelModeUnavailable
		m.lastError = fmt.Sprintf("分配本机隧道转发端口失败: %v", err)
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
		return
	}

	// Prefer CairnRoamingSvc TUN mode when enabled, wintun.dll is present, and service is online.
	// When CairnRoamingSvc is installed but momentarily offline (e.g. SCM 1s restart window after self-update),
	// wait briefly for it to come back online before falling back to --no-tun.
	tunFallbackErr := ""
	if tunModeEnabled {
		_, svcOnline, waitReason := m.waitForServiceOnline(context.Background())
		if svcOnline {
			if !m.hasWintun(binPath) {
				tunFallbackErr = fmt.Sprintf("已降级为零驱动模式：缺少 %s（目录 %s），请先连回公司路由器自动补齐或点击重试", easyTierWintunDLLName, filepath.Dir(binPath))
			} else if startTunFn == nil {
				tunFallbackErr = "已降级为零驱动模式：TUN 服务客户端未初始化"
			} else {
				m.mu.RLock()
				stoppedBeforeTun := m.stopped
				m.mu.RUnlock()
				if stoppedBeforeTun {
					return
				}
				svcBinPath := selectServiceTunBinPath(binPath)
				svcReq := RoamingSvcStartTunReq{
					BinPath:          svcBinPath,
					NetworkName:      effectiveCfg.NetworkName,
					NetworkSecret:    effectiveCfg.NetworkSecret,
					RouterMeshIP:     effectiveCfg.RouterMeshIP,
					Peers:            effectiveCfg.Peers,
					EnableKCP:        effectiveCfg.EnableKCP,
					HomeLANIP:        homeLANIP,
					HomeRouterPort:   routerPort,
					LocalForwardPort: fwdPort,
				}
				startCtx, startCancel := context.WithTimeout(context.Background(), 4*time.Second)
				svcResp, svcErr := startTunFn(startCtx, svcReq)
				startCancel()
				if svcBinPath != "" && svcErr != nil && isServiceBinPathForbiddenErr(svcErr) {
					svcReq.BinPath = ""
					retryCtx, retryCancel := context.WithTimeout(context.Background(), 4*time.Second)
					svcResp, svcErr = startTunFn(retryCtx, svcReq)
					retryCancel()
				}
				if svcErr == nil && svcResp.OK && strings.TrimSpace(svcResp.LastError) == "" {
					ctx, cancel := context.WithCancel(context.Background())
					done := make(chan struct{})
					m.mu.Lock()
					if m.stopped || m.tunnelRunning {
						wasStopped := m.stopped
						m.mu.Unlock()
						cancel()
						close(done)
						if wasStopped {
							m.ensureServiceTunStoppedIfActive()
						}
						return
					}
					m.tunnelRunning = true
					m.tunnelConnected = false
					m.tunActive = true
					m.tunVirtualIP = strings.TrimSpace(svcResp.TunVirtualIP)
					m.lastTunFallbackErr = ""
					m.tunnelForwardPort = fwdPort
					m.tunnelLatencyMs = 0
					m.tunnelGatewayFP = gwFP
					m.tunnelCancel = cancel
					m.tunnelDone = done
					m.tunnelCmd = nil
					m.tunnelLogBuf = nil
					m.connectingSince = time.Now()
					m.activeMode = RoamingTunnelModeConnecting
					m.activeTargetURL = ""
					m.lastError = ""
					m.updatedAt = time.Now().Format("15:04:05")
					m.mu.Unlock()
					m.notifyStateChanged()

					go m.monitorServiceTunTunnel(ctx, fwdPort, effectiveCfg.RouterMeshIP, probeFn, done)
					return
				}
				if svcErr != nil {
					tunFallbackErr = fmt.Sprintf("已降级为零驱动模式：TUN 服务启动失败：%v", svcErr)
				} else if strings.TrimSpace(svcResp.LastError) != "" {
					tunFallbackErr = fmt.Sprintf("已降级为零驱动模式：TUN 服务启动失败：%s", strings.TrimSpace(svcResp.LastError))
				} else {
					tunFallbackErr = "已降级为零驱动模式：TUN 服务未确认启动成功"
				}
			}
		} else if waitReason != "" {
			tunFallbackErr = waitReason
		}
	}

	m.mu.Lock()
	if m.stopped || m.tunnelRunning {
		m.mu.Unlock()
		return
	}
	pickSocks5Fn := m.pickSocks5PortFn
	if pickSocks5Fn == nil {
		pickSocks5Fn = pickFreeLoopbackPort
	}
	m.mu.Unlock()

	// Best-effort allocate a loopback-only SOCKS5 port for zero-driver RDP bridging.
	var socks5Port int
	var socks5CfgPath string
	if p, sErr := pickSocks5Fn(); sErr == nil && p > 0 && p != fwdPort {
		if cfgPath, wErr := writeEasyTierLoopbackSocks5Config(p); wErr == nil {
			socks5Port = p
			socks5CfgPath = cfgPath
		}
	}

	m.mu.Lock()
	if m.stopped || m.tunnelRunning {
		m.mu.Unlock()
		if socks5CfgPath != "" {
			_ = os.Remove(socks5CfgPath)
		}
		return
	}
	m.lastTunFallbackErr = tunFallbackErr
	ctx, cancel := context.WithCancel(context.Background())
	args := buildEasyTierNoTunArgsWithSocks5(effectiveCfg, homeLANIP, fwdPort, routerPort, socks5CfgPath)
	var extraEnv []string
	if sec := strings.TrimSpace(effectiveCfg.NetworkSecret); sec != "" {
		extraEnv = append(extraEnv, "ET_NETWORK_SECRET="+sec)
	}
	startFn := m.startProcessFn

	cmd, logBuf, startErr := startFn(ctx, binPath, args, extraEnv)
	if startErr != nil {
		cancel()
		if socks5CfgPath != "" {
			_ = os.Remove(socks5CfgPath)
		}
		m.activeMode = RoamingTunnelModeUnavailable
		m.lastError = fmt.Sprintf("启动 %s 失败: %v", easyTierBinaryName, startErr)
		m.updatedAt = time.Now().Format("15:04:05")
		m.mu.Unlock()
		return
	}

	done := make(chan struct{})
	m.tunnelRunning = true
	m.tunnelConnected = false
	m.tunActive = false
	m.tunVirtualIP = ""
	m.tunnelForwardPort = fwdPort
	m.tunnelSocks5Port = socks5Port
	m.tunnelSocks5CfgPath = socks5CfgPath
	m.tunnelLatencyMs = 0
	m.tunnelGatewayFP = gwFP
	m.tunnelCancel = cancel
	m.tunnelDone = done
	m.tunnelCmd = cmd
	m.tunnelLogBuf = logBuf
	m.connectingSince = time.Now()
	m.activeMode = RoamingTunnelModeConnecting
	m.activeTargetURL = ""
	m.lastError = ""
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()
	m.notifyStateChanged()

	go m.monitorEasyTierTunnel(ctx, cmd, logBuf, effectiveCfg.NetworkSecret, fwdPort, effectiveCfg.RouterMeshIP, probeFn, done)
}

// selectServiceTunBinPath avoids sending a per-user %LOCALAPPDATA%\Cairn\bin path to
// LocalSystem CairnRoamingSvc (where %LOCALAPPDATA% resolves to systemprofile and would
// return 403). Returning "" instructs CairnRoamingSvc to select its own trusted binary
// from %PROGRAMDATA%\Cairn\bin or selfDir.
func selectServiceTunBinPath(binPath string) string {
	clean := strings.TrimSpace(binPath)
	if clean == "" {
		return ""
	}
	if userInstall := strings.TrimSpace(GetEasyTierCoreInstallPath()); userInstall != "" {
		if strings.EqualFold(filepath.Clean(filepath.Dir(clean)), filepath.Clean(filepath.Dir(userInstall))) {
			return ""
		}
	}
	return clean
}

func isServiceBinPathForbiddenErr(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "403") || strings.Contains(s, "白名单") || strings.Contains(s, "受控安装目录")
}

func (m *RoamingTunnelManager) monitorServiceTunTunnel(
	ctx context.Context,
	fwdPort int,
	routerMeshIP string,
	probeFn func(ctx context.Context, port int) (bool, int64),
	done chan struct{},
) {
	defer close(done)

	probeTicker := time.NewTicker(250 * time.Millisecond)
	defer probeTicker.Stop()

	connected := false
	consecutiveFailures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-probeTicker.C:
			// Continuously sync CairnRoamingSvc health (running, tun_active, virtual_ip, last_error).
			svcSt, svcOnline := m.queryServiceStatusWithContext(ctx)
			if ctx.Err() != nil {
				return
			}
			if !svcOnline || !svcSt.Running || !svcSt.TunActive || strings.TrimSpace(svcSt.LastError) != "" {
				errMsg := "CairnRoamingSvc TUN 虚拟网卡进程已停止运行"
				if svcOnline && strings.TrimSpace(svcSt.LastError) != "" {
					errMsg = strings.TrimSpace(svcSt.LastError)
				} else if !svcOnline {
					errMsg = "CairnRoamingSvc 服务已离线"
				}
				m.mu.Lock()
				if m.tunnelRunning && m.tunActive && m.tunnelForwardPort == fwdPort {
					m.tunnelRunning = false
					m.tunnelConnected = false
					m.tunActive = false
					m.tunVirtualIP = ""
					m.tunnelForwardPort = 0
					m.tunnelCancel = nil
					m.tunnelDone = nil
					m.activeMode = RoamingTunnelModeUnavailable
					m.activeTargetURL = ""
					m.lastError = errMsg
					m.lastTunFallbackErr = "TUN 虚拟网卡异常中断：" + errMsg
					m.updatedAt = time.Now().Format("15:04:05")
				}
				m.mu.Unlock()
				m.notifyStateChanged()
				m.notifyTunnelExited()
				return
			}
			if vip := strings.TrimSpace(svcSt.TunVirtualIP); vip != "" {
				m.mu.Lock()
				if m.tunnelRunning && m.tunActive && m.tunnelForwardPort == fwdPort {
					m.tunVirtualIP = vip
				}
				m.mu.Unlock()
			}

			if probeFn == nil {
				continue
			}
			ok, lat := probeFn(ctx, fwdPort)
			if ok && !connected {
				connected = true
				consecutiveFailures = 0
				probeTicker.Reset(10 * time.Second)
				m.mu.Lock()
				if m.tunnelRunning && m.tunActive && m.tunnelForwardPort == fwdPort {
					m.tunnelConnected = true
					m.tunnelLatencyMs = lat
					m.connectingSince = time.Time{}
					m.routerDataPlaneDownMsg = ""
					m.activeMode = RoamingTunnelModeEasyTierTun
					m.activeTargetURL = fmt.Sprintf("http://127.0.0.1:%d", fwdPort)
					m.lastError = ""
					m.lastTunFallbackErr = ""
					m.updatedAt = time.Now().Format("15:04:05")
				}
				cb := m.onTunnelConn
				m.mu.Unlock()

				if cb != nil {
					ep := fmt.Sprintf("127.0.0.1:%d", fwdPort)
					if routerMeshIP != "" {
						ep = fmt.Sprintf("EasyTier 原IP直连 (%s)", routerMeshIP)
					}
					cb(ep, lat)
				}
				m.notifyStateChanged()
			} else if ok && connected {
				if consecutiveFailures > 0 {
					consecutiveFailures = 0
					probeTicker.Reset(10 * time.Second)
				}
				m.mu.Lock()
				if m.tunnelRunning && m.tunActive && m.tunnelForwardPort == fwdPort {
					m.tunnelLatencyMs = lat
				}
				m.mu.Unlock()
			} else if !ok && !connected {
				m.maybeTriggerRelayFallbackAsync()
			} else if !ok && connected {
				consecutiveFailures++
				if consecutiveFailures == 1 {
					probeTicker.Reset(300 * time.Millisecond)
					continue
				}
				connected = false
				consecutiveFailures = 0
				probeTicker.Reset(300 * time.Millisecond)
				m.mu.Lock()
				if m.tunnelRunning && m.tunActive && m.tunnelForwardPort == fwdPort {
					m.tunnelConnected = false
					m.connectingSince = time.Now()
					m.activeMode = RoamingTunnelModeConnecting
					m.activeTargetURL = ""
					m.updatedAt = time.Now().Format("15:04:05")
				}
				m.mu.Unlock()
				m.notifyStateChanged()
			}
		}
	}
}

func (m *RoamingTunnelManager) monitorEasyTierTunnel(
	ctx context.Context,
	cmd *exec.Cmd,
	logBuf *limitedBuffer,
	networkSecret string,
	fwdPort int,
	routerMeshIP string,
	probeFn func(ctx context.Context, port int) (bool, int64),
	done chan struct{},
) {
	defer close(done)

	exitCh := make(chan error, 1)
	go func() {
		if cmd != nil && cmd.Process != nil {
			exitCh <- cmd.Wait()
		} else {
			<-ctx.Done()
			exitCh <- ctx.Err()
		}
	}()

	probeTicker := time.NewTicker(250 * time.Millisecond)
	defer probeTicker.Stop()

	m.mu.RLock()
	upgradePollInterval := m.tunUpgradePollInterval
	m.mu.RUnlock()
	if upgradePollInterval <= 0 {
		upgradePollInterval = 10 * time.Second
	}
	upgradeTicker := time.NewTicker(upgradePollInterval)
	defer upgradeTicker.Stop()

	connected := false
	consecutiveFailures := 0
	for {
		select {
		case <-ctx.Done():
			if cmd != nil && cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-exitCh:
			case <-time.After(1500 * time.Millisecond):
			}
			return

		case <-upgradeTicker.C:
			m.mu.RLock()
			shouldTryUpgrade := m.autoEnabled && m.tunModeEnabled && m.tunnelRunning && !m.tunActive
			m.mu.RUnlock()
			if shouldTryUpgrade {
				m.triggerDegradedTunUpgradeAsync()
			}

		case exitErr := <-exitCh:
			errMsg := "EasyTier 零驱动进程已退出"
			if exitErr != nil {
				errMsg = fmt.Sprintf("EasyTier 零驱动进程异常退出: %v", exitErr)
			}
			if logBuf != nil {
				if diag := extractSanitizedEasyTierDiagLines(logBuf.String(), networkSecret, 2); diag != "" {
					errMsg = errMsg + " (" + diag + ")"
				}
			}
			var staleSocks5Cfg string
			m.mu.Lock()
			if m.tunnelCmd == cmd {
				m.tunnelRunning = false
				m.tunnelConnected = false
				m.tunnelForwardPort = 0
				m.tunnelSocks5Port = 0
				staleSocks5Cfg = m.tunnelSocks5CfgPath
				m.tunnelSocks5CfgPath = ""
				m.tunnelCmd = nil
				m.tunnelLogBuf = nil
				m.tunnelCancel = nil
				m.tunnelDone = nil
				if m.activeMode == RoamingTunnelModeTunnel || m.activeMode == RoamingTunnelModeConnecting {
					m.activeMode = RoamingTunnelModeUnavailable
					m.activeTargetURL = ""
				}
				m.lastError = errMsg
				m.updatedAt = time.Now().Format("15:04:05")
			}
			m.mu.Unlock()
			if staleSocks5Cfg != "" {
				_ = os.Remove(staleSocks5Cfg)
			}
			m.notifyTunnelStopped()
			m.notifyStateChanged()
			m.notifyTunnelExited()
			return

		case <-probeTicker.C:
			if probeFn == nil {
				continue
			}
			ok, lat := probeFn(ctx, fwdPort)
			if ok && !connected {
				connected = true
				consecutiveFailures = 0
				probeTicker.Reset(10 * time.Second)
				m.mu.Lock()
				if m.tunnelCmd == cmd {
					m.tunnelConnected = true
					m.tunnelLatencyMs = lat
					m.connectingSince = time.Time{}
					m.routerDataPlaneDownMsg = ""
					m.activeMode = RoamingTunnelModeTunnel
					m.activeTargetURL = fmt.Sprintf("http://127.0.0.1:%d", fwdPort)
					m.lastError = ""
					m.updatedAt = time.Now().Format("15:04:05")
				}
				cb := m.onTunnelConn
				m.mu.Unlock()

				if cb != nil {
					ep := fmt.Sprintf("127.0.0.1:%d", fwdPort)
					if routerMeshIP != "" {
						ep = fmt.Sprintf("EasyTier 零驱动 (%s)", routerMeshIP)
					}
					cb(ep, lat)
				}
				m.notifyStateChanged()
			} else if ok && connected {
				if consecutiveFailures > 0 {
					consecutiveFailures = 0
					probeTicker.Reset(10 * time.Second)
				}
				m.mu.Lock()
				if m.tunnelCmd == cmd {
					m.tunnelLatencyMs = lat
				}
				m.mu.Unlock()
			} else if !ok && !connected {
				m.maybeTriggerRelayFallbackAsync()
			} else if !ok && connected {
				consecutiveFailures++
				if consecutiveFailures == 1 {
					probeTicker.Reset(300 * time.Millisecond)
					continue
				}
				connected = false
				consecutiveFailures = 0
				probeTicker.Reset(300 * time.Millisecond)
				m.mu.Lock()
				if m.tunnelCmd == cmd {
					m.tunnelConnected = false
					m.connectingSince = time.Now()
					m.activeMode = RoamingTunnelModeConnecting
					m.activeTargetURL = ""
					m.updatedAt = time.Now().Format("15:04:05")
				}
				m.mu.Unlock()
				m.notifyStateChanged()
			}
		}
	}
}

func (m *RoamingTunnelManager) maybeTriggerRelayFallbackAsync() {
	m.mu.Lock()
	if m.stopped || !m.autoEnabled || !m.tunnelRunning || m.tunnelConnected || m.relayFallbackInFlight {
		m.mu.Unlock()
		return
	}
	if m.connectingSince.IsZero() {
		m.mu.Unlock()
		return
	}
	threshold := m.relayFallbackThreshold
	if threshold <= 0 {
		threshold = defaultRelayFallbackThreshold
	}
	if time.Since(m.connectingSince) < threshold {
		m.mu.Unlock()
		return
	}
	cooldown := m.relayFallbackCooldown
	if cooldown <= 0 {
		cooldown = defaultRelayFallbackCooldown
	}
	if !m.relayFallbackAt.IsZero() && time.Since(m.relayFallbackAt) < cooldown {
		m.mu.Unlock()
		return
	}
	if m.lastHomeProfile == nil || m.lastHomeProfile.EasyTierRoaming == nil || !m.lastHomeProfile.EasyTierRoaming.Enabled {
		m.mu.Unlock()
		return
	}
	profCopy := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	fetchFn := m.fetchRelayPoolFn
	parentCtx := m.mgrCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	m.relayFallbackInFlight = true
	m.relayFallbackAt = time.Now()
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.relayFallbackInFlight = false
			m.mu.Unlock()
		}()

		ctx, cancel := context.WithTimeout(parentCtx, 12*time.Second)
		defer cancel()

		var poolPeers []string
		if fetchFn != nil {
			poolPeers = resolveEasyTierPeers(append(fetchFn(ctx), staticFallbackRelaySeeds...))
		} else {
			poolPeers = fetchPublicRelayPool(ctx, nil, defaultPublicRelayPoolURLs)
		}
		if len(poolPeers) == 0 {
			return
		}

		curPeers := resolveEasyTierPeers(profCopy.EasyTierRoaming.Peers)
		merged := resolveEasyTierPeers(append(append([]string(nil), curPeers...), poolPeers...))
		if len(merged) == len(curPeers) {
			return
		}

		m.mu.Lock()
		if m.stopped || m.tunnelConnected || !m.autoEnabled || m.lastRoamingState == RoamingStateAtHomeLAN {
			m.mu.Unlock()
			return
		}
		if m.lastHomeProfile != nil && m.lastHomeProfile.EasyTierRoaming != nil {
			m.lastHomeProfile.EasyTierRoaming.Peers = append([]string(nil), merged...)
		}
		updatedCfg := *profCopy.EasyTierRoaming
		updatedCfg.Peers = append([]string(nil), merged...)
		homeLANIP := strings.TrimSpace(profCopy.HomeLANIP)
		routerPort := profCopy.HomeRouterPort
		if routerPort <= 0 {
			routerPort = DefaultRouterPort
		}
		gwFP := profCopy.GatewayMAC
		m.mu.Unlock()

		binPath := m.findBinary()
		if binPath == "" {
			return
		}
		m.stopEasyTierTunnel()

		// Re-check stop / home-LAN state right before restarting so a concurrent home-LAN return is never overridden.
		m.mu.RLock()
		abortRestart := m.stopped || !m.autoEnabled || m.lastRoamingState == RoamingStateAtHomeLAN
		m.mu.RUnlock()
		if abortRestart {
			return
		}
		m.ensureEasyTierTunnelStarted(binPath, updatedCfg, homeLANIP, routerPort, gwFP)
	}()
}

func (m *RoamingTunnelManager) stopEasyTierTunnel() {
	m.stopEasyTierTunnelWithOptions(true)
}

func (m *RoamingTunnelManager) stopEasyTierTunnelWithOptions(stopServiceTun bool) {
	m.mu.Lock()
	cancel := m.tunnelCancel
	done := m.tunnelDone
	cmd := m.tunnelCmd
	wasActive := m.tunnelRunning || m.tunnelConnected || m.tunActive
	wasTunActive := m.tunActive
	stopTunFn := m.svcStopTunFn
	socks5CfgPath := m.tunnelSocks5CfgPath
	m.tunnelCancel = nil
	m.tunnelDone = nil
	m.tunnelCmd = nil
	m.tunnelLogBuf = nil
	m.tunnelRunning = false
	m.tunnelConnected = false
	m.tunActive = false
	m.tunnelForwardPort = 0
	m.tunnelSocks5Port = 0
	m.tunnelSocks5CfgPath = ""
	m.tunnelLatencyMs = 0
	m.tunnelGatewayFP = ""
	m.connectingSince = time.Time{}
	m.mu.Unlock()

	m.closeProxyIdleConnections()
	m.notifyTunnelStopped()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if stopServiceTun && wasTunActive && stopTunFn != nil {
		ctx, c := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = stopTunFn(ctx)
		c()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	if socks5CfgPath != "" {
		_ = os.Remove(socks5CfgPath)
	}
	if wasActive {
		m.notifyStateChanged()
	}
}

// serveUnifiedProxy handles incoming requests to 127.0.0.1:<localProxyPort> (e.g. /v1/... or /).
func (m *RoamingTunnelManager) serveUnifiedProxy(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	mode := m.activeMode
	targetStr := m.activeTargetURL
	lastErr := m.lastError
	localPort := m.localProxyPort
	m.mu.RUnlock()

	if targetStr == "" || (mode != RoamingTunnelModeDirectLAN && mode != RoamingTunnelModeExternalTunnel && mode != RoamingTunnelModeTunnel && mode != RoamingTunnelModeEasyTierTun) {
		msg := "当前未连通路由器，请确认已连入局域网或开启随身 AI 护航。"
		switch mode {
		case RoamingTunnelModeConnecting:
			msg = "正在通过 EasyTier 零驱动隧道连接路由器，请稍候几秒后重试。"
		case RoamingTunnelModeMissingBinary:
			msg = fmt.Sprintf("外出漫游尚未下载零驱动引擎 %s，请在公司连路由器时一键下载或手动放入指定目录。", easyTierBinaryName)
		case RoamingTunnelModeNotConfigured:
			msg = "路由器尚未开启 EasyTier 异地组网配置，请在路由器后台开启并同步漫游档案。"
		case RoamingTunnelModeDisabled:
			msg = "已关闭自动零驱动漫游开关，当前离开公司局域网无法访问路由器入口。"
		default:
			if lastErr != "" {
				msg = msg + " (" + lastErr + ")"
			}
		}
		writeRoamingProxy503(w, mode, msg)
		return
	}

	targetURL, err := url.Parse(targetStr)
	if err != nil {
		writeRoamingProxy503(w, mode, fmt.Sprintf("目标代理地址无效: %v", err))
		return
	}

	incomingHost := strings.TrimSpace(r.Host)
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = m.proxyTransport
	proxy.FlushInterval = -1 // Immediate flush for SSE streaming responses
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.Host = targetURL.Host
		rewriteLocalProxyOriginAndReferer(req, localPort, targetURL)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp == nil || incomingHost == "" {
			return nil
		}
		if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
			if u, err := url.Parse(loc); err == nil && u.Host != "" && strings.EqualFold(u.Host, targetURL.Host) {
				u.Scheme = "http"
				u.Host = incomingHost
				resp.Header.Set("Location", u.String())
			}
		}
		return nil
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, proxyErr error) {
		writeRoamingProxy503(rw, mode, fmt.Sprintf("代理转发至路由器失败（当前模式: %s）: %v", mode, proxyErr))
	}
	proxy.ServeHTTP(w, r)
}

func isLocalProxyOriginHost(host string, proxyPort int) bool {
	if proxyPort <= 0 {
		return false
	}
	h, p, err := net.SplitHostPort(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	if p != strconv.Itoa(proxyPort) {
		return false
	}
	h = strings.ToLower(strings.TrimSpace(h))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// rewriteLocalProxyOriginAndReferer safely aligns Origin and Referer with targetURL ONLY when they
// strictly originate from this local unified proxy (http://127.0.0.1:<localPort> or localhost:<localPort>).
// Any third-party / cross-site Origin or Referer is left untouched so router CSRF protection stays intact.
func rewriteLocalProxyOriginAndReferer(req *http.Request, localPort int, targetURL *url.URL) {
	if req == nil || targetURL == nil || targetURL.Host == "" || localPort <= 0 {
		return
	}
	targetScheme := targetURL.Scheme
	if targetScheme == "" {
		targetScheme = "http"
	}
	if origin := strings.TrimSpace(req.Header.Get("Origin")); origin != "" {
		if u, err := url.Parse(origin); err == nil && strings.EqualFold(u.Scheme, "http") && isLocalProxyOriginHost(u.Host, localPort) {
			req.Header.Set("Origin", targetScheme+"://"+targetURL.Host)
		}
	}
	if ref := strings.TrimSpace(req.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err == nil && strings.EqualFold(u.Scheme, "http") && isLocalProxyOriginHost(u.Host, localPort) {
			u.Scheme = targetScheme
			u.Host = targetURL.Host
			req.Header.Set("Referer", u.String())
		}
	}
}

func writeRoamingProxy503(w http.ResponseWriter, mode, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      false,
		"error":   "roaming_target_unavailable",
		"mode":    mode,
		"message": message,
	})
}

func downloadToTempFile(ctx context.Context, httpClient *http.Client, dlURL, token, destPath, displayName string, maxSize int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", fmt.Errorf("构造 %s 下载请求失败: %w", displayName, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("连接路由器下载 %s 失败: %w", displayName, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("路由器返回 HTTP %d（请确认路由器固件支持 /api/client-downloads/%s）", resp.StatusCode, displayName)
	}

	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", destPath, os.Getpid(), time.Now().UnixNano())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return "", fmt.Errorf("创建 %s 临时文件失败: %w", displayName, err)
	}

	written, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxSize+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("写入 %s 失败: %w", displayName, copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("保存 %s 失败: %w", displayName, closeErr)
	}
	if written == 0 {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("下载的 %s 内容为空", displayName)
	}
	if written > maxSize {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("下载 %s 超过安全上限，已中止", displayName)
	}
	return tmpPath, nil
}

func commitTempFileAtomic(tmpPath, destPath, displayName string) error {
	if err := os.Rename(tmpPath, destPath); err != nil {
		// On Windows, os.Rename may fail if target exists; try remove then rename
		_ = os.Remove(destPath)
		if err2 := os.Rename(tmpPath, destPath); err2 != nil {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("原子落盘 %s 失败: %w", displayName, err2)
		}
	}
	return nil
}

// validatePEHeaderMZ performs a basic Windows PE MZ magic check so HTML error pages
// or corrupted mirror responses are never committed as .dll or .exe binaries.
func validatePEHeaderMZ(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr [2]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return fmt.Errorf("文件内容过短，不是有效的 Windows 可执行/动态库文件")
	}
	if hdr[0] != 'M' || hdr[1] != 'Z' {
		return fmt.Errorf("文件缺少 MZ PE 头部（疑似返回了错误页或损坏文件）")
	}
	return nil
}

func scoreZipEntryArchMatch(entryPath string) int {
	norm := strings.ToLower(strings.ReplaceAll(entryPath, "\\", "/"))
	switch runtime.GOARCH {
	case "amd64":
		if strings.Contains(norm, "/amd64/") || strings.Contains(norm, "/x86_64/") || strings.Contains(norm, "x86_64") || strings.Contains(norm, "amd64") {
			return 3
		}
		if strings.Contains(norm, "/x86/") || strings.Contains(norm, "/arm64/") || strings.Contains(norm, "/arm/") || strings.Contains(norm, "/386/") {
			return 0
		}
		return 2
	case "arm64":
		if strings.Contains(norm, "/arm64/") || strings.Contains(norm, "arm64") {
			return 3
		}
		if strings.Contains(norm, "/x86/") || strings.Contains(norm, "/amd64/") || strings.Contains(norm, "/x86_64/") {
			return 0
		}
		return 2
	default:
		return 2
	}
}

// extractNamedFileFromBundleZip extracts a single file matching targetName (case-insensitive basename,
// whether at archive root or in a subdirectory) from a zip archive into destPath.
// For Windows .dll/.exe targets, validates the MZ PE header before returning success.
func extractNamedFileFromBundleZip(zipPath, targetName, destPath string, maxSize int64) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	var best *zip.File
	bestScore := -1
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(f.Name, "\\", "/"))
		if !strings.EqualFold(base, targetName) {
			continue
		}
		score := scoreZipEntryArchMatch(f.Name)
		if score > bestScore {
			best = f
			bestScore = score
		}
	}
	if best == nil {
		return fmt.Errorf("压缩包 zip 中未找到 %s", targetName)
	}

	rc, err := best.Open()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		rc.Close()
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(rc, maxSize+1))
	closeErr := out.Close()
	rc.Close()
	if copyErr != nil {
		_ = os.Remove(destPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(destPath)
		return closeErr
	}
	if n == 0 || n > maxSize {
		_ = os.Remove(destPath)
		return fmt.Errorf("zip 内 %s 体积异常 (%d 字节)", targetName, n)
	}
	lowerTarget := strings.ToLower(strings.TrimSpace(targetName))
	if strings.HasSuffix(lowerTarget, ".dll") || strings.HasSuffix(lowerTarget, ".exe") {
		if peErr := validatePEHeaderMZ(destPath); peErr != nil {
			_ = os.Remove(destPath)
			return fmt.Errorf("zip 内 %s 校验失败: %w", targetName, peErr)
		}
	}
	return nil
}

func (m *RoamingTunnelManager) resolveDownloadBaseURLAndToken() (string, string) {
	m.mu.RLock()
	baseURL := strings.TrimRight(strings.TrimSpace(m.downloadBaseURLOvr), "/")
	getConn := m.getRouterConn
	prof := m.lastHomeProfile
	m.mu.RUnlock()

	var token string
	ip, port := DefaultRouterIP, DefaultRouterPort
	if getConn != nil {
		var creds *PairingCache
		ip, port, creds = getConn()
		if creds != nil {
			token = strings.TrimSpace(creds.McpToken)
		}
	} else if prof != nil && strings.TrimSpace(prof.HomeLANIP) != "" {
		ip = prof.HomeLANIP
		if prof.HomeRouterPort > 0 {
			port = prof.HomeRouterPort
		}
	}
	if baseURL == "" {
		// While roaming via zero-driver tunnel, route router downloads through the local unified proxy.
		if unified := strings.TrimRight(strings.TrimSpace(m.ActiveUnifiedEntryURL()), "/"); unified != "" {
			baseURL = unified
		} else {
			baseURL = RouterBaseURL(ip, port)
		}
	}
	return baseURL, token
}

func (m *RoamingTunnelManager) effectiveWintunMirrorURLs() []string {
	m.mu.RLock()
	custom := m.wintunMirrorZipURLs
	hasRouterOvr := strings.TrimSpace(m.downloadBaseURLOvr) != ""
	m.mu.RUnlock()
	if custom != nil {
		return append([]string(nil), custom...)
	}
	// Keep unit tests that override router baseURL offline-deterministic unless mirror URLs are explicitly provided.
	if hasRouterOvr {
		return nil
	}
	return append([]string(nil), defaultWintunMirrorZipURLs...)
}

func newRouterDownloadHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 120 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 8 * time.Second,
			}).DialContext,
		},
	}
}

func newUpstreamMirrorDownloadHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 45 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout: 8 * time.Second,
			}).DialContext,
		},
	}
}

// downloadWintunDLLToDir downloads wintun.dll into destDir with atomic write and MZ PE validation:
//  1. Direct /api/client-downloads/wintun.dll from the paired router
//  2. Extract wintun.dll from the router's green bundle zip
//  3. Fallback to official EasyTier Windows release zip (and domestic mirrors)
func downloadWintunDLLToDir(ctx context.Context, httpClient *http.Client, baseURL, token, destDir string, mirrorZipURLs ...string) (string, error) {
	const maxDLLSize = 32 * 1024 * 1024
	const maxZipSize = 128 * 1024 * 1024

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return "", fmt.Errorf("创建 wintun.dll 目标目录失败: %w", err)
	}
	wintunDestPath := filepath.Join(destDir, easyTierWintunDLLName)

	var errs []string

	// 1. Direct download from /api/client-downloads/wintun.dll
	if strings.TrimSpace(baseURL) != "" {
		wintunURL := strings.TrimRight(baseURL, "/") + "/api/client-downloads/" + easyTierWintunDLLName
		tmpWintun, directErr := downloadToTempFile(ctx, httpClient, wintunURL, token, wintunDestPath, easyTierWintunDLLName, maxDLLSize)
		if directErr == nil {
			if peErr := validatePEHeaderMZ(tmpWintun); peErr != nil {
				_ = os.Remove(tmpWintun)
				errs = append(errs, fmt.Sprintf("路由器直连 wintun.dll 校验失败(%v)", peErr))
			} else {
				if err := commitTempFileAtomic(tmpWintun, wintunDestPath, easyTierWintunDLLName); err != nil {
					return "", err
				}
				return wintunDestPath, nil
			}
		} else {
			errs = append(errs, fmt.Sprintf("路由器直连失败(%v)", directErr))
		}

		// 2. Fallback: download full green bundle zip from router and extract wintun.dll
		zipURL := strings.TrimRight(baseURL, "/") + defaultSelfUpdateZipPath
		zipDestPlaceholder := filepath.Join(destDir, "cairn-bundle-wintun.zip")
		tmpZipPath, zipErr := downloadToTempFile(ctx, httpClient, zipURL, token, zipDestPlaceholder, "CairnHelper-Windows-完整绿色包.zip", maxZipSize)
		if zipErr == nil {
			tmpExtracted := fmt.Sprintf("%s.extract.%d.%d", wintunDestPath, os.Getpid(), time.Now().UnixNano())
			exErr := extractNamedFileFromBundleZip(tmpZipPath, easyTierWintunDLLName, tmpExtracted, maxDLLSize)
			_ = os.Remove(tmpZipPath)
			if exErr == nil {
				if err := commitTempFileAtomic(tmpExtracted, wintunDestPath, easyTierWintunDLLName); err != nil {
					return "", err
				}
				return wintunDestPath, nil
			}
			_ = os.Remove(tmpExtracted)
			errs = append(errs, fmt.Sprintf("绿色包解压失败(%v)", exErr))
		} else {
			errs = append(errs, fmt.Sprintf("绿色包下载失败(%v)", zipErr))
		}
	}

	// 3. Fallback: official EasyTier Windows release zip & domestic mirrors
	if len(mirrorZipURLs) > 0 {
		upstreamClient := newUpstreamMirrorDownloadHTTPClient()
		for _, mirrorURL := range mirrorZipURLs {
			u := strings.TrimSpace(mirrorURL)
			if u == "" {
				continue
			}
			attemptCtx, attemptCancel := context.WithTimeout(ctx, 25*time.Second)
			zipDestPlaceholder := filepath.Join(destDir, "easytier-upstream-wintun.zip")
			tmpZipPath, mErr := downloadToTempFile(attemptCtx, upstreamClient, u, "", zipDestPlaceholder, "EasyTier官方包", maxZipSize)
			attemptCancel()
			if mErr != nil {
				errs = append(errs, fmt.Sprintf("镜像下载失败(%v)", mErr))
				continue
			}
			tmpExtracted := fmt.Sprintf("%s.extract.%d.%d", wintunDestPath, os.Getpid(), time.Now().UnixNano())
			exErr := extractNamedFileFromBundleZip(tmpZipPath, easyTierWintunDLLName, tmpExtracted, maxDLLSize)
			_ = os.Remove(tmpZipPath)
			if exErr != nil {
				_ = os.Remove(tmpExtracted)
				errs = append(errs, fmt.Sprintf("官方包解压失败(%v)", exErr))
				continue
			}
			if err := commitTempFileAtomic(tmpExtracted, wintunDestPath, easyTierWintunDLLName); err != nil {
				return "", err
			}
			return wintunDestPath, nil
		}
	}

	return "", fmt.Errorf("补齐 wintun.dll 失败：%s", strings.Join(errs, "；"))
}

// EnsureWintunDLLFromRouter backfills missing wintun.dll into targetDir (defaulting to the directory
// containing the active easytier-core.exe or expectedInstallPath), trying router direct, router bundle,
// and official EasyTier Windows release mirrors.
func (m *RoamingTunnelManager) EnsureWintunDLLFromRouter(ctx context.Context, targetDir string) (string, error) {
	m.downloadMu.Lock()
	defer m.downloadMu.Unlock()

	if strings.TrimSpace(targetDir) == "" {
		if binPath := m.findBinary(); binPath != "" {
			targetDir = filepath.Dir(binPath)
		} else {
			targetDir = filepath.Dir(m.expectedInstallPath())
		}
	}
	baseURL, token := m.resolveDownloadBaseURLAndToken()
	httpClient := newRouterDownloadHTTPClient()
	destPath, err := downloadWintunDLLToDir(ctx, httpClient, baseURL, token, targetDir, m.effectiveWintunMirrorURLs()...)
	if err != nil {
		return "", err
	}

	m.mu.Lock()
	if strings.Contains(m.lastTunFallbackErr, easyTierWintunDLLName) {
		m.lastTunFallbackErr = ""
	}
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()
	m.notifyStateChanged()
	return destPath, nil
}

// DownloadEasyTierCoreFromRouter downloads easytier-core.exe (and Packet.dll + wintun.dll on Windows) atomically
// from the paired router into %LOCALAPPDATA%\Cairn\bin\.
func (m *RoamingTunnelManager) DownloadEasyTierCoreFromRouter(ctx context.Context) (string, error) {
	m.downloadMu.Lock()
	defer m.downloadMu.Unlock()

	baseURL, token := m.resolveDownloadBaseURLAndToken()
	httpClient := newRouterDownloadHTTPClient()

	destPath := m.expectedInstallPath()
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return "", fmt.Errorf("创建引擎目录失败: %w", err)
	}

	const maxBinarySize = 128 * 1024 * 1024 // 128 MB safety cap
	const maxDLLSize = 32 * 1024 * 1024     // 32 MB safety cap

	exeURL := baseURL + "/api/client-downloads/" + easyTierBinaryName
	tmpExePath, err := downloadToTempFile(ctx, httpClient, exeURL, token, destPath, easyTierBinaryName, maxBinarySize)
	if err != nil {
		return "", err
	}

	if runtime.GOOS == "windows" {
		dllDestPath := filepath.Join(destDir, easyTierPacketDLLName)
		dllURL := baseURL + "/api/client-downloads/" + easyTierPacketDLLName
		tmpDLLPath, dllErr := downloadToTempFile(ctx, httpClient, dllURL, token, dllDestPath, easyTierPacketDLLName, maxDLLSize)
		if dllErr != nil {
			_ = os.Remove(tmpExePath)
			return "", fmt.Errorf("下载运行依赖 %s 失败（缺少该文件会导致引擎启动报错，已中止落盘）: %w", easyTierPacketDLLName, dllErr)
		}
		if err := commitTempFileAtomic(tmpDLLPath, dllDestPath, easyTierPacketDLLName); err != nil {
			_ = os.Remove(tmpExePath)
			return "", err
		}
		// Best-effort download of wintun.dll (router direct -> router green bundle -> EasyTier official release mirrors).
		_, _ = downloadWintunDLLToDir(ctx, httpClient, baseURL, token, destDir, m.effectiveWintunMirrorURLs()...)
	}

	if err := commitTempFileAtomic(tmpExePath, destPath, easyTierBinaryName); err != nil {
		return "", err
	}
	_ = writeSHA256Sidecar(destPath)

	m.mu.Lock()
	m.lastError = ""
	if strings.Contains(m.lastTunFallbackErr, easyTierWintunDLLName) {
		m.lastTunFallbackErr = ""
	}
	lastState := m.lastRoamingState
	lastProf := cloneRoamingHomeProfile(m.lastHomeProfile, false)
	m.updatedAt = time.Now().Format("15:04:05")
	m.mu.Unlock()

	// If currently roaming exposed, immediately attempt tunnel startup now that binary is available
	if lastState == RoamingStateRoamingExposed {
		m.OnRoamingStateChanged(RoamingStatus{State: lastState}, lastProf)
	}
	return destPath, nil
}

// Status returns a white-box snapshot of the unified local proxy & EasyTier roaming tunnel.
func (m *RoamingTunnelManager) Status() RoamingTunnelStatus {
	binPath := m.findBinary()
	expectedPath := m.expectedInstallPath()
	packetDLLMissing := binPath == "" && m.findIncompleteBinaryPath() != ""
	wintunFound := binPath != "" && m.hasWintun(binPath)
	svcSt, svcRunning := m.queryServiceStatus()
	scmSt := m.queryServiceSCMStatus()
	svcInstalled := svcRunning || scmSt.Installed
	svcPathMismatch := scmSt.Installed && scmSt.BinaryPath != "" && !scmSt.BinaryMatches

	m.mu.RLock()
	port := m.localProxyPort
	listening := m.proxyLn != nil
	listenErr := m.proxyListenErr
	autoOn := m.autoEnabled
	tunModeOn := m.tunModeEnabled
	tunActive := m.tunActive
	cachedTunVIP := m.tunVirtualIP
	tunFallbackErr := m.lastTunFallbackErr
	mode := m.activeMode
	activeTarget := m.activeTargetURL
	running := m.tunnelRunning
	connected := m.tunnelConnected
	fwdPort := m.tunnelForwardPort
	lat := m.tunnelLatencyMs
	logBuf := m.tunnelLogBuf
	connectingSince := m.connectingSince
	routerDownMsg := m.routerDataPlaneDownMsg
	lastErr := m.lastError
	updatedAt := m.updatedAt
	autoDownloading := m.autoPredownloadInFlight
	lastRoamingState := m.lastRoamingState
	prof := m.lastHomeProfile
	var etConfigured bool
	var etPeers []string
	var etNetName, etMeshIP, etSecret, homeLANIP string
	if prof != nil {
		homeLANIP = strings.TrimSpace(prof.HomeLANIP)
		if prof.EasyTierRoaming != nil {
			etCfg := prof.EasyTierRoaming
			etNetName = etCfg.NetworkName
			etMeshIP = etCfg.RouterMeshIP
			etSecret = etCfg.NetworkSecret
			etPeers = resolveEasyTierPeers(etCfg.Peers)
			if etCfg.IsRouterDataPlaneDown() && routerDownMsg == "" {
				routerDownMsg = etCfg.RouterDataPlaneDownMessage()
			}
			etConfigured = etCfg.Enabled && strings.TrimSpace(etCfg.NetworkName) != "" && strings.TrimSpace(etCfg.RouterMeshIP) != "" && routerDownMsg == ""
		}
	}
	m.mu.RUnlock()

	if homeLANIP == "" && m.getRouterConn != nil {
		if ip, _, _ := m.getRouterConn(); strings.TrimSpace(ip) != "" {
			homeLANIP = strings.TrimSpace(ip)
		}
	}
	if homeLANIP == "" {
		homeLANIP = DefaultRouterIP
	}
	proxySubnet := deriveSlash24Subnet(homeLANIP)

	tunVirtualIP := cachedTunVIP
	svcDiagTail := ""
	svcLastError := ""
	if svcRunning {
		if v := strings.TrimSpace(svcSt.TunVirtualIP); v != "" {
			tunVirtualIP = v
		}
		svcDiagTail = strings.TrimSpace(svcSt.DiagTail)
		svcLastError = strings.TrimSpace(svcSt.LastError)
		// Only consider TUN active when CairnRoamingSvc confirms its TUN process is actively running with no error.
		tunActive = svcSt.TunActive && svcLastError == ""
		// If currently running in degraded --no-tun mode while TUN mode is desired and service is back online,
		// trigger an async upgrade back to full TUN mode.
		if autoOn && tunModeOn && running && !tunActive &&
			(lastRoamingState == RoamingStateRoamingExposed || lastRoamingState == RoamingStateRoamingTunnelHome) {
			m.triggerDegradedTunUpgradeAsync()
		}
	} else {
		tunActive = false
		tunVirtualIP = ""
	}
	if tunActive && tunVirtualIP == "" {
		tunVirtualIP = detectEasyTierTunVirtualIP(etMeshIP, svcDiagTail)
	}
	svcText := "未安装（仅浏览器与 AI 网关可用）"
	if svcRunning {
		switch {
		case tunActive:
			svcText = fmt.Sprintf("已激活 · 安全加密通道运行中（可直连 %s）", strings.TrimSuffix(proxySubnet, "0/24")+"xxx")
		case !tunModeOn:
			svcText = "已安装 · 已暂停（当前为轻量回连模式）"
		case tunFallbackErr != "":
			svcText = "已安装 · 已切换为轻量回连模式（安全通道启动异常）"
		case mode == RoamingTunnelModeDirectLAN || lastRoamingState == RoamingStateAtHomeLAN:
			svcText = "已安装 · 局域网安心直连待命"
		case mode == RoamingTunnelModeConnecting:
			svcText = "已安装 · 正在建立安全加密通道..."
		default:
			svcText = fmt.Sprintf("已安装 · 离网自动开启安全护航（可直连 %s）", strings.TrimSuffix(proxySubnet, "0/24")+"xxx")
		}
	} else if svcInstalled {
		switch {
		case svcPathMismatch:
			svcText = "已安装 · 服务路径已变更，请点击「一键启动/修复服务」"
		case scmSt.State == "stopped":
			svcText = "已安装 · 后台服务未运行（已停止），请点击「一键启动/修复服务」"
		case scmSt.State == "start_pending":
			svcText = "已安装 · 后台服务正在启动中..."
		default:
			svcText = "已安装 · 服务重连/恢复中（无需重复安装）"
		}
	}

	entryURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	label := modeLabelForRoamingTunnel(mode, binPath != "", packetDLLMissing, autoOn)

	linkMode := ""
	linkLat := lat
	if mode == RoamingTunnelModeDirectLAN {
		linkMode = "direct_lan"
	} else if connected && (mode == RoamingTunnelModeTunnel || mode == RoamingTunnelModeEasyTierTun) {
		if logBuf != nil {
			lm, logLat := parseEasyTierLinkQuality(logBuf.String())
			if lm != "" {
				linkMode = lm
			}
			if logLat > 0 {
				linkLat = logLat
			}
		}
	}

	tunDegraded := tunModeOn && running && !tunActive && (mode == RoamingTunnelModeTunnel || (connected && !tunActive))
	svcNeedsRepair := svcPathMismatch || (svcInstalled && !svcRunning && scmSt.State != "start_pending") || (tunDegraded && tunModeOn)
	relayReachable := false
	if mode == RoamingTunnelModeConnecting && !connectingSince.IsZero() && time.Since(connectingSince) >= defaultConnectingDiagThreshold && len(etPeers) > 0 {
		relayReachable = m.isRelayReachableCached(etPeers, logBuf, svcDiagTail)
	}
	diagHint := buildRoamingDiagnosticHint(mode, etConfigured, routerDownMsg, etPeers, relayReachable, lastRoamingState, connectingSince, tunDegraded, tunFallbackErr, logBuf, etSecret)
	return RoamingTunnelStatus{
		AutoTunnelEnabled:   autoOn,
		TunModeEnabled:      tunModeOn,
		TunActive:           tunActive,
		TunDegraded:         tunDegraded,
		TunVirtualIP:        tunVirtualIP,
		HomeLANIP:           homeLANIP,
		ProxySubnet:         proxySubnet,
		RoamingState:        lastRoamingState,
		WintunDLLFound:      wintunFound,
		ServiceInstalled:    svcInstalled,
		ServiceRunning:      svcRunning,
		ServiceSCMState:     scmSt.State,
		ServicePathMismatch: svcPathMismatch,
		ServiceNeedsRepair:  svcNeedsRepair,
		ServiceStatusText:   svcText,
		ServiceDiagTail:     svcDiagTail,
		ServiceLastError:    svcLastError,
		TunFallbackError:    tunFallbackErr,
		LocalProxyPort:      port,
		LocalProxyListening: listening,
		LocalProxyListenErr: listenErr,
		LocalEntryURL:       entryURL,
		LocalAIGatewayURL:   entryURL + "/v1",
		Mode:                mode,
		ModeLabel:           label,
		ActiveTargetURL:     activeTarget,
		TunnelRunning:       running,
		TunnelConnected:     connected,
		TunnelForwardPort:   fwdPort,
		TunnelLatencyMs:     lat,
		LinkMode:            linkMode,
		LinkLatencyMs:       linkLat,
		BinaryFound:         binPath != "",
		BinaryPath:          binPath,
		PacketDLLMissing:    packetDLLMissing,
		AutoDownloading:     autoDownloading,
		ExpectedInstallPath: expectedPath,
		EasyTierConfigured:  etConfigured,
		RouterDataPlaneDown: routerDownMsg != "",
		EasyTierNetworkName: etNetName,
		RouterMeshIP:        etMeshIP,
		DiagnosticHint:      diagHint,
		LastError:           lastErr,
		UpdatedAt:           updatedAt,
	}
}

func extractPeerTCPHostPort(rawPeer string) (string, bool) {
	s := strings.TrimSpace(rawPeer)
	if s == "" {
		return "", false
	}
	if !strings.Contains(s, "://") {
		host, port, err := net.SplitHostPort(s)
		if err != nil || host == "" || port == "" {
			return "", false
		}
		return net.JoinHostPort(host, port), true
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "tcp", "tls", "ws", "wss":
	default:
		return "", false
	}
	host := u.Hostname()
	port := u.Port()
	if host == "" {
		return "", false
	}
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "wss", "tls":
			port = "443"
		case "ws":
			port = "80"
		default:
			return "", false
		}
	}
	return net.JoinHostPort(host, port), true
}

func defaultProbeEasyTierRelayReachable(ctx context.Context, peers []string) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, defaultRelayProbeDialTimeout)
	defer cancel()

	var targets []string
	seen := make(map[string]struct{}, len(peers))
	for _, p := range peers {
		hp, ok := extractPeerTCPHostPort(p)
		if !ok {
			continue
		}
		if _, dup := seen[hp]; dup {
			continue
		}
		seen[hp] = struct{}{}
		targets = append(targets, hp)
	}
	if len(targets) == 0 {
		return false
	}

	resCh := make(chan bool, len(targets))
	for _, hp := range targets {
		addr := hp
		go func() {
			d := &net.Dialer{Timeout: defaultRelayProbeDialTimeout}
			conn, err := d.DialContext(probeCtx, "tcp", addr)
			if err == nil {
				_ = conn.Close()
				resCh <- true
				return
			}
			resCh <- false
		}()
	}
	for range targets {
		select {
		case ok := <-resCh:
			if ok {
				cancel()
				return true
			}
		case <-probeCtx.Done():
			return false
		}
	}
	return false
}

func easyTierLogsIndicateRelayConnected(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	lower := strings.ToLower(ansiEscapeRe.ReplaceAllString(raw, ""))
	for _, marker := range []string{
		"peer_conn_added",
		"new peer connection",
		"connected to peer",
		"connector connected",
		"handshake_success",
		"relay_peer",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func (m *RoamingTunnelManager) isRelayReachableCached(peers []string, logBuf *limitedBuffer, svcDiagTail string) bool {
	if logBuf != nil && easyTierLogsIndicateRelayConnected(logBuf.String()) {
		return true
	}
	if svcDiagTail != "" && easyTierLogsIndicateRelayConnected(svcDiagTail) {
		return true
	}
	key := strings.Join(peers, ",")
	now := time.Now()
	m.mu.RLock()
	probeFn := m.probeRelayFn
	cachedAt := m.relayProbeAt
	cachedKey := m.relayProbeKey
	cachedOK := m.relayProbeOK
	m.mu.RUnlock()

	if cachedKey == key && !cachedAt.IsZero() && now.Sub(cachedAt) < defaultRelayProbeCacheTTL {
		return cachedOK
	}
	if probeFn == nil {
		probeFn = defaultProbeEasyTierRelayReachable
	}
	ok := probeFn(context.Background(), peers)
	m.mu.Lock()
	m.relayProbeAt = time.Now()
	m.relayProbeKey = key
	m.relayProbeOK = ok
	m.mu.Unlock()
	return ok
}

func buildRoamingDiagnosticHint(
	mode string,
	etConfigured bool,
	routerDownMsg string,
	peers []string,
	relayReachable bool,
	lastRoamingState string,
	connectingSince time.Time,
	tunDegraded bool,
	tunFallbackErr string,
	logBuf *limitedBuffer,
	networkSecret string,
) string {
	isConnectedMode := mode == RoamingTunnelModeTunnel || mode == RoamingTunnelModeEasyTierTun || mode == RoamingTunnelModeExternalTunnel
	if strings.TrimSpace(routerDownMsg) != "" && !isConnectedMode {
		return strings.TrimSpace(routerDownMsg)
	}
	if !etConfigured && (mode == RoamingTunnelModeNotConfigured || lastRoamingState == RoamingStateRoamingExposed) {
		return "尚未同步路由器漫游配置，请先在局域网内连接一次自动同步"
	}
	if etConfigured && len(peers) == 0 && (mode == RoamingTunnelModeConnecting || mode == RoamingTunnelModeNotConfigured || lastRoamingState == RoamingStateRoamingExposed) {
		return "未配置有效中转节点，请先在局域网内同步路由器异地组网配置"
	}
	if mode == RoamingTunnelModeConnecting {
		elapsed := time.Duration(0)
		if !connectingSince.IsZero() {
			elapsed = time.Since(connectingSince)
		}
		if elapsed >= defaultConnectingDiagThreshold {
			sec := int(elapsed.Seconds())
			if relayReachable {
				msg := fmt.Sprintf("已连上中转节点，等待路由器对端响应超时（已等待 %ds），请确认路由器侧异地组网内核已运行", sec)
				if tunFallbackErr != "" {
					return fmt.Sprintf("%s · 安全通道回退轻量模式：%s", msg, tunFallbackErr)
				}
				return msg
			}
			if tunFallbackErr != "" {
				return fmt.Sprintf("中转节点连接超时（已等待 %ds），正在重试 · 安全通道回退轻量模式：%s", sec, tunFallbackErr)
			}
			if logBuf != nil {
				if diag := extractSanitizedEasyTierDiagLines(logBuf.String(), networkSecret, 1); diag != "" {
					return fmt.Sprintf("中转节点连接超时（已等待 %ds），正在重试（%s）", sec, diag)
				}
			}
			return fmt.Sprintf("中转节点连接超时（已等待 %ds），正在重试", sec)
		}
		if tunFallbackErr != "" {
			return "安全通道回退轻量模式：" + tunFallbackErr
		}
	}
	if tunDegraded && tunFallbackErr != "" {
		return "安全通道回退轻量模式：" + tunFallbackErr
	}
	return ""
}

func modeLabelForRoamingTunnel(mode string, binaryFound bool, packetDLLMissing bool, autoEnabled bool) string {
	switch mode {
	case RoamingTunnelModeDirectLAN:
		return "在公司 · 直连代理中"
	case RoamingTunnelModeExternalTunnel:
		return "外出漫游 · 外部隧道已连通"
	case RoamingTunnelModeEasyTierTun:
		return "外出漫游 · 原 IP 透明直连已连通"
	case RoamingTunnelModeTunnel:
		return "外出漫游 · 仅后台隧道已通（原 IP / 远程桌面暂不可用）"
	case RoamingTunnelModeConnecting:
		return "外出漫游 · 正在建立 EasyTier 零驱动隧道..."
	case RoamingTunnelModeMissingBinary:
		if packetDLLMissing {
			return "easytier-core.exe 缺少 Packet.dll"
		}
		return "待下载 easytier-core.exe"
	case RoamingTunnelModeNotConfigured:
		return "待路由器同步 EasyTier 组网配置"
	case RoamingTunnelModeDisabled:
		return "已关闭自动零驱动漫游"
	default:
		if !autoEnabled {
			return "已关闭自动零驱动漫游"
		}
		if !binaryFound {
			if packetDLLMissing {
				return "easytier-core.exe 缺少 Packet.dll"
			}
			return "待下载 easytier-core.exe"
		}
		return "待机 · 等待探测网络位置"
	}
}
