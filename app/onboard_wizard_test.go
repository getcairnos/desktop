package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitForWizardState(t *testing.T, eng *OnboardWizardEngine, wantState string, timeout time.Duration) OnboardWizardStatus {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := eng.Status()
		if st.State == wantState {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := eng.Status()
	t.Fatalf("timed out waiting for wizard state %q, got %+v", wantState, st)
	return st
}

func makeWizardTestFirmwareEnv(t *testing.T) (flashDir, cacheDir string, interBytes, cairnBytes []byte, manifestJSON string) {
	t.Helper()
	tmp := t.TempDir()
	flashDir = filepath.Join(tmp, "flash")
	cacheDir = filepath.Join(tmp, "cache")
	interBytes = []byte("fake-cudy-intermediate-firmware-image")
	cairnBytes = []byte("fake-cairnos-tarball-payload")
	ih := sha256.Sum256(interBytes)
	ch := sha256.Sum256(cairnBytes)

	manifest := OnboardFirmwareManifest{
		SchemaVersion: 1,
		Devices: map[string]OnboardDeviceManifest{
			"cudy_tr3600_v1": {
				Status:         "ready",
				DisplayName:    "Cudy TR3600 v1",
				FlashMode:      "two_step",
				BoardNameMatch: "cudy,tr3600",
				DefaultLANIP:   "192.168.123.1",
				Intermediate: &OnboardFirmwareArtifactManifest{
					Version:  "25.12",
					Filename: "tr3600-intermediate.bin",
					URL:      "https://cos.example.com/tr3600-intermediate.bin",
					SHA256:   hex.EncodeToString(ih[:]),
				},
				CairnOS: &OnboardFirmwareArtifactManifest{
					Version:  "1.0.0",
					Filename: "cairnos-tr3600.tar.gz",
					URL:      "https://cos.example.com/cairnos-tr3600.tar.gz",
					SHA256:   hex.EncodeToString(ch[:]),
				},
			},
		},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	return flashDir, cacheDir, interBytes, cairnBytes, string(raw)
}

func makeMockCOSClient(manifestJSON string, interBytes, cairnBytes []byte) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "manifest.json"):
				return httpResp(200, manifestJSON, nil), nil
			case strings.HasSuffix(r.URL.Path, "tr3600-intermediate.bin"):
				return httpResp(200, string(interBytes), nil), nil
			case strings.HasSuffix(r.URL.Path, "cairnos-tr3600.tar.gz"):
				return httpResp(200, string(cairnBytes), nil), nil
			default:
				return httpResp(404, "not found", nil), nil
			}
		}),
	}
}

type mockWizardSSHClient struct {
	mu       sync.Mutex
	board    string
	uploaded []byte
	ranCmds  []string
}

func (m *mockWizardSSHClient) Run(_ context.Context, cmd string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ranCmds = append(m.ranCmds, cmd)
	if cmd == "cat /tmp/sysinfo/board_name" {
		return m.board + "\n", nil
	}
	return "ok\n", nil
}

func (m *mockWizardSSHClient) UploadFile(_ context.Context, localPath, _ string) error {
	raw, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.uploaded = append([]byte(nil), raw...)
	m.mu.Unlock()
	return nil
}

func (m *mockWizardSSHClient) Close() error { return nil }

