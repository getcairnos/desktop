package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// OfficialBrowserExtensionOrigin is the exact trusted origin of the official Cairn browser extension.
	OfficialBrowserExtensionOrigin = "chrome-extension://njekkogjoepclckgldbhpmfijgnaabab"
	officialBrowserExtensionID     = "njekkogjoepclckgldbhpmfijgnaabab"

	extTrustStatusPending  = "pending"
	extTrustStatusApproved = "approved"
	extTrustStatusRejected = "rejected"
	extTrustStatusExpired  = "expired"
	extTrustStatusClaimed  = "claimed"

	defaultExtTrustTTL        = 2 * time.Minute
	defaultExtTrustMaxEntries = 64
)

// IsOfficialBrowserExtensionOrigin performs a strict, exact match against the official
// browser extension origin, rejecting subpaths, case variants, web pages, and unknown extensions.
func IsOfficialBrowserExtensionOrigin(origin string) bool {
	return strings.TrimSpace(origin) == OfficialBrowserExtensionOrigin
}

// ValidateExtTrustRequest enforces that an extension trust-inheritance request originates
// strictly from a loopback address and carries the exact official browser extension Origin.
func ValidateExtTrustRequest(r *http.Request) error {
	if r == nil {
		return errors.New("无效的扩展互信请求")
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		return fmt.Errorf("拒绝非本机回环地址的扩展互信请求 (%s)", strings.TrimSpace(r.RemoteAddr))
	}
	if host := strings.TrimSpace(r.Host); host != "" && !isLoopbackRemoteAddr(host) {
		return fmt.Errorf("拒绝非本机 Host 的扩展互信请求 (%s)", host)
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if !IsOfficialBrowserExtensionOrigin(origin) {
		return errors.New("拒绝来自未授权 Origin 的扩展互信请求")
	}
	return nil
}

// ExtTrustRequest describes an incoming one-click trust-inheritance request from the browser extension.
type ExtTrustRequest struct {
	SourceLabel      string `json:"source_label,omitempty"`
	ExtensionID      string `json:"extension_id,omitempty"`
	ExtensionVersion string `json:"extension_version,omitempty"`
	ClientName       string `json:"client_name,omitempty"`
	Origin           string `json:"origin,omitempty"`
}

// ExtTrustResult carries the router-issued scoped extension token returned once after approval.
type ExtTrustResult struct {
	ExtToken   string `json:"ext_token"`
	PairingID  string `json:"pairing_id,omitempty"`
	Role       string `json:"role,omitempty"`
	DeviceIP   string `json:"device_ip,omitempty"`
	Label      string `json:"label,omitempty"`
	RouterIP   string `json:"router_ip"`
	RouterPort int    `json:"router_port"`
	ExpiresAt  string `json:"expires_at,omitempty"`
	IssuedAt   string `json:"issued_at,omitempty"`
}

// ExtTrustApproval tracks a human-confirmed trust-inheritance request with a short TTL.
type ExtTrustApproval struct {
	RequestID        string `json:"request_id"`
	Origin           string `json:"origin"`
	ExtensionID      string `json:"extension_id"`
	SourceLabel      string `json:"source_label"`
	ExtensionVersion string `json:"extension_version,omitempty"`
	Status           string `json:"status"` // "pending" | "approved" | "rejected" | "expired" | "claimed"
	CreatedAt        string `json:"created_at"`
	ExpiresAt        string `json:"expires_at"`
	DecidedAt        string `json:"decided_at,omitempty"`
	Error            string `json:"error,omitempty"`

	expiresAtTime time.Time
	result        *ExtTrustResult
	claimed       bool
}

// ExtTrustRouterClientFn resolves the active router client and host-helper bearer token.
type ExtTrustRouterClientFn func() (client *RouterClient, mcpToken string, routerIP string, routerPort int, err error)

// ExtTrustBridge manages same-machine browser extension trust inheritance with mandatory
// human confirmation and one-time memory-destroyed token delivery.
type ExtTrustBridge struct {
	mu              sync.Mutex
	ttl             time.Duration
	nowFn           func() time.Time
	routerClientFn  ExtTrustRouterClientFn
	onPendingNotify func(ExtTrustApproval)
	approvals       map[string]*ExtTrustApproval
	order           []string
}

// NewExtTrustBridge constructs an ExtTrustBridge with a 2-minute approval TTL.
func NewExtTrustBridge(routerClientFn ExtTrustRouterClientFn) *ExtTrustBridge {
	return &ExtTrustBridge{
		ttl:            defaultExtTrustTTL,
		nowFn:          time.Now,
		routerClientFn: routerClientFn,
		approvals:      make(map[string]*ExtTrustApproval),
	}
}

// SetTTL overrides the approval expiration duration (defaults to 2 minutes).
func (b *ExtTrustBridge) SetTTL(d time.Duration) {
	if d <= 0 {
		d = defaultExtTrustTTL
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ttl = d
}

// SetNowFunc overrides the clock function (primarily for deterministic testing).
func (b *ExtTrustBridge) SetNowFunc(fn func() time.Time) {
	if fn == nil {
		fn = time.Now
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nowFn = fn
}

// SetOnPendingNotify registers a callback invoked when a new pending trust approval is created.
func (b *ExtTrustBridge) SetOnPendingNotify(fn func(ExtTrustApproval)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.onPendingNotify = fn
}

// CreateRequest registers a new pending trust-inheritance request awaiting local human confirmation.
func (b *ExtTrustBridge) CreateRequest(req ExtTrustRequest) ExtTrustApproval {
	b.mu.Lock()
	now := b.nowFn().UTC()
	b.pruneExpiredLocked(now)

	exp := now.Add(b.ttl)
	sourceLabel := strings.TrimSpace(req.SourceLabel)
	if sourceLabel == "" {
		sourceLabel = strings.TrimSpace(req.ClientName)
	}
	if sourceLabel == "" {
		sourceLabel = "本机浏览器助手"
	}
	extID := strings.TrimSpace(req.ExtensionID)
	if extID == "" {
		extID = officialBrowserExtensionID
	}
	origin := strings.TrimSpace(req.Origin)
	if origin == "" {
		origin = OfficialBrowserExtensionOrigin
	}

	entry := &ExtTrustApproval{
		RequestID:        newShortID("ext"),
		Origin:           origin,
		ExtensionID:      extID,
		SourceLabel:      sourceLabel,
		ExtensionVersion: strings.TrimSpace(req.ExtensionVersion),
		Status:           extTrustStatusPending,
		CreatedAt:        now.Format(time.RFC3339),
		ExpiresAt:        exp.Format(time.RFC3339),
		expiresAtTime:    exp,
	}

	b.approvals[entry.RequestID] = entry
	b.order = append(b.order, entry.RequestID)
	for len(b.order) > defaultExtTrustMaxEntries {
		oldest := b.order[0]
		b.order = b.order[1:]
		delete(b.approvals, oldest)
	}

	cb := b.onPendingNotify
	snap := entry.publicCopy()
	b.mu.Unlock()

	if cb != nil {
		cb(snap)
	}
	return snap
}

// ListPending returns all currently active (non-expired) pending trust approvals.
func (b *ExtTrustBridge) ListPending() []ExtTrustApproval {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowFn().UTC()
	b.pruneExpiredLocked(now)

	out := make([]ExtTrustApproval, 0)
	for _, id := range b.order {
		entry, ok := b.approvals[id]
		if !ok || entry.Status != extTrustStatusPending {
			continue
		}
		out = append(out, entry.publicCopy())
	}
	return out
}

// DecideExtTrust approves or rejects a pending trust-inheritance request.
// When approved, the host helper exchanges its paired Bearer token with the router's
// POST /api/pairing/inherit-ext endpoint to mint a scoped X-Ext-Token, storing it for one-time pickup.
func (b *ExtTrustBridge) DecideExtTrust(ctx context.Context, requestID string, approve bool) (ExtTrustApproval, error) {
	id := strings.TrimSpace(requestID)
	if id == "" {
		return ExtTrustApproval{}, errors.New("request_id 不能为空")
	}

	b.mu.Lock()
	now := b.nowFn().UTC()
	b.pruneExpiredLocked(now)

	entry, ok := b.approvals[id]
	if !ok {
		b.mu.Unlock()
		return ExtTrustApproval{}, fmt.Errorf("未找到对应的互信请求：%s", id)
	}
	if entry.Status == extTrustStatusExpired {
		snap := entry.publicCopy()
		b.mu.Unlock()
		return snap, errors.New("该互信请求已过期，请重新发起")
	}
	if entry.Status != extTrustStatusPending {
		snap := entry.publicCopy()
		b.mu.Unlock()
		return snap, fmt.Errorf("该互信请求已处理（当前状态：%s）", entry.Status)
	}

	if !approve {
		entry.Status = extTrustStatusRejected
		entry.DecidedAt = now.Format(time.RFC3339)
		entry.result = nil
		snap := entry.publicCopy()
		b.mu.Unlock()
		return snap, nil
	}

	routerFn := b.routerClientFn
	extID := entry.ExtensionID
	sourceLabel := entry.SourceLabel
	extVersion := entry.ExtensionVersion
	b.mu.Unlock()

	if routerFn == nil {
		return ExtTrustApproval{}, errors.New("路由器客户端未配置，无法向路由器申领扩展凭证")
	}
	rc, mcpToken, routerIP, routerPort, err := routerFn()
	if err != nil {
		return ExtTrustApproval{}, err
	}
	if rc == nil || strings.TrimSpace(mcpToken) == "" {
		return ExtTrustApproval{}, errors.New("电脑助手尚未配对路由器，请先完成配对")
	}

	payload := map[string]any{
		"request_id":          id,
		"extension_id":        extID,
		"source_label":        sourceLabel,
		"client_name":         sourceLabel,
		"browser_instance_id": extID,
		"extension_version":   extVersion,
	}
	respMap, _, _, err := rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/pairing/inherit-ext", mcpToken, payload, 10*time.Second)
	if err != nil {
		return ExtTrustApproval{}, fmt.Errorf("向路由器申领扩展凭证失败：%w", err)
	}

	res := parseExtTrustResult(respMap, routerIP, routerPort, b.nowFn().UTC())
	if strings.TrimSpace(res.ExtToken) == "" {
		return ExtTrustApproval{}, errors.New("路由器未返回有效的扩展凭证 (ext_token)")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now2 := b.nowFn().UTC()
	b.pruneExpiredLocked(now2)
	entry, ok = b.approvals[id]
	if !ok {
		return ExtTrustApproval{}, fmt.Errorf("互信请求已失效：%s", id)
	}
	if entry.Status != extTrustStatusPending {
		return entry.publicCopy(), fmt.Errorf("互信请求状态已变更：%s", entry.Status)
	}
	entry.Status = extTrustStatusApproved
	entry.DecidedAt = now2.Format(time.RFC3339)
	entry.result = &res
	// Refresh pickup window slightly so the extension can collect the freshly approved token.
	if now2.Add(b.ttl).After(entry.expiresAtTime) {
		entry.expiresAtTime = now2.Add(b.ttl)
		entry.ExpiresAt = entry.expiresAtTime.Format(time.RFC3339)
	}
	return entry.publicCopy(), nil
}

// ClaimResult retrieves the status of requestID and, when approved, hands over the scoped
// ExtTrustResult exactly once before immediately wiping it from memory to prevent replay.
func (b *ExtTrustBridge) ClaimResult(requestID string) (ExtTrustApproval, *ExtTrustResult, error) {
	id := strings.TrimSpace(requestID)
	if id == "" {
		return ExtTrustApproval{}, nil, errors.New("request_id 不能为空")
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.nowFn().UTC()
	b.pruneExpiredLocked(now)

	entry, ok := b.approvals[id]
	if !ok {
		return ExtTrustApproval{}, nil, fmt.Errorf("未找到互信请求：%s", id)
	}

	switch entry.Status {
	case extTrustStatusPending:
		return entry.publicCopy(), nil, nil
	case extTrustStatusRejected:
		return entry.publicCopy(), nil, errors.New("用户已拒绝该互信请求")
	case extTrustStatusExpired:
		return entry.publicCopy(), nil, errors.New("该互信请求已过期")
	case extTrustStatusClaimed:
		return entry.publicCopy(), nil, errors.New("该互信凭证已被领取并销毁，禁止重复领取")
	case extTrustStatusApproved:
		if entry.claimed || entry.result == nil {
			entry.Status = extTrustStatusClaimed
			entry.result = nil
			return entry.publicCopy(), nil, errors.New("该互信凭证已被领取并销毁，禁止重复领取")
		}
		resCopy := *entry.result
		// Immediately destroy token from memory after single pickup.
		entry.result = nil
		entry.claimed = true
		entry.Status = extTrustStatusClaimed
		return entry.publicCopy(), &resCopy, nil
	default:
		return entry.publicCopy(), nil, fmt.Errorf("未知的互信请求状态：%s", entry.Status)
	}
}

func (b *ExtTrustBridge) pruneExpiredLocked(now time.Time) {
	for _, entry := range b.approvals {
		if entry == nil {
			continue
		}
		if (entry.Status == extTrustStatusPending || entry.Status == extTrustStatusApproved) && !now.Before(entry.expiresAtTime) {
			entry.Status = extTrustStatusExpired
			entry.result = nil
		}
	}
}

func (a *ExtTrustApproval) publicCopy() ExtTrustApproval {
	return ExtTrustApproval{
		RequestID:        a.RequestID,
		Origin:           a.Origin,
		ExtensionID:      a.ExtensionID,
		SourceLabel:      a.SourceLabel,
		ExtensionVersion: a.ExtensionVersion,
		Status:           a.Status,
		CreatedAt:        a.CreatedAt,
		ExpiresAt:        a.ExpiresAt,
		DecidedAt:        a.DecidedAt,
		Error:            a.Error,
	}
}

func parseExtTrustResult(resp map[string]any, fallbackIP string, fallbackPort int, now time.Time) ExtTrustResult {
	inner := nestedPayload(resp)
	tok := firstNonEmptyStr(
		firstString(inner, "ext_token", "x_ext_token", "token"),
		firstString(resp, "ext_token", "x_ext_token", "token"),
	)
	ip := firstNonEmptyStr(
		firstString(inner, "router_ip"),
		firstString(resp, "router_ip"),
		fallbackIP,
	)
	port := fallbackPort
	if p := extractIntField(inner, "router_port"); p > 0 {
		port = p
	} else if p := extractIntField(resp, "router_port"); p > 0 {
		port = p
	}
	if port <= 0 {
		port = DefaultRouterPort
	}
	exp := firstNonEmptyStr(
		firstString(inner, "expires_at"),
		firstString(resp, "expires_at"),
	)
	issued := firstNonEmptyStr(
		firstString(inner, "issued_at"),
		firstString(resp, "issued_at"),
		now.Format(time.RFC3339),
	)
	pairingID := firstNonEmptyStr(
		firstString(inner, "pairing_id"),
		firstString(resp, "pairing_id"),
	)
	role := firstNonEmptyStr(
		firstString(inner, "role"),
		firstString(resp, "role"),
	)
	deviceIP := firstNonEmptyStr(
		firstString(inner, "device_ip"),
		firstString(resp, "device_ip"),
	)
	label := firstNonEmptyStr(
		firstString(inner, "label"),
		firstString(resp, "label"),
	)
	return ExtTrustResult{
		ExtToken:   strings.TrimSpace(tok),
		PairingID:  strings.TrimSpace(pairingID),
		Role:       strings.TrimSpace(role),
		DeviceIP:   strings.TrimSpace(deviceIP),
		Label:      strings.TrimSpace(label),
		RouterIP:   strings.TrimSpace(ip),
		RouterPort: port,
		ExpiresAt:  strings.TrimSpace(exp),
		IssuedAt:   strings.TrimSpace(issued),
	}
}

func extractIntField(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	default:
		return 0
	}
}

// --- AppController Registry for WebPanelServer Handlers ---

var (
	extTrustBridgeRegistryMu sync.Mutex
	extTrustBridgeRegistry   = make(map[*AppController]*ExtTrustBridge)
)

// SetExtTrustBridge binds a specific ExtTrustBridge instance to an AppController.
func SetExtTrustBridge(app *AppController, bridge *ExtTrustBridge) {
	extTrustBridgeRegistryMu.Lock()
	defer extTrustBridgeRegistryMu.Unlock()
	if bridge == nil {
		delete(extTrustBridgeRegistry, app)
		return
	}
	extTrustBridgeRegistry[app] = bridge
}

// GetExtTrustBridge returns the ExtTrustBridge associated with app, lazily initializing one if needed.
func GetExtTrustBridge(app *AppController) *ExtTrustBridge {
	extTrustBridgeRegistryMu.Lock()
	defer extTrustBridgeRegistryMu.Unlock()
	if b, ok := extTrustBridgeRegistry[app]; ok && b != nil {
		return b
	}
	b := NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		if app == nil {
			return nil, "", "", 0, errors.New("应用控制器未初始化")
		}
		routerIP, routerPort, creds := app.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return nil, "", routerIP, routerPort, errors.New("电脑助手尚未配对路由器，请先完成配对")
		}
		rc := NewRouterClientForCreds(*creds)
		return rc, strings.TrimSpace(creds.McpToken), creds.RouterIP, creds.RouterPort, nil
	})
	extTrustBridgeRegistry[app] = b
	return b
}

func setOfficialExtensionCORSHeaders(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if IsOfficialBrowserExtensionOrigin(origin) {
		w.Header().Set("Access-Control-Allow-Origin", OfficialBrowserExtensionOrigin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	}
}

// handleExtInheritTrust handles POST/GET /api/ext/inherit-trust from the official browser extension.
func (wp *WebPanelServer) handleExtInheritTrust(w http.ResponseWriter, r *http.Request) {
	setOfficialExtensionCORSHeaders(w, r)
	if err := ValidateExtTrustRequest(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	bridge := GetExtTrustBridge(wp.app)
	switch r.Method {
	case http.MethodPost:
		var req ExtTrustRequest
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
		}
		req.Origin = strings.TrimSpace(r.Header.Get("Origin"))
		approval := bridge.CreateRequest(req)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"ok":         true,
			"status":     "pending_approval",
			"request_id": approval.RequestID,
			"approval":   approval,
		})
	case http.MethodGet:
		requestID := strings.TrimSpace(r.URL.Query().Get("request_id"))
		if requestID == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": "缺少 request_id 参数",
			})
			return
		}
		approval, res, err := bridge.ClaimResult(requestID)
		if err != nil {
			code := http.StatusGone
			if approval.RequestID == "" {
				code = http.StatusNotFound
			} else if approval.Status == extTrustStatusRejected {
				code = http.StatusForbidden
			}
			writeJSON(w, code, map[string]any{
				"ok":       false,
				"status":   approval.Status,
				"approval": approval,
				"error":    err.Error(),
			})
			return
		}
		if res == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":         true,
				"status":     "pending_approval",
				"request_id": approval.RequestID,
				"approval":   approval,
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"status":      "approved",
			"request_id":  approval.RequestID,
			"result":      res,
			"ext_token":   res.ExtToken,
			"router_ip":   res.RouterIP,
			"router_port": res.RouterPort,
			"expires_at":  res.ExpiresAt,
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
	}
}

