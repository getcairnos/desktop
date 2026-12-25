package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"
)

const (
	vpsWizardStateIdle    = "idle"
	vpsWizardStateRunning = "running"
	vpsWizardStateDone    = "done"
	vpsWizardStateError   = "error"

	vpsWizardTotalSteps   = 4
	vpsWizardMaxLogs      = 40
	vpsDefaultSSHPort     = 22
	vpsDefaultSSHUser     = "root"
	vpsDefaultAuthType    = "password"
	vpsDefaultMode        = "tunnel"
	vpsDefaultTunnelPort         = 11010
	vpsTunnelLoopbackPort        = 15889
	vpsTunnelDefaultDHCPExitIP   = "10.144.144.1"
	vpsTunnelPinnedSlotID         = "slot_pin_native_remote_lan_egress_socks5"
	vpsTunnelSlotPollMaxAttempts  = 24
	vpsTunnelSlotPollInterval     = 1500 * time.Millisecond
	vpsExitProfilePollMaxAttempts = 6
	vpsDefaultCredFile    = "/etc/cairn-egress/import-uri.txt"
	vpsSetupScriptCOSURL  = "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/setup.sh"
	vpsSetupScriptGHURL   = "https://raw.githubusercontent.com/getcairnos/apps/main/scripts/setup.sh"
	vpsRemoteScriptPath   = "/tmp/cairn-setup.sh"
)

var (
	vpsUsernameRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	vpsDomainLabelRe = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	vpsASCIIFlagRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,47}$`)
	vpsCredPathRe    = regexp.MustCompile(`^/etc/cairn-[a-z0-9-]+/[A-Za-z0-9][A-Za-z0-9._-]*$`)
	vpsDiagCodeRe    = regexp.MustCompile(`CRNV-[A-Za-z0-9-]+`)

	vpsRedactTransitURIRe = regexp.MustCompile(`(?i)cairntransit://[^\s"'<>]+`)
	vpsRedactProxyAuthRe  = regexp.MustCompile(`(?i)\b(https?|socks5h?|socks4a?)://[^\s"'<>/]+@`)
	vpsRedactPEMKeyRe     = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	vpsRedactBearerRe     = regexp.MustCompile(`(?i)\b(Bearer\s+)[^\s,;}"']+`)
	vpsRedactJSONSecretRe = regexp.MustCompile(`(?i)("(?:password|passwd|secret|token|authorization|private_key)"\s*:\s*")[^"]*(")`)
	vpsRedactQuotedKVRe   = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|authorization|private_key)\b(\s*[:=]\s*)(?:"[^"]*"|'[^']*')`)
	vpsRedactKVSecretRe   = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|authorization|private_key)\b(\s*[:=]\s*)([^\s,;}"']+)`)
)

// OnboardVPSStartRequest is the JSON payload for POST /api/onboard/vps/start.
// Password and PrivateKey are handled strictly in memory, never persisted or logged.
type OnboardVPSStartRequest struct {
	Host           string `json:"host"`
	Port           int    `json:"port,omitempty"`
	Username       string `json:"username,omitempty"`
	AuthType       string `json:"auth_type,omitempty"` // "password" | "key"
	Password       string `json:"password,omitempty"`
	PrivateKey     string `json:"private_key,omitempty"`
	Mode           string `json:"mode,omitempty"` // "egress" | "tunnel"
	SlotLabel      string `json:"slot_label,omitempty"`
	BindThisDevice *bool  `json:"bind_this_device,omitempty"`
	ForceReinstall bool   `json:"force_reinstall,omitempty"`
}

// OnboardVPSCheckSummary holds the redacted host preflight summary from Step 1.
type OnboardVPSCheckSummary struct {
	PublicIP    string `json:"public_ip,omitempty"`
	Country     string `json:"country,omitempty"`
	City        string `json:"city,omitempty"`
	ASN         string `json:"asn,omitempty"`
	Org         string `json:"org,omitempty"`
	Virt        string `json:"virt,omitempty"`
	OS          string `json:"os,omitempty"`
	Arch        string `json:"arch,omitempty"`
	RAMTotalMB  float64 `json:"ram_total_mb,omitempty"`
	RAMAvailMB  float64 `json:"ram_avail_mb,omitempty"`
	DiskFreeGB  float64 `json:"disk_free_gb,omitempty"`
	Port443Free bool   `json:"port_443_free"`
	OpenAIOK    bool   `json:"openai_ok"`
	AnthropicOK bool   `json:"anthropic_ok"`
	XAIOK       bool   `json:"xai_ok"`
}

// OnboardVPSResult holds the strictly redacted completion summary.
type OnboardVPSResult struct {
	SlotID           string `json:"slot_id,omitempty"`
	SlotLabel        string `json:"slot_label,omitempty"`
	ExitIP           string `json:"exit_ip,omitempty"`
	CountryName      string `json:"country_name,omitempty"`
	City             string `json:"city,omitempty"`
	IANATimezone     string `json:"iana_timezone,omitempty"`
	BoundDeviceIP    string `json:"bound_device_ip,omitempty"`
	ExitProfileReady bool   `json:"exit_profile_ready"`
	FixedResidential bool   `json:"fixed_residential"`
	DiagCode         string `json:"diag_code,omitempty"`
}

// OnboardVPSStatus is returned by GET /api/onboard/vps/status.
type OnboardVPSStatus struct {
	OK           bool                    `json:"ok"`
	State        string                  `json:"state"`
	Step         int                     `json:"step"`
	TotalSteps   int                     `json:"total_steps"`
	StepTitle    string                  `json:"step_title"`
	ProgressPct  int                     `json:"progress_pct"`
	Message      string                  `json:"message"`
	Logs         []string                `json:"logs"`
	CheckSummary *OnboardVPSCheckSummary `json:"check_summary,omitempty"`
	DiagCode     string                  `json:"diag_code,omitempty"`
	Result       *OnboardVPSResult       `json:"result,omitempty"`
	ErrorCode    string                  `json:"error_code,omitempty"`
	ErrorDetail  string                  `json:"error_detail,omitempty"`
	UpdatedAt    string                  `json:"updated_at,omitempty"`
}

const (
	vpsSSHKeepaliveInterval = 15 * time.Second
	vpsSSHCloseGraceTimeout = 2 * time.Second
	vpsSSHMaxStreamLineLen  = 4096
)

type vpsSSHRunner interface {
	Run(ctx context.Context, cmd string) (stdout string, stderr string, err error)
	Close() error
}

type vpsStreamingSSHRunner interface {
	RunStreaming(ctx context.Context, cmd string, onLine func(line string)) (stdout string, stderr string, err error)
}

// vpsInteractiveSession represents a live interactive SSH command session with stdin write support
// and bounded-time teardown.
type vpsInteractiveSession interface {
	WriteStdin(p []byte) (int, error)
	CloseStdin() error
	Wait() error
	Close() error
}

// vpsAuthSSHRunner extends vpsSSHRunner with interactive session execution and SSH TCP forwarding
// (used exclusively for 127.0.0.1:<port> loopback OAuth callback forwarding).
type vpsAuthSSHRunner interface {
	vpsSSHRunner
	StartInteractive(ctx context.Context, cmd string, usePTY bool, onLine func(line string)) (vpsInteractiveSession, error)
	DialTCP(network, addr string) (net.Conn, error)
}

func runVPSSSHStreaming(ctx context.Context, runner vpsSSHRunner, cmd string, onLine func(line string)) (string, string, error) {
	if sr, ok := runner.(vpsStreamingSSHRunner); ok {
		return sr.RunStreaming(ctx, cmd, onLine)
	}
	stdout, stderr, err := runner.Run(ctx, cmd)
	if onLine != nil {
		for _, line := range strings.Split(stdout+"\n"+stderr, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				onLine(trimmed)
			}
		}
	}
	return stdout, stderr, err
}

type realVPSSSHRunner struct {
	client            *ssh.Client
	rawConn           net.Conn
	closeOnce         sync.Once
	stopKA            chan struct{}
	kaDone            chan struct{}
	keepaliveInterval time.Duration
	closeGraceTimeout time.Duration
}

func newRealVPSSSHRunner(client *ssh.Client, rawConn net.Conn) *realVPSSSHRunner {
	r := &realVPSSSHRunner{
		client:            client,
		rawConn:           rawConn,
		stopKA:            make(chan struct{}),
		kaDone:            make(chan struct{}),
		keepaliveInterval: vpsSSHKeepaliveInterval,
		closeGraceTimeout: vpsSSHCloseGraceTimeout,
	}
	go r.keepaliveLoop()
	return r
}

func (r *realVPSSSHRunner) keepaliveLoop() {
	defer close(r.kaDone)
	if r == nil || r.client == nil {
		return
	}
	interval := r.keepaliveInterval
	if interval <= 0 {
		interval = vpsSSHKeepaliveInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopKA:
			return
		case <-ticker.C:
			kaErrCh := make(chan error, 1)
			go func() {
				_, _, err := r.client.SendRequest("keepalive@openssh.com", true, nil)
				kaErrCh <- err
			}()
			select {
			case <-r.stopKA:
				return
			case err := <-kaErrCh:
				if err != nil {
					return
				}
			case <-time.After(interval):
				// Half-open TCP detected: force-close underlying socket so blocked sessions unblock.
				_ = r.Close()
				return
			}
		}
	}
}

func (r *realVPSSSHRunner) forceCloseConn() error {
	if r.rawConn != nil {
		_ = r.rawConn.SetDeadline(time.Now())
		_ = r.rawConn.Close()
	}
	if r.client != nil {
		return r.client.Close()
	}
	return nil
}

func (r *realVPSSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	return r.RunStreaming(ctx, cmd, nil)
}

func (r *realVPSSSHRunner) RunStreaming(ctx context.Context, cmd string, onLine func(line string)) (string, string, error) {
	if r == nil || r.client == nil {
		return "", "", errors.New("SSH 连接尚未建立")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}

	type newSessResult struct {
		sess *ssh.Session
		err  error
	}
	sessCh := make(chan newSessResult, 1)
	go func() {
		s, err := r.client.NewSession()
		sessCh <- newSessResult{sess: s, err: err}
	}()

	var sess *ssh.Session
	select {
	case <-ctx.Done():
		_ = r.Close()
		go func() {
			if res := <-sessCh; res.sess != nil {
				_ = res.sess.Close()
			}
		}()
		return "", "", ctx.Err()
	case res := <-sessCh:
		if res.err != nil {
			return "", "", res.err
		}
		sess = res.sess
	}

	stdoutBuf := &vpsLimitedBuffer{max: 256 * 1024}
	stderrBuf := &vpsLimitedBuffer{max: 128 * 1024}

	var stdoutStream, stderrStream *vpsLineStreamWriter
	if onLine != nil {
		var lineMu sync.Mutex
		stdoutStream = newVPSLineStreamWriter(stdoutBuf, onLine, &lineMu)
		stderrStream = newVPSLineStreamWriter(stderrBuf, onLine, &lineMu)
		sess.Stdout = stdoutStream
		sess.Stderr = stderrStream
	} else {
		sess.Stdout = stdoutBuf
		sess.Stderr = stderrBuf
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(cmd)
	}()

	grace := r.closeGraceTimeout
	if grace <= 0 {
		grace = vpsSSHCloseGraceTimeout
	}

	select {
	case <-ctx.Done():
		cleanupDone := make(chan struct{})
		go func() {
			defer close(cleanupDone)
			_ = sess.Signal(ssh.SIGKILL)
			_ = sess.Close()
		}()
		select {
		case <-cleanupDone:
		case <-time.After(grace):
			_ = r.Close()
			select {
			case <-cleanupDone:
			case <-time.After(200 * time.Millisecond):
			}
		}
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
			_ = r.Close()
		}
		if stdoutStream != nil {
			stdoutStream.Stop()
		}
		if stderrStream != nil {
			stderrStream.Stop()
		}
		return stdoutBuf.String(), stderrBuf.String(), ctx.Err()
	case runErr := <-done:
		_ = sess.Close()
		if stdoutStream != nil {
			stdoutStream.Flush()
		}
		if stderrStream != nil {
			stderrStream.Flush()
		}
		return stdoutBuf.String(), stderrBuf.String(), runErr
	}
}

func (r *realVPSSSHRunner) DialTCP(network, addr string) (net.Conn, error) {
	if r == nil || r.client == nil {
		return nil, errors.New("SSH 连接尚未建立")
	}
	return r.client.Dial(network, addr)
}

type realVPSInteractiveSession struct {
	runner       *realVPSSSHRunner
	ctx          context.Context
	sess         *ssh.Session
	stdinMu      sync.Mutex
	stdin        io.WriteCloser
	stdoutStream *vpsLineStreamWriter
	stderrStream *vpsLineStreamWriter
	waitDone     chan error
	closeOnce    sync.Once
}

func (s *realVPSInteractiveSession) WriteStdin(p []byte) (int, error) {
	if s == nil {
		return 0, errors.New("交互会话未初始化")
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return 0, errors.New("交互会话标准输入已关闭")
	}
	return s.stdin.Write(p)
}

