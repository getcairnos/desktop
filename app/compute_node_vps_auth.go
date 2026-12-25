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
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cairnhelper/internal/computecore"
)

const (
	computeVPSAuthStateIdle           = "idle"
	computeVPSAuthStateStarting       = "starting"
	computeVPSAuthStateWaitingBrowser = "waiting_browser"
	computeVPSAuthStateReloading      = "reloading"
	computeVPSAuthStateDone           = "done"
	computeVPSAuthStateError          = "error"

	computeVPSAuthMaxLogs       = 80
	computeVPSAuthDefaultTO     = 300 * time.Second
	computeVPSAuthVerifyTimeout = 15 * time.Second
	computeVPSAuthReloadTimeout = 15 * time.Second
	computeVPSAuthMaxCodeLen    = 2048
	computeVPSAuthMaxTunnelConn = 32
)

var (
	computeVPSAuthHTTPSRe      = regexp.MustCompile(`https://[^\s"'<>` + "`" + `\)\]]+`)
	computeVPSAuthDeviceCodeRe = regexp.MustCompile(`\b([A-Z0-9]{4}-[A-Z0-9]{4})\b`)

	computeVPSAuthAllowedDomains = []string{
		"accounts.google.com",
		"oauth2.googleapis.com",
		"claude.ai",
		"console.anthropic.com",
		"anthropic.com",
		"auth.openai.com",
		"chatgpt.com",
		"openai.com",
		"platform.openai.com",
	}

	computeVPSAuthCLILabels = map[string]string{
		"claude": "Claude Code",
		"codex":  "Codex CLI",
		"gemini": "Gemini CLI",
	}
)

// ComputeNodeVPSAuthStartRequest is the JSON payload for POST /api/compute-node/vps/auth/start.
// Host/Port/Username/Password are optional when reusing the in-memory connection from a recent deploy.
// Password is kept strictly in memory, wiped immediately after SSH dial, and never logged or persisted.
type ComputeNodeVPSAuthStartRequest struct {
	CLI      string `json:"cli"`
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitempty"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// ComputeNodeVPSAuthSubmitCodeRequest is the JSON payload for POST /api/compute-node/vps/auth/submit-code.
// Code is written directly to the active SSH stdin, wiped immediately, and never logged or persisted.
type ComputeNodeVPSAuthSubmitCodeRequest struct {
	Code string `json:"code"`
}

// ComputeNodeVPSAuthStatus is returned by GET /api/compute-node/vps/auth/status.
type ComputeNodeVPSAuthStatus struct {
	OK             bool     `json:"ok"`
	State          string   `json:"state"`
	CLI            string   `json:"cli,omitempty"`
	CLILabel       string   `json:"cli_label,omitempty"`
	AuthURL        string   `json:"auth_url,omitempty"`
	DeviceCode     string   `json:"device_code,omitempty"`
	NeedsCodeInput bool     `json:"needs_code_input"`
	CallbackPort   int      `json:"callback_port,omitempty"`
	TunnelActive   bool     `json:"tunnel_active"`
	OpenedInVault  bool     `json:"opened_in_vault"`
	VaultName      string   `json:"vault_name,omitempty"`
	BrowserNote    string   `json:"browser_note,omitempty"`
	Message        string   `json:"message"`
	Logs           []string `json:"logs"`
	AuthorizedCLIs []string `json:"authorized_clis"`
	HasCachedConn  bool     `json:"has_cached_conn"`
	ErrorCode      string   `json:"error_code,omitempty"`
	ErrorDetail    string   `json:"error_detail,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type computeNodeVPSAuthDeps struct {
	dialSSH           func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error)
	getRouterConn     func() (vpsRouterConnInfo, error)
	openAuthURL       func(ctx context.Context, authURL string) (openedInVault bool, vaultName string, note string)
	httpClient        *http.Client
	sshDialTimeout    time.Duration
	authTimeout       time.Duration
	reloadTimeout     time.Duration
	nowFn             func() time.Time
	listenLoopbackTCP func(port int) (net.Listener, error)
}

// ComputeNodeVPSAuthEngine orchestrates one-click headless OAuth authorization for official AI CLIs
// running on a remote Linux VPS, with automatic 127.0.0.1 SSH callback tunneling, AI Vault browser
// launching, optional stdin code submission, and automatic cairn-compute-agent reload.
type ComputeNodeVPSAuthEngine struct {
	mu           sync.Mutex
	deps         computeNodeVPSAuthDeps
	deployEngine *ComputeNodeVPSDeployEngine
	status       ComputeNodeVPSAuthStatus
	authorized   map[string]bool
	cancel       context.CancelFunc
	activeSess   vpsInteractiveSession
	activeTunnel *vpsLoopbackCallbackTunnel
	activeRunner vpsSSHRunner
	runSeq       uint64
}

func NewComputeNodeVPSAuthEngine(app *AppController, deployEngine *ComputeNodeVPSDeployEngine) *ComputeNodeVPSAuthEngine {
	deps := computeNodeVPSAuthDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return resolveVPSRouterConn(app, "")
		},
		openAuthURL: func(ctx context.Context, authURL string) (bool, string, string) {
			cleanURL, err := validateOfficialOAuthURL(authURL)
			if err != nil {
				return false, "", "授权链接未通过官方域名校验"
			}
			if app != nil {
				if opened, vName, note := app.VaultManager().OpenURLInPreferredVault(ctx, cleanURL); opened {
					return true, vName, note
				} else {
					OpenURLInBrowser(cleanURL)
					return false, vName, note
				}
			}
			OpenURLInBrowser(cleanURL)
			return false, "", "已使用系统默认浏览器打开官方授权页"
		},
		sshDialTimeout: 15 * time.Second,
		authTimeout:    computeVPSAuthDefaultTO,
		reloadTimeout:  computeVPSAuthReloadTimeout,
		nowFn:          time.Now,
	}
	return newComputeNodeVPSAuthEngineWithDeps(deployEngine, deps)
}

func newComputeNodeVPSAuthEngineWithDeps(deployEngine *ComputeNodeVPSDeployEngine, deps computeNodeVPSAuthDeps) *ComputeNodeVPSAuthEngine {
	if deps.sshDialTimeout <= 0 {
		deps.sshDialTimeout = 15 * time.Second
	}
	if deps.authTimeout <= 0 {
		deps.authTimeout = computeVPSAuthDefaultTO
	}
	if deps.reloadTimeout <= 0 {
		deps.reloadTimeout = computeVPSAuthReloadTimeout
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	if deps.httpClient == nil {
		deps.httpClient = &http.Client{
			Timeout: 10 * time.Second,
			Transport: &http.Transport{
				Proxy: nil,
			},
		}
	}
	if deps.dialSSH == nil {
		dialTimeout := deps.sshDialTimeout
		deps.dialSSH = func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return defaultDialVPSSSH(ctx, host, port, username, authType, password, privateKey, dialTimeout)
		}
	}
	if deps.listenLoopbackTCP == nil {
		deps.listenLoopbackTCP = func(port int) (net.Listener, error) {
			return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		}
	}
	e := &ComputeNodeVPSAuthEngine{
		deps:         deps,
		deployEngine: deployEngine,
		authorized:   make(map[string]bool),
	}
	e.status = e.initialIdleStatus()
	return e
}

func (e *ComputeNodeVPSAuthEngine) now() time.Time {
	if e.deps.nowFn != nil {
		return e.deps.nowFn()
	}
	return time.Now()
}

func (e *ComputeNodeVPSAuthEngine) initialIdleStatus() ComputeNodeVPSAuthStatus {
	return ComputeNodeVPSAuthStatus{
		OK:             true,
		State:          computeVPSAuthStateIdle,
		Message:        "点击下方按钮，自动在 AI 安全舱完成 VPS 端官方 AI CLI 授权登录。",
		Logs:           []string{},
		AuthorizedCLIs: []string{},
		HasCachedConn:  e.deployEngine != nil && e.deployEngine.HasCachedAuthConn(),
		UpdatedAt:      e.now().Format(time.RFC3339),
	}
}

func (e *ComputeNodeVPSAuthEngine) authorizedListLocked() []string {
	order := []string{"gemini", "claude", "codex"}
	out := make([]string, 0, len(e.authorized))
	for _, id := range order {
		if e.authorized[id] {
			out = append(out, id)
		}
	}
	return out
}

func cloneComputeVPSAuthStatus(s ComputeNodeVPSAuthStatus) ComputeNodeVPSAuthStatus {
	out := s
	if s.Logs != nil {
		out.Logs = append([]string(nil), s.Logs...)
	} else {
		out.Logs = []string{}
	}
	if s.AuthorizedCLIs != nil {
		out.AuthorizedCLIs = append([]string(nil), s.AuthorizedCLIs...)
	} else {
		out.AuthorizedCLIs = []string{}
	}
	return out
}

func (e *ComputeNodeVPSAuthEngine) Status() ComputeNodeVPSAuthStatus {
	hasCached := e.deployEngine != nil && e.deployEngine.HasCachedAuthConn()
	e.mu.Lock()
	defer e.mu.Unlock()
	st := cloneComputeVPSAuthStatus(e.status)
	st.AuthorizedCLIs = e.authorizedListLocked()
	st.HasCachedConn = hasCached
	return st
}

// validateComputeAuthCLI enforces strict allowlist for OAuth CLI targets.
func validateComputeAuthCLI(raw string) (string, string, error) {
	cli, err := computecore.ValidateHeadlessAuthTarget(raw)
	if err != nil {
		return "", "", err
	}
	label := computeVPSAuthCLILabels[cli]
	if label == "" {
		label = cli
	}
	return cli, label, nil
}

// validateOfficialOAuthURL enforces HTTPS + strict official vendor OAuth domain allowlist,
// blocking http://, loopback/private IPs, SSRF targets, credentialed URLs, and arbitrary redirects.
func validateOfficialOAuthURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("授权链接为空")
	}
	if strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\r\n") {
		return "", errors.New("授权链接包含非法空白或前缀")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("授权链接包含非法控制字符")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("授权链接格式无效")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("安全策略拒绝：授权链接必须使用 HTTPS 协议")
	}
	if u.User != nil {
		return "", errors.New("安全策略拒绝：授权链接不允许包含用户信息")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return "", errors.New("授权链接缺少主机名")
	}
	if net.ParseIP(host) != nil {
		return "", errors.New("安全策略拒绝：授权链接不允许指向 IP 地址")
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
		return "", errors.New("安全策略拒绝：授权链接不允许指向本机或内网域名")
	}
	allowed := false
	for _, dom := range computeVPSAuthAllowedDomains {
		if host == dom || strings.HasSuffix(host, "."+dom) {
			allowed = true
			break
		}
	}
	if !allowed {
		return "", fmt.Errorf("安全策略拒绝：非官方认证域名 %q", host)
	}
	return s, nil
}

// extractOfficialOAuthURLFromLine scans a CLI output line for a strictly validated official https:// OAuth URL.
func extractOfficialOAuthURLFromLine(line string) string {
	clean := computecore.StripANSIEscapes(line)
	matches := computeVPSAuthHTTPSRe.FindAllString(clean, -1)
	for _, m := range matches {
		cand := strings.TrimRight(m, ".,;:)]}'\"`>")
		if valid, err := validateOfficialOAuthURL(cand); err == nil && valid != "" {
			return valid
		}
	}
	return ""
}