// handleExtTrustPending handles GET /api/ext/trust/pending for the local control panel.
func (wp *WebPanelServer) handleExtTrustPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	bridge := GetExtTrustBridge(wp.app)
	list := bridge.ListPending()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pending": list,
		"count":   len(list),
	})
}

// handleExtTrustDecide handles POST /api/ext/trust/decide for the local control panel.
func (wp *WebPanelServer) handleExtTrustDecide(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireLocalControlOrigin(w, r) {
		return
	}
	var req struct {
		RequestID string `json:"request_id"`
		Approve   bool   `json:"approve"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil || strings.TrimSpace(req.RequestID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供有效的 request_id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	bridge := GetExtTrustBridge(wp.app)
	approval, err := bridge.DecideExtTrust(ctx, req.RequestID, req.Approve)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":       false,
			"error":    err.Error(),
			"approval": approval,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"approval": approval,
	})
}

// --- Same-Machine Auto-Inherit Pairing Loopback Endpoints (v1.12.1 / Extension v4.5.2) ---

// IsChromeExtensionOrigin validates that origin is strictly a chrome-extension://<32-char-id> origin
// without path, query, credentials, or whitespace.
func IsChromeExtensionOrigin(origin string) bool {
	o := strings.TrimSpace(origin)
	if !strings.HasPrefix(o, "chrome-extension://") {
		return false
	}
	id := strings.TrimPrefix(o, "chrome-extension://")
	if len(id) != 32 {
		return false
	}
	for _, ch := range id {
		if ch < 'a' || ch > 'p' {
			return false
		}
	}
	return true
}

// ValidateLocalExtensionRequest enforces strict loopback-only access for browser extension
// pairing inheritance endpoints:
// 1. RemoteAddr and Host MUST be loopback (anti-DNS-rebinding).
// 2. Origin MUST be either a valid chrome-extension://<id> origin OR empty (for non-browser loopback tools).
//    Regular web page Origins (http://, https://, null, file://) are ALWAYS rejected (403).
// 3. When Origin is empty, Sec-Fetch-Site MUST NOT be cross-site/same-site and X-Cairn-Client MUST be "browser"
//    (blocks web pages using no-cors or form submissions from probing or invoking this endpoint).
func ValidateLocalExtensionRequest(r *http.Request) error {
	if r == nil {
		return errors.New("无效的本地扩展请求")
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		return fmt.Errorf("拒绝非本机回环地址请求 (%s)", strings.TrimSpace(r.RemoteAddr))
	}
	if host := strings.TrimSpace(r.Host); host != "" && !isLoopbackRemoteAddr(host) {
		return fmt.Errorf("拒绝非本机 Host 请求 (%s)", host)
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if !IsChromeExtensionOrigin(origin) {
			return errors.New("拒绝非浏览器扩展 Origin 的本地配对继承请求")
		}
		return nil
	}
	// Empty Origin: reject browser cross-site / web-page probes.
	secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if secFetchSite == "cross-site" || secFetchSite == "same-site" {
		return errors.New("拒绝跨站网页访问本地配对接口")
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Cairn-Client")), "browser") {
		return errors.New("缺少浏览器扩展标识头 X-Cairn-Client: browser")
	}
	return nil
}

func setLocalExtensionCORSHeaders(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if IsChromeExtensionOrigin(origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, X-Cairn-Client")
	}
}

// handleLocalStatus handles GET /api/local/status for same-machine browser extension auto-discovery.
// Strictly never exposes any router token or secret.
func (wp *WebPanelServer) handleLocalStatus(w http.ResponseWriter, r *http.Request) {
	setLocalExtensionCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		if err := ValidateLocalExtensionRequest(r); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if err := ValidateLocalExtensionRequest(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if wp == nil || wp.app == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "服务尚未初始化"})
		return
	}
	routerIP, routerPort, creds := wp.app.getRouterConnSnapshot()
	paired := creds != nil && strings.TrimSpace(creds.McpToken) != "" && strings.TrimSpace(routerIP) != ""
	routerOrigin := ""
	deviceName := ""
	if paired {
		routerOrigin = RouterBaseURL(routerIP, routerPort)
		wp.app.mu.RLock()
		deviceName = strings.TrimSpace(wp.app.clientName)
		wp.app.mu.RUnlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                       true,
		"paired":                   paired,
		"router_ip":                routerIP,
		"router_port":              routerPort,
		"router_origin":            routerOrigin,
		"device_name":              deviceName,
		"version":                  AppVersion,
		"supports_inherit_pairing": true,
	})
}

// handleLocalPairingInheritExt handles POST /api/local/pairing/inherit-ext for same-machine
// browser extension auto-pairing. Mints an independently audited scoped X-Ext-Token from the
// paired router via POST /api/pairing/inherit-ext and NEVER exposes the desktop helper's own McpToken.
func (wp *WebPanelServer) handleLocalPairingInheritExt(w http.ResponseWriter, r *http.Request) {
	setLocalExtensionCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		if err := ValidateLocalExtensionRequest(r); err != nil {
			writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if err := ValidateLocalExtensionRequest(r); err != nil {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	var req struct {
		ClientType        string `json:"client_type"`
		ClientName        string `json:"client_name"`
		ExplicitName      bool   `json:"explicit_name"`
		InstanceID        string `json:"instance_id"`
		BrowserInstanceID string `json:"browser_instance_id"`
		ExtensionVersion  string `json:"extension_version"`
		RouterOrigin      string `json:"router_origin"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	}

	bridge := GetExtTrustBridge(wp.app)
	bridge.mu.Lock()
	routerFn := bridge.routerClientFn
	bridge.mu.Unlock()
	if routerFn == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "路由器客户端未配置"})
		return
	}
	rc, mcpToken, routerIP, routerPort, err := routerFn()
	if err != nil || rc == nil || strings.TrimSpace(mcpToken) == "" {
		msg := "电脑助手尚未配对路由器，请先在电脑助手完成配对"
		if err != nil {
			msg = err.Error()
		}
		writeJSON(w, http.StatusPreconditionFailed, map[string]any{"ok": false, "error": msg})
		return
	}

	origin := strings.TrimSpace(r.Header.Get("Origin"))
	extID := strings.TrimPrefix(origin, "chrome-extension://")
	if !IsChromeExtensionOrigin(origin) {
		extID = officialBrowserExtensionID
	}
	instID := firstNonEmptyStr(strings.TrimSpace(req.BrowserInstanceID), strings.TrimSpace(req.InstanceID), extID)
	clientName := firstNonEmptyStr(strings.TrimSpace(req.ClientName), "AI浏览器助手")

	payload := map[string]any{
		"request_id":          newShortID("autoext"),
		"extension_id":        extID,
		"source_label":        clientName,
		"client_name":         clientName,
		"explicit_name":       req.ExplicitName,
		"instance_id":         instID,
		"browser_instance_id": instID,
		"extension_version":   strings.TrimSpace(req.ExtensionVersion),
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	respMap, _, _, err := rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/pairing/inherit-ext", mcpToken, payload, 10*time.Second)
	if err != nil && wp != nil && wp.app != nil && !IsHTTPStatus(err, http.StatusUnauthorized) && !IsHTTPStatus(err, http.StatusForbidden) {
		// v1.14.5: If the paired router changed LAN subnet, attempt silent verified migration and retry once.
		if migrated, _, _ := wp.app.TryAutoMigrateRouterIP(ctx, false); migrated {
			if rc2, tok2, ip2, port2, fnErr := routerFn(); fnErr == nil && rc2 != nil && strings.TrimSpace(tok2) != "" {
				rc, mcpToken, routerIP, routerPort = rc2, tok2, ip2, port2
				respMap, _, _, err = rc.doJSON(ctx, http.MethodPost, rc.baseURL()+"/api/pairing/inherit-ext", mcpToken, payload, 10*time.Second)
			}
		}
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": fmt.Sprintf("向路由器签发独立浏览器凭证失败：%v", err),
		})
		return
	}

	res := parseExtTrustResult(respMap, routerIP, routerPort, time.Now().UTC())
	// Always prefer the live verified routerIP/routerPort over any stale router_ip echoed by the router.
	if strings.TrimSpace(routerIP) != "" {
		res.RouterIP = strings.TrimSpace(routerIP)
	}
	if routerPort > 0 {
		res.RouterPort = routerPort
	}
	if strings.TrimSpace(res.ExtToken) == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":    false,
			"error": "路由器未返回有效的扩展凭证 (ext_token)",
		})
		return
	}
	effectiveOrigin := RouterBaseURL(res.RouterIP, res.RouterPort)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"router_ip":     res.RouterIP,
		"router_port":   res.RouterPort,
		"router_origin": effectiveOrigin,
		"token":         res.ExtToken,
		"ext_token":     res.ExtToken,
		"pairing_id":    res.PairingID,
		"role":          res.Role,
		"device_ip":     res.DeviceIP,
		"client_name":   firstNonEmptyStr(res.Label, clientName),
		"expires_at":    res.ExpiresAt,
	})
}
