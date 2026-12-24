package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func httpResp(status int, body string, headers map[string]string) *http.Response {
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestWorkBuddyPathPriorityAndSkillsDir(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}

	// Create BOTH ~/.codebuddy/mcp.json and ~/.workbuddy/mcp.json
	cbDir := filepath.Join(env.UserProfile, ".codebuddy")
	wbDir := filepath.Join(env.UserProfile, ".workbuddy")
	if err := os.MkdirAll(cbDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wbDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cbDir, "mcp.json"), []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	wbCfg := filepath.Join(wbDir, "mcp.json")
	if err := os.WriteFile(wbCfg, []byte(`{"mcpServers":{}}`), 0600); err != nil {
		t.Fatal(err)
	}

	scan := ScanAIToolsWithEnv(env)
	info := scan.Tools["workbuddy"]
	if !info.Installed {
		t.Fatalf("expected workbuddy installed=true")
	}
	if info.ConfigPath != wbCfg {
		t.Fatalf("expected ~/.workbuddy/mcp.json to win priority over ~/.codebuddy/mcp.json, got %q", info.ConfigPath)
	}
	wantSkills := filepath.Join(env.UserProfile, ".workbuddy", "skills")
	if info.SkillsDir != wantSkills {
		t.Fatalf("expected SkillsDir=%q, got %q", wantSkills, info.SkillsDir)
	}
}

func TestBootstrapWorkBuddyOnboardingLosslessAndIdempotent(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}
	wbDir := filepath.Join(env.UserProfile, ".workbuddy")
	if err := os.MkdirAll(wbDir, 0755); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(wbDir, "mcp.json")
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{"user-custom":{"command":"node","args":["server.js"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(wbDir, "skills", "cairn-onboard", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skillPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("old-skill-version"), 0644); err != nil {
		t.Fatal(err)
	}

	fakeExe := filepath.Join(base, "CairnHelper.exe")
	res, err := BootstrapWorkBuddyOnboardingWithEnv(env, fakeExe)
	if err != nil || !res.OK {
		t.Fatalf("BootstrapWorkBuddyOnboardingWithEnv failed: %+v err=%v", res, err)
	}
	if res.McpAction != "updated" || !fileExists(res.McpBackupPath) {
		t.Fatalf("expected mcp updated with backup, got %+v", res)
	}
	if res.SkillAction != "updated" || !fileExists(res.SkillBackupPath) {
		t.Fatalf("expected skill updated with backup, got %+v", res)
	}

	// Verify existing user-custom MCP server preserved + cairn-desktop added
	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if _, ok := servers["user-custom"]; !ok {
		t.Fatalf("existing user-custom MCP entry was lost")
	}
	desktop, ok := servers["cairn-desktop"].(map[string]any)
	if !ok {
		t.Fatalf("cairn-desktop entry missing")
	}
	if desktop["command"] != fakeExe {
		t.Fatalf("expected command=%q, got %v", fakeExe, desktop["command"])
	}

	// Re-run: skill should now report unchanged
	res2, err := BootstrapWorkBuddyOnboardingWithEnv(env, fakeExe)
	if err != nil || !res2.OK || res2.SkillAction != "unchanged" {
		t.Fatalf("expected second bootstrap to report SkillAction=unchanged, got %+v err=%v", res2, err)
	}
}

func TestOnboardNetInspectAntiModemAndEthernetOnlyDHCP(t *testing.T) {
	var refreshedList []string
	deps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "WLAN", Type: "wifi", Status: "up", IPv4: "192.168.101.88", Gateway: "192.168.101.1", InternetOK: true},
				{Name: "USB Tether", Type: "usb", Status: "up", IPv4: "172.20.10.2", Gateway: "172.20.10.1", InternetOK: true},
				{Name: "Ethernet 2", Type: "ethernet", Status: "up", IPv4: "192.168.10.100", Gateway: "192.168.10.1", InternetOK: false},
			}
		},
		refreshDHCP: func(_ context.Context, ethNames []string) []string {
			refreshedList = append([]string{}, ethNames...)
			return ethNames
		},
	}

	res := deps.runNetInspect(context.Background(), true)
	if !res.OK {
		t.Fatalf("expected OK")
	}
	if len(refreshedList) != 1 || refreshedList[0] != "Ethernet 2" {
		t.Fatalf("expected refresh_dhcp to ONLY touch ethernet adapters, got %v", refreshedList)
	}
	if !res.DirectRouterVerdict.DirectConnected || res.DirectRouterVerdict.TargetGateway != "192.168.10.1" || res.DirectRouterVerdict.DetectedStageHint != "cudy_stock" {
		t.Fatalf("unexpected direct verdict: %+v", res.DirectRouterVerdict)
	}

	// Non-direct upstream subnet (192.168.101.x) must NOT be misjudged as direct router
	verdict := evaluateDirectRouterVerdict([]OnboardNICInfo{
		{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.55", Gateway: "192.168.101.1", InternetOK: true},
	})
	if verdict.DirectConnected {
		t.Fatalf("upstream 192.168.101.x must not be misjudged as direct router: %+v", verdict)
	}
	if verdict.RecommendedWiringMode != "daisy_chain_wan_lan" {
		t.Fatalf("expected daisy_chain_wan_lan for wired internet non-192.168.1.1 gw, got %q", verdict.RecommendedWiringMode)
	}
}

