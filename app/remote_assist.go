package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	RemoteAssistScheme             = "cairn-assist://"
	RemoteAssistVersionPrefix      = "v1."
	RemoteAssistStateIdle          = "idle"
	RemoteAssistStateConnecting    = "connecting"
	RemoteAssistStateConnected     = "connected"
	RemoteAssistStateError         = "error"
	DefaultRemoteAssistReadyWindow = 35 * time.Second
	DefaultRemoteAssistStepTimeout = 5 * time.Second
	DefaultRemoteAssistProbeTick   = 600 * time.Millisecond
)

// RemoteAssistPayload matches the router-side 1-line remote assist code schema:
// cairn-assist://v1.<base64url-no-pad(JSON)>
type RemoteAssistPayload struct {
	Version       int      `json:"v"`
	Type          string   `json:"type"`
	Scope         string   `json:"scope,omitempty"`
	NetworkName   string   `json:"network_name"`
	NetworkSecret string   `json:"network_secret"`
	Peers         []string `json:"peers"`
	RouterLANIP   string   `json:"router_lan_ip"`
	RouterPort    int      `json:"router_port"`
	RouterName    string   `json:"router_name,omitempty"`
	AssistToken   string   `json:"assist_token"`
	ExpiresAt     int64    `json:"expires_at"`
}

// RemoteAssistStatus is the white-box status snapshot returned to the WebUI panel.
// NetworkSecret is never exposed; AssistToken only lives in memory for the temporary
// local loopback open_url and is wiped immediately upon disconnect or expiry.
type RemoteAssistStatus struct {
	Active           bool     `json:"active"`
	State            string   `json:"state"`
	RouterName       string   `json:"router_name,omitempty"`
	RouterLANIP      string   `json:"router_lan_ip,omitempty"`
	RouterPort       int      `json:"router_port,omitempty"`
	LocalPort        int      `json:"local_port,omitempty"`
	OpenURL          string   `json:"open_url,omitempty"`
	ExpiresAt        int64    `json:"expires_at,omitempty"`
	RemainingSeconds int64    `json:"remaining_seconds"`
	Error            string   `json:"error,omitempty"`
	DiagLines        []string `json:"diag_lines,omitempty"`
}

var assistTokenQueryRe = regexp.MustCompile(`(?i)\b(assist[_-]?token|token)\s*([:=])\s*["']?([^\s"'&,;\}\]]+)["']?`)