func (s *realVPSInteractiveSession) CloseStdin() error {
	if s == nil {
		return nil
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if s.stdin == nil {
		return nil
	}
	err := s.stdin.Close()
	s.stdin = nil
	return err
}

func (s *realVPSInteractiveSession) Close() error {
	if s == nil {
		return nil
	}
	var closeErr error
	s.closeOnce.Do(func() {
		_ = s.CloseStdin()
		if s.stdoutStream != nil {
			s.stdoutStream.Stop()
		}
		if s.stderrStream != nil {
			s.stderrStream.Stop()
		}
		if s.sess != nil {
			_ = s.sess.Signal(ssh.SIGTERM)
			time.Sleep(50 * time.Millisecond)
			_ = s.sess.Signal(ssh.SIGKILL)
			closeErr = s.sess.Close()
		}
	})
	return closeErr
}

func (s *realVPSInteractiveSession) Wait() error {
	if s == nil {
		return errors.New("交互会话未初始化")
	}
	grace := vpsSSHCloseGraceTimeout
	if s.runner != nil && s.runner.closeGraceTimeout > 0 {
		grace = s.runner.closeGraceTimeout
	}
	select {
	case <-s.ctx.Done():
		cleanupDone := make(chan struct{})
		go func() {
			defer close(cleanupDone)
			_ = s.Close()
		}()
		select {
		case <-cleanupDone:
		case <-time.After(grace):
			if s.runner != nil {
				_ = s.runner.Close()
			}
			select {
			case <-cleanupDone:
			case <-time.After(200 * time.Millisecond):
			}
		}
		select {
		case <-s.waitDone:
		case <-time.After(200 * time.Millisecond):
			if s.runner != nil {
				_ = s.runner.Close()
			}
		}
		return s.ctx.Err()
	case err := <-s.waitDone:
		_ = s.CloseStdin()
		if s.stdoutStream != nil {
			s.stdoutStream.Flush()
		}
		if s.stderrStream != nil {
			s.stderrStream.Flush()
		}
		if s.sess != nil {
			_ = s.sess.Close()
		}
		return err
	}
}

func (r *realVPSSSHRunner) StartInteractive(ctx context.Context, cmd string, usePTY bool, onLine func(line string)) (vpsInteractiveSession, error) {
	if r == nil || r.client == nil {
		return nil, errors.New("SSH 连接尚未建立")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	type newSessResult struct {
		sess *ssh.Session
		err  error
	}
	sessCh := make(chan newSessResult, 1)
	go func() {
		s, err := r.client.NewSession()
		sessCh <- newSessResult{sess: s, err: err}
	}()

	var sess *ssh.Session
	select {
	case <-ctx.Done():
		_ = r.Close()
		go func() {
			if res := <-sessCh; res.sess != nil {
				_ = res.sess.Close()
			}
		}()
		return nil, ctx.Err()
	case res := <-sessCh:
		if res.err != nil {
			return nil, res.err
		}
		sess = res.sess
	}

	if usePTY {
		modes := ssh.TerminalModes{
			ssh.ECHO:          0,
			ssh.TTY_OP_ISPEED: 14400,
			ssh.TTY_OP_OSPEED: 14400,
		}
		if err := sess.RequestPty("xterm", 40, 120, modes); err != nil {
			_ = sess.Close()
			return nil, fmt.Errorf("申请交互终端 PTY 失败: %w", err)
		}
	}

	stdinPipe, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, fmt.Errorf("创建 SSH 标准输入管道失败: %w", err)
	}

	stdoutBuf := &vpsLimitedBuffer{max: 256 * 1024}
	stderrBuf := &vpsLimitedBuffer{max: 128 * 1024}
	var stdoutStream, stderrStream *vpsLineStreamWriter
	if onLine != nil {
		var lineMu sync.Mutex
		stdoutStream = newVPSLineStreamWriter(stdoutBuf, onLine, &lineMu)
		stderrStream = newVPSLineStreamWriter(stderrBuf, onLine, &lineMu)
		sess.Stdout = stdoutStream
		sess.Stderr = stderrStream
	} else {
		sess.Stdout = stdoutBuf
		sess.Stderr = stderrBuf
	}

	if err := sess.Start(cmd); err != nil {
		_ = stdinPipe.Close()
		_ = sess.Close()
		return nil, err
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- sess.Wait()
	}()

	return &realVPSInteractiveSession{
		runner:       r,
		ctx:          ctx,
		sess:         sess,
		stdin:        stdinPipe,
		stdoutStream: stdoutStream,
		stderrStream: stderrStream,
		waitDone:     waitDone,
	}, nil
}

func (r *realVPSSSHRunner) Close() error {
	if r == nil {
		return nil
	}
	var closeErr error
	r.closeOnce.Do(func() {
		if r.stopKA != nil {
			close(r.stopKA)
		}
		closeErr = r.forceCloseConn()
	})
	return closeErr
}

type vpsLineStreamWriter struct {
	buf     *vpsLimitedBuffer
	onLine  func(string)
	lineMu  *sync.Mutex
	mu      sync.Mutex
	closed  bool
	pending bytes.Buffer
	maxLine int
}

func newVPSLineStreamWriter(buf *vpsLimitedBuffer, onLine func(string), lineMu *sync.Mutex) *vpsLineStreamWriter {
	return &vpsLineStreamWriter{
		buf:     buf,
		onLine:  onLine,
		lineMu:  lineMu,
		maxLine: vpsSSHMaxStreamLineLen,
	}
}

func (w *vpsLineStreamWriter) Stop() {
	if w == nil {
		return
	}
	if w.lineMu != nil {
		w.lineMu.Lock()
		defer w.lineMu.Unlock()
	}
	w.mu.Lock()
	w.closed = true
	w.pending.Reset()
	w.mu.Unlock()
}

func (w *vpsLineStreamWriter) emit(line string) {
	trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
	if trimmed == "" || w.onLine == nil {
		return
	}
	if w.lineMu != nil {
		w.lineMu.Lock()
		defer w.lineMu.Unlock()
	}
	w.mu.Lock()
	stopped := w.closed
	w.mu.Unlock()
	if stopped {
		return
	}
	w.onLine(trimmed)
}

func (w *vpsLineStreamWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if w.onLine == nil {
		return n, err
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return n, err
	}
	rem := p
	var ready []string
	for len(rem) > 0 {
		idx := bytes.IndexByte(rem, '\n')
		if idx < 0 {
			if w.pending.Len() < w.maxLine {
				take := w.maxLine - w.pending.Len()
				if len(rem) < take {
					take = len(rem)
				}
				_, _ = w.pending.Write(rem[:take])
			}
			break
		}
		chunk := rem[:idx]
		if w.pending.Len() < w.maxLine {
			take := w.maxLine - w.pending.Len()
			if len(chunk) < take {
				take = len(chunk)
			}
			_, _ = w.pending.Write(chunk[:take])
		}
		ready = append(ready, w.pending.String())
		w.pending.Reset()
		rem = rem[idx+1:]
	}
	w.mu.Unlock()
	for _, line := range ready {
		w.emit(line)
	}
	return n, err
}

func (w *vpsLineStreamWriter) Flush() {
	if w == nil || w.onLine == nil {
		return
	}
	w.mu.Lock()
	leftover := w.pending.String()
	w.pending.Reset()
	w.mu.Unlock()
	if leftover != "" {
		w.emit(leftover)
	}
}

type vpsLimitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (lb *vpsLimitedBuffer) Write(p []byte) (int, error) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	if lb.buf.Len() >= lb.max {
		return len(p), nil
	}
	remain := lb.max - lb.buf.Len()
	if len(p) > remain {
		_, _ = lb.buf.Write(p[:remain])
		return len(p), nil
	}
	return lb.buf.Write(p)
}

func (lb *vpsLimitedBuffer) String() string {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	return lb.buf.String()
}

type vpsRouterConnInfo struct {
	BaseURL  string
	McpURL   string
	Token    string
	RouterIP string
}

type onboardVPSWizardDeps struct {
	dialSSH           func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error)
	getRouterConn     func() (vpsRouterConnInfo, error)
	detectLocalLANIP  func(routerIP string) string
	fetchExitProfile  func(ctx context.Context, baseURL, token string) ExitProfileFetchResult
	httpClient        *http.Client
	sshDialTimeout    time.Duration
	step1Timeout      time.Duration
	step2Timeout      time.Duration
	step3Timeout              time.Duration
	exitProfileRetry          time.Duration
	exitProfileMaxAttempts    int
	tunnelSlotPollInterval    time.Duration
	tunnelSlotPollMaxAttempts int
	nowFn                     func() time.Time
}

// OnboardVPSWizardEngine orchestrates the deterministic 4-step native VPS onboarding flow.
type OnboardVPSWizardEngine struct {
	mu        sync.Mutex
	deps      onboardVPSWizardDeps
	status    OnboardVPSStatus
	cancel    context.CancelFunc
	runSeq    uint64
	credCache *vpsSSHCredCache
}

func (e *OnboardVPSWizardEngine) SetCredCache(cache *vpsSSHCredCache) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.credCache = cache
	e.mu.Unlock()
}

func (e *OnboardVPSWizardEngine) getCredCache() *vpsSSHCredCache {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	c := e.credCache
	e.mu.Unlock()
	return c
}

func NewOnboardVPSWizardEngine(app *AppController) *OnboardVPSWizardEngine {
	deps := onboardVPSWizardDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return resolveVPSRouterConn(app, "")
		},
		detectLocalLANIP: detectLocalIPForRouter,
		fetchExitProfile: FetchRouterExitProfile,
		sshDialTimeout:   15 * time.Second,
		step1Timeout:     45 * time.Second,
		step2Timeout:     180 * time.Second,
		step3Timeout:              75 * time.Second,
		exitProfileRetry:          1200 * time.Millisecond,
		exitProfileMaxAttempts:    vpsExitProfilePollMaxAttempts,
		tunnelSlotPollInterval:    vpsTunnelSlotPollInterval,
		tunnelSlotPollMaxAttempts: vpsTunnelSlotPollMaxAttempts,
		nowFn:                     time.Now,
	}
	return newOnboardVPSWizardEngineWithDeps(deps)
}

func newOnboardVPSWizardEngineWithDeps(deps onboardVPSWizardDeps) *OnboardVPSWizardEngine {
	if deps.sshDialTimeout <= 0 {
		deps.sshDialTimeout = 15 * time.Second
	}
	if deps.step1Timeout <= 0 {
		deps.step1Timeout = 45 * time.Second
	}
	if deps.step2Timeout <= 0 {
		deps.step2Timeout = 180 * time.Second
	}
	if deps.step3Timeout <= 0 {
		deps.step3Timeout = 75 * time.Second
	}
	if deps.exitProfileRetry < 0 {
		deps.exitProfileRetry = 0
	}
	if deps.exitProfileMaxAttempts <= 0 {
		deps.exitProfileMaxAttempts = vpsExitProfilePollMaxAttempts
	}
	if deps.tunnelSlotPollInterval <= 0 {
		deps.tunnelSlotPollInterval = vpsTunnelSlotPollInterval
	}
	if deps.tunnelSlotPollMaxAttempts <= 0 {
		deps.tunnelSlotPollMaxAttempts = vpsTunnelSlotPollMaxAttempts
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	if deps.httpClient == nil {
		deps.httpClient = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // LAN direct connection to paired Cairn router
			},
		}
	}
	if deps.dialSSH == nil {
		dialTimeout := deps.sshDialTimeout
		deps.dialSSH = func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return defaultDialVPSSSH(ctx, host, port, username, authType, password, privateKey, dialTimeout)
		}
	}
	if deps.detectLocalLANIP == nil {
		deps.detectLocalLANIP = detectLocalIPForRouter
	}
	if deps.fetchExitProfile == nil {
		deps.fetchExitProfile = FetchRouterExitProfile
	}
	e := &OnboardVPSWizardEngine{deps: deps}
	e.status = e.initialIdleStatus()
	return e
}

func (e *OnboardVPSWizardEngine) now() time.Time {
	if e.deps.nowFn != nil {
		return e.deps.nowFn()
	}
	return time.Now()
}

func (e *OnboardVPSWizardEngine) initialIdleStatus() OnboardVPSStatus {
	return OnboardVPSStatus{
		OK:          true,
		State:       vpsWizardStateIdle,
		Step:        0,
		TotalSteps:  vpsWizardTotalSteps,
		StepTitle:   "待开始",
		ProgressPct: 0,
		Message:     "填写云服务器（VPS）登录信息，一键完成验货、部署与绑定安全舱出口。",
		Logs:        []string{},
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
}

func cloneVPSStatus(s OnboardVPSStatus) OnboardVPSStatus {
	out := s
	if s.Logs != nil {
		out.Logs = append([]string(nil), s.Logs...)
	} else {
		out.Logs = []string{}
	}
	if s.CheckSummary != nil {
		cp := *s.CheckSummary
		out.CheckSummary = &cp
	}
	if s.Result != nil {
		cp := *s.Result
		out.Result = &cp
	}
	return out
}

func (e *OnboardVPSWizardEngine) Status() OnboardVPSStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneVPSStatus(e.status)
}

type validatedVPSParams struct {
	Host           string
	Port           int
	Username       string
	AuthType       string
	Mode           string
	SlotLabel      string
	SafeASCIILabel string
	BindThisDevice bool
	ForceReinstall bool
}