func TestOnboardRouterFingerprintRFC1918AndStages(t *testing.T) {
	// 1. Strict RFC1918 rejection
	for _, badIP := range []string{"8.8.8.8", "127.0.0.1", "169.254.1.1", "172.32.0.1", "example.com", "http://192.168.1.1", ""} {
		if _, err := validateRFC1918IP(badIP); err == nil {
			t.Fatalf("expected validateRFC1918IP to reject %q", badIP)
		}
	}
	for _, goodIP := range []string{"192.168.101.203", "192.168.10.1", "10.0.0.1", "172.16.0.1", "172.31.255.254"} {
		if _, err := validateRFC1918IP(goodIP); err != nil {
			t.Fatalf("expected validateRFC1918IP to accept %q, got %v", goodIP, err)
		}
	}

	// 2. Verify production LAN client enforces Proxy: nil
	prodClient := defaultOnboardToolDeps().newDirectLANClient(2)
	if tr, ok := prodClient.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("expected LAN client Transport.Proxy == nil")
	}

	// 3. CairnOS stage detection
	deps := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/api/session" {
				return httpResp(200, `{"ok":true,"brand":{"short_name":"Cairn"},"device_model":"Cudy TR3600 v1","needs_onboarding":false,"version":"0.9.3-preview1367"}`, nil), nil
			}
			return httpResp(404, "", nil), nil
		}),
	}
	fp := deps.runRouterFingerprint(context.Background(), "192.168.101.203", 80)
	if !fp.OK || fp.Stage != "cairnos_ready" || fp.DeviceModel != "cudy_tr3600_v1" || fp.Initialized == nil || !*fp.Initialized {
		t.Fatalf("unexpected cairnos_ready fingerprint: %+v", fp)
	}

	// 4. Cudy Stock & OpenWrt Clean & iStoreOS EasePi
	cases := []struct {
		ip        string
		body      string
		wantStage string
	}{
		{"192.168.10.1", `<title>Cudy TR3600 Login</title>`, "cudy_stock"},
		{"192.168.1.1", `<a href="/cgi-bin/luci">Powered by LuCI OpenWrt 25.12</a>`, "openwrt_clean"},
		{"192.168.100.1", `<title>iStoreOS EasePi R1</title>`, "istoreos_easepi"},
	}
	for _, tc := range cases {
		d := &onboardToolDeps{
			lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/session" {
					return httpResp(404, "not found", nil), nil
				}
				return httpResp(200, tc.body, nil), nil
			}),
		}
		got := d.runRouterFingerprint(context.Background(), tc.ip, 80)
		if !got.OK || got.Stage != tc.wantStage {
			t.Fatalf("for %q expected stage=%s, got %+v", tc.body, tc.wantStage, got)
		}
	}
}

func TestOnboardFirmwareFetchSHA256AndComingSoon(t *testing.T) {
	flashBase := filepath.Join(t.TempDir(), "cairn-flash")
	goodPayload := []byte("valid-tr3600-intermediate-bytes")
	goodSum := sha256.Sum256(goodPayload)
	goodHex := hex.EncodeToString(goodSum[:])

	manifestJSON := `{
		"schema_version": 1,
		"devices": {
			"cudy_tr3600_v1": {
				"status": "available",
				"display_name": "Cudy TR3600 v1",
				"flash_mode": "cudy_two_step_tarball",
				"default_lan_ip": "192.168.103.1",
				"has_wifi": true,
				"intermediate": {
					"filename": "inter.bin",
					"url": "https://example.invalid/inter.bin",
					"sha256": "` + goodHex + `"
				}
			},
			"bad_hash_dev": {
				"status": "available",
				"display_name": "Bad Hash",
				"flash_mode": "cudy_two_step_tarball",
				"intermediate": {
					"filename": "bad.bin",
					"url": "https://example.invalid/bad.bin",
					"sha256": "0000000000000000000000000000000000000000000000000000000000000000"
				}
			},
			"linkease_easepi_r1": {
				"status": "coming_soon",
				"display_name": "LinkEase EasePi R1",
				"flash_mode": "istoreos_sysupgrade",
				"has_wifi": false,
				"fallback_url": "https://github.com/getcairnos/router/releases"
			}
		}
	}`

	t.Setenv("LOCALAPPDATA", t.TempDir())
	tmpCache := t.TempDir()
	deps := &onboardToolDeps{
		flashBaseDir:     func() string { return flashBase },
		internalCacheDir: func() string { return tmpCache },
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/firmware/manifest.json":
					return httpResp(200, manifestJSON, nil), nil
				case "/inter.bin":
					return httpResp(200, string(goodPayload), nil), nil
				case "/bad.bin":
					return httpResp(200, "corrupted-bytes", nil), nil
				default:
					return httpResp(404, "", nil), nil
				}
			}),
		},
	}

	// 1. Valid download + SHA-256 verification
	res := deps.runFirmwareFetch(context.Background(), "cudy_tr3600_v1", "https://example.invalid/firmware/manifest.json", false)
	if !res.OK || res.Status != "ready" || len(res.Files) != 1 || res.Files[0].Cached {
		t.Fatalf("expected ready fresh download, got %+v", res)
	}
	if !fileExists(res.Files[0].LocalPath) {
		t.Fatalf("downloaded file missing: %s", res.Files[0].LocalPath)
	}
	if res.CopyPastePath != res.Files[0].LocalPath {
		t.Fatalf("expected CopyPastePath=%q, got %q", res.Files[0].LocalPath, res.CopyPastePath)
	}

	// 2. Second fetch reuses verified cache
	resCached := deps.runFirmwareFetch(context.Background(), "cudy_tr3600_v1", "https://example.invalid/firmware/manifest.json", false)
	if !resCached.OK || len(resCached.Files) != 1 || !resCached.Files[0].Cached {
		t.Fatalf("expected cached=true on second fetch, got %+v", resCached)
	}

	// 3. SHA-256 mismatch MUST delete file and fail
	badRes := deps.runFirmwareFetch(context.Background(), "bad_hash_dev", "https://example.invalid/firmware/manifest.json", false)
	if badRes.OK || !strings.Contains(badRes.Error, "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch error, got %+v", badRes)
	}
	if fileExists(filepath.Join(flashBase, "bad_hash_dev", "bad.bin")) || fileExists(filepath.Join(flashBase, "bad_hash_dev", "bad.bin.part")) {
		t.Fatalf("mismatched file was not deleted!")
	}

	// 4. coming_soon returns ok=true, status="coming_soon"
	csRes := deps.runFirmwareFetch(context.Background(), "linkease_easepi_r1", "https://example.invalid/firmware/manifest.json", false)
	if !csRes.OK || csRes.Status != "coming_soon" || csRes.HasWiFi {
		t.Fatalf("expected coming_soon ok=true, got %+v", csRes)
	}

	// 5. Reject non-HTTPS manifest_url
	httpOnly := deps.runFirmwareFetch(context.Background(), "cudy_tr3600_v1", "http://example.invalid/manifest.json", false)
	if httpOnly.OK {
		t.Fatalf("expected non-HTTPS manifest_url to be rejected")
	}

	// 6. Reject non-hex SHA-256 and path traversal in artifact filename before downloading
	if _, err := deps.downloadAndVerifyArtifact(context.Background(), flashBase, "intermediate", &OnboardFirmwareArtifactManifest{
		Filename: "good.bin",
		URL:      "https://example.invalid/good.bin",
		SHA256:   strings.Repeat("z", 64),
	}); err == nil {
		t.Fatalf("expected non-hex SHA-256 to be rejected")
	}
	if _, err := deps.downloadAndVerifyArtifact(context.Background(), flashBase, "intermediate", &OnboardFirmwareArtifactManifest{
		Filename: "../../evil.bin",
		URL:      "https://example.invalid/evil.bin",
		SHA256:   goodHex,
	}); err == nil {
		t.Fatalf("expected path traversal filename to be rejected")
	}

	// 7. Verify production COS client blocks HTTPS->HTTP downgrade redirect
	cosClient := defaultOnboardToolDeps().getCOSClient()
	if cosClient.CheckRedirect == nil {
		t.Fatalf("expected production COS client to enforce CheckRedirect")
	}
	downgradeReq, _ := http.NewRequest(http.MethodGet, "http://downgraded.example.com/file.bin", nil)
	if err := cosClient.CheckRedirect(downgradeReq, []*http.Request{downgradeReq}); err == nil {
		t.Fatalf("expected HTTPS->HTTP redirect to be rejected")
	}
}

