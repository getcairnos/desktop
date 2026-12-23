package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRouterOpenAdminExternalURLValidationAndDispatch(t *testing.T) {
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

	cwTrue := true
	app.mu.Lock()
	app.creds = &PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-admin",
		Role:       "admin",
		CanWrite:   &cwTrue,
	}
	app.mu.Unlock()

	wp, err := StartWebPanelServer(app)
	if err != nil {
		t.Fatalf("StartWebPanelServer failed: %v", err)
	}
	defer wp.Close()

	postURL := func(rawURL string) (*http.Response, map[string]any) {
		b, _ := json.Marshal(map[string]string{"url": rawURL})
		req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/router/open-admin", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", wp.URL())
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("POST /api/router/open-admin failed: %v", reqErr)
		}
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		return resp, out
	}

	// 1. Valid full http/https URLs must succeed and invoke openRouterAdminURLFn
	validCases := []struct {
		in   string
		want string
	}{
		{"http://192.168.103.1", "http://192.168.103.1"},
		{"https://github.com/getcairnos/desktop", "https://github.com/getcairnos/desktop"},
		{"#overview", "http://192.168.103.1/#overview"},
		{"#routes", "http://192.168.103.1/#routes"},
		{"/#routes", "http://192.168.103.1/#routes"},
	}
	for _, tc := range validCases {
		opened = nil
		resp, out := postURL(tc.in)
		if resp.StatusCode != http.StatusOK || out["ok"] != true {
			t.Fatalf("url=%q expected 200 ok, got %d %+v", tc.in, resp.StatusCode, out)
		}
		if out["url"] != tc.want || len(opened) != 1 || opened[0] != tc.want {
			t.Fatalf("url=%q expected opened %q, got resp=%v opened=%v", tc.in, tc.want, out["url"], opened)
		}
	}

	// 2. Illegal protocols, empty URLs, control chars, userinfo, traversal, and self-panel URLs must return 400
	invalidURLs := []string{
		"",
		"   ",
		"file:///C:/Windows/win.ini",
		"javascript:alert(1)",
		"ms-settings:regionlanguage",
		"data:text/html,<h1>x</h1>",
		"ftp://192.168.103.1/pub",
		"http://user:pass@192.168.103.1/",
		"http://192.168.103.1/\r\nX-Injected: 1",
		"http://192.168.103.1/\\evil",
		"//evil.example.com/path",
		"/../etc/passwd",
		wp.URL(),
		wp.URL() + "/#settings",
		"http://127.0.0.1:18618/",
	}
	for _, bad := range invalidURLs {
		opened = nil
		resp, out := postURL(bad)
		if resp.StatusCode != http.StatusBadRequest || out["code"] != "INVALID_BROWSER_URL" {
			t.Fatalf("bad url=%q expected 400 INVALID_BROWSER_URL, got %d %+v", bad, resp.StatusCode, out)
		}
		if len(opened) != 0 {
			t.Fatalf("bad url=%q must never trigger browser open, got %v", bad, opened)
		}
	}

	// 3. Cross-origin / missing-origin / non-JSON / cross-site Sec-Fetch-Site must be rejected with 403
	securityCases := []struct {
		name        string
		origin      string
		referer     string
		contentType string
		secFetch    string
	}{
		{"cross-origin", "https://evil.example.com", "", "application/json", "same-origin"},
		{"null-origin", "null", "", "application/json", "same-origin"},
		{"missing-origin-and-referer", "", "", "application/json", ""},
		{"form-content-type", wp.URL(), "", "text/plain", "same-origin"},
		{"cross-site-sec-fetch", wp.URL(), "", "application/json", "cross-site"},
	}
	for _, sc := range securityCases {
		opened = nil
		req, _ := http.NewRequest(http.MethodPost, wp.URL()+"/api/router/open-admin", strings.NewReader(`{"url":"http://192.168.103.1"}`))
		if sc.contentType != "" {
			req.Header.Set("Content-Type", sc.contentType)
		}
		if sc.origin != "" {
			req.Header.Set("Origin", sc.origin)
		}
		if sc.referer != "" {
			req.Header.Set("Referer", sc.referer)
		}
		if sc.secFetch != "" {
			req.Header.Set("Sec-Fetch-Site", sc.secFetch)
		}
		resp, reqErr := http.DefaultClient.Do(req)
		if reqErr != nil {
			t.Fatalf("security case %s request failed: %v", sc.name, reqErr)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("security case %s expected 403, got %d", sc.name, resp.StatusCode)
		}
		if len(opened) != 0 {
			t.Fatalf("security case %s must never open browser, got %v", sc.name, opened)
		}
	}
}

func TestWebPanelNoDirectWindowOpenRegression(t *testing.T) {
	files, err := filepath.Glob("webpanel_*.go")
	if err != nil {
		t.Fatalf("glob webpanel_*.go failed: %v", err)
	}
	if len(files) == 0 {
		t.Fatalf("expected webpanel_*.go files")
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, readErr := os.ReadFile(f)
		if readErr != nil {
			t.Fatalf("read %s failed: %v", f, readErr)
		}
		src := string(raw)
		if strings.Contains(src, "window.open(") {
			t.Fatalf("regression: %s still contains direct window.open(...); all external/router links must route via /api/router/open-admin", f)
		}
	}

	coreRaw, err := os.ReadFile("webpanel_script_core.go")
	if err != nil {
		t.Fatalf("read webpanel_script_core.go failed: %v", err)
	}
	core := string(coreRaw)
	for _, mustHave := range []string{
		"async function openExternalURLInDefaultBrowser(",
		"apiJSON('/api/router/open-admin'",
		`closest('a[target="_blank"][href]')`,
		"openExternalURLInDefaultBrowser(target)",
		"openExternalURLInDefaultBrowser(url)",
	} {
		if !strings.Contains(core, mustHave) {
			t.Fatalf("webpanel_script_core.go missing required default-browser routing token %q", mustHave)
		}
	}
}