// ParseRemoteAssistCode parses and validates a "cairn-assist://v1.<base64url-no-pad(JSON)>" code.
func ParseRemoteAssistCode(raw string, now time.Time) (*RemoteAssistPayload, error) {
	if now.IsZero() {
		now = time.Now()
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("远程协助码不能为空，请粘贴对方发来的 cairn-assist:// 协助码")
	}
	if len(trimmed) < len(RemoteAssistScheme) || !strings.EqualFold(trimmed[:len(RemoteAssistScheme)], RemoteAssistScheme) {
		return nil, fmt.Errorf("远程协助码格式错误：必须以 %s 开头", RemoteAssistScheme)
	}

	rest := trimmed[len(RemoteAssistScheme):]
	// Strip accidental whitespace or line breaks introduced when copying from chat apps.
	rest = strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, rest)

	if len(rest) <= len(RemoteAssistVersionPrefix) || !strings.EqualFold(rest[:len(RemoteAssistVersionPrefix)], RemoteAssistVersionPrefix) {
		return nil, fmt.Errorf("远程协助码版本前缀无效：必须以 %s%s 开头", RemoteAssistScheme, RemoteAssistVersionPrefix)
	}
	encoded := strings.TrimRight(rest[len(RemoteAssistVersionPrefix):], "=")
	if encoded == "" {
		return nil, fmt.Errorf("远程协助码内容为空，请让对方重新复制完整的协助码")
	}

	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("远程协助码解码失败，请确认已完整复制（未被截断或夹杂多余文字）")
	}

	var payload RemoteAssistPayload
	if err := json.Unmarshal(decoded, &payload); err != nil {
		return nil, fmt.Errorf("远程协助码 JSON 内容无效，请让对方重新生成")
	}

	payload.Type = strings.TrimSpace(payload.Type)
	payload.Scope = strings.TrimSpace(payload.Scope)
	payload.NetworkName = strings.TrimSpace(payload.NetworkName)
	payload.NetworkSecret = strings.TrimSpace(payload.NetworkSecret)
	payload.RouterLANIP = strings.TrimSpace(payload.RouterLANIP)
	payload.RouterName = strings.TrimSpace(payload.RouterName)
	payload.AssistToken = strings.TrimSpace(payload.AssistToken)

	cleanPeers := make([]string, 0, len(payload.Peers))
	for _, p := range payload.Peers {
		if cp := strings.TrimSpace(p); cp != "" {
			cleanPeers = append(cleanPeers, cp)
		}
	}
	payload.Peers = cleanPeers

	if payload.Version != 1 {
		return nil, fmt.Errorf("不支持的远程协助码版本（v=%d），请升级成蹊电脑助手后重试", payload.Version)
	}
	if payload.Type != "remote_assist" {
		return nil, fmt.Errorf("远程协助码类型无效（type=%s）", payload.Type)
	}
	if payload.NetworkName == "" {
		return nil, fmt.Errorf("远程协助码缺少临时通道名称（network_name）")
	}
	if payload.NetworkSecret == "" {
		return nil, fmt.Errorf("远程协助码缺少临时通道密钥（network_secret）")
	}
	if len(payload.Peers) == 0 {
		return nil, fmt.Errorf("远程协助码缺少中继节点地址（peers）")
	}
	if payload.RouterLANIP == "" {
		return nil, fmt.Errorf("远程协助码缺少对方路由器管理地址（router_lan_ip）")
	}
	if payload.AssistToken == "" {
		return nil, fmt.Errorf("远程协助码缺少临时免密凭证（assist_token）")
	}
	if payload.RouterPort <= 0 {
		payload.RouterPort = DefaultRouterPort
	} else if payload.RouterPort > 65535 {
		return nil, fmt.Errorf("远程协助码端口无效（router_port=%d）", payload.RouterPort)
	}
	if payload.RouterName == "" {
		payload.RouterName = "对方成蹊路由器"
	}
	if payload.ExpiresAt <= 0 || payload.ExpiresAt <= now.Unix() {
		return nil, fmt.Errorf("该远程协助码已过期，请让对方重新生成")
	}

	return &payload, nil
}

// buildRemoteAssistEasyTierArgs constructs strictly isolated, zero-TUN, single-port-forward
// arguments for the temporary remote-assist easytier-core.exe process:
//   - Mandatory --no-tun (never creates virtual NIC or routes peer LAN subnets)
//   - Dedicated --rpc-portal 127.0.0.1:<rpcPort> (zero conflict with user's own roaming EasyTier)
//   - Single --port-forward tcp://127.0.0.1:<localPort>/<router_lan_ip>:<router_port>
//   - P2P UDP listeners (-l udp://0.0.0.0:0 -l udp://[::]:0) + peer relays (-p ...)
//   - NetworkSecret is NEVER placed in CLI arguments (passed strictly via ET_NETWORK_SECRET env).
func buildRemoteAssistEasyTierArgs(payload RemoteAssistPayload, localPort int, rpcPort int) []string {
	routerPort := payload.RouterPort
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}
	args := []string{
		"--no-tun",
		"-l", easyTierP2PListenerIPv4,
		"-l", easyTierP2PListenerIPv6,
		"-d",
		"--network-name", strings.TrimSpace(payload.NetworkName),
		"--rpc-portal", fmt.Sprintf("127.0.0.1:%d", rpcPort),
	}
	for _, p := range payload.Peers {
		if t := strings.TrimSpace(p); t != "" {
			args = append(args, "-p", t)
		}
	}
	forwardSpec := fmt.Sprintf("tcp://127.0.0.1:%d/%s:%d", localPort, strings.TrimSpace(payload.RouterLANIP), routerPort)
	args = append(args, "--port-forward", forwardSpec)
	return args
}

func buildRemoteAssistRedeemURL(localPort int, assistToken string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/api/remote-assist/redeem?token=%s", localPort, url.QueryEscape(strings.TrimSpace(assistToken)))
}

func extractSanitizedRemoteAssistDiagLines(raw string, networkSecret string, assistToken string, maxLines int) []string {
	if maxLines <= 0 {
		maxLines = 4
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
		return nil
	}
	if len(nonEmpty) > maxLines {
		nonEmpty = nonEmpty[len(nonEmpty)-maxLines:]
	}

	sec := strings.TrimSpace(networkSecret)
	tok := strings.TrimSpace(assistToken)
	out := make([]string, 0, len(nonEmpty))
	for _, line := range nonEmpty {
		s := line
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "***")
		}
		if tok != "" {
			s = strings.ReplaceAll(s, tok, "***")
		}
		s = secretKeyValueRe.ReplaceAllString(s, "${1}${2}***")
		s = secretCLIFlagRe.ReplaceAllString(s, "${1} ***")
		s = assistTokenQueryRe.ReplaceAllString(s, "${1}${2}***")
		if len(s) > 220 {
			s = s[:220] + "..."
		}
		out = append(out, s)
	}
	return out
}

