package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	RoamingServiceName          = "CairnRoamingSvc"
	RoamingServiceDisplayName   = "成蹊零感漫游服务 (Cairn Roaming Service)"
	RoamingServiceDescription   = "成蹊电脑助手轻量后台漫游服务，用于离家时免弹窗创建虚拟网卡原 IP 直连公司内网。"
	RoamingServiceListenAddr    = "127.0.0.1:18089"
	RoamingServiceInstallFlag   = "--install-roaming-service"
	RoamingServiceUninstallFlag = "--uninstall-roaming-service"

	StartupRoamingPromptTitle = "成蹊电脑助手 · 开启出差防抢跑护航"
	StartupRoamingPromptBody  = "检测到尚未开启「出差防抢跑护航服务」。\n\n开启后，离家出差或电脑休眠唤醒时将自动保护 AI 账号不直连泄露。\n\n是否现在开启？（点击「是」后在系统授权框点允许即可）"
)

// StartupRoamingPromptOutcome describes the decision taken by the one-shot startup prompt.
type StartupRoamingPromptOutcome string

const (
	StartupPromptSkippedSilent    StartupRoamingPromptOutcome = "skipped_silent"
	StartupPromptSkippedAlready   StartupRoamingPromptOutcome = "skipped_already_prompted"
	StartupPromptSkippedRunning   StartupRoamingPromptOutcome = "skipped_already_running"
	StartupPromptDeclined         StartupRoamingPromptOutcome = "declined"
	StartupPromptInstallSucceeded StartupRoamingPromptOutcome = "install_succeeded"
	StartupPromptInstallCancelled StartupRoamingPromptOutcome = "install_cancelled"
	StartupPromptInstallFailed    StartupRoamingPromptOutcome = "install_failed"
)

var (
	// ErrRoamingServiceElevationCancelled indicates the user clicked "No" on the Windows UAC prompt.
	ErrRoamingServiceElevationCancelled = errors.New("你取消了系统管理员授权，未做任何改动")
	// ErrRoamingServiceOpInProgress prevents concurrent UAC prompts or overlapping SCM operations.
	ErrRoamingServiceOpInProgress = errors.New("护航服务操作正在进行中，请在系统授权弹窗中完成确认或稍后再试")

	// Testable hooks (default to real platform implementations).
	installRoamingServiceElevatedFn   = InstallRoamingServiceElevated
	uninstallRoamingServiceElevatedFn = UninstallRoamingServiceElevated
	promptStartupRoamingInstallFn     = PromptStartupRoamingInstallNative
	queryRoamingServiceSCMStatusFn    = QueryRoamingServiceSCMStatus
)

// isAllowedRoamingServiceElevateFlag enforces a strict constant allowlist for self-elevation arguments
// so no arbitrary external parameters can ever be passed to ShellExecuteExW("runas").
func isAllowedRoamingServiceElevateFlag(flagArg string) bool {
	return flagArg == RoamingServiceInstallFlag || flagArg == RoamingServiceUninstallFlag
}

// RoamingSvcStatusResp is returned by GET /svc/status, POST /svc/start-tun, POST /svc/stop-tun,
// POST /svc/guard/apply, and POST /svc/guard/disarm.
type RoamingSvcStatusResp struct {
	OK               bool   `json:"ok"`
	Running          bool   `json:"running"`
	TunActive        bool   `json:"tun_active"`
	TunVirtualIP     string `json:"tun_virtual_ip,omitempty"`
	RouterMeshIP     string `json:"router_mesh_ip,omitempty"`
	ForwardPort      int    `json:"forward_port,omitempty"`
	LastError        string `json:"last_error,omitempty"`
	DiagTail         string `json:"diag_tail,omitempty"`
	GuardState       string `json:"guard_state,omitempty"`
	SplitMode        string `json:"split_mode,omitempty"`
	WFPArmed         bool   `json:"wfp_armed"`
	WFPRuleCount     int    `json:"wfp_rule_count,omitempty"`
	WFPBackend       string `json:"wfp_backend,omitempty"`
	PowerResumeCount int    `json:"power_resume_count,omitempty"`
	LastPowerEvent   string `json:"last_power_event,omitempty"`
	GuardLastError   string `json:"guard_last_error,omitempty"`
}

