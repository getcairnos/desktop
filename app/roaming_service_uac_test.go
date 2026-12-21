package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsAllowedRoamingServiceElevateFlag(t *testing.T) {
	allowed := []string{
		RoamingServiceInstallFlag,
		RoamingServiceUninstallFlag,
	}
	for _, flag := range allowed {
		if !isAllowedRoamingServiceElevateFlag(flag) {
			t.Fatalf("expected flag %q to be allowed", flag)
		}
	}

	disallowed := []string{
		"",
		" ",
		"--roaming-service",
		"--install-roaming-service && calc.exe",
		"--install-roaming-service --extra",
		"cmd /c whoami",
		"powershell -enc AAA",
		"--uninstall-roaming-service;net user",
	}
	for _, flag := range disallowed {
		if isAllowedRoamingServiceElevateFlag(flag) {
			t.Fatalf("expected disallowed flag %q to be rejected", flag)
		}
	}
}

func TestIsLoopbackRemoteAddr(t *testing.T) {
	okAddrs := []string{
		"127.0.0.1:54321",
		"127.0.0.1",
		"[::1]:54321",
		"::1",
		"localhost:18618",
	}
	for _, addr := range okAddrs {
		if !isLoopbackRemoteAddr(addr) {
			t.Fatalf("expected %q to be recognized as loopback", addr)
		}
	}

	badAddrs := []string{
		"",
		"192.168.10.203:12345",
		"10.0.0.5:8080",
		"8.8.8.8:443",
		"[2001:db8::1]:443",
	}
	for _, addr := range badAddrs {
		if isLoopbackRemoteAddr(addr) {
			t.Fatalf("expected %q to be rejected as non-loopback", addr)
		}
	}
}

