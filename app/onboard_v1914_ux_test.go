package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestOnboardEnvAuditIgnoresStandaloneNoProxy(t *testing.T) {
	repOnlyNoProxy := RunLocalAIEnvAudit(context.Background(), localAIEnvAuditDeps{
		readUserEnvProxy: func() map[string]string {
			return map[string]string{
				"NO_PROXY": "localhost,127.0.0.1,192.168.0.0/16",
				"no_proxy": "localhost,127.0.0.1",
			}
		},
		readProcessEnv: func(k string) string {
			if strings.EqualFold(k, "NO_PROXY") {
				return "localhost,127.0.0.1"
			}
			return ""
		},
		readSystemProxyRaw: func() SystemProxyBackup { return SystemProxyBackup{} },
		collectConflicts:   func() LocalOSConflictSnapshot { return LocalOSConflictSnapshot{} },
		fetchExitProfile: func(context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{
				OK:     true,
				Paired: true,
				Profile: &ExitProfile{
					Ready:       true,
					Online:      true,
					CountryCode: "US",
				},
			}
		},
	})
	if !repOnlyNoProxy.Clean || repOnlyNoProxy.IssueCount != 0 {
		t.Fatalf("standalone NO_PROXY must NOT trigger warning, got %+v", repOnlyNoProxy)
	}
	if len(repOnlyNoProxy.Items) == 0 || repOnlyNoProxy.Items[0].Status != "ok" {
		t.Fatalf("expected env_proxy status ok when only NO_PROXY is set, got %+v", repOnlyNoProxy.Items)
	}

	repWithHTTP := RunLocalAIEnvAudit(context.Background(), localAIEnvAuditDeps{
		readUserEnvProxy: func() map[string]string {
			return map[string]string{
				"NO_PROXY":   "localhost",
				"HTTP_PROXY": "http://127.0.0.1:7890",
			}
		},
		readProcessEnv:     func(string) string { return "" },
		readSystemProxyRaw: func() SystemProxyBackup { return SystemProxyBackup{} },
		collectConflicts:   func() LocalOSConflictSnapshot { return LocalOSConflictSnapshot{} },
		fetchExitProfile: func(context.Context) ExitProfileFetchResult {
			return ExitProfileFetchResult{OK: true, Paired: true, Profile: &ExitProfile{Ready: true, Online: true}}
		},
	})
	if repWithHTTP.Clean || repWithHTTP.IssueCount != 1 {
		t.Fatalf("HTTP_PROXY must still trigger warning, got %+v", repWithHTTP)
	}
}

func TestOnboardDirectRouterVerdictSupports192168123(t *testing.T) {
	verdict := evaluateDirectRouterVerdict([]OnboardNICInfo{
		{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.123.108", Gateway: "192.168.123.1"},
	})
	if !verdict.DirectConnected || verdict.TargetGateway != "192.168.123.1" || verdict.DetectedStageHint != "cairnos_ready" {
		t.Fatalf("expected 192.168.123.1 cairnos_ready verdict, got %+v", verdict)
	}

	found123 := false
	for _, ip := range defaultOfflineProbeTargets {
		if ip == "192.168.123.1" {
			found123 = true
			break
		}
	}
	if !found123 {
		t.Fatalf("expected 192.168.123.1 in defaultOfflineProbeTargets, got %v", defaultOfflineProbeTargets)
	}
}

func TestOnboardPostSetupCheckPrefersBearerExitProfile(t *testing.T) {
	tmp := t.TempDir()
	pairPath := filepath.Join(tmp, "pairing.json")
	const tok = "tok-post-setup-bearer-123456"
	if err := SavePairingCacheAt(pairPath, PairingCache{
		RouterIP:   "192.168.123.1",
		RouterPort: 80,
		McpToken:   tok,
	}); err != nil {
		t.Fatalf("save pairing cache: %v", err)
	}

	var gotExtAuth string
	deps := &onboardToolDeps{
		pairingPath: func() string { return pairPath },
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/session":
				return httpResp(200, `{"ok":true,"version":"1.0.0","device_model":"Cudy TR3600 v1","needs_onboarding":false}`, nil), nil
			case "/api/ext/exit-profile":
				gotExtAuth = r.Header.Get("Authorization")
				return httpResp(200, `{"ok":true,"exit_profile":{"ready":true,"online":true,"country_code":"US","city":"Los Angeles"}}`, nil), nil
			case "/api/health/summary":
				return httpResp(401, `{"error":"cookie required"}`, nil), nil
			default:
				return httpResp(404, "", nil), nil
			}
		}),
	}
	res := deps.runPostSetupCheck(context.Background(), "", 0)
	if !res.OK || !res.SessionReachable || !res.NetworkOK || res.HealthHTTPStatus != 200 {
		t.Fatalf("expected post_setup_check OK via /api/ext/exit-profile without 401, got %+v", res)
	}
	if gotExtAuth != "Bearer "+tok {
		t.Fatalf("expected Bearer auth header on /api/ext/exit-profile, got %q", gotExtAuth)
	}
}