// RoamingServiceSCMStatus is a non-elevated read-only snapshot of CairnRoamingSvc in Windows SCM.
type RoamingServiceSCMStatus struct {
	Installed     bool   `json:"installed"`
	State         string `json:"state"` // "running" | "start_pending" | "stop_pending" | "stopped" | "not_installed" | "unknown"
	StartType     string `json:"start_type,omitempty"`
	BinaryPath    string `json:"binary_path,omitempty"`
	BinaryMatches bool   `json:"binary_matches"`
	Win32ExitCode uint32 `json:"win32_exit_code,omitempty"`
}

// RoamingSvcStartTunReq is the payload accepted by POST /svc/start-tun.
type RoamingSvcStartTunReq struct {
	BinPath          string   `json:"bin_path"`
	NetworkName      string   `json:"network_name"`
	NetworkSecret    string   `json:"network_secret"`
	RouterMeshIP     string   `json:"router_mesh_ip,omitempty"`
	Peers            []string `json:"peers,omitempty"`
	EnableKCP        bool     `json:"enable_kcp"`
	HomeLANIP        string   `json:"home_lan_ip,omitempty"`
	HomeRouterPort   int      `json:"home_router_port,omitempty"`
	LocalForwardPort int      `json:"local_forward_port,omitempty"`
}

// GetRoamingServiceTokenPath returns %PROGRAMDATA%\Cairn\roaming_svc_token on Windows.
func GetRoamingServiceTokenPath() string {
	base := strings.TrimSpace(os.Getenv("PROGRAMDATA"))
	if base == "" {
		if runtime.GOOS == "windows" {
			base = `C:\ProgramData`
		} else {
			base = os.TempDir()
		}
	}
	return filepath.Join(base, "Cairn", "roaming_svc_token")
}

func generateRoamingServiceToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// defaultStartEasyTierTunProcess launches easytier-core.exe in TUN mode with CREATE_NO_WINDOW
// and working directory set to the binary's directory so Windows locates wintun.dll & Packet.dll.
func defaultStartEasyTierTunProcess(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Dir = filepath.Dir(binPath)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	outBuf := newLimitedBuffer(8192)
	cmd.Stdout = outBuf
	cmd.Stderr = outBuf
	if err := cmd.Start(); err != nil {
		return nil, outBuf, err
	}
	return cmd, outBuf, nil
}

// RoamingServiceServer hosts the loopback-only authenticated IPC API for CairnRoamingSvc.
type RoamingServiceServer struct {
	mu sync.RWMutex

	listenAddr string
	tokenPath  string
	token      string

	ln  net.Listener
	srv *http.Server

	// Testable hooks
	startProcessFn      func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
	allowAnyBinPath     bool
	reloadDelay         time.Duration
	reloadExitFn        func(code int)
	reloadOnce          sync.Once
	listenRetryAttempts int
	listenRetryDelay    time.Duration

	// Managed TUN child process state
	tunActive     bool
	routerMeshIP  string
	forwardPort   int
	lastError     string
	diagTail      string
	tunCmd        *exec.Cmd
	tunCancel     context.CancelFunc
	tunDone       chan struct{}
	tunLogBuf     *limitedBuffer
	networkSecret string

	// ADR-014 WFP 0ms anti-race guard & power-resume protection
	wfpGuard         *WFPGuardController
	healthInterval   time.Duration
	healthCancel     context.CancelFunc
	healthDone       chan struct{}
	powerResumeCount int
	lastPowerEvent   string
}

func NewRoamingServiceServer(listenAddr, tokenPath string) *RoamingServiceServer {
	if strings.TrimSpace(listenAddr) == "" {
		listenAddr = RoamingServiceListenAddr
	}
	if strings.TrimSpace(tokenPath) == "" {
		tokenPath = GetRoamingServiceTokenPath()
	}
	return &RoamingServiceServer{
		listenAddr:          listenAddr,
		tokenPath:           tokenPath,
		startProcessFn:      defaultStartEasyTierTunProcess,
		reloadDelay:         200 * time.Millisecond,
		reloadExitFn:        os.Exit,
		listenRetryAttempts: 10,
		listenRetryDelay:    200 * time.Millisecond,
		wfpGuard:            NewWFPGuardController(nil),
		healthInterval:      15 * time.Second,
	}
}