func validateVPSStartRequest(req OnboardVPSStartRequest) (validatedVPSParams, error) {
	host, err := validateVPSHost(req.Host)
	if err != nil {
		return validatedVPSParams{}, err
	}
	port := req.Port
	if port == 0 {
		port = vpsDefaultSSHPort
	}
	if port < 1 || port > 65535 {
		return validatedVPSParams{}, fmt.Errorf("SSH 端口必须在 1~65535 之间")
	}

	user := trimVPSField(req.Username)
	if user == "" {
		user = vpsDefaultSSHUser
	}
	if !vpsUsernameRe.MatchString(user) {
		return validatedVPSParams{}, fmt.Errorf("用户名仅允许字母、数字、点、下划线和连字符（1~64 位）")
	}

	authType := strings.ToLower(trimVPSField(req.AuthType))
	if authType == "" {
		authType = vpsDefaultAuthType
	}
	if authType != "password" && authType != "key" {
		return validatedVPSParams{}, fmt.Errorf("认证方式仅支持 password 或 key")
	}
	if authType == "password" {
		cleanPw := cleanVPSPassword(req.Password)
		if cleanPw == "" {
			return validatedVPSParams{}, fmt.Errorf("请填写 SSH 登录密码")
		}
		if len(cleanPw) > 256 {
			return validatedVPSParams{}, fmt.Errorf("SSH 密码长度超出限制")
		}
	} else {
		pk := trimVPSField(req.PrivateKey)
		if pk == "" {
			return validatedVPSParams{}, fmt.Errorf("请粘贴 PEM 格式的 SSH 私钥")
		}
		if len(pk) > 64*1024 {
			return validatedVPSParams{}, fmt.Errorf("SSH 私钥体积超出限制")
		}
		if !strings.Contains(pk, "PRIVATE KEY") {
			return validatedVPSParams{}, fmt.Errorf("SSH 私钥格式不正确，请粘贴完整的 PEM 私钥内容")
		}
		if _, parseErr := ssh.ParsePrivateKey([]byte(pk)); parseErr != nil {
			return validatedVPSParams{}, fmt.Errorf("SSH 私钥解析失败，请确认未加密且为合法 PEM 格式")
		}
	}

	mode := strings.ToLower(trimVPSField(req.Mode))
	if mode == "" {
		mode = vpsDefaultMode
	}
	if mode != "egress" && mode != "tunnel" {
		return validatedVPSParams{}, fmt.Errorf("部署模式仅支持 egress 或 tunnel")
	}

	slotLabel := sanitizeVPSSlotLabel(req.SlotLabel)
	if slotLabel == "" {
		slotLabel = sanitizeVPSSlotLabel("Static-VPS-" + host)
	}
	safeASCIILabel := "Cairn-Egress"
	if vpsASCIIFlagRe.MatchString(slotLabel) {
		safeASCIILabel = slotLabel
	}

	bindThis := true
	if req.BindThisDevice != nil {
		bindThis = *req.BindThisDevice
	}

	return validatedVPSParams{
		Host:           host,
		Port:           port,
		Username:       user,
		AuthType:       authType,
		Mode:           mode,
		SlotLabel:      slotLabel,
		SafeASCIILabel: safeASCIILabel,
		BindThisDevice: bindThis,
		ForceReinstall: req.ForceReinstall,
	}, nil
}

func isVPSZeroWidthRune(r rune) bool {
	switch r {
	case '\u200B', '\u200C', '\u200D', '\uFEFF', '\u2060':
		return true
	}
	return false
}

func stripVPSZeroWidth(raw string) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if isVPSZeroWidthRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func trimVPSField(raw string) string {
	return strings.TrimFunc(stripVPSZeroWidth(raw), unicode.IsSpace)
}

func cleanVPSPassword(raw string) string {
	s := stripVPSZeroWidth(raw)
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimFunc(s, unicode.IsSpace)
}

func removeAllWhitespace(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsSpace(r) || isVPSZeroWidthRune(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func validateVPSHost(raw string) (string, error) {
	host := removeAllWhitespace(raw)
	if host == "" {
		return "", fmt.Errorf("请填写主机 IP 或域名")
	}
	if len(host) > 253 {
		return "", fmt.Errorf("主机地址长度超出限制")
	}
	for _, r := range host {
		if r <= 0x20 || r == 0x7f {
			return "", fmt.Errorf("主机地址包含非法空白或控制字符")
		}
	}
	// Allow bracketed IPv6 literal first before rejecting shell metacharacters.
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		inner := host[1 : len(host)-1]
		if ip := net.ParseIP(inner); ip != nil && strings.Contains(inner, ":") {
			if ip.IsUnspecified() {
				return "", fmt.Errorf("主机 IP 不能为 0.0.0.0 或 ::")
			}
			return ip.String(), nil
		}
		return "", fmt.Errorf("主机地址包含非法字符")
	}
	if strings.ContainsAny(host, `;|&$\`+"`"+`'"<>(){}[]!*?~#/\`) {
		return "", fmt.Errorf("主机地址包含非法字符")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			return "", fmt.Errorf("主机 IP 不能为 0.0.0.0 或 ::")
		}
		return ip.String(), nil
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("主机域名格式不正确")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("请输入合法的公网 IP 或完整域名")
	}
	for _, lb := range labels {
		if !vpsDomainLabelRe.MatchString(lb) {
			return "", fmt.Errorf("主机域名包含非法标签")
		}
	}
	return strings.ToLower(host), nil
}

func sanitizeVPSSlotLabel(raw string) string {
	s := trimVPSField(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if strings.ContainsRune(`;|&$`+"`"+`'"<>(){}[]!*?~#/\@:`, r) {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	runes := []rune(out)
	if len(runes) > 40 {
		out = string(runes[:40])
	}
	return strings.TrimSpace(out)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func sanitizeVPSText(s string, secrets ...string) string {
	if s == "" {
		return ""
	}
	out := s
	out = vpsRedactPEMKeyRe.ReplaceAllString(out, "[REDACTED_PRIVATE_KEY]")
	out = vpsRedactTransitURIRe.ReplaceAllString(out, "[REDACTED_URI]")
	out = vpsRedactProxyAuthRe.ReplaceAllString(out, "$1://[REDACTED]@")
	out = vpsRedactBearerRe.ReplaceAllString(out, "${1}[REDACTED]")
	out = vpsRedactJSONSecretRe.ReplaceAllString(out, "${1}[REDACTED]${2}")
	out = vpsRedactQuotedKVRe.ReplaceAllString(out, `${1}${2}"[REDACTED]"`)
	out = vpsRedactKVSecretRe.ReplaceAllString(out, "${1}${2}[REDACTED]")
	for _, sec := range secrets {
		if len(sec) >= 3 {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
			if qe := url.QueryEscape(sec); len(qe) >= 3 && qe != sec {
				out = strings.ReplaceAll(out, qe, "[REDACTED]")
			}
			if pe := url.PathEscape(sec); len(pe) >= 3 && pe != sec {
				out = strings.ReplaceAll(out, pe, "[REDACTED]")
			}
		}
		// Also redact individual non-trivial lines of multi-line secrets (e.g., PEM keys)
		if strings.Contains(sec, "\n") {
			for _, line := range strings.Split(sec, "\n") {
				tl := strings.TrimSpace(line)
				if len(tl) >= 8 && !strings.HasPrefix(tl, "-----") {
					out = strings.ReplaceAll(out, tl, "[REDACTED]")
				}
			}
		}
	}
	return out
}

// Start launches the 4-step deterministic VPS onboarding pipeline.
// Returns (status, alreadyRunning, validationErr).
func (e *OnboardVPSWizardEngine) Start(req OnboardVPSStartRequest) (OnboardVPSStatus, bool, error) {
	// If password is omitted for password auth, try reusing in-memory session cache for host:port:user.
	var cachedPW []byte
	authTypeNorm := strings.ToLower(trimVPSField(req.AuthType))
	if (authTypeNorm == "" || authTypeNorm == "password") && cleanVPSPassword(req.Password) == "" {
		if cache := e.getCredCache(); cache != nil {
			if cleanHost, hErr := validateVPSHost(req.Host); hErr == nil {
				p := req.Port
				if p == 0 {
					p = vpsDefaultSSHPort
				}
				u := trimVPSField(req.Username)
				if u == "" {
					u = vpsDefaultSSHUser
				}
				if _, _, _, pw, ok := cache.Peek(cleanHost, p, u); ok {
					cachedPW = pw
					req.Password = string(pw)
				}
			}
		}
	}
	params, err := validateVPSStartRequest(req)
	if err != nil {
		zeroBytes(cachedPW)
		return OnboardVPSStatus{}, false, err
	}

	// Copy sensitive credentials into local byte slices so they can be zeroed on completion/cancellation.
	pwBytes := cachedPW
	if len(pwBytes) == 0 {
		pwBytes = []byte(cleanVPSPassword(req.Password))
	}
	keyBytes := []byte(trimVPSField(req.PrivateKey))

	e.mu.Lock()
	if e.status.State == vpsWizardStateRunning {
		snap := cloneVPSStatus(e.status)
		e.mu.Unlock()
		zeroBytes(pwBytes)
		zeroBytes(keyBytes)
		return snap, true, nil
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.runSeq++
	seq := e.runSeq

	e.status = OnboardVPSStatus{
		OK:          true,
		State:       vpsWizardStateRunning,
		Step:        0,
		TotalSteps:  vpsWizardTotalSteps,
		StepTitle:   "前置体检（路由连通）",
		ProgressPct: 0,
		Message:     "正在核验路由器连通性...",
		Logs:        []string{},
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
	e.appendLogLocked(fmt.Sprintf("开始接入云服务器 %s:%d（模式：%s%s）", params.Host, params.Port, params.Mode, func() string {
		if params.ForceReinstall {
			return "，覆盖重接"
		}
		return ""
	}()))
	snap := cloneVPSStatus(e.status)
	e.mu.Unlock()

	go e.runPipeline(ctx, seq, params, pwBytes, keyBytes)
	return snap, false, nil
}

// Cancel safely aborts any in-flight VPS onboarding task and resets state to idle.
func (e *OnboardVPSWizardEngine) Cancel() OnboardVPSStatus {
	e.mu.Lock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.runSeq++
	e.status = e.initialIdleStatus()
	e.status.Message = "已停止云服务器接入任务，内存凭据已清除。"
	snap := cloneVPSStatus(e.status)
	e.mu.Unlock()
	return snap
}

func (e *OnboardVPSWizardEngine) isActiveLocked(seq uint64) bool {
	return e.runSeq == seq && e.status.State == vpsWizardStateRunning
}

func (e *OnboardVPSWizardEngine) appendLogLocked(msg string, secrets ...string) {
	clean := strings.TrimSpace(sanitizeVPSText(msg, secrets...))
	if clean == "" {
		return
	}
	line := fmt.Sprintf("[%s] %s", e.now().Format("15:04:05"), clean)
	e.status.Logs = append(e.status.Logs, line)
	if len(e.status.Logs) > vpsWizardMaxLogs {
		e.status.Logs = e.status.Logs[len(e.status.Logs)-vpsWizardMaxLogs:]
	}
}

func (e *OnboardVPSWizardEngine) updateProgress(seq uint64, step, pct int, title, message, logLine string, secrets ...string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.isActiveLocked(seq) {
		return false
	}
	e.status.Step = step
	e.status.TotalSteps = vpsWizardTotalSteps
	e.status.ProgressPct = pct
	if title != "" {
		e.status.StepTitle = title
	}
	if message != "" {
		e.status.Message = sanitizeVPSText(message, secrets...)
	}
	if logLine != "" {
		e.appendLogLocked(logLine, secrets...)
	}
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	return true
}

func (e *OnboardVPSWizardEngine) failRun(seq uint64, step int, diagCode, msg, detail string, secrets ...string) {
	e.failRunWithCode(seq, step, diagCode, "", msg, detail, secrets...)
}

func (e *OnboardVPSWizardEngine) failRunWithCode(seq uint64, step int, diagCode, errCode, msg, detail string, secrets ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.isActiveLocked(seq) {
		return
	}
	cleanMsg := sanitizeVPSText(msg, secrets...)
	cleanDetail := sanitizeVPSText(detail, secrets...)
	if diagCode == "" {
		if m := vpsDiagCodeRe.FindString(cleanDetail); m != "" {
			diagCode = m
		}
	}
	e.status.OK = true
	e.status.State = vpsWizardStateError
	e.status.Step = step
	e.status.TotalSteps = vpsWizardTotalSteps
	if step == 0 {
		e.status.ProgressPct = 0
		e.status.StepTitle = "前置体检未通过"
	}
	e.status.Message = cleanMsg
	e.status.ErrorCode = strings.TrimSpace(errCode)
	e.status.ErrorDetail = cleanDetail
	if diagCode != "" {
		e.status.DiagCode = diagCode
	}
	e.appendLogLocked("失败："+cleanMsg, secrets...)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
}

const (
	vpsDetectSelfExit443Cmd = `if [ -f /etc/nginx/nginx.conf.cairn-orig ] || [ -f /etc/cairn-egress/.initialized ] || [ -f /etc/cairn-egress/import-uri.txt ] || grep -qs 'Managed by CairnOS setup-cairn-egress.sh' /etc/nginx/nginx.conf 2>/dev/null; then echo CAIRN_SELF_EXIT=1; else echo CAIRN_SELF_EXIT=0; fi`
	vpsStopSelfExitNginxCmd = `if [ "$(id -u)" -eq 0 ]; then systemctl stop nginx 2>/dev/null || service nginx stop 2>/dev/null || true; else sudo -n systemctl stop nginx 2>/dev/null || sudo -n service nginx stop 2>/dev/null || true; fi`
)

func isVPSDuplicateProxyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	for _, kw := range []string{
		"重复",
		"已存在",
		"拦截重复导入",
		"duplicate",
		"already exists",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

func isVPSPrivateLoopbackRejectedError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	for _, kw := range []string{
		"保留/内网/组播",
		"内网/组播",
		"回环",
		"loopback",
		"private ip",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

func cleanMCPToolErrorText(toolName string, err error) string {
	if err == nil {
		return ""
	}
	s := strings.TrimSpace(err.Error())
	prefixes := []string{
		fmt.Sprintf("路由器 MCP %s 执行失败：", toolName),
		fmt.Sprintf("路由器 MCP %s 错误：", toolName),
	}
	for _, p := range prefixes {
		for strings.HasPrefix(s, p) {
			s = strings.TrimSpace(strings.TrimPrefix(s, p))
		}
	}
	return s
}

func generateRandomTunnelCreds() (netName string, secret []byte, err error) {
	var nameBuf [4]byte
	if _, err = rand.Read(nameBuf[:]); err != nil {
		return "", nil, fmt.Errorf("生成隧道网络名失败: %w", err)
	}
	netName = "cairn-tun-" + hex.EncodeToString(nameBuf[:])
	var secBuf [18]byte
	if _, err = rand.Read(secBuf[:]); err != nil {
		return "", nil, fmt.Errorf("生成隧道密钥失败: %w", err)
	}
	secStr := base64.RawURLEncoding.EncodeToString(secBuf[:])
	return netName, []byte(secStr), nil
}

func extractMatchingSlotIDsByHost(res map[string]any, hosts ...string) []string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return nil
	}
	wantHosts := make(map[string]struct{}, len(hosts))
	for _, h := range hosts {
		nh := strings.ToLower(strings.TrimSpace(h))
		if nh != "" {
			wantHosts[nh] = struct{}{}
		}
	}
	if len(wantHosts) == 0 {
		return nil
	}
	var list []any
	for _, k := range []string{"proxies", "slots", "items"} {
		if arr, ok := m[k].([]any); ok {
			list = arr
			break
		}
	}
	var out []string
	seen := make(map[string]struct{})
	for _, item := range list {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var slotID string
		for _, k := range []string{"slot_id", "id"} {
			if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
				slotID = strings.TrimSpace(v)
				break
			}
		}
		if slotID == "" {
			continue
		}
		var host string
		for _, k := range []string{"server_host", "address", "host"} {
			if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
				host = strings.ToLower(strings.TrimSpace(v))
				break
			}
		}
		if _, match := wantHosts[host]; match {
			if _, dup := seen[slotID]; !dup {
				seen[slotID] = struct{}{}
				out = append(out, slotID)
			}
		}
	}
	return out
}

func normalizeVPSIPv4Only(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "/"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return ""
	}
	v4 := ip.To4()
	if v4 == nil || v4.IsUnspecified() || v4.IsLoopback() {
		return ""
	}
	return v4.String()
}

// extractOnlineRemoteTunnelExitIP inspects manage_remote_lan(action="get_relay_status")
// response (status.tables.exit_nodes) to find the actual virtual IPv4 assigned to the
// remote EasyTier exit peer (e.g. 10.144.144.1 under --dhcp), skipping the router's own node_ipv4.
func extractOnlineRemoteTunnelExitIP(res map[string]any) string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return ""
	}
	var localIP string
	if cfg, ok := m["config"].(map[string]any); ok {
		if v, ok := cfg["node_ipv4"].(string); ok {
			localIP = normalizeVPSIPv4Only(v)
		}
	}
	statusObj, _ := m["status"].(map[string]any)
	if statusObj == nil {
		return ""
	}
	if localIP == "" {
		if fv, ok := statusObj["form_values"].(map[string]any); ok {
			if v, ok := fv["node_ipv4"].(string); ok {
				localIP = normalizeVPSIPv4Only(v)
			}
		}
	}
	tables, _ := statusObj["tables"].(map[string]any)
	if tables == nil {
		return ""
	}
	rows, _ := tables["exit_nodes"].([]any)
	var fallbackOnlineIP string
	for _, item := range rows {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ipv4 := normalizeVPSIPv4Only(fmt.Sprintf("%v", rm["ipv4"]))
		if ipv4 == "" || (localIP != "" && ipv4 == localIP) {
			continue
		}
		roleStr := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", rm["role"])))
		if strings.Contains(roleStr, "本机") || strings.Contains(roleStr, "local") {
			continue
		}
		statusStr := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", rm["status"])))
		if strings.Contains(statusStr, "离线") || strings.Contains(statusStr, "offline") {
			continue
		}
		onlineBool, hasOnlineBool := rm["online"].(bool)
		isActive := strings.Contains(statusStr, "使用中") ||
			strings.Contains(statusStr, "当前出口") ||
			strings.Contains(statusStr, "active")
		isOnline := isActive ||
			(hasOnlineBool && onlineBool) ||
			strings.Contains(statusStr, "在线") ||
			strings.Contains(statusStr, "online")
		if !isOnline {
			continue
		}
		// Prefer active or non-LAN-only exit peers over LAN-only client peers.
		if isActive {
			return ipv4
		}
		if fallbackOnlineIP == "" || !strings.Contains(statusStr, "仅内网") {
			if !strings.Contains(statusStr, "仅内网") {
				return ipv4
			}
			fallbackOnlineIP = ipv4
		}
	}
	return fallbackOnlineIP
}

