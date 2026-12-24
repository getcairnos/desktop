package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultLocalAIFacadePort = 18621

	LocalAIFacadeModeLANDirect     = "lan_direct"
	LocalAIFacadeModeRoamingTunnel = "roaming_tunnel"
	LocalAIFacadeModeDisconnected  = "disconnected"

	LocalAIFacadeSentinelToken = "cairn-local-facade"

	aiFacadeProbeTimeout         = 1500 * time.Millisecond
	aiFacadeProbeInterval        = 10 * time.Second
	aiFacadeResponseHeaderTimout = 120 * time.Second
	aiFacadeDialTimeout          = 5 * time.Second
)

// NormalizeLocalAIFacadePort validates and normalizes the local AI facade loopback port.
func NormalizeLocalAIFacadePort(port int) int {
	if port < 1 || port > 65535 {
		return DefaultLocalAIFacadePort
	}
	return port
}

// LocalAIFacadeModeLabel returns the human-readable Chinese label for a facade link mode.
func LocalAIFacadeModeLabel(mode string) string {
	switch mode {
	case LocalAIFacadeModeLANDirect:
		return "在家直连"
	case LocalAIFacadeModeRoamingTunnel:
		return "出差加密直连"
	default:
		return "未连接"
	}
}

// LocalAIFacadeStatus is the white-box runtime status of the fixed local AI facade proxy.
type LocalAIFacadeStatus struct {
	OK               bool   `json:"ok"`
	Listening        bool   `json:"listening"`
	ListenAddr       string `json:"listen_addr"`
	Port             int    `json:"port"`
	BaseURL          string `json:"base_url"`
	OpenAIBaseURL    string `json:"openai_base_url"`
	AnthropicBaseURL string `json:"anthropic_base_url"`
	ListenError      string `json:"listen_error,omitempty"`
	Mode             string `json:"mode"`
	ModeLabel        string `json:"mode_label"`
	LatencyMs        int64  `json:"latency_ms"`
	TargetURL        string `json:"target_url,omitempty"`
	LANURL           string `json:"lan_url,omitempty"`
	RoamingURL       string `json:"roaming_url,omitempty"`
	LastProbeAt      string `json:"last_probe_at,omitempty"`
	LastError        string `json:"last_error,omitempty"`
}

// LocalAIFacadeResolvers provides dynamic router LAN/roaming endpoints and optional auth token.
type LocalAIFacadeResolvers struct {
	GetLANBaseURL     func() string
	GetRoamingBaseURL func() string
	GetAuthToken      func() string
}

// LocalAIFacadeServer exposes a fixed loopback-only (127.0.0.1) OpenAI + Anthropic compatible
// proxy that seamlessly switches between Home LAN direct and Roaming EasyTier encrypted direct.
type LocalAIFacadeServer struct {
	mu          sync.RWMutex
	port        int
	listenAddr  string
	listening   bool
	listenErr   string
	listener    net.Listener
	server      *http.Server
	resolvers   LocalAIFacadeResolvers
	probeClient *http.Client
	proxyTrans  *http.Transport

	mode        string
	targetURL   string
	lanURL      string
	roamingURL  string
	latencyMs   int64
	lastProbeAt time.Time
	lastError   string

	probing atomic.Bool

	runCtx    context.Context
	runCancel context.CancelFunc
	wg        sync.WaitGroup
}

