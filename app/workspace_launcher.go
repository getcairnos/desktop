package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	WorkspaceSlotFollowRouter = "follow_router"
	MaxWorkspacesCount        = 24
)

var validWorkspaceIDRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// WorkspaceProfile defines a persistent isolated digital identity browser workspace.
type WorkspaceProfile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IANATZ     string `json:"iana_tz"`
	Locale     string `json:"locale"`
	AcceptLang string `json:"accept_lang,omitempty"`
	SlotID     string `json:"slot_id"` // "follow_router" or router slot_id (e.g. "slot_12")
	SlotLabel  string `json:"slot_label,omitempty"`
	Browser    string `json:"browser,omitempty"` // "auto" | "chrome" | "edge"
	StartURL   string `json:"start_url,omitempty"`
	CreatedAt  string `json:"created_at,omitempty"`
}

// WorkspaceSlotOption represents a router proxy line available for per-workspace locking.
type WorkspaceSlotOption struct {
	SlotID            string `json:"slot_id"`
	Name              string `json:"name"`
	Protocol          string `json:"protocol,omitempty"`
	CountryCode       string `json:"country_code,omitempty"`
	CountryName       string `json:"country_name,omitempty"`
	IANATZ            string `json:"iana_tz,omitempty"`
	RecommendedLocale string `json:"recommended_locale,omitempty"`
	AcceptLanguage    string `json:"accept_language,omitempty"`
	ExitIP            string `json:"exit_ip,omitempty"`
	LatencyMs         int    `json:"latency_ms,omitempty"`
	IsResidential     bool   `json:"is_residential,omitempty"`
	Healthy           bool   `json:"healthy"`
}

