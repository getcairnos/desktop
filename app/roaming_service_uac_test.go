package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
		"192.168.101.203:12345",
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
	app := NewAppController("192.168.101.1", 80)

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
	app := NewAppController("192.168.101.1", 80)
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
		`id="roamingServiceActionRow"`,
		`id="roamingSvcStatusDot"`,
		`id="roamingSvcStatusBadge"`,
		`id="roamingSvcActionDesc"`,
		`id="btnInstallRoamingSvc"`,
		`id="btnUninstallRoamingSvc"`,
		`开启护航服务（点一下并允许授权）`,
		`停用并清理护航服务`,
		`/api/roaming-service/install`,
		`/api/roaming-service/uninstall`,
		`你取消了系统管理员授权，未做任何改动`,
		`id="roamingRepairBar"`,
		`id="btnRepairRoamingSvc"`,
	}
	for _, needle := range mustContain {
		if !strings.Contains(html, needle) {
			t.Fatalf("expected webpanel HTML/JS to contain %q", needle)
		}
	}
}
