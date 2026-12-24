package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	maxRouterManageProxyRespBytes = 256 * 1024
)

// RouterManageOTAStatus holds the router's cached OTA update status from /api/status.
type RouterManageOTAStatus struct {
	CheckedAt      int64  `json:"checked_at,omitempty"`
	CurrentVersion string `json:"current_version,omitempty"`
	LatestVersion  string `json:"latest_version,omitempty"`
	HasUpdate      bool   `json:"has_update"`
	MinFromOK      bool   `json:"min_from_ok,omitempty"`
	ReleasedAt     string `json:"released_at,omitempty"`
	ReleaseNotes   string `json:"release_notes,omitempty"`
	Notes          string `json:"notes,omitempty"`
}

// RouterManageStatusResponse is the live Single-Source-of-Truth snapshot fetched
// directly from the paired CairnOS router (never cached or shadowed on disk).
type RouterManageStatusResponse struct {
	OK              bool                   `json:"ok"`
	Paired          bool                   `json:"paired"`
	RouterIP        string                 `json:"router_ip,omitempty"`
	RouterURL       string                 `json:"router_url,omitempty"`
	RouterVersion   string                 `json:"router_version,omitempty"`
	DeviceModel     string                 `json:"device_model,omitempty"`
	Arch            string                 `json:"arch,omitempty"`
	Authenticated   bool                   `json:"authenticated"`
	NeedsRouterAuth bool                   `json:"needs_router_auth"`
	AdminAccessMode string                 `json:"admin_access_mode,omitempty"`
	LicenseState    string                 `json:"license_state,omitempty"`
	TrialActive     bool                   `json:"trial_active"`
	TrialExpired    bool                   `json:"trial_expired"`
	TrialDaysLeft   int                    `json:"trial_days_left"`
	DaysRemaining   int                    `json:"days_remaining"`
	License         map[string]any         `json:"license,omitempty"`
	OTAStatus       *RouterManageOTAStatus `json:"ota_status,omitempty"`
	Error           string                 `json:"error,omitempty"`
}

func (wp *WebPanelServer) setRouterAdminCookies(baseURL string, cookies []*http.Cookie) {
	if wp == nil || len(cookies) == 0 {
		return
	}
	key := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if key == "" {
		return
	}
	copied := make([]*http.Cookie, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || strings.TrimSpace(c.Name) == "" {
			continue
		}
		clone := *c
		copied = append(copied, &clone)
	}
	if len(copied) == 0 {
		return
	}
	wp.routerCookieMu.Lock()
	if wp.routerAdminCookies == nil {
		wp.routerAdminCookies = make(map[string][]*http.Cookie)
	}
	wp.routerAdminCookies[key] = copied
	wp.routerCookieMu.Unlock()
}

func (wp *WebPanelServer) getRouterAdminCookies(baseURL string) []*http.Cookie {
	if wp == nil {
		return nil
	}
	key := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if key == "" {
		return nil
	}
	wp.routerCookieMu.RLock()
	defer wp.routerCookieMu.RUnlock()
	src := wp.routerAdminCookies[key]
	if len(src) == 0 {
		return nil
	}
	out := make([]*http.Cookie, 0, len(src))
	for _, c := range src {
		if c == nil {
			continue
		}
		clone := *c
		out = append(out, &clone)
	}
	return out
}

func (wp *WebPanelServer) clearRouterAdminCookies(baseURL string) {
	if wp == nil {
		return
	}
	wp.routerCookieMu.Lock()
	defer wp.routerCookieMu.Unlock()
	if baseURL == "" {
		wp.routerAdminCookies = nil
		return
	}
	delete(wp.routerAdminCookies, strings.TrimRight(strings.TrimSpace(baseURL), "/"))
}

func (wp *WebPanelServer) resolvePairedRouterManageTarget() (baseURL, routerIP, mcpToken string, err error) {
	if wp == nil || wp.app == nil {
		return "", "", "", errors.New("本地服务未就绪")
	}
	ip, port, creds := wp.app.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return "", "", "", errors.New("尚未配对路由器，请先完成路由器配对")
	}
	tok := strings.TrimSpace(creds.McpToken)
	targetIP := strings.TrimSpace(creds.RouterIP)
	if targetIP == "" {
		targetIP = strings.TrimSpace(ip)
	}
	if ov := strings.TrimRight(strings.TrimSpace(wp.routerManageBaseURLOverride), "/"); ov != "" {
		return ov, targetIP, tok, nil
	}
	cleanIP, vErr := validateRFC1918IP(targetIP)
	if vErr != nil {
		return "", "", "", fmt.Errorf("已配对路由器地址不合法: %v", vErr)
	}
	targetPort := creds.RouterPort
	if targetPort <= 0 {
		targetPort = port
	}
	if targetPort <= 0 {
		targetPort = 80
	}
	return RouterBaseURL(cleanIP, targetPort), cleanIP, tok, nil
}

func newRouterManageHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: nil, // Direct LAN only; never route through system/VPN proxy
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (wp *WebPanelServer) loginRouterAdminSession(ctx context.Context, client *http.Client, baseURL, passcode string) error {
	pass := strings.TrimSpace(passcode)
	if pass == "" {
		return errors.New("请输入路由器管理员密码")
	}
	bodyBytes, err := json.Marshal(map[string]any{
		"passcode": pass,
		"remember": false,
	})
	if err != nil {
		return errors.New("构造登录请求失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/login", bytes.NewReader(bodyBytes))
	if err != nil {
		return errors.New("创建路由器登录请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接路由器管理接口: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxRouterManageProxyRespBytes))
	if resp.StatusCode != http.StatusOK {
		var errDoc map[string]any
		_ = json.Unmarshal(raw, &errDoc)
		if msg, _ := errDoc["error"].(string); strings.TrimSpace(msg) != "" {
			return errors.New(strings.TrimSpace(msg))
		}
		return fmt.Errorf("路由器密码验证失败（HTTP %d）", resp.StatusCode)
	}
	if cookies := resp.Cookies(); len(cookies) > 0 {
		wp.setRouterAdminCookies(baseURL, cookies)
	}
	return nil
}

func (wp *WebPanelServer) doRouterAdminJSON(ctx context.Context, timeout time.Duration, baseURL, mcpToken, method, path string, payload any, optionalPasscode string) (int, map[string]any, error) {
	client := newRouterManageHTTPClient(timeout)
	usedPasscodeLogin := false
	if strings.TrimSpace(optionalPasscode) != "" {
		if err := wp.loginRouterAdminSession(ctx, client, baseURL, optionalPasscode); err != nil {
			return http.StatusUnauthorized, nil, err
		}
		usedPasscodeLogin = true
	}

	var payloadBytes []byte
	if payload != nil {
		var err error
		payloadBytes, err = json.Marshal(payload)
		if err != nil {
			return http.StatusInternalServerError, nil, errors.New("构造请求体失败")
		}
	}

	sendOnce := func(withBearer bool, withCookies bool) (int, map[string]any, error) {
		var bodyReader io.Reader
		if payloadBytes != nil {
			bodyReader = bytes.NewReader(payloadBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, baseURL+path, bodyReader)
		if err != nil {
			return http.StatusInternalServerError, nil, errors.New("创建路由器请求失败")
		}
		if payloadBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		if withBearer && strings.TrimSpace(mcpToken) != "" {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(mcpToken))
		}
		if withCookies {
			for _, c := range wp.getRouterAdminCookies(baseURL) {
				req.AddCookie(c)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			return http.StatusBadGateway, nil, fmt.Errorf("连接路由器失败: %v", err)
		}
		defer resp.Body.Close()
		if cookies := resp.Cookies(); len(cookies) > 0 {
			wp.setRouterAdminCookies(baseURL, cookies)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxRouterManageProxyRespBytes))
		var doc map[string]any
		if len(bytes.TrimSpace(raw)) > 0 {
			_ = json.Unmarshal(raw, &doc)
		}
		if doc == nil {
			doc = map[string]any{}
		}
		return resp.StatusCode, doc, nil
	}

	// If caller just logged in with explicit passcode, use the fresh session cookies cleanly.
	if usedPasscodeLogin {
		code, doc, err := sendOnce(false, true)
		if err == nil && code == http.StatusUnauthorized {
			wp.clearRouterAdminCookies(baseURL)
		}
		return code, doc, err
	}

	// Primary (Zero-Password): try paired McpToken Bearer auth first (CairnOS v1.0.8+),
	// alongside any volatile session cookies already held in memory.
	hasBearer := strings.TrimSpace(mcpToken) != ""
	hasCookies := len(wp.getRouterAdminCookies(baseURL)) > 0
	code, doc, err := sendOnce(hasBearer, hasCookies)
	if err != nil {
		return code, doc, err
	}
	if code == http.StatusUnauthorized && hasBearer {
		// Fallback for older v1.0.6/v1.0.7 routers (both cookie sessions and lan_open mode)
		// that reject Authorization: Bearer on WebUI endpoints: retry once without Bearer.
		code, doc, err = sendOnce(false, hasCookies)
		if err != nil {
			return code, doc, err
		}
	}
	if code == http.StatusUnauthorized {
		wp.clearRouterAdminCookies(baseURL)
	}
	return code, doc, nil
}

func extractJSONInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func extractJSONBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}

func extractJSONString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func (wp *WebPanelServer) fetchRouterManageStatusSnapshot(ctx context.Context, baseURL, routerIP, mcpToken string) (int, RouterManageStatusResponse) {
	// Fetch /api/session without Bearer header so lan_open auto-login on older firmware is preserved.
	code, sessDoc, reqErr := wp.doRouterAdminJSON(ctx, 8*time.Second, baseURL, "", http.MethodGet, "/api/session", nil, "")
	if reqErr != nil {
		return http.StatusBadGateway, RouterManageStatusResponse{
			OK:        false,
			Paired:    true,
			RouterIP:  routerIP,
			RouterURL: baseURL + "/",
			Error:     reqErr.Error(),
		}
	}
	if code != http.StatusOK {
		return http.StatusBadGateway, RouterManageStatusResponse{
			OK:        false,
			Paired:    true,
			RouterIP:  routerIP,
			RouterURL: baseURL + "/",
			Error:     fmt.Sprintf("路由器 /api/session 返回 HTTP %d", code),
		}
	}

	out := RouterManageStatusResponse{
		OK:              true,
		Paired:          true,
		RouterIP:        routerIP,
		RouterURL:       baseURL + "/",
		RouterVersion:   extractJSONString(sessDoc, "version"),
		DeviceModel:     extractJSONString(sessDoc, "device_model"),
		Arch:            extractJSONString(sessDoc, "arch"),
		Authenticated:   extractJSONBool(sessDoc, "authenticated"),
		NeedsRouterAuth: !extractJSONBool(sessDoc, "authenticated"),
		AdminAccessMode: extractJSONString(sessDoc, "admin_access_mode"),
		LicenseState:    extractJSONString(sessDoc, "license_state"),
	}
	if licMap, ok := sessDoc["license"].(map[string]any); ok {
		out.License = licMap
		out.TrialActive = extractJSONBool(licMap, "trial_active")
		out.TrialExpired = extractJSONBool(licMap, "trial_expired")
		out.TrialDaysLeft = extractJSONInt(licMap, "trial_days_left")
		out.DaysRemaining = extractJSONInt(licMap, "days_remaining")
		if out.LicenseState == "" {
			out.LicenseState = extractJSONString(licMap, "license_state")
		}
	}

	// Primary (Zero-Password): Always probe /api/license/status with paired McpToken Bearer auth
	// first (CairnOS v1.0.8+ succeeds directly with zero password!).
	licCode, licDoc, licErr := wp.doRouterAdminJSON(ctx, 8*time.Second, baseURL, mcpToken, http.MethodGet, "/api/license/status", nil, "")
	if licErr == nil && licCode == http.StatusUnauthorized && out.Authenticated {
		// Older v1.0.6/v1.0.7 router in lan_open mode: retry without Bearer header.
		licCode, licDoc, licErr = wp.doRouterAdminJSON(ctx, 8*time.Second, baseURL, "", http.MethodGet, "/api/license/status", nil, "")
	}
	if licErr == nil && licCode == http.StatusOK {
		out.Authenticated = true
		out.NeedsRouterAuth = false
		if st := extractJSONString(licDoc, "license_state"); st != "" {
			out.LicenseState = st
		}
		out.TrialActive = extractJSONBool(licDoc, "trial_active")
		out.TrialExpired = extractJSONBool(licDoc, "trial_expired")
		out.TrialDaysLeft = extractJSONInt(licDoc, "trial_days_left")
		out.DaysRemaining = extractJSONInt(licDoc, "days_remaining")
		if licMap, ok := licDoc["license"].(map[string]any); ok {
			out.License = licMap
		}
	} else if licErr == nil && licCode == http.StatusUnauthorized {
		out.Authenticated = false
		out.NeedsRouterAuth = true
	}

	// Best-effort read of /api/status to surface cached ota_status on the Settings page
	// without requiring a manual "Check for updates" click (silently ignored on older firmware).
	stCode, stDoc, stErr := wp.doRouterAdminJSON(ctx, 5*time.Second, baseURL, mcpToken, http.MethodGet, "/api/status", nil, "")
	if stErr == nil && stCode == http.StatusUnauthorized && out.Authenticated {
		stCode, stDoc, stErr = wp.doRouterAdminJSON(ctx, 5*time.Second, baseURL, "", http.MethodGet, "/api/status", nil, "")
	}
	if stErr == nil && stCode == http.StatusOK && stDoc != nil {
		if otaMap, ok := stDoc["ota_status"].(map[string]any); ok && len(otaMap) > 0 {
			notes := extractJSONString(otaMap, "release_notes")
			if notes == "" {
				notes = extractJSONString(otaMap, "notes")
			}
			out.OTAStatus = &RouterManageOTAStatus{
				CheckedAt:      int64(extractJSONInt(otaMap, "checked_at")),
				CurrentVersion: extractJSONString(otaMap, "current_version"),
				LatestVersion:  extractJSONString(otaMap, "latest_version"),
				HasUpdate:      extractJSONBool(otaMap, "has_update"),
				MinFromOK:      extractJSONBool(otaMap, "min_from_ok"),
				ReleasedAt:     extractJSONString(otaMap, "released_at"),
				ReleaseNotes:   notes,
				Notes:          notes,
			}
		}
	}
	return http.StatusOK, out
}

func (wp *WebPanelServer) handleRouterManageStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	baseURL, routerIP, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusOK, RouterManageStatusResponse{
			OK:     true,
			Paired: false,
			Error:  err.Error(),
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	statusCode, out := wp.fetchRouterManageStatusSnapshot(ctx, baseURL, routerIP, mcpToken)
	writeJSON(w, statusCode, out)
}

func (wp *WebPanelServer) handleRouterManageAuth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	baseURL, routerIP, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var req struct {
		Passcode string `json:"passcode"`
	}
	raw, rErr := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if rErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}
	if strings.TrimSpace(req.Passcode) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请输入路由器管理员密码"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	client := newRouterManageHTTPClient(12 * time.Second)
	if err := wp.loginRouterAdminSession(ctx, client, baseURL, req.Passcode); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":                false,
			"needs_router_auth": true,
			"error":             err.Error(),
		})
		return
	}
	_, snap := wp.fetchRouterManageStatusSnapshot(ctx, baseURL, routerIP, mcpToken)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "路由器管理员密码验证通过",
		"status":  snap,
	})
}