func TestOnboardWizardFirstBootDetectionENCNAndMetaRefreshZeroPosts(t *testing.T) {
	cases := []struct {
		name     string
		luciHTML string
		hopHTML  string
		want     bool
	}{
		{
			name:     "english_first_boot",
			luciHTML: `<html><body><h2>Create an administrator password</h2><form></form></body></html>`,
			want:     true,
		},
		{
			name:     "chinese_first_boot",
			luciHTML: `<html><body><h2>创建管理员密码</h2><form></form></body></html>`,
			want:     true,
		},
		{
			name:     "meta_refresh_to_first_boot",
			luciHTML: `<html><head><meta http-equiv="refresh" content="0; url=/cgi-bin/luci/init"></head></html>`,
			hopHTML:  `<html><body><h3>Create an administrator password</h3></body></html>`,
			want:     true,
		},
		{
			name:     "normal_login_page",
			luciHTML: `<html><body><form><input name="salt" value="abc"><input name="luci_password"></form></body></html>`,
			want:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var postCount atomic.Int32
			td := &onboardToolDeps{
				lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodPost {
						postCount.Add(1)
					}
					if r.URL.Path == "/cgi-bin/luci/init" {
						return httpResp(200, tc.hopHTML, nil), nil
					}
					return httpResp(200, tc.luciHTML, nil), nil
				}),
			}
			got, err := detectCudyFirstBootPage(context.Background(), td, "192.168.10.1", 80)
			if err != nil {
				t.Fatalf("detectCudyFirstBootPage err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got firstBoot=%v, want %v", got, tc.want)
			}
			if postCount.Load() != 0 {
				t.Fatalf("first-boot detection must NEVER send POST, got %d", postCount.Load())
			}
		})
	}
}

func TestOnboardWizardFirstBootPausesWithoutConsumingAttempts(t *testing.T) {
	flashDir, cacheDir, interBytes, cairnBytes, manifestJSON := makeWizardTestFirmwareEnv(t)
	var loginPosts atomic.Int32

	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.10.100", Gateway: "192.168.10.1"},
				{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.50.10", Gateway: "192.168.50.1", InternetOK: true},
			}
		},
		flashBaseDir:     func() string { return flashDir },
		internalCacheDir: func() string { return cacheDir },
		cosHTTPClient:    makeMockCOSClient(manifestJSON, interBytes, cairnBytes),
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			if r.Method == http.MethodPost {
				loginPosts.Add(1)
			}
			return httpResp(200, `<html><title>TR3600</title><body>HW: TR3600 V1.0 创建管理员密码 cudy.com</body></html>`, nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: td,
	})
	eng.Start(OnboardWizardStartRequest{})
	st := waitForWizardState(t, eng, wizardStateNeedFirstBootPassword, 5*time.Second)

	if loginPosts.Load() != 0 {
		t.Fatalf("must not submit any login POST on first-boot page, got %d", loginPosts.Load())
	}
	if st.RouterURL != "http://192.168.10.1/" {
		t.Fatalf("expected router_url http://192.168.10.1/, got %q", st.RouterURL)
	}
	if st.DisconnectRisk {
		t.Fatalf("expected disconnect_risk=false when Wi-Fi backup is online")
	}
}

func TestOnboardWizardWrongPasswordSingleShotAndLogRedaction(t *testing.T) {
	ClearCachedCudyStockPassword()
	defer ClearCachedCudyStockPassword()

	flashDir, cacheDir, interBytes, cairnBytes, manifestJSON := makeWizardTestFirmwareEnv(t)
	var loginPosts atomic.Int32
	const secretPw = "SuperSecret9988"

	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.10.100", Gateway: "192.168.10.1"},
			}
		},
		flashBaseDir:     func() string { return flashDir },
		internalCacheDir: func() string { return cacheDir },
		cosHTTPClient:    makeMockCOSClient(manifestJSON, interBytes, cairnBytes),
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			if r.URL.Path == cudyLuciGetTokenPath {
				return httpResp(200, "tok123", nil), nil
			}
			if r.Method == http.MethodPost && r.URL.Path == cudyLuciLoginPath {
				loginPosts.Add(1)
				return httpResp(403, "Invalid password! ("+secretPw+")", nil), nil
			}
			return httpResp(200, `<html><title>TR3600</title><body>HW: TR3600 V1.0 cudy.com <form action="/cgi-bin/luci/"><input name="salt" value="s1"><input name="token" value="t1"><input name="luci_password"></form></body></html>`, nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: td,
	})
	eng.Start(OnboardWizardStartRequest{CudyPassword: secretPw})
	st := waitForWizardState(t, eng, wizardStateNeedCudyPassword, 5*time.Second)

	if loginPosts.Load() != 1 {
		t.Fatalf("expected strictly 1 login POST attempt (single-shot anti-lockout), got %d", loginPosts.Load())
	}
	// Verify zero plaintext password leakage in logs, message, or error_detail
	joined := st.Message + "\n" + st.ErrorDetail + "\n" + strings.Join(st.Logs, "\n")
	if strings.Contains(joined, secretPw) {
		t.Fatalf("plaintext password leaked into wizard status/logs: %s", joined)
	}
	if _, ok := GetCachedCudyStockPassword(); ok {
		t.Fatalf("expected cached password to be cleared after auth_required")
	}
}