func (s *RoamingServiceServer) Start() error {
	tok, err := generateRoamingServiceToken()
	if err != nil {
		return fmt.Errorf("生成服务鉴权 Token 失败: %w", err)
	}

	s.mu.RLock()
	attempts := s.listenRetryAttempts
	delay := s.listenRetryDelay
	s.mu.RUnlock()
	if attempts <= 0 {
		attempts = 10
	}
	if delay <= 0 {
		delay = 200 * time.Millisecond
	}

	// Retry listening on 127.0.0.1:18089 to survive transient port release during self-update reload.
	// Always bind the listener BEFORE writing the token file so a failed startup never clobbers a valid token.
	var ln net.Listener
	for i := 1; i <= attempts; i++ {
		ln, err = net.Listen("tcp", s.listenAddr)
		if err == nil {
			break
		}
		if i < attempts {
			time.Sleep(delay)
		}
	}
	if err != nil {
		return fmt.Errorf("监听服务 IPC 地址 %s 失败: %w", s.listenAddr, err)
	}

	if err := os.MkdirAll(filepath.Dir(s.tokenPath), 0755); err != nil {
		_ = ln.Close()
		return fmt.Errorf("创建服务 Token 目录失败: %w", err)
	}
	tmpTok := fmt.Sprintf("%s.tmp.%d", s.tokenPath, time.Now().UnixNano())
	if err := os.WriteFile(tmpTok, []byte(tok+"\n"), 0644); err != nil {
		_ = ln.Close()
		return fmt.Errorf("写入服务 Token 临时文件失败: %w", err)
	}
	if err := atomicReplaceFile(tmpTok, s.tokenPath); err != nil {
		_ = os.Remove(tmpTok)
		if err2 := os.WriteFile(s.tokenPath, []byte(tok+"\n"), 0644); err2 != nil {
			_ = ln.Close()
			return fmt.Errorf("写入服务 Token 失败: %w", err2)
		}
	}

	// Self-heal cleanup of any orphaned WFP sublayer before starting the IPC server.
	s.mu.Lock()
	if s.wfpGuard == nil {
		s.wfpGuard = NewWFPGuardController(nil)
	}
	wfp := s.wfpGuard
	s.mu.Unlock()
	_ = wfp.StartupSelfHeal()

	mux := http.NewServeMux()
	mux.HandleFunc("/svc/status", s.withAuth(s.handleStatus))
	mux.HandleFunc("/svc/start-tun", s.withAuth(s.handleStartTun))
	mux.HandleFunc("/svc/stop-tun", s.withAuth(s.handleStopTun))
	mux.HandleFunc("/svc/reload-self", s.withAuth(s.handleReloadSelf))
	mux.HandleFunc("/svc/guard/apply", s.withAuth(s.handleGuardApply))
	mux.HandleFunc("/svc/guard/disarm", s.withAuth(s.handleGuardDisarm))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	hCtx, hCancel := context.WithCancel(context.Background())
	hDone := make(chan struct{})

	s.mu.Lock()
	s.token = tok
	s.ln = ln
	s.srv = srv
	s.healthCancel = hCancel
	s.healthDone = hDone
	hInterval := s.healthInterval
	s.mu.Unlock()
	if hInterval <= 0 {
		hInterval = 15 * time.Second
	}

	go func() {
		defer close(hDone)
		ticker := time.NewTicker(hInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hCtx.Done():
				return
			case <-ticker.C:
				_ = wfp.HealthCheck()
			}
		}
	}()

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

func (s *RoamingServiceServer) Stop() {
	s.mu.Lock()
	hCancel := s.healthCancel
	hDone := s.healthDone
	wfp := s.wfpGuard
	s.healthCancel = nil
	s.healthDone = nil
	s.mu.Unlock()

	if hCancel != nil {
		hCancel()
	}
	if hDone != nil {
		select {
		case <-hDone:
		case <-time.After(1 * time.Second):
		}
	}

	// Anti-lockout guarantee: always disarm and clean up ALL WFP rules on stop.
	if wfp != nil {
		_ = wfp.DisarmAndCleanup()
	}

	s.stopManagedTun()

	s.mu.Lock()
	srv := s.srv
	ln := s.ln
	s.srv = nil
	s.ln = nil
	s.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (s *RoamingServiceServer) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.listenAddr
}

func (s *RoamingServiceServer) Token() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