func TestOnboardInstallTarballPureGoSSHLoopback(t *testing.T) {
	// Spin up an in-process pure-Go SSH server accepting empty password (like OpenWrt Dropbear)
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(privKey)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	srvCfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == "root" && len(pass) == 0 {
				return &ssh.Permissions{}, nil
			}
			return nil, io.EOF
		},
	}
	srvCfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	var uploadedBytes []byte
	var ranInstall bool

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, chans, reqs, err := ssh.NewServerConn(c, srvCfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						_ = newChan.Reject(ssh.UnknownChannelType, "unknown")
						continue
					}
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, in <-chan *ssh.Request) {
						defer channel.Close()
						for req := range in {
							if req.Type != "exec" {
								if req.WantReply {
									_ = req.Reply(false, nil)
								}
								continue
							}
							if len(req.Payload) < 4 {
								_ = req.Reply(false, nil)
								return
							}
							cmdLen := int(req.Payload[0])<<24 | int(req.Payload[1])<<16 | int(req.Payload[2])<<8 | int(req.Payload[3])
							cmd := string(req.Payload[4 : 4+cmdLen])
							_ = req.Reply(true, nil)
							switch {
							case cmd == "cat /tmp/sysinfo/board_name":
								_, _ = channel.Write([]byte("cudy,tr3600-v1\n"))
							case cmd == "cat > /tmp/cairn-install.tar.gz":
								data, _ := io.ReadAll(channel)
								uploadedBytes = append([]byte(nil), data...)
							case strings.Contains(cmd, "sh install.sh"):
								ranInstall = true
								_, _ = channel.Write([]byte("cairn installed ok\n"))
							}
							_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
							return
						}
					}(ch, chReqs)
				}
			}(conn)
		}
	}()

	tmp := t.TempDir()
	tarPath := filepath.Join(tmp, "cairnos-tr3600.tar.gz")
	payload := []byte("fake-tarball-payload-for-pure-go-ssh")
	if err := os.WriteFile(tarPath, payload, 0o600); err != nil {
		t.Fatalf("write tarball: %v", err)
	}

	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	var sshPort int
	_, _ = json.Marshal(portStr)
	for _, ch := range portStr {
		sshPort = sshPort*10 + int(ch-'0')
	}

	deps := &onboardToolDeps{
		flashBaseDir: func() string { return tmp },
		dialSSH: func(ctx context.Context, _ string, _ int, user, password string) (onboardSSHClient, error) {
			return dialOpenWrtSSH(ctx, "127.0.0.1", sshPort, user, password)
		},
	}

	res := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, tarPath, "cudy,tr3600")
	if !res.OK || res.WatchStatus != "tarball_installed" || res.BoardName != "cudy,tr3600-v1" {
		t.Fatalf("pure-Go SSH install_tarball failed: %+v", res)
	}
	if !bytes.Equal(uploadedBytes, payload) {
		t.Fatalf("uploaded tarball mismatch: got %q, want %q", string(uploadedBytes), string(payload))
	}
	if !ranInstall {
		t.Fatalf("expected remote sh install.sh to be executed")
	}
}

