package computecore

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

const (
	PairingClaimPath      = "/api/pairing/claim"
	PairingClientTypeHost = "host"
	PairCodeLength        = 8
)

// HTTPStatusError represents a non-2xx HTTP response from the CairnOS router.
type HTTPStatusError struct {
	StatusCode int
	Body       string
	Message    string
	Code       string
}

func (e *HTTPStatusError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, e.Body)
}

// IsHTTPStatus checks whether err wraps an HTTPStatusError with the given status code.
func IsHTTPStatus(err error, code int) bool {
	var he *HTTPStatusError
	if errors.As(err, &he) {
		return he.StatusCode == code
	}
	return false
}

// NormalizePairCode accepts an 8-char (or 6-char legacy) pairing code and canonicalizes it.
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
		return "", errors.New("配对码不能为空")
	}
	if len(clean) != PairCodeLength && len(clean) != 6 {
		return "", fmt.Errorf("配对码长度无效（期望 8 位如 ABCD-EFGH，实际 %d 位）", len(clean))
	}
	for _, r := range clean {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return "", errors.New("配对码仅支持字母与数字")
		}
	}
	if len(clean) == PairCodeLength {
		return clean[:4] + "-" + clean[4:], nil
	}
	return clean, nil
}

// RouterClient communicates with a CairnOS router over LAN or mesh without OS proxy hijacking.
type RouterClient struct {
	BaseURL   string
	UserAgent string
	HTTP      *http.Client
}

// NewRouterClient creates a direct-connect HTTP client for a CairnOS router URL.
func NewRouterClient(baseURL, userAgent string) *RouterClient {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if u != "" && !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
		u = "http://" + u
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "cairn-compute-agent"
	}
	return &RouterClient{
		BaseURL:   u,
		UserAgent: userAgent,
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Direct LAN/mesh connection; never hijack via HTTP_PROXY
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *RouterClient) doJSON(ctx context.Context, method, path, bearerToken string, body any, timeout time.Duration) (map[string]any, string, int, error) {
	fullURL := strings.TrimRight(c.BaseURL, "/") + path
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
	req.Header.Set("User-Agent", c.UserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	if tok := strings.TrimSpace(bearerToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	cli := c.HTTP
	if cli == nil {
		cli = http.DefaultClient
	}
	httpClient := *cli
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
	rawStr := strings.TrimSpace(string(StripUTF8BOM(rawBytes)))
	var parsed map[string]any
	if rawStr != "" {
		_ = json.Unmarshal([]byte(rawStr), &parsed)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		code := ""
		if parsed != nil {
			msg = firstMapString(parsed, "error", "message", "msg")
			code = firstMapString(parsed, "code", "error_code")
		}
		return parsed, rawStr, resp.StatusCode, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Body:       rawStr,
			Message:    msg,
			Code:       code,
		}
	}
	return parsed, rawStr, resp.StatusCode, nil
}

func nestedMap(resp map[string]any) map[string]any {
	if resp == nil {
		return nil
	}
	for _, k := range []string{"data", "result"} {
		if m, ok := resp[k].(map[string]any); ok {
			return m
		}
	}
	return resp
}

func firstMapString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ProbeSession checks basic reachability against GET /api/session.
func (c *RouterClient) ProbeSession(ctx context.Context, timeout time.Duration) (reachable bool, status int, latencyMs int64, err error) {
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	start := time.Now()
	_, _, status, err = c.doJSON(ctx, http.MethodGet, "/api/session", "", nil, timeout)
	latencyMs = time.Since(start).Milliseconds()
	if err == nil || status == http.StatusUnauthorized || status == http.StatusForbidden {
		return true, status, latencyMs, nil
	}
	return false, status, latencyMs, err
}

// ClaimPairCode exchanges a router pairing code for a HostToken via POST /api/pairing/claim.
func (c *RouterClient) ClaimPairCode(ctx context.Context, pairCode, clientID, clientName, version string) (string, error) {
	norm, err := NormalizePairCode(pairCode)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"pair_code":         norm,
		"client_type":       PairingClientTypeHost,
		"client_id":         clientID,
		"instance_id":       clientID,
		"client_name":       clientName,
		"extension_version": version,
		"version":           version,
	}
	parsed, raw, _, err := c.doJSON(ctx, http.MethodPost, PairingClaimPath, "", payload, 10*time.Second)
	if err != nil {
		return "", err
	}
	inner := nestedMap(parsed)
	tok := firstMapString(inner, "mcp_token", "token", "access_token")
	if tok == "" {
		tok = firstMapString(parsed, "mcp_token", "token", "access_token")
	}
	if tok == "" {
		return "", fmt.Errorf("配对成功但响应未包含 mcp_token: %s", SummarizeSingleLine(raw, 120))
	}
	return tok, nil
}

// SendHeartbeat posts node capabilities and gateway endpoints to POST /api/ai-butler/compute-node/heartbeat.
func (c *RouterClient) SendHeartbeat(ctx context.Context, token string, payload ComputeNodeHeartbeatPayload) (pendingJob *ComputeJobPayload, err error) {
	parsed, _, _, err := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/heartbeat", token, payload, 6*time.Second)
	if err != nil {
		return nil, err
	}
	inner := nestedMap(parsed)
	if jm, ok := inner["pending_job"].(map[string]any); ok {
		return ParseComputeJobFromMap(jm), nil
	}
	return nil, nil
}