func (s *RoamingServiceServer) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writeSvcJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		provided := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		s.mu.RLock()
		expected := s.token
		s.mu.RUnlock()
		if expected == "" || len(provided) != len(expected) || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeSvcJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *RoamingServiceServer) statusSnapshot() RoamingSvcStatusResp {
	s.mu.RLock()
	running := s.ln != nil
	tunActive := s.tunActive
	routerMeshIP := s.routerMeshIP
	forwardPort := s.forwardPort
	lastError := s.lastError
	diag := s.diagTail
	logBuf := s.tunLogBuf
	secret := s.networkSecret
	wfp := s.wfpGuard
	powerCount := s.powerResumeCount
	lastPowerEv := s.lastPowerEvent
	s.mu.RUnlock()

	rawLog := ""
	if logBuf != nil {
		rawLog = logBuf.String()
		if latest := extractSanitizedEasyTierDiagLines(rawLog, secret, 3); latest != "" {
			diag = latest
		}
	}
	virtualIP := ""
	if tunActive {
		virtualIP = detectEasyTierTunVirtualIP(routerMeshIP, rawLog)
	}
	var wfpSt WFPGuardStatus
	if wfp != nil {
		wfpSt = wfp.Status()
	}
	return RoamingSvcStatusResp{
		OK:               true,
		Running:          running,
		TunActive:        tunActive,
		TunVirtualIP:     virtualIP,
		RouterMeshIP:     routerMeshIP,
		ForwardPort:      forwardPort,
		LastError:        lastError,
		DiagTail:         diag,
		GuardState:       wfpSt.GuardState,
		SplitMode:        wfpSt.SplitMode,
		WFPArmed:         wfpSt.Armed,
		WFPRuleCount:     wfpSt.RuleCount,
		WFPBackend:       wfpSt.BackendName,
		PowerResumeCount: powerCount,
		LastPowerEvent:   lastPowerEv,
		GuardLastError:   wfpSt.LastError,
	}
}

var etVirtualIPRe = regexp.MustCompile(`(?i)(?:virtual_ipv4|tun_ip|dhcp\s+ip|ipv4)\s*[:=]\s*([0-9]{1,3}(?:\.[0-9]{1,3}){3})`)

type tunIfaceSnapshot struct {
	Name  string
	Addrs []string
}

func isEasyTierTunInterfaceName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return false
	}
	lowerName := strings.ToLower(trimmed)
	return strings.EqualFold(trimmed, easyTierTunDevName) ||
		strings.Contains(lowerName, "cairngateway") ||
		strings.Contains(lowerName, "cairn") ||
		strings.Contains(trimmed, "成蹊") ||
		strings.Contains(lowerName, "easytier") ||
		strings.Contains(lowerName, "wintun") ||
		strings.HasPrefix(lowerName, "et_") ||
		strings.HasPrefix(lowerName, "et-")
}

// detectEasyTierTunVirtualIP returns the local TUN virtual IPv4 assigned to EasyTier,
// checking active OS network interfaces matching RouterMeshIP's /24 or Cairn/EasyTier/Wintun adapter names,
// with a fallback to parsing easytier-core log output.
func detectEasyTierTunVirtualIP(routerMeshIP, rawLog string) string {
	var snaps []tunIfaceSnapshot
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, aErr := iface.Addrs()
			if aErr != nil {
				continue
			}
			snap := tunIfaceSnapshot{Name: iface.Name}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP.To4()
				case *net.IPAddr:
					ip = v.IP.To4()
				}
				if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
					continue
				}
				snap.Addrs = append(snap.Addrs, ip.String())
			}
			if len(snap.Addrs) > 0 {
				snaps = append(snaps, snap)
			}
		}
	}
	return detectEasyTierTunVirtualIPFromSnapshots(routerMeshIP, rawLog, snaps)
}

