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
		`<title>成蹊电脑助手</title>`,
		`<span class="brand-title">成蹊电脑助手</span>`,
		`class="brand-logo"`,
		`width="22" height="22"`,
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

	// 2. ADR-016 / v1.3.7 Crisp DirectWrite Light + Dark CSS tokens & 3-tier typography
	for _, tok := range []string{
		`--font-sans: "Segoe UI", "Microsoft YaHei UI"`,
		`text-rendering: optimizeLegibility;`,
		`--text-title: 14px;`,
		`--text-action: 13px;`,
		`--text-body: 12.5px;`,
		`--text-badge: 11.5px;`,
		`--h-pill: 22px;`,
		`--h-btn: 34px;`,
		`--radius: 10px;`,
		`--radius-md: 7px;`,
		`--bg: #edf1f7;`,
		`--topbar-bg: rgba(248, 250, 252, 0.96);`,
		`--card: #ffffff;`,
		`--card-alt: #f8fafc;`,
		`--border: rgba(15, 23, 42, 0.09);`,
		`--border-strong: rgba(15, 23, 42, 0.16);`,
		`--divider: rgba(15, 23, 42, 0.08);`,
		`--text: #0f172a;`,
		`--text-2: #334155;`,
		`--muted: #64748b;`,
		`--primary: #2563eb;`,
		`--primary-btn: #2563eb;`,
		`--primary-hover: #1d4ed8;`,
		`--green: #30a46c;`,
		`--green-text: #047857;`,
		`--amber: #ffb224;`,
		`--amber-text: #b45309;`,
		`--red: #e5484d;`,
		`--red-text: #b91c1c;`,
		`--btn-sec-bg: #ffffff;`,
		`--input-bg: #ffffff;`,
		`html[data-theme="dark"]`,
		`html:not([data-theme="light"])`,
		`--bg: #0b0f17;`,
		`--topbar-bg: rgba(15, 20, 30, 0.96);`,
		`--card: #131a26;`,
		`--card-alt: #182030;`,
		`--border: rgba(148, 163, 184, 0.16);`,
		`--border-strong: rgba(148, 163, 184, 0.28);`,
		`--divider: rgba(148, 163, 184, 0.12);`,
		`--text: #f3f6fb;`,
		`--text-2: #cbd5e1;`,
		`--muted: #94a3b8;`,
		`--primary: #5b9bff;`,
		`--primary-btn: #2f71e3;`,
		`--primary-hover: #4b8ff8;`,
		`--green-text: #57c26c;`,
		`--amber-text: #ffc53d;`,
		`--red-text: #ff6b70;`,
		`--btn-sec-bg: #1c2536;`,
		`--input-bg: #0d131d;`,
	} {
		if !strings.Contains(html, tok) {
			t.Fatalf("P0-3 CSS missing required ADR-016/v1.3.7 token %q", tok)
		}
	}
	if strings.Contains(html, `-webkit-font-smoothing: antialiased`) {
		t.Fatalf("v1.3.7 CSS must not set -webkit-font-smoothing: antialiased (causes thin/blurry CJK text on Windows ClearType)")
	}

	// 3. First-paint Zero-CLS / Anti-FOUC synchronous script in <head>
	idxHeadEnd := strings.Index(html, `</head>`)
	idxThemeInit := strings.Index(html, `cairn_helper_theme`)
	idxTabInit := strings.Index(html, `cairn_helper_tab`)
	if !(idxThemeInit > 0 && idxThemeInit < idxHeadEnd && idxTabInit > 0 && idxTabInit < idxHeadEnd) {
		t.Fatalf("theme & tab first-paint init must run synchronously inside <head>")
	}

	// 4. Compact Topbar, Anti-Risk Card, 5-Pill Local Status, Doctor, and Settings Theme Switcher
	for _, elem := range []string{
		`id="headerConnPill"`,
		`id="headerConnText"`,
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