func (wp *WebPanelServer) handleRouterLicenseClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	baseURL, _, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var req struct {
		Passcode   string `json:"passcode,omitempty"`
		ClaimToken string `json:"claim_token,omitempty"`
	}
	if raw, rErr := io.ReadAll(io.LimitReader(r.Body, 16*1024)); rErr == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	payload := map[string]any{}
	if tok := strings.TrimSpace(req.ClaimToken); tok != "" {
		payload["claim_token"] = tok
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	code, doc, reqErr := wp.doRouterAdminJSON(ctx, 20*time.Second, baseURL, mcpToken, http.MethodPost, "/api/license/claim", payload, req.Passcode)
	if reqErr != nil {
		status := code
		if status < 400 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{
			"ok":                false,
			"error":             reqErr.Error(),
			"needs_router_auth": status == http.StatusUnauthorized,
		})
		return
	}
	if code == http.StatusUnauthorized {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":                false,
			"needs_router_auth": true,
			"error":             "路由器需要管理员密码验证后才能领取 7 天体验授权",
		})
		return
	}
	if code != http.StatusOK {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = fmt.Sprintf("领取体验授权失败（HTTP %d）", code)
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": errMsg, "license": doc["license"]})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": extractJSONString(doc, "message"),
		"license": doc["license"],
	})
}