func detectEasyTierTunVirtualIPFromSnapshots(routerMeshIP, rawLog string, snaps []tunIfaceSnapshot) string {
	meshPrefix := ""
	trimmedMeshIP := strings.TrimSpace(routerMeshIP)
	if ip := net.ParseIP(trimmedMeshIP).To4(); ip != nil {
		meshPrefix = fmt.Sprintf("%d.%d.%d.", ip[0], ip[1], ip[2])
	}
	var nameMatchIP string
	for _, snap := range snaps {
		isTunName := isEasyTierTunInterfaceName(snap.Name)
		for _, ipStr := range snap.Addrs {
			ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			normIP := ip.String()
			if meshPrefix != "" && strings.HasPrefix(normIP, meshPrefix) && normIP != trimmedMeshIP {
				return normIP
			}
			if isTunName && nameMatchIP == "" && normIP != trimmedMeshIP {
				nameMatchIP = normIP
			}
		}
	}
	if nameMatchIP != "" {
		return nameMatchIP
	}
	if strings.TrimSpace(rawLog) != "" {
		matches := etVirtualIPRe.FindAllStringSubmatch(rawLog, -1)
		for i := len(matches) - 1; i >= 0; i-- {
			if len(matches[i]) >= 2 {
				cand := strings.TrimSpace(matches[i][1])
				if net.ParseIP(cand).To4() != nil && cand != trimmedMeshIP {
					return cand
				}
			}
		}
	}
	return ""
}

func (s *RoamingServiceServer) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeSvcJSON(w, http.StatusOK, s.statusSnapshot())
}

func (s *RoamingServiceServer) handleStartTun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var req RoamingSvcStartTunReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 JSON 请求"})
		return
	}

	req.BinPath = strings.TrimSpace(req.BinPath)
	req.NetworkName = strings.TrimSpace(req.NetworkName)
	req.NetworkSecret = strings.TrimSpace(req.NetworkSecret)
	req.RouterMeshIP = strings.TrimSpace(req.RouterMeshIP)
	req.HomeLANIP = strings.TrimSpace(req.HomeLANIP)

	if req.BinPath == "" || !isRegularFile(req.BinPath) {
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "easytier-core.exe 路径不存在"})
		return
	}
	if !s.allowAnyBinPath && !strings.EqualFold(filepath.Base(req.BinPath), easyTierBinaryName) {
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "仅允许拉起 easytier-core.exe"})
		return
	}
	if !s.allowAnyBinPath && runtime.GOOS == "windows" {
		if !hasEasyTierPacketDLL(req.BinPath) {
			writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("easytier-core.exe 同目录缺少 %s，无法启动原 IP 透明直连服务，请使用完整绿色包或重新获取引擎", easyTierPacketDLLName)})
			return
		}
		if !hasEasyTierWintunDLL(req.BinPath) {
			writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("easytier-core.exe 同目录缺少 %s，无法创建 TUN 虚拟网卡，请使用完整绿色包或重新获取引擎", easyTierWintunDLLName)})
			return
		}
	}
	if req.NetworkName == "" {
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 network_name"})
		return
	}

	// Stop any previously running TUN instance before starting a new one.
	s.stopManagedTun()

	cfg := EasyTierRoamingConfig{
		Enabled:       true,
		NetworkName:   req.NetworkName,
		NetworkSecret: req.NetworkSecret,
		RouterMeshIP:  req.RouterMeshIP,
		Peers:         req.Peers,
		EnableKCP:     req.EnableKCP,
	}
	args := buildEasyTierTunArgs(cfg, req.HomeLANIP, req.LocalForwardPort, req.HomeRouterPort)
	var extraEnv []string
	if req.NetworkSecret != "" {
		extraEnv = append(extraEnv, "ET_NETWORK_SECRET="+req.NetworkSecret)
	}

	s.mu.RLock()
	startFn := s.startProcessFn
	s.mu.RUnlock()
	if startFn == nil {
		startFn = defaultStartEasyTierTunProcess
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd, logBuf, err := startFn(ctx, req.BinPath, args, extraEnv)
	if err != nil {
		cancel()
		s.mu.Lock()
		s.tunActive = false
		s.lastError = fmt.Sprintf("拉起 TUN 隧道失败: %v", err)
		s.mu.Unlock()
		writeSvcJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":         false,
			"error":      s.statusSnapshot().LastError,
			"running":    true,
			"tun_active": false,
		})
		return
	}

	done := make(chan struct{})
	s.mu.Lock()
	s.tunActive = true
	s.routerMeshIP = req.RouterMeshIP
	s.forwardPort = req.LocalForwardPort
	s.lastError = ""
	s.diagTail = ""
	s.tunCmd = cmd
	s.tunCancel = cancel
	s.tunDone = done
	s.tunLogBuf = logBuf
	s.networkSecret = req.NetworkSecret
	s.mu.Unlock()

	go s.monitorManagedTun(ctx, cmd, logBuf, req.NetworkSecret, done)

	writeSvcJSON(w, http.StatusOK, s.statusSnapshot())
}

