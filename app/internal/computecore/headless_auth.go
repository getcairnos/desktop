package computecore

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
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
	"time"
)

const (
	DefaultHeadlessAuthTimeout = 300 * time.Second
	MaxHeadlessAuthTimeout     = 900 * time.Second
	defaultCallbackGraceDelay  = 2 * time.Second
)

var (
	ansiCSIRegex            = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCRegex            = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	httpsURLRegex           = regexp.MustCompile(`https://[^\s"'<>` + "`" + `\)\]]+`)
	directLoopbackURLRegex  = regexp.MustCompile(`(?i)https?://(?:127\.0\.0\.1|localhost|\[::1\]):(\d{4,5})(/[^\s"'<>` + "`" + `\)\]]*)?`)
	encodedRedirectURIRegex = regexp.MustCompile(`(?i)redirect_uri=https?%3a%2f%2f(?:127\.0\.0\.1|localhost|%5b::1%5d)%3a(\d{4,5})((?:%2f|/)[^&\s"'<>` + "`" + `\)\]]*)?`)
	sensitiveQueryParamRe   = regexp.MustCompile(`(?i)([?&](?:code|access_token|refresh_token|id_token|client_secret)=)[^&\s"'<>]+`)
)

func sanitizeHeadlessAuthLine(line string) string {
	clean := StripANSIEscapes(line)
	return sensitiveQueryParamRe.ReplaceAllString(clean, "${1}[REDACTED]")
}

// ValidateHeadlessAuthTarget enforces a strict whitelist for `cairn-compute-agent auth <target>`.
// Only "claude", "gemini", and "codex" are permitted (zero command injection).
func ValidateHeadlessAuthTarget(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "claude", "gemini", "codex":
		return trimmed, nil
	case "":
		return "", errors.New("必须指定授权目标 CLI：claude | gemini | codex")
	default:
		return "", fmt.Errorf("安全策略拒绝：不支持的授权目标 %q（白名单仅允许 claude / gemini / codex）", raw)
	}
}

// StripANSIEscapes removes ANSI CSI/OSC escape sequences from CLI output.
func StripANSIEscapes(s string) string {
	s = ansiOSCRegex.ReplaceAllString(s, "")
	s = ansiCSIRegex.ReplaceAllString(s, "")
	return s
}

func trimTrailingURLPunctuation(raw string) string {
	return strings.TrimRight(raw, ".,;:)]}'\"`>")
}

// ExtractOAuthURL extracts the best candidate https:// URL from a line of CLI output.
func ExtractOAuthURL(line string) string {
	clean := StripANSIEscapes(line)
	matches := httpsURLRegex.FindAllString(clean, -1)
	if len(matches) == 0 {
		return ""
	}
	best := ""
	for _, m := range matches {
		u := trimTrailingURLPunctuation(m)
		if u == "" {
			continue
		}
		if IsLikelyOAuthURL(u) {
			return u
		}
		if best == "" {
			best = u
		}
	}
	return best
}

