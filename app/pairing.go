package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type HTTPStatusError struct {
	StatusCode int
	Body       string
	Message    string
}

func (e *HTTPStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
}

func IsHTTPStatus(err error, code int) bool {
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return he.StatusCode == code
	}
	return false
}

type RouterClient struct {
	HTTP       *http.Client
	RouterIP   string
	RouterPort int
	BaseURL    string // optional override for testing
}

func NewRouterClient(ip string, port int) *RouterClient {
	if strings.TrimSpace(ip) == "" {
		ip = DefaultRouterIP
	}
	if port <= 0 {
		port = DefaultRouterPort
	}
	return &RouterClient{
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // LAN direct connection to Cairn router; never hijack via HTTP_PROXY
			},
		},
		RouterIP:   ip,
		RouterPort: port,
	}
}

// NewRouterClientForCreds constructs a RouterClient for ongoing router communication.
// When credentials point to the local unified roaming proxy (127.0.0.1:<port>), it keeps
// routing through that loopback entry so both office LAN and home roaming stay connected.
func NewRouterClientForCreds(creds PairingCache) *RouterClient {
	rc := NewRouterClient(creds.RouterIP, creds.RouterPort)
	if base := loopbackBaseFromBusURL(creds.BusURL); base != "" {
		rc.BaseURL = base
	}
	return rc
}

func loopbackBaseFromBusURL(busURL string) string {
	raw := strings.TrimSpace(busURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return ""
	}
	scheme := u.Scheme
	if scheme == "" {
		scheme = "http"
	}
	return scheme + "://" + u.Host
}

func (c *RouterClient) baseURL() string {
	if strings.TrimSpace(c.BaseURL) != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return RouterBaseURL(c.RouterIP, c.RouterPort)
}

func (c *RouterClient) doJSON(ctx context.Context, method, fullURL, bearerToken string, body any, timeout time.Duration) (map[string]any, string, int, error) {
	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, "", 0, err
		}
		reqBody = bytes.NewReader(b)
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, method, fullURL, reqBody)
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if strings.TrimSpace(bearerToken) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerToken))
	}

	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	// Avoid client.Timeout prematurely cutting off long-poll requests.
	httpClient := *client
	if timeout > 0 {
		httpClient.Timeout = timeout + 5*time.Second
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, "", resp.StatusCode, err
	}
	rawStr := strings.TrimSpace(string(stripUTF8BOM(rawBytes)))

	var parsed map[string]any
	if rawStr != "" {
		_ = json.Unmarshal([]byte(rawStr), &parsed)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		if parsed != nil {
			msg = firstString(parsed, "error", "message", "msg")
		}
		return parsed, rawStr, resp.StatusCode, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Body:       rawStr,
			Message:    msg,
		}
	}

	return parsed, rawStr, resp.StatusCode, nil
}

func nestedPayload(resp map[string]any) map[string]any {
	if resp == nil {
		return nil
	}
	for _, k := range []string{"data", "result"} {
		if v, ok := resp[k]; ok {
			if m, ok := v.(map[string]any); ok {
				return m
			}
		}
	}
	return resp
}

func ExtractPairingCredentials(resp map[string]any, routerIP string, routerPort int, fallbackMcpPath string) PairingCache {
	inner := nestedPayload(resp)
	tok := firstString(inner, "mcp_token", "token", "access_token")
	if tok == "" {
		tok = firstString(resp, "mcp_token", "token", "access_token")
	}
	mcpURL := firstString(inner, "mcp_url")
	if mcpURL == "" {
		mcpURL = firstString(resp, "mcp_url")
	}
	if mcpURL == "" {
		mcpURL = McpEndpointURL(routerIP, routerPort, fallbackMcpPath)
	}
	busURL := firstString(inner, "bus_url")
	if busURL == "" {
		busURL = firstString(resp, "bus_url")
	}
	if busURL == "" {
		busURL = BusEndpointURL(routerIP, routerPort)
	}
	return PairingCache{
		RouterIP:   routerIP,
		RouterPort: routerPort,
		McpToken:   strings.TrimSpace(tok),
		McpURL:     strings.TrimSpace(mcpURL),
		BusURL:     strings.TrimRight(strings.TrimSpace(busURL), "/"),
		PairedAt:   time.Now().Format(time.RFC3339),
	}
}

type SessionProbeResult struct {
	Reachable  bool   `json:"reachable"`
	SessionURL string `json:"session_url"`
	BaseURL    string `json:"base_url"`
	HTTPStatus int    `json:"http_status"`
	LatencyMs  int64  `json:"latency_ms"`
	Error      string `json:"error"`
}

func (c *RouterClient) ProbeSession(ctx context.Context) SessionProbeResult {
	return c.ProbeSessionWithTimeout(ctx, 4*time.Second)
}

func (c *RouterClient) ProbeSessionWithTimeout(ctx context.Context, timeout time.Duration) SessionProbeResult {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	base := c.baseURL()
	sessionURL := base + "/api/session"
	start := time.Now()
	_, _, status, err := c.doJSON(ctx, http.MethodGet, sessionURL, "", nil, timeout)
	elapsed := time.Since(start).Milliseconds()

	if err == nil {
		return SessionProbeResult{
			Reachable:  true,
			SessionURL: sessionURL,
			BaseURL:    base,
			HTTPStatus: status,
			LatencyMs:  elapsed,
		}
	}
	if status == 401 || status == 403 {
		return SessionProbeResult{
			Reachable:  true,
			SessionURL: sessionURL,
			BaseURL:    base,
			HTTPStatus: status,
			LatencyMs:  elapsed,
		}
	}
	return SessionProbeResult{
		Reachable:  false,
		SessionURL: sessionURL,
		BaseURL:    base,
		HTTPStatus: status,
		LatencyMs:  elapsed,
		Error:      err.Error(),
	}
}