func (s *RoamingServiceServer) monitorManagedTun(ctx context.Context, cmd *exec.Cmd, logBuf *limitedBuffer, secret string, done chan struct{}) {
	defer close(done)

	var exitErr error
	if cmd != nil && cmd.Process != nil {
		exitErr = cmd.Wait()
	} else {
		<-ctx.Done()
		exitErr = ctx.Err()
	}

	var diag string
	if logBuf != nil {
		diag = extractSanitizedEasyTierDiagLines(logBuf.String(), secret, 3)
	}

	s.mu.Lock()
	if s.tunCmd == cmd {
		s.tunActive = false
		s.tunCmd = nil
		s.tunCancel = nil
		s.tunDone = nil
		s.diagTail = diag
		if ctx.Err() == nil {
			errMsg := "EasyTier TUN 进程已退出"
			if exitErr != nil {
				errMsg = fmt.Sprintf("EasyTier TUN 进程异常退出: %v", exitErr)
			}
			if diag != "" {
				errMsg = errMsg + " (" + diag + ")"
			}
			s.lastError = errMsg
		}
	}
	s.mu.Unlock()
}

func (s *RoamingServiceServer) stopManagedTun() {
	s.mu.Lock()
	cancel := s.tunCancel
	done := s.tunDone
	cmd := s.tunCmd
	s.tunCancel = nil
	s.tunDone = nil
	s.tunCmd = nil
	s.tunActive = false
	s.forwardPort = 0
	s.lastError = ""
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func (s *RoamingServiceServer) handleStopTun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	s.stopManagedTun()
	writeSvcJSON(w, http.StatusOK, s.statusSnapshot())
}

func (s *RoamingServiceServer) handleGuardApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	var policy WFPGuardPolicy
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&policy); err != nil {
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "无效的 WFP 护航策略 JSON"})
		return
	}
	s.mu.RLock()
	wfp := s.wfpGuard
	s.mu.RUnlock()
	if wfp == nil {
		writeSvcJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "WFP 护航控制器未初始化"})
		return
	}
	if _, err := wfp.ApplyPolicy(policy); err != nil {
		snap := s.statusSnapshot()
		snap.OK = false
		snap.GuardLastError = err.Error()
		writeSvcJSON(w, http.StatusBadRequest, map[string]any{
			"ok":               false,
			"error":            err.Error(),
			"running":          snap.Running,
			"wfp_armed":        snap.WFPArmed,
			"wfp_rule_count":   snap.WFPRuleCount,
			"guard_state":      snap.GuardState,
			"guard_last_error": err.Error(),
		})
		return
	}
	writeSvcJSON(w, http.StatusOK, s.statusSnapshot())
}

func (s *RoamingServiceServer) handleGuardDisarm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	s.mu.RLock()
	wfp := s.wfpGuard
	s.mu.RUnlock()
	if wfp != nil {
		_ = wfp.DisarmAndCleanup()
	}
	writeSvcJSON(w, http.StatusOK, s.statusSnapshot())
}

// OnPowerEvent reacts to Windows SCM SERVICE_CONTROL_POWEREVENT (suspend/resume) at 0ms
// by arming Fail-Closed WFP lock before user-mode apps can leak direct SYN packets.
func (s *RoamingServiceServer) OnPowerEvent(eventType uint32) {
	const (
		pbtSuspend         = 0x0004
		pbtResumeSuspend   = 0x0007
		pbtResumeAutomatic = 0x0012
	)
	var label string
	switch eventType {
	case pbtSuspend:
		label = "suspend"
	case pbtResumeSuspend:
		label = "resume_suspend"
	case pbtResumeAutomatic:
		label = "resume_automatic"
	default:
		return
	}

	s.mu.Lock()
	s.powerResumeCount++
	s.lastPowerEvent = fmt.Sprintf("%s@%s", label, time.Now().Format("15:04:05"))
	wfp := s.wfpGuard
	s.mu.Unlock()

	if wfp != nil {
		_, _ = wfp.TriggerPowerResumeFailClosed()
	}
}