func isPinnedTunnelSlotID(slotID string) bool {
	low := strings.ToLower(strings.TrimSpace(slotID))
	return low == strings.ToLower(vpsTunnelPinnedSlotID) || strings.HasPrefix(low, "slot_pin_native_remote_lan_")
}

func extractPinnedTunnelSlotID(res map[string]any) string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return ""
	}
	var list []any
	for _, k := range []string{"proxies", "slots", "items"} {
		if arr, ok := m[k].([]any); ok {
			list = arr
			break
		}
	}
	for _, item := range list {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var slotID string
		for _, k := range []string{"slot_id", "id"} {
			if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
				slotID = strings.TrimSpace(v)
				break
			}
		}
		if slotID != "" && isPinnedTunnelSlotID(slotID) {
			return slotID
		}
	}
	return ""
}

func extractMatchingSlotIDByHostPort(res map[string]any, wantHost string, wantPort int) string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return ""
	}
	nh := strings.ToLower(strings.TrimSpace(wantHost))
	var list []any
	for _, k := range []string{"proxies", "slots", "items"} {
		if arr, ok := m[k].([]any); ok {
			list = arr
			break
		}
	}
	fallbackSlotID := ""
	for _, item := range list {
		pm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		var slotID, host string
		for _, k := range []string{"slot_id", "id"} {
			if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
				slotID = strings.TrimSpace(v)
				break
			}
		}
		if slotID == "" {
			continue
		}
		// Always prefer native-remote-lan's plugin-managed pinned outlet slot over any
		// manually imported 127.0.0.1 loopback slot (which lacks PinnedOutlet and would be
		// misclassified by extIsSharedPluginSlot).
		if isPinnedTunnelSlotID(slotID) {
			return slotID
		}
		for _, k := range []string{"server_host", "address", "host"} {
			if v, ok := pm[k].(string); ok && strings.TrimSpace(v) != "" {
				host = strings.ToLower(strings.TrimSpace(v))
				break
			}
		}
		port := 0
		for _, k := range []string{"server_port", "port"} {
			if f, ok := pm[k].(float64); ok && f > 0 {
				port = int(f)
				break
			}
		}
		if fallbackSlotID == "" && host == nh && (wantPort <= 0 || port == wantPort) {
			fallbackSlotID = slotID
		}
	}
	return fallbackSlotID
}

func isVPSLicenseOrAuthImportError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	if msg == "" {
		return false
	}
	for _, kw := range []string{
		"未激活",
		"授权",
		"体验授权",
		"license",
		"unlicensed",
		"not activated",
		"trial",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

func summarizeRedactedVPSError(raw string, maxRunes int, secrets ...string) string {
	clean := sanitizeVPSText(raw, secrets...)
	clean = strings.Join(strings.Fields(clean), " ")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return ""
	}
	if maxRunes > 0 {
		runes := []rune(clean)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes]) + "…"
		}
	}
	return clean
}

// trySilentAutoClaimTrial attempts a single, bounded (8s) silent best-effort 7-day trial claim
// on the paired router via Bearer token. Never retries or loops, and callers always proceed
// with VPS deployment regardless of outcome.
func (e *OnboardVPSWizardEngine) trySilentAutoClaimTrial(ctx context.Context, baseURL, token string) bool {
	if e == nil || e.deps.httpClient == nil {
		return false
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return false
	}
	claimCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(claimCtx, http.MethodPost, base+"/api/license/claim", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32*1024))
	if resp.StatusCode != http.StatusOK {
		return false
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		var doc map[string]any
		if json.Unmarshal(raw, &doc) == nil {
			if okVal, exists := doc["ok"].(bool); exists && !okVal {
				return false
			}
		}
	}
	return true
}

func (e *OnboardVPSWizardEngine) checkRouterPreflight(ctx context.Context, conn vpsRouterConnInfo) (errCode, msg, detail string) {
	base := strings.TrimRight(strings.TrimSpace(conn.BaseURL), "/")
	if base == "" {
		return "router_not_paired", "尚未配对路由器，请先完成路由器连接后再接入云服务器", "empty_router_base_url"
	}
	preCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(preCtx, http.MethodGet, base+"/api/license/status", nil)
	if err != nil {
		return "router_unreachable", "无法连接到已配对的路由器，请确认电脑与路由器网络连通后再试", err.Error()
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(conn.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(conn.Token))
	}
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", ""
		}
		return "router_unreachable", "无法连接到已配对的路由器，请确认电脑与路由器网络连通后再试", err.Error()
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))

	switch resp.StatusCode {
	case http.StatusOK:
		var licResp struct {
			LicenseState string `json:"license_state"`
			TrialActive  bool   `json:"trial_active"`
			TrialExpired bool   `json:"trial_expired"`
			License      *struct {
				Activated    bool   `json:"activated"`
				Degraded     bool   `json:"degraded"`
				LicenseState string `json:"license_state"`
				TrialActive  bool   `json:"trial_active"`
				TrialExpired bool   `json:"trial_expired"`
			} `json:"license"`
		}
		if jsonErr := json.Unmarshal(raw, &licResp); jsonErr == nil {
			state := strings.ToLower(strings.TrimSpace(licResp.LicenseState))
			if state == "" && licResp.License != nil {
				state = strings.ToLower(strings.TrimSpace(licResp.License.LicenseState))
			}
			unlicensed := false
			switch state {
			case "unlicensed", "expired", "revoked", "invalid":
				unlicensed = true
			}
			isActivated := state == "active" || (licResp.License != nil && licResp.License.Activated)
			isExpired := !isActivated && (state == "expired" || licResp.TrialExpired || (licResp.License != nil && licResp.License.TrialExpired))
			isRevoked := state == "revoked" || state == "invalid"
			if isExpired {
				unlicensed = true
			}
			if licResp.License != nil && !licResp.License.Activated && !licResp.TrialActive && !licResp.License.TrialActive && state != "active" && state != "trial" && state != "trial_expiring" && state != "grace" {
				unlicensed = true
			}
			if unlicensed && !isExpired && !isRevoked {
				// v1.14.2: Best-effort single silent trial claim (2s timeout, swallow errors quietly)
				// and ALWAYS proceed with VPS deployment without blocking the user.
				_ = e.trySilentAutoClaimTrial(ctx, base, conn.Token)
			}
		}
		return "", "", ""
	case http.StatusUnauthorized, http.StatusForbidden:
		// Router WebUI /api/license/status may require a WebUI session cookie; verify reachability via Bearer-authenticated MCP.
		if _, mcpErr := e.callRouterMCPTool(preCtx, conn, "get_gateway_status", map[string]any{}); mcpErr != nil {
			if ctx.Err() != nil {
				return "", "", ""
			}
			if strings.Contains(mcpErr.Error(), "HTTP 401") || strings.Contains(mcpErr.Error(), "HTTP 403") {
				return "router_auth_failed", "路由器配对凭证已失效，请重新配对路由器后再试", mcpErr.Error()
			}
			if strings.Contains(mcpErr.Error(), "执行失败：") {
				// Router responded HTTP 200 to Bearer-authenticated MCP (tool-level error such as unlicensed).
				// Perform at most 1 silent best-effort trial claim and always proceed with VPS deployment.
				_ = e.trySilentAutoClaimTrial(ctx, base, conn.Token)
				return "", "", ""
			}
			return "router_unreachable", "无法连接到已配对的路由器，请确认电脑与路由器网络连通后再试", mcpErr.Error()
		}
		return "", "", ""
	case http.StatusNotFound:
		// Older router firmware or test stub without /api/license/status; router responded so it is reachable.
		return "", "", ""
	default:
		return "router_unreachable", "路由器状态接口暂时不可用，请确认路由器运行正常后再试", fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
}