// IsLikelyOAuthURL reports whether an https:// URL looks like an official OAuth authorization link.
func IsLikelyOAuthURL(rawURL string) bool {
	lower := strings.ToLower(strings.TrimSpace(rawURL))
	if !strings.HasPrefix(lower, "https://") {
		return false
	}
	for _, kw := range []string{
		"redirect_uri=",
		"/oauth",
		"authorize",
		"/login",
		"accounts.google.com",
		"claude.ai",
		"anthropic.com",
		"auth.openai.com",
		"chatgpt.com",
		"openai.com",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func isValidLoopbackPort(port int) bool {
	return port >= 1024 && port <= 65535
}

// ExtractLoopbackCallbackPort scans a line of CLI output for a loopback OAuth callback port
// (1024..65535), supporting direct http://127.0.0.1:<port>/..., http://localhost:<port>/...,
// and URL-encoded redirect_uri query parameters inside an https:// OAuth URL.
func ExtractLoopbackCallbackPort(line string) (int, string, bool) {
	clean := StripANSIEscapes(line)

	// 1. Direct loopback URL in CLI output.
	if m := directLoopbackURLRegex.FindStringSubmatch(clean); len(m) >= 2 {
		if p, err := strconv.Atoi(m[1]); err == nil && isValidLoopbackPort(p) {
			cbPath := "/"
			if len(m) >= 3 && strings.TrimSpace(m[2]) != "" {
				cbPath = trimTrailingURLPunctuation(m[2])
			}
			return p, cbPath, true
		}
	}

	// 2. Parse redirect_uri query parameter from any https:// URL on the line.
	for _, raw := range httpsURLRegex.FindAllString(clean, -1) {
		u, err := url.Parse(trimTrailingURLPunctuation(raw))
		if err != nil {
			continue
		}
		redir := strings.TrimSpace(u.Query().Get("redirect_uri"))
		if redir == "" {
			continue
		}
		ru, rErr := url.Parse(redir)
		if rErr != nil {
			continue
		}
		host := strings.ToLower(strings.TrimSpace(ru.Hostname()))
		if host != "127.0.0.1" && host != "localhost" && host != "::1" {
			continue
		}
		if p, pErr := strconv.Atoi(ru.Port()); pErr == nil && isValidLoopbackPort(p) {
			cbPath := ru.Path
			if cbPath == "" {
				cbPath = "/"
			}
			return p, cbPath, true
		}
	}

	// 3. Fallback regex for raw URL-encoded redirect_uri fragments.
	if m := encodedRedirectURIRegex.FindStringSubmatch(clean); len(m) >= 2 {
		if p, err := strconv.Atoi(m[1]); err == nil && isValidLoopbackPort(p) {
			cbPath := "/"
			if len(m) >= 3 && strings.TrimSpace(m[2]) != "" {
				if unesc, err := url.QueryUnescape(m[2]); err == nil && strings.HasPrefix(unesc, "/") {
					cbPath = unesc
				}
			}
			return p, cbPath, true
		}
	}

	return 0, "", false
}

// LoopbackCallbackForwarder is a strictly scoped temporary HTTP reverse proxy bound to a
// validated private/mesh IP that forwards ONLY to http://127.0.0.1:<targetPort>.
// Open proxying and SSRF to any other host/port are impossible by construction.
type LoopbackCallbackForwarder struct {
	bindIP       string
	listenPort   int
	targetPort   int
	listener     net.Listener
	server       *http.Server
	callbackDone chan struct{}
	closeOnce    sync.Once
	cbOnce       sync.Once
}

// StartLoopbackCallbackForwarder starts a private-IP HTTP forwarder to 127.0.0.1:<targetLocalPort>.
// If bindIP:<targetLocalPort> is occupied, it falls back to an ephemeral port on bindIP.
func StartLoopbackCallbackForwarder(
	bindIP string,
	targetLocalPort int,
	graceDelay time.Duration,
	onForward func(method, path string, statusCode int),
) (*LoopbackCallbackForwarder, error) {
	cleanBindIP, err := ValidateHeadlessBindIP(bindIP)
	if err != nil {
		return nil, err
	}
	if !isValidLoopbackPort(targetLocalPort) {
		return nil, fmt.Errorf("无效的本地回调端口: %d（仅允许 1024..65535）", targetLocalPort)
	}
	if graceDelay <= 0 {
		graceDelay = defaultCallbackGraceDelay
	}

	var ln net.Listener
	// When bindIP is loopback (127.0.0.1 / ::1), never attempt to bind targetLocalPort so we cannot
	// race with or steal the child CLI's own 127.0.0.1:<targetLocalPort> callback listener.
	bindParsed := net.ParseIP(cleanBindIP)
	if bindParsed != nil && bindParsed.IsLoopback() {
		ln, err = net.Listen("tcp", net.JoinHostPort(cleanBindIP, "0"))
		if err != nil {
			return nil, fmt.Errorf("在回环地址 %s 上启动回调转发监听失败: %w", cleanBindIP, err)
		}
		if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok && tcpAddr.Port == targetLocalPort {
			// Extremely unlikely collision with targetLocalPort: grab a second ephemeral port first, then release the colliding one.
			altLn, altErr := net.Listen("tcp", net.JoinHostPort(cleanBindIP, "0"))
			_ = ln.Close()
			if altErr != nil {
				return nil, fmt.Errorf("在回环地址 %s 上分配独立回调转发端口失败: %w", cleanBindIP, altErr)
			}
			ln = altLn
		}
	} else {
		preferredAddr := net.JoinHostPort(cleanBindIP, strconv.Itoa(targetLocalPort))
		ln, err = net.Listen("tcp", preferredAddr)
		if err != nil {
			// Fall back to an ephemeral port on the same validated private/mesh bindIP.
			ln, err = net.Listen("tcp", net.JoinHostPort(cleanBindIP, "0"))
			if err != nil {
				return nil, fmt.Errorf("在私网地址 %s 上启动回调转发监听失败: %w", cleanBindIP, err)
			}
		}
	}

	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("无法解析回调转发监听器地址")
	}

	lockedTargetAddr := fmt.Sprintf("127.0.0.1:%d", targetLocalPort)
	targetURL := &url.URL{
		Scheme: "http",
		Host:   lockedTargetAddr,
	}

	// Hard-lock dialer to 127.0.0.1:<targetLocalPort> with Proxy: nil so SSRF to any
	// external host, internal RFC1918 peer, or other loopback port is physically impossible.
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", lockedTargetAddr)
		},
	}

	f := &LoopbackCallbackForwarder{
		bindIP:       cleanBindIP,
		listenPort:   tcpAddr.Port,
		targetPort:   targetLocalPort,
		listener:     ln,
		callbackDone: make(chan struct{}),
	}

	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(targetURL)
			pr.Out.Host = fmt.Sprintf("localhost:%d", targetLocalPort)
		},
		ModifyResponse: func(resp *http.Response) error {
			reqPath := "/"
			reqMethod := ""
			if resp != nil && resp.Request != nil {
				reqMethod = resp.Request.Method
				if resp.Request.URL != nil && resp.Request.URL.Path != "" {
					reqPath = resp.Request.URL.Path
				}
			}
			if onForward != nil {
				onForward(reqMethod, reqPath, resp.StatusCode)
			}
			if !strings.EqualFold(reqPath, "/favicon.ico") {
				f.cbOnce.Do(func() {
					go func() {
						timer := time.NewTimer(graceDelay)
						defer timer.Stop()
						<-timer.C
						close(f.callbackDone)
					}()
				})
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, proxyErr error) {
			http.Error(w, "本地 CLI OAuth 回调服务暂未就绪或已关闭", http.StatusBadGateway)
		},
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		// Reject absolute-URI proxy attempts targeting a non-local authority.
		if r.URL != nil && r.URL.IsAbs() {
			http.Error(w, "Forbidden: open proxy disabled", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})

	f.server = &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = f.server.Serve(ln)
	}()

	return f, nil
}

