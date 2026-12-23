package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	RoamingServiceName          = "CairnRoamingSvc"
	RoamingServiceDisplayName   = "成蹊零感漫游服务 (Cairn Roaming Service)"
	RoamingServiceDescription   = "AI 电脑助手轻量后台漫游服务，用于离家时免弹窗创建虚拟网卡原 IP 直连公司内网。"
	RoamingServiceListenAddr    = "127.0.0.1:18089"
	RoamingServiceInstallFlag   = "--install-roaming-service"
	RoamingServiceUninstallFlag = "--uninstall-roaming-service"

	roamingSvcPBTSuspend            uint32 = 0x0004
	roamingSvcPBTResumeSuspend      uint32 = 0x0007
	roamingSvcPBTResumeAutomatic    uint32 = 0x0012
	defaultSuspendPowerEventTimeout        = 800 * time.Millisecond
)

// TrustedEasyTierCoreSHA256 may be pinned at build time via -ldflags to enforce an exact
// SHA-256 digest for easytier-core.exe launched by CairnRoamingSvc.
var TrustedEasyTierCoreSHA256 = ""

var (
	// ErrRoamingServiceElevationCancelled indicates the user clicked "No" on the Windows UAC prompt.
	ErrRoamingServiceElevationCancelled = errors.New("你取消了系统管理员授权，未做任何改动")
	// ErrRoamingServiceOpInProgress prevents concurrent UAC prompts or overlapping SCM operations.
	ErrRoamingServiceOpInProgress = errors.New("护航服务操作正在进行中，请在系统授权弹窗中完成确认或稍后再试")

	// Testable hooks (default to real platform implementations).
	installRoamingServiceElevatedFn   = InstallRoamingServiceElevated
	uninstallRoamingServiceElevatedFn = UninstallRoamingServiceElevated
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
	GuardState        string `json:"guard_state,omitempty"`
	SplitMode         string `json:"split_mode,omitempty"`
	WFPArmed          bool   `json:"wfp_armed"`
	WFPDynamicSession bool   `json:"wfp_dynamic_session"`
	WFPRuleCount      int    `json:"wfp_rule_count,omitempty"`
	WFPBackend        string `json:"wfp_backend,omitempty"`
	WFPHealthOK       bool   `json:"wfp_health_ok"`
	PowerResumeCount  int    `json:"power_resume_count,omitempty"`
	LastPowerEvent    string `json:"last_power_event,omitempty"`
	GuardLastError    string `json:"guard_last_error,omitempty"`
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

// GetRoamingServiceOwnerSIDPath returns the sibling metadata file storing the installing user's SID.
func GetRoamingServiceOwnerSIDPath(tokenPath string) string {
	if strings.TrimSpace(tokenPath) == "" {
		tokenPath = GetRoamingServiceTokenPath()
	}
	return filepath.Join(filepath.Dir(tokenPath), "roaming_svc_owner.sid")
}

// isTrustedSingleUserSID validates that sid is an individual Windows local/domain/Entra user SID
// (S-1-5-21-... with RID == 500 or RID >= 1000, or S-1-12-1-...) and strictly rejects broad/well-known
// groups such as Everyone (S-1-1-0 / WD), Users (S-1-5-32-545 / BU), Authenticated Users (S-1-5-11 / AU),
// and AD domain built-in groups (Domain Users -513, Domain Guests -514, Domain Computers -515, etc.).
func isTrustedSingleUserSID(sid string) bool {
	s := strings.TrimSpace(sid)
	if len(s) < 15 || len(s) > 96 {
		return false
	}
	upper := strings.ToUpper(s)
	isNTAuth := strings.HasPrefix(upper, "S-1-5-21-")
	isEntra := strings.HasPrefix(upper, "S-1-12-1-")
	if !isNTAuth && !isEntra {
		return false
	}
	parts := strings.Split(upper, "-")
	// S - 1 - 5 - 21 - <d1> - <d2> - <d3> - <rid>  => at least 8 segments
	if len(parts) < 8 || parts[0] != "S" {
		return false
	}
	for _, seg := range parts[1:] {
		if seg == "" || len(seg) > 12 {
			return false
		}
		for i := 0; i < len(seg); i++ {
			if seg[i] < '0' || seg[i] > '9' {
				return false
			}
		}
	}
	if isNTAuth {
		rid, err := strconv.ParseUint(parts[len(parts)-1], 10, 64)
		if err != nil {
			return false
		}
		// Reject AD/local well-known domain group RIDs (512..999 such as 513 Domain Users, 514 Domain Guests, 515 Domain Computers).
		if rid != 500 && rid < 1000 {
			return false
		}
	}
	return true
}

// BuildRoamingTokenSDDL builds a protected Windows DACL (D:P, inheritance disabled) granting
// Full Control to SYSTEM (SY) and Administrators (BA), with optional scoped access for a single
// validated user SID. Broad groups (Users/BU, Everyone/WD, Authenticated Users/AU) are never granted.
func BuildRoamingTokenSDDL(trustedUserSID string, allowWriteForTrusted bool) string {
	base := "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
	sid := strings.TrimSpace(trustedUserSID)
	if !isTrustedSingleUserSID(sid) {
		return base
	}
	rights := "FR"
	if allowWriteForTrusted {
		rights = "FA"
	}
	return base + "(A;;" + rights + ";;;" + sid + ")"
}

// BuildRoamingTokenDirSDDL builds a protected Windows directory DACL for %PROGRAMDATA%\Cairn
// so unprivileged Users / Everyone / Authenticated Users can NEVER create, plant, or squat files
// inside the service metadata directory. Under LocalSystem, the single trusted interactive user
// receives non-inheriting read/traverse (GRGX) only.
func BuildRoamingTokenDirSDDL(trustedUserSID string, allowWriteForTrusted bool) string {
	base := "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	sid := strings.TrimSpace(trustedUserSID)
	if !isTrustedSingleUserSID(sid) {
		return base
	}
	if allowWriteForTrusted {
		return base + "(A;OICI;FA;;;" + sid + ")"
	}
	return base + "(A;;GRGX;;;" + sid + ")"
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

	// Testable hooks & security configuration
	startProcessFn      func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
	allowedBinDirs      []string
	trustedBinSHA256    string
	skipPEHeaderCheck   bool
	hardenTokenDirACLFn func(tokenPath string) error
	hardenTokenACLFn    func(path string) error
	powerEventFn        func(eventType uint32)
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

	// ADR-061 AI Vault native timezone test hook override
	vaultTZOpsOvr *vaultTZOps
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
		hardenTokenDirACLFn: hardenRoamingTokenDirACL,
		hardenTokenACLFn:    hardenRoamingTokenFileACL,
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

	s.mu.RLock()
	hardenDirFn := s.hardenTokenDirACLFn
	hardenFn := s.hardenTokenACLFn
	s.mu.RUnlock()
	if hardenDirFn == nil {
		hardenDirFn = hardenRoamingTokenDirACL
	}
	if hardenFn == nil {
		hardenFn = hardenRoamingTokenFileACL
	}
	// Tighten parent directory ACL BEFORE creating any temp token file so nothing inherits Users:Read.
	if err := hardenDirFn(s.tokenPath); err != nil {
		_ = ln.Close()
		return fmt.Errorf("收紧服务 Token 目录权限失败: %w", err)
	}
	// Zero-exposure token write: create empty O_EXCL temp file -> tighten DACL -> write secret -> atomic replace.
	tmpTok := fmt.Sprintf("%s.tmp.%d", s.tokenPath, time.Now().UnixNano())
	f, err := os.OpenFile(tmpTok, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("创建服务 Token 临时文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("关闭服务 Token 临时文件失败: %w", err)
	}
	if err := hardenFn(tmpTok); err != nil {
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("收紧服务 Token 临时文件权限失败: %w", err)
	}
	fWrite, err := os.OpenFile(tmpTok, os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("打开已加固服务 Token 临时文件失败: %w", err)
	}
	if _, err := fWrite.Write([]byte(tok + "\n")); err != nil {
		_ = fWrite.Close()
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("写入服务 Token 失败: %w", err)
	}
	if err := fWrite.Close(); err != nil {
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("刷新服务 Token 失败: %w", err)
	}
	if err := atomicReplaceFile(tmpTok, s.tokenPath); err != nil {
		_ = os.Remove(tmpTok)
		_ = ln.Close()
		return fmt.Errorf("原子替换服务 Token 失败: %w", err)
	}
	if err := hardenFn(s.tokenPath); err != nil {
		_ = os.Remove(s.tokenPath)
		_ = ln.Close()
		return fmt.Errorf("收紧服务 Token 文件权限失败: %w", err)
	}

	// Self-heal cleanup of any orphaned WFP sublayer before starting the IPC server.
	s.mu.Lock()
	if s.wfpGuard == nil {
		s.wfpGuard = NewWFPGuardController(nil)
	}
	wfp := s.wfpGuard
	s.mu.Unlock()
	_ = wfp.StartupSelfHeal()
	// ADR-061: Self-heal any orphaned Windows timezone switch left behind by crash or power loss.
	_ = s.SelfHealVaultTimezone()

	mux := http.NewServeMux()
	mux.HandleFunc("/svc/status", s.withAuth(s.handleStatus))
	mux.HandleFunc("/svc/start-tun", s.withAuth(s.handleStartTun))
	mux.HandleFunc("/svc/stop-tun", s.withAuth(s.handleStopTun))
	mux.HandleFunc("/svc/reload-self", s.withAuth(s.handleReloadSelf))
	mux.HandleFunc("/svc/guard/apply", s.withAuth(s.handleGuardApply))
	mux.HandleFunc("/svc/guard/disarm", s.withAuth(s.handleGuardDisarm))
	mux.HandleFunc("/svc/tz/status", s.withAuth(s.handleVaultTZStatus))
	mux.HandleFunc("/svc/tz/set", s.withAuth(s.handleVaultTZSet))
	mux.HandleFunc("/svc/tz/restore", s.withAuth(s.handleVaultTZRestore))
	mux.HandleFunc("/svc/tz/self-heal", s.withAuth(s.handleVaultTZSelfHeal))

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
		GuardState:        wfpSt.GuardState,
		SplitMode:         wfpSt.SplitMode,
		WFPArmed:          wfpSt.Armed,
		WFPDynamicSession: wfpSt.DynamicSession,
		WFPRuleCount:      wfpSt.RuleCount,
		WFPBackend:        wfpSt.BackendName,
		WFPHealthOK:       wfpSt.LastHealthOK,
		PowerResumeCount:  powerCount,
		LastPowerEvent:    lastPowerEv,
		GuardLastError:    wfpSt.LastError,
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

func isUnsafeTempOrPublicDir(dir string) bool {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return true
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	norm := strings.ToLower(strings.ReplaceAll(clean, "\\", "/"))
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		if absTmp, err := filepath.Abs(tmp); err == nil {
			tmp = absTmp
		}
		tmpNorm := strings.ToLower(strings.ReplaceAll(filepath.Clean(tmp), "\\", "/"))
		if norm == tmpNorm || strings.HasPrefix(norm, tmpNorm+"/") {
			return true
		}
	}
	if strings.Contains(norm, "/users/public/") || strings.HasSuffix(norm, "/users/public") ||
		strings.Contains(norm, "/windows/temp/") || strings.HasSuffix(norm, "/windows/temp") {
		return true
	}
	return false
}

func canonicalDirForCompare(dir string) string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return ""
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && strings.TrimSpace(resolved) != "" {
		clean = filepath.Clean(resolved)
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(clean)
	}
	return clean
}

// canonicalAllowedDirStrict returns the canonical comparison key for an allowlisted directory
// ONLY if the directory itself is NOT a symlink/NTFS junction. This prevents a low-privileged user
// from planting a junction at an allowlisted path to redirect the allowlist to an arbitrary directory.
func canonicalAllowedDirStrict(dir string) (string, bool) {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" {
		return "", false
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	if isWindowsReparsePoint(clean) {
		return "", false
	}
	st, err := os.Lstat(clean)
	if err != nil {
		// Directory does not exist yet: cannot be a valid binary directory.
		return "", false
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || strings.TrimSpace(resolved) == "" {
		return "", false
	}
	parentResolved, pErr := filepath.EvalSymlinks(filepath.Dir(clean))
	if pErr == nil && strings.TrimSpace(parentResolved) != "" {
		expected := filepath.Join(filepath.Clean(parentResolved), filepath.Base(clean))
		if runtime.GOOS == "windows" {
			if !strings.EqualFold(filepath.Clean(resolved), filepath.Clean(expected)) {
				return "", false
			}
		} else if filepath.Clean(resolved) != filepath.Clean(expected) {
			return "", false
		}
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.Clean(resolved)), true
	}
	return filepath.Clean(resolved), true
}

// GetProgramDataEasyTierBinDir returns %PROGRAMDATA%\Cairn\bin on Windows (machine-wide
// SYSTEM/Administrators-controlled staging directory for CairnRoamingSvc).
func GetProgramDataEasyTierBinDir() string {
	progData := strings.TrimSpace(os.Getenv("PROGRAMDATA"))
	if progData == "" {
		return ""
	}
	return filepath.Join(progData, "Cairn", "bin")
}

// stageEasyTierBinariesToProgramData copies a verified EasyTier TUN bundle
// (easytier-core.exe + Packet.dll + wintun.dll + .sha256 sidecar) into the
// SYSTEM/Administrators-protected %PROGRAMDATA%\Cairn\bin directory during elevated
// service installation/repair. This eliminates the Windows LocalSystem %LOCALAPPDATA%
// mismatch without ever relaxing CairnRoamingSvc's path whitelist to user-writable dirs.
func stageEasyTierBinariesToProgramData(exePath string) error {
	destDir := GetProgramDataEasyTierBinDir()
	if destDir == "" {
		return nil
	}
	return stageEasyTierBinariesToDir(exePath, destDir, false)
}

func stageEasyTierBinariesToDir(exePath, destDir string, skipPE bool) error {
	destDir = filepath.Clean(strings.TrimSpace(destDir))
	if destDir == "" {
		return nil
	}
	srcBin := findEasyTierSourceForStaging(exePath)
	if srcBin == "" {
		return nil
	}
	if isWindowsReparsePoint(srcBin) {
		return fmt.Errorf("拒绝从符号链接/重解析点复制服务引擎: %s", srcBin)
	}
	resolvedSrc, err := filepath.EvalSymlinks(srcBin)
	if err != nil || strings.TrimSpace(resolvedSrc) == "" {
		return fmt.Errorf("无法解析服务引擎源路径: %w", err)
	}
	srcDir := filepath.Dir(resolvedSrc)
	if runtime.GOOS == "windows" {
		if !isRegularFileInDirWithoutEscape(srcDir, easyTierPacketDLLName) || !isRegularFileInDirWithoutEscape(srcDir, easyTierWintunDLLName) {
			return fmt.Errorf("源目录缺少完整的 %s/%s，跳过同步至受控服务目录", easyTierPacketDLLName, easyTierWintunDLLName)
		}
	}

	// Check reparse points BEFORE MkdirAll so a pre-existing junction cannot redirect directory creation.
	parentDir := filepath.Dir(destDir)
	if isWindowsReparsePoint(parentDir) {
		return fmt.Errorf("安全拦截：受控服务父目录不允许为重解析点 (%s)", parentDir)
	}
	if isWindowsReparsePoint(destDir) {
		return fmt.Errorf("安全拦截：受控服务引擎目录不允许为重解析点 (%s)", destDir)
	}
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("创建受控服务父目录失败: %w", err)
	}
	if isWindowsReparsePoint(parentDir) {
		return fmt.Errorf("安全拦截：受控服务父目录不允许为重解析点 (%s)", parentDir)
	}
	if err := os.MkdirAll(destDir, 0700); err != nil {
		return fmt.Errorf("创建受控服务引擎目录失败: %w", err)
	}
	if isWindowsReparsePoint(destDir) {
		return fmt.Errorf("安全拦截：受控服务引擎目录不允许为重解析点 (%s)", destDir)
	}
	// Harden destDir ACL BEFORE copying any temp files so no unprivileged user can tamper with staged files.
	if err := hardenProgramDataBinDir(destDir); err != nil {
		return err
	}

	filesToCopy := []string{easyTierBinaryName}
	if runtime.GOOS == "windows" {
		filesToCopy = append(filesToCopy, easyTierPacketDLLName, easyTierWintunDLLName)
	}

	// Phase 1: Copy all files into O_EXCL temp files inside the already-hardened destDir.
	stagedTemps := make(map[string]string, len(filesToCopy))
	cleanupTemps := func() {
		for _, tmp := range stagedTemps {
			_ = os.Remove(tmp)
		}
	}
	for _, name := range filesToCopy {
		srcFile := filepath.Join(srcDir, name)
		dstFile := filepath.Join(destDir, name)
		tmpFile, copyErr := copyFileToTempProtected(srcFile, dstFile)
		if copyErr != nil {
			cleanupTemps()
			return fmt.Errorf("复制 %s 至受控临时文件失败: %w", name, copyErr)
		}
		stagedTemps[name] = tmpFile
	}

	// Phase 2: Validate ALL staged copies AFTER copying (eliminates TOCTOU against user-writable srcDir).
	if runtime.GOOS == "windows" && !skipPE {
		for _, name := range filesToCopy {
			if err := validateWindowsPEHeader(stagedTemps[name]); err != nil {
				cleanupTemps()
				return fmt.Errorf("安全拦截：受控副本 %s PE 格式校验失败: %w", name, err)
			}
		}
	}

	// Verify easytier-core.exe SHA-256 against any configured trusted pin (build-time or protected ProgramData pin)
	// before committing, so an untrusted binary can never be blessed into %PROGRAMDATA%\Cairn\bin.
	stagedExeTmp := stagedTemps[easyTierBinaryName]
	actualSHA, shaErr := computeFileSHA256Hex(stagedExeTmp)
	if shaErr != nil {
		cleanupTemps()
		return fmt.Errorf("计算受控服务引擎 SHA-256 失败: %w", shaErr)
	}
	expectedPin, pinErr := resolveTrustedStagingPinSHA256()
	if pinErr != nil {
		cleanupTemps()
		return pinErr
	}
	if expectedPin != "" {
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(actualSHA)), []byte(expectedPin)) != 1 {
			cleanupTemps()
			return fmt.Errorf("安全拦截：easytier-core.exe SHA-256 与受信指纹不匹配，已拒绝同步至受控服务目录")
		}
	} else {
		// Fail-closed if a co-located .sha256 manifest exists in srcDir and is malformed or mismatched.
		srcSidecar := filepath.Join(srcDir, easyTierBinaryName+".sha256")
		if _, stErr := os.Lstat(srcSidecar); stErr == nil {
			if isWindowsReparsePoint(srcSidecar) {
				cleanupTemps()
				return fmt.Errorf("安全拦截：源校验文件为重解析点，已拒绝同步")
			}
			rawSidecar, rErr := os.ReadFile(srcSidecar)
			if rErr != nil {
				cleanupTemps()
				return fmt.Errorf("安全拦截：无法读取源校验文件: %w", rErr)
			}
			parsedSidecar := parseSHA256Sidecar(string(rawSidecar))
			if parsedSidecar == "" || subtle.ConstantTimeCompare([]byte(strings.ToLower(actualSHA)), []byte(parsedSidecar)) != 1 {
				cleanupTemps()
				return fmt.Errorf("安全拦截：easytier-core.exe 与源 .sha256 校验清单不匹配，已拒绝同步至受控服务目录")
			}
		}
	}

	// Phase 3: Commit all validated temp files atomically and lock each file's ACL.
	sidecarPath := filepath.Join(destDir, easyTierBinaryName+".sha256")
	for _, name := range filesToCopy {
		dstFile := filepath.Join(destDir, name)
		if err := commitTempFileAtomic(stagedTemps[name], dstFile, name); err != nil {
			cleanupTemps()
			_ = os.Remove(sidecarPath)
			return fmt.Errorf("提交 %s 至受控服务目录失败: %w", name, err)
		}
		delete(stagedTemps, name)
		if err := hardenProgramDataBinFile(dstFile); err != nil {
			cleanupTemps()
			_ = os.Remove(sidecarPath)
			return err
		}
	}

	// Phase 4: Atomically write & harden the .sha256 sidecar using O_EXCL temp file.
	if err := writeSHA256SidecarAtomic(filepath.Join(destDir, easyTierBinaryName), actualSHA); err != nil {
		_ = os.Remove(sidecarPath)
		return err
	}
	_ = hardenProgramDataBinFile(sidecarPath)
	return nil
}