func TestCudyPasswordCacheAndWebHandler(t *testing.T) {
	ClearCachedCudyStockPassword()
	defer ClearCachedCudyStockPassword()

	if !looksLikeRedactedPassword("********") || !looksLikeRedactedPassword("[REDACTED]") {
		t.Fatalf("expected redacted password placeholders to be detected")
	}
	if looksLikeRedactedPassword("87654321") {
		t.Fatalf("real 8-digit password must not be treated as redacted")
	}

	wp := &WebPanelServer{}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/cudy-flash", strings.NewReader(`{"action":"cache_only","password":"87654321"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1:18618"
	req.Header.Set("Origin", "http://127.0.0.1:18618")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	wp.handleOnboardCudyFlash(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /api/onboard/cudy-flash cache_only, got %d: %s", rec.Code, rec.Body.String())
	}
	got, ok := GetCachedCudyStockPassword()
	if !ok || got != "87654321" {
		t.Fatalf("expected cached password 87654321, got ok=%v pw=%q", ok, got)
	}

	// P1-2: unknown action must return 400 Bad Request and never fall through to flash_now
	reqBadAct := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/cudy-flash", strings.NewReader(`{"action":"invalid_action","password":"87654321"}`))
	reqBadAct.RemoteAddr = "127.0.0.1:54321"
	reqBadAct.Host = "127.0.0.1:18618"
	reqBadAct.Header.Set("Origin", "http://127.0.0.1:18618")
	reqBadAct.Header.Set("Content-Type", "application/json")
	recBadAct := httptest.NewRecorder()
	wp.handleOnboardCudyFlash(recBadAct, reqBadAct)
	if recBadAct.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown action, got %d: %s", recBadAct.Code, recBadAct.Body.String())
	}

	// P1-1: redacted placeholder without cache must be intercepted with auth_required (never sent to router)
	ClearCachedCudyStockPassword()
	resRedacted := (&onboardToolDeps{}).runFlashCudyStock(context.Background(), "192.168.10.1", 80, "cudy_tr3600_v1", "", "********", "")
	if resRedacted.OK || !resRedacted.AuthRequired || resRedacted.Status != "auth_required" {
		t.Fatalf("expected redacted placeholder without cache to return auth_required, got %+v", resRedacted)
	}
}

func TestOnboardProgressAndWebUIFixes(t *testing.T) {
	// #30: 安全舱菜单路径修正为「护航 → AI 安全舱」
	prog := ComputeOnboardProgress(OnboardProgressInput{
		WorkBuddyReady:   true,
		Paired:           true,
		PublicInternetOK: true,
		ExitProfileReady: true,
		VaultCount:       0,
	})
	if len(prog.Stages) < 4 || !strings.Contains(prog.Stages[3].Summary, "护航 → AI 安全舱") {
		t.Fatalf("expected stage 4 summary to reference 护航 → AI 安全舱, got %+v", prog.Stages)
	}

	// #33: 彻底移除未定义的 renderLocalStatusMatrix 调用
	if strings.Contains(panelScriptHTML, "renderLocalStatusMatrix") {
		t.Fatalf("webpanel_script_core.go must not reference undefined renderLocalStatusMatrix")
	}

	// #32: 顶部状态绿点与胶囊人话化
	if !strings.Contains(panelScriptHTML, "humanizeLANMismatchReason") {
		t.Fatalf("webpanel_script_core.go must humanize LAN mismatch reasons")
	}

	// #31-A: 未配置护航隐藏熔断黄条 & 非未配置态允许换行不截断
	if !strings.Contains(panelScriptHTML, "isRoamingUnconfiguredState") {
		t.Fatalf("webpanel_script_core.go must hide roaming guard alert when mode is not_configured")
	}
	if !strings.Contains(panelHeadCSS, "#roamingGuardAlert .repair-bar-text") {
		t.Fatalf("webpanel_css.go must allow #roamingGuardAlert .repair-bar-text wrapping")
	}

	// #14: 未配对首屏单英雄置顶
	idxOnboard := strings.Index(panelBodyHTML, `id="onboardQuickStartCard"`)
	idxRouter := strings.Index(panelBodyHTML, `id="popoverRouterCard"`)
	if idxOnboard < 0 || idxRouter < 0 || idxOnboard >= idxRouter {
		t.Fatalf("expected onboardQuickStartCard to appear before popoverRouterCard, got %d vs %d", idxOnboard, idxRouter)
	}
}