func (f *LoopbackCallbackForwarder) BindIP() string               { return f.bindIP }
func (f *LoopbackCallbackForwarder) ListenPort() int              { return f.listenPort }
func (f *LoopbackCallbackForwarder) TargetPort() int              { return f.targetPort }
func (f *LoopbackCallbackForwarder) ListenAddr() string           { return net.JoinHostPort(f.bindIP, strconv.Itoa(f.listenPort)) }
func (f *LoopbackCallbackForwarder) CallbackDone() <-chan struct{} { return f.callbackDone }

// Close gracefully stops the temporary callback forwarder.
func (f *LoopbackCallbackForwarder) Close() error {
	var closeErr error
	f.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		closeErr = f.server.Shutdown(ctx)
		_ = f.listener.Close()
	})
	return closeErr
}

// CredentialPathsForTarget returns official credential files for a whitelisted CLI target.
func CredentialPathsForTarget(target, homeDir string) []string {
	home := strings.TrimSpace(homeDir)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(target)) {
	case "claude":
		return []string{
			filepath.Join(home, ".claude", ".credentials.json"),
			filepath.Join(home, ".claude.json"),
		}
	case "gemini":
		return []string{
			filepath.Join(home, ".gemini", "oauth_creds.json"),
			filepath.Join(home, ".gemini", "google_accounts.json"),
		}
	case "codex":
		return []string{
			filepath.Join(home, ".codex", "auth.json"),
		}
	default:
		return nil
	}
}

// TightenAuthCredentialPermissions ensures existing official CLI credential files are chmod 0600 on Unix.
func TightenAuthCredentialPermissions(target, homeDir string) ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	var tightened []string
	for _, p := range CredentialPathsForTarget(target, homeDir) {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		if st.Mode().Perm()&0077 != 0 {
			if err := os.Chmod(p, 0600); err != nil {
				return tightened, fmt.Errorf("收紧凭证文件权限失败 (%s): %w", p, err)
			}
			tightened = append(tightened, p)
		}
	}
	return tightened, nil
}

