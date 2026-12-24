package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestV194FiveTabContractAndUXPolish(t *testing.T) {
	html := panelHeadCSS + panelBodyHTML + panelScriptHTML

	// 1. 5-Tab navigation + #connect alias + single-row 5-column CSS
	for _, must := range []string{
		`grid-template-columns: repeat(5, minmax(0, 1fr))`,
		`var tabAliases = { connect: 'overview' };`,
		`if (raw === 'connect') return 'overview';`,
		`id="btnTabOverview" data-tab="overview"`,
		`id="btnTabRoaming" data-tab="roaming"`,
		`id="btnTabAI" data-tab="ai"`,
		`id="btnTabDevices" data-tab="devices"`,
		`id="btnTabSettings" data-tab="settings"`,
		`id="paneOverview"`,
		`id="paneRoaming"`,
		`id="paneAI"`,
		`id="paneDevices"`,
		`id="paneSettings"`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.4 5-tab HTML/CSS/JS missing %q", must)
		}
	}

	// Removed legacy collapse toggles / duplicate guard section
	for _, removed := range []string{
		`id="btnTabConnect"`,
		`id="paneConnect"`,
		`id="aiShareHubToggle"`,
		`id="roamingCollapseToggle"`,
		`id="lanToolsCollapseToggle"`,
	} {
		if strings.Contains(panelBodyHTML, removed) {
			t.Fatalf("panelBodyHTML must not retain removed legacy element %q", removed)
		}
	}

	// 2. Calm connected compact 1-line router card
	for _, must := range []string{
		`#popoverRouterCard.is-calm-compact`,
		`id="routerCalmRow"`,
		`id="routerCalmName"`,
		`id="routerCalmPill"`,
		`id="btnCalmTogglePairBox"`,
		`var isCalmConnected =`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.4 calm compact router card missing %q", must)
		}
	}

	// 3. Daily share soft limit unit (次/天), recommendation copy, and quick presets (0/50/150) inside AI tab only
	idxAI := strings.Index(panelBodyHTML, `id="paneAI"`)
	idxDevices := strings.Index(panelBodyHTML, `id="paneDevices"`)
	idxSettings := strings.Index(panelBodyHTML, `id="paneSettings"`)
	aiPane := panelBodyHTML[idxAI:idxDevices]
	settingsPane := panelBodyHTML[idxSettings:]
	for _, mustInAI := range []string{
		`id="aiShareGuardCard"`,
		`每日对外共享软上限（次/天）`,
		`0 = 不限；自用建议 30–50 次，团队共享建议 100–200 次，超限自动保本机额度`,
		`<span class="guard-unit-suffix">次/天</span>`,
		`id="guardLimitPresets"`,
		`data-limit-preset="0"`,
		`data-limit-preset="50"`,
		`data-limit-preset="150"`,
		`id="aiHubCooldownNote"`,
	} {
		if !strings.Contains(aiPane, mustInAI) {
			t.Fatalf("Tab 3 (#paneAI) missing required v1.9.4 element %q", mustInAI)
		}
	}
	if strings.Contains(settingsPane, `id="inputGuardDailyLimit"`) {
		t.Fatalf("Single Source of Truth violation: #inputGuardDailyLimit must live only in AI tab, not Settings tab")
	}

	// 4. AI 429 error source attribution & admin-only deep-link / member read-only message
	for _, must := range []string{
		`来源：路由器 AI 服务`,
		`来源：本机算力引擎`,
		`前往路由器切换模型 / 查算力源 ↗`,
		`请联系管理员在路由器后台切换备用模型`,
		`查看本机 AI 引擎状态`,
		`/api/router/open-admin`,
		`data-ai-open-router-hash="#aiservice/models"`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("v1.9.4 AI 429 attribution / deep-link missing %q", must)
		}
	}
}