func (wp *WebPanelServer) handleRouterLicenseActivate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	baseURL, _, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var req struct {
		Code     string `json:"code"`
		Passcode string `json:"passcode,omitempty"`
	}
	raw, rErr := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if rErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}
	licCode := strings.TrimSpace(req.Code)
	if licCode == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请输入路由器授权码"})
		return
	}
	payload := map[string]any{"code": licCode}
	if strings.TrimSpace(req.Passcode) != "" {
		payload["confirm_passcode"] = strings.TrimSpace(req.Passcode)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	code, doc, reqErr := wp.doRouterAdminJSON(ctx, 15*time.Second, baseURL, mcpToken, http.MethodPost, "/api/license/activate", payload, req.Passcode)
	if reqErr != nil {
		status := code
		if status < 400 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{
			"ok":                false,
			"error":             reqErr.Error(),
			"needs_router_auth": status == http.StatusUnauthorized,
		})
		return
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = "请输入路由器管理员密码以确认激活授权"
		}
		writeJSON(w, code, map[string]any{
			"ok":                false,
			"needs_router_auth": true,
			"error":             errMsg,
		})
		return
	}
	if code != http.StatusOK {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = fmt.Sprintf("激活授权失败（HTTP %d）", code)
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": errMsg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": extractJSONString(doc, "message"),
		"license": doc["license"],
	})
}

