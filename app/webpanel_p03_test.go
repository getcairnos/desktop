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

	// 2. ADR-016 / Browser Extension v3.6.23 Light + Dark CSS tokens & 3-tier typography
	for _, tok := range []string{
		`--text-title: 14px;`,
		`--text-action: 12.5px;`,
		`--text-body: 12px;`,
		`--text-badge: 11px;`,
		`--h-pill: 22px;`,
		`--h-btn: 34px;`,
		`--radius: 10px;`,
		`--radius-md: 6px;`,
		`--bg: #f1f5f9;`,
		`--topbar-bg: rgba(255,255,255,0.96);`,
		`--card: #ffffff;`,
		`--card-alt: #f8fafc;`,
		`--border: #e2e8f0;`,
		`--border-strong: #cbd5e1;`,
		`--text: #0f172b;`,
		`--text-2: #2d384d;`,
		`--muted: #526075;`,
		`--primary: #2563eb;`,
		`--primary-btn: #2563eb;`,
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
		`--topbar-bg: rgba(13,15,20,0.94);`,
		`--card: #111318;`,
		`--card-alt: #191d26;`,
		`--border: #283042;`,
		`--border-strong: #374158;`,
		`--text: #ffffff;`,
		`--text-2: #e2e8f0;`,
		`--muted: #b4bed2;`,
		`--primary: #4d8eff;`,
		`--primary-btn: #2f71e3;`,
		`--primary-hover: #6fa6ff;`,
		`--green-text: #57c26c;`,
		`--amber-text: #ffc53d;`,
		`--red-text: #ff6369;`,
		`--btn-sec-bg: #1c212c;`,
		`--input-bg: #09090b;`,
	} {
		if !strings.Contains(html, tok) {
			t.Fatalf("P0-3 CSS missing required ADR-016 token %q", tok)
		}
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