// HeadlessAuthOptions configures a headless OAuth CLI authorization session.
type HeadlessAuthOptions struct {
	Target              string
	BindIP              string
	Timeout             time.Duration
	CallbackGraceDelay  time.Duration
	PostCallbackWait    time.Duration
	HomeDir             string
	Stdin               io.Reader
	Stdout              io.Writer
	Stderr              io.Writer
	OnAuthURL           func(target, authURL string)
	BuildCommandFn      func(ctx context.Context, target string) (*exec.Cmd, error)
	EndpointsFn         func(port int) []GatewayEndpointCandidate
}

// HeadlessAuthResult summarizes the outcome of a headless OAuth session.
type HeadlessAuthResult struct {
	Target            string
	BindIP            string
	AuthURL           string
	LocalCallbackPort int
	ProxyListenPort   int
	CallbackForwarded bool
	TightenedFiles    []string
	SettingsUpdated   bool
}

func defaultHeadlessAuthCommand(ctx context.Context, target string) (*exec.Cmd, error) {
	binPath := ResolveCLIBinaryPath(target)
	if binPath == "" {
		return nil, fmt.Errorf("未检测到 %s 官方 CLI，请先安装后再执行授权", target)
	}
	var args []string
	switch target {
	case "claude":
		args = []string{"auth", "login"}
	case "gemini":
		args = []string{"-p", "hi"}
	case "codex":
		args = []string{"login"}
	default:
		return nil, fmt.Errorf("不支持的授权目标: %s", target)
	}
	return exec.CommandContext(ctx, binPath, args...), nil
}