func TestRoamingServiceInstallUninstallConcurrencyGuard(t *testing.T) {
	tmpDir := t.TempDir()
	app := NewAppController("127.0.0.1", 1)
	app.settingsPath = filepath.Join(tmpDir, "helper_settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.roaming.networkSnapFn = func() ([]string, []string) { return []string{"172.20.10.1"}, nil }
	app.roaming.localIPsFn = func() []string { return []string{"172.20.10.5"} }
	defer app.Shutdown()

	origInstall := installRoamingServiceElevatedFn
	origUninstall := uninstallRoamingServiceElevatedFn
	defer func() {
		installRoamingServiceElevatedFn = origInstall
		uninstallRoamingServiceElevatedFn = origUninstall
	}()

	started := make(chan struct{})
	release := make(chan struct{})
	installRoamingServiceElevatedFn = func() error {
		close(started)
		<-release
		return nil
	}
	uninstallRoamingServiceElevatedFn = func() error {
		return nil
	}

	done := make(chan error, 1)
	go func() {
		_, err := app.InstallRoamingService()
		done <- err
	}()

	<-started

	// Concurrent install must fail fast with ErrRoamingServiceOpInProgress.
	if _, err := app.InstallRoamingService(); !errors.Is(err, ErrRoamingServiceOpInProgress) {
		t.Fatalf("expected ErrRoamingServiceOpInProgress on concurrent install, got %v", err)
	}
	// Concurrent uninstall must also be blocked while install UAC is in progress.
	if _, err := app.UninstallRoamingService(); !errors.Is(err, ErrRoamingServiceOpInProgress) {
		t.Fatalf("expected ErrRoamingServiceOpInProgress on concurrent uninstall, got %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first InstallRoamingService failed: %v", err)
	}

	// After release, subsequent uninstall should succeed.
	if _, err := app.UninstallRoamingService(); err != nil {
		t.Fatalf("subsequent UninstallRoamingService failed: %v", err)
	}
}

func TestWebPanelRoamingServiceInstallUninstallEndpoints(t *testing.T) {
	tmpDir := t.TempDir()
	app := NewAppController("127.0.0.1", 1)
	app.settingsPath = filepath.Join(tmpDir, "helper_settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.roaming.networkSnapFn = func() ([]string, []string) { return []string{"172.20.10.1"}, nil }
	app.roaming.localIPsFn = func() []string { return []string{"172.20.10.5"} }
	defer app.Shutdown()
	wp := &WebPanelServer{app: app}

	origInstall := installRoamingServiceElevatedFn
	origUninstall := uninstallRoamingServiceElevatedFn
	defer func() {
		installRoamingServiceElevatedFn = origInstall
		uninstallRoamingServiceElevatedFn = origUninstall
	}()

	// 1. Method not allowed
	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqGet.RemoteAddr = "127.0.0.1:50000"
	recGet := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET install, got %d", recGet.Code)
	}

	// 2. Non-loopback RemoteAddr rejected with 403
	reqRemote := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqRemote.RemoteAddr = "10.0.0.8:50000"
	recRemote := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recRemote, reqRemote)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback install, got %d", recRemote.Code)
	}

	// 3. Cross-origin request rejected with 403
	reqOrigin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/uninstall", nil)
	reqOrigin.RemoteAddr = "127.0.0.1:50000"
	reqOrigin.Header.Set("Origin", "https://evil.example")
	recOrigin := httptest.NewRecorder()
	wp.handleRoamingServiceUninstall(recOrigin, reqOrigin)
	if recOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for external origin uninstall, got %d", recOrigin.Code)
	}

	// 3b. DNS rebinding request (non-loopback Host with matching Origin) rejected with 403
	reqRebind := httptest.NewRequest(http.MethodPost, "http://evil.example:18618/api/roaming-service/install", nil)
	reqRebind.RemoteAddr = "127.0.0.1:50000"
	reqRebind.Host = "evil.example:18618"
	reqRebind.Header.Set("Origin", "http://evil.example:18618")
	recRebind := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recRebind, reqRebind)
	if recRebind.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for DNS rebinding install, got %d", recRebind.Code)
	}

	// 3c. Third-party browser extension Origin rejected with 403
	reqExt := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqExt.RemoteAddr = "127.0.0.1:50000"
	reqExt.Header.Set("Origin", "chrome-extension://malicious-ext-id")
	recExt := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recExt, reqExt)
	if recExt.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for third-party extension origin install, got %d", recExt.Code)
	}

	// 4. UAC cancelled returns friendly message + cancelled=true
	installRoamingServiceElevatedFn = func() error {
		return ErrRoamingServiceElevationCancelled
	}
	reqCancel := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqCancel.RemoteAddr = "127.0.0.1:50000"
	reqCancel.Header.Set("Origin", "http://127.0.0.1:18618")
	recCancel := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recCancel, reqCancel)
	if recCancel.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on UAC cancel, got %d", recCancel.Code)
	}
	var cancelBody map[string]any
	if err := json.Unmarshal(recCancel.Body.Bytes(), &cancelBody); err != nil {
		t.Fatalf("decode cancel body: %v", err)
	}
	if cancelBody["cancelled"] != true {
		t.Fatalf("expected cancelled=true, got %#v", cancelBody["cancelled"])
	}
	if gotErr, _ := cancelBody["error"].(string); !strings.Contains(gotErr, "取消了系统管理员授权") {
		t.Fatalf("expected friendly cancel error, got %q", gotErr)
	}

	// 5. Success install & uninstall return ok=true, status, guard, friendly message
	installRoamingServiceElevatedFn = func() error { return nil }
	reqOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqOK.RemoteAddr = "127.0.0.1:50000"
	reqOK.Header.Set("Origin", "http://127.0.0.1:18618")
	recOK := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on install ok, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var okBody map[string]any
	if err := json.Unmarshal(recOK.Body.Bytes(), &okBody); err != nil {
		t.Fatalf("decode ok body: %v", err)
	}
	if okBody["ok"] != true || okBody["status"] == nil || okBody["guard"] == nil {
		t.Fatalf("unexpected install ok payload: %#v", okBody)
	}

	uninstallRoamingServiceElevatedFn = func() error { return nil }
	reqUn := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/uninstall", nil)
	reqUn.RemoteAddr = "127.0.0.1:50000"
	reqUn.Header.Set("Origin", "http://127.0.0.1:18618")
	recUn := httptest.NewRecorder()
	wp.handleRoamingServiceUninstall(recUn, reqUn)
	if recUn.Code != http.StatusOK {
		t.Fatalf("expected 200 on uninstall ok, got %d: %s", recUn.Code, recUn.Body.String())
	}
	var unBody map[string]any
	if err := json.Unmarshal(recUn.Body.Bytes(), &unBody); err != nil {
		t.Fatalf("decode uninstall body: %v", err)
	}
	if unBody["ok"] != true || unBody["status"] == nil || unBody["guard"] == nil {
		t.Fatalf("unexpected uninstall ok payload: %#v", unBody)
	}

	// 6. Conflict 409 when operation is already in flight
	app.roamingSvcOpBusy.Store(true)
	defer app.roamingSvcOpBusy.Store(false)
	reqBusy := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming-service/install", nil)
	reqBusy.RemoteAddr = "127.0.0.1:50000"
	recBusy := httptest.NewRecorder()
	wp.handleRoamingServiceInstall(recBusy, reqBusy)
	if recBusy.Code != http.StatusConflict {
		t.Fatalf("expected 409 on busy install, got %d", recBusy.Code)
	}
}

func TestWebPanelZeroCLIRoamingServiceUIElements(t *testing.T) {
	html := panelHeadCSS + panelBodyHTML + panelScriptHTML
	mustContain := []string{
		`id="popoverTopbar"`,
		`/favicon.png?v=cairn2`,
		`id="roamingServiceActionRow"`,
		`roaming-svc-block`,
		`id="roamingSvcStatusBadge"`,
		`id="btnInstallRoamingSvc"`,
		`id="btnUninstallRoamingSvc"`,
		`防抢跑护航服务`,
		`卸载服务`,
		`/api/roaming-service/install`,
		`/api/roaming-service/uninstall`,
		`你取消了系统管理员授权，未做任何改动`,
		`程序位置有变动，点击「重新启动」即可更新服务路径`,
		`id="chkSettingsRoamingAuto"`,
		`if (state.roamingSvcBusy)`,
	}
	for _, needle := range mustContain {
		if !strings.Contains(html, needle) {
			t.Fatalf("expected webpanel HTML/JS to contain %q", needle)
		}
	}
	// Ensure legacy bulky multi-line action box, giant button copy, and duplicate roamingRepairBar are removed (ADR-008).
	mustNotContain := []string{
		`id="roamingSvcActionDesc"`,
		`id="roamingRepairBar"`,
		`id="btnRepairRoamingSvc"`,
		`开启护航服务（点一下并允许授权）`,
		`>停用并清理护航服务</button>`,
	}
	for _, needle := range mustNotContain {
		if strings.Contains(html, needle) {
			t.Fatalf("expected legacy bulky element %q to be removed", needle)
		}
	}
}

