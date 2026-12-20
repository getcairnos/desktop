package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newMockIsolationPanel(t *testing.T, routerStatusBody string, routerStatusCode int) (*WebPanelServer, *httptest.Server) {
	t.Helper()
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(routerStatusCode)
			_, _ = w.Write([]byte(routerStatusBody))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(routerSrv.Close)

	u, err := url.Parse(routerSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	tmpDir := t.TempDir()
	app := NewAppController(u.Hostname(), port)
	app.mu.Lock()
	app.settingsPath = filepath.Join(tmpDir, "settings.json")
	app.cachePath = filepath.Join(tmpDir, "pairing.json")
	app.roaming.cachePath = filepath.Join(tmpDir, "roaming_profile.json")
	app.routerIP = u.Hostname()
	app.routerPort = port
	app.creds = &PairingCache{
		RouterIP:   u.Hostname(),
		RouterPort: port,
		McpToken:   "test-host-token",
	}
	app.mu.Unlock()
	t.Cleanup(app.Shutdown)

	wp := &WebPanelServer{app: app}
	return wp, routerSrv
}

func TestIsolationPortsAndFailClosedLaunch(t *testing.T) {
	statusJSON := `{
		"fingerprint_port_pool_enabled": true,
		"slots": [
			{
				"id": "us-main",
				"label": "美区固定-01",
				"lan_socks_port": 20001,
				"lan_socks_uri": "socks5://127.0.0.1:20001",
				"pinned_exit_ip": "198.51.100.10",
				"pin_tripped": "",
				"health_state": "healthy",
				"last_geo_country": "US",
				"last_geo_city": "Chicago",
				"expired": false
			},
			{
				"id": "us-tripped",
				"label": "美区熔断-02",
				"lan_socks_port": 20002,
				"lan_socks_uri": "socks5://127.0.0.1:20002",
				"pinned_exit_ip": "198.51.100.20",
				"pin_tripped": "exit IP changed from 198.51.100.20 to 203.0.113.5",
				"health_state": "healthy",
				"expired": false
			},
			{
				"id": "jp-down",
				"label": "日区异常-03",
				"lan_socks_port": 20003,
				"health_state": "unhealthy",
				"health_error": "dial timeout",
				"expired": false
			}
		]
	}`

	wp, _ := newMockIsolationPanel(t, statusJSON, http.StatusOK)
	defer wp.app.Shutdown()

	tmpProfiles := t.TempDir()
	origBaseFn := isolationProfilesBaseDirFn
	origBrowserFn := isolationBrowserFindFn
	origLaunchFn := isolationLaunchCmdFn
	defer func() {
		isolationProfilesBaseDirFn = origBaseFn
		isolationBrowserFindFn = origBrowserFn
		isolationLaunchCmdFn = origLaunchFn
	}()

	isolationProfilesBaseDirFn = func() string { return tmpProfiles }
	isolationBrowserFindFn = func() string { return `C:\Program Files\Mock\msedge.exe` }

	var launchedBrowser string
	var launchedArgs []string
	isolationLaunchCmdFn = func(browserPath string, args []string) (int, error) {
		launchedBrowser = browserPath
		launchedArgs = append([]string(nil), args...)
		return 43210, nil
	}

	// 1. GET /api/isolation/ports returns all 3 ports with accurate health flags.
	rec := httptest.NewRecorder()
	wp.handleIsolationPorts(rec, httptest.NewRequest(http.MethodGet, "/api/isolation/ports", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/isolation/ports status=%d body=%s", rec.Code, rec.Body.String())
	}
	var portsResp IsolationPortsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &portsResp); err != nil {
		t.Fatal(err)
	}
	if !portsResp.Enabled || len(portsResp.Ports) != 3 {
		t.Fatalf("expected enabled=true & 3 ports, got %+v", portsResp)
	}
	if !portsResp.Ports[0].Healthy || portsResp.Ports[1].Healthy || portsResp.Ports[2].Healthy {
		t.Fatalf("unexpected health flags: %+v", portsResp.Ports)
	}

	// 2. Reject invalid port range.
	rec = httptest.NewRecorder()
	wp.handleIsolationLaunch(rec, httptest.NewRequest(http.MethodPost, "/api/isolation/launch", strings.NewReader(`{"port":1080,"profile_id":"us-main"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for out-of-range port, got %d", rec.Code)
	}

	// 3. Reject path traversal in profile_id.
	rec = httptest.NewRecorder()
	wp.handleIsolationLaunch(rec, httptest.NewRequest(http.MethodPost, "/api/isolation/launch", strings.NewReader(`{"port":20001,"profile_id":"../../Windows"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal profile_id, got %d", rec.Code)
	}

	// 4. Fail-Closed: pin_tripped slot MUST be rejected with 409 and NEVER launch.
	rec = httptest.NewRecorder()
	wp.handleIsolationLaunch(rec, httptest.NewRequest(http.MethodPost, "/api/isolation/launch", strings.NewReader(`{"port":20002,"profile_id":"us-tripped"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for pin_tripped slot, got %d body=%s", rec.Code, rec.Body.String())
	}
	if launchedBrowser != "" {
		t.Fatalf("browser must NOT launch for pin_tripped slot")
	}

	// 5. Fail-Closed: unhealthy slot MUST be rejected with 409.
	rec = httptest.NewRecorder()
	wp.handleIsolationLaunch(rec, httptest.NewRequest(http.MethodPost, "/api/isolation/launch", strings.NewReader(`{"port":20003,"profile_id":"jp-down"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for unhealthy slot, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Healthy slot launches isolated browser with exact flags.
	rec = httptest.NewRecorder()
	wp.handleIsolationLaunch(rec, httptest.NewRequest(http.MethodPost, "/api/isolation/launch", strings.NewReader(`{"port":20001,"profile_id":"US_Main_01","label":"美区固定-01"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for healthy slot, got %d body=%s", rec.Code, rec.Body.String())
	}
	var launchRes IsolationLaunchResult
	if err := json.Unmarshal(rec.Body.Bytes(), &launchRes); err != nil {
		t.Fatal(err)
	}
	if !launchRes.OK || launchRes.PID != 43210 || launchRes.ProfileID != "us_main_01" {
		t.Fatalf("unexpected launch result: %+v", launchRes)
	}
	joinedArgs := strings.Join(launchedArgs, " ")
	for _, must := range []string{"--user-data-dir=", "--proxy-server=socks5://127.0.0.1:20001", "--no-first-run", "--no-default-browser-check"} {
		if !strings.Contains(joinedArgs, must) {
			t.Fatalf("expected launch arg %q in %v", must, launchedArgs)
		}
	}
}

func TestIsolationPortsGracefulWhenPoolDisabled(t *testing.T) {
	wp, _ := newMockIsolationPanel(t, `{"fingerprint_port_pool_enabled":false,"slots":[]}`, http.StatusOK)
	rec := httptest.NewRecorder()
	wp.handleIsolationPorts(rec, httptest.NewRequest(http.MethodGet, "/api/isolation/ports", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when disabled, got %d", rec.Code)
	}
	var out IsolationPortsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Enabled || len(out.Ports) != 0 {
		t.Fatalf("expected empty disabled response, got %+v", out)
	}
}