// NewLocalAIFacadeServer creates a LocalAIFacadeServer bound strictly to 127.0.0.1.
func NewLocalAIFacadeServer(port int, resolvers LocalAIFacadeResolvers) *LocalAIFacadeServer {
	if envPort := strings.TrimSpace(os.Getenv("CAIRN_AI_FACADE_PORT")); envPort != "" {
		if p, err := strconv.Atoi(envPort); err == nil && p >= 1 && p <= 65535 {
			port = p
		}
	}
	port = NormalizeLocalAIFacadePort(port)
	return &LocalAIFacadeServer{
		port:      port,
		resolvers: resolvers,
		mode:      LocalAIFacadeModeDisconnected,
		probeClient: &http.Client{
			Timeout: aiFacadeProbeTimeout,
			Transport: &http.Transport{
				Proxy: nil, // Direct LAN/loopback/EasyTier only; never hijacked by OS proxy
				DialContext: (&net.Dialer{
					Timeout:   aiFacadeProbeTimeout,
					KeepAlive: 15 * time.Second,
				}).DialContext,
				DisableKeepAlives: true,
			},
		},
		proxyTrans: &http.Transport{
			Proxy: nil, // Strict orthogonality: never route through OS/overseas proxy
			DialContext: (&net.Dialer{
				Timeout:   aiFacadeDialTimeout,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: aiFacadeResponseHeaderTimout,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   16,
		},
	}
}

// Start binds strictly to 127.0.0.1:<port> and starts the background LAN/roaming probe loop.
func (s *LocalAIFacadeServer) Start() error {
	s.mu.RLock()
	port := s.port
	s.mu.RUnlock()
	return s.StartOnPort(port)
}

// StartOnPort binds strictly to 127.0.0.1:<port> (port=0 allowed in tests for ephemeral port).
func (s *LocalAIFacadeServer) StartOnPort(port int) error {
	s.mu.Lock()
	if s.listening && s.listener != nil {
		s.mu.Unlock()
		return nil
	}
	if port < 0 || port > 65535 {
		port = DefaultLocalAIFacadePort
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.listening = false
		s.listenErr = fmt.Sprintf("本机入口端口 127.0.0.1:%d 被占用或无法监听: %v", port, err)
		s.mu.Unlock()
		return err
	}
	actualPort := port
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		actualPort = tcpAddr.Port
	}
	s.port = actualPort
	s.listenAddr = fmt.Sprintf("127.0.0.1:%d", actualPort)
	s.listening = true
	s.listenErr = ""
	s.listener = ln
	s.server = &http.Server{
		Handler:           http.HandlerFunc(s.ServeHTTP),
		ReadHeaderTimeout: 15 * time.Second,
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.runCtx = ctx
	s.runCancel = cancel
	srv := s.server
	s.mu.Unlock()

	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		_ = srv.Serve(ln)
	}()
	go func() {
		defer s.wg.Done()
		s.probeLoop(ctx)
	}()
	return nil
}

// Stop gracefully shuts down the facade server and stops background probing.
func (s *LocalAIFacadeServer) Stop() {
	s.mu.Lock()
	cancel := s.runCancel
	srv := s.server
	ln := s.listener
	s.runCancel = nil
	s.server = nil
	s.listener = nil
	s.listening = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if srv != nil {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = srv.Shutdown(shutCtx)
		shutCancel()
	} else if ln != nil {
		_ = ln.Close()
	}
	if s.proxyTrans != nil {
		s.proxyTrans.CloseIdleConnections()
	}
	if s.probeClient != nil {
		s.probeClient.CloseIdleConnections()
	}
	s.wg.Wait()
}

// ReconfigurePort restarts the facade listener on a new loopback port if changed.
func (s *LocalAIFacadeServer) ReconfigurePort(port int) error {
	port = NormalizeLocalAIFacadePort(port)
	s.mu.RLock()
	curPort := s.port
	wasListening := s.listening
	s.mu.RUnlock()
	if curPort == port && wasListening {
		return nil
	}
	s.Stop()
	s.mu.Lock()
	s.port = port
	s.mu.Unlock()
	return s.StartOnPort(port)
}

// Port returns the currently bound (or configured) loopback port.
func (s *LocalAIFacadeServer) Port() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.port
}

// BaseURL returns the fixed local facade URL, e.g. "http://127.0.0.1:18621".
func (s *LocalAIFacadeServer) BaseURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.Port())
}