func TestOnboardWizardBreakpointResumeFromOpenWrtCleanToAutoPairDone(t *testing.T) {
	flashDir, cacheDir, interBytes, cairnBytes, manifestJSON := makeWizardTestFirmwareEnv(t)
	sshMock := &mockWizardSSHClient{board: "cudy,tr3600-v1"}
	var setupPolls atomic.Int32
	var pairedCreds PairingCache

	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.1.50", Gateway: "192.168.1.1"},
			}
		},
		refreshDHCP:      func(_ context.Context, names []string) []string { return names },
		flashBaseDir:     func() string { return flashDir },
		internalCacheDir: func() string { return cacheDir },
		cosHTTPClient:    makeMockCOSClient(manifestJSON, interBytes, cairnBytes),
		dialSSH: func(_ context.Context, host string, _ int, _ string, _ string) (onboardSSHClient, error) {
			if host != "192.168.1.1" {
				t.Errorf("expected SSH dial to 192.168.1.1, got %s", host)
			}
			return sshMock, nil
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := r.URL.Hostname()
			switch host {
			case "192.168.1.1":
				if r.URL.Path == "/api/session" {
					return httpResp(404, "", nil), nil
				}
				return httpResp(200, `<html><body>Powered by LuCI OpenWrt 25.12 TR3600</body></html>`, nil), nil
			case "192.168.123.1":
				if r.URL.Path == "/api/session" {
					// First 2 probes: needs_onboarding=true; 3rd probe: user finished setup -> false!
					n := setupPolls.Add(1)
					if n <= 2 {
						return httpResp(200, `{"ok":true,"version":"1.0.0","device_model":"Cudy TR3600 v1","needs_onboarding":true}`, nil), nil
					}
					return httpResp(200, `{"ok":true,"version":"1.0.0","device_model":"Cudy TR3600 v1","needs_onboarding":false}`, nil), nil
				}
				return httpResp(404, "", nil), nil
			default:
				return httpResp(404, "", nil), nil
			}
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps:       td,
		cairnPollEvery: 15 * time.Millisecond,
		cairnTimeout:   2 * time.Second,
		setupPollEvery: 15 * time.Millisecond,
		setupTimeout:   2 * time.Second,
		tryAutoPair: func(_ context.Context, gw string, port int, _ string) (PairingCache, bool, error) {
			return PairingCache{
				RouterIP:   gw,
				RouterPort: port,
				McpToken:   "tok-silent-auto-pair-1234",
			}, false, nil
		},
		onPaired: func(creds PairingCache) {
			pairedCreds = creds
		},
	})

	eng.Start(OnboardWizardStartRequest{})
	st := waitForWizardState(t, eng, wizardStateDone, 5*time.Second)

	if st.ProgressPct != 100 || st.Step != 6 {
		t.Fatalf("expected step 6 / 100%%, got %+v", st)
	}
	if !bytes.Equal(sshMock.uploaded, cairnBytes) {
		t.Fatalf("expected cairnos tarball uploaded via pure-Go SSH")
	}
	if pairedCreds.RouterIP != "192.168.123.1" || pairedCreds.McpToken == "" {
		t.Fatalf("expected onPaired called with 192.168.123.1 creds, got %+v", pairedCreds)
	}
}