// handleReloadSelf gracefully stops the managed easytier-core child process after a short delay
// and exits with a non-zero code so Windows SCM automatically restarts CairnRoamingSvc on the
// newly replaced CairnHelper.exe without requiring UAC.
func (s *RoamingServiceServer) handleReloadSelf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSvcJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	writeSvcJSON(w, http.StatusOK, map[string]any{"ok": true, "reloading": true})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	s.mu.RLock()
	delay := s.reloadDelay
	exitFn := s.reloadExitFn
	s.mu.RUnlock()
	if delay <= 0 {
		delay = 200 * time.Millisecond
	}
	if exitFn == nil {
		exitFn = os.Exit
	}

	s.reloadOnce.Do(func() {
		go func() {
			time.Sleep(delay)
			s.mu.RLock()
			wfp := s.wfpGuard
			s.mu.RUnlock()
			if wfp != nil {
				_ = wfp.DisarmAndCleanup()
			}
			s.stopManagedTun()
			// Release 127.0.0.1:18089 listener explicitly before exiting so the restarted SCM instance binds cleanly.
			s.mu.Lock()
			ln := s.ln
			s.ln = nil
			s.mu.Unlock()
			if ln != nil {
				_ = ln.Close()
			}
			exitFn(1)
		}()
	})
}

func writeSvcJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// RoamingServiceClient communicates with the local CairnRoamingSvc loopback IPC server.
type RoamingServiceClient struct {
	baseURL    string
	tokenPath  string
	httpClient *http.Client
}

func NewRoamingServiceClient(baseURL, tokenPath string) *RoamingServiceClient {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "http://" + RoamingServiceListenAddr
	}
	if strings.TrimSpace(tokenPath) == "" {
		tokenPath = GetRoamingServiceTokenPath()
	}
	return &RoamingServiceClient{
		baseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		tokenPath: tokenPath,
		httpClient: &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				Proxy: nil,
				DialContext: (&net.Dialer{
					Timeout: 1200 * time.Millisecond,
				}).DialContext,
			},
		},
	}
}

func (c *RoamingServiceClient) readToken() (string, error) {
	b, err := os.ReadFile(c.tokenPath)
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", errors.New("服务鉴权 Token 为空")
	}
	return tok, nil
}

func (c *RoamingServiceClient) doJSON(ctx context.Context, method, path string, body any) (RoamingSvcStatusResp, error) {
	tok, err := c.readToken()
	if err != nil {
		return RoamingSvcStatusResp{}, err
	}
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return RoamingSvcStatusResp{}, err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return RoamingSvcStatusResp{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return RoamingSvcStatusResp{}, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return RoamingSvcStatusResp{}, err
	}
	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &errResp)
		if errResp.Error != "" {
			return RoamingSvcStatusResp{}, fmt.Errorf("服务返回 HTTP %d: %s", resp.StatusCode, errResp.Error)
		}
		return RoamingSvcStatusResp{}, fmt.Errorf("服务返回 HTTP %d", resp.StatusCode)
	}
	var out RoamingSvcStatusResp
	if err := json.Unmarshal(raw, &out); err != nil {
		return RoamingSvcStatusResp{}, err
	}
	return out, nil
}

func (c *RoamingServiceClient) Status(ctx context.Context) (RoamingSvcStatusResp, error) {
	return c.doJSON(ctx, http.MethodGet, "/svc/status", nil)
}

func (c *RoamingServiceClient) StartTun(ctx context.Context, req RoamingSvcStartTunReq) (RoamingSvcStatusResp, error) {
	return c.doJSON(ctx, http.MethodPost, "/svc/start-tun", req)
}

func (c *RoamingServiceClient) StopTun(ctx context.Context) (RoamingSvcStatusResp, error) {
	return c.doJSON(ctx, http.MethodPost, "/svc/stop-tun", nil)
}

func (c *RoamingServiceClient) ApplyGuard(ctx context.Context, policy WFPGuardPolicy) (RoamingSvcStatusResp, error) {
	return c.doJSON(ctx, http.MethodPost, "/svc/guard/apply", policy)
}

func (c *RoamingServiceClient) DisarmGuard(ctx context.Context) (RoamingSvcStatusResp, error) {
	return c.doJSON(ctx, http.MethodPost, "/svc/guard/disarm", nil)
}

func (c *RoamingServiceClient) ReloadSelf(ctx context.Context) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/svc/reload-self", nil)
	return err
}
