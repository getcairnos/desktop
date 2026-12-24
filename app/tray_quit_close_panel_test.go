//go:build windows

package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestShouldClosePanelWindowStrictlyExcludesNormalBrowsersAndVaults(t *testing.T) {
	profileDir := `C:\Users\Alice\AppData\Local\Cairn\panel-profile`
	profileDirWithSpaces := `C:\Users\Alice Smith\AppData\Local\Cairn\panel-profile`

	cases := []struct {
		name       string
		cls        string
		title      string
		cmdLine    string
		profileDir string
		want       bool
	}{
		{
			name:       "standalone panel edge app window exact match",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" --app=http://127.0.0.1:18618/ --window-size=436,640 --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\panel-profile`,
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "standalone panel legacy title match",
			cls:        panelBrowserWndClassName,
			title:      AppNameCN,
			cmdLine:    `"C:\Program Files\Google\Chrome\Application\chrome.exe" --app=http://127.0.0.1:18618/ --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\panel-profile`,
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "standalone panel quoted flag with spaces in username",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" --app=http://127.0.0.1:18618/ "--user-data-dir=C:\Users\Alice Smith\AppData\Local\Cairn\panel-profile"`,
			profileDir: profileDirWithSpaces,
			want:       true,
		},
		{
			name:       "standalone panel separate user-data-dir token with spaces",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" --app=http://127.0.0.1:18618/ --user-data-dir "C:\Users\Alice Smith\AppData\Local\Cairn\panel-profile"`,
			profileDir: profileDirWithSpaces,
			want:       true,
		},
		{
			name:       "standalone panel mixed slashes and case insensitivity",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `msedge.exe --app=http://127.0.0.1:18618/ --user-data-dir=c:/users/alice/appdata/local/cairn/panel-profile\`,
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "standalone panel still loading with matching dedicated profile",
			cls:        panelBrowserWndClassName,
			title:      "127.0.0.1:18618",
			cmdLine:    `msedge.exe --app=http://127.0.0.1:18618/ --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\panel-profile`,
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "unreadable cmdline fallback allows exact standalone panel title",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    "",
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "unreadable cmdline fallback allows legacy standalone title",
			cls:        panelBrowserWndClassName,
			title:      AppNameCN,
			cmdLine:    "",
			profileDir: profileDir,
			want:       true,
		},
		{
			name:       "MUST NOT close normal Chrome tab viewing panel",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle + " - Google Chrome",
			cmdLine:    `"C:\Program Files\Google\Chrome\Application\chrome.exe"`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close normal Edge tab viewing panel",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle + " - Microsoft Edge",
			cmdLine:    `"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close normal Edge tab with em-dash",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle + " — Microsoft Edge",
			cmdLine:    "",
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close normal Edge tab with zero-width space",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle + " - Microsoft\u200b Edge",
			cmdLine:    "",
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close AI Vault browser window",
			cls:        panelBrowserWndClassName,
			title:      "Claude - Google Chrome",
			cmdLine:    `"C:\Program Files\Google\Chrome\Application\chrome.exe" --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\AIVaults\vault-claude-1`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close AI Vault even if title equals panel title without suffix",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `"C:\Program Files\Google\Chrome\Application\chrome.exe" --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\AIVaults\vault-claude-1`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close Workspace browser window",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `"C:\Program Files\Google\Chrome\Application\chrome.exe" --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\workspaces\ws-1`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT match profile directory prefix collision",
			cls:        panelBrowserWndClassName,
			title:      PanelWindowTitle,
			cmdLine:    `msedge.exe --app=http://127.0.0.1:18618/ --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\panel-profile-backup`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close unrelated third-party PWA app window",
			cls:        panelBrowserWndClassName,
			title:      "Notion",
			cmdLine:    `msedge.exe --app=https://www.notion.so`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close non-chromium window class",
			cls:        "CabinetWClass",
			title:      PanelWindowTitle,
			cmdLine:    "",
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close tray hidden window",
			cls:        trayWndClassName,
			title:      AppNameCN,
			cmdLine:    "",
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "MUST NOT close empty title auxiliary window",
			cls:        panelBrowserWndClassName,
			title:      "   ",
			cmdLine:    `msedge.exe --user-data-dir=C:\Users\Alice\AppData\Local\Cairn\panel-profile`,
			profileDir: profileDir,
			want:       false,
		},
		{
			name:       "unreadable cmdline rejects non-panel title",
			cls:        panelBrowserWndClassName,
			title:      "Some Other App",
			cmdLine:    "",
			profileDir: profileDir,
			want:       false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldClosePanelWindow(tc.cls, tc.title, tc.cmdLine, tc.profileDir)
			if got != tc.want {
				t.Fatalf("shouldClosePanelWindow(%q, %q, %q, %q) = %v, want %v",
					tc.cls, tc.title, tc.cmdLine, tc.profileDir, got, tc.want)
			}
		})
	}
}