func TestOnboardFlashWatchTarballSecurityAndSequence(t *testing.T) {
	tmpRoot := t.TempDir()
	flashBase := filepath.Join(tmpRoot, "cairn-flash")
	devDir := filepath.Join(flashBase, "cudy_tr3600_v1")
	if err := os.MkdirAll(devDir, 0755); err != nil {
		t.Fatal(err)
	}
	goodTarball := filepath.Join(devDir, "cairn-tr3600.tar.gz")
	if err := os.WriteFile(goodTarball, []byte("tarball"), 0600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(tmpRoot, "outside.tar.gz")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	deps := &onboardToolDeps{
		flashBaseDir: func() string { return flashBase },
		runCmd: func(_ context.Context, name string, args ...string) (string, error) {
			calls = append(calls, append([]string{name}, args...))
			if name == "ssh" && len(args) > 0 && args[len(args)-1] == "cat /tmp/sysinfo/board_name" {
				return "cudy,tr3600-v1\n", nil
			}
			return "ok\n", nil
		},
	}

	// Reject outside path
	rOut := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, outsideFile, "cudy,tr3600")
	if rOut.OK {
		t.Fatalf("expected outside tarball path to be rejected")
	}

	// Reject public IP
	rPub := deps.runFlashWatch(context.Background(), "install_tarball", "8.8.8.8", 80, false, goodTarball, "cudy,tr3600")
	if rPub.OK {
		t.Fatalf("expected public IP to be rejected")
	}

	// Reject shell metacharacters in expected_board_match
	rInj := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, goodTarball, "cudy;rm -rf /")
	if rInj.OK {
		t.Fatalf("expected injection in expected_board_match to be rejected")
	}

	// Reject board mismatch
	depsMismatch := &onboardToolDeps{
		flashBaseDir: func() string { return flashBase },
		runCmd: func(_ context.Context, name string, args ...string) (string, error) {
			return "xiaomi,redmi-ax6000\n", nil
		},
	}
	rMis := depsMismatch.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, goodTarball, "cudy,tr3600")
	if rMis.OK || !strings.Contains(rMis.Error, "板型校验失败") {
		t.Fatalf("expected board mismatch error, got %+v", rMis)
	}

	// Valid sequence: board_name -> scp -O -> sh install.sh
	rOK := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, goodTarball, "cudy,tr3600")
	if !rOK.OK || rOK.WatchStatus != "tarball_installed" {
		t.Fatalf("expected tarball_installed, got %+v", rOK)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 commands (ssh board, scp -O, ssh install), got %d: %v", len(calls), calls)
	}
	if calls[1][0] != "scp" || calls[1][1] != "-O" {
		t.Fatalf("expected mandatory `scp -O`, got %v", calls[1])
	}
}