// Status returns a concurrency-safe snapshot of the facade server state.
func (s *LocalAIFacadeServer) Status() LocalAIFacadeStatus {
	s.mu.RLock()
	port := s.port
	listenAddr := s.listenAddr
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", port)
	}
	listening := s.listening
	listenErr := s.listenErr
	mode := s.mode
	targetURL := s.targetURL
	lanURL := s.lanURL
	roamingURL := s.roamingURL
	latencyMs := s.latencyMs
	lastProbe := s.lastProbeAt
	lastErr := s.lastError
	s.mu.RUnlock()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	st := LocalAIFacadeStatus{
		OK:               listening,
		Listening:        listening,
		ListenAddr:       listenAddr,
		Port:             port,
		BaseURL:          base,
		OpenAIBaseURL:    base + "/v1",
		AnthropicBaseURL: base,
		ListenError:      listenErr,
		Mode:             mode,
		ModeLabel:        LocalAIFacadeModeLabel(mode),
		LatencyMs:        latencyMs,
		TargetURL:        targetURL,
		LANURL:           lanURL,
		RoamingURL:       roamingURL,
		LastError:        lastErr,
	}
	if !lastProbe.IsZero() {
		st.LastProbeAt = lastProbe.UTC().Format(time.RFC3339)
	}
	return st
}

func (s *LocalAIFacadeServer) probeLoop(ctx context.Context) {
	// Immediate initial probe on startup.
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	s.ProbeNow(probeCtx)
	cancel()

	ticker := time.NewTicker(aiFacadeProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			s.ProbeNow(pCtx)
			pCancel()
		}
	}
}

func (s *LocalAIFacadeServer) resolveCandidateURLs() (lanURL, roamingURL string) {
	lanEnv := strings.TrimRight(strings.TrimSpace(os.Getenv("CAIRN_AI_FACADE_LAN_URL")), "/")
	roamEnv := strings.TrimRight(strings.TrimSpace(os.Getenv("CAIRN_AI_FACADE_ROAMING_URL")), "/")

	s.mu.RLock()
	res := s.resolvers
	s.mu.RUnlock()

	if lanEnv != "" {
		lanURL = lanEnv
	} else if res.GetLANBaseURL != nil {
		lanURL = strings.TrimRight(strings.TrimSpace(res.GetLANBaseURL()), "/")
	}

	if roamEnv != "" {
		roamingURL = roamEnv
	} else if res.GetRoamingBaseURL != nil {
		roamingURL = strings.TrimRight(strings.TrimSpace(res.GetRoamingBaseURL()), "/")
	}
	return lanURL, roamingURL
}

func (s *LocalAIFacadeServer) resolveAuthToken() string {
	s.mu.RLock()
	fn := s.resolvers.GetAuthToken
	s.mu.RUnlock()
	if fn != nil {
		return strings.TrimSpace(fn())
	}
	return ""
}

// ProbeNow probes LAN direct first, then falls back to Roaming EasyTier encrypted direct.
func (s *LocalAIFacadeServer) ProbeNow(ctx context.Context) LocalAIFacadeStatus {
	if !s.probing.CompareAndSwap(false, true) {
		return s.Status()
	}
	defer s.probing.Store(false)

	lanURL, roamingURL := s.resolveCandidateURLs()
	token := s.resolveAuthToken()

	var (
		chosenMode   = LocalAIFacadeModeDisconnected
		chosenTarget = ""
		chosenLatMs  int64
		lastErr      = ""
	)

	if lanURL != "" {
		if ok, latMs, err := s.probeEndpoint(ctx, lanURL, token); ok {
			chosenMode = LocalAIFacadeModeLANDirect
			chosenTarget = lanURL
			chosenLatMs = latMs
		} else if err != nil {
			lastErr = "局域网直连不可达: " + err.Error()
		}
	}

	if chosenMode == LocalAIFacadeModeDisconnected && roamingURL != "" && !strings.EqualFold(roamingURL, lanURL) {
		if ok, latMs, err := s.probeEndpoint(ctx, roamingURL, token); ok {
			chosenMode = LocalAIFacadeModeRoamingTunnel
			chosenTarget = roamingURL
			chosenLatMs = latMs
			lastErr = ""
		} else if err != nil {
			if lastErr != "" {
				lastErr += "；"
			}
			lastErr += "出差加密直连不可达: " + err.Error()
		}
	}

	if chosenMode == LocalAIFacadeModeDisconnected && lastErr == "" {
		lastErr = "尚未配置或探测到可用路由器入口"
	}

	s.mu.Lock()
	s.mode = chosenMode
	s.targetURL = chosenTarget
	s.lanURL = lanURL
	s.roamingURL = roamingURL
	s.latencyMs = chosenLatMs
	s.lastProbeAt = time.Now()
	s.lastError = lastErr
	s.mu.Unlock()

	return s.Status()
}

