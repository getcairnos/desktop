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
	Code       string // router-side machine-readable error code, e.g. PAIR_CODE_INVALID
}

// HTTPStatusCode returns the router error code (JSON "code") carried by err, if any.
func HTTPStatusCode(err error) string {
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return he.Code
	}
	return ""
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
	return c.doJSONWithHeaders(ctx, method, fullURL, bearerToken, body, nil, timeout)
}

func (c *RouterClient) doJSONWithHeaders(ctx context.Context, method, fullURL, bearerToken string, body any, extraHeaders map[string]string, timeout time.Duration) (map[string]any, string, int, error) {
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
	for k, v := range extraHeaders {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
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
		errCode := ""
		if parsed != nil {
			msg = firstString(parsed, "error", "message", "msg")
			errCode = firstString(parsed, "code", "error_code")
		}
		return parsed, rawStr, resp.StatusCode, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Body:       rawStr,
			Message:    msg,
			Code:       errCode,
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
	role := strings.ToLower(firstString(inner, "role"))
	if role == "" {
		role = strings.ToLower(firstString(resp, "role"))
	}
	var canWrite *bool
	if b, ok := mapBool(inner, "can_write"); ok {
		v := b
		canWrite = &v
	} else if b, ok := mapBool(resp, "can_write"); ok {
		v := b
		canWrite = &v
	}
	expiresAt := strings.TrimSpace(firstString(inner, "expires_at"))
	if expiresAt == "" {
		expiresAt = strings.TrimSpace(firstString(resp, "expires_at"))
	}
	return PairingCache{
		RouterIP:   routerIP,
		RouterPort: routerPort,
		McpToken:   strings.TrimSpace(tok),
		McpURL:     strings.TrimSpace(mcpURL),
		BusURL:     strings.TrimRight(strings.TrimSpace(busURL), "/"),
		PairedAt:   time.Now().Format(time.RFC3339),
		Role:       role,
		CanWrite:   canWrite,
		ExpiresAt:  expiresAt,
	}
}

type SessionProbeResult struct {
	Reachable  bool   `json:"reachable"`
	SessionURL string `json:"session_url"`
	BaseURL    string `json:"base_url"`
	HTTPStatus int    `json:"http_status"`
	LatencyMs  int64  `json:"latency_ms"`
	GatewayID  string `json:"gateway_id,omitempty"`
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
	parsed, _, status, err := c.doJSON(ctx, http.MethodGet, sessionURL, "", nil, timeout)
	elapsed := time.Since(start).Milliseconds()

	gwID := ""
	if parsed != nil {
		inner := nestedPayload(parsed)
		gwID = firstString(inner, "gateway_id", "router_id", "device_id", "node_id")
		if gwID == "" {
			gwID = firstString(parsed, "gateway_id", "router_id", "device_id", "node_id")
		}
	}

	if err == nil {
		return SessionProbeResult{
			Reachable:  true,
			SessionURL: sessionURL,
			BaseURL:    base,
			HTTPStatus: status,
			LatencyMs:  elapsed,
			GatewayID:  gwID,
		}
	}
	if status == 401 || status == 403 {
		return SessionProbeResult{
			Reachable:  true,
			SessionURL: sessionURL,
			BaseURL:    base,
			HTTPStatus: status,
			LatencyMs:  elapsed,
			GatewayID:  gwID,
		}
	}
	return SessionProbeResult{
		Reachable:  false,
		SessionURL: sessionURL,
		BaseURL:    base,
		HTTPStatus: status,
		LatencyMs:  elapsed,
		GatewayID:  gwID,
		Error:      err.Error(),
	}
}

// Unified router pairing endpoints. The legacy /api/ai-butler/pair/* endpoints
// were removed on the router side, so there is intentionally no fallback to them.
const (
	PairingRequestPath = "/api/pairing/request"
	PairingStatusPath  = "/api/pairing/status"
	PairingClaimPath   = "/api/pairing/claim"
	PairingApprovePath = "/api/pairing/approve"

	PairingClientTypeHost = "host"

	PairCodeLength = 8

	pairErrCodeInvalid     = "PAIR_CODE_INVALID"
	pairErrCodeRateLimited = "PAIR_RATE_LIMITED"

	PairCodeInvalidMsg     = "配对码无效或已过期"
	PairRateLimitedMsg     = "尝试过于频繁，请 1 分钟后再试"
	PairCodeFormatHintMsg  = "请输入 8 位配对码（形如 ABCD-EFGH，大小写均可，横杠可省略）"
	pairEndpointMissingMsg = "路由器尚未升级统一配对接口（HTTP 404），请先升级路由器固件"
)

// NormalizePairCode accepts an 8-character pairing code in any letter case, with or without
// the middle hyphen / surrounding whitespace, and returns the canonical "ABCD-EFGH" form.
func NormalizePairCode(raw string) (string, error) {
	clean := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '-', '\t', '\r', '\n', '　', '‐', '‑', '‒', '–', '—', '－':
			return -1
		}
		return r
	}, raw)
	clean = strings.ToUpper(clean)
	if clean == "" {
		return "", fmt.Errorf("配对码不能为空，%s", PairCodeFormatHintMsg)
	}
	if len(clean) != PairCodeLength {
		return "", fmt.Errorf("配对码格式不正确，%s", PairCodeFormatHintMsg)
	}
	for _, r := range clean {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return "", fmt.Errorf("配对码格式不正确，%s", PairCodeFormatHintMsg)
		}
	}
	return clean[:4] + "-" + clean[4:], nil
}