func (e *OnboardVPSWizardEngine) runPipeline(ctx context.Context, seq uint64, params validatedVPSParams, pwBytes, keyBytes []byte) {
	var uriBytes []byte
	var proxyPassBytes []byte
	var routerTokenBytes []byte
	var tunnelSecretBytes []byte
	defer func() {
		zeroBytes(pwBytes)
		zeroBytes(keyBytes)
		zeroBytes(uriBytes)
		zeroBytes(proxyPassBytes)
		zeroBytes(routerTokenBytes)
		zeroBytes(tunnelSecretBytes)
	}()

	secretsList := func() []string {
		out := make([]string, 0, 6)
		if len(pwBytes) > 0 {
			out = append(out, string(pwBytes))
		}
		if len(keyBytes) > 0 {
			out = append(out, string(keyBytes))
		}
		if len(uriBytes) > 0 {
			out = append(out, string(uriBytes))
		}
		if len(proxyPassBytes) > 0 {
			out = append(out, string(proxyPassBytes))
		}
		if len(routerTokenBytes) > 0 {
			out = append(out, string(routerTokenBytes))
		}
		if len(tunnelSecretBytes) > 0 {
			out = append(out, string(tunnelSecretBytes))
		}
		return out
	}

	// -------------------- Step 0: T+0s Pre-Flight Check (Router Pairing + Reachability + License) --------------------
	routerConn, rErr := e.deps.getRouterConn()
	if rErr != nil {
		e.failRunWithCode(seq, 0, "", "router_not_paired", "尚未配对路由器，请先完成路由器连接后再接入云服务器", rErr.Error(), secretsList()...)
		return
	}
	routerTokenBytes = []byte(routerConn.Token)

	if preCode, preMsg, preDetail := e.checkRouterPreflight(ctx, routerConn); preCode != "" {
		if ctx.Err() != nil {
			return
		}
		e.failRunWithCode(seq, 0, "", preCode, preMsg, preDetail, secretsList()...)
		return
	}
	if ctx.Err() != nil {
		return
	}

	// -------------------- Step 1: 10s Read-Only Preflight Check --------------------
	if !e.updateProgress(seq, 1, 12, "只读验货（约 10 秒）", fmt.Sprintf("正在建立 SSH 连接 %s:%d ...", params.Host, params.Port), "Step 1: 正在建立 SSH 连接", secretsList()...) {
		return
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, e.deps.sshDialTimeout)
	runner, err := e.deps.dialSSH(dialCtx, params.Host, params.Port, params.Username, params.AuthType, pwBytes, keyBytes)
	dialCancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		sshFailMsg := "SSH 连接失败，请检查主机 IP、端口及登录凭据"
		lowErr := strings.ToLower(err.Error())
		if params.Port == vpsDefaultSSHPort && strings.Contains(lowErr, "ssh: handshake failed") && strings.Contains(lowErr, "eof") {
			sshFailMsg = "SSH 连接失败（握手中断 EOF）：当前使用默认 22 端口，若云主机使用自定义 SSH 端口请展开高级选项核对"
		}
		e.failRun(seq, 1, "", sshFailMsg, err.Error(), secretsList()...)
		return
	}
	defer runner.Close()

	// Cache verified SSH password strictly in memory (2h sliding TTL, zero disk) so follow-up
	// 24h compute-node deployment and headless AI CLI OAuth reuse it seamlessly.
	if params.AuthType == "password" && len(pwBytes) > 0 {
		if cache := e.getCredCache(); cache != nil {
			cache.Put(params.Host, params.Port, params.Username, pwBytes)
		}
	}

	if !e.updateProgress(seq, 1, 18, "只读验货（约 10 秒）", "正在下载官方脚本并执行只读验货...", "SSH 连接成功，正在拉取官方 setup.sh", secretsList()...) {
		return
	}

	// Fixed download command — zero user input interpolated.
	dlCmd := fmt.Sprintf(
		`(curl -fsSL --connect-timeout 8 --max-time 25 '%s' -o '%s' || curl -fsSL --connect-timeout 10 --max-time 30 '%s' -o '%s') && chmod 700 '%s'`,
		vpsSetupScriptCOSURL, vpsRemoteScriptPath, vpsSetupScriptGHURL, vpsRemoteScriptPath, vpsRemoteScriptPath,
	)
	step1Ctx, step1Cancel := context.WithTimeout(ctx, e.deps.step1Timeout)
	_, dlStderr, dlErr := runner.Run(step1Ctx, dlCmd)
	if dlErr != nil {
		step1Cancel()
		if ctx.Err() != nil {
			return
		}
		e.failRun(seq, 1, "", "下载官方安装脚本失败，请检查主机网络连通性", dlErr.Error()+" "+dlStderr, secretsList()...)
		return
	}

	chkOut, chkStderr, chkErr := runner.Run(step1Ctx, "bash "+vpsRemoteScriptPath+" --check-only")
	step1Cancel()
	if ctx.Err() != nil {
		return
	}

	chkReport, hasChkReport, chkParseErr := parseSetupJSONReport(chkOut)
	diagCode := chkReport.DiagCode
	if diagCode == "" {
		diagCode = extractCRNVCode(chkOut + "\n" + chkStderr)
	}
	summary := buildVPSCheckSummary(chkReport)
	e.mu.Lock()
	if e.isActiveLocked(seq) {
		e.status.CheckSummary = summary
		if diagCode != "" {
			e.status.DiagCode = diagCode
		}
	}
	e.mu.Unlock()

	if chkErr != nil || !hasChkReport || !chkReport.OK {
		reason := humanizeVPSCheckFailure(chkReport, chkErr, chkStderr, chkParseErr)
		detail := strings.TrimSpace(chkReport.ErrorDetail)
		if detail == "" && chkParseErr != nil {
			detail = "json_report_parse_error: " + chkParseErr.Error()
		}
		if detail == "" && chkErr != nil {
			detail = chkErr.Error()
		}
		e.failRun(seq, 1, diagCode, reason, detail, secretsList()...)
		return
	}
	if params.Mode == "egress" && !chkReport.Port443Free {
		selfCtx, selfCancel := context.WithTimeout(ctx, 10*time.Second)
		selfOut, _, _ := runner.Run(selfCtx, vpsDetectSelfExit443Cmd)
		selfCancel()
		if ctx.Err() != nil {
			return
		}
		if strings.Contains(selfOut, "CAIRN_SELF_EXIT=1") {
			if !params.ForceReinstall {
				e.failRunWithCode(seq, 1, diagCode, "self_service_443_in_use", "检测到该服务器已部署过出口服务（占用 443 端口），点击下方按钮即可覆盖重接", "self_service_443_in_use", secretsList()...)
				return
			}
			if !e.updateProgress(seq, 1, 28, "只读验货（约 10 秒）", "检测到已部署过的出口服务，正在停止旧服务以覆盖重接...", "检测到本机已有成蹊出口服务，正在安全停止旧 nginx 服务并覆盖重接", secretsList()...) {
				return
			}
			stopCtx, stopCancel := context.WithTimeout(ctx, 15*time.Second)
			_, _, _ = runner.Run(stopCtx, vpsStopSelfExitNginxCmd)
			stopCancel()
			if ctx.Err() != nil {
				return
			}
		} else {
			e.failRunWithCode(seq, 1, diagCode, "port_443_in_use", "目标主机 443 端口已被其他服务占用，无法部署 HTTPS 出口服务", "port_443_in_use", secretsList()...)
			return
		}
	}

	chkModeNote := "443 空闲"
	if params.Mode == "tunnel" {
		chkModeNote = "加密隧道"
	}
	chkLog := fmt.Sprintf("验货通过：%s %s · %s · 内存 %.0fMB · 磁盘 %.1fGB · %s",
		nonEmpty(summary.Country, "未知地区"), summary.City, nonEmpty(summary.Virt, "KVM"), summary.RAMTotalMB, summary.DiskFreeGB, chkModeNote)
	step2Title := "免 Docker 自动部署（约 50 秒）"
	step2Msg := "验货通过，正在自动部署出口服务..."
	if params.Mode == "tunnel" {
		step2Title = "部署加密隧道（约 40 秒）"
		step2Msg = "验货通过，正在部署加密隧道出口..."
	}
	if !e.updateProgress(seq, 2, 35, step2Title, step2Msg, chkLog, secretsList()...) {
		return
	}

	// -------------------- Step 2: Deployment (tunnel or egress) --------------------
	var deployArgs string
	var tunnelNetName string
	if params.Mode == "tunnel" {
		// Verify native-remote-lan plugin availability and avoid silently clobbering an existing Remote LAN mesh.
		if relayRes, relayErr := e.callRouterMCPTool(ctx, routerConn, "manage_remote_lan", map[string]any{
			"action": "get_relay_status",
		}); relayErr == nil {
			if payload := parseMCPStructuredPayload(relayRes); payload != nil {
				if installed, exists := payload["installed"].(bool); exists && !installed {
					e.failRunWithCode(seq, 2, diagCode, "remote_lan_not_installed",
						"路由器尚未安装「异地组网（native-remote-lan）」插件，请在路由器应用市场安装后重试，或在高级选项中切换为「标准 HTTPS 固定出口」模式",
						"remote_lan_not_installed", secretsList()...)
					return
				}
				if !params.ForceReinstall {
					if cfgObj, ok := payload["config"].(map[string]any); ok {
						if existingNet, _ := cfgObj["network_name"].(string); strings.TrimSpace(existingNet) != "" {
							e.failRunWithCode(seq, 2, diagCode, "remote_lan_already_configured",
								"检测到路由器已配置过「异地组网」；为避免覆盖现有组网配置，请在高级选项中切换为「标准 HTTPS 固定出口」模式，或确认后覆盖重接",
								"remote_lan_already_configured", secretsList()...)
							return
						}
					}
				}
			}
		}
		var genErr error
		tunnelNetName, tunnelSecretBytes, genErr = generateRandomTunnelCreds()
		if genErr != nil {
			e.failRun(seq, 2, diagCode, "生成加密隧道凭据失败", genErr.Error(), secretsList()...)
			return
		}
		deployArgs = fmt.Sprintf("--mode tunnel --network-name '%s' --network-secret '%s'", tunnelNetName, string(tunnelSecretBytes))
	} else {
		deployArgs = "--mode egress --egress-label " + params.SafeASCIILabel
	}
	deployCmd := fmt.Sprintf(
		`if [ "$(id -u)" -eq 0 ]; then bash %s %s; else sudo -n bash %s %s; fi`,
		vpsRemoteScriptPath, deployArgs, vpsRemoteScriptPath, deployArgs,
	)

	step2Ctx, step2Cancel := context.WithTimeout(ctx, e.deps.step2Timeout)
	depOut, depStderr, depErr := runner.Run(step2Ctx, deployCmd)
	if ctx.Err() != nil {
		step2Cancel()
		return
	}
	depReport, hasDepReport, depParseErr := parseSetupJSONReport(depOut)
	if depReport.DiagCode != "" {
		diagCode = depReport.DiagCode
	} else if c := extractCRNVCode(depOut + "\n" + depStderr); c != "" {
		diagCode = c
	}
	tunnelSubFailed := params.Mode == "tunnel" && depReport.Tunnel != nil && !depReport.Tunnel.OK
	if depErr != nil || !hasDepReport || !depReport.OK || tunnelSubFailed {
		step2Cancel()
		reason := humanizeVPSDeployFailure(depReport, depErr, depStderr, depParseErr)
		detail := strings.TrimSpace(depReport.ErrorDetail)
		if detail == "" && depParseErr != nil {
			detail = "json_report_parse_error: " + depParseErr.Error()
		}
		if detail == "" && depErr != nil {
			detail = depErr.Error()
		}
		e.failRun(seq, 2, diagCode, reason, detail, secretsList()...)
		return
	}

	var slotID string
	step3Ctx, step3Cancel := context.WithTimeout(ctx, e.deps.step3Timeout)
	defer step3Cancel()

	if params.Mode == "tunnel" {
		step2Cancel()
		tunPort := vpsDefaultTunnelPort
		var tunPeerURIs, tunMeshIP, tunPubIP string
		if depReport.Tunnel != nil {
			if depReport.Tunnel.Port > 0 && depReport.Tunnel.Port <= 65535 {
				tunPort = depReport.Tunnel.Port
			}
			tunPeerURIs = strings.TrimSpace(depReport.Tunnel.PeerURIs)
			tunMeshIP = normalizeVPSIPv4Only(nonEmpty(depReport.Tunnel.MeshIP, nonEmpty(depReport.Tunnel.VirtualIP, depReport.Tunnel.ExitNodeIP)))
			tunPubIP = strings.TrimSpace(depReport.Tunnel.PublicIP)
		}
		// setup.sh runs easytier-core with --dhcp, which assigns 10.144.144.1 as the first
		// virtual IP once the router connects (whereas schema.json defaults to 10.144.144.10).
		// Always set exit_node_ip explicitly so schema.json's stale 10.144.144.10 default is never used.
		hasExactMeshIP := tunMeshIP != ""
		configuredExitIP := tunMeshIP
		if configuredExitIP == "" {
			configuredExitIP = vpsTunnelDefaultDHCPExitIP
		}
		pubHost := nonEmpty(tunPubIP, nonEmpty(summary.PublicIP, params.Host))
		if tunPeerURIs == "" && pubHost != "" {
			tunPeerURIs = fmt.Sprintf("udp://%s:%d,tcp://%s:%d", pubHost, tunPort, pubHost, tunPort)
		}
		if !e.updateProgress(seq, 3, 74, "直连路由器配置加密隧道出口", "隧道服务已就绪，正在写入路由器「异地组网」加密通道...", "Step 3: 调用路由器 configure_plugin(native-remote-lan) 写入加密隧道参数", secretsList()...) {
			return
		}
		pluginCfg := map[string]any{
			"peer_uri":          tunPeerURIs,
			"network_name":      tunnelNetName,
			"network_secret":    string(tunnelSecretBytes),
			"auto_public_relay": false,
			"egress_enabled":    true,
			"exit_node_ip":      configuredExitIP,
			"enable_kcp_proxy":  true,
			"compression":       "none",
			"exit_label":        params.SlotLabel,
			"loopback_port":     vpsTunnelLoopbackPort,
		}
		cfgRes, cfgErr := e.callRouterMCPTool(step3Ctx, routerConn, "configure_plugin", map[string]any{
			"plugin_id":    "native-remote-lan",
			"config":       pluginCfg,
			"auto_restart": true,
		})
		if ctx.Err() != nil {
			return
		}
		if cfgErr != nil && isVPSLicenseOrAuthImportError(cfgErr) {
			e.updateProgress(seq, 3, 76, "直连路由器配置加密隧道出口", "检测到路由器尚未激活体验授权，正在自动领取 7 天体验并重试...", "Step 3: 静默补调 7 天体验授权后重试 configure_plugin", secretsList()...)
			if e.trySilentAutoClaimTrial(step3Ctx, routerConn.BaseURL, routerConn.Token) {
				if ctx.Err() != nil {
					return
				}
				cfgRes, cfgErr = e.callRouterMCPTool(step3Ctx, routerConn, "configure_plugin", map[string]any{
					"plugin_id":    "native-remote-lan",
					"config":       pluginCfg,
					"auto_restart": true,
				})
			}
		}
		if ctx.Err() != nil {
			return
		}
		if cfgErr != nil {
			errSummary := summarizeRedactedVPSError(cleanMCPToolErrorText("configure_plugin", cfgErr), 220, secretsList()...)
			failMsg := "写入路由器加密隧道配置失败"
			if errSummary != "" {
				failMsg = failMsg + "：" + errSummary
			}
			e.failRunWithCode(seq, 3, diagCode, "configure_tunnel_plugin_failed", failMsg, "configure_tunnel_plugin_failed", secretsList()...)
			return
		}
		// If native-remote-lan was installed but stopped, configure_plugin(auto_restart=true) does not start it;
		// explicitly start it via set_plugin_state so easytier-core ignites and exports the loopback slot.
		if cfgPayload := parseMCPStructuredPayload(cfgRes); cfgPayload != nil {
			restarted, hasRestarted := cfgPayload["restarted"].(bool)
			pluginRunning := false
			if pObj, ok := cfgPayload["plugin"].(map[string]any); ok {
				pluginRunning, _ = pObj["running"].(bool)
			}
			if hasRestarted && !restarted && !pluginRunning {
				e.updateProgress(seq, 3, 77, "直连路由器配置加密隧道出口", "检测到「异地组网」插件尚未启动，正在自动启动插件...", "Step 3: configure_plugin 返回 restarted=false，补调 set_plugin_state(start)", secretsList()...)
				_, startErr := e.callRouterMCPTool(step3Ctx, routerConn, "set_plugin_state", map[string]any{
					"plugin_id": "native-remote-lan",
					"action":    "start",
				})
				if ctx.Err() != nil {
					return
				}
				if startErr != nil {
					errSummary := summarizeRedactedVPSError(cleanMCPToolErrorText("set_plugin_state", startErr), 220, secretsList()...)
					failMsg := "启动路由器「异地组网」插件失败"
					if errSummary != "" {
						failMsg = failMsg + "：" + errSummary
					}
					e.failRunWithCode(seq, 3, diagCode, "start_tunnel_plugin_failed", failMsg, "start_tunnel_plugin_failed", secretsList()...)
					return
				}
			}
		}

		// Poll list_proxies for up to ~35s (24 attempts x 1.5s) until native-remote-lan restarts
		// easytier-core and exports the 127.0.0.1:15889 / slot_pin_native_remote_lan_egress_socks5 loopback slot.
		if !e.updateProgress(seq, 3, 78, "直连路由器配置加密隧道出口", "隧道配置已写入，正在等待路由器启动回环出口槽位（最多 35 秒）...", "Step 3: 轮询 list_proxies 等待 native-remote-lan 回环出口槽位就绪（最多 35 秒）", secretsList()...) {
			return
		}
		pollAttempts := e.deps.tunnelSlotPollMaxAttempts
		if pollAttempts <= 0 {
			pollAttempts = vpsTunnelSlotPollMaxAttempts
		}
		pollInterval := e.deps.tunnelSlotPollInterval
		if pollInterval <= 0 {
			pollInterval = vpsTunnelSlotPollInterval
		}
		exitIPCalibrated := hasExactMeshIP
	pollLoop:
		for attempt := 0; attempt < pollAttempts; attempt++ {
			if ctx.Err() != nil || step3Ctx.Err() != nil {
				break
			}
			// If setup.sh did not report a static mesh_ip (e.g. --dhcp allocated after peer join),
			// check manage_remote_lan(get_relay_status) to discover the actual online remote peer IP
			// and calibrate exit_node_ip automatically if it differs from our initial assumption.
			if !exitIPCalibrated {
				if stRes, stErr := e.callRouterMCPTool(step3Ctx, routerConn, "manage_remote_lan", map[string]any{
					"action": "get_relay_status",
				}); stErr == nil {
					if discoveredIP := extractOnlineRemoteTunnelExitIP(stRes); discoveredIP != "" {
						exitIPCalibrated = true
						if discoveredIP != configuredExitIP {
							e.updateProgress(seq, 3, 79, "直连路由器配置加密隧道出口", fmt.Sprintf("检测到对端实际虚拟 IP（%s），正在自动校准主出口...", discoveredIP), fmt.Sprintf("Step 3: 发现隧道远端实际虚拟 IP %s（原配置 %s），自动校准 exit_node_ip", discoveredIP, configuredExitIP), secretsList()...)
							if _, fixErr := e.callRouterMCPTool(step3Ctx, routerConn, "configure_plugin", map[string]any{
								"plugin_id":    "native-remote-lan",
								"config":       map[string]any{"exit_node_ip": discoveredIP},
								"auto_restart": true,
							}); fixErr == nil {
								configuredExitIP = discoveredIP
								// Wait one poll interval for native-remote-lan restart to take effect
								// instead of immediately reading a stale pre-restart list_proxies snapshot.
								select {
								case <-ctx.Done():
									return
								case <-step3Ctx.Done():
									break pollLoop
								case <-time.After(pollInterval):
								}
								if attempt < pollAttempts-1 {
									continue
								}
							}
						}
					}
				}
			}
			if listRes, listErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_proxies", map[string]any{}); listErr == nil {
				slotID = extractMatchingSlotIDByHostPort(listRes, "127.0.0.1", vpsTunnelLoopbackPort)
				if slotID != "" {
					e.updateProgress(seq, 3, 81, "直连路由器配置加密隧道出口", "已检测到路由器加密直连回环出口槽位就绪", fmt.Sprintf("Step 3: 第 %d 次轮询已定位回环出口槽位 %s", attempt+1, slotID), secretsList()...)
					break
				}
			}
			if attempt < pollAttempts-1 {
				select {
				case <-ctx.Done():
					return
				case <-step3Ctx.Done():
					break pollLoop
				case <-time.After(pollInterval):
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		if slotID == "" {
			tunnelProxyLine := fmt.Sprintf("socks5://127.0.0.1:%d#%s", vpsTunnelLoopbackPort, params.SlotLabel)
			var (
				importRes map[string]any
				impErr    error
			)
			for impAttempt := 0; impAttempt < 2; impAttempt++ {
				if ctx.Err() != nil {
					return
				}
				if step3Ctx.Err() != nil {
					impErr = step3Ctx.Err()
					break
				}
				importRes, impErr = e.callRouterMCPTool(step3Ctx, routerConn, "import_proxies", map[string]any{
					"lines":     tunnelProxyLine,
					"auto_test": false,
				})
				if ctx.Err() != nil {
					return
				}
				if impErr == nil {
					slotID = extractSlotIDFromMCPResult(importRes)
					break
				}
				// Guard against late plugin startup race: re-check list_proxies before failing or retrying.
				if listRes, listErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_proxies", map[string]any{}); listErr == nil {
					if lateSlot := extractMatchingSlotIDByHostPort(listRes, "127.0.0.1", vpsTunnelLoopbackPort); lateSlot != "" {
						slotID = lateSlot
						impErr = nil
						break
					}
				}
				if impAttempt == 0 && step3Ctx.Err() == nil {
					select {
					case <-ctx.Done():
						return
					case <-step3Ctx.Done():
					case <-time.After(pollInterval):
					}
					if listRes, listErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_proxies", map[string]any{}); listErr == nil {
						if lateSlot := extractMatchingSlotIDByHostPort(listRes, "127.0.0.1", vpsTunnelLoopbackPort); lateSlot != "" {
							slotID = lateSlot
							impErr = nil
							break
						}
					}
				}
			}
			if ctx.Err() != nil {
				return
			}
			if impErr != nil && isVPSPrivateLoopbackRejectedError(impErr) {
				e.failRunWithCode(seq, 3, diagCode, "tunnel_slot_not_supported",
					fmt.Sprintf("加密隧道已部署并写入路由器「异地组网」插件（127.0.0.1:%d），但当前路由器固件暂不支持通过 import_proxies 注册回环出口槽位；请升级路由器固件，或在高级选项中切换为「标准 HTTPS 固定出口」模式完成安全舱绑定", vpsTunnelLoopbackPort),
					"tunnel_slot_not_supported", secretsList()...)
				return
			}
			if impErr != nil {
				errSummary := summarizeRedactedVPSError(cleanMCPToolErrorText("import_proxies", impErr), 220, secretsList()...)
				failMsg := "写入路由器隧道出口槽位失败"
				if errSummary != "" {
					failMsg = failMsg + "：" + errSummary
				}
				e.failRunWithCode(seq, 3, diagCode, "import_proxies_failed", failMsg, "import_proxies_failed", secretsList()...)
				return
			}
		}
		if slotID != "" && !isPinnedTunnelSlotID(slotID) {
			// Guard against race where import_proxies fallback ran just before native-remote-lan
			// finished exporting slot_pin_native_remote_lan_*; prefer the plugin-managed pinned slot.
			if listRes, listErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_proxies", map[string]any{}); listErr == nil {
				if pinSlot := extractPinnedTunnelSlotID(listRes); pinSlot != "" {
					e.updateProgress(seq, 3, 82, "直连路由器配置加密隧道出口", "已检测到托管固定出口槽位，正在自动切换绑定...", fmt.Sprintf("Step 3: 检测到迟到的托管固定出口槽位 %s，替代回退槽位 %s", pinSlot, slotID), secretsList()...)
					slotID = pinSlot
				}
			}
		}
		if slotID == "" {
			slotID = params.SlotLabel
		}
	} else {
		credFile := vpsDefaultCredFile
		if depReport.Egress != nil {
			cand := strings.TrimSpace(depReport.Egress.CredFile)
			if vpsCredPathRe.MatchString(cand) && !strings.Contains(cand, "..") {
				credFile = cand
			}
		}
		if !e.updateProgress(seq, 2, 68, step2Title, "出口服务部署完成，正在安全读取节点凭据（仅内存）...", "Step 2: 出口服务已就绪，正在内存读取导入串", secretsList()...) {
			step2Cancel()
			return
		}

		readCmd := fmt.Sprintf(`if [ "$(id -u)" -eq 0 ]; then cat '%s'; else sudo -n cat '%s'; fi`, credFile, credFile)
		rawURIStr, readStderr, readErr := runner.Run(step2Ctx, readCmd)
		step2Cancel()
		if ctx.Err() != nil {
			return
		}
		if readErr != nil {
			e.failRun(seq, 2, diagCode, "读取主机生成的出口凭据文件失败", readErr.Error()+" "+readStderr, secretsList()...)
			return
		}

		rawURIStr = strings.TrimSpace(rawURIStr)
		uriBytes = []byte(rawURIStr)
		proxyLine, extractedPass, parseErr := convertImportURIToProxyLine(rawURIStr, params.SlotLabel)
		rawURIStr = "" // drop extra reference promptly
		if len(extractedPass) > 0 {
			proxyPassBytes = []byte(extractedPass)
			extractedPass = ""
		}
		if parseErr != nil {
			e.failRun(seq, 2, diagCode, "解析主机出口导入串失败", parseErr.Error(), secretsList()...)
			return
		}
		defer func() { proxyLine = "" }()

		// -------------------- Step 3: Import to Router + Probe + Bind --------------------
		if !e.updateProgress(seq, 3, 76, "直连路由器写入独立出口槽位", "正在将云服务器写入路由器专属出口槽位...", "Step 3: 调用路由器 import_proxies 写入独立出口槽位", secretsList()...) {
			return
		}

		importRes, impErr := e.callRouterMCPTool(step3Ctx, routerConn, "import_proxies", map[string]any{
			"lines":     proxyLine,
			"auto_test": false,
		})
		if ctx.Err() != nil {
			proxyLine = ""
			return
		}
		if impErr != nil && isVPSLicenseOrAuthImportError(impErr) {
			e.updateProgress(seq, 3, 78, "直连路由器写入独立出口槽位", "检测到路由器尚未激活体验授权，正在自动领取 7 天体验并重试写入...", "Step 3: 检测到未激活/授权提示，静默补调一次 7 天体验授权", secretsList()...)
			if e.trySilentAutoClaimTrial(step3Ctx, routerConn.BaseURL, routerConn.Token) {
				if ctx.Err() != nil {
					proxyLine = ""
					return
				}
				importRes, impErr = e.callRouterMCPTool(step3Ctx, routerConn, "import_proxies", map[string]any{
					"lines":     proxyLine,
					"auto_test": false,
				})
				if impErr == nil {
					e.updateProgress(seq, 3, 81, "直连路由器写入独立出口槽位", "已自动激活 7 天体验授权并写入出口槽位", "Step 3: 静默领取体验授权成功，import_proxies 重试通过", secretsList()...)
				}
			}
		}
		// v1.14.5: When ForceReinstall is true and import_proxies rejects duplicate IP,
		// automatically locate and delete old same-IP slot(s) via list_proxies + delete_proxy, then retry import.
		if impErr != nil && params.ForceReinstall && isVPSDuplicateProxyError(impErr) {
			e.updateProgress(seq, 3, 79, "直连路由器写入独立出口槽位", "检测到路由器已存在同 IP 旧槽位，正在自动清理旧槽位并写入新凭据...", "Step 3: 覆盖重接命中重复 IP 拦截，正在通过 list_proxies + delete_proxy 替换旧槽位", secretsList()...)
			var parsedHost string
			if pu, puErr := url.Parse(proxyLine); puErr == nil && pu != nil {
				parsedHost = pu.Hostname()
			}
			listRes, listErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_proxies", map[string]any{})
			if ctx.Err() != nil {
				proxyLine = ""
				return
			}
			if listErr == nil {
				oldIDs := extractMatchingSlotIDsByHost(listRes, params.Host, summary.PublicIP, parsedHost)
				deletedAny := false
				var delErr error
				for _, oldID := range oldIDs {
					_, dErr := e.callRouterMCPTool(step3Ctx, routerConn, "delete_proxy", map[string]any{
						"slot_id": oldID,
					})
					if ctx.Err() != nil {
						proxyLine = ""
						return
					}
					if dErr != nil {
						delErr = dErr
						break
					}
					deletedAny = true
				}
				if deletedAny && delErr == nil {
					importRes, impErr = e.callRouterMCPTool(step3Ctx, routerConn, "import_proxies", map[string]any{
						"lines":     proxyLine,
						"auto_test": false,
					})
					if impErr == nil {
						e.updateProgress(seq, 3, 82, "直连路由器写入独立出口槽位", "已自动替换旧同 IP 槽位并写入新凭据", "Step 3: 已清理旧同 IP 槽位并重新写入新凭据成功", secretsList()...)
					}
				} else if delErr != nil {
					cleanDel := summarizeRedactedVPSError(cleanMCPToolErrorText("delete_proxy", delErr), 200, secretsList()...)
					impErr = fmt.Errorf("自动替换同 IP 旧槽位失败：%s", cleanDel)
				}
			}
		}
		proxyLine = ""
		if ctx.Err() != nil {
			return
		}
		if impErr != nil {
			errSummary := summarizeRedactedVPSError(cleanMCPToolErrorText("import_proxies", impErr), 220, secretsList()...)
			failMsg := "写入路由器独立出口槽位失败"
			if errSummary != "" {
				failMsg = failMsg + "：" + errSummary
			}
			e.failRunWithCode(seq, 3, diagCode, "import_proxies_failed", failMsg, "import_proxies_failed", secretsList()...)
			return
		}
		slotID = extractSlotIDFromMCPResult(importRes)
		if slotID == "" {
			slotID = params.SlotLabel
		}
	}

	if !e.updateProgress(seq, 3, 84, "直连路由器写入独立出口槽位", "正在触发路由器探活检测出口地区与延迟...", fmt.Sprintf("已写入独立槽位 %s，正在探活测速", slotID), secretsList()...) {
		return
	}
	_, testErr := e.callRouterMCPTool(step3Ctx, routerConn, "test_proxies", map[string]any{
		"slot_id": slotID,
		"mode":    "geo",
		"all":     false,
	})
	if ctx.Err() != nil {
		return
	}
	if testErr != nil {
		probeFailMsg := "路由器线路探活失败，请检查主机防火墙与 443 端口"
		if params.Mode == "tunnel" {
			probeFailMsg = "路由器线路探活失败，请检查主机防火墙与 11010（TCP/UDP）端口"
		}
		e.failRun(seq, 3, diagCode, probeFailMsg, testErr.Error(), secretsList()...)
		return
	}

	boundIP := ""
	if params.BindThisDevice {
		if !e.updateProgress(seq, 3, 90, "直连路由器写入独立出口槽位", "正在匹配本机局域网 IP 并独占绑定该槽位...", "正在查询局域网设备并绑定本机", secretsList()...) {
			return
		}
		devRes, devErr := e.callRouterMCPTool(step3Ctx, routerConn, "list_devices", map[string]any{})
		if ctx.Err() != nil {
			return
		}
		if devErr != nil {
			e.failRun(seq, 3, diagCode, "查询路由器局域网设备列表失败", devErr.Error(), secretsList()...)
			return
		}
		localIP := e.deps.detectLocalLANIP(routerConn.RouterIP)
		matchedIP := matchLocalDeviceInMCPResult(devRes, localIP)
		if matchedIP == "" {
			matchedIP = localIP
		}
		if matchedIP == "" {
			e.failRun(seq, 3, diagCode, "未能识别本机局域网 IP，请在路由器后台手动绑定槽位 "+slotID, "local_lan_ip_not_found", secretsList()...)
			return
		}
		_, bindErr := e.callRouterMCPTool(step3Ctx, routerConn, "bind_device", map[string]any{
			"device":       matchedIP,
			"slot_id":      slotID,
			"mode":         "cn_whitelist",
			"allow_shared": false,
		})
		if ctx.Err() != nil {
			return
		}
		if bindErr != nil {
			e.failRun(seq, 3, diagCode, "将本机独占绑定到新槽位失败", bindErr.Error(), secretsList()...)
			return
		}
		boundIP = matchedIP
	}

	// -------------------- Step 4: Verify Exit Profile & Light Up AI Vault --------------------
	if !e.updateProgress(seq, 4, 95, "点亮 AI 安全舱", "正在校验路由器出口画像（ready + fixed_residential）...", "Step 4: 正在核验 /api/ext/exit-profile", secretsList()...) {
		return
	}

	epMaxAttempts := e.deps.exitProfileMaxAttempts
	if epMaxAttempts <= 0 {
		epMaxAttempts = vpsExitProfilePollMaxAttempts
	}
	var epRes ExitProfileFetchResult
	for attempt := 0; attempt < epMaxAttempts; attempt++ {
		if ctx.Err() != nil {
			return
		}
		epRes = e.deps.fetchExitProfile(ctx, routerConn.BaseURL, routerConn.Token)
		if epRes.OK && epRes.Profile != nil && epRes.Profile.Ready && epRes.Profile.FixedResidential {
			break
		}
		// In tunnel mode, if we previously fell back to a non-pinned 127.0.0.1 slot and
		// /api/ext/exit-profile rejects it as non-fixed/shared, check whether native-remote-lan
		// has now finished exporting slot_pin_native_remote_lan_* and auto-rebind to it.
		if params.Mode == "tunnel" && !isPinnedTunnelSlotID(slotID) && (epRes.Profile == nil || !epRes.Profile.FixedResidential) {
			rebound := false
			rebindCtx, rebindCancel := context.WithTimeout(ctx, 10*time.Second)
			if listRes, listErr := e.callRouterMCPTool(rebindCtx, routerConn, "list_proxies", map[string]any{}); listErr == nil {
				if pinSlot := extractPinnedTunnelSlotID(listRes); pinSlot != "" && pinSlot != slotID {
					e.updateProgress(seq, 4, 96, "点亮 AI 安全舱", "已检测到加密直连托管固定出口槽位上线，正在自动改绑并重新校验...", fmt.Sprintf("Step 4: 检测到托管固定出口槽位 %s，自动从回退槽位 %s 改绑", pinSlot, slotID), secretsList()...)
					_, _ = e.callRouterMCPTool(rebindCtx, routerConn, "test_proxies", map[string]any{
						"slot_id": pinSlot,
						"mode":    "geo",
						"all":     false,
					})
					if params.BindThisDevice && boundIP != "" {
						if _, rebindErr := e.callRouterMCPTool(rebindCtx, routerConn, "bind_device", map[string]any{
							"device":       boundIP,
							"slot_id":      pinSlot,
							"mode":         "cn_whitelist",
							"allow_shared": false,
						}); rebindErr == nil {
							slotID = pinSlot
							rebound = true
						}
					} else {
						slotID = pinSlot
						rebound = true
					}
				}
			}
			rebindCancel()
			if rebound && attempt == epMaxAttempts-1 {
				if e.deps.exitProfileRetry > 0 {
					select {
					case <-ctx.Done():
						return
					case <-time.After(e.deps.exitProfileRetry):
					}
				}
				if ctx.Err() != nil {
					return
				}
				epRes = e.deps.fetchExitProfile(ctx, routerConn.BaseURL, routerConn.Token)
				if epRes.OK && epRes.Profile != nil && epRes.Profile.Ready && epRes.Profile.FixedResidential {
					break
				}
			}
		}
		if attempt < epMaxAttempts-1 && e.deps.exitProfileRetry > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(e.deps.exitProfileRetry):
			}
		}
	}

	if !epRes.OK || epRes.Profile == nil || !epRes.Profile.Ready || !epRes.Profile.FixedResidential {
		reason := "出口已写入，但安全舱出口画像尚未满足固定云出口就绪条件（ready=true, fixed_residential=true）"
		epSlotID := ""
		epSource := ""
		if epRes.Profile != nil {
			epSlotID = strings.TrimSpace(epRes.Profile.SlotID)
			epSource = strings.TrimSpace(epRes.Profile.Source)
			if epRes.Profile.Reason != "" {
				reason = reason + "：" + epRes.Profile.Reason
			} else if epRes.Profile.BlockReason != "" {
				reason = reason + "：" + epRes.Profile.BlockReason
			}
		} else if epRes.Message != "" {
			reason = reason + "：" + epRes.Message
		}
		diagSlotID := nonEmpty(epSlotID, slotID)
		if diagSlotID == "" {
			diagSlotID = "none"
		}
		diagSource := nonEmpty(epSource, epRes.Source)
		if diagSource == "" {
			diagSource = "none"
		}
		diagBoundIP := strings.TrimSpace(boundIP)
		if diagBoundIP == "" {
			diagBoundIP = "none"
		}
		errDetail := fmt.Sprintf("exit_profile_not_ready (slot_id=%s, source=%s, bound_ip=%s)", diagSlotID, diagSource, diagBoundIP)
		e.failRun(seq, 4, diagCode, reason, errDetail, secretsList()...)
		return
	}

	ep := epRes.Profile
	res := &OnboardVPSResult{
		SlotID:           nonEmpty(ep.SlotID, slotID),
		SlotLabel:        nonEmpty(ep.SlotLabel, params.SlotLabel),
		ExitIP:           nonEmpty(ep.ExitIP, summary.PublicIP),
		CountryName:      nonEmpty(ep.CountryName, summary.Country),
		City:             nonEmpty(ep.City, summary.City),
		IANATimezone:     ep.IANATimezone,
		BoundDeviceIP:    boundIP,
		ExitProfileReady: ep.Ready,
		FixedResidential: ep.FixedResidential,
		DiagCode:         diagCode,
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.isActiveLocked(seq) {
		return
	}
	e.status.OK = true
	e.status.State = vpsWizardStateDone
	e.status.Step = vpsWizardTotalSteps
	e.status.TotalSteps = vpsWizardTotalSteps
	e.status.StepTitle = "接入完成 · 安全舱已点亮"
	e.status.ProgressPct = 100
	e.status.Result = res
	if diagCode != "" {
		e.status.DiagCode = diagCode
	}
	locText := strings.TrimSpace(strings.Join(nonEmptySlice(res.CountryName, res.City), " · "))
	e.status.Message = sanitizeVPSText(fmt.Sprintf("云服务器已接入并点亮安全舱：%s（%s）", nonEmpty(locText, res.ExitIP), nonEmpty(res.IANATimezone, "时区已同步")), secretsList()...)
	e.appendLogLocked(fmt.Sprintf("接入成功：槽位 %s · 出口 %s · 时区 %s", res.SlotID, res.ExitIP, res.IANATimezone), secretsList()...)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
}