func resolveTrustedStagingPinSHA256() (string, error) {
	if pin := strings.ToLower(strings.TrimSpace(TrustedEasyTierCoreSHA256)); pin != "" {
		return pin, nil
	}
	if progData := strings.TrimSpace(os.Getenv("PROGRAMDATA")); progData != "" {
		progPinPath := filepath.Join(progData, "Cairn", "easytier_trusted.sha256")
		if _, stErr := os.Lstat(progPinPath); stErr == nil {
			if !isTrustedAdminOrSystemFile(progPinPath) {
				return "", fmt.Errorf("安全拦截：受控受信指纹文件 %s 属主/权限异常，已拒绝同步", progPinPath)
			}
			raw, rErr := os.ReadFile(progPinPath)
			if rErr != nil {
				return "", fmt.Errorf("安全拦截：无法读取受信指纹文件 %s: %w", progPinPath, rErr)
			}
			parsed := parseSHA256Sidecar(string(raw))
			if parsed == "" {
				return "", fmt.Errorf("安全拦截：受信指纹文件 %s 格式无效，已拒绝同步", progPinPath)
			}
			return parsed, nil
		}
	}
	return "", nil
}

func writeSHA256SidecarAtomic(binPath, shaHex string) error {
	sidecarPath := binPath + ".sha256"
	if isWindowsReparsePoint(sidecarPath) {
		return fmt.Errorf("安全拦截：拒绝写入重解析点校验文件 (%s)", sidecarPath)
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", sidecarPath, os.Getpid(), time.Now().UnixNano())
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	content := strings.ToLower(strings.TrimSpace(shaHex)) + "  " + filepath.Base(binPath) + "\n"
	_, wErr := f.WriteString(content)
	cErr := f.Close()
	if wErr != nil || cErr != nil {
		_ = os.Remove(tmpPath)
		if wErr != nil {
			return wErr
		}
		return cErr
	}
	return commitTempFileAtomic(tmpPath, sidecarPath, filepath.Base(sidecarPath))
}

func findEasyTierSourceForStaging(exePath string) string {
	var candidates []string
	if cleanExe := strings.TrimSpace(exePath); cleanExe != "" {
		exeDir := filepath.Dir(cleanExe)
		candidates = append(candidates, filepath.Join(exeDir, easyTierBinaryName))
		if strings.EqualFold(filepath.Base(exeDir), "CairnHelper") {
			candidates = append(candidates, filepath.Join(filepath.Dir(exeDir), "Cairn", "bin", easyTierBinaryName))
		}
	}
	if inst := strings.TrimSpace(GetEasyTierCoreInstallPath()); inst != "" {
		candidates = append(candidates, inst)
	}
	for _, c := range candidates {
		if isEasyTierBinaryCompleteForTun(c) && !isWindowsReparsePoint(c) {
			return c
		}
	}
	return ""
}

func copyFileToTempProtected(srcPath, dstPath string) (string, error) {
	if isWindowsReparsePoint(srcPath) || isWindowsReparsePoint(dstPath) {
		return "", fmt.Errorf("拒绝读写重解析点文件")
	}
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()

	tmpPath := fmt.Sprintf("%s.stage.%d.%d", dstPath, os.Getpid(), time.Now().UnixNano())
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	const maxStageSize = 128 * 1024 * 1024
	n, copyErr := io.Copy(out, io.LimitReader(in, maxStageSize+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > maxStageSize {
		_ = os.Remove(tmpPath)
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		return "", fmt.Errorf("文件体积异常 (%d 字节)", n)
	}
	return tmpPath, nil
}

// defaultAllowedTunBinDirs returns the strict set of controlled installation directories from which
// CairnRoamingSvc is allowed to launch easytier-core.exe. Temporary/public user-writable directories
// and unprotected %PROGRAMDATA%\Cairn\bin directories are explicitly excluded.
func defaultAllowedTunBinDirs() []string {
	var raw []string
	// Prioritize machine-wide %PROGRAMDATA%\Cairn\bin ONLY when strictly owned by SYSTEM/Administrators with a protected DACL.
	if progDataBin := GetProgramDataEasyTierBinDir(); progDataBin != "" {
		if isTrustedAdminOrSystemDir(progDataBin) {
			raw = append(raw, progDataBin)
		}
	}
	if selfExe, err := os.Executable(); err == nil && strings.TrimSpace(selfExe) != "" {
		if absExe, aErr := filepath.Abs(selfExe); aErr == nil {
			selfExe = absExe
		}
		if !isWindowsReparsePoint(selfExe) {
			if resolvedExe, rErr := filepath.EvalSymlinks(selfExe); rErr == nil && strings.TrimSpace(resolvedExe) != "" {
				selfExe = resolvedExe
			}
			selfDir := filepath.Dir(selfExe)
			raw = append(raw, selfDir)
			// Standard per-user install (%LOCALAPPDATA%\CairnHelper\CairnHelper.exe) -> sibling Cairn\bin.
			if strings.EqualFold(filepath.Base(selfDir), "CairnHelper") {
				raw = append(raw, filepath.Join(filepath.Dir(selfDir), "Cairn", "bin"))
			}
		}
	}
	if installBin := strings.TrimSpace(GetEasyTierCoreInstallPath()); installBin != "" {
		raw = append(raw, filepath.Dir(installBin))
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, d := range raw {
		if strings.TrimSpace(d) == "" || isUnsafeTempOrPublicDir(d) {
			continue
		}
		key, ok := canonicalAllowedDirStrict(d)
		if !ok || key == "" {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, filepath.Clean(d))
	}
	return out
}

func computeFileSHA256Hex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func parseSHA256Sidecar(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	cand := strings.ToLower(strings.TrimSpace(fields[0]))
	if len(cand) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(cand); err != nil {
		return ""
	}
	return cand
}

func writeSHA256Sidecar(binPath string) error {
	sum, err := computeFileSHA256Hex(binPath)
	if err != nil {
		return err
	}
	return os.WriteFile(binPath+".sha256", []byte(sum+"  "+filepath.Base(binPath)+"\n"), 0600)
}

func validateWindowsPEHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var dosHeader [64]byte
	if _, err := io.ReadFull(f, dosHeader[:]); err != nil {
		return fmt.Errorf("无效的可执行文件头（文件过小）")
	}
	if dosHeader[0] != 'M' || dosHeader[1] != 'Z' {
		return fmt.Errorf("无效的 Windows PE 文件头（缺少 MZ 签名）")
	}
	peOffset := int64(binary.LittleEndian.Uint32(dosHeader[60:64]))
	if peOffset < 64 || peOffset > 16*1024*1024 {
		return fmt.Errorf("无效的 Windows PE 偏移")
	}
	var peSig [4]byte
	if _, err := f.ReadAt(peSig[:], peOffset); err != nil {
		return fmt.Errorf("无法读取 Windows PE 签名")
	}
	if peSig[0] != 'P' || peSig[1] != 'E' || peSig[2] != 0 || peSig[3] != 0 {
		return fmt.Errorf("无效的 Windows PE 签名")
	}
	return nil
}

func isRegularFileInDirWithoutEscape(dir, fileName string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	expectedDir := canonicalDirForCompare(dir)
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(e.Name(), fileName) {
			continue
		}
		full := filepath.Join(dir, e.Name())
		resolved, rErr := filepath.EvalSymlinks(full)
		if rErr != nil {
			return false
		}
		st, sErr := os.Stat(resolved)
		if sErr != nil || !st.Mode().IsRegular() {
			return false
		}
		if canonicalDirForCompare(filepath.Dir(resolved)) != expectedDir {
			return false
		}
		return true
	}
	return false
}

func (s *RoamingServiceServer) resolveAndValidateTunBinary(rawBinPath string) (string, int, error) {
	s.mu.RLock()
	customDirs := append([]string(nil), s.allowedBinDirs...)
	pinnedSHA := strings.TrimSpace(s.trustedBinSHA256)
	skipPE := s.skipPEHeaderCheck
	s.mu.RUnlock()

	usingDefaultDirs := len(customDirs) == 0
	allowedDirs := customDirs
	if usingDefaultDirs {
		allowedDirs = defaultAllowedTunBinDirs()
	}

	allowedKeys := make(map[string]struct{}, len(allowedDirs))
	strictAllowedDirs := make([]string, 0, len(allowedDirs))
	for _, d := range allowedDirs {
		if k, ok := canonicalAllowedDirStrict(d); ok && k != "" {
			allowedKeys[k] = struct{}{}
			strictAllowedDirs = append(strictAllowedDirs, d)
		}
	}

	var candidatePath string
	if rawBinPath == "" {
		// Allow clients to omit BinPath and let the service pick easytier-core.exe from its controlled dirs.
		// Prefer a directory that has the full TUN bundle (easytier-core.exe + Packet.dll + wintun.dll).
		for _, d := range strictAllowedDirs {
			cand := filepath.Join(d, easyTierBinaryName)
			if isEasyTierBinaryCompleteForTun(cand) && !isWindowsReparsePoint(cand) {
				candidatePath = cand
				break
			}
		}
		if candidatePath == "" {
			for _, d := range strictAllowedDirs {
				cand := filepath.Join(d, easyTierBinaryName)
				if isRegularFile(cand) && !isWindowsReparsePoint(cand) {
					candidatePath = cand
					break
				}
			}
		}
		if candidatePath == "" {
			return "", http.StatusBadRequest, errors.New("受控安装目录中未找到 easytier-core.exe")
		}
	} else {
		for _, r := range rawBinPath {
			if r < 0x20 || r == 0x7f || r == '"' || r == '\'' || r == '`' {
				return "", http.StatusForbidden, errors.New("拒绝非法 bin_path 字符")
			}
		}
		if strings.HasPrefix(rawBinPath, `\\`) || strings.HasPrefix(rawBinPath, `//`) {
			return "", http.StatusForbidden, errors.New("安全拦截：禁止从网络共享 UNC 路径拉起可执行文件")
		}
		normSlashes := strings.ReplaceAll(rawBinPath, "\\", "/")
		for _, seg := range strings.Split(normSlashes, "/") {
			if seg == ".." {
				return "", http.StatusForbidden, errors.New("安全拦截：bin_path 禁止包含路径穿越 ..")
			}
		}
		if !filepath.IsAbs(rawBinPath) {
			return "", http.StatusForbidden, errors.New("安全拦截：bin_path 必须为受控目录绝对路径")
		}
		clean := filepath.Clean(rawBinPath)
		if !strings.EqualFold(filepath.Base(clean), easyTierBinaryName) {
			return "", http.StatusBadRequest, errors.New("仅允许拉起 easytier-core.exe")
		}
		candidatePath = clean
	}

	resolvedPath, err := filepath.EvalSymlinks(candidatePath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", http.StatusBadRequest, errors.New("easytier-core.exe 路径不存在")
		}
		return "", http.StatusForbidden, fmt.Errorf("无法解析可执行文件真实路径: %w", err)
	}
	st, err := os.Stat(resolvedPath)
	if err != nil || !st.Mode().IsRegular() {
		return "", http.StatusBadRequest, errors.New("easytier-core.exe 路径不存在或不是常规文件")
	}
	if !strings.EqualFold(filepath.Base(resolvedPath), easyTierBinaryName) {
		return "", http.StatusForbidden, errors.New("安全拦截：符号链接目标必须为 easytier-core.exe")
	}

	resolvedDir := filepath.Dir(resolvedPath)
	if usingDefaultDirs && isUnsafeTempOrPublicDir(resolvedDir) {
		return "", http.StatusForbidden, errors.New("安全拦截：禁止从临时目录或公共可写目录拉起 easytier-core.exe")
	}
	if _, ok := allowedKeys[canonicalDirForCompare(resolvedDir)]; !ok {
		return "", http.StatusForbidden, errors.New("安全拦截：仅允许从受控安装目录白名单拉起 easytier-core.exe")
	}

	if runtime.GOOS == "windows" {
		if !isRegularFileInDirWithoutEscape(resolvedDir, easyTierPacketDLLName) {
			return "", http.StatusBadRequest, fmt.Errorf("easytier-core.exe 同目录缺少受控 %s，无法启动原 IP 透明直连服务，请使用完整绿色包或重新获取引擎", easyTierPacketDLLName)
		}
		if !isRegularFileInDirWithoutEscape(resolvedDir, easyTierWintunDLLName) {
			return "", http.StatusBadRequest, fmt.Errorf("easytier-core.exe 同目录缺少受控 %s，无法创建 TUN 虚拟网卡，请使用完整绿色包或重新获取引擎", easyTierWintunDLLName)
		}
		if !skipPE {
			if err := validateWindowsPEHeader(resolvedPath); err != nil {
				return "", http.StatusForbidden, fmt.Errorf("安全拦截：easytier-core.exe 二进制格式校验失败（%v）", err)
			}
		}
	}

	// Verify SHA-256 digest whenever a trusted digest is configured via server pin, build-time pin,
	// protected ProgramData pin, or co-located .sha256 manifest. Empty or malformed manifest files
	// are strictly rejected (fail-closed) rather than silently skipped.
	expectedSHA := ""
	switch {
	case pinnedSHA != "":
		expectedSHA = strings.ToLower(pinnedSHA)
	case strings.TrimSpace(TrustedEasyTierCoreSHA256) != "":
		expectedSHA = strings.ToLower(strings.TrimSpace(TrustedEasyTierCoreSHA256))
	default:
		if usingDefaultDirs {
			if progData := strings.TrimSpace(os.Getenv("PROGRAMDATA")); progData != "" {
				progPinPath := filepath.Join(progData, "Cairn", "easytier_trusted.sha256")
				if _, statErr := os.Lstat(progPinPath); statErr == nil {
					if !isTrustedAdminOrSystemFile(progPinPath) {
						return "", http.StatusForbidden, errors.New("安全拦截：easytier_trusted.sha256 权限或属主不受信任，已拒绝执行")
					}
					raw, rErr := os.ReadFile(progPinPath)
					if rErr != nil {
						return "", http.StatusForbidden, fmt.Errorf("安全拦截：读取 easytier_trusted.sha256 失败: %w", rErr)
					}
					parsed := parseSHA256Sidecar(string(raw))
					if parsed == "" {
						return "", http.StatusForbidden, errors.New("安全拦截：easytier_trusted.sha256 内容为空或格式非法")
					}
					expectedSHA = parsed
				}
			}
		}
		if expectedSHA == "" {
			sidecarPath := resolvedPath + ".sha256"
			if _, statErr := os.Lstat(sidecarPath); statErr == nil {
				if isWindowsReparsePoint(sidecarPath) {
					return "", http.StatusForbidden, errors.New("安全拦截：easytier-core.exe.sha256 不允许为符号链接")
				}
				raw, rErr := os.ReadFile(sidecarPath)
				if rErr != nil {
					return "", http.StatusForbidden, fmt.Errorf("安全拦截：读取 easytier-core.exe.sha256 失败: %w", rErr)
				}
				parsed := parseSHA256Sidecar(string(raw))
				if parsed == "" {
					return "", http.StatusForbidden, errors.New("安全拦截：easytier-core.exe.sha256 内容为空或格式非法")
				}
				expectedSHA = parsed
			}
		}
	}
	if expectedSHA != "" {
		if parseSHA256Sidecar(expectedSHA) == "" {
			return "", http.StatusForbidden, errors.New("安全拦截：受信任 SHA-256 配置格式非法")
		}
		actualSHA, hErr := computeFileSHA256Hex(resolvedPath)
		if hErr != nil {
			return "", http.StatusInternalServerError, fmt.Errorf("计算 easytier-core.exe SHA-256 失败: %w", hErr)
		}
		if subtle.ConstantTimeCompare([]byte(strings.ToLower(actualSHA)), []byte(expectedSHA)) != 1 {
			return "", http.StatusForbidden, errors.New("安全拦截：easytier-core.exe SHA-256 完整性校验不匹配，已拒绝提权执行")
		}
	}

	return resolvedPath, http.StatusOK, nil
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

	validatedBinPath, statusCode, valErr := s.resolveAndValidateTunBinary(req.BinPath)
	if valErr != nil {
		writeSvcJSON(w, statusCode, map[string]any{"ok": false, "error": valErr.Error()})
		return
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
	cmd, logBuf, err := startFn(ctx, validatedBinPath, args, extraEnv)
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
	var label string
	switch eventType {
	case roamingSvcPBTSuspend:
		label = "suspend"
	case roamingSvcPBTResumeSuspend:
		label = "resume_suspend"
	case roamingSvcPBTResumeAutomatic:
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

// dispatchPowerEvent handles SCM SERVICE_CONTROL_POWEREVENT with synchronous bounded WFP pre-lock
// on PBT_APMSUSPEND (default 800ms) so the OS cannot enter sleep before Fail-Closed rules are armed.
func dispatchPowerEvent(srv *RoamingServiceServer, eventType uint32, suspendTimeout time.Duration) {
	if srv == nil {
		return
	}
	srv.mu.RLock()
	fn := srv.powerEventFn
	srv.mu.RUnlock()
	if fn == nil {
		fn = srv.OnPowerEvent
	}
	if eventType == roamingSvcPBTSuspend {
		if suspendTimeout <= 0 {
			suspendTimeout = defaultSuspendPowerEventTimeout
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			fn(eventType)
		}()
		select {
		case <-done:
		case <-time.After(suspendTimeout):
		}
		return
	}
	go fn(eventType)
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