func (wp *WebPanelServer) handleRouterUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	baseURL, _, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var req struct {
		Passcode string `json:"passcode,omitempty"`
	}
	if raw, rErr := io.ReadAll(io.LimitReader(r.Body, 16*1024)); rErr == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	code, doc, reqErr := wp.doRouterAdminJSON(ctx, 25*time.Second, baseURL, mcpToken, http.MethodPost, "/api/system/check-update", map[string]any{}, req.Passcode)
	if reqErr != nil {
		status := code
		if status < 400 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{
			"ok":                false,
			"error":             reqErr.Error(),
			"needs_router_auth": status == http.StatusUnauthorized,
		})
		return
	}
	if code == http.StatusUnauthorized {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"ok":                false,
			"needs_router_auth": true,
			"error":             "路由器需要管理员密码验证后才能检查固件更新",
		})
		return
	}
	if code != http.StatusOK {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = fmt.Sprintf("检查路由器更新失败（HTTP %d）", code)
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": errMsg})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"has_update":      extractJSONBool(doc, "has_update"),
		"min_from_ok":     extractJSONBool(doc, "min_from_ok"),
		"current_version": extractJSONString(doc, "current_version"),
		"latest_version":  extractJSONString(doc, "latest_version"),
		"released_at":     extractJSONString(doc, "released_at"),
		"notes":           extractJSONString(doc, "notes"),
		"arch":            extractJSONString(doc, "arch"),
	})
}

func (wp *WebPanelServer) handleRouterUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	baseURL, _, mcpToken, err := wp.resolvePairedRouterManageTarget()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	var req struct {
		Passcode string `json:"passcode,omitempty"`
	}
	if raw, rErr := io.ReadAll(io.LimitReader(r.Body, 16*1024)); rErr == nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	payload := map[string]any{}
	if strings.TrimSpace(req.Passcode) != "" {
		payload["confirm_passcode"] = strings.TrimSpace(req.Passcode)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 100*time.Second)
	defer cancel()
	code, doc, reqErr := wp.doRouterAdminJSON(ctx, 100*time.Second, baseURL, mcpToken, http.MethodPost, "/api/system/ota-upgrade", payload, req.Passcode)
	if reqErr != nil {
		status := code
		if status < 400 {
			status = http.StatusBadGateway
		}
		writeJSON(w, status, map[string]any{
			"ok":                false,
			"error":             reqErr.Error(),
			"needs_router_auth": status == http.StatusUnauthorized,
		})
		return
	}
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = "请输入路由器管理员密码以确认执行在线升级"
		}
		writeJSON(w, code, map[string]any{
			"ok":                false,
			"needs_router_auth": true,
			"error":             errMsg,
		})
		return
	}
	if code != http.StatusOK {
		errMsg := extractJSONString(doc, "error")
		if errMsg == "" {
			errMsg = fmt.Sprintf("路由器在线升级失败（HTTP %d）", code)
		}
		writeJSON(w, code, map[string]any{"ok": false, "error": errMsg})
		return
	}
	msg := extractJSONString(doc, "message")
	if msg == "" {
		msg = "路由器已开始在线升级并自动重启，约 30~60 秒后恢复连接"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": msg,
	})
}