func TestOnboardFinalizeMcpRedactedReceipt(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}
	wbDir := filepath.Join(env.UserProfile, ".workbuddy")
	if err := os.MkdirAll(wbDir, 0755); err != nil {
		t.Fatal(err)
	}
	wbCfg := filepath.Join(wbDir, "mcp.json")
	if err := os.WriteFile(wbCfg, []byte(`{"mcpServers":{"cairn-desktop":{"command":"CairnHelper.exe","args":["--mcp-local-stdio"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}

	const secretToken = "cairn_live_super_secret_token_987654321"
	deps := &onboardToolDeps{
		pathsEnv:    func() PathsEnv { return env },
		pairingPath: func() string { return filepath.Join(base, "pairing.json") },
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/session":
				return httpResp(200, `{"ok":true}`, nil), nil
			case "/api/pairing/claim":
				return httpResp(200, `{"ok":true,"mcp_token":"`+secretToken+`","mcp_url":"http://192.168.103.1/mcp"}`, nil), nil
			default:
				return nil, errors.New("unexpected path " + r.URL.Path)
			}
		}),
	}

	res := deps.runFinalizeMcp(context.Background(), "192.168.103.1", 80, "ABCD-EFGH", 10, "cairn")
	if !res.OK || res.PairingMode != "pair_code" {
		t.Fatalf("expected finalize OK, got %+v", res)
	}

	// Verify receipt JSON contains ZERO plaintext token
	receiptJSON, _ := json.Marshal(res)
	if strings.Contains(string(receiptJSON), secretToken) {
		t.Fatalf("SECURITY FAILURE: plaintext token leaked in receipt: %s", string(receiptJSON))
	}
	if res.MaskedToken == "" || !strings.Contains(res.McpURLMasked, "*") {
		t.Fatalf("expected masked token and masked URL in receipt, got %+v", res)
	}
	if res.RouterURL != "http://cairn.lan" || res.ConnectionStatus != "paired_and_configured" || res.ReloadHint == "" {
		t.Fatalf("expected router_url, connection_status, and reload_hint in finalize receipt, got %+v", res)
	}

	// Verify ~/.workbuddy/mcp.json kept cairn-desktop and added cairn
	raw, err := os.ReadFile(wbCfg)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if _, ok := servers["cairn-desktop"]; !ok {
		t.Fatalf("cairn-desktop entry was lost")
	}
	if _, ok := servers["cairn"]; !ok {
		t.Fatalf("formal cairn entry missing")
	}
}

func TestLocalMCPStdioWithoutTokenListsAll6OnboardTools(t *testing.T) {
	// Fresh temp settings path (no pairing cache, no McpToken)
	settingsPath := filepath.Join(t.TempDir(), "fresh_settings.json")
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"
	var out bytes.Buffer
	code := runLocalMcpStdioAt(context.Background(), strings.NewReader(in), &out, settingsPath)
	if code != 0 {
		t.Fatalf("runLocalMcpStdioAt exited %d", code)
	}
	body := out.String()
	for _, name := range OnboardMCPToolNames() {
		if !strings.Contains(body, `"`+name+`"`) {
			t.Fatalf("expected tool %q in tools/list output, got: %s", name, body)
		}
	}
}

func TestOnboardRouterFingerprintThreeModelsAndAntiSSRF(t *testing.T) {
	cases := []struct {
		name      string
		gatewayIP string
		session   string
		rootBody  string
		rootHdrs  map[string]string
		wantStage string
		wantModel string
	}{
		{
			name:      "TR3000 stock Cudy WebUI",
			gatewayIP: "192.168.10.1",
			rootBody:  `<title>Cudy TR3000</title><link href="/luci-static/cudy/cascade.css">`,
			wantStage: "cudy_stock",
			wantModel: "cudy_tr3000_256mb_v1",
		},
		{
			name:      "TR3000 clean OpenWrt must not misclassify as cudy_stock",
			gatewayIP: "192.168.1.1",
			rootBody:  `<title>OpenWrt - LuCI</title><div>Powered by LuCI OpenWrt 25.12 (cudy,tr3000-256mb-v1)</div>`,
			wantStage: "openwrt_clean",
			wantModel: "cudy_tr3000_256mb_v1",
		},
		{
			name:      "TR3000 clean OpenWrt with space model name must not misclassify as cudy_stock",
			gatewayIP: "192.168.1.1",
			rootBody:  `<title>OpenWrt LuCI</title><div>Powered by LuCI OpenWrt 24.10 Cudy TR3000</div>`,
			wantStage: "openwrt_clean",
			wantModel: "cudy_tr3000_256mb_v1",
		},
		{
			name:      "Generic x86 iStoreOS must not force EasePi R1 model",
			gatewayIP: "192.168.100.1",
			rootBody:  `<title>iStoreOS x86_64</title><a href="/cgi-bin/luci/admin/quickstart">QuickStart</a>`,
			wantStage: "istoreos_easepi",
			wantModel: "",
		},
		{
			name:      "TR3000 CairnOS ready",
			gatewayIP: "192.168.103.1",
			session:   `{"ok":true,"brand":{"short_name":"Cairn"},"device_model":"Cudy TR3000 256MB v1","needs_onboarding":true,"version":"0.9.3-preview1367"}`,
			wantStage: "cairnos_ready",
			wantModel: "cudy_tr3000_256mb_v1",
		},
		{
			name:      "EasePi R1 stock iStoreOS",
			gatewayIP: "192.168.100.1",
			rootBody:  `<title>iStoreOS - LinkEase</title><a href="/cgi-bin/luci/admin/quickstart">QuickStart</a>`,
			wantStage: "istoreos_easepi",
			wantModel: "linkease_easepi_r1",
		},
		{
			name:      "EasePi R1 clean OpenWrt",
			gatewayIP: "192.168.100.1",
			rootBody:  `<title>OpenWrt LuCI</title><div>Powered by LuCI OpenWrt 25.12.6 linkease,easepi-r1</div>`,
			wantStage: "openwrt_clean",
			wantModel: "linkease_easepi_r1",
		},
		{
			name:      "EasePi R1 CairnOS ready",
			gatewayIP: "192.168.101.1",
			session:   `{"ok":true,"brand":{"short_name":"Cairn"},"device_model":"LinkEase EasePi R1","needs_onboarding":false,"version":"0.9.3-preview1367"}`,
			wantStage: "cairnos_ready",
			wantModel: "linkease_easepi_r1",
		},
		{
			name:      "TR3600 stock Cudy",
			gatewayIP: "192.168.10.1",
			rootBody:  `<title>Cudy TR3600 Router</title><script src="/luci-static/cudy/app.js"></script>`,
			wantStage: "cudy_stock",
			wantModel: "cudy_tr3600_v1",
		},
		{
			name:      "Unknown HTTP server must not misclassify",
			gatewayIP: "192.168.50.1",
			rootBody:  `<title>Generic NAS Login</title>`,
			wantStage: "unknown_http",
			wantModel: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := &onboardToolDeps{
				lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/api/session" {
						if tc.session != "" {
							return httpResp(200, tc.session, map[string]string{"Content-Type": "application/json"}), nil
						}
						return httpResp(404, "not found", nil), nil
					}
					resp := httpResp(200, tc.rootBody, tc.rootHdrs)
					resp.Request = r
					return resp, nil
				}),
			}
			got := deps.runRouterFingerprint(context.Background(), tc.gatewayIP, 80)
			if !got.OK || got.Stage != tc.wantStage || got.DeviceModel != tc.wantModel {
				t.Fatalf("got stage=%q model=%q (full=%+v), want stage=%q model=%q", got.Stage, got.DeviceModel, got, tc.wantStage, tc.wantModel)
			}
		})
	}

	// Anti-SSRF redirect test: 302 to non-RFC1918 (169.254.169.254) must NOT be followed
	followedOffLAN := false
	ssrfDeps := &onboardToolDeps{
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() != "192.168.10.1" {
				followedOffLAN = true
				return httpResp(200, "metadata-secret", nil), nil
			}
			if r.URL.Path == "/api/session" {
				return httpResp(404, "", nil), nil
			}
			resp := httpResp(302, "", map[string]string{"Location": "http://169.254.169.254/latest/meta-data/"})
			resp.Request = r
			return resp, nil
		}),
	}
	res := ssrfDeps.runRouterFingerprint(context.Background(), "192.168.10.1", 80)
	if followedOffLAN {
		t.Fatalf("SECURITY FAILURE: LAN fingerprint client followed redirect to non-RFC1918 host")
	}
	if !res.OK || res.Stage != "unknown_http" || res.HTTPStatus != 302 {
		t.Fatalf("expected stopped 302 unknown_http, got %+v", res)
	}
}

func TestOnboardHTTPStatusAndBootstrapSecurityGuards(t *testing.T) {
	base := t.TempDir()
	env := PathsEnv{
		UserProfile:  filepath.Join(base, "home"),
		AppData:      filepath.Join(base, "roaming"),
		LocalAppData: filepath.Join(base, "local"),
	}
	wbDir := filepath.Join(env.UserProfile, ".workbuddy")
	if err := os.MkdirAll(wbDir, 0755); err != nil {
		t.Fatal(err)
	}
	wbCfg := filepath.Join(wbDir, "mcp.json")
	if err := os.WriteFile(wbCfg, []byte(`{"mcpServers":{"existing-tool":{"command":"node"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	fakeExe := filepath.Join(base, "CairnHelper.exe")

	wp := &WebPanelServer{
		onboardEnvFn:   func() PathsEnv { return env },
		onboardExePath: fakeExe,
	}

	// 1. Cross-site / CSRF / DNS rebinding attacks MUST be blocked with 403
	attackCases := []struct {
		name       string
		method     string
		handler    http.HandlerFunc
		remoteAddr string
		host       string
		headers    map[string]string
	}{
		{
			name:       "non-loopback remote addr on status",
			method:     http.MethodGet,
			handler:    wp.handleOnboardStatus,
			remoteAddr: "192.168.1.99:5555",
			host:       "127.0.0.1:18618",
		},
		{
			name:       "DNS rebinding host on status",
			method:     http.MethodGet,
			handler:    wp.handleOnboardStatus,
			remoteAddr: "127.0.0.1:5555",
			host:       "evil.example:18618",
		},
		{
			name:       "cross-site Origin on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"},
		},
		{
			name:       "null Origin on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "null", "Content-Type": "application/json"},
		},
		{
			name:       "cross-site Referer on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Referer": "https://evil.example/attack", "Content-Type": "application/json"},
		},
		{
			name:       "Sec-Fetch-Site cross-site on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "http://127.0.0.1:18618", "Sec-Fetch-Site": "cross-site", "Content-Type": "application/json"},
		},
		{
			name:       "missing Origin and Referer on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Content-Type": "application/json"},
		},
		{
			name:       "form Content-Type on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "http://127.0.0.1:18618", "Content-Type": "application/x-www-form-urlencoded"},
		},
		{
			name:       "empty Content-Type on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "http://127.0.0.1:18618"},
		},
		{
			name:       "userinfo spoofed Origin on bootstrap",
			method:     http.MethodPost,
			handler:    wp.handleOnboardBootstrapWorkBuddy,
			remoteAddr: "127.0.0.1:5555",
			host:       "127.0.0.1:18618",
			headers:    map[string]string{"Origin": "http://evil.com@127.0.0.1:18618", "Content-Type": "application/json"},
		},
	}

	for _, tc := range attackCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/onboard/bootstrap-workbuddy", strings.NewReader("{}"))
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			tc.handler(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 Forbidden for %s, got %d body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}

	// 2. Legitimate same-origin GET /api/onboard/status before bootstrap
	reqStatus := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/onboard/status", nil)
	reqStatus.RemoteAddr = "127.0.0.1:54321"
	reqStatus.Host = "127.0.0.1:18618"
	reqStatus.Header.Set("Sec-Fetch-Site", "same-origin")
	recStatus := httptest.NewRecorder()
	wp.handleOnboardStatus(recStatus, reqStatus)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("expected 200 on status, got %d body=%s", recStatus.Code, recStatus.Body.String())
	}
	var stBefore OnboardStatusReport
	if err := json.Unmarshal(recStatus.Body.Bytes(), &stBefore); err != nil {
		t.Fatal(err)
	}
	if !stBefore.OK || !stBefore.WorkBuddy.Installed || stBefore.WorkBuddy.Ready {
		t.Fatalf("unexpected pre-bootstrap status: %+v", stBefore.WorkBuddy)
	}
	if stBefore.OpeningPrompt != DefaultWorkBuddyOpeningPrompt {
		t.Fatalf("unexpected opening prompt: %q", stBefore.OpeningPrompt)
	}

	// 3. Legitimate same-origin POST /api/onboard/bootstrap-workbuddy
	reqBoot := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/onboard/bootstrap-workbuddy", strings.NewReader("{}"))
	reqBoot.RemoteAddr = "127.0.0.1:54321"
	reqBoot.Host = "127.0.0.1:18618"
	reqBoot.Header.Set("Origin", "http://127.0.0.1:18618")
	reqBoot.Header.Set("Referer", "http://127.0.0.1:18618/")
	reqBoot.Header.Set("Sec-Fetch-Site", "same-origin")
	reqBoot.Header.Set("Content-Type", "application/json")
	recBoot := httptest.NewRecorder()
	wp.handleOnboardBootstrapWorkBuddy(recBoot, reqBoot)
	if recBoot.Code != http.StatusOK {
		t.Fatalf("expected 200 on bootstrap, got %d body=%s", recBoot.Code, recBoot.Body.String())
	}
	var bootRes OnboardBootstrapHTTPResult
	if err := json.Unmarshal(recBoot.Body.Bytes(), &bootRes); err != nil {
		t.Fatal(err)
	}
	if !bootRes.OK || bootRes.Status == nil || !bootRes.Status.WorkBuddy.McpConfigured || !bootRes.Status.WorkBuddy.SkillInstalled || bootRes.Status.WorkBuddy.McpApproved || bootRes.Status.WorkBuddy.Ready {
		t.Fatalf("expected configured-but-unapproved state after bootstrap, got %+v", bootRes)
	}
	if bootRes.OpeningPrompt != DefaultWorkBuddyOpeningPrompt {
		t.Fatalf("unexpected opening prompt after bootstrap: %q", bootRes.OpeningPrompt)
	}

	// 4. Verify persistence via subsequent GET /api/onboard/status (before & after user approves in WorkBuddy)
	recAfter := httptest.NewRecorder()
	wp.handleOnboardStatus(recAfter, reqStatus)
	var stAfter OnboardStatusReport
	if err := json.Unmarshal(recAfter.Body.Bytes(), &stAfter); err != nil {
		t.Fatal(err)
	}
	if stAfter.WorkBuddy.Ready || stAfter.WorkBuddy.McpApproved || !stAfter.WorkBuddy.McpConfigured || !stAfter.WorkBuddy.SkillInstalled {
		t.Fatalf("expected persisted pending-trust state before WorkBuddy approval, got %+v", stAfter.WorkBuddy)
	}

	// Simulate WorkBuddy writing mcp-approvals.json after user clicks Trust
	approvalsPath := filepath.Join(env.UserProfile, ".workbuddy", "mcp-approvals.json")
	if err := os.WriteFile(approvalsPath, []byte(`{"abc123::cairn-desktop": 1797932849214}`), 0o600); err != nil {
		t.Fatal(err)
	}
	recApproved := httptest.NewRecorder()
	wp.handleOnboardStatus(recApproved, reqStatus)
	var stApproved OnboardStatusReport
	if err := json.Unmarshal(recApproved.Body.Bytes(), &stApproved); err != nil {
		t.Fatal(err)
	}
	if !stApproved.WorkBuddy.Ready || !stApproved.WorkBuddy.McpApproved || !stApproved.WorkBuddy.McpConfigured || !stApproved.WorkBuddy.SkillInstalled {
		t.Fatalf("expected ready=true after WorkBuddy approval, got %+v", stApproved.WorkBuddy)
	}
}