// extractDeviceCodeFromLine extracts an optional 8-char device code (XXXX-XXXX) when the line mentions code/device.
func extractDeviceCodeFromLine(line string) string {
	clean := computecore.StripANSIEscapes(line)
	lower := strings.ToLower(clean)
	if !strings.Contains(lower, "code") && !strings.Contains(lower, "device") && !strings.Contains(lower, "验证码") && !strings.Contains(lower, "授权码") {
		return ""
	}
	if m := computeVPSAuthDeviceCodeRe.FindStringSubmatch(clean); len(m) >= 2 {
		return m[1]
	}
	return ""
}

// detectNeedsCodeInput reports whether CLI output is prompting the user to paste an authorization code or callback URL.
func detectNeedsCodeInput(line string) bool {
	lower := strings.ToLower(computecore.StripANSIEscapes(line))
	for _, kw := range []string{
		"paste the code",
		"paste code",
		"enter the code",
		"enter authorization code",
		"paste authorization code",
		"paste the authorization",
		"paste redirect",
		"paste callback",
		"粘贴授权码",
		"输入授权码",
		"输入验证码",
		"粘贴回调",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// buildComputeVPSAuthCommand constructs the strictly allowlisted command to run headless OAuth on the VPS.
// For Gemini CLI 0.74.1, headless `gemini --skip-trust -p hi` emits the OAuth URL via `open` -> `xdg-open`
// with stdio ignored (and does not print UserFeedback events to stdout/stderr). We therefore place a
// private 0700 `xdg-open` capture shim ahead of PATH (and export BROWSER to it as fallback), set
// GEMINI_CLI_TRUST_WORKSPACE=true and --skip-trust to avoid Exit 55 untrusted-workspace failures,
// and keep `gemini` in the foreground so SSH stdin ("y\n") reaches its consent readline prompt.
func buildComputeVPSAuthCommand(username, cli string, timeoutSec int) (string, error) {
	cleanCLI, _, err := validateComputeAuthCLI(cli)
	if err != nil {
		return "", err
	}
	if timeoutSec < 30 || timeoutSec > int(computecore.MaxHeadlessAuthTimeout.Seconds()) {
		timeoutSec = int(computecore.DefaultHeadlessAuthTimeout.Seconds())
	}
	isNonRoot := strings.TrimSpace(username) != "" && strings.TrimSpace(username) != "root"
	if cleanCLI == "gemini" {
		innerScript := `T=$(mktemp -d /tmp/cairn-oauth.XXXXXX) || exit 1; chmod 700 "$T" || { rm -rf "$T"; exit 1; }; ` +
			`printf '#!/bin/sh\nprintf "%%s\\n" "$1" > "%s/url.tmp" && mv "%s/url.tmp" "%s/url"\n' "$T" "$T" "$T" > "$T/xdg-open" && chmod 700 "$T/xdg-open" || { rm -rf "$T"; exit 1; }; ` +
			`(i=0; while [ "$i" -lt 300 ]; do if [ -s "$T/url" ]; then cat "$T/url"; break; fi; sleep 0.2; i=$((i+1)); done) & WPID=$!; ` +
			`trap 'kill "$WPID" 2>/dev/null || true; rm -rf "$T"' EXIT INT TERM HUP; ` +
			`HOME=/root GOOGLE_GENAI_USE_GCA=true GEMINI_CLI_TRUST_WORKSPACE=true DISPLAY=:99 PATH="$T:/usr/local/bin:/usr/bin:/bin:$PATH" BROWSER="$T/xdg-open" gemini --skip-trust -p hi`
		shellCmd := fmt.Sprintf(
			`if command -v timeout >/dev/null 2>&1; then timeout -k 3 %d sh -c %s; else sh -c %s; fi`,
			timeoutSec,
			computePOSIXSingleQuote(innerScript),
			computePOSIXSingleQuote(innerScript),
		)
		if isNonRoot {
			return fmt.Sprintf(`export PATH="/usr/local/bin:/usr/bin:/bin:$PATH"; sudo -n -H sh -c %s`, computePOSIXSingleQuote(shellCmd)), nil
		}
		return fmt.Sprintf(`export PATH="/usr/local/bin:/usr/bin:/bin:$PATH"; %s`, shellCmd), nil
	}
	prefix := ""
	if isNonRoot {
		prefix = "sudo -n -H "
	}
	return fmt.Sprintf(
		`export PATH="/usr/local/bin:/usr/bin:/bin:$PATH"; %scairn-compute-agent auth %s --bind 127.0.0.1 --timeout %d`,
		prefix,
		computePOSIXSingleQuote(cleanCLI),
		timeoutSec,
	), nil
}

// buildComputeVPSAuthVerifyCommand constructs a lightweight remote check that runs
// `cairn-compute-agent doctor` and verifies that the target CLI's OAuth credential file
// was freshly written/updated within maxAgeSec (preventing stale pre-existing credentials
// from masking a failed re-authorization).
func buildComputeVPSAuthVerifyCommand(username, cli string, maxAgeSec int) (string, error) {
	cleanCLI, _, err := validateComputeAuthCLI(cli)
	if err != nil {
		return "", err
	}
	if maxAgeSec < 15 {
		maxAgeSec = 15
	}
	if maxAgeSec > 600 {
		maxAgeSec = 600
	}
	var credFiles string
	switch cleanCLI {
	case "gemini":
		credFiles = `/root/.gemini/oauth_creds.json /root/.gemini/google_accounts.json`
	case "claude":
		credFiles = `/root/.claude/.credentials.json /root/.claude.json`
	case "codex":
		credFiles = `/root/.codex/auth.json`
	default:
		return "", fmt.Errorf("不支持校验的 CLI: %q", cleanCLI)
	}
	credCheck := fmt.Sprintf(
		`NOW=$(date +%%s 2>/dev/null || echo 0); `+
			`for f in %s; do if [ -s "$f" ]; then `+
			`MT=$(stat -c %%Y "$f" 2>/dev/null || echo 0); `+
			`if [ "$NOW" -gt 0 ] && [ "$MT" -gt 0 ] && [ $((NOW - MT)) -le %d ] && [ $((MT - NOW)) -le 60 ]; then `+
			`echo "CAIRN_CRED_FILE_OK=%s"; break; fi; fi; done`,
		credFiles, maxAgeSec, cleanCLI,
	)
	var geminiSettingsFix string
	if cleanCLI == "gemini" {
		// Ensure /root/.gemini/settings.json has security.auth.selectedType = "oauth-personal"
		// whenever oauth_creds.json exists, preserving all other existing fields (prevents exit status 41).
		geminiSettingsFix = `if [ -s /root/.gemini/oauth_creds.json ]; then ` +
			`if command -v node >/dev/null 2>&1; then ` +
			`node -e 'const fs=require("fs"),p="/root/.gemini/settings.json";let d={};try{if(fs.existsSync(p)){const t=fs.readFileSync(p,"utf8").trim();if(t)d=JSON.parse(t);}}catch(e){process.exit(0);}if(typeof d!=="object"||!d||Array.isArray(d))process.exit(0);d.security=(d.security&&typeof d.security==="object"&&!Array.isArray(d.security))?d.security:{};d.security.auth=(d.security.auth&&typeof d.security.auth==="object"&&!Array.isArray(d.security.auth))?d.security.auth:{};if(!d.security.auth.selectedType){d.security.auth.selectedType="oauth-personal";const tmp=p+".cairn.tmp";fs.writeFileSync(tmp,JSON.stringify(d,null,2)+"\n",{mode:0o600});fs.chmodSync(tmp,0o600);fs.renameSync(tmp,p);}' 2>/dev/null || true; ` +
			`fi; fi; `
	}
	inner := fmt.Sprintf(`export HOME=/root PATH="/usr/local/bin:/usr/bin:/bin:$PATH"; %scairn-compute-agent doctor 2>&1 || true; %s`, geminiSettingsFix, credCheck)
	if strings.TrimSpace(username) != "" && strings.TrimSpace(username) != "root" {
		return fmt.Sprintf(`export PATH="/usr/local/bin:/usr/bin:/bin:$PATH"; sudo -n -H sh -c %s`, computePOSIXSingleQuote(inner)), nil
	}
	return inner, nil
}

// parseComputeVPSAuthVerifyOutput confirms both that `cairn-compute-agent doctor` reports
// the target CLI as ready (`[就绪]` + `auth_ready=true`) AND that the corresponding on-disk
// credential file was verified freshly written and non-empty.
func parseComputeVPSAuthVerifyOutput(cli, output string) bool {
	cleanCLI, _, err := validateComputeAuthCLI(cli)
	if err != nil {
		return false
	}
	engineID := cleanCLI + "-cli"
	credMarker := "CAIRN_CRED_FILE_OK=" + cleanCLI
	doctorReady := false
	credFileOK := false

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(computecore.StripANSIEscapes(rawLine))
		if line == "" {
			continue
		}
		if line == credMarker {
			credFileOK = true
			continue
		}
		fields := strings.Fields(line)
		hasEngineID := false
		for _, f := range fields {
			if f == engineID {
				hasEngineID = true
				break
			}
		}
		if hasEngineID &&
			strings.Contains(line, "[就绪]") &&
			strings.Contains(line, "auth_ready=true") {
			doctorReady = true
		}
	}
	return doctorReady && credFileOK
}

// buildComputeVPSReloadCommand constructs the systemd reload/restart command run after OAuth succeeds.
// It also self-heals legacy systemd unit files that omitted Environment=HOME=/root by injecting it
// and running daemon-reload + restart so cairn-compute-agent can immediately locate ~/.gemini / ~/.claude / ~/.codex.
func buildComputeVPSReloadCommand(username string) string {
	inner := `if command -v systemctl >/dev/null 2>&1; then ` +
		`UNIT=/etc/systemd/system/cairn-compute-agent.service; ` +
		`if [ -f "$UNIT" ] && ! grep -Eq '^Environment="?HOME=' "$UNIT"; then ` +
		`sed -i '/^\[Service\]/a Environment=HOME=/root' "$UNIT" && systemctl daemon-reload && systemctl restart cairn-compute-agent || systemctl restart cairn-compute-agent; ` +
		`else systemctl reload cairn-compute-agent || systemctl restart cairn-compute-agent; fi; fi`
	if strings.TrimSpace(username) != "" && strings.TrimSpace(username) != "root" {
		return fmt.Sprintf(`sudo -n -H sh -c %s`, computePOSIXSingleQuote(inner))
	}
	return inner
}

// vpsLoopbackCallbackTunnel listens strictly on local 127.0.0.1:<port> and forwards TCP streams
// exclusively to 127.0.0.1:<port> over the active SSH connection.
type vpsLoopbackCallbackTunnel struct {
	port      int
	ln        net.Listener
	dialFn    func(network, addr string) (net.Conn, error)
	mu        sync.Mutex
	conns     map[net.Conn]struct{}
	closed    bool
	closeOnce sync.Once
	wg        sync.WaitGroup
}

func startVPSLoopbackCallbackTunnel(
	port int,
	listenFn func(port int) (net.Listener, error),
	dialFn func(network, addr string) (net.Conn, error),
) (*vpsLoopbackCallbackTunnel, error) {
	if port < 1024 || port > 65535 {
		return nil, fmt.Errorf("无效的本地回调端口 %d（仅允许 1024..65535）", port)
	}
	if dialFn == nil {
		return nil, errors.New("SSH 端口转发拨号器不可用")
	}
	if listenFn == nil {
		listenFn = func(p int) (net.Listener, error) {
			return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		}
	}
	ln, err := listenFn(port)
	if err != nil {
		return nil, fmt.Errorf("无法在本机 127.0.0.1:%d 建立回调隧道监听: %w", port, err)
	}
	// Hard safety invariant: verify the listener is strictly loopback.
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		if tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
			_ = ln.Close()
			return nil, errors.New("安全策略拒绝：回调隧道监听器必须绑定在 127.0.0.1 回环地址")
		}
	}
	t := &vpsLoopbackCallbackTunnel{
		port:   port,
		ln:     ln,
		dialFn: dialFn,
		conns:  make(map[net.Conn]struct{}),
	}
	t.wg.Add(1)
	go t.acceptLoop()
	return t, nil
}