// -----------------------------------------------------------------------------
// SSH Dialer & setup.sh JSON_REPORT / cairntransit:// Parsers
// -----------------------------------------------------------------------------

func defaultDialVPSSSH(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte, timeout time.Duration) (vpsSSHRunner, error) {
	var authMethods []ssh.AuthMethod
	if authType == "key" {
		signer, err := ssh.ParsePrivateKey(privateKey)
		if err != nil {
			return nil, fmt.Errorf("解析 SSH 私钥失败：%w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	} else {
		pw := string(password)
		authMethods = append(authMethods, ssh.Password(pw))
		authMethods = append(authMethods, ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			ans := make([]string, len(questions))
			for i := range questions {
				ans[i] = pw
			}
			return ans, nil
		}))
	}

	cfg := &ssh.ClientConfig{
		User:            username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         timeout,
	}

	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	dialer := &net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	_ = rawConn.SetDeadline(time.Now().Add(timeout))
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, cfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	return newRealVPSSSHRunner(ssh.NewClient(c, chans, reqs), rawConn), nil
}

type setupJSONReport struct {
	Mode        string  `json:"mode"`
	OK          bool    `json:"ok"`
	DiagCode    string  `json:"diag_code"`
	ErrorCode   string  `json:"error_code"`
	ErrorDetail string  `json:"error_detail"`
	ErrorHint   string  `json:"error_hint"`
	PublicIP    string  `json:"public_ip"`
	Country     string  `json:"country"`
	City        string  `json:"city"`
	ASN         string  `json:"asn"`
	Org         string  `json:"org"`
	Virt        string  `json:"virt"`
	OS          string  `json:"os"`
	Arch        string  `json:"arch"`
	RAMTotalMB  float64 `json:"ram_total_mb"`
	RAMAvailMB  float64 `json:"ram_avail_mb"`
	DiskFreeGB  float64 `json:"disk_free_gb"`
	Port443Free bool    `json:"port_443_free"`
	AIEndpoints struct {
		OpenAI struct {
			HTTPCode int  `json:"http_code"`
			IPOK     bool `json:"ip_ok"`
		} `json:"openai"`
		Anthropic struct {
			HTTPCode int  `json:"http_code"`
			IPOK     bool `json:"ip_ok"`
		} `json:"anthropic"`
		XAI struct {
			HTTPCode int  `json:"http_code"`
			IPOK     bool `json:"ip_ok"`
		} `json:"xai"`
	} `json:"ai_endpoints"`
	Egress *struct {
		OK       bool   `json:"ok"`
		Port     int    `json:"port"`
		CredFile string `json:"cred_file"`
	} `json:"egress"`
	Tunnel *struct {
		OK               bool   `json:"ok"`
		Service          string `json:"service"`
		Port             int    `json:"port"`
		RPCPort          int    `json:"rpc_port"`
		TCPListen        bool   `json:"tcp_listen"`
		UDPListen        bool   `json:"udp_listen"`
		RPCListen        bool   `json:"rpc_listen"`
		MeshIP           string `json:"mesh_ip"`
		VirtualIP        string `json:"virtual_ip"`
		ExitNodeIP       string `json:"exit_node_ip"`
		PeerURIs         string `json:"peer_uris"`
		BBR              bool   `json:"bbr"`
		Compression      string `json:"compression"`
		ExitNode         bool   `json:"exit_node"`
		RetiredLegacy443 bool   `json:"retired_legacy_443"`
		PublicIP         string `json:"public_ip"`
	} `json:"tunnel"`
}