func (s *LocalAIFacadeServer) probeEndpoint(ctx context.Context, baseURL, token string) (bool, int64, error) {
	u := strings.TrimRight(baseURL, "/") + "/v1/models"
	reqCtx, cancel := context.WithTimeout(ctx, aiFacadeProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return false, 0, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	start := time.Now()
	resp, err := s.probeClient.Do(req)
	if err != nil {
		return false, 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8*1024))
	resp.Body.Close()
	latMs := time.Since(start).Milliseconds()
	if latMs < 1 {
		latMs = 1
	}
	// 200 OK or 401/403 (sub-key required) both prove the router AI gateway is reachable.
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return true, latMs, nil
	}
	// Fallback probe /healthz for routers where /v1/models is temporarily warming up.
	hReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/healthz", nil)
	if err == nil {
		hStart := time.Now()
		hResp, hErr := s.probeClient.Do(hReq)
		if hErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(hResp.Body, 4*1024))
			hResp.Body.Close()
			if hResp.StatusCode == http.StatusOK {
				hLat := time.Since(hStart).Milliseconds()
				if hLat < 1 {
					hLat = 1
				}
				return true, hLat, nil
			}
		}
	}
	return false, latMs, fmt.Errorf("HTTP %d", resp.StatusCode)
}

func sanitizeAndCheckAIFacadePath(u *url.URL) (string, bool) {
	if u == nil {
		return "", false
	}
	for _, candidate := range []string{u.Path, u.RawPath, u.EscapedPath()} {
		low := strings.ToLower(candidate)
		if strings.Contains(low, "..") || strings.Contains(low, "%2e") || strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(low, "\\") {
			return "", false
		}
	}
	cleanPath := path.Clean(u.Path)
	if !strings.HasPrefix(cleanPath, "/") {
		cleanPath = "/" + cleanPath
	}
	if cleanPath == "/v1" || strings.HasPrefix(cleanPath, "/v1/") {
		return cleanPath, true
	}
	if strings.HasPrefix(cleanPath, "/api/ext/v1/") {
		return cleanPath, true
	}
	return "", false
}

type readCloserWithReader struct {
	io.Reader
	io.Closer
}