// RemoteAssistManager manages an ephemeral, strictly isolated EasyTier --no-tun single-port-forward
// session for helping another user configure their Cairn router.
// It never touches the helper's own Config, PairingCache, or RoamingTunnelManager.
type RemoteAssistManager struct {
	mu sync.RWMutex

	state         string
	routerName    string
	routerLANIP   string
	routerPort    int
	localPort     int
	rpcPort       int
	openURL       string
	expiresAt     int64
	lastError     string
	diagLines     []string
	networkSecret string // in-memory only, never persisted, cleared on disconnect/expiry
	assistToken   string // in-memory only, never persisted, cleared on disconnect/expiry

	sessionID uint64
	cmd       *exec.Cmd
	logBuf    *limitedBuffer
	cancel    context.CancelFunc
	done      chan struct{}

	// Testable hooks (default to production implementations)
	onStateChanged  func()
	nowFn           func() time.Time
	findBinaryFn    func() string
	pickPortFn      func() (int, error)
	startProcessFn  func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error)
	probeSessionFn  func(ctx context.Context, localPort int) bool
	openBrowserFn   func(targetURL string)
	readyWindow     time.Duration
	stepTimeout     time.Duration
	probeInterval   time.Duration
}

func NewRemoteAssistManager() *RemoteAssistManager {
	return &RemoteAssistManager{
		state:          RemoteAssistStateIdle,
		nowFn:          time.Now,
		findBinaryFn:   FindEasyTierCoreBinary,
		pickPortFn:     pickFreeLoopbackPort,
		startProcessFn: defaultStartEasyTierProcess,
		probeSessionFn: defaultProbeRemoteAssistSession,
		openBrowserFn:  OpenURLInBrowser,
		readyWindow:    DefaultRemoteAssistReadyWindow,
		stepTimeout:    DefaultRemoteAssistStepTimeout,
		probeInterval:  DefaultRemoteAssistProbeTick,
	}
}