func TestStartupZeroDisturbanceAndConsistentPanelWindow(t *testing.T) {
	mainSrc, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go failed: %v", err)
	}
	src := string(mainSrc)
	if strings.Contains(src, "MaybePromptStartupRoamingInstall") {
		t.Fatalf("main.go must not invoke MaybePromptStartupRoamingInstall on startup (v1.3.4 zero-disturbance)")
	}
	if strings.Contains(src, "已驻留系统托盘，点击") {
		t.Fatalf("main.go must not emit extra tray balloon on manual double-click launch")
	}

	args := buildPanelBrowserArgs("http://127.0.0.1:18618/", `C:\Temp\panel-profile`)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--app=http://127.0.0.1:18618/") {
		t.Fatalf("expected --app flag in panel browser args, got %v", args)
	}
	if !strings.Contains(joined, "--window-size=436,580") {
		t.Fatalf("expected consistent --window-size=436,580 in panel browser args, got %v", args)
	}
	if !strings.Contains(joined, "--window-position=") {
		t.Fatalf("expected centered --window-position flag in panel browser args, got %v", args)
	}
	if !isPanelWindowTitle(AppNameCN) || isPanelWindowTitle(AppNameCN+" - Microsoft Edge") || isPanelWindowTitle(AppNameCN+" - Google Chrome") || isPanelWindowTitle("Other Window") {
		t.Fatalf("unexpected isPanelWindowTitle matching behavior")
	}
}

func TestComputeCenteredWindowPosition(t *testing.T) {
	cases := []struct {
		name                             string
		left, top, right, bottom, dpi    int
		winW, winH                       int
		wantX, wantY                     int
		wantOK                           bool
	}{
		{
			name: "1080p_100pct_bottom_taskbar",
			left: 0, top: 0, right: 1920, bottom: 1040, dpi: 96,
			winW: 436, winH: 580,
			wantX: 742, wantY: 230, wantOK: true,
		},
		{
			name: "1080p_125pct_bottom_taskbar",
			left: 0, top: 0, right: 1920, bottom: 1032, dpi: 120,
			winW: 436, winH: 580,
			// 1920*96/120=1536, 1032*96/120=826 => x=(1536-436)/2=550, y=(826-580)/2=123
			wantX: 550, wantY: 123, wantOK: true,
		},
		{
			name: "1440p_150pct_bottom_taskbar",
			left: 0, top: 0, right: 2560, bottom: 1380, dpi: 144,
			winW: 436, winH: 580,
			// 2560*96/144=1707, 1380*96/144=920 => x=(1707-436)/2=635, y=(920-580)/2=170
			wantX: 635, wantY: 170, wantOK: true,
		},
		{
			name: "4k_200pct_left_taskbar",
			left: 120, top: 0, right: 3840, bottom: 2160, dpi: 192,
			winW: 436, winH: 580,
			// leftDIP=60, rightDIP=1920 (w=1860), bottomDIP=1080 => x=60+(1860-436)/2=772, y=(1080-580)/2=250
			wantX: 772, wantY: 250, wantOK: true,
		},
		{
			name: "small_screen_clamps_to_work_origin",
			left: 40, top: 30, right: 400, bottom: 500, dpi: 96,
			winW: 436, winH: 580,
			wantX: 40, wantY: 30, wantOK: true,
		},
		{
			name: "invalid_rect",
			left: 0, top: 0, right: 0, bottom: 0, dpi: 96,
			winW: 436, winH: 580,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x, y, ok := computeCenteredWindowPosition(tc.left, tc.top, tc.right, tc.bottom, tc.dpi, tc.winW, tc.winH)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v, want %v", ok, tc.wantOK)
			}
			if ok && (x != tc.wantX || y != tc.wantY) {
				t.Fatalf("got (%d,%d), want (%d,%d)", x, y, tc.wantX, tc.wantY)
			}
		})
	}
}

func TestTrayVisualStateIncludesRoamingService(t *testing.T) {
	st := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:                BusStateConnected,
		RouterIP:                "192.168.101.1",
		RoamingServiceInstalled: true,
		RoamingServiceRunning:   true,
	})
	if !st.RoamingServiceInstalled || !st.RoamingServiceRunning {
		t.Fatalf("expected RoamingServiceInstalled/Running to propagate to TrayVisualState, got %+v", st)
	}
}