func TestWebPanelPhase2OnboardCardMarkup(t *testing.T) {
	// v1.14.0: WorkBuddy UI clutter removed from main Overview; native 6-step wizard is sole hero.
	for _, want := range []string{
		`id="onboardQuickStartCard"`,
		`id="btnWizardPrimary"`,
		`id="wizardInlineSetupForm"`,
		`id="btnWizardSetupRouterPw"`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Fatalf("panelBodyHTML missing %q", want)
		}
	}
	for _, forbidden := range []string{
		`id="onboardWorkBuddyDetails"`,
		`id="btnOnboardBootstrapWB"`,
		`使用 WorkBuddy AI 对话装机`,
	} {
		if strings.Contains(panelBodyHTML, forbidden) {
			t.Fatalf("panelBodyHTML must not contain removed WorkBuddy UI %q", forbidden)
		}
	}
}

func TestOnboardNetInspectDisconnectRiskWarning(t *testing.T) {
	// 1. Pure wired internet (no active Wi-Fi or USB hotspot fallback) -> disconnect_risk=true
	pureWiredDeps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.55", Gateway: "192.168.101.1", InternetOK: true},
				{Name: "WLAN", Type: "wifi", Status: "down", IPv4: "", Gateway: "", InternetOK: false},
			}
		},
	}
	resWired := pureWiredDeps.runNetInspect(context.Background(), false)
	if !resWired.OK || !resWired.DisconnectRisk || resWired.DisconnectWarning == "" {
		t.Fatalf("expected disconnect_risk=true with warning for pure wired host, got %+v", resWired)
	}

	// 2. Wired + Wi-Fi both online -> disconnect_risk=false (no false positive)
	dualDeps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.55", Gateway: "192.168.101.1", InternetOK: true},
				{Name: "WLAN", Type: "wifi", Status: "up", IPv4: "192.168.101.88", Gateway: "192.168.101.1", InternetOK: true},
			}
		},
	}
	resDual := dualDeps.runNetInspect(context.Background(), false)
	if !resDual.OK || resDual.DisconnectRisk || resDual.DisconnectWarning != "" {
		t.Fatalf("expected disconnect_risk=false when Wi-Fi backup is online, got %+v", resDual)
	}

	// 3. Wired + USB hotspot online -> disconnect_risk=false
	usbDeps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.55", Gateway: "192.168.101.1", InternetOK: true},
				{Name: "USB Tether", Type: "usb", Status: "up", IPv4: "172.20.10.2", Gateway: "172.20.10.1", InternetOK: true},
			}
		},
	}
	resUSB := usbDeps.runNetInspect(context.Background(), false)
	if !resUSB.OK || resUSB.DisconnectRisk {
		t.Fatalf("expected disconnect_risk=false when USB hotspot is online, got %+v", resUSB)
	}

	// 4. Wi-Fi up WITHOUT internet + wired online -> must STILL warn disconnect_risk=true
	wifiNoNetDeps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.101.55", Gateway: "192.168.101.1", InternetOK: true},
				{Name: "WLAN", Type: "wifi", Status: "up", IPv4: "192.168.10.20", Gateway: "192.168.10.1", InternetOK: false},
			}
		},
	}
	resWifiNoNet := wifiNoNetDeps.runNetInspect(context.Background(), false)
	if !resWifiNoNet.OK || !resWifiNoNet.DisconnectRisk || resWifiNoNet.DisconnectWarning == "" {
		t.Fatalf("expected disconnect_risk=true when Wi-Fi is up without internet, got %+v", resWifiNoNet)
	}

	// 5. All adapters offline -> disconnect_risk=false (avoid misleading unplug warning)
	offlineDeps := &onboardToolDeps{
		collectNICs: func(_ context.Context) []OnboardNICInfo {
			return []OnboardNICInfo{
				{Name: "Ethernet", Type: "ethernet", Status: "up", IPv4: "192.168.10.100", Gateway: "192.168.10.1", InternetOK: false},
			}
		},
	}
	resOffline := offlineDeps.runNetInspect(context.Background(), false)
	if !resOffline.OK || resOffline.DisconnectRisk {
		t.Fatalf("expected disconnect_risk=false when all adapters are offline, got %+v", resOffline)
	}
}