type pairingRejectedError struct {
	msg   string
	cause error
}

func (e *pairingRejectedError) Error() string { return e.msg }
func (e *pairingRejectedError) Unwrap() error { return e.cause }

// pairingHTTPError maps unified pairing endpoint errors to user-facing messages
// while preserving the underlying *HTTPStatusError for callers that inspect status codes.
// Returns nil when err is not one of the well-known pairing rejections.
func pairingHTTPError(err error) error {
	switch {
	case IsHTTPStatus(err, http.StatusForbidden) && HTTPStatusCode(err) == pairErrCodeInvalid:
		return &pairingRejectedError{msg: PairCodeInvalidMsg, cause: err}
	case IsHTTPStatus(err, http.StatusTooManyRequests):
		return &pairingRejectedError{msg: PairRateLimitedMsg, cause: err}
	case IsHTTPStatus(err, http.StatusNotFound):
		return &pairingRejectedError{msg: pairEndpointMissingMsg, cause: err}
	}
	return nil
}

// ClaimPairCode implements Mode B: POST /api/pairing/claim {pair_code, client_type: "host"}.
func (c *RouterClient) ClaimPairCode(ctx context.Context, code, clientID, clientName string) (PairingCache, error) {
	pairCode, err := NormalizePairCode(code)
	if err != nil {
		return PairingCache{}, err
	}

	claimURL := c.baseURL() + PairingClaimPath
	payload := map[string]any{
		"pair_code":         pairCode,
		"client_type":       PairingClientTypeHost,
		"client_id":         clientID,
		"instance_id":       clientID,
		"client_name":       clientName,
		"extension_version": AppVersion,
		"version":           AppVersion,
	}

	parsed, raw, _, err := c.doJSON(ctx, http.MethodPost, claimURL, "", payload, 10*time.Second)
	if err != nil {
		if mapped := pairingHTTPError(err); mapped != nil {
			return PairingCache{}, mapped
		}
		return PairingCache{}, fmt.Errorf("配对码校验失败：%w", err)
	}

	creds := ExtractPairingCredentials(parsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
	if creds.McpToken == "" {
		return PairingCache{}, fmt.Errorf("配对码接口未返回 mcp_token：%s", raw)
	}
	return creds, nil
}

// CreatePairRequest sends POST /api/pairing/request synchronously so callers know immediately
// whether the router accepted the pairing request before opening the router WebUI.
//
// The router only answers GET /api/pairing/status for the same source IP that created the
// request, so callers must poll with the same RouterClient (same base URL and transport).
func (c *RouterClient) CreatePairRequest(ctx context.Context, clientID, clientName string) (string, *PairingCache, error) {
	reqURL := c.baseURL() + PairingRequestPath
	payload := map[string]any{
		"client_type":       PairingClientTypeHost,
		"device_name":       clientName,
		"client_id":         clientID,
		"instance_id":       clientID,
		"client_name":       clientName,
		"extension_version": AppVersion,
		"version":           AppVersion,
	}

	parsed, raw, _, err := c.doJSON(ctx, http.MethodPost, reqURL, "", payload, 10*time.Second)
	if err != nil {
		if IsHTTPStatus(err, http.StatusTooManyRequests) {
			return "", nil, errors.New(PairRateLimitedMsg)
		}
		if IsHTTPStatus(err, http.StatusNotFound) {
			return "", nil, errors.New(pairEndpointMissingMsg)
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

	// If the router already pre-approved this local host (e.g. after in-app password setup
	// or recent admin login on the same LAN IP), fetch the token from /api/pairing/status
	// immediately with zero wait and zero approval popup.
	reqState := strings.ToLower(strings.TrimSpace(firstString(inner, "status", "state")))
	if reqState == "" {
		reqState = strings.ToLower(strings.TrimSpace(firstString(parsed, "status", "state")))
	}
	switch reqState {
	case "approved", "paired", "authorized", "accepted", "completed":
		statusURL := c.baseURL() + PairingStatusPath + "?request_id=" + url.QueryEscape(requestID)
		if stParsed, _, _, stErr := c.doJSON(ctx, http.MethodGet, statusURL, "", nil, 6*time.Second); stErr == nil {
			creds := ExtractPairingCredentials(stParsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
			if creds.McpToken != "" {
				return "", &creds, nil
			}
		}
	}

	return requestID, nil, nil
}

// WaitWebApproval polls GET /api/pairing/status?request_id=... until approved, rejected, or timed out.
// It must be called on the same RouterClient that created the request: the router rejects status
// polls from a different source IP with 403, and this client never switches base URL or route.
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

	statusURL := c.baseURL() + PairingStatusPath + "?request_id=" + url.QueryEscape(requestID)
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
			if IsHTTPStatus(stErr, http.StatusNotFound) {
				return PairingCache{}, fmt.Errorf("配对请求已过期或不存在，请重新发起")
			}
			if IsHTTPStatus(stErr, http.StatusForbidden) {
				// Router only serves status to the IP that created the request.
				return PairingCache{}, fmt.Errorf("路由器拒绝查询配对状态（HTTP 403）：本机网络出口在等待期间发生变化，请重新发起一键连接")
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
			return PairingCache{}, fmt.Errorf("本次配对请求已超时，请重新发起或使用 8 位配对码")
		}
	}
}

// RequestWebApproval implements Mode A: POST /api/pairing/request + 2s polling of /api/pairing/status,
// both on this same RouterClient so the router sees one source IP.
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

// PairWithAdminPasscode authenticates directly with the router's POST /api/login using the
// administrator passcode (in memory only, never persisted or logged), approves the pending
// pairing request via POST /api/pairing/approve using only the admin session cookie (never
// sending Bearer/Host tokens), and immediately retrieves the issued PairingCache from
// GET /api/pairing/status.
func (c *RouterClient) PairWithAdminPasscode(ctx context.Context, existingReqID, clientID, clientName, passcode string) (PairingCache, error) {
	pass := strings.TrimSpace(passcode)
	if pass == "" {
		return PairingCache{}, errors.New("请输入路由器管理密码")
	}

	var transport http.RoundTripper
	if c.HTTP != nil && c.HTTP.Transport != nil {
		transport = c.HTTP.Transport
	} else {
		transport = &http.Transport{
			Proxy: nil, // Direct LAN only; never route router admin credentials through system/VPN proxy
		}
	}
	adminClient := &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 1. Login to router admin session (cookie-only, no Bearer token).
	loginBody, err := json.Marshal(map[string]any{
		"passcode": pass,
		"remember": false,
	})
	if err != nil {
		return PairingCache{}, errors.New("构造路由器登录请求失败")
	}
	loginReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/api/login", bytes.NewReader(loginBody))
	if err != nil {
		return PairingCache{}, errors.New("创建路由器登录请求失败")
	}
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	loginResp, err := adminClient.Do(loginReq)
	if err != nil {
		return PairingCache{}, fmt.Errorf("无法连接路由器管理接口: %v", err)
	}
	loginRaw, _ := io.ReadAll(io.LimitReader(loginResp.Body, 64*1024))
	_ = loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		var errDoc map[string]any
		_ = json.Unmarshal(loginRaw, &errDoc)
		if msg := strings.TrimSpace(firstString(errDoc, "error", "message")); msg != "" {
			return PairingCache{}, errors.New(msg)
		}
		if loginResp.StatusCode == http.StatusUnauthorized || loginResp.StatusCode == http.StatusForbidden {
			return PairingCache{}, errors.New("路由器管理密码错误，请核对后重试")
		}
		return PairingCache{}, fmt.Errorf("路由器密码验证失败（HTTP %d）", loginResp.StatusCode)
	}
	cookies := loginResp.Cookies()

	// 2. Ensure a pending pairing request_id exists.
	reqID := strings.TrimSpace(existingReqID)
	reusedExisting := reqID != ""
	if reqID == "" {
		newID, imm, createErr := c.CreatePairRequest(ctx, clientID, clientName)
		if createErr != nil {
			return PairingCache{}, createErr
		}
		if imm != nil && strings.TrimSpace(imm.McpToken) != "" {
			return *imm, nil
		}
		reqID = newID
	}

	approveOnce := func(id string) (int, string, error) {
		body, mErr := json.Marshal(map[string]any{
			"request_id": id,
			"approve":    true,
		})
		if mErr != nil {
			return 0, "", errors.New("构造审批请求失败")
		}
		req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+PairingApprovePath, bytes.NewReader(body))
		if rErr != nil {
			return 0, "", errors.New("创建审批请求失败")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		for _, ck := range cookies {
			if ck != nil {
				req.AddCookie(ck)
			}
		}
		resp, dErr := adminClient.Do(req)
		if dErr != nil {
			return 0, "", fmt.Errorf("发送配对审批请求失败: %v", dErr)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		msg := strings.TrimSpace(firstString(doc, "error", "message"))
		return resp.StatusCode, msg, nil
	}

	// 3. Approve the pending pairing request using the admin session cookie.
	statusCode, errMsg, appErr := approveOnce(reqID)
	if appErr != nil {
		return PairingCache{}, appErr
	}
	if statusCode == http.StatusNotFound && reusedExisting {
		// Stale pending request expired on router; create a fresh one and approve immediately.
		freshID, imm, createErr := c.CreatePairRequest(ctx, clientID, clientName)
		if createErr != nil {
			return PairingCache{}, createErr
		}
		if imm != nil && strings.TrimSpace(imm.McpToken) != "" {
			return *imm, nil
		}
		reqID = freshID
		statusCode, errMsg, appErr = approveOnce(reqID)
		if appErr != nil {
			return PairingCache{}, appErr
		}
	}
	if statusCode < 200 || statusCode >= 300 {
		if errMsg != "" {
			return PairingCache{}, errors.New(errMsg)
		}
		return PairingCache{}, fmt.Errorf("路由器审批配对失败（HTTP %d）", statusCode)
	}

	// 4. Immediately fetch the issued mcp_token from /api/pairing/status.
	statusURL := c.baseURL() + PairingStatusPath + "?request_id=" + url.QueryEscape(reqID)
	if stParsed, _, _, stErr := c.doJSON(ctx, http.MethodGet, statusURL, "", nil, 6*time.Second); stErr == nil {
		creds := ExtractPairingCredentials(stParsed, c.RouterIP, c.RouterPort, DefaultMcpPath)
		if strings.TrimSpace(creds.McpToken) != "" {
			return creds, nil
		}
	}
	return c.WaitWebApproval(ctx, reqID, 250*time.Millisecond, 5*time.Second, nil)
}