func (t *vpsLoopbackCallbackTunnel) trackConn(c net.Conn) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || len(t.conns) >= computeVPSAuthMaxTunnelConn*2 {
		return false
	}
	t.conns[c] = struct{}{}
	return true
}

func (t *vpsLoopbackCallbackTunnel) untrackConn(c net.Conn) {
	t.mu.Lock()
	delete(t.conns, c)
	t.mu.Unlock()
}

func (t *vpsLoopbackCallbackTunnel) acceptLoop() {
	defer t.wg.Done()
	for {
		localConn, err := t.ln.Accept()
		if err != nil {
			return
		}
		if !t.trackConn(localConn) {
			_ = localConn.Close()
			continue
		}
		t.wg.Add(1)
		go t.handleConn(localConn)
	}
}

func (t *vpsLoopbackCallbackTunnel) handleConn(localConn net.Conn) {
	defer t.wg.Done()
	defer func() {
		t.untrackConn(localConn)
		_ = localConn.Close()
	}()

	// Hard-locked destination: strictly loopback on the remote VPS (IPv4 127.0.0.1 first, then IPv6 [::1] fallback).
	remoteConn, err := t.dialFn("tcp", fmt.Sprintf("127.0.0.1:%d", t.port))
	if err != nil {
		remoteConn, err = t.dialFn("tcp", fmt.Sprintf("[::1]:%d", t.port))
		if err != nil {
			return
		}
	}
	if !t.trackConn(remoteConn) {
		_ = remoteConn.Close()
		return
	}
	defer func() {
		t.untrackConn(remoteConn)
		_ = remoteConn.Close()
	}()

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(remoteConn, localConn)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(localConn, remoteConn)
		done <- struct{}{}
	}()
	<-done
	_ = localConn.SetDeadline(time.Now())
	_ = remoteConn.SetDeadline(time.Now())
	<-done
}