func (s *LocalAIFacadeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" || r.URL.Path == "/_cairn/status" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(s.Status())
		return
	}

	cleanPath, allowed := sanitizeAndCheckAIFacadePath(r.URL)
	if !allowed {
		writeAIFacadeJSONError(w, http.StatusNotFound, "not_found", "该路径不属于本机 AI 固定入口允许范围（仅支持 /v1/* 与 /api/ext/v1/*）")
		return
	}

	s.mu.RLock()
	mode := s.mode
	targetStr := s.targetURL
	s.mu.RUnlock()

	if targetStr == "" || mode == LocalAIFacadeModeDisconnected {
		st := s.ProbeNow(r.Context())
		mode = st.Mode
		targetStr = st.TargetURL
	}

	if targetStr == "" || mode == LocalAIFacadeModeDisconnected {
		writeAIFacadeJSONError(w, http.StatusServiceUnavailable, "router_unreachable", "当前未连通路由器（在家直连与出差加密直连均不可达），请检查网络或开启随身 AI 护航。")
		return
	}

	// Buffer small replayable body (<= 512 KiB) for automatic one-shot failover if cached LAN drops mid-switch.
	const maxReplayBytes = 512 * 1024
	var replayBody []byte
	canReplay := r.Method == http.MethodGet || r.Method == http.MethodHead
	if !canReplay && r.Body != nil && r.ContentLength >= 0 && r.ContentLength <= maxReplayBytes {
		origBody := r.Body
		b, err := io.ReadAll(io.LimitReader(origBody, maxReplayBytes+1))
		if err != nil {
			_ = origBody.Close()
			writeAIFacadeJSONError(w, http.StatusBadRequest, "bad_request", "读取请求体失败: "+err.Error())
			return
		}
		if len(b) <= maxReplayBytes {
			_ = origBody.Close()
			replayBody = b
			canReplay = true
			r.Body = io.NopCloser(bytes.NewReader(replayBody))
		} else {
			// Body exceeded replay cap; stitch unread remainder without truncating or closing prematurely.
			r.Body = readCloserWithReader{
				Reader: io.MultiReader(bytes.NewReader(b), origBody),
				Closer: origBody,
			}
		}
	}

	if err := s.proxyOnce(w, r, cleanPath, targetStr, mode, canReplay); err != nil && canReplay {
		if r.Context().Err() != nil {
			return
		}
		// Target failed before any response bytes were written: re-probe and try the alternate path once.
		st := s.ProbeNow(r.Context())
		if st.TargetURL != "" && st.TargetURL != targetStr && st.Mode != LocalAIFacadeModeDisconnected {
			if replayBody != nil {
				r.Body = io.NopCloser(bytes.NewReader(replayBody))
			}
			_ = s.proxyOnce(w, r, cleanPath, st.TargetURL, st.Mode, false)
			return
		}
		writeAIFacadeJSONError(w, http.StatusBadGateway, "upstream_unreachable", fmt.Sprintf("转发至路由器 AI 总线失败（%s）: %v", LocalAIFacadeModeLabel(mode), err))
	}
}

func (s *LocalAIFacadeServer) proxyOnce(w http.ResponseWriter, r *http.Request, cleanPath, targetStr, mode string, deferErrToCaller bool) error {
	targetURL, err := url.Parse(targetStr)
	if err != nil {
		if !deferErrToCaller {
			writeAIFacadeJSONError(w, http.StatusBadGateway, "invalid_target", "目标路由器地址无效: "+err.Error())
		}
		return err
	}

	routerToken := s.resolveAuthToken()
	var proxyErr error

	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = s.proxyTrans
	proxy.FlushInterval = -1 // Zero-buffer immediate SSE flushing
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		req.URL.Path = cleanPath
		req.URL.RawPath = ""
		req.Host = targetURL.Host
		// Preserve client credentials; only fill router token if client used the facade sentinel placeholder.
		authHdr := strings.TrimSpace(req.Header.Get("Authorization"))
		apiKeyHdr := strings.TrimSpace(req.Header.Get("x-api-key"))
		if routerToken != "" {
			if strings.EqualFold(authHdr, "Bearer "+LocalAIFacadeSentinelToken) || (authHdr == "" && apiKeyHdr == "") {
				req.Header.Set("Authorization", "Bearer "+routerToken)
			}
			if strings.EqualFold(apiKeyHdr, LocalAIFacadeSentinelToken) {
				req.Header.Set("x-api-key", routerToken)
			}
		}
		req.Header.Set("X-Cairn-Facade-Mode", mode)
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp == nil {
			return nil
		}
		resp.Header.Set("X-Cairn-Facade-Mode", mode)
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
			resp.Header.Set("X-Accel-Buffering", "no")
			resp.Header.Set("Cache-Control", "no-cache, no-store")
		}
		return nil
	}
	proxy.ErrorHandler = func(rw http.ResponseWriter, req *http.Request, pErr error) {
		proxyErr = pErr
		if deferErrToCaller {
			return
		}
		writeAIFacadeJSONError(rw, http.StatusBadGateway, "upstream_unreachable", fmt.Sprintf("转发至路由器 AI 总线失败（%s）: %v", LocalAIFacadeModeLabel(mode), pErr))
	}

	proxy.ServeHTTP(w, r)
	return proxyErr
}

func writeAIFacadeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": false,
		"error": map[string]any{
			"type":    code,
			"message": message,
		},
	})
}