func TestOnboardFirmwareFetchDownloadsDirFallbackAndReveal(t *testing.T) {
	// 1. When %USERPROFILE%\Downloads exists -> default to Downloads\CairnOS-Firmware
	homeWithDL := filepath.Join(t.TempDir(), "user-with-dl")
	if err := os.MkdirAll(filepath.Join(homeWithDL, "Downloads"), 0755); err != nil {
		t.Fatal(err)
	}
	wantDL := filepath.Join(homeWithDL, "Downloads", onboardFlashDownloadsSubdir)
	if got := defaultFlashBaseDir(PathsEnv{UserProfile: homeWithDL}); got != wantDL {
		t.Fatalf("expected %q, got %q", wantDL, got)
	}

	// 2. When %USERPROFILE%\Downloads does NOT exist -> fallback to %TEMP%\cairn-flash
	homeNoDL := filepath.Join(t.TempDir(), "user-no-dl")
	if err := os.MkdirAll(homeNoDL, 0755); err != nil {
		t.Fatal(err)
	}
	wantTmp := filepath.Join(os.TempDir(), onboardFlashSubdirName)
	if got := defaultFlashBaseDir(PathsEnv{UserProfile: homeNoDL}); got != wantTmp {
		t.Fatalf("expected temp fallback %q, got %q", wantTmp, got)
	}

	// 3. Full fetch into Downloads\CairnOS-Firmware with reveal_in_explorer=true + flash_watch whitelist
	payload := []byte("tr3600-tarball-payload")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	manifestJSON := `{
		"schema_version": 1,
		"devices": {
			"cudy_tr3600_v1": {
				"status": "available",
				"display_name": "Cudy TR3600 v1",
				"flash_mode": "cudy_two_step_tarball",
				"cairnos": {
					"filename": "cairn-tr3600.tar.gz",
					"url": "https://example.invalid/cairn-tr3600.tar.gz",
					"sha256": "` + sumHex + `"
				}
			}
		}
	}`

	t.Setenv("LOCALAPPDATA", t.TempDir())
	tmpLocalApp := t.TempDir()
	revealedPath := ""
	deps := &onboardToolDeps{
		pathsEnv:         func() PathsEnv { return PathsEnv{UserProfile: homeWithDL, LocalAppData: tmpLocalApp} },
		internalCacheDir: func() string { return filepath.Join(tmpLocalApp, "Cairn", onboardInternalCacheSubdir) },
		revealInExplorer: func(path string) error {
			revealedPath = path
			return nil
		},
		cosHTTPClient: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/manifest.json" {
					return httpResp(200, manifestJSON, nil), nil
				}
				return httpResp(200, string(payload), nil), nil
			}),
		},
		runCmd: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "ssh" && len(args) > 0 && args[len(args)-1] == "cat /tmp/sysinfo/board_name" {
				return "cudy,tr3600-v1\n", nil
			}
			return "ok\n", nil
		},
	}

	res := deps.runFirmwareFetch(context.Background(), "cudy_tr3600_v1", "https://example.invalid/manifest.json", true)
	if !res.OK || !res.RevealedInExplorer || res.CopyPastePath == "" {
		t.Fatalf("expected OK with copy_paste_path and revealed_in_explorer=true, got %+v", res)
	}
	if !strings.Contains(res.FlashDir, onboardFlashDownloadsSubdir) {
		t.Fatalf("expected FlashDir in Downloads\\CairnOS-Firmware, got %q", res.FlashDir)
	}
	if revealedPath == "" || !strings.HasSuffix(revealedPath, "cairn-tr3600.tar.gz") {
		t.Fatalf("expected revealInExplorer to be called with verified file, got %q", revealedPath)
	}

	// Verify onboard_flash_watch allows tarball inside Downloads\CairnOS-Firmware
	watchRes := deps.runFlashWatch(context.Background(), "install_tarball", "192.168.1.1", 80, false, res.CopyPastePath, "cudy,tr3600")
	if !watchRes.OK || watchRes.WatchStatus != "tarball_installed" {
		t.Fatalf("expected install_tarball to accept Downloads\\CairnOS-Firmware path, got %+v", watchRes)
	}

	// Verify revealInExplorerPlatform rejects injection characters
	if err := revealInExplorerPlatform(`C:\temp\a.bin",calc.exe`); err == nil {
		t.Fatalf("expected revealInExplorerPlatform to reject comma/quote injection")
	}
}

