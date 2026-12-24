package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebPanelP03VisualTokensAndSingleScreenIA(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL())
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)

	// 1. Brand copy & forbidden legacy/pinyin strings (ADR-001 / ADR-016)
	for _, must := range []string{
		`<title>成蹊 CairnOS · AI 电脑助手</title>`,
		`id="popoverTopbar"`,
		`id="brandFaviconLink"`,
		`/favicon.png?v=cairn3`,
	} {
		if !strings.Contains(html, must) {
			t.Fatalf("P0-3 HTML missing brand element %q", must)
		}
	}
	for _, forbidden := range []string{
		`成蹊电脑管家`,
		`Cairn Host Helper`,
		"Cheng" + "xi",
		"cheng" + "xi",
		`切换落地线路`,
		`更换出口 IP`,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("P0-3 HTML must not contain forbidden string %q", forbidden)
		}
	}

	// 2. Router WebUI 1:1 Design Tokens (app_tokens.css) Light + Dark palettes & 4-tier typography scale
	for _, tok := range []string{
		`--font-sans: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC"`,
		`text-rendering: optimizeLegibility;`,
		`--text-l1: 14px;`,
		`--text-l2: 13px;`,
		`--text-l3: 12px;`,
		`--text-l4: 11.5px;`,
		`--text-title: var(--text-l1);`,
		`--text-action: var(--text-l2);`,
		`--text-body: var(--text-l2);`,
		`--text-badge: var(--text-l4);`,
		`--h-pill: 22px;`,
		`--h-btn: 34px;`,
		`--radius: 12px;`,
		`--radius-md: 6px;`,
		`--bg: #f1f5f9;`,
		`--topbar-bg: rgba(255, 255, 255, 0.96);`,
		`--card: #ffffff;`,
		`--card-alt: #f8fafc;`,
		`--border: #e2e8f0;`,
		`--border-strong: #cbd5e1;`,
		`--divider: #e2e8f0;`,
		`--text: #0f172b;`,
		`--text-2: #2d384d;`,
		`--text-sub: #2d384d;`,
		`--muted: #526075;`,
		`--primary: #2563eb;`,
		`--primary-btn: #2563eb;`,
		`--primary-btn-text: #ffffff;`,
		`--primary-hover: #1d4ed8;`,
		`--green: #30a46c;`,
		`--green-text: #047857;`,
		`--amber: #ffb224;`,
		`--amber-text: #b45309;`,
		`--red: #e5484d;`,
		`--red-text: #b91c1c;`,
		`--btn-sec-bg: #f8fafc;`,
		`--input-bg: #ffffff;`,
		`html[data-theme="dark"]`,
		`html:not([data-theme="light"])`,
		`--bg: #070708;`,
		`--topbar-bg: rgba(13, 15, 20, 0.94);`,
		`--card: #111318;`,
		`--card-alt: #191d26;`,
		`--border: #283042;`,
		`--border-strong: #374158;`,
		`--divider: #283042;`,
		`--text: #ffffff;`,
		`--text-2: #e2e8f0;`,
		`--text-sub: #e2e8f0;`,
		`--muted: #b4bed2;`,
		`--primary: #4d8eff;`,
		`--primary-btn: #2f71e3;`,
		`--primary-hover: #6fa6ff;`,
		`--green-text: #57c26c;`,
		`--amber-text: #ffc53d;`,
		`--red-text: #ff6369;`,
		`--btn-sec-bg: #27272a;`,
		`--input-bg: #09090b;`,
	} {
		if !strings.Contains(html, tok) {
			t.Fatalf("P0-3 CSS missing required router-aligned design token %q", tok)
		}
	}
	if strings.Contains(html, `-webkit-font-smoothing: antialiased`) {
		t.Fatalf("v1.3.8 CSS must not set -webkit-font-smoothing: antialiased (causes thin/blurry CJK text on Windows ClearType)")
	}
	if strings.Contains(html, `#0b0f17`) || strings.Contains(html, `#131a26`) || strings.Contains(html, `linear-gradient(180deg, #3b82f6`) {
		t.Fatalf("v1.3.8 CSS must not retain legacy blue-tinted dark surfaces or gradient primary button")
	}
	if got := strings.Count(html, `--tab-active-bg: #191d26;`); got != 2 {
		t.Fatalf("CSS must define --tab-active-bg: #191d26; in both explicit and prefers-color-scheme dark blocks, got %d", got)
	}

	// 3. First-paint Zero-CLS / Anti-FOUC synchronous script in <head>
	idxHeadEnd := strings.Index(html, `</head>`)
	idxThemeInit := strings.Index(html, `cairn_helper_theme`)
	idxTabInit := strings.Index(html, `cairn_helper_tab`)
	if !(idxThemeInit > 0 && idxThemeInit < idxHeadEnd && idxTabInit > 0 && idxTabInit < idxHeadEnd) {
		t.Fatalf("theme & tab first-paint init must run synchronously inside <head>")
	}

	// 4. Compact Merged Topbar, Anti-Risk Card, 5-Pill Local Status, Doctor, and Settings Theme Switcher
	for _, elem := range []string{
		`id="headerConnPill"`,
		`id="headerOnlineDot"`,
		`id="headerRolePill"`,
		`id="btnQuickTheme"`,
		`id="popoverAntiRiskCard"`,
		`id="antiRiskList"`,
		`/api/anti-risk/alerts`,
		`/api/anti-risk/snooze`,
		`/api/anti-risk/dismiss`,
		`id="popoverLocalStatusCard"`,
		`id="pillLocalRouter"`,
		`id="pillLocalDns"`,
		`id="pillLocalProxy"`,
		`id="pillLocalVpn"`,
		`id="pillLocalExit"`,
		`id="localPillActionBar"`,
		`id="btnRunDoctor"`,
		`/api/doctor`,
		`/api/repair/status`,
		`/api/repair/proxy`,
		`/api/repair/env-proxy`,
		`/api/repair/restore`,
		`/api/repair/open-net-panel`,
		`/api/flush-dns`,
		`id="themeSegGroup"`,
		`id="btnThemeSystem"`,
		`id="btnThemeLight"`,
		`id="btnThemeDark"`,
		`id="settingsRoleText"`,
		`id="btnSettingsRestoreBackup"`,
	} {
		if !strings.Contains(html, elem) {
			t.Fatalf("P0-3 WebPanel missing required element or endpoint %q", elem)
		}
	}
}

func TestStatusSnapshotExposesRoleAndCanWrite(t *testing.T) {
	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = filepath.Join(t.TempDir(), "s.json")
	defer app.Shutdown()

	canWriteFalse := false
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.101.1",
		RouterPort: 80,
		McpToken:   "tok-member-12345678",
		Role:       "member",
		CanWrite:   &canWriteFalse,
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	resp, err := http.Get(wp.URL() + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status failed: %v", err)
	}
	defer resp.Body.Close()
	var got StatusSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode /api/status failed: %v", err)
	}
	if got.Role != "member" || got.CanWrite {
		t.Fatalf("expected member role with can_write=false, got role=%q can_write=%v", got.Role, got.CanWrite)
	}
}