func TestShutdownBroadcastsLifecycleEventAndClosesPanelOnce(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	app := NewAppController(DefaultRouterIP, DefaultRouterPort)
	app.cachePath = filepath.Join(tmp, "pairing.json")
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.disarmRoamingSvcFn = func(ctx context.Context) {}
	app.shutdownPanelGraceDelay = 30 * time.Millisecond

	var closeCalls atomic.Int32
	app.closePanelWindowsFn = func() int {
		closeCalls.Add(1)
		return 1
	}

	panel, err := StartWebPanelServerOnPort(app, 0)
	if err != nil {
		t.Fatalf("StartWebPanelServerOnPort failed: %v", err)
	}
	app.SetPanel(panel)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, panel.URL()+"/api/lifecycle/events", nil)
	if err != nil {
		t.Fatalf("new request failed: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/lifecycle/events failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read initial SSE line failed: %v", err)
	}
	if !strings.Contains(firstLine, ": connected") {
		t.Fatalf("expected initial ': connected' SSE comment, got %q", firstLine)
	}

	// Trigger concurrent Shutdown() from two goroutines (mirrors tray OnExit + main() Shutdown).
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		app.Shutdown()
	}()
	go func() {
		defer wg.Done()
		app.Shutdown()
	}()

	restBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read remaining SSE stream failed: %v", err)
	}
	wg.Wait()

	rest := string(restBytes)
	if !strings.Contains(rest, "event: shutdown") || !strings.Contains(rest, `"shutting_down":true`) {
		t.Fatalf("expected SSE shutdown event on exit, got %q", rest)
	}
	if got := closeCalls.Load(); got != 1 {
		t.Fatalf("expected closePanelWindowsFn to be called exactly once, got %d", got)
	}
	if !app.StatusSnapshot().ShuttingDown {
		t.Fatalf("expected StatusSnapshot().ShuttingDown == true after explicit Shutdown")
	}
}

func TestShutdownForSelfUpdatePreservesPanelWindowAndSkipsShutdownEvent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	app := NewAppController(DefaultRouterIP, DefaultRouterPort)
	app.cachePath = filepath.Join(tmp, "pairing.json")
	app.settingsPath = filepath.Join(tmp, "settings.json")
	app.disarmRoamingSvcFn = func(ctx context.Context) {}

	var closeCalls atomic.Int32
	app.closePanelWindowsFn = func() int {
		closeCalls.Add(1)
		return 1
	}

	panel, err := StartWebPanelServerOnPort(app, 0)
	if err != nil {
		t.Fatalf("StartWebPanelServerOnPort failed: %v", err)
	}
	app.SetPanel(panel)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, panel.URL()+"/api/lifecycle/events", nil)
	if err != nil {
		t.Fatalf("new request failed: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/lifecycle/events failed: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read initial SSE line failed: %v", err)
	}

	app.ShutdownForSelfUpdate()

	restBytes, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read SSE after self-update handoff failed: %v", err)
	}
	if strings.Contains(string(restBytes), "event: shutdown") {
		t.Fatalf("self-update handoff MUST NOT emit shutdown event to close panel, got %q", string(restBytes))
	}
	if got := closeCalls.Load(); got != 0 {
		t.Fatalf("self-update handoff MUST NOT call closePanelWindowsFn, got %d calls", got)
	}
	if app.StatusSnapshot().ShuttingDown {
		t.Fatalf("expected StatusSnapshot().ShuttingDown == false during self-update handoff")
	}
}