type InstalledBrowserInfo struct {
	ID        string `json:"id"` // "chrome" | "edge"
	Label     string `json:"label"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
}

type WorkspaceItemStatus struct {
	Profile           WorkspaceProfile `json:"profile"`
	ProfileDir        string           `json:"profile_dir"`
	Running           bool             `json:"running"`
	PID               int              `json:"pid,omitempty"`
	BridgeActive      bool             `json:"bridge_active"`
	BridgeAddr        string           `json:"bridge_addr,omitempty"`
	ActiveConnections int64            `json:"active_connections"`
	TotalConnections  int64            `json:"total_connections"`
	LastTarget        string           `json:"last_target,omitempty"`
	LastError         string           `json:"last_error,omitempty"`
}

type WorkspaceManagerStatus struct {
	SupportedSlots bool                  `json:"supported_slots"`
	Paired         bool                  `json:"paired"`
	Browsers       []InstalledBrowserInfo `json:"browsers"`
	Slots          []WorkspaceSlotOption `json:"slots"`
	Workspaces     []WorkspaceItemStatus `json:"workspaces"`
}

func DefaultWorkspaceTemplates() []WorkspaceProfile {
	return []WorkspaceProfile{
		{
			ID:         "ws-us-main",
			Name:       "美区主力舱 · 芝加哥",
			IANATZ:     "America/Chicago",
			Locale:     "en-US",
			AcceptLang: "en-US,en;q=0.9",
			SlotID:     WorkspaceSlotFollowRouter,
			Browser:    "auto",
			StartURL:   "https://claude.ai",
		},
		{
			ID:         "ws-jp-work",
			Name:       "日区工作舱 · 东京",
			IANATZ:     "Asia/Tokyo",
			Locale:     "ja-JP",
			AcceptLang: "ja-JP,ja;q=0.9,en-US;q=0.8",
			SlotID:     WorkspaceSlotFollowRouter,
			Browser:    "auto",
			StartURL:   "https://chatgpt.com",
		},
		{
			ID:         "ws-gb-ops",
			Name:       "英区运营舱 · 伦敦",
			IANATZ:     "Europe/London",
			Locale:     "en-GB",
			AcceptLang: "en-GB,en;q=0.9",
			SlotID:     WorkspaceSlotFollowRouter,
			Browser:    "auto",
			StartURL:   "https://claude.ai",
		},
	}
}

func SanitizeWorkspaceID(raw string) string {
	clean := validWorkspaceIDRe.ReplaceAllString(strings.TrimSpace(raw), "-")
	clean = strings.Trim(clean, "-_")
	if len(clean) > 40 {
		clean = clean[:40]
	}
	return strings.ToLower(clean)
}

func DeriveAcceptLanguage(locale string) string {
	loc := strings.TrimSpace(locale)
	if loc == "" {
		return "en-US,en;q=0.9"
	}
	primary := loc
	if idx := strings.IndexAny(loc, "-_"); idx > 0 {
		primary = loc[:idx]
	}
	if strings.EqualFold(primary, loc) {
		return loc
	}
	if strings.EqualFold(primary, "en") {
		return fmt.Sprintf("%s,en;q=0.9", loc)
	}
	return fmt.Sprintf("%s,%s;q=0.9,en-US;q=0.8,en;q=0.7", loc, strings.ToLower(primary))
}

func NormalizeWorkspaceProfile(ws WorkspaceProfile) (WorkspaceProfile, error) {
	ws.ID = SanitizeWorkspaceID(ws.ID)
	if ws.ID == "" {
		ws.ID = fmt.Sprintf("ws-%d", time.Now().UnixMilli()%1000000)
	}
	ws.Name = strings.TrimSpace(ws.Name)
	if ws.Name == "" {
		return WorkspaceProfile{}, fmt.Errorf("工作舱名称不能为空")
	}
	ws.IANATZ = strings.TrimSpace(ws.IANATZ)
	if ws.IANATZ == "" {
		ws.IANATZ = "America/Chicago"
	}
	ws.Locale = strings.TrimSpace(ws.Locale)
	if ws.Locale == "" {
		ws.Locale = "en-US"
	}
	ws.AcceptLang = strings.TrimSpace(ws.AcceptLang)
	if ws.AcceptLang == "" {
		ws.AcceptLang = DeriveAcceptLanguage(ws.Locale)
	}
	ws.SlotID = strings.TrimSpace(ws.SlotID)
	if ws.SlotID == "" {
		ws.SlotID = WorkspaceSlotFollowRouter
	}
	ws.SlotLabel = strings.TrimSpace(ws.SlotLabel)
	switch strings.ToLower(strings.TrimSpace(ws.Browser)) {
	case "chrome":
		ws.Browser = "chrome"
	case "edge", "msedge":
		ws.Browser = "edge"
	default:
		ws.Browser = "auto"
	}
	ws.StartURL = strings.TrimSpace(ws.StartURL)
	if ws.StartURL == "" {
		ws.StartURL = "https://claude.ai"
	} else if !strings.HasPrefix(strings.ToLower(ws.StartURL), "http://") &&
		!strings.HasPrefix(strings.ToLower(ws.StartURL), "https://") &&
		!strings.HasPrefix(strings.ToLower(ws.StartURL), "about:") {
		ws.StartURL = "https://" + ws.StartURL
	}
	return ws, nil
}

func GetWorkspacesRootDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "workspaces")
}

// DetectWorkspaceBrowsers discovers locally installed Google Chrome and Microsoft Edge executables.
func DetectWorkspaceBrowsers() []InstalledBrowserInfo {
	progFiles := os.Getenv("ProgramFiles")
	if progFiles == "" {
		progFiles = `C:\Program Files`
	}
	progFilesX86 := os.Getenv("ProgramFiles(x86)")
	if progFilesX86 == "" {
		progFilesX86 = `C:\Program Files (x86)`
	}
	localApp := os.Getenv("LOCALAPPDATA")

	chromePath := findFirstExistingExe(
		readAppPathRegistry("chrome.exe"),
		filepath.Join(progFiles, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(progFilesX86, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"),
	)
	edgePath := findFirstExistingExe(
		readAppPathRegistry("msedge.exe"),
		filepath.Join(progFilesX86, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(progFiles, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(localApp, "Microsoft", "Edge", "Application", "msedge.exe"),
	)

	return []InstalledBrowserInfo{
		{ID: "chrome", Label: "Google Chrome", Installed: chromePath != "", Path: chromePath},
		{ID: "edge", Label: "Microsoft Edge", Installed: edgePath != "", Path: edgePath},
	}
}

func readAppPathRegistry(exeName string) string {
	sub := `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + exeName
	if v, ok, err := regReadString(hkeyLocalMachine, sub, ""); err == nil && ok && strings.TrimSpace(v) != "" {
		return strings.Trim(strings.TrimSpace(v), `"`)
	}
	if v, ok, err := regReadString(hkeyCurrentUser, sub, ""); err == nil && ok && strings.TrimSpace(v) != "" {
		return strings.Trim(strings.TrimSpace(v), `"`)
	}
	return ""
}

func findFirstExistingExe(candidates ...string) string {
	for _, c := range candidates {
		clean := strings.Trim(strings.TrimSpace(c), `"`)
		if clean != "" && fileExists(clean) {
			return clean
		}
	}
	return ""
}