func (t *vpsLoopbackCallbackTunnel) Close() error {
	if t == nil {
		return nil
	}
	var err error
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		active := make([]net.Conn, 0, len(t.conns))
		for c := range t.conns {
			active = append(active, c)
		}
		t.mu.Unlock()

		err = t.ln.Close()
		for _, c := range active {
			_ = c.SetDeadline(time.Now())
			_ = c.Close()
		}
		waitCh := make(chan struct{})
		go func() {
			t.wg.Wait()
			close(waitCh)
		}()
		select {
		case <-waitCh:
		case <-time.After(1500 * time.Millisecond):
		}
	})
	return err
}

func (e *ComputeNodeVPSAuthEngine) appendLogLocked(line string) {
	clean := strings.TrimSpace(line)
	if clean == "" {
		return
	}
	ts := e.now().Format("15:04:05")
	e.status.Logs = append(e.status.Logs, fmt.Sprintf("[%s] %s", ts, clean))
	if len(e.status.Logs) > computeVPSAuthMaxLogs {
		e.status.Logs = append([]string(nil), e.status.Logs[len(e.status.Logs)-computeVPSAuthMaxLogs:]...)
	}
}

func (e *ComputeNodeVPSAuthEngine) appendSanitizedLog(seq uint64, line string, secrets ...string) {
	clean := sanitizeVPSText(strings.TrimSpace(computecore.StripANSIEscapes(line)), secrets...)
	if clean == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || !isAuthStateActive(e.status.State) {
		return
	}
	e.appendLogLocked(clean)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func isAuthStateActive(state string) bool {
	return state == computeVPSAuthStateStarting ||
		state == computeVPSAuthStateWaitingBrowser ||
		state == computeVPSAuthStateReloading
}

func (e *ComputeNodeVPSAuthEngine) resolveStartConn(req ComputeNodeVPSAuthStartRequest) (host string, port int, username string, pwBytes []byte, err error) {
	hasManualPW := cleanVPSPassword(req.Password) != ""
	hasManualHost := trimVPSField(req.Host) != ""

	if hasManualPW {
		if !hasManualHost {
			// Allow reusing cached host/port/username when user only re-entered password.
			if e.deployEngine != nil {
				st := e.deployEngine.Status()
				if st.Result != nil && strings.TrimSpace(st.Result.Host) != "" {
					req.Host = st.Result.Host
					if req.Port == 0 && st.Result.Port > 0 {
						req.Port = st.Result.Port
					}
				}
			}
		}
		v, pw, vErr := validateComputeNodeVPSRequest(ComputeNodeVPSStartRequest{
			Host:     req.Host,
			Port:     req.Port,
			Username: req.Username,
			Password: req.Password,
		})
		if vErr != nil {
			return "", 0, "", nil, vErr
		}
		return v.Host, v.Port, v.Username, pw, nil
	}

	// Reuse in-memory cached SSH credentials from this session (shared across VPS tunnel deploy,
	// 24h compute-node deploy, and prior CLI OAuth; keyed by host:port:user with 2h sliding TTL).
	if e.deployEngine != nil {
		if hasManualHost {
			cleanHost, hErr := validateVPSHost(req.Host)
			if hErr != nil {
				return "", 0, "", nil, hErr
			}
			port := req.Port
			if port == 0 {
				port = vpsDefaultSSHPort
			}
			username := trimVPSField(req.Username)
			if username == "" {
				username = vpsDefaultSSHUser
			}
			if cHost, cPort, cUser, cPW, ok := e.deployEngine.PeekAuthConnFor(cleanHost, port, username); ok {
				return cHost, cPort, cUser, cPW, nil
			}
			if e.deployEngine.HasCachedAuthConn() {
				return "", 0, "", nil, errors.New("目标服务器 IP 与本次会话缓存不一致，请输入该服务器的 SSH 密码后再发起授权")
			}
		} else {
			if cHost, cPort, cUser, cPW, ok := e.deployEngine.PeekAuthConn(); ok {
				return cHost, cPort, cUser, cPW, nil
			}
		}
	}
	return "", 0, "", nil, errors.New("本次会话未缓存服务器 SSH 凭据（或已超时自动清除），请先在上方填写服务器 IP 与 SSH 密码后再发起授权")
}

// Start initiates a headless OAuth flow on the VPS for a strictly allowlisted CLI.
func (e *ComputeNodeVPSAuthEngine) Start(req ComputeNodeVPSAuthStartRequest) (ComputeNodeVPSAuthStatus, bool, error) {
	cli, cliLabel, err := validateComputeAuthCLI(req.CLI)
	if err != nil {
		return ComputeNodeVPSAuthStatus{}, false, err
	}

	host, port, username, pwBytes, err := e.resolveStartConn(req)
	if err != nil {
		return ComputeNodeVPSAuthStatus{}, false, err
	}

	e.mu.Lock()
	if isAuthStateActive(e.status.State) {
		st := cloneComputeVPSAuthStatus(e.status)
		st.AuthorizedCLIs = e.authorizedListLocked()
		st.HasCachedConn = e.deployEngine != nil && e.deployEngine.HasCachedAuthConn()
		e.mu.Unlock()
		zeroBytes(pwBytes)
		return st, true, nil
	}
	e.runSeq++
	seq := e.runSeq
	ctx, cancel := context.WithTimeout(context.Background(), e.deps.authTimeout)
	e.cancel = cancel
	e.activeSess = nil
	e.activeTunnel = nil
	e.activeRunner = nil
	e.status = ComputeNodeVPSAuthStatus{
		OK:             true,
		State:          computeVPSAuthStateStarting,
		CLI:            cli,
		CLILabel:       cliLabel,
		Message:        fmt.Sprintf("正在连接云主机 %s:%d 并启动 %s 无头授权流程…", host, port, cliLabel),
		Logs:           []string{},
		AuthorizedCLIs: e.authorizedListLocked(),
		HasCachedConn:  true,
		UpdatedAt:      e.now().Format(time.RFC3339),
	}
	e.appendLogLocked(fmt.Sprintf("开始在 %s:%d 上授权登录 %s", host, port, cliLabel))
	st := cloneComputeVPSAuthStatus(e.status)
	e.mu.Unlock()

	go e.runAuthPipeline(ctx, seq, cli, cliLabel, host, port, username, pwBytes)
	return st, false, nil
}

// SubmitCode writes a user-submitted authorization code or callback URL to the active SSH stdin.
// The code is wiped immediately after writing and is never logged or persisted.
func (e *ComputeNodeVPSAuthEngine) SubmitCode(rawCode string) (ComputeNodeVPSAuthStatus, error) {
	code := strings.TrimSpace(rawCode)
	code = strings.ReplaceAll(code, "\r", "")
	code = strings.ReplaceAll(code, "\n", "")
	if code == "" {
		return ComputeNodeVPSAuthStatus{}, errors.New("请输入授权码或回调链接")
	}
	if len(code) > computeVPSAuthMaxCodeLen {
		return ComputeNodeVPSAuthStatus{}, errors.New("授权码内容过长")
	}
	for _, r := range code {
		if r < 0x20 || r == 0x7f {
			return ComputeNodeVPSAuthStatus{}, errors.New("授权码包含非法控制字符")
		}
	}

	e.mu.Lock()
	sess := e.activeSess
	active := isAuthStateActive(e.status.State)
	e.mu.Unlock()

	if !active || sess == nil {
		return ComputeNodeVPSAuthStatus{}, errors.New("当前没有等待输入的授权会话")
	}

	payload := []byte(code + "\n")
	defer zeroBytes(payload)
	if _, err := sess.WriteStdin(payload); err != nil {
		return ComputeNodeVPSAuthStatus{}, fmt.Errorf("提交授权码失败：%w", err)
	}

	e.mu.Lock()
	e.status.NeedsCodeInput = false
	e.status.Message = "已提交授权码，正在等待云主机完成登录校验…"
	e.appendLogLocked("已安全提交授权码至远端 CLI，等待校验完成")
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	st := cloneComputeVPSAuthStatus(e.status)
	st.AuthorizedCLIs = e.authorizedListLocked()
	st.HasCachedConn = e.deployEngine != nil && e.deployEngine.HasCachedAuthConn()
	e.mu.Unlock()
	return st, nil
}

// ReopenBrowser re-opens the current session's validated official OAuth URL in AI Vault (or default browser).
func (e *ComputeNodeVPSAuthEngine) ReopenBrowser() (ComputeNodeVPSAuthStatus, error) {
	e.mu.Lock()
	authURL := e.status.AuthURL
	active := isAuthStateActive(e.status.State)
	e.mu.Unlock()

	if !active || strings.TrimSpace(authURL) == "" {
		return ComputeNodeVPSAuthStatus{}, errors.New("当前没有可重新打开的授权链接")
	}
	cleanURL, err := validateOfficialOAuthURL(authURL)
	if err != nil {
		return ComputeNodeVPSAuthStatus{}, err
	}
	openedInVault, vaultName, note := false, "", ""
	if e.deps.openAuthURL != nil {
		openCtx, openCancel := context.WithTimeout(context.Background(), 15*time.Second)
		openedInVault, vaultName, note = e.deps.openAuthURL(openCtx, cleanURL)
		openCancel()
	}

	e.mu.Lock()
	e.status.OpenedInVault = openedInVault
	e.status.VaultName = vaultName
	if note != "" {
		e.status.BrowserNote = note
		e.appendLogLocked(note)
	}
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	st := cloneComputeVPSAuthStatus(e.status)
	st.AuthorizedCLIs = e.authorizedListLocked()
	st.HasCachedConn = e.deployEngine != nil && e.deployEngine.HasCachedAuthConn()
	e.mu.Unlock()
	return st, nil
}

// Cancel forcefully terminates the active SSH auth session and closes any temporary loopback tunnel within 2 seconds.
func (e *ComputeNodeVPSAuthEngine) Cancel() ComputeNodeVPSAuthStatus {
	e.mu.Lock()
	cancel := e.cancel
	e.cancel = nil
	sess := e.activeSess
	e.activeSess = nil
	tunnel := e.activeTunnel
	e.activeTunnel = nil
	runner := e.activeRunner
	e.activeRunner = nil
	wasActive := isAuthStateActive(e.status.State)
	if wasActive {
		e.status.OK = false
		e.status.State = computeVPSAuthStateError
		e.status.TunnelActive = false
		e.status.NeedsCodeInput = false
		e.status.Message = "已取消远程 AI CLI 授权任务。"
		e.status.ErrorCode = "CANCELLED"
		e.status.ErrorDetail = "用户主动取消"
		e.appendLogLocked("授权任务已由用户取消，临时隧道已释放")
		e.status.UpdatedAt = e.now().Format(time.RFC3339)
	}
	st := cloneComputeVPSAuthStatus(e.status)
	st.AuthorizedCLIs = e.authorizedListLocked()
	st.HasCachedConn = e.deployEngine != nil && e.deployEngine.HasCachedAuthConn()
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if tunnel != nil {
		_ = tunnel.Close()
	}
	if sess != nil || runner != nil {
		closeDone := make(chan struct{})
		go func() {
			defer close(closeDone)
			if sess != nil {
				_ = sess.Close()
			}
			if runner != nil {
				_ = runner.Close()
			}
		}()
		select {
		case <-closeDone:
		case <-time.After(300 * time.Millisecond):
			if runner != nil {
				go func() {
					_ = runner.Close()
				}()
			}
		}
	}
	return st
}

func (e *ComputeNodeVPSAuthEngine) fail(seq uint64, code, msg, detail string, secrets ...string) {
	cleanMsg := sanitizeVPSText(msg, secrets...)
	cleanDetail := sanitizeVPSText(detail, secrets...)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || !isAuthStateActive(e.status.State) {
		return
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.activeSess = nil
	e.activeTunnel = nil
	e.activeRunner = nil
	e.status.OK = false
	e.status.State = computeVPSAuthStateError
	e.status.TunnelActive = false
	e.status.NeedsCodeInput = false
	e.status.Message = cleanMsg
	e.status.ErrorCode = code
	e.status.ErrorDetail = cleanDetail
	e.appendLogLocked("失败：" + cleanMsg)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSAuthEngine) succeed(seq uint64, cli, cliLabel string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq || !isAuthStateActive(e.status.State) {
		return
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.activeSess = nil
	e.activeTunnel = nil
	e.activeRunner = nil
	e.authorized[cli] = true
	e.status.OK = true
	e.status.State = computeVPSAuthStateDone
	e.status.TunnelActive = false
	e.status.NeedsCodeInput = false
	e.status.ErrorCode = ""
	e.status.ErrorDetail = ""
	e.status.Message = fmt.Sprintf("✓ %s 已授权就绪，全家与团队设备免登复用！", cliLabel)
	e.status.AuthorizedCLIs = e.authorizedListLocked()
	e.appendLogLocked(e.status.Message)
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *ComputeNodeVPSAuthEngine) refreshRouterNodesBestEffort(ctx context.Context) {
	if e.deps.getRouterConn == nil || e.deps.httpClient == nil {
		return
	}
	conn, err := e.deps.getRouterConn()
	if err != nil || strings.TrimSpace(conn.BaseURL) == "" || strings.TrimSpace(conn.Token) == "" {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(conn.BaseURL, "/") + "/api/ai-bus/status"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+conn.Token)
	resp, err := e.deps.httpClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
}

func (e *ComputeNodeVPSAuthEngine) runAuthPipeline(
	ctx context.Context,
	seq uint64,
	cli string,
	cliLabel string,
	host string,
	port int,
	username string,
	pwBytes []byte,
) {
	pwCleared := false
	clearPW := func() {
		if !pwCleared {
			zeroBytes(pwBytes)
			pwCleared = true
		}
	}
	defer clearPW()

	cachePW := append([]byte(nil), pwBytes...)
	defer zeroBytes(cachePW)

	secrets := []string{string(pwBytes)}

	authCmd, err := buildComputeVPSAuthCommand(username, cli, int(e.deps.authTimeout.Seconds()))
	if err != nil {
		e.fail(seq, "INVALID_CLI", err.Error(), err.Error(), secrets...)
		return
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, e.deps.sshDialTimeout)
	runner, err := e.deps.dialSSH(dialCtx, host, port, username, vpsDefaultAuthType, pwBytes, nil)
	dialCancel()
	clearPW()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		e.fail(seq, "SSH_CONNECT_FAILED", "SSH 连接云主机失败，请检查公网 IP、端口、用户名或密码是否正确", err.Error(), secrets...)
		return
	}
	defer runner.Close()

	// Refresh in-memory session cache on successful SSH authentication so subsequent CLIs need zero re-entry.
	if e.deployEngine != nil {
		e.deployEngine.storeAuthConnCache(host, port, username, cachePW)
	}
	zeroBytes(cachePW)

	e.mu.Lock()
	if e.runSeq != seq || !isAuthStateActive(e.status.State) {
		e.mu.Unlock()
		return
	}
	e.activeRunner = runner
	e.status.Message = "SSH 已连接，正在等待远端输出官方授权链接…"
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	e.appendLogLocked("SSH 已连接，正在等待远端输出官方授权链接…")
	e.mu.Unlock()

	authRunner, isInteractive := runner.(vpsAuthSSHRunner)

	var (
		tunnelMu         sync.Mutex
		tunnel           *vpsLoopbackCallbackTunnel
		tunnelPort       int
		browserFired     bool
		oauthObserved    atomic.Bool
		sawGCADeprecated atomic.Bool
		openWG           sync.WaitGroup
	)
	closeTunnel := func() {
		tunnelMu.Lock()
		t := tunnel
		tunnel = nil
		tunnelMu.Unlock()
		if t != nil {
			_ = t.Close()
		}
		e.mu.Lock()
		if e.runSeq == seq {
			e.activeTunnel = nil
			e.status.TunnelActive = false
		}
		e.mu.Unlock()
	}
	defer closeTunnel()

	handleOutputLine := func(rawLine string) {
		e.appendSanitizedLog(seq, rawLine, secrets...)
		if strings.Contains(strings.ToLower(computecore.StripANSIEscapes(rawLine)), "no longer supported for gemini code assist") {
			sawGCADeprecated.Store(true)
		}

		// 1. Check for loopback callback port FIRST so the SSH tunnel is listening before browser opens!
		if cbPort, _, hasCB := computecore.ExtractLoopbackCallbackPort(rawLine); hasCB && isInteractive {
			oauthObserved.Store(true)
			tunnelMu.Lock()
			needTunnel := tunnel == nil
			tunnelMu.Unlock()
			if needTunnel {
				t, tErr := startVPSLoopbackCallbackTunnel(cbPort, e.deps.listenLoopbackTCP, authRunner.DialTCP)
				if tErr != nil {
					e.appendSanitizedLog(seq, "提示：未能自动建立本机回环回调隧道（"+tErr.Error()+"）", secrets...)
				} else {
					tunnelMu.Lock()
					if tunnel == nil && ctx.Err() == nil {
						tunnel = t
						tunnelPort = cbPort
						tunnelMu.Unlock()
						e.mu.Lock()
						shouldCloseStale := true
						if e.runSeq == seq && isAuthStateActive(e.status.State) {
							e.activeTunnel = t
							e.status.CallbackPort = cbPort
							e.status.TunnelActive = true
							e.appendLogLocked(fmt.Sprintf("已建立安全本机回调隧道 127.0.0.1:%d -> VPS 127.0.0.1:%d", cbPort, cbPort))
							shouldCloseStale = false
						}
						e.mu.Unlock()
						if shouldCloseStale {
							tunnelMu.Lock()
							if tunnel == t {
								tunnel = nil
							}
							tunnelMu.Unlock()
							_ = t.Close()
						}
					} else {
						tunnelMu.Unlock()
						_ = t.Close()
					}
				}
			}
		}

		// 2. Check for device code & code-input prompt.
		if devCode := extractDeviceCodeFromLine(rawLine); devCode != "" {
			e.mu.Lock()
			if e.runSeq == seq && e.status.DeviceCode == "" {
				e.status.DeviceCode = devCode
				e.status.UpdatedAt = e.now().Format(time.RFC3339)
			}
			e.mu.Unlock()
		}
		if detectNeedsCodeInput(rawLine) {
			e.mu.Lock()
			if e.runSeq == seq && isAuthStateActive(e.status.State) {
				e.status.NeedsCodeInput = true
				e.status.UpdatedAt = e.now().Format(time.RFC3339)
			}
			e.mu.Unlock()
		}

		// 3. Extract and strictly validate official https:// OAuth URL, then auto-open in AI Vault.
		if officialURL := extractOfficialOAuthURLFromLine(rawLine); officialURL != "" {
			oauthObserved.Store(true)
			shouldOpen := false
			e.mu.Lock()
			if e.runSeq == seq && isAuthStateActive(e.status.State) {
				if e.status.AuthURL == "" {
					e.status.AuthURL = officialURL
				}
				e.status.State = computeVPSAuthStateWaitingBrowser
				if !browserFired {
					browserFired = true
					shouldOpen = true
					e.status.Message = "正在自动打开 AI 安全舱授权页，请在弹出页面点击同意授权…"
				}
				e.status.UpdatedAt = e.now().Format(time.RFC3339)
			}
			e.mu.Unlock()

			if shouldOpen && e.deps.openAuthURL != nil {
				uCopy := officialURL
				openWG.Add(1)
				go func() {
					defer openWG.Done()
					openCtx, openCancel := context.WithTimeout(ctx, 15*time.Second)
					openedInVault, vaultName, note := e.deps.openAuthURL(openCtx, uCopy)
					openCancel()

					e.mu.Lock()
					defer e.mu.Unlock()
					if e.runSeq != seq || e.status.State != computeVPSAuthStateWaitingBrowser {
						return
					}
					e.status.OpenedInVault = openedInVault
					e.status.VaultName = vaultName
					e.status.BrowserNote = note
					if openedInVault {
						e.status.Message = fmt.Sprintf("已在 AI 安全舱「%s」打开授权页，请在弹出页面点击同意授权…", vaultName)
					} else if note != "" {
						e.status.Message = note + "，请在弹出页面点击同意授权…"
					}
					if note != "" {
						e.appendLogLocked(note)
					}
					e.status.UpdatedAt = e.now().Format(time.RFC3339)
				}()
			}
		}
	}

	var authErr error
	authStartMono := time.Now()
	if isInteractive {
		sess, startErr := authRunner.StartInteractive(ctx, authCmd, false, handleOutputLine)
		if startErr != nil {
			if ctx.Err() != nil {
				return
			}
			e.fail(seq, "AUTH_START_FAILED", fmt.Sprintf("启动远端 %s 授权命令失败", cliLabel), startErr.Error(), secrets...)
			return
		}
		e.mu.Lock()
		if e.runSeq == seq && isAuthStateActive(e.status.State) {
			e.activeSess = sess
		}
		e.mu.Unlock()
		// Gemini CLI 0.74.1 prints "Do you want to continue? [Y/n]: " in non-TTY authWithWeb mode;
		// pre-feed "y\n" while keeping stdin open so SubmitCode remains available if needed.
		if cli == "gemini" {
			if _, wErr := sess.WriteStdin([]byte("y\n")); wErr != nil {
				e.appendSanitizedLog(seq, "提示：自动确认远端授权提示返回告警（"+wErr.Error()+"）", secrets...)
			}
		}
		authErr = sess.Wait()
		_ = sess.Close()
		e.mu.Lock()
		if e.runSeq == seq {
			e.activeSess = nil
		}
		e.mu.Unlock()
	} else {
		_, _, authErr = runVPSSSHStreaming(ctx, runner, authCmd, handleOutputLine)
	}

	openWG.Wait()
	closeTunnel()
	_ = tunnelPort

	if authErr != nil {
		if ctx.Err() != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				e.fail(seq, "AUTH_TIMEOUT", fmt.Sprintf("%s 授权超时（超过 %d 秒），请重试", cliLabel, int(e.deps.authTimeout.Seconds())), authErr.Error(), secrets...)
			}
			return
		}
		if strings.Contains(strings.ToLower(authErr.Error()), "no longer supported for gemini code assist") {
			sawGCADeprecated.Store(true)
		}
		verifiedReady := false
		if oauthObserved.Load() {
			maxAgeSec := int(time.Since(authStartMono).Seconds()) + 15
			if verifyCmd, vErr := buildComputeVPSAuthVerifyCommand(username, cli, maxAgeSec); vErr == nil {
				e.appendSanitizedLog(seq, fmt.Sprintf("远端 %s 进程退出码非 0，正在复核 OAuth 凭证落盘与算力引擎就绪状态…", cliLabel), secrets...)
				verifyCtx, verifyCancel := context.WithTimeout(ctx, computeVPSAuthVerifyTimeout)
				verifyOut, verifyErrOut, verifyErr := runner.Run(verifyCtx, verifyCmd)
				verifyCancel()
				if ctx.Err() != nil {
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						e.fail(seq, "AUTH_TIMEOUT", fmt.Sprintf("%s 授权超时（超过 %d 秒），请重试", cliLabel, int(e.deps.authTimeout.Seconds())), authErr.Error(), secrets...)
					}
					return
				}
				if verifyErr != nil {
					e.appendSanitizedLog(seq, "提示：二次复核命令执行异常（"+verifyErr.Error()+"）", secrets...)
				} else {
					verifiedReady = parseComputeVPSAuthVerifyOutput(cli, verifyOut+"\n"+verifyErrOut)
				}
			}
		}
		if verifiedReady {
			e.appendSanitizedLog(seq, fmt.Sprintf("二次复核通过：%s OAuth 凭证已成功写入且 auth_ready=true，已忽略后续探测非 0 退出提示", cliLabel), secrets...)
			if sawGCADeprecated.Load() {
				e.appendSanitizedLog(seq, "提示：Google 返回 Gemini Code Assist 个人账号限制提示，个人账号需按 Google 要求配置 GOOGLE_CLOUD_PROJECT（GCP 项目）或改用 Gemini API Key。", secrets...)
			}
		} else {
			friendly := fmt.Sprintf("%s 无头授权未完成，请展开脱敏日志查看详情", cliLabel)
			lowerErr := strings.ToLower(authErr.Error())
			if sawGCADeprecated.Load() {
				friendly = fmt.Sprintf("%s 未能完成探测（Google 返回 Gemini Code Assist 个人账号限制提示，个人账号需按 Google 要求配置 GCP 项目或改用 API Key），请展开脱敏日志查看详情", cliLabel)
			} else if strings.Contains(lowerErr, "not found") || strings.Contains(lowerErr, "127") {
				friendly = fmt.Sprintf("云主机未检测到 %s 或 cairn-compute-agent，请先完成部署并勾选安装对应 CLI", cliLabel)
			}
			e.fail(seq, "AUTH_FAILED", friendly, authErr.Error(), secrets...)
			return
		}
	}

	// Step 2: Auto-reload cairn-compute-agent systemd service & refresh router node state.
	e.mu.Lock()
	if e.runSeq != seq || !isAuthStateActive(e.status.State) {
		e.mu.Unlock()
		return
	}
	e.status.State = computeVPSAuthStateReloading
	e.status.Message = fmt.Sprintf("%s 授权已通过，正在自动热重载算力节点服务…", cliLabel)
	e.appendLogLocked("OAuth 授权成功，正在执行 cairn-compute-agent 热重载…")
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	e.mu.Unlock()

	reloadCtx, reloadCancel := context.WithTimeout(ctx, e.deps.reloadTimeout)
	reloadCmd := buildComputeVPSReloadCommand(username)
	_, reloadErrOut, reloadErr := runner.Run(reloadCtx, reloadCmd)
	reloadCancel()
	if reloadErr != nil && ctx.Err() == nil {
		e.appendSanitizedLog(seq, "提示：热重载 systemd 服务返回告警（"+reloadErr.Error()+" "+reloadErrOut+"），节点将在下一次心跳同步凭证", secrets...)
	} else if ctx.Err() == nil {
		e.appendSanitizedLog(seq, "已热重载 cairn-compute-agent 服务，凭证立即生效", secrets...)
	}

	e.refreshRouterNodesBestEffort(ctx)
	e.succeed(seq, cli, cliLabel)
}