func headlessAuthEnv(base []string, target string) []string {
	var overrides map[string]string
	var stripKeys map[string]bool
	if strings.EqualFold(strings.TrimSpace(target), "gemini") {
		// Gemini CLI 0.74.1 requires GOOGLE_GENAI_USE_GCA=true and a non-empty DISPLAY (without NO_BROWSER=1)
		// to enter authWithWeb() loopback OAuth callback mode in headless environments.
		overrides = map[string]string{
			"GOOGLE_GENAI_USE_GCA": "true",
			"DISPLAY":              ":99",
			"BROWSER":              "echo",
		}
		stripKeys = map[string]bool{
			"NO_BROWSER":      true,
			"WAYLAND_DISPLAY": true,
		}
	} else {
		overrides = map[string]string{
			"BROWSER":         "echo",
			"DISPLAY":         "",
			"WAYLAND_DISPLAY": "",
			"NO_BROWSER":      "1",
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k := kv
		if idx := strings.IndexByte(kv, '='); idx >= 0 {
			k = kv[:idx]
		}
		if _, replaced := overrides[k]; replaced {
			continue
		}
		if stripKeys[k] {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

// RunHeadlessAuth runs an official CLI login flow in headless mode, intercepts the OAuth URL
// and loopback callback port, starts a strictly scoped private-IP callback forwarder, and
// tightens credential file permissions upon completion.
func RunHeadlessAuth(ctx context.Context, opts HeadlessAuthOptions) (*HeadlessAuthResult, error) {
	target, err := ValidateHeadlessAuthTarget(opts.Target)
	if err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultHeadlessAuthTimeout
	}
	if timeout > MaxHeadlessAuthTimeout {
		return nil, fmt.Errorf("--timeout 超过允许上限 %ds", int(MaxHeadlessAuthTimeout.Seconds()))
	}

	endpointsFn := opts.EndpointsFn
	if endpointsFn == nil {
		endpointsFn = DetectGatewayEndpoints
	}
	bindIP, err := ResolveSafeHeadlessBindIP(opts.BindIP, endpointsFn(DefaultHeadlessGatewayPort))
	if err != nil {
		return nil, err
	}
	if bindIP == "" {
		return nil, errors.New("安全策略拒绝：未检测到可用的私网或异地组网 IP，严禁监听 0.0.0.0/公网地址；请先连接异地组网或通过 --bind 指定私网 IP")
	}

	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	graceDelay := opts.CallbackGraceDelay
	if graceDelay <= 0 {
		graceDelay = defaultCallbackGraceDelay
	}
	postCallbackWait := opts.PostCallbackWait
	if postCallbackWait <= 0 {
		postCallbackWait = 5 * time.Second
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	buildCmd := opts.BuildCommandFn
	if buildCmd == nil {
		buildCmd = defaultHeadlessAuthCommand
	}
	cmd, err := buildCmd(runCtx, target)
	if err != nil {
		return nil, err
	}
	baseEnv := cmd.Env
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	cmd.Env = headlessAuthEnv(baseEnv, target)
	var stdinPipe io.WriteCloser
	if target == "gemini" {
		sp, spErr := cmd.StdinPipe()
		if spErr != nil {
			return nil, fmt.Errorf("创建 stdin 管道失败: %w", spErr)
		}
		stdinPipe = sp
	} else if opts.Stdin != nil {
		if _, isFile := opts.Stdin.(*os.File); isFile {
			cmd.Stdin = opts.Stdin
		} else {
			sp, spErr := cmd.StdinPipe()
			if spErr != nil {
				return nil, fmt.Errorf("创建 stdin 管道失败: %w", spErr)
			}
			stdinPipe = sp
		}
	}
	ConfigureSubprocess(cmd)

	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stdout 管道失败: %w", err)
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("创建 stderr 管道失败: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 %s 登录进程失败: %w", target, err)
	}
	if stdinPipe != nil {
		defer func() { _ = stdinPipe.Close() }()
		if target == "gemini" {
			_, _ = io.WriteString(stdinPipe, "y\n")
		}
		if opts.Stdin != nil {
			go func() {
				_, _ = io.Copy(stdinPipe, opts.Stdin)
				_ = stdinPipe.Close()
			}()
		} else {
			_ = stdinPipe.Close()
		}
	}

	var (
		mu                   sync.Mutex
		authURL              string
		lastReportedURL      string
		onAuthWG             sync.WaitGroup
		cbPort               int
		cbPath               string
		proxyListenPort      int
		forwarder            *LoopbackCallbackForwarder
		cbForwarded          bool
		urlGuidancePrinted   bool
		proxyGuidancePrinted bool
		cbDoneCh             = make(chan struct{})
		cbDoneClosed         bool
	)

	closeForwarder := func() {
		mu.Lock()
		fw := forwarder
		forwarder = nil
		mu.Unlock()
		if fw != nil {
			_ = fw.Close()
		}
	}
	defer closeForwarder()

	printGuidanceLocked := func() {
		if authURL != "" && !urlGuidancePrinted {
			urlGuidancePrinted = true
			fmt.Fprintf(stdout, "\n================ 无头 OAuth 极简授权引导 (%s) ================\n", target)
			fmt.Fprintf(stdout, "1. 请在你的专业指纹浏览器（如 AdsPower，确保与该节点使用同一固定出口 IP）打开以下官方授权链接：\n")
			fmt.Fprintf(stdout, "   %s\n", authURL)
		}
		if forwarder != nil && !proxyGuidancePrinted {
			proxyGuidancePrinted = true
			if !urlGuidancePrinted {
				fmt.Fprintf(stdout, "\n================ 无头 OAuth 极简授权引导 (%s) ================\n", target)
			}
			fmt.Fprintf(stdout, "2. 临时私网回调转发已就绪（仅转发至本机 127.0.0.1:%d，严禁公网暴露）：\n", forwarder.TargetPort())
			fmt.Fprintf(stdout, "   私网监听地址 : http://%s\n", forwarder.ListenAddr())
			displayPath := cbPath
			if displayPath == "" {
				displayPath = "/"
			}
			fmt.Fprintf(stdout, "3. 浏览器完成登录后若跳转到 http://localhost:%d%s... 或 http://127.0.0.1:%d%s...：\n",
				forwarder.TargetPort(), displayPath, forwarder.TargetPort(), displayPath)
			fmt.Fprintf(stdout, "   请将浏览器地址栏中的 localhost:%d（或 127.0.0.1:%d）替换为 %s 后回车即可完成回传。\n",
				forwarder.TargetPort(), forwarder.TargetPort(), forwarder.ListenAddr())
			fmt.Fprintf(stdout, "================================================================\n\n")
		}
	}

	handleLine := func(line string, dst io.Writer) {
		mu.Lock()
		defer mu.Unlock()

		if dst != nil {
			if sanitized := sanitizeHeadlessAuthLine(line); strings.TrimSpace(sanitized) != "" {
				fmt.Fprintln(dst, sanitized)
			}
		}

		if u := ExtractOAuthURL(line); u != "" {
			if authURL == "" || (!IsLikelyOAuthURL(authURL) && IsLikelyOAuthURL(u)) {
				prevURL := authURL
				authURL = u
				if urlGuidancePrinted && prevURL != authURL {
					fmt.Fprintf(stdout, "[AUTH] 截获官方授权链接: %s\n", authURL)
				}
				if opts.OnAuthURL != nil && authURL != lastReportedURL && strings.HasPrefix(strings.ToLower(authURL), "https://") {
					lastReportedURL = authURL
					cb := opts.OnAuthURL
					uCopy := authURL
					onAuthWG.Add(1)
					go func() {
						defer onAuthWG.Done()
						cb(target, uCopy)
					}()
				}
			}
		}

		if forwarder == nil {
			if port, path, ok := ExtractLoopbackCallbackPort(line); ok {
				cbPort = port
				cbPath = path
				fw, fwErr := StartLoopbackCallbackForwarder(bindIP, port, graceDelay, func(method, reqPath string, statusCode int) {
					// Never log query parameters (may contain OAuth code/state).
					mu.Lock()
					fmt.Fprintf(stdout, "[AUTH] 已安全转发回调请求: %s %s -> HTTP %d\n", method, reqPath, statusCode)
					if !strings.EqualFold(reqPath, "/favicon.ico") {
						cbForwarded = true
					}
					mu.Unlock()
				})
				if fwErr != nil {
					fmt.Fprintf(stderr, "[WARN] 启动私网回调转发器失败: %v\n", fwErr)
				} else {
					forwarder = fw
					proxyListenPort = fw.ListenPort()
					go func(ch <-chan struct{}) {
						select {
						case <-ch:
							mu.Lock()
							if !cbDoneClosed {
								cbDoneClosed = true
								close(cbDoneCh)
							}
							mu.Unlock()
						case <-runCtx.Done():
							return
						}
					}(fw.CallbackDone())
				}
			}
		}

		if (authURL != "" && (forwarder != nil || IsLikelyOAuthURL(authURL))) || forwarder != nil {
			printGuidanceLocked()
		}
	}

	var scanWG sync.WaitGroup
	scanPipe := func(r io.Reader, dst io.Writer) {
		defer scanWG.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 256*1024)
		for sc.Scan() {
			handleLine(sc.Text(), dst)
		}
	}
	scanWG.Add(2)
	go scanPipe(outPipe, stdout)
	go scanPipe(errPipe, stderr)

	waitCh := make(chan error, 1)
	go func() {
		scanWG.Wait()
		waitCh <- cmd.Wait()
	}()

	var cmdErr error
	select {
	case cmdErr = <-waitCh:
	case <-cbDoneCh:
		// Callback was delivered and browser grace window elapsed; give child CLI a moment to flush creds.
		select {
		case cmdErr = <-waitCh:
		case <-time.After(postCallbackWait):
			cancel()
			<-waitCh
			cmdErr = nil
		}
	case <-runCtx.Done():
		<-waitCh
		waitOnAuthCallbacks(&onAuthWG, 5*time.Second)
		return nil, fmt.Errorf("授权超时或已取消 (%s): %w", target, runCtx.Err())
	}

	closeForwarder()
	waitOnAuthCallbacks(&onAuthWG, 5*time.Second)

	mu.Lock()
	res := &HeadlessAuthResult{
		Target:            target,
		BindIP:            bindIP,
		AuthURL:           authURL,
		LocalCallbackPort: cbPort,
		ProxyListenPort:   proxyListenPort,
		CallbackForwarded: cbForwarded,
	}
	mu.Unlock()

	tightened, tErr := TightenAuthCredentialPermissions(target, opts.HomeDir)
	if tErr != nil {
		fmt.Fprintf(stderr, "[WARN] %v\n", tErr)
	}
	res.TightenedFiles = tightened

	if target == "gemini" {
		if updated, sErr := EnsureGeminiOAuthSettings(opts.HomeDir); sErr != nil {
			fmt.Fprintf(stderr, "[WARN] 自动补齐 Gemini settings.json 失败: %v\n", sErr)
		} else {
			res.SettingsUpdated = updated
		}
	}

	if cmdErr != nil && !res.CallbackForwarded {
		return res, fmt.Errorf("%s 登录进程异常退出: %w", target, cmdErr)
	}
	return res, nil
}

func waitOnAuthCallbacks(wg *sync.WaitGroup, maxWait time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(maxWait):
	}
}