func parseSetupJSONReport(stdout string) (setupJSONReport, bool, error) {
	var lastLine string
	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "JSON_REPORT=") {
			lastLine = strings.TrimPrefix(trimmed, "JSON_REPORT=")
		}
	}
	if lastLine == "" {
		return setupJSONReport{}, false, nil
	}
	var rep setupJSONReport
	if err := json.Unmarshal([]byte(lastLine), &rep); err != nil {
		return setupJSONReport{}, false, fmt.Errorf("解析 JSON_REPORT 失败: %s", sanitizeVPSText(err.Error()))
	}
	return rep, true, nil
}

func extractCRNVCode(s string) string {
	return vpsDiagCodeRe.FindString(s)
}

func buildVPSCheckSummary(rep setupJSONReport) *OnboardVPSCheckSummary {
	return &OnboardVPSCheckSummary{
		PublicIP:    strings.TrimSpace(rep.PublicIP),
		Country:     strings.TrimSpace(rep.Country),
		City:        strings.TrimSpace(rep.City),
		ASN:         strings.TrimSpace(rep.ASN),
		Org:         strings.TrimSpace(rep.Org),
		Virt:        strings.TrimSpace(rep.Virt),
		OS:          strings.TrimSpace(rep.OS),
		Arch:        strings.TrimSpace(rep.Arch),
		RAMTotalMB:  rep.RAMTotalMB,
		RAMAvailMB:  rep.RAMAvailMB,
		DiskFreeGB:  rep.DiskFreeGB,
		Port443Free: rep.Port443Free,
		OpenAIOK:    rep.AIEndpoints.OpenAI.IPOK,
		AnthropicOK: rep.AIEndpoints.Anthropic.IPOK,
		XAIOK:       rep.AIEndpoints.XAI.IPOK,
	}
}