func TestV194SanitizeRouterAdminHashAllowlist(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"#ai", "#ai"},
		{"ai", "#ai"},
		{"#aiservice", "#aiservice"},
		{"#aiservice/models", "#aiservice/models"},
		{"#aiservice/clients", "#aiservice/clients"},
		{"#remote/mesh", "#remote/mesh"},
		{"#settings", "#settings"},
		{"#devices", "#devices"},
	}
	for _, tc := range validCases {
		got, ok := SanitizeRouterAdminHash(tc.in)
		if !ok || got != tc.want {
			t.Fatalf("SanitizeRouterAdminHash(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	invalidCases := []string{
		"https://evil.example.com",
		"//evil.example.com",
		"#https://evil.example.com",
		"#aiservice/models?redirect=https://evil.com",
		"#plugins/ai-service",
		"#../../etc/passwd",
		"#unknown-page",
		"#ai\r\nLocation: evil",
		"#ai@evil.com",
		`#plugins\ai-service`,
	}
	for _, bad := range invalidCases {
		if got, ok := SanitizeRouterAdminHash(bad); ok {
			t.Fatalf("SanitizeRouterAdminHash(%q) unexpectedly accepted as %q", bad, got)
		}
	}
}

func TestV194RouterOpenAdminRBACAndHashValidation(t *testing.T) {
	origOpen := openRouterAdminURLFn
	var opened []string
	openRouterAdminURLFn = func(u string) {
		opened = append(opened, u)
	}
	defer func() { openRouterAdminURLFn = origOpen }()

	tmp := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.cachePath = filepath.Join(tmp, "pairing.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	postOpen := func(hash string) (*http.Response, map[string]any) {
		b, _ := json.Marshal(map[string]string{"hash": hash})
		req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/router/open-admin", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", wp.URL())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST /api/router/open-admin failed: %v", err)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	// 1. Unpaired -> 401
	r1, _ := postOpen("#aiservice/models")
	if r1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unpaired expected 401, got %d", r1.StatusCode)
	}

	// 2. Member (read-only) -> 403 (ADR-024)
	cwFalse := false
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-member",
		Role:       "member",
		CanWrite:   &cwFalse,
	}
	app.mu.Unlock()

	r2, out2 := postOpen("#aiservice/models")
	if r2.StatusCode != http.StatusForbidden || out2["code"] != "FORBIDDEN_READONLY" {
		t.Fatalf("member expected 403 FORBIDDEN_READONLY, got %d %+v", r2.StatusCode, out2)
	}
	if len(opened) != 0 {
		t.Fatalf("member must never trigger browser open, got %v", opened)
	}

	// 3. Admin + non-allowlisted hash -> 400
	cwTrue := true
	app.mu.Lock()
	app.creds.Role = "admin"
	app.creds.CanWrite = &cwTrue
	app.mu.Unlock()

	r3, out3 := postOpen("https://evil.example.com")
	if r3.StatusCode != http.StatusBadRequest || out3["code"] != "INVALID_ADMIN_HASH" {
		t.Fatalf("invalid hash expected 400 INVALID_ADMIN_HASH, got %d %+v", r3.StatusCode, out3)
	}
	if len(opened) != 0 {
		t.Fatalf("invalid hash must never trigger browser open, got %v", opened)
	}

	// 4. Admin + allowlisted hash -> 200 and exact controlled URL
	r4, out4 := postOpen("#aiservice/models")
	if r4.StatusCode != http.StatusOK || out4["ok"] != true {
		t.Fatalf("admin allowlisted hash expected 200 ok, got %d %+v", r4.StatusCode, out4)
	}
	wantURL := "http://192.168.103.1/#aiservice/models"
	if out4["url"] != wantURL || len(opened) != 1 || opened[0] != wantURL {
		t.Fatalf("expected opened URL %q, got resp=%v opened=%v", wantURL, out4["url"], opened)
	}

	// 5. Cross-site Origin must be rejected with 403
	crossReq, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/router/open-admin", strings.NewReader(`{"hash":"#ai"}`))
	crossReq.Header.Set("Content-Type", "application/json")
	crossReq.Header.Set("Origin", "https://evil.example.com")
	crossResp, err := client.Do(crossReq)
	if err != nil {
		t.Fatalf("cross-origin POST failed: %v", err)
	}
	crossResp.Body.Close()
	if crossResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST expected 403, got %d", crossResp.StatusCode)
	}

	// 6. Malformed RouterIP in creds must be rejected with 400 and never open browser
	app.mu.Lock()
	app.creds.RouterIP = "user@evil.com"
	app.mu.Unlock()
	r6, _ := postOpen("#ai")
	if r6.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed RouterIP expected 400, got %d", r6.StatusCode)
	}
	if len(opened) != 1 {
		t.Fatalf("malformed RouterIP must not trigger browser open, got %v", opened)
	}
}

func TestV194GuardDailyLimitUpperBoundValidation(t *testing.T) {
	tmp := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.cachePath = filepath.Join(tmp, "pairing.json")
	defer app.Shutdown()

	over := 100000
	if _, err := app.UpdateDesktopGuardConfig(DesktopGuardConfigUpdate{DailyShareSoftLimit: &over}); err == nil {
		t.Fatalf("expected error for daily_share_soft_limit > 99999")
	}
	okVal := 150
	st, err := app.UpdateDesktopGuardConfig(DesktopGuardConfigUpdate{DailyShareSoftLimit: &okVal})
	if err != nil {
		t.Fatalf("expected valid daily_share_soft_limit=150 to succeed, got %v", err)
	}
	if st.Quota.DailyShareSoftLimit != 150 {
		t.Fatalf("expected persisted limit 150, got %d", st.Quota.DailyShareSoftLimit)
	}
}

func TestV194AIChat429SourceHeader(t *testing.T) {
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error":"上游模型 429 频率限制，请稍后重试"}`))
	}))
	defer routerSrv.Close()

	tmp := t.TempDir()
	app := NewAppController("127.0.0.1", 80)
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.cachePath = filepath.Join(tmp, "pairing.json")
	cwTrue := true
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 80,
		McpToken:   "tok-admin",
		BusURL:     routerSrv.URL + "/api/ai-butler/bus",
		Role:       "admin",
		CanWrite:   &cwTrue,
	}
	app.mu.Unlock()
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/ai/chat", strings.NewReader(`{"message":"hi","stream":false}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", wp.URL())
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/ai/chat failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 passthrough, got %d", resp.StatusCode)
	}
	if src := resp.Header.Get("X-Cairn-AI-Source"); src != "router_ai" {
		t.Fatalf("expected X-Cairn-AI-Source=router_ai, got %q", src)
	}
}