// ClaimPairCode implements Mode B: POST /api/ai-butler/pair/code/claim.
func (c *RouterClient) ClaimPairCode(ctx context.Context, code, clientID, clientName string) (PairingCache, error) {
	cleanCode := strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, code)
	if cleanCode == "" {
		return PairingCache{}, fmt.Errorf("配对码不能为空，请输入 6 位配对码")
	}

	claimURL := c.baseURL() + "/api/ai-butler/pair/code/claim"
	payload := map[string]any{
		"code":        cleanCode,
		"client_type": "host",
		"client_id":   clientID,
		"client_name": clientName,
		"version":     AppVersion,
	}

	parsed, raw, _, err := c.doJSON(ctx, http.MethodPost, claimURL, "", payload, 10*time.Second)
	if err != nil {
		if IsHTTPStatus(err, 404) {
			return PairingCache{}, fmt.Errorf("路由器暂不支持 6 位配对码接口（HTTP 404），请确认固件版本")
		}
		return PairingCache{}, fmt.Errorf("配对码校验失败：%w", err)
	}

	creds := ExtractPairingCredentials(parsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
	if creds.McpToken == "" {
		return PairingCache{}, fmt.Errorf("配对码接口未返回 mcp_token：%s", raw)
	}
	return creds, nil
}

// CreatePairRequest sends POST /api/ai-butler/pair/request synchronously so callers know immediately
// whether the router accepted the pairing request before opening the router WebUI.
func (c *RouterClient) CreatePairRequest(ctx context.Context, clientID, clientName string) (string, *PairingCache, error) {
	reqURL := c.baseURL() + "/api/ai-butler/pair/request"
	payload := map[string]any{
		"client_type": "host",
		"client_id":   clientID,
		"client_name": clientName,
		"version":     AppVersion,
	}

	parsed, raw, _, err := c.doJSON(ctx, http.MethodPost, reqURL, "", payload, 10*time.Second)
	if err != nil {
		if IsHTTPStatus(err, 404) {
			return "", nil, fmt.Errorf("路由器暂未开启一键弹窗配对接口（HTTP 404），请确认固件版本或改用 6 位配对码")
		}
		return "", nil, fmt.Errorf("发起一键连接请求失败：%w", err)
	}

	// Support immediate approval if returned directly
	imm := ExtractPairingCredentials(parsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
	if imm.McpToken != "" {
		return "", &imm, nil
	}

	inner := nestedPayload(parsed)
	requestID := firstString(inner, "request_id", "id")
	if requestID == "" {
		requestID = firstString(parsed, "request_id", "id")
	}
	if requestID == "" {
		return "", nil, fmt.Errorf("配对请求未返回 request_id：%s", raw)
	}
	return requestID, nil, nil
}

// WaitWebApproval polls GET /api/ai-butler/pair/status?request_id=... until approved, rejected, or timed out.
func (c *RouterClient) WaitWebApproval(ctx context.Context, requestID string, pollInterval time.Duration, timeout time.Duration, onStatus func(requestID, state string)) (PairingCache, error) {
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	if timeout <= 0 {
		timeout = time.Duration(DefaultPairSec) * time.Second
	}

	if onStatus != nil {
		onStatus(requestID, "pending")
	}

	statusURL := c.baseURL() + "/api/ai-butler/pair/status?request_id=" + url.QueryEscape(requestID)
	deadline := time.Now().Add(timeout)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		if time.Now().After(deadline) {
			return PairingCache{}, fmt.Errorf("等待路由器网页点击『允许连接』超时（%d 秒）", int(timeout.Seconds()))
		}
		select {
		case <-ctx.Done():
			return PairingCache{}, ctx.Err()
		case <-ticker.C:
		}

		stParsed, stRaw, _, stErr := c.doJSON(ctx, http.MethodGet, statusURL, "", nil, 8*time.Second)
		if stErr != nil {
			if IsHTTPStatus(stErr, 404) {
				return PairingCache{}, fmt.Errorf("配对请求已过期或不存在，请重新发起")
			}
			continue
		}

		stInner := nestedPayload(stParsed)
		state := firstString(stInner, "status", "state")
		if state == "" {
			state = firstString(stParsed, "status", "state")
		}
		stateLower := strings.ToLower(strings.TrimSpace(state))

		if onStatus != nil && stateLower != "" {
			onStatus(requestID, stateLower)
		}

		switch stateLower {
		case "approved", "paired", "authorized", "accepted", "ok", "completed":
			creds := ExtractPairingCredentials(stParsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
			if creds.McpToken == "" {
				return PairingCache{}, fmt.Errorf("网页已点击允许，但未返回 mcp_token：%s", stRaw)
			}
			return creds, nil
		case "rejected", "denied", "cancelled", "canceled":
			return PairingCache{}, fmt.Errorf("路由器网页端已拒绝本次连接请求")
		case "expired", "timeout":
			return PairingCache{}, fmt.Errorf("本次配对请求已超时，请重新发起或使用 6 位配对码")
		}
	}
}

// RequestWebApproval implements Mode A: POST /api/ai-butler/pair/request + 2s polling of /api/ai-butler/pair/status.
func (c *RouterClient) RequestWebApproval(ctx context.Context, clientID, clientName string, pollInterval time.Duration, timeout time.Duration, onStatus func(requestID, state string)) (PairingCache, error) {
	requestID, imm, err := c.CreatePairRequest(ctx, clientID, clientName)
	if err != nil {
		return PairingCache{}, err
	}
	if imm != nil {
		return *imm, nil
	}
	return c.WaitWebApproval(ctx, requestID, pollInterval, timeout, onStatus)
}