func TestOnboardWizardBreakpointResumeFromCairnOSDirectly(t *testing.T) {
	var cosCalled atomic.Int32
	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.123.88", Gateway: "192.168.123.1"},
			}
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				cosCalled.Add(1)
				return httpResp(500, "should not be called", nil), nil
			}),
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "192.168.123.1" && r.URL.Path == "/api/session" {
				return httpResp(200, `{"ok":true,"version":"1.0.0","device_model":"Cudy TR3600 v1","needs_onboarding":false}`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: td,
		tryAutoPair: func(_ context.Context, gw string, port int, _ string) (PairingCache, bool, error) {
			return PairingCache{RouterIP: gw, RouterPort: port, McpToken: "tok-direct-pair"}, false, nil
		},
	})

	eng.Start(OnboardWizardStartRequest{})
	st := waitForWizardState(t, eng, wizardStateDone, 3*time.Second)

	if cosCalled.Load() != 0 {
		t.Fatalf("expected firmware download to be skipped when already in cairnos_ready, got %d COS calls", cosCalled.Load())
	}
	if st.DetectedStage != "cairnos_ready" {
		t.Fatalf("expected detected_stage=cairnos_ready, got %q", st.DetectedStage)
	}
}

func TestOnboardWizardConcurrencyMutexAndCancel(t *testing.T) {
	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var inspectCalls atomic.Int32

	td := &onboardToolDeps{
		collectNICs: func(ctx context.Context) []OnboardNICInfo {
			if inspectCalls.Add(1) == 1 {
				close(startedCh)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-releaseCh:
				return nil
			}
		},
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: td,
	})

	st1 := eng.Start(OnboardWizardStartRequest{CudyPassword: "TempPassword123"})
	if st1.State != wizardStateRunning {
		t.Fatalf("expected first Start to enter running, got %+v", st1)
	}
	<-startedCh

	// Second concurrent Start must NOT spawn a duplicate pipeline
	st2 := eng.Start(OnboardWizardStartRequest{})
	if st2.State != wizardStateRunning {
		t.Fatalf("expected concurrent Start to return running state, got %+v", st2)
	}
	if inspectCalls.Load() != 1 {
		t.Fatalf("expected concurrency mutex to prevent duplicate run, inspectCalls=%d", inspectCalls.Load())
	}

	// Cancel must stop context, wipe memory password, and return idle
	stCancel := eng.Cancel()
	close(releaseCh)
	if stCancel.State != wizardStateIdle {
		t.Fatalf("expected Cancel to reset to idle, got %+v", stCancel)
	}
	eng.mu.Lock()
	leftoverPw := eng.memPassword
	eng.mu.Unlock()
	if leftoverPw != "" {
		t.Fatalf("expected transient memory password to be wiped on Cancel")
	}
}

func TestOnboardWizardRefusesProduction1921681011(t *testing.T) {
	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.20", Gateway: "192.168.101.1", InternetOK: true},
			}
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "192.168.101.1" {
				t.Errorf("SAFETY VIOLATION: wizard must NEVER probe production router 192.168.101.1")
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: td,
	})
	eng.Start(OnboardWizardStartRequest{CudyPassword: "ErrorPathSecret99"})
	st := waitForWizardState(t, eng, wizardStateError, 3*time.Second)
	if st.GatewayIP == "192.168.101.1" {
		t.Fatalf("wizard must never target 192.168.101.1")
	}
	eng.mu.Lock()
	pwAfterErr := eng.memPassword
	eng.mu.Unlock()
	if pwAfterErr != "" {
		t.Fatalf("expected memPassword wiped after error exit, got %q", pwAfterErr)
	}
}