func resolveBrowserExecutable(preferred string, browsers []InstalledBrowserInfo) (InstalledBrowserInfo, error) {
	byID := map[string]InstalledBrowserInfo{}
	for _, b := range browsers {
		byID[b.ID] = b
	}
	pref := strings.ToLower(strings.TrimSpace(preferred))
	if pref == "chrome" || pref == "edge" {
		if b, ok := byID[pref]; ok && b.Installed {
			return b, nil
		}
	}
	for _, id := range []string{"chrome", "edge"} {
		if b, ok := byID[id]; ok && b.Installed {
			return b, nil
		}
	}
	return InstalledBrowserInfo{}, fmt.Errorf("未检测到本机安装 Google Chrome 或 Microsoft Edge 浏览器")
}

// BuildWorkspaceChildEnv builds a process-scoped environment that sets TZ and LANG for Chromium
// while stripping inherited proxy env vars so each workspace stays 100% isolated without Windows sign-out.
func BuildWorkspaceChildEnv(baseEnv []string, ianaTZ, locale string) []string {
	blockedKeys := map[string]bool{
		"TZ":          true,
		"LANG":        true,
		"LC_ALL":      true,
		"LC_TIME":     true,
		"LANGUAGE":    true,
		"HTTP_PROXY":  true,
		"HTTPS_PROXY": true,
		"ALL_PROXY":   true,
		"NO_PROXY":    true,
	}
	out := make([]string, 0, len(baseEnv)+4)
	for _, kv := range baseEnv {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		keyUpper := strings.ToUpper(strings.TrimSpace(kv[:eq]))
		if blockedKeys[keyUpper] {
			continue
		}
		out = append(out, kv)
	}
	tz := strings.TrimSpace(ianaTZ)
	if tz == "" {
		tz = "America/Chicago"
	}
	loc := strings.TrimSpace(locale)
	if loc == "" {
		loc = "en-US"
	}
	langUTF8 := strings.ReplaceAll(loc, "-", "_") + ".UTF-8"
	out = append(out,
		"TZ="+tz,
		"LANG="+langUTF8,
		"LC_TIME="+langUTF8,
	)
	return out
}

// BuildWorkspaceBrowserArgs constructs isolated Chromium CLI arguments including profile dir,
// UI/Accept-Language, WebRTC non-proxied UDP leak protection, and optional local slot-locked proxy.
func BuildWorkspaceBrowserArgs(profileDir string, ws WorkspaceProfile, localBridgeAddr string) []string {
	accept := strings.TrimSpace(ws.AcceptLang)
	if accept == "" {
		accept = DeriveAcceptLanguage(ws.Locale)
	}
	args := []string{
		"--user-data-dir=" + profileDir,
		"--lang=" + ws.Locale,
		"--accept-lang=" + accept,
		"--no-first-run",
		"--no-default-browser-check",
		"--new-window",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--force-webrtc-ip-handling-policy",
	}
	if strings.TrimSpace(localBridgeAddr) != "" {
		args = append(args,
			"--proxy-server=http://"+strings.TrimSpace(localBridgeAddr),
			"--proxy-bypass-list=127.0.0.1;localhost",
		)
	}
	startURL := strings.TrimSpace(ws.StartURL)
	if startURL == "" {
		startURL = "https://claude.ai"
	}
	args = append(args, startURL)
	return args
}

type prefixedNetConn struct {
	net.Conn
	reader io.Reader
}