func TestOnboardPostSetupCheckCredsAntiSSRFAndRedaction(t *testing.T) {
	base := t.TempDir()
	pairPath := filepath.Join(base, "pairing.json")
	const secretToken = "cairn_post_setup_secret_token_xyz999"
	if err := SavePairingCacheAt(pairPath, PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   secretToken,
		McpURL:     "http://192.168.103.1/mcp",
	}); err != nil {
		t.Fatal(err)
	}

	var gotHealthAuth string
	deps := &onboardToolDeps{
		pairingPath: func() string { return pairPath },
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/session":
				return httpResp(200, `{"ok":true,"version":"0.9.3-preview1367","device_model":"Cudy TR3600 v1","needs_onboarding":false}`, nil), nil
			case "/api/health/summary":
				gotHealthAuth = r.Header.Get("Authorization")
				return httpResp(200, `{"ok":true,"level":"ok","headline":"网络运行正常","reasons":[]}`, nil), nil
			default:
				return httpResp(404, "", nil), nil
			}
		}),
	}

	// 1. Default invocation reuses pairing.json IP/port/token and confirms NetworkOK
	res := deps.runPostSetupCheck(context.Background(), "", 0)
	if !res.OK || !res.SessionReachable || !res.NetworkOK || res.HealthLevel != "ok" || res.RouterURL != "http://cairn.lan" {
		t.Fatalf("unexpected post_setup_check result: %+v", res)
	}
	if gotHealthAuth != "Bearer "+secretToken {
		t.Fatalf("expected Bearer token from pairing.json, got %q", gotHealthAuth)
	}
	rawJSON, _ := json.Marshal(res)
	if strings.Contains(string(rawJSON), secretToken) {
		t.Fatalf("SECURITY FAILURE: plaintext token leaked in post_setup_check output: %s", string(rawJSON))
	}

	// 2. Different RFC1918 IP must NOT receive cached token from pairing.json and MaskedToken must be empty
	gotHealthAuth = ""
	resOther := deps.runPostSetupCheck(context.Background(), "192.168.101.203", 80)
	if !resOther.OK {
		t.Fatalf("expected OK for other RFC1918 IP, got %+v", resOther)
	}
	if gotHealthAuth != "" || resOther.MaskedToken != "" {
		t.Fatalf("SECURITY FAILURE: cached token must NOT be sent/masked for unmatched RFC1918 IP, got auth=%q masked=%q", gotHealthAuth, resOther.MaskedToken)
	}

	// 3. Reject non-RFC1918 IP (SSRF protection)
	resPub := deps.runPostSetupCheck(context.Background(), "8.8.8.8", 80)
	if resPub.OK {
		t.Fatalf("expected public IP to be rejected by onboard_post_setup_check")
	}

	// 4. Malformed/empty JSON responses must NOT falsely report SessionReachable or NetworkOK
	malformedDeps := &onboardToolDeps{
		pairingPath: func() string { return pairPath },
		lanTransport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/session":
				return httpResp(200, `{}`, nil), nil
			case "/api/health/summary":
				return httpResp(200, `{"ok":false,"level":""}`, nil), nil
			default:
				return httpResp(404, "", nil), nil
			}
		}),
	}
	resMal := malformedDeps.runPostSetupCheck(context.Background(), "192.168.103.1", 80)
	if resMal.SessionReachable || resMal.NetworkOK {
		t.Fatalf("malformed empty JSON must NOT set SessionReachable or NetworkOK: %+v", resMal)
	}
}