func TestOnboardWizardHTTPHandlersAndSameOriginGuard(t *testing.T) {
	wp := &WebPanelServer{}
	wp.wizard = newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps: &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo { return nil },
			lanTransport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return httpResp(404, "", nil), nil
			}),
		},
	})

	// 1. Cross-origin POST must be rejected with 403
	reqEvil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/wizard/start", strings.NewReader(`{}`))
	reqEvil.RemoteAddr = "127.0.0.1:50001"
	reqEvil.Host = "127.0.0.1:18618"
	reqEvil.Header.Set("Origin", "https://evil.example.com")
	reqEvil.Header.Set("Content-Type", "application/json")
	recEvil := httptest.NewRecorder()
	wp.handleOnboardWizardStart(recEvil, reqEvil)
	if recEvil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin wizard start, got %d", recEvil.Code)
	}

	// 2. Short password must be rejected with 400
	reqShort := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/wizard/start", strings.NewReader(`{"cudy_password":"123"}`))
	reqShort.RemoteAddr = "127.0.0.1:50001"
	reqShort.Host = "127.0.0.1:18618"
	reqShort.Header.Set("Origin", "http://127.0.0.1:18618")
	reqShort.Header.Set("Content-Type", "application/json")
	recShort := httptest.NewRecorder()
	wp.handleOnboardWizardStart(recShort, reqShort)
	if recShort.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for <8 char cudy_password, got %d", recShort.Code)
	}

	// 3. Valid GET status returns 200 JSON
	reqSt := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/wizard/status", nil)
	reqSt.RemoteAddr = "127.0.0.1:50001"
	reqSt.Host = "127.0.0.1:18618"
	recSt := httptest.NewRecorder()
	wp.handleOnboardWizardStatus(recSt, reqSt)
	if recSt.Code != http.StatusOK {
		t.Fatalf("expected 200 for wizard status, got %d: %s", recSt.Code, recSt.Body.String())
	}
	var st OnboardWizardStatus
	if err := json.Unmarshal(recSt.Body.Bytes(), &st); err != nil || !st.OK || st.State != wizardStateIdle {
		t.Fatalf("unexpected wizard status payload: %s", recSt.Body.String())
	}

	// 4. Valid POST cancel returns 200 idle
	reqCan := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/wizard/cancel", strings.NewReader(`{}`))
	reqCan.RemoteAddr = "127.0.0.1:50001"
	reqCan.Host = "127.0.0.1:18618"
	reqCan.Header.Set("Origin", "http://127.0.0.1:18618")
	reqCan.Header.Set("Content-Type", "application/json")
	recCan := httptest.NewRecorder()
	wp.handleOnboardWizardCancel(recCan, reqCan)
	if recCan.Code != http.StatusOK {
		t.Fatalf("expected 200 for wizard cancel, got %d", recCan.Code)
	}
}