func (c *prefixedNetConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

func (c *prefixedNetConn) CloseWrite() error {
	if tcp, ok := c.Conn.(*net.TCPConn); ok {
		return tcp.CloseWrite()
	}
	return nil
}

// WorkspaceBridgeProxy is a per-workspace 127.0.0.1 HTTP/CONNECT proxy that bridges traffic
// through the paired Cairn Router's /api/ai-butler/workspace-tunnel?slot_id=<slot>&target=<host:port>.
type WorkspaceBridgeProxy struct {
	workspaceID string
	getSlotID   func() string
	getConn     func() (routerBaseURL, bearerToken string)

	listener   net.Listener
	server     *http.Server
	addr       string
	activeConn atomic.Int64
	totalConn  atomic.Int64

	mu         sync.Mutex
	lastTarget string
	lastError  string
}

func StartWorkspaceBridgeProxy(
	workspaceID string,
	getSlotID func() string,
	getConn func() (routerBaseURL, bearerToken string),
) (*WorkspaceBridgeProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &WorkspaceBridgeProxy{
		workspaceID: workspaceID,
		getSlotID:   getSlotID,
		getConn:     getConn,
		listener:    ln,
		addr:        ln.Addr().String(),
	}
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 15 * time.Second,
	}
	go func() {
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

func (p *WorkspaceBridgeProxy) Addr() string {
	return p.addr
}

func (p *WorkspaceBridgeProxy) Close() {
	if p.server != nil {
		_ = p.server.Close()
	}
	if p.listener != nil {
		_ = p.listener.Close()
	}
}

func (p *WorkspaceBridgeProxy) Stats() (active, total int64, lastTarget, lastErr string) {
	p.mu.Lock()
	lt := p.lastTarget
	le := p.lastError
	p.mu.Unlock()
	return p.activeConn.Load(), p.totalConn.Load(), lt, le
}

func (p *WorkspaceBridgeProxy) recordTarget(target string) {
	p.mu.Lock()
	p.lastTarget = target
	p.mu.Unlock()
}

func (p *WorkspaceBridgeProxy) recordError(errStr string) {
	p.mu.Lock()
	p.lastError = errStr
	p.mu.Unlock()
}

func normalizeTargetHostPort(rawHost, scheme string) string {
	h := strings.TrimSpace(rawHost)
	if h == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(h); err == nil {
		return h
	}
	if strings.EqualFold(scheme, "https") {
		return net.JoinHostPort(h, "443")
	}
	return net.JoinHostPort(h, "80")
}

func openRouterWorkspaceTunnel(ctx context.Context, routerBaseURL, bearerToken, slotID, targetHostPort string) (net.Conn, int, string, error) {
	if strings.TrimSpace(bearerToken) == "" {
		return nil, http.StatusUnauthorized, "", fmt.Errorf("尚未配对成蹊路由器，无法建立锁线隧道")
	}
	u, err := url.Parse(strings.TrimSpace(routerBaseURL))
	if err != nil || u.Host == "" {
		return nil, 0, "", fmt.Errorf("无效的路由器地址 %q", routerBaseURL)
	}
	routerAddr := u.Host
	if _, _, splitErr := net.SplitHostPort(routerAddr); splitErr != nil {
		port := "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
		routerAddr = net.JoinHostPort(routerAddr, port)
	}

	dialer := net.Dialer{Timeout: 8 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", routerAddr)
	if err != nil {
		return nil, 0, "", err
	}

	_ = rawConn.SetDeadline(time.Now().Add(12 * time.Second))
	q := url.Values{}
	q.Set("slot_id", slotID)
	q.Set("target", targetHostPort)
	reqPath := "/api/ai-butler/workspace-tunnel?" + q.Encode()

	var reqBuf bytes.Buffer
	fmt.Fprintf(&reqBuf, "GET %s HTTP/1.1\r\n", reqPath)
	fmt.Fprintf(&reqBuf, "Host: %s\r\n", u.Host)
	fmt.Fprintf(&reqBuf, "Authorization: Bearer %s\r\n", strings.TrimSpace(bearerToken))
	fmt.Fprintf(&reqBuf, "Connection: Upgrade\r\n")
	fmt.Fprintf(&reqBuf, "Upgrade: cairn-workspace-tunnel\r\n")
	fmt.Fprintf(&reqBuf, "X-Cairn-Workspace-Slot: %s\r\n", slotID)
	fmt.Fprintf(&reqBuf, "User-Agent: %s/%s\r\n\r\n", AppNameEN, AppVersion)

	if _, err := rawConn.Write(reqBuf.Bytes()); err != nil {
		_ = rawConn.Close()
		return nil, 0, "", err
	}

	br := bufio.NewReaderSize(rawConn, 8192)
	dummyReq, _ := http.NewRequest(http.MethodGet, routerBaseURL+reqPath, nil)
	resp, err := http.ReadResponse(br, dummyReq)
	if err != nil {
		_ = rawConn.Close()
		return nil, 0, "", err
	}

	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		_ = rawConn.Close()
		bodyText := summarizeSingleLine(string(errBody), 140)
		return nil, resp.StatusCode, bodyText, fmt.Errorf("路由器锁线隧道返回 HTTP %d: %s", resp.StatusCode, bodyText)
	}

	_ = rawConn.SetDeadline(time.Time{})
	if n := br.Buffered(); n > 0 {
		head := make([]byte, n)
		_, _ = io.ReadFull(br, head)
		return &prefixedNetConn{
			Conn:   rawConn,
			reader: io.MultiReader(bytes.NewReader(head), rawConn),
		}, resp.StatusCode, "", nil
	}
	return rawConn, resp.StatusCode, "", nil
}

func (p *WorkspaceBridgeProxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	slotID := ""
	if p.getSlotID != nil {
		slotID = strings.TrimSpace(p.getSlotID())
	}
	routerBase, token := "", ""
	if p.getConn != nil {
		routerBase, token = p.getConn()
	}

	p.totalConn.Add(1)
	p.activeConn.Add(1)
	defer p.activeConn.Add(-1)

	if r.Method == http.MethodConnect {
		target := normalizeTargetHostPort(r.Host, "https")
		if target == "" {
			http.Error(w, "missing CONNECT target", http.StatusBadRequest)
			return
		}
		p.recordTarget(target)

		var upstream net.Conn
		var err error
		if slotID == "" || slotID == WorkspaceSlotFollowRouter {
			dialer := net.Dialer{Timeout: 10 * time.Second}
			upstream, err = dialer.DialContext(r.Context(), "tcp", target)
		} else {
			upstream, _, _, err = openRouterWorkspaceTunnel(r.Context(), routerBase, token, slotID, target)
		}
		if err != nil {
			p.recordError(summarizeSingleLine(err.Error(), 120))
			http.Error(w, "workspace tunnel failed: "+err.Error(), http.StatusBadGateway)
			return
		}

		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			http.Error(w, "hijacking not supported", http.StatusInternalServerError)
			return
		}
		clientConn, clientBuf, err := hj.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}

		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		var clientReader io.Reader = clientConn
		if clientBuf != nil && clientBuf.Reader.Buffered() > 0 {
			head := make([]byte, clientBuf.Reader.Buffered())
			_, _ = io.ReadFull(clientBuf.Reader, head)
			clientReader = io.MultiReader(bytes.NewReader(head), clientConn)
		}

		p.recordError("")
		relayBidirectional(clientConn, clientReader, upstream)
		return
	}

	// Plain HTTP proxy request (e.g. http://...)
	targetHost := r.URL.Host
	if targetHost == "" {
		targetHost = r.Host
	}
	target := normalizeTargetHostPort(targetHost, "http")
	if target == "" {
		http.Error(w, "missing target host", http.StatusBadRequest)
		return
	}
	p.recordTarget(target)

	var upstream net.Conn
	var err error
	if slotID == "" || slotID == WorkspaceSlotFollowRouter {
		dialer := net.Dialer{Timeout: 10 * time.Second}
		upstream, err = dialer.DialContext(r.Context(), "tcp", target)
	} else {
		upstream, _, _, err = openRouterWorkspaceTunnel(r.Context(), routerBase, token, slotID, target)
	}
	if err != nil {
		p.recordError(summarizeSingleLine(err.Error(), 120))
		http.Error(w, "workspace HTTP tunnel failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.URL.Scheme = ""
	outReq.URL.Host = ""
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authenticate")
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Set("Connection", "close")

	if err := outReq.Write(upstream); err != nil {
		p.recordError(summarizeSingleLine(err.Error(), 120))
		http.Error(w, "upstream write failed: "+err.Error(), http.StatusBadGateway)
		return
	}

	resp, err := http.ReadResponse(bufio.NewReader(upstream), outReq)
	if err != nil {
		p.recordError(summarizeSingleLine(err.Error(), 120))
		http.Error(w, "upstream read failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	p.recordError("")
	for k, vals := range resp.Header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

type halfCloser interface {
	CloseWrite() error
}

func relayBidirectional(clientConn net.Conn, clientReader io.Reader, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, clientReader)
		if hc, ok := upstream.(halfCloser); ok {
			_ = hc.CloseWrite()
		} else if tcp, ok := upstream.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()

	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upstream)
		if tcp, ok := clientConn.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()

	wg.Wait()
	_ = upstream.Close()
	_ = clientConn.Close()
}

// ParseWorkspaceSlotsPayload parses GET /api/ai-butler/workspace-slots flexibly.
func ParseWorkspaceSlotsPayload(raw map[string]any) []WorkspaceSlotOption {
	out := []WorkspaceSlotOption{
		{
			SlotID:  WorkspaceSlotFollowRouter,
			Name:    "跟随路由器智能分流（默认）",
			Healthy: true,
		},
	}
	inner := nestedPayload(raw)
	if inner == nil {
		return out
	}
	for _, sm := range mapSliceOfMaps(inner, "slots", "items", "lines", "proxies") {
		id := firstString(sm, "slot_id", "id")
		if id == "" || id == WorkspaceSlotFollowRouter {
			continue
		}
		name := firstNonEmptyStr(firstString(sm, "name", "slot_name", "label", "tag"), id)
		cc := strings.ToUpper(firstString(sm, "country_code", "country"))
		if len(cc) > 2 {
			cc = ""
		}
		healthy := true
		if b, ok := mapBool(sm, "healthy", "alive", "ready", "ok", "enabled"); ok {
			healthy = b
		}
		isRes, _ := mapBool(sm, "is_residential")
		out = append(out, WorkspaceSlotOption{
			SlotID:            id,
			Name:              name,
			Protocol:          firstString(sm, "protocol"),
			CountryCode:       cc,
			CountryName:       firstString(sm, "country", "country_name"),
			IANATZ:            firstString(sm, "iana_tz", "timezone"),
			RecommendedLocale: firstString(sm, "recommended_locale", "locale"),
			AcceptLanguage:    firstString(sm, "accept_language"),
			ExitIP:            firstString(sm, "exit_ip", "ip"),
			LatencyMs:         mapInt(sm, "latency_ms", "latency"),
			IsResidential:     isRes,
			Healthy:           healthy,
		})
	}
	return out
}

type workspaceRuntimeEntry struct {
	pid   int
	proxy *WorkspaceBridgeProxy
}

// WorkspaceManager coordinates persistent identity workspace profiles, router slot options,
// per-workspace 127.0.0.1 slot-locked bridges, and sign-out-free Chromium processes.
type WorkspaceManager struct {
	mu             sync.Mutex
	rootDir        string
	getProfiles    func() []WorkspaceProfile
	setProfiles    func([]WorkspaceProfile) error
	getRouterConn  func() (routerIP string, routerPort int, creds *PairingCache)
	detectBrowsers func() []InstalledBrowserInfo
	clientOverride *RouterClient
	runtimes       map[string]*workspaceRuntimeEntry
	cachedSlots    []WorkspaceSlotOption
	supportedSlots bool
	activeProcs    int
	procIdleCh     chan struct{}
	stopped        bool
}

func NewWorkspaceManager(
	getProfiles func() []WorkspaceProfile,
	setProfiles func([]WorkspaceProfile) error,
	getRouterConn func() (string, int, *PairingCache),
) *WorkspaceManager {
	return &WorkspaceManager{
		rootDir:        GetWorkspacesRootDir(),
		getProfiles:    getProfiles,
		setProfiles:    setProfiles,
		getRouterConn:  getRouterConn,
		detectBrowsers: DetectWorkspaceBrowsers,
		runtimes:       map[string]*workspaceRuntimeEntry{},
		cachedSlots: []WorkspaceSlotOption{
			{SlotID: WorkspaceSlotFollowRouter, Name: "跟随路由器智能分流（默认）", Healthy: true},
		},
		supportedSlots: true,
	}
}

func (m *WorkspaceManager) FetchRouterSlots(ctx context.Context) ([]WorkspaceSlotOption, bool) {
	routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
	var creds *PairingCache
	if m.getRouterConn != nil {
		routerIP, routerPort, creds = m.getRouterConn()
	}
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		m.mu.Lock()
		slots := make([]WorkspaceSlotOption, len(m.cachedSlots))
		copy(slots, m.cachedSlots)
		m.mu.Unlock()
		return slots, true
	}

	m.mu.Lock()
	rc := m.clientOverride
	m.mu.Unlock()
	if rc == nil {
		rc = NewRouterClient(routerIP, routerPort)
	}

	slotsURL := rc.baseURL() + "/api/ai-butler/workspace-slots"
	parsed, _, _, err := rc.doJSON(ctx, http.MethodGet, slotsURL, creds.McpToken, nil, 4*time.Second)
	if err != nil {
		m.mu.Lock()
		if IsHTTPStatus(err, http.StatusNotFound) {
			m.supportedSlots = false
		}
		slots := make([]WorkspaceSlotOption, len(m.cachedSlots))
		copy(slots, m.cachedSlots)
		sup := m.supportedSlots
		m.mu.Unlock()
		return slots, sup
	}

	slots := ParseWorkspaceSlotsPayload(parsed)
	m.mu.Lock()
	m.cachedSlots = slots
	m.supportedSlots = true
	m.mu.Unlock()
	return slots, true
}

func (m *WorkspaceManager) Status(ctx context.Context, refreshSlots bool) WorkspaceManagerStatus {
	var slots []WorkspaceSlotOption
	var supported bool
	if refreshSlots {
		slots, supported = m.FetchRouterSlots(ctx)
	} else {
		m.mu.Lock()
		slots = make([]WorkspaceSlotOption, len(m.cachedSlots))
		copy(slots, m.cachedSlots)
		supported = m.supportedSlots
		m.mu.Unlock()
	}

	paired := false
	if m.getRouterConn != nil {
		_, _, creds := m.getRouterConn()
		paired = creds != nil && strings.TrimSpace(creds.McpToken) != ""
	}

	var profiles []WorkspaceProfile
	if m.getProfiles != nil {
		profiles = m.getProfiles()
	}

	slotNameByID := map[string]string{}
	for _, s := range slots {
		slotNameByID[s.SlotID] = s.Name
	}

	var browsers []InstalledBrowserInfo
	if m.detectBrowsers != nil {
		browsers = m.detectBrowsers()
	}

	m.mu.Lock()
	items := make([]WorkspaceItemStatus, 0, len(profiles))
	for _, p := range profiles {
		if lbl, ok := slotNameByID[p.SlotID]; ok && lbl != "" {
			p.SlotLabel = lbl
		}
		st := WorkspaceItemStatus{
			Profile:    p,
			ProfileDir: filepath.Join(m.rootDir, p.ID),
		}
		if rt, ok := m.runtimes[p.ID]; ok && rt != nil {
			if rt.pid > 0 {
				st.Running = true
				st.PID = rt.pid
			}
			if rt.proxy != nil {
				st.BridgeActive = true
				st.BridgeAddr = rt.proxy.Addr()
				st.ActiveConnections, st.TotalConnections, st.LastTarget, st.LastError = rt.proxy.Stats()
			}
		}
		items = append(items, st)
	}
	m.mu.Unlock()

	return WorkspaceManagerStatus{
		SupportedSlots: supported,
		Paired:         paired,
		Browsers:       browsers,
		Slots:          slots,
		Workspaces:     items,
	}
}

func (m *WorkspaceManager) UpsertWorkspace(ws WorkspaceProfile) (WorkspaceProfile, error) {
	norm, err := NormalizeWorkspaceProfile(ws)
	if err != nil {
		return WorkspaceProfile{}, err
	}
	var list []WorkspaceProfile
	if m.getProfiles != nil {
		list = m.getProfiles()
	}
	updated := false
	for i := range list {
		if list[i].ID == norm.ID {
			if norm.CreatedAt == "" {
				norm.CreatedAt = list[i].CreatedAt
			}
			list[i] = norm
			updated = true
			break
		}
	}
	if !updated {
		if len(list) >= MaxWorkspacesCount {
			return WorkspaceProfile{}, fmt.Errorf("最多支持创建 %d 个独立身份工作舱", MaxWorkspacesCount)
		}
		if norm.CreatedAt == "" {
			norm.CreatedAt = time.Now().Format(time.RFC3339)
		}
		list = append(list, norm)
	}
	if m.setProfiles != nil {
		if err := m.setProfiles(list); err != nil {
			return WorkspaceProfile{}, err
		}
	}
	return norm, nil
}

func (m *WorkspaceManager) DeleteWorkspace(id string) error {
	cleanID := SanitizeWorkspaceID(id)
	if cleanID == "" {
		return fmt.Errorf("workspace id 不能为空")
	}
	var list []WorkspaceProfile
	if m.getProfiles != nil {
		list = m.getProfiles()
	}
	next := make([]WorkspaceProfile, 0, len(list))
	found := false
	for _, ws := range list {
		if ws.ID == cleanID {
			found = true
			continue
		}
		next = append(next, ws)
	}
	if !found {
		return fmt.Errorf("未找到工作舱 %s", cleanID)
	}
	if m.setProfiles != nil {
		if err := m.setProfiles(next); err != nil {
			return err
		}
	}

	m.mu.Lock()
	if rt, ok := m.runtimes[cleanID]; ok && rt != nil {
		if rt.proxy != nil {
			rt.proxy.Close()
		}
		delete(m.runtimes, cleanID)
	}
	m.mu.Unlock()
	return nil
}

func (m *WorkspaceManager) lookupProfile(id string) (WorkspaceProfile, bool) {
	cleanID := SanitizeWorkspaceID(id)
	if m.getProfiles == nil {
		return WorkspaceProfile{}, false
	}
	for _, ws := range m.getProfiles() {
		if ws.ID == cleanID {
			return ws, true
		}
	}
	return WorkspaceProfile{}, false
}

func (m *WorkspaceManager) ensureBridgeLocked(wsID string) (*WorkspaceBridgeProxy, error) {
	rt, exists := m.runtimes[wsID]
	if exists && rt != nil && rt.proxy != nil {
		return rt.proxy, nil
	}
	proxy, err := StartWorkspaceBridgeProxy(
		wsID,
		func() string {
			if cur, ok := m.lookupProfile(wsID); ok {
				return cur.SlotID
			}
			return WorkspaceSlotFollowRouter
		},
		func() (string, string) {
			m.mu.Lock()
			rcOverride := m.clientOverride
			m.mu.Unlock()
			routerIP, routerPort := DefaultRouterIP, DefaultRouterPort
			var creds *PairingCache
			if m.getRouterConn != nil {
				routerIP, routerPort, creds = m.getRouterConn()
			}
			base := RouterBaseURL(routerIP, routerPort)
			if rcOverride != nil {
				base = rcOverride.baseURL()
			}
			tok := ""
			if creds != nil {
				tok = creds.McpToken
			}
			return base, tok
		},
	)
	if err != nil {
		return nil, err
	}
	if !exists || rt == nil {
		rt = &workspaceRuntimeEntry{}
		m.runtimes[wsID] = rt
	}
	rt.proxy = proxy
	return proxy, nil
}

// LaunchWorkspace starts an isolated Chromium browser instance with per-process TZ/LANG,
// dedicated profile directory, WebRTC non-proxied UDP block, and optional slot-locked local bridge proxy.
func (m *WorkspaceManager) LaunchWorkspace(id string) (WorkspaceItemStatus, error) {
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return WorkspaceItemStatus{}, fmt.Errorf("工作舱管理器已关闭")
	}
	m.mu.Unlock()

	ws, ok := m.lookupProfile(id)
	if !ok {
		return WorkspaceItemStatus{}, fmt.Errorf("未找到工作舱 %s", id)
	}

	var browsers []InstalledBrowserInfo
	if m.detectBrowsers != nil {
		browsers = m.detectBrowsers()
	}
	browserInfo, err := resolveBrowserExecutable(ws.Browser, browsers)
	if err != nil {
		return WorkspaceItemStatus{}, err
	}

	needSlotBridge := ws.SlotID != "" && ws.SlotID != WorkspaceSlotFollowRouter
	if needSlotBridge && m.getRouterConn != nil {
		_, _, creds := m.getRouterConn()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return WorkspaceItemStatus{}, fmt.Errorf("工作舱「%s」已锁定专属路由器线路（%s），请先配对连接成蹊路由器后再启动", ws.Name, ws.SlotID)
		}
	}

	profileDir := filepath.Join(m.rootDir, ws.ID)
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		return WorkspaceItemStatus{}, fmt.Errorf("创建独立工作舱目录失败：%w", err)
	}

	bridgeAddr := ""
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return WorkspaceItemStatus{}, fmt.Errorf("工作舱管理器已关闭")
	}
	if needSlotBridge {
		proxy, pErr := m.ensureBridgeLocked(ws.ID)
		if pErr != nil {
			m.mu.Unlock()
			return WorkspaceItemStatus{}, fmt.Errorf("启动本地锁线透明桥接端口失败：%w", pErr)
		}
		bridgeAddr = proxy.Addr()
	}
	m.mu.Unlock()

	args := BuildWorkspaceBrowserArgs(profileDir, ws, bridgeAddr)
	cmd := exec.Command(browserInfo.Path, args...)
	cmd.Dir = profileDir
	cmd.Env = BuildWorkspaceChildEnv(os.Environ(), ws.IANATZ, ws.Locale)

	if err := cmd.Start(); err != nil {
		return WorkspaceItemStatus{}, fmt.Errorf("启动 %s 失败：%w", browserInfo.Label, err)
	}
	pid := cmd.Process.Pid

	m.mu.Lock()
	stoppedAfterStart := m.stopped
	if m.activeProcs == 0 {
		m.procIdleCh = make(chan struct{})
	}
	m.activeProcs++
	if !stoppedAfterStart {
		rt := m.runtimes[ws.ID]
		if rt == nil {
			rt = &workspaceRuntimeEntry{}
			m.runtimes[ws.ID] = rt
		}
		rt.pid = pid
	}
	m.mu.Unlock()

	if stoppedAfterStart && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}

	go func(wsID string, startedPID int, proc *exec.Cmd) {
		_ = proc.Wait()
		m.mu.Lock()
		if cur, ok := m.runtimes[wsID]; ok && cur != nil && cur.pid == startedPID {
			cur.pid = 0
		}
		m.activeProcs--
		if m.activeProcs <= 0 {
			m.activeProcs = 0
			if m.procIdleCh != nil {
				close(m.procIdleCh)
				m.procIdleCh = nil
			}
		}
		m.mu.Unlock()
	}(ws.ID, pid, cmd)

	if stoppedAfterStart {
		return WorkspaceItemStatus{}, fmt.Errorf("工作舱管理器已关闭")
	}

	return WorkspaceItemStatus{
		Profile:      ws,
		ProfileDir:   profileDir,
		Running:      true,
		PID:          pid,
		BridgeActive: bridgeAddr != "",
		BridgeAddr:   bridgeAddr,
	}, nil
}

// WaitProcesses blocks until all launched workspace child processes exit or timeout elapses,
// using a mutex-protected idle channel with zero background helper goroutines.
func (m *WorkspaceManager) WaitProcesses(timeout time.Duration) bool {
	m.mu.Lock()
	if m.activeProcs == 0 || m.procIdleCh == nil {
		m.mu.Unlock()
		return true
	}
	ch := m.procIdleCh
	m.mu.Unlock()

	if timeout <= 0 {
		<-ch
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

func (m *WorkspaceManager) Shutdown() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
	for _, rt := range m.runtimes {
		if rt != nil && rt.proxy != nil {
			rt.proxy.Close()
		}
	}
	m.runtimes = map[string]*workspaceRuntimeEntry{}
}