// SendOffline posts a 0-second drain notification to POST /api/ai-butler/compute-node/offline.
func (c *RouterClient) SendOffline(ctx context.Context, token string, payload ComputeNodeOfflinePayload) error {
	_, _, _, err := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/offline", token, payload, DefaultComputeOfflineTimeout)
	if err == nil {
		return nil
	}
	if IsHTTPStatus(err, http.StatusNotFound) || IsHTTPStatus(err, http.StatusMethodNotAllowed) {
		// Fallback for older routers without /offline endpoint
		hb := ComputeNodeHeartbeatPayload{
			NodeID:        payload.NodeID,
			DeviceName:    payload.DeviceName,
			OS:            payload.OS,
			Version:       payload.Version,
			Authorized:    false,
			ShareScope:    ComputeShareScopeTeamShared,
			Draining:      true,
			Offline:       true,
			OfflineReason: payload.Reason,
		}
		_, _, _, fbErr := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/heartbeat", token, hb, DefaultComputeOfflineTimeout)
		return fbErr
	}
	return err
}

// PollJob performs one outbound long-poll to GET /api/ai-butler/compute-node/poll.
func (c *RouterClient) PollJob(ctx context.Context, token, nodeID string, waitMs int) (*ComputeJobPayload, error) {
	if waitMs <= 0 {
		waitMs = DefaultComputePollWaitMs
	}
	path := fmt.Sprintf("/api/ai-butler/compute-node/poll?node_id=%s&wait_ms=%d", url.QueryEscape(nodeID), waitMs)
	timeout := time.Duration(waitMs)*time.Millisecond + 6*time.Second
	parsed, _, _, err := c.doJSON(ctx, http.MethodGet, path, token, nil, timeout)
	if err != nil {
		return nil, err
	}
	inner := nestedMap(parsed)
	if hasJob, _ := inner["has_job"].(bool); !hasJob {
		return nil, nil
	}
	if jm, ok := inner["job"].(map[string]any); ok {
		return ParseComputeJobFromMap(jm), nil
	}
	return nil, nil
}

// SubmitJobResult posts a completed job result to POST /api/ai-butler/compute-node/result.
func (c *RouterClient) SubmitJobResult(ctx context.Context, token string, res ComputeJobResult) error {
	_, _, _, err := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/result", token, res, 8*time.Second)
	return err
}

// ReportPendingOAuth reports a headless CLI OAuth authorize URL to the CairnOS router
// so the user can click it directly in the router WebUI. Never logs or returns authorizeURL.
func (c *RouterClient) ReportPendingOAuth(ctx context.Context, hostToken, nodeID, engine, authorizeURL string) error {
	tok := strings.TrimSpace(hostToken)
	nID := strings.TrimSpace(nodeID)
	eng := strings.TrimSpace(engine)
	u := strings.TrimSpace(authorizeURL)
	if tok == "" || nID == "" || eng == "" {
		return errors.New("缺少必要的节点身份或引擎参数")
	}
	if !strings.HasPrefix(strings.ToLower(u), "https://") {
		return errors.New("授权链接格式无效（仅允许 https:// 链接）")
	}
	payload := map[string]any{
		"node_id":       nID,
		"engine":        eng,
		"authorize_url": u,
		"clear":         false,
	}
	_, _, _, err := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/oauth-pending", tok, payload, 5*time.Second)
	if err != nil {
		var he *HTTPStatusError
		if errors.As(err, &he) {
			return fmt.Errorf("上报待授权状态失败 (HTTP %d)", he.StatusCode)
		}
		return errors.New("上报待授权状态失败（网络或超时错误）")
	}
	return nil
}

// ClearPendingOAuth clears a pending headless CLI OAuth record on the CairnOS router.
func (c *RouterClient) ClearPendingOAuth(ctx context.Context, hostToken, nodeID, engine string) error {
	tok := strings.TrimSpace(hostToken)
	nID := strings.TrimSpace(nodeID)
	eng := strings.TrimSpace(engine)
	if tok == "" || nID == "" || eng == "" {
		return errors.New("缺少必要的节点身份或引擎参数")
	}
	payload := map[string]any{
		"node_id": nID,
		"engine":  eng,
		"clear":   true,
	}
	_, _, _, err := c.doJSON(ctx, http.MethodPost, "/api/ai-butler/compute-node/oauth-pending", tok, payload, 3*time.Second)
	return err
}

// ParseComputeJobFromMap decodes a map payload into ComputeJobPayload.
func ParseComputeJobFromMap(jm map[string]any) *ComputeJobPayload {
	if len(jm) == 0 {
		return nil
	}
	jobID := firstMapString(jm, "job_id", "id")
	if jobID == "" {
		return nil
	}
	b, err := json.Marshal(jm)
	if err != nil {
		return nil
	}
	var job ComputeJobPayload
	if err := json.Unmarshal(b, &job); err != nil {
		return nil
	}
	if job.JobID == "" {
		job.JobID = jobID
	}
	return &job
}