func humanizeVPSCheckFailure(rep setupJSONReport, runErr error, stderr string, parseErr error) string {
	if rep.ErrorCode != "" {
		return fmt.Sprintf("主机只读验货未通过（%s）", rep.ErrorCode)
	}
	if rep.ErrorHint != "" {
		return fmt.Sprintf("主机只读验货未通过：%s", rep.ErrorHint)
	}
	if rep.ErrorDetail != "" {
		return fmt.Sprintf("主机只读验货未通过：%s", rep.ErrorDetail)
	}
	if parseErr != nil {
		return fmt.Sprintf("主机只读验货报告解析失败：%s", parseErr.Error())
	}
	if runErr != nil {
		return "主机只读验货执行失败，请确认目标为 Debian/Ubuntu Linux 主机"
	}
	if strings.TrimSpace(stderr) != "" {
		return "主机只读验货未返回有效 JSON_REPORT"
	}
	return "主机只读验货未通过"
}

func isVPSSSHDisconnectErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(err.Error()))
	return low == "eof" ||
		strings.Contains(low, "unexpected eof") ||
		strings.Contains(low, "connection reset") ||
		strings.Contains(low, "broken pipe") ||
		strings.Contains(low, "use of closed network connection")
}

func humanizeVPSDeployFailure(rep setupJSONReport, runErr error, stderr string, parseErr error) string {
	if rep.ErrorHint != "" {
		if rep.ErrorCode != "" {
			return fmt.Sprintf("自动部署失败（%s）：%s", rep.ErrorCode, rep.ErrorHint)
		}
		return fmt.Sprintf("自动部署失败：%s", rep.ErrorHint)
	}
	if rep.ErrorCode != "" {
		return fmt.Sprintf("自动部署失败（%s）", rep.ErrorCode)
	}
	if rep.ErrorDetail != "" {
		return fmt.Sprintf("自动部署失败：%s", rep.ErrorDetail)
	}
	if parseErr != nil {
		return fmt.Sprintf("自动部署报告解析失败：%s", parseErr.Error())
	}
	if isVPSSSHDisconnectErr(runErr) {
		return "SSH 连接在部署途中意外断开（若本机正经由该云服务器上网，重启出口服务会切断自身连接，请先在路由器将该设备临时切为直连后重试）"
	}
	if runErr != nil {
		return "免 Docker 自动部署执行失败，请确认账号具备 root 或免密 sudo 权限"
	}
	if strings.TrimSpace(stderr) != "" {
		return "免 Docker 自动部署未返回成功报告"
	}
	return "免 Docker 自动部署失败"
}

type cairnTransitPayload struct {
	Version      int    `json:"v"`
	Label        string `json:"label"`
	Protocol     string `json:"protocol"`
	Address      string `json:"address"`
	Port         int    `json:"port"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	TLSPinSHA256 string `json:"tls_pin_sha256"`
}

// convertImportURIToProxyLine converts a cairntransit://v1/... or standard proxy URI
// into a standard proxy line suitable for router MCP import_proxies (with #slotLabel).
// Returns (proxyLine, extractedPassword, error).
func convertImportURIToProxyLine(rawContent, slotLabel string) (string, string, error) {
	var targetLine string
	for _, line := range strings.Split(rawContent, "\n") {
		tl := strings.TrimSpace(line)
		if tl == "" || strings.HasPrefix(tl, "#") {
			continue
		}
		if strings.HasPrefix(tl, "cairntransit://v1/") ||
			strings.HasPrefix(tl, "https://") ||
			strings.HasPrefix(tl, "http://") ||
			strings.HasPrefix(tl, "socks5://") {
			targetLine = tl
			break
		}
	}
	if targetLine == "" {
		return "", "", errors.New("未在凭据文件中找到有效的导入串")
	}

	label := sanitizeVPSSlotLabel(slotLabel)
	if strings.HasPrefix(targetLine, "cairntransit://v1/") {
		b64 := strings.TrimPrefix(targetLine, "cairntransit://v1/")
		decoded, err := base64.RawURLEncoding.DecodeString(b64)
		if err != nil {
			decoded, err = base64.URLEncoding.DecodeString(b64)
		}
		if err != nil {
			decoded, err = base64.StdEncoding.DecodeString(b64)
		}
		if err != nil {
			return "", "", errors.New("导入串 Base64 解码失败")
		}
		defer zeroBytes(decoded)

		var p cairnTransitPayload
		if err := json.Unmarshal(decoded, &p); err != nil {
			return "", "", errors.New("导入串 JSON 解析失败")
		}
		proto := strings.ToLower(strings.TrimSpace(p.Protocol))
		if proto == "" {
			proto = "https"
		}
		if proto != "https" && proto != "http" && proto != "socks5" {
			return "", "", fmt.Errorf("不支持的代理协议：%s", proto)
		}
		addr := strings.TrimSpace(p.Address)
		if addr == "" || p.Port <= 0 || p.Port > 65535 {
			return "", "", errors.New("导入串缺少有效地址或端口")
		}
		if label == "" {
			label = sanitizeVPSSlotLabel(p.Label)
		}
		if label == "" {
			label = "Static-VPS-" + addr
		}
		u := &url.URL{
			Scheme: proto,
			Host:   net.JoinHostPort(addr, fmt.Sprintf("%d", p.Port)),
		}
		if p.Username != "" || p.Password != "" {
			u.User = url.UserPassword(p.Username, p.Password)
		}
		if proto == "https" && strings.TrimSpace(p.TLSPinSHA256) != "" {
			q := url.Values{}
			q.Set("tls_pin_sha256", strings.TrimSpace(p.TLSPinSHA256))
			u.RawQuery = q.Encode()
		}
		u.Fragment = label
		return u.String(), p.Password, nil
	}

	u, err := url.Parse(targetLine)
	if err != nil || u.Host == "" {
		return "", "", errors.New("标准代理 URI 格式不正确")
	}
	pw := ""
	if u.User != nil {
		pw, _ = u.User.Password()
	}
	if label != "" {
		u.Fragment = label
	}
	return u.String(), pw, nil
}

// -----------------------------------------------------------------------------
// Router Pairing & MCP JSON-RPC Helpers
// -----------------------------------------------------------------------------

func resolveVPSRouterConn(app *AppController, pairingPath string) (vpsRouterConnInfo, error) {
	if app != nil {
		ip, port, creds := app.getRouterConnSnapshot()
		if creds != nil && strings.TrimSpace(creds.McpToken) != "" {
			base := RouterBaseURL(ip, port)
			if lb := loopbackBaseFromBusURL(creds.BusURL); lb != "" {
				base = lb
			}
			mcpURL := strings.TrimSpace(creds.McpURL)
			if mcpURL == "" {
				mcpURL = strings.TrimRight(base, "/") + DefaultMcpPath
			}
			return vpsRouterConnInfo{
				BaseURL:  strings.TrimRight(base, "/"),
				McpURL:   mcpURL,
				Token:    strings.TrimSpace(creds.McpToken),
				RouterIP: ip,
			}, nil
		}
	}
	if strings.TrimSpace(pairingPath) == "" {
		pairingPath = GetPairingCachePath()
	}
	cached, err := ReadPairingCacheAt(pairingPath)
	if err != nil || cached == nil || strings.TrimSpace(cached.McpToken) == "" {
		return vpsRouterConnInfo{}, errors.New("未检测到已配对的路由器凭据")
	}
	base := RouterBaseURL(cached.RouterIP, cached.RouterPort)
	if lb := loopbackBaseFromBusURL(cached.BusURL); lb != "" {
		base = lb
	}
	mcpURL := strings.TrimSpace(cached.McpURL)
	if mcpURL == "" {
		mcpURL = strings.TrimRight(base, "/") + DefaultMcpPath
	}
	return vpsRouterConnInfo{
		BaseURL:  strings.TrimRight(base, "/"),
		McpURL:   mcpURL,
		Token:    strings.TrimSpace(cached.McpToken),
		RouterIP: cached.RouterIP,
	}, nil
}

func (e *OnboardVPSWizardEngine) callRouterMCPTool(ctx context.Context, conn vpsRouterConnInfo, toolName string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      time.Now().UnixNano(),
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	defer zeroBytes(bodyBytes)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, conn.McpURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("路由器 MCP %s 返回 HTTP %d", toolName, resp.StatusCode)
	}

	var rpcResp struct {
		Result map[string]any `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(respRaw, &rpcResp); err != nil {
		return nil, fmt.Errorf("解析路由器 MCP %s 响应失败", toolName)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("路由器 MCP %s 错误：%s", toolName, rpcResp.Error.Message)
	}
	if isErr, _ := rpcResp.Result["isError"].(bool); isErr {
		return nil, fmt.Errorf("路由器 MCP %s 执行失败：%s", toolName, extractMCPTextMessage(rpcResp.Result))
	}
	return rpcResp.Result, nil
}

func extractMCPTextMessage(res map[string]any) string {
	if res == nil {
		return ""
	}
	if content, ok := res["content"].([]any); ok {
		for _, item := range content {
			if m, ok := item.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok && strings.TrimSpace(txt) != "" {
					return strings.TrimSpace(txt)
				}
			}
		}
	}
	return ""
}

func parseMCPStructuredPayload(res map[string]any) map[string]any {
	if res == nil {
		return nil
	}
	if sc, ok := res["structuredContent"].(map[string]any); ok && len(sc) > 0 {
		return sc
	}
	if txt := extractMCPTextMessage(res); txt != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(txt), &parsed); err == nil {
			return parsed
		}
	}
	return res
}

func extractSlotIDFromMCPResult(res map[string]any) string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return ""
	}
	for _, k := range []string{"slot_id", "id"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	for _, listKey := range []string{"new_proxies", "slots", "imported", "items", "proxies"} {
		if arr, ok := m[listKey].([]any); ok && len(arr) > 0 {
			if first, ok := arr[0].(map[string]any); ok {
				for _, k := range []string{"slot_id", "id"} {
					if v, ok := first[k].(string); ok && strings.TrimSpace(v) != "" {
						return strings.TrimSpace(v)
					}
				}
			}
		}
	}
	return ""
}

func matchLocalDeviceInMCPResult(res map[string]any, localIP string) string {
	m := parseMCPStructuredPayload(res)
	if m == nil {
		return ""
	}
	var list []any
	for _, key := range []string{"devices", "items", "clients"} {
		if arr, ok := m[key].([]any); ok {
			list = arr
			break
		}
	}
	if localIP != "" {
		for _, item := range list {
			if dm, ok := item.(map[string]any); ok {
				for _, k := range []string{"ip", "ip_addr", "address"} {
					if v, ok := dm[k].(string); ok && strings.TrimSpace(v) == localIP {
						return localIP
					}
				}
			}
		}
	}
	return ""
}

func detectLocalIPForRouter(routerIP string) string {
	target := strings.TrimSpace(routerIP)
	if target == "" {
		target = DefaultRouterIP
	}
	if conn, err := net.DialTimeout("udp4", net.JoinHostPort(target, "80"), 500*time.Millisecond); err == nil {
		defer conn.Close()
		if udpAddr, ok := conn.LocalAddr().(*net.UDPAddr); ok && udpAddr.IP != nil {
			if v4 := udpAddr.IP.To4(); v4 != nil && !v4.IsLoopback() {
				return v4.String()
			}
		}
	}
	return ""
}

func nonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func nonEmptySlice(vals ...string) []string {
	var out []string
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// -----------------------------------------------------------------------------
// WebPanel HTTP Handlers (strict 127.0.0.1 same-origin protected)
// -----------------------------------------------------------------------------

func (wp *WebPanelServer) vpsWizardEngine() *OnboardVPSWizardEngine {
	wp.vpsWizardOnce.Do(func() {
		if wp.vpsWizard == nil {
			wp.vpsWizard = NewOnboardVPSWizardEngine(wp.app)
		}
		wp.vpsWizard.SetCredCache(wp.sharedVPSSSHCredCache())
	})
	return wp.vpsWizard
}

func (wp *WebPanelServer) handleOnboardVPSStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardVPSStartRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 128*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	defer zeroBytes(raw)
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}

	st, alreadyRunning, valErr := wp.vpsWizardEngine().Start(req)
	req.Password = ""
	req.PrivateKey = ""
	if valErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": valErr.Error()})
		return
	}
	if alreadyRunning {
		writeJSON(w, http.StatusConflict, st)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardVPSStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	writeJSON(w, http.StatusOK, wp.vpsWizardEngine().Status())
}

func (wp *WebPanelServer) handleOnboardVPSCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	writeJSON(w, http.StatusOK, wp.vpsWizardEngine().Cancel())
}