func TestVaultLocaleArgsAndDualNICWarning(t *testing.T) {
	// #34: Chrome args + Local State app_locale + LANG/LC_ALL env
	args := BuildVaultChromeArgsWithLocale(`C:\Vaults\us`, "en-US,en")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--lang=en-US") || !strings.Contains(joined, "--accept-lang=en-US,en") {
		t.Fatalf("expected --lang and --accept-lang in vault Chrome args, got %v", args)
	}
	env := BuildVaultLaunchEnvWithLocale("windows", "America/Los_Angeles", "en-US,en")
	envStr := strings.Join(env, ";")
	if !strings.Contains(envStr, "LANG=en_US.UTF-8") || !strings.Contains(envStr, "LC_ALL=en_US.UTF-8") {
		t.Fatalf("expected LANG/LC_ALL en_US.UTF-8 in vault launch env, got %v", env)
	}

	tmp := t.TempDir()
	if err := HardenVaultChromeProfile(tmp, "US Vault", "#1e293b", &ExitProfile{
		CountryCode:    "US",
		AcceptLanguage: "en-US,en",
	}); err != nil {
		t.Fatalf("HardenVaultChromeProfile: %v", err)
	}
	lsRaw, err := os.ReadFile(filepath.Join(tmp, "Local State"))
	if err != nil {
		t.Fatalf("read Local State: %v", err)
	}
	if !strings.Contains(string(lsRaw), `"app_locale": "en-US"`) {
		t.Fatalf("expected intl.app_locale=en-US in Local State, got %s", string(lsRaw))
	}

	// Dual-NIC gateway mismatch warning
	app := &AppController{
		routerIP: "192.168.123.1",
		creds:    &PairingCache{RouterIP: "192.168.123.1", McpToken: "tok-123"},
	}
	vm := NewVaultManager(app)
	vm.lookupDefaultGatewayFn = func() string { return "192.168.101.1" }
	warn := vm.DetectDualNICGatewayMismatch()
	if !strings.Contains(warn, "192.168.101.1") || !strings.Contains(warn, "192.168.123.1") {
		t.Fatalf("expected dual-NIC warning mentioning both gateways, got %q", warn)
	}
	vm.lookupDefaultGatewayFn = func() string { return "192.168.123.1" }
	if w := vm.DetectDualNICGatewayMismatch(); w != "" {
		t.Fatalf("expected no dual-NIC warning when default gateway matches paired router, got %q", w)
	}
}

type mockInstallSSHClient struct {
	boardName  string
	installOut string
	installErr error
}

func (m *mockInstallSSHClient) Run(_ context.Context, cmd string) (string, error) {
	if strings.Contains(cmd, "board_name") {
		return m.boardName + "\n", nil
	}
	return m.installOut, m.installErr
}

func (m *mockInstallSSHClient) UploadFile(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockInstallSSHClient) Close() error {
	return nil
}