// -----------------------------------------------------------------------------
// WebPanel HTTP Handlers (strict 127.0.0.1 same-origin + Admin RBAC protected)
// -----------------------------------------------------------------------------

func (wp *WebPanelServer) computeNodeVPSAuthEngine() *ComputeNodeVPSAuthEngine {
	wp.computeVPSAuthOnce.Do(func() {
		if wp.computeVPSAuth == nil {
			wp.computeVPSAuth = NewComputeNodeVPSAuthEngine(wp.app, wp.computeNodeVPSEngine())
		}
	})
	return wp.computeVPSAuth
}

func (wp *WebPanelServer) handleComputeNodeVPSAuthStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	defer zeroBytes(raw)

	var req ComputeNodeVPSAuthStartRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}

	st, alreadyRunning, valErr := wp.computeNodeVPSAuthEngine().Start(req)
	req.Password = ""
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

func (wp *WebPanelServer) handleComputeNodeVPSAuthStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	writeJSON(w, http.StatusOK, wp.computeNodeVPSAuthEngine().Status())
}

func (wp *WebPanelServer) handleComputeNodeVPSAuthSubmitCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	defer zeroBytes(raw)

	var req ComputeNodeVPSAuthSubmitCodeRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}
	st, submitErr := wp.computeNodeVPSAuthEngine().SubmitCode(req.Code)
	req.Code = ""
	if submitErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": submitErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleComputeNodeVPSAuthReopen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	st, reopenErr := wp.computeNodeVPSAuthEngine().ReopenBrowser()
	if reopenErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": reopenErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleComputeNodeVPSAuthCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	if !wp.requireComputeNodeVPSAdmin(w) {
		return
	}
	writeJSON(w, http.StatusOK, wp.computeNodeVPSAuthEngine().Cancel())
}