func defaultProbeRemoteAssistSession(ctx context.Context, localPort int) bool {
	if localPort <= 0 {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/session", localPort), nil)
	if err != nil {
		return false
	}
	client := &http.Client{
		Timeout: DefaultRemoteAssistStepTimeout,
		Transport: &http.Transport{
			Proxy: nil, // Never route loopback through system proxy
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func (m *RemoteAssistManager) SetOnStateChanged(fn func()) {
	m.mu.Lock()
	m.onStateChanged = fn
	m.mu.Unlock()
}

func (m *RemoteAssistManager) notifyStateChanged() {
	m.mu.RLock()
	fn := m.onStateChanged
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (m *RemoteAssistManager) now() time.Time {
	m.mu.RLock()
	fn := m.nowFn
	m.mu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// Status returns a sanitized white-box snapshot of the current remote assist session.
func (m *RemoteAssistManager) Status() RemoteAssistStatus {
	nowUnix := m.now().Unix()

	m.mu.RLock()
	defer m.mu.RUnlock()

	var rem int64
	if m.expiresAt > nowUnix && (m.state == RemoteAssistStateConnecting || m.state == RemoteAssistStateConnected) {
		rem = m.expiresAt - nowUnix
	}

	var diag []string
	if m.logBuf != nil && (m.state == RemoteAssistStateConnecting || m.state == RemoteAssistStateConnected) {
		diag = extractSanitizedRemoteAssistDiagLines(m.logBuf.String(), m.networkSecret, m.assistToken, 4)
	} else if len(m.diagLines) > 0 {
		diag = make([]string, len(m.diagLines))
		copy(diag, m.diagLines)
	}

	return RemoteAssistStatus{
		Active:           m.state == RemoteAssistStateConnecting || m.state == RemoteAssistStateConnected,
		State:            m.state,
		RouterName:       m.routerName,
		RouterLANIP:      m.routerLANIP,
		RouterPort:       m.routerPort,
		LocalPort:        m.localPort,
		OpenURL:          m.openURL,
		ExpiresAt:        m.expiresAt,
		RemainingSeconds: rem,
		Error:            m.lastError,
		DiagLines:        diag,
	}
}

// Connect parses the assist code, starts an isolated temporary EasyTier --no-tun process
// with single-port forwarding, and asynchronously waits for /api/session HTTP 200 before
// automatically opening the passwordless redeem URL in the default browser.
func (m *RemoteAssistManager) Connect(rawCode string) (RemoteAssistStatus, error) {
	now := m.now()
	payload, err := ParseRemoteAssistCode(rawCode, now)
	if err != nil {
		return m.Status(), err
	}

	m.mu.RLock()
	findBin := m.findBinaryFn
	pickPort := m.pickPortFn
	startProc := m.startProcessFn
	probeFn := m.probeSessionFn
	openBrowser := m.openBrowserFn
	readyWindow := m.readyWindow
	stepTimeout := m.stepTimeout
	probeInterval := m.probeInterval
	m.mu.RUnlock()

	if findBin == nil {
		findBin = FindEasyTierCoreBinary
	}
	if pickPort == nil {
		pickPort = pickFreeLoopbackPort
	}
	if startProc == nil {
		startProc = defaultStartEasyTierProcess
	}
	if probeFn == nil {
		probeFn = defaultProbeRemoteAssistSession
	}
	if readyWindow <= 0 {
		readyWindow = DefaultRemoteAssistReadyWindow
	}
	if stepTimeout <= 0 {
		stepTimeout = DefaultRemoteAssistStepTimeout
	}
	if probeInterval <= 0 {
		probeInterval = DefaultRemoteAssistProbeTick
	}

	binPath := strings.TrimSpace(findBin())
	if binPath == "" {
		return m.Status(), fmt.Errorf("%s", MissingEasyTierBundleMessage)
	}

	// Cleanly tear down any existing assist session before starting a new one.
	m.Disconnect()

	localPort, err := pickPort()
	if err != nil {
		return m.Status(), fmt.Errorf("分配本机临时转发端口失败: %v", err)
	}
	rpcPort, err := pickPort()
	if err != nil {
		return m.Status(), fmt.Errorf("分配本机临时 RPC 端口失败: %v", err)
	}
	// Guarantee distinct ports even in deterministic test hooks.
	if rpcPort == localPort {
		if p2, err2 := pickPort(); err2 == nil && p2 != localPort {
			rpcPort = p2
		}
	}

	args := buildRemoteAssistEasyTierArgs(*payload, localPort, rpcPort)
	extraEnv := []string{"ET_NETWORK_SECRET=" + payload.NetworkSecret}

	ctx, cancel := context.WithCancel(context.Background())
	cmd, logBuf, startErr := startProc(ctx, binPath, args, extraEnv)
	if startErr != nil {
		cancel()
		errMsg := fmt.Sprintf("启动临时远程协助通道失败: %v", startErr)
		m.mu.Lock()
		m.state = RemoteAssistStateError
		m.lastError = errMsg
		m.diagLines = extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.AssistToken, 4)
		m.mu.Unlock()
		m.notifyStateChanged()
		return m.Status(), fmt.Errorf("%s", errMsg)
	}

	done := make(chan struct{})
	m.mu.Lock()
	m.sessionID++
	sid := m.sessionID
	m.state = RemoteAssistStateConnecting
	m.routerName = payload.RouterName
	m.routerLANIP = payload.RouterLANIP
	m.routerPort = payload.RouterPort
	m.localPort = localPort
	m.rpcPort = rpcPort
	m.openURL = ""
	m.expiresAt = payload.ExpiresAt
	m.lastError = ""
	m.diagLines = nil
	m.networkSecret = payload.NetworkSecret
	m.assistToken = payload.AssistToken
	m.cmd = cmd
	m.logBuf = logBuf
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()
	m.notifyStateChanged()

	go m.runSession(ctx, sid, *payload, localPort, cmd, logBuf, probeFn, openBrowser, readyWindow, stepTimeout, probeInterval, done)

	return m.Status(), nil
}

func (m *RemoteAssistManager) runSession(
	ctx context.Context,
	sid uint64,
	payload RemoteAssistPayload,
	localPort int,
	cmd *exec.Cmd,
	logBuf *limitedBuffer,
	probeFn func(ctx context.Context, localPort int) bool,
	openBrowser func(targetURL string),
	readyWindow time.Duration,
	stepTimeout time.Duration,
	probeInterval time.Duration,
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

	killAndWait := func() {
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		select {
		case <-exitCh:
		case <-time.After(1500 * time.Millisecond):
		}
	}

	ttl := time.Until(time.Unix(payload.ExpiresAt, 0))
	if ttl < 0 {
		ttl = 0
	}
	expireTimer := time.NewTimer(ttl)
	defer expireTimer.Stop()

	readyTimer := time.NewTimer(readyWindow)
	defer readyTimer.Stop()

	probeTicker := time.NewTicker(probeInterval)
	defer probeTicker.Stop()

	connected := false
	tryProbe := func() bool {
		pCtx, pCancel := context.WithTimeout(ctx, stepTimeout)
		ok := probeFn(pCtx, localPort)
		pCancel()
		if !ok {
			return false
		}
		openURL := buildRemoteAssistRedeemURL(localPort, payload.AssistToken)
		shouldOpen := false
		m.mu.Lock()
		if m.sessionID == sid && m.state == RemoteAssistStateConnecting {
			m.state = RemoteAssistStateConnected
			m.openURL = openURL
			m.lastError = ""
			shouldOpen = true
		}
		m.mu.Unlock()
		if shouldOpen {
			connected = true
			readyTimer.Stop()
			probeTicker.Stop()
			m.notifyStateChanged()
			if openBrowser != nil {
				go openBrowser(openURL)
			}
		}
		return shouldOpen
	}

	// Fast initial probe after a short settle delay.
	for {
		select {
		case <-ctx.Done():
			killAndWait()
			return

		case <-expireTimer.C:
			killAndWait()
			changed := false
			m.mu.Lock()
			if m.sessionID == sid {
				m.clearSessionLocked(RemoteAssistStateIdle, "远程协助会话已到期，临时通道已自动销毁", nil)
				changed = true
			}
			m.mu.Unlock()
			if changed {
				m.notifyStateChanged()
			}
			return

		case exitErr := <-exitCh:
			diag := extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.AssistToken, 4)
			errMsg := "临时远程协助通道已断开"
			if exitErr != nil && ctx.Err() == nil {
				errMsg = fmt.Sprintf("临时远程协助通道异常退出: %v", exitErr)
			}
			changed := false
			m.mu.Lock()
			if m.sessionID == sid {
				m.clearSessionLocked(RemoteAssistStateError, errMsg, diag)
				changed = true
			}
			m.mu.Unlock()
			if changed {
				m.notifyStateChanged()
			}
			return

		case <-readyTimer.C:
			if connected {
				continue
			}
			diag := extractSanitizedRemoteAssistDiagLines(logBuf.String(), payload.NetworkSecret, payload.AssistToken, 4)
			killAndWait()
			changed := false
			m.mu.Lock()
			if m.sessionID == sid {
				m.clearSessionLocked(RemoteAssistStateError, "连接对方路由器超时（35 秒未就绪），请确认对方路由器在线且未关闭远程协助", diag)
				changed = true
			}
			m.mu.Unlock()
			if changed {
				m.notifyStateChanged()
			}
			return

		case <-probeTicker.C:
			if !connected {
				tryProbe()
			}
		}
	}
}

func (m *RemoteAssistManager) clearSessionLocked(nextState string, errMsg string, diag []string) {
	m.state = nextState
	m.routerName = ""
	m.routerLANIP = ""
	m.routerPort = 0
	m.localPort = 0
	m.rpcPort = 0
	m.openURL = ""
	m.expiresAt = 0
	m.lastError = errMsg
	m.diagLines = diag
	m.networkSecret = ""
	m.assistToken = ""
	m.cmd = nil
	m.logBuf = nil
	m.cancel = nil
	m.done = nil
}

// Disconnect immediately terminates the temporary easytier-core.exe process and wipes
// all in-memory credentials and status.
func (m *RemoteAssistManager) Disconnect() RemoteAssistStatus {
	m.mu.Lock()
	prevState := m.state
	m.sessionID++
	cancel := m.cancel
	done := m.done
	cmd := m.cmd
	m.clearSessionLocked(RemoteAssistStateIdle, "", nil)
	m.mu.Unlock()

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
	if prevState != RemoteAssistStateIdle {
		m.notifyStateChanged()
	}
	return m.Status()
}

// Stop is called during application graceful shutdown to guarantee no orphan
// temporary easytier-core.exe process remains.
func (m *RemoteAssistManager) Stop() {
	m.Disconnect()
}