func TestOnboardWizardFrontendMarkupContracts(t *testing.T) {
	for _, want := range []string{
		`一键全自动装机`,
		`免装外部 AI 工具`,
		`id="btnWizardPrimary"`,
		`id="wizardFirstBootPanel"`,
		`id="wizardCudyPwPanel"`,
		`id="wizardRouterSetupPanel"`,
		`id="wizardInlineSetupForm"`,
		`id="btnWizardSetupRouterPw"`,
		`id="btnWizardResumeRouterSetup"`,
		`id="wizardLogDetails"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Fatalf("panelBodyHTML missing %q", want)
		}
	}
	for _, want := range []string{
		"/api/onboard/wizard/start",
		"/api/onboard/wizard/setup-router",
		"/api/onboard/wizard/status",
		"/api/onboard/wizard/cancel",
		"renderOnboardWizard",
		"need_first_boot_password",
		"need_cudy_password",
		"need_router_setup",
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Fatalf("panelScriptHTML missing %q", want)
		}
	}
}

func TestWizardZeroInterruptAutoPasscodeAndSubnetSwitch(t *testing.T) {
	tmp := t.TempDir()
	passStorePath := filepath.Join(tmp, "router_passcode.dat")
	needsOnboard := true
	var gotSetupPass string
	var gotConfirmPass string
	var pairedCreds PairingCache

	td := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{{Name: "以太网", Type: "ethernet", Status: "up", IPv4: "192.168.1.100", Gateway: "192.168.1.1"}}
		},
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "192.168.1.1" && r.URL.Path == "/api/session" {
				return httpResp(200, `{"ok":true,"authenticated":false,"needs_onboarding":true,"version":"1.9.0"}`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}

	eng := newOnboardWizardEngineWithDeps(onboardWizardDeps{
		toolDeps:            td,
		passcodeStorePathFn: func() string { return passStorePath },
		setupRouterPassword: func(_ context.Context, _ string, _ int, password string) ([]*http.Cookie, error) {
			gotSetupPass = password
			return []*http.Cookie{{Name: "cairn_sid", Value: "sid-auto-1"}}, nil
		},
		tryAutoPair: func(_ context.Context, gw string, port int, _ string) (PairingCache, bool, error) {
			return PairingCache{RouterIP: gw, RouterPort: port, McpToken: "tok-auto-1"}, false, nil
		},
		switchDefaultLANSubnet: func(_ context.Context, oldIP string, _ int, cookies []*http.Cookie, _ string, confirmPasscode string) (string, bool, string) {
			gotConfirmPass = confirmPasscode
			if len(cookies) == 0 || cookies[0].Name != "cairn_sid" {
				return oldIP, false, "missing session cookie"
			}
			return "192.168.123.1", true, "已自动将新装路由器网段从 192.168.1.1 切换至 192.168.123.1/24（避免与光猫冲突）"
		},
		onPaired: func(creds PairingCache) { pairedCreds = creds },
	})

	_ = needsOnboard
	eng.Start(OnboardWizardStartRequest{AcceptCompliance: true, AutoSetupRouter: true})

	deadline := time.Now().Add(3 * time.Second)
	var final OnboardWizardStatus
	for time.Now().Before(deadline) {
		final = eng.Status()
		if final.State == wizardStateDone || final.State == wizardStateError || final.State == wizardStateNeedRouterSetup {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.State != wizardStateDone {
		t.Fatalf("expected zero-interrupt done state, got %+v", final)
	}
	if !strings.HasPrefix(gotSetupPass, "Cairn-") || len(gotSetupPass) != 15 {
		t.Fatalf("expected auto-generated Cairn-XXXX-XXXX passcode, got %q", gotSetupPass)
	}
	if gotConfirmPass != gotSetupPass {
		t.Fatalf("expected switchDefaultLANSubnet to receive confirmPasscode=%q, got %q", gotSetupPass, gotConfirmPass)
	}
	if pairedCreds.RouterIP != "192.168.123.1" || final.GatewayIP != "192.168.123.1" {
		t.Fatalf("expected router_ip updated to 192.168.123.1, got paired=%q final=%q", pairedCreds.RouterIP, final.GatewayIP)
	}
	if !final.PasscodeSaved || final.PasscodeSavedPath != passStorePath {
		t.Fatalf("expected PasscodeSaved=true with path %q, got %+v", passStorePath, final)
	}
	// Verify saved file content & updated gateway IP
	rec, err := ReadRouterPasscodeAt(passStorePath)
	if err != nil || rec.Passcode != gotSetupPass || rec.GatewayIP != "192.168.123.1" {
		t.Fatalf("unexpected saved router_passcode.dat: %+v err=%v", rec, err)
	}
	// Verify passcode NEVER leaks into wizard logs or messages
	joinedLogs := strings.Join(final.Logs, "\n") + "\n" + final.Message + "\n" + final.ErrorDetail
	if strings.Contains(joinedLogs, gotSetupPass) {
		t.Fatalf("security violation: auto-generated passcode leaked into wizard status/logs!")
	}
}

func TestDefaultWizardSwitchDefaultLANSubnet_SuccessAndNon200NeverSwallowed(t *testing.T) {
	const secretPass = "Cairn-Ab34-Xy89"

	t.Run("success passes confirm_passcode, X-Cairn-Confirm, cookies and targeted renew", func(t *testing.T) {
		var gotConfirmHeader, gotConfirmBody, gotCookie string
		var renewedAdapters []string
		var confirmCalls int

		td := &onboardToolDeps{
			collectNICs: func(_ context.Context) []OnboardNICInfo {
				return []OnboardNICInfo{
					{Name: "以太网-直连", Type: "ethernet", Status: "up", IPv4: "192.168.1.50", Gateway: "192.168.1.1"},
					{Name: "以太网-其他", Type: "ethernet", Status: "up", IPv4: "10.0.0.5", Gateway: "10.0.0.1"},
					{Name: "Wi-Fi", Type: "wifi", Status: "up", IPv4: "192.168.50.10", Gateway: "192.168.50.1"},
				}
			},
			refreshDHCP: func(_ context.Context, names []string) []string {
				renewedAdapters = append(renewedAdapters, names...)
				return names
			},
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Host == "192.168.1.1" && r.URL.Path == "/api/network/safe-apply":
					gotConfirmHeader = r.Header.Get("X-Cairn-Confirm")
					if c, err := r.Cookie("cairn_sid"); err == nil {
						gotCookie = c.Value
					}
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					gotConfirmBody, _ = body["confirm_passcode"].(string)
					return httpResp(200, `{"ok":true,"id":"chg-1","confirm_token":"tok-confirm-1"}`, nil), nil
				case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/safe-confirm":
					confirmCalls++
					if confirmCalls < 2 {
						return httpResp(503, `reloading`, nil), nil
					}
					return httpResp(200, `{"ok":true}`, nil), nil
				case r.URL.Host == "192.168.123.1" && r.URL.Path == "/api/network/lan-transition/finish":
					return httpResp(200, `{"ok":true}`, nil), nil
				}
				return httpResp(404, "not found", nil), nil
			}),
		}

		newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
			context.Background(),
			td,
			"192.168.1.1",
			80,
			[]*http.Cookie{{Name: "cairn_sid", Value: "sid-xyz"}},
			"mcp-tok",
			secretPass,
			10*time.Millisecond,
			10*time.Millisecond,
			5,
		)
		if !switched || newIP != "192.168.123.1" {
			t.Fatalf("expected switch to 192.168.123.1, got ip=%q switched=%v note=%q", newIP, switched, note)
		}
		if gotConfirmHeader != secretPass || gotConfirmBody != secretPass || gotCookie != "sid-xyz" {
			t.Fatalf("missing auth fields: header=%q body=%q cookie=%q", gotConfirmHeader, gotConfirmBody, gotCookie)
		}
		if len(renewedAdapters) != 1 || renewedAdapters[0] != "以太网-直连" {
			t.Fatalf("expected targeted renew ONLY for direct router ethernet adapter, got %v", renewedAdapters)
		}
		if strings.Contains(note, secretPass) {
			t.Fatalf("passcode leaked into note: %q", note)
		}
	})

	t.Run("non-200 safe-apply is NEVER silently swallowed and redacts passcode", func(t *testing.T) {
		td := &onboardToolDeps{
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return httpResp(403, `{"ok":false,"error":"invalid confirm_passcode `+secretPass+`"}`, nil), nil
			}),
		}
		newIP, switched, note := defaultWizardSwitchDefaultLANSubnetWithTimings(
			context.Background(),
			td,
			"192.168.1.1",
			80,
			nil,
			"mcp-tok",
			secretPass,
			10*time.Millisecond,
			10*time.Millisecond,
			3,
		)
		if switched || newIP != "192.168.1.1" {
			t.Fatalf("expected switched=false on 403, got ip=%q switched=%v", newIP, switched)
		}
		if strings.TrimSpace(note) == "" || !strings.Contains(note, "HTTP 403") {
			t.Fatalf("expected explicit non-empty HTTP 403 diagnostic note (never silently swallowed), got %q", note)
		}
		if strings.Contains(note, secretPass) {
			t.Fatalf("passcode must be redacted from error note: %q", note)
		}
	})
}