func TestPureGoSSHInstallTarball_ExpectedSubnetSwitchDisconnect(t *testing.T) {
	tmp := t.TempDir()
	tarPath := filepath.Join(tmp, "cairnos-tr3600.tar.gz")
	if err := os.WriteFile(tarPath, []byte("tarball"), 0o600); err != nil {
		t.Fatalf("write tarball: %v", err)
	}

	// Case 1: install.sh reaches [2/6] / ADR-068 / 192.168.123.1 and drops SSH with *ssh.ExitMissingError -> expected success
	depsOK := &onboardToolDeps{
		flashBaseDir: func() string { return tmp },
		dialSSH: func(_ context.Context, _ string, _ int, _, _ string) (onboardSSHClient, error) {
			return &mockInstallSSHClient{
				boardName:  "cudy,tr3600-v1",
				installOut: "[1/6] 校验依赖...\n[2/6] 配置默认局域网网段 192.168.123.1 (ADR-068) 并重启网络...\n",
				installErr: &ssh.ExitMissingError{},
			}, nil
		},
	}
	res := depsOK.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, tarPath, "cudy,tr3600")
	if !res.OK || res.WatchStatus != "tarball_installed" {
		t.Fatalf("expected subnet-switch *ssh.ExitMissingError to be treated as success, got %+v", res)
	}

	// Case 2: EOF / connection reset after [3/6] -> expected success
	if !isExpectedSubnetSwitchSSHDisconnect(io.EOF, "[3/6] restarting network for 192.168.123.1") {
		t.Fatalf("expected io.EOF at [3/6] to be recognized as expected disconnect")
	}
	if !isExpectedSubnetSwitchSSHDisconnect(errors.New("read tcp 192.168.1.100:51234->192.168.1.1:22: wsarecv: An existing connection was forcibly closed"), "ADR-068 subnet switch") {
		t.Fatalf("expected Windows wsarecv reset at ADR-068 to be recognized as expected disconnect")
	}

	// Case 3: *ssh.ExitMissingError BEFORE [2/6] (early failure) -> MUST fail
	depsEarly := &onboardToolDeps{
		flashBaseDir: func() string { return tmp },
		dialSSH: func(_ context.Context, _ string, _ int, _, _ string) (onboardSSHClient, error) {
			return &mockInstallSSHClient{
				boardName:  "cudy,tr3600-v1",
				installOut: "tar: invalid gzip magic\n",
				installErr: &ssh.ExitMissingError{},
			}, nil
		},
	}
	resEarly := depsEarly.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, tarPath, "cudy,tr3600")
	if resEarly.OK || resEarly.WatchStatus != "error" {
		t.Fatalf("early ExitMissingError without subnet-switch markers must fail, got %+v", resEarly)
	}

	// Case 4: context timeout / canceled even with [2/6] marker -> MUST fail
	if isExpectedSubnetSwitchSSHDisconnect(context.DeadlineExceeded, "[2/6] 192.168.123.1") {
		t.Fatalf("context.DeadlineExceeded must not be treated as expected disconnect")
	}
	canceledCtx, cancelFn := context.WithCancel(context.Background())
	cancelFn()
	resCanceled := depsOK.runFlashWatch(canceledCtx, "install_tarball", "192.168.1.1", 80, false, tarPath, "cudy,tr3600")
	if resCanceled.OK || resCanceled.WatchStatus != "error" {
		t.Fatalf("canceled ctx with ExitMissingError must fail, got %+v", resCanceled)
	}
	// Case 5: explicit non-zero *ssh.ExitError -> MUST fail
	if isExpectedSubnetSwitchSSHDisconnect(&ssh.ExitError{}, "[2/6] 192.168.123.1") {
		t.Fatalf("*ssh.ExitError must not be treated as expected disconnect")
	}
	// Case 6: non-disconnect error -> MUST fail
	if isExpectedSubnetSwitchSSHDisconnect(errors.New("permission denied"), "[2/6] 192.168.123.1") {
		t.Fatalf("non-disconnect error must not be treated as expected disconnect")
	}
}
