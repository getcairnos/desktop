package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceTemplatesPersistenceAndSanitization(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "helper_settings.json")

	// Upgrading from P2 JSON without "workspaces" field seeds 3 built-in templates
	if err := os.WriteFile(p, []byte(`{"target_region":"auto","preflight_guard_enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	s := ReadHelperSettingsAt(p)
	if len(s.Workspaces) != 3 || s.Workspaces[0].ID != "ws-us-main" || s.Workspaces[1].Locale != "ja-JP" {
		t.Fatalf("expected 3 default workspace templates on upgrade, got %+v", s.Workspaces)
	}

	// Sanitize path traversal IDs
	norm, err := NormalizeWorkspaceProfile(WorkspaceProfile{
		ID:       "../../Evil/../us_2",
		Name:     "美区2号舱",
		IANATZ:   "America/Los_Angeles",
		Locale:   "en-US",
		StartURL: "claude.ai",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(norm.ID, ".") || strings.Contains(norm.ID, "/") || strings.Contains(norm.ID, `\`) {
		t.Fatalf("expected sanitized slug ID without path separators, got %q", norm.ID)
	}
	if norm.StartURL != "https://claude.ai" {
		t.Fatalf("expected auto https:// prefix, got %q", norm.StartURL)
	}

	// Explicit empty list must stay empty (not re-seed templates when user deleted all)
	s.Workspaces = []WorkspaceProfile{}
	if err := SaveHelperSettingsAt(p, s); err != nil {
		t.Fatal(err)
	}
	s2 := ReadHelperSettingsAt(p)
	if len(s2.Workspaces) != 0 {
		t.Fatalf("expected explicit empty workspaces slice to persist, got %+v", s2.Workspaces)
	}
}

func TestBuildWorkspaceChildEnvAndBrowserArgs(t *testing.T) {
	baseEnv := []string{
		"SystemRoot=C:\\Windows",
		"TZ=Asia/Shanghai",
		"LANG=zh_CN.UTF-8",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"https_proxy=http://127.0.0.1:7890",
	}
	env := BuildWorkspaceChildEnv(baseEnv, "Asia/Tokyo", "ja-JP")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "7890") || strings.Contains(joined, "Asia/Shanghai") {
		t.Fatalf("expected inherited TZ and HTTP_PROXY stripped, got:\n%s", joined)
	}
	if !strings.Contains(joined, "TZ=Asia/Tokyo") || !strings.Contains(joined, "LANG=ja_JP.UTF-8") {
		t.Fatalf("expected TZ=Asia/Tokyo and LANG=ja_JP.UTF-8 injected, got:\n%s", joined)
	}

	ws, _ := NormalizeWorkspaceProfile(WorkspaceProfile{
		ID:       "ws-jp",
		Name:     "Tokyo",
		IANATZ:   "Asia/Tokyo",
		Locale:   "ja-JP",
		SlotID:   "slot_jp_1",
		StartURL: "https://chatgpt.com",
	})
	args := BuildWorkspaceBrowserArgs(`C:\Temp\ws-jp`, ws, "127.0.0.1:51234")
	argsJoined := strings.Join(args, " ")
	for _, must := range []string{
		`--user-data-dir=C:\Temp\ws-jp`,
		`--lang=ja-JP`,
		`--webrtc-ip-handling-policy=disable_non_proxied_udp`,
		`--proxy-server=http://127.0.0.1:51234`,
		`https://chatgpt.com`,
	} {
		if !strings.Contains(argsJoined, must) {
			t.Fatalf("missing expected browser arg %q in %q", must, argsJoined)
		}
	}
}

func TestWorkspaceBridgeProxyConnectAndPlainHTTPOverRouterHijack(t *testing.T) {
	// 1. Start a mock target TCP server echoing stream bytes + HTTP responses
	targetLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer targetLn.Close()
	targetAddr := targetLn.Addr().String()

	go func() {
		for {
			conn, err := targetLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				peek, err := br.Peek(4)
				if err != nil {
					return
				}
				if string(peek) == "PING" {
					var buf [4]byte
					_, _ = io.ReadFull(br, buf[:])
					_, _ = c.Write([]byte("PONG_OVER_TUNNEL"))
					return
				}
				req, err := http.ReadRequest(br)
				if err != nil {
					return
				}
				body := fmt.Sprintf("HTTP_TUNNEL_OK path=%s host=%s", req.URL.Path, req.Host)
				resp := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
				_, _ = c.Write([]byte(resp))
			}(conn)
		}
	}()

	// 2. Start a mock Cairn Router implementing /api/ai-butler/workspace-tunnel via HTTP 101 Upgrade Hijack
	var capturedSlot, capturedTarget string
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/workspace-tunnel" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
			http.Error(w, "browser headers forbidden", http.StatusForbidden)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk5_p3_tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		capturedSlot = r.URL.Query().Get("slot_id")
		capturedTarget = r.URL.Query().Get("target")

		up, err := net.DialTimeout("tcp", targetAddr, 3*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj := w.(http.Hijacker)
		cc, _, err := hj.Hijack()
		if err != nil {
			up.Close()
			return
		}
		_, _ = cc.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: cairn-workspace-tunnel\r\nConnection: Upgrade\r\n\r\n"))
		relayBidirectional(cc, cc, up)
	}))
	defer routerSrv.Close()

	bridge, err := StartWorkspaceBridgeProxy(
		"ws-us-main",
		func() string { return "slot_12" },
		func() (string, string) { return routerSrv.URL, "sk5_p3_tok" },
	)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()

	// Test A: HTTPS CONNECT raw stream tunnel
	rawConn, err := net.DialTimeout("tcp", bridge.Addr(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_, _ = fmt.Fprintf(rawConn, "CONNECT claude.ai:443 HTTP/1.1\r\nHost: claude.ai:443\r\n\r\n")
	br := bufio.NewReader(rawConn)
	connectReq, _ := http.NewRequest(http.MethodConnect, "http://claude.ai:443", nil)
	connectResp, err := http.ReadResponse(br, connectReq)
	if err != nil || connectResp.StatusCode != 200 {
		t.Fatalf("expected CONNECT 200, err=%v resp=%+v", err, connectResp)
	}
	_, _ = rawConn.Write([]byte("PING"))
	reply := make([]byte, len("PONG_OVER_TUNNEL"))
	if _, err := io.ReadFull(br, reply); err != nil {
		t.Fatalf("failed reading tunneled reply: %v", err)
	}
	if string(reply) != "PONG_OVER_TUNNEL" || capturedSlot != "slot_12" || capturedTarget != "claude.ai:443" {
		t.Fatalf("unexpected tunnel result: reply=%q slot=%q target=%q", string(reply), capturedSlot, capturedTarget)
	}

	// Test B: Plain HTTP request via proxy
	proxyURL, _ := url.Parse("http://" + bridge.Addr())
	httpClient := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := httpClient.Get("http://example.com/workspace-check")
	if err != nil {
		t.Fatalf("plain HTTP via workspace proxy failed: %v", err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(bodyBytes), "HTTP_TUNNEL_OK path=/workspace-check") || capturedTarget != "example.com:80" {
		t.Fatalf("unexpected plain HTTP proxy result: body=%q target=%q", string(bodyBytes), capturedTarget)
	}
}

func TestWorkspaceManagerSlotsCRUDAndProcessEnvInjection(t *testing.T) {
	tmp := t.TempDir()
	fakeBrowser := filepath.Join(tmp, "fake_chrome.cmd")
	envOutFile := filepath.Join(tmp, "launched_env.txt")
	script := fmt.Sprintf("@echo off\r\necho \"TZ=%%TZ%% LANG=%%LANG%% ARGS=%%*\" > \"%s\"\r\n", envOutFile)
	if err := os.WriteFile(fakeBrowser, []byte(script), 0644); err != nil {
		t.Fatal(err)
	}

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ai-butler/workspace-slots" {
			_, _ = w.Write([]byte(`{"ok":true,"count":2,"slots":[{"slot_id":"slot_12","slot_name":"kk-us","healthy":true,"country_code":"US","country":"美国","iana_tz":"America/Chicago","recommended_locale":"en-US","latency_ms":108},{"slot_id":"slot_19","slot_name":"jp-tokyo","healthy":true,"country_code":"JP","iana_tz":"Asia/Tokyo","recommended_locale":"ja-JP","latency_ms":52}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer routerSrv.Close()

	profiles := DefaultWorkspaceTemplates()
	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_tok"}
	mgr := NewWorkspaceManager(
		func() []WorkspaceProfile { return profiles },
		func(next []WorkspaceProfile) error { profiles = next; return nil },
		func() (string, int, *PairingCache) { return "127.0.0.1", 80, creds },
	)
	defer mgr.Shutdown()
	mgr.rootDir = filepath.Join(tmp, "workspaces")
	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	mgr.clientOverride = rc
	mgr.detectBrowsers = func() []InstalledBrowserInfo {
		return []InstalledBrowserInfo{{ID: "chrome", Label: "Fake Chrome", Installed: true, Path: fakeBrowser}}
	}

	st := mgr.Status(context.Background(), true)
	if len(st.Slots) != 3 || st.Slots[1].SlotID != "slot_12" || st.Slots[2].RecommendedLocale != "ja-JP" {
		t.Fatalf("unexpected workspace slots: %+v", st.Slots)
	}

	saved, err := mgr.UpsertWorkspace(WorkspaceProfile{
		ID:       "ws-jp-locked",
		Name:     "日区锁线舱",
		IANATZ:   "Asia/Tokyo",
		Locale:   "ja-JP",
		SlotID:   "slot_19",
		StartURL: "https://chatgpt.com",
	})
	if err != nil {
		t.Fatal(err)
	}

	launched, err := mgr.LaunchWorkspace(saved.ID)
	if err != nil {
		t.Fatalf("LaunchWorkspace failed: %v", err)
	}
	if !launched.BridgeActive || launched.BridgeAddr == "" {
		t.Fatalf("expected active local slot bridge for slot_19, got %+v", launched)
	}

	// Wait briefly for fake_chrome.cmd to flush its env dump
	var dumped string
	for i := 0; i < 20; i++ {
		if b, rErr := os.ReadFile(envOutFile); rErr == nil && len(b) > 0 {
			dumped = string(b)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(dumped, "TZ=Asia/Tokyo") || !strings.Contains(dumped, "LANG=ja_JP.UTF-8") || !strings.Contains(dumped, "--proxy-server=http://"+launched.BridgeAddr) {
		t.Fatalf("unexpected child process env/args dump: %q", dumped)
	}

	if err := mgr.DeleteWorkspace(saved.ID); err != nil {
		t.Fatalf("DeleteWorkspace failed: %v", err)
	}
}

func TestVisualDiagnoseRouter3DContractAndRemediation(t *testing.T) {
	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ai-butler/visual-diagnose" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk5_diag_tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var reqBody map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		if firstString(reqBody, "target_url_or_domain") == "" {
			http.Error(w, "missing target", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{
			"ok": true,
			"diagnosis_source": "deterministic_engine",
			"root_cause": "domain_unrouted_direct",
			"confidence": 0.95,
			"explanation": "检测到目标域名 sora.com 当前未命中海外代理分流规则（宽带直连），导致地区拒绝。",
			"target_domain": "sora.com",
			"evidence": ["域名 sora.com 路由模拟结果为 direct"],
			"recommended_actions": [
				{
					"action": "bind_domain_slot",
					"label": "将 sora.com 加入定向分流并锁定至 kk (US)",
					"params": {
						"domain": "sora.com",
						"target_slot": "slot_12",
						"device_ip": "192.168.101.218",
						"note": "视觉排障补齐漏分流域名"
					}
				}
			],
			"diag_trace": {
				"device": {"ip": "192.168.101.218", "managed": true, "mode": "cn_whitelist", "bound_slot_name": "kk"},
				"domain_simulation": {"domain": "sora.com", "decision_mode": "direct"}
			},
			"jump_target": {"tab": "settings", "sub": "policy", "selector": "#domainSlotRulesCard"}
		}`))
	}))
	defer routerSrv.Close()

	rc := NewRouterClient("127.0.0.1", 80)
	rc.BaseURL = routerSrv.URL
	creds := &PairingCache{RouterIP: "127.0.0.1", RouterPort: 80, McpToken: "sk5_diag_tok"}

	res := RunVisualDiagnose(context.Background(), VisualDiagnoseInput{
		TargetURLOrDomain: "https://sora.com/explore",
		ErrorHint:         "Sora is not available in your country",
		ImageBase64:       "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
	}, "127.0.0.1", 80, creds, rc, "ws-us-main")

	if !res.OK || res.RootCause != "domain_unrouted_direct" || res.TargetDomain != "sora.com" {
		t.Fatalf("unexpected visual diagnose result: %+v", res)
	}
	if len(res.Remediations) == 0 || res.Remediations[0].Action != "bind_domain_slot" || res.Remediations[0].Params["target_slot"] != "slot_12" {
		t.Fatalf("expected bind_domain_slot remediation with target_slot=slot_12, got %+v", res.Remediations)
	}
	if !strings.Contains(res.Jump.JumpURL, "#jump?") {
		t.Fatalf("expected spotlight jump URL, got %q", res.Jump.JumpURL)
	}
}

func TestLiveWorkspaceTunnelMultiSlotRealExitIPs(t *testing.T) {
	if os.Getenv("CAIRN_LIVE_TUNNEL_VERIFY") != "1" {
		t.Skip("set CAIRN_LIVE_TUNNEL_VERIFY=1 to run live 192.168.101.1 multi-slot HTTPS tunnel verification")
	}
	creds, err := ReadPairingCacheAt(GetPairingCachePath())
	if err != nil || creds == nil || creds.McpToken == "" {
		t.Fatalf("missing local pairing cache: %v", err)
	}
	routerBase := RouterBaseURL(creds.RouterIP, creds.RouterPort)

	fetchTraceViaSlot := func(slotID string) string {
		bridge, err := StartWorkspaceBridgeProxy(
			"live-"+slotID,
			func() string { return slotID },
			func() (string, string) { return routerBase, creds.McpToken },
		)
		if err != nil {
			t.Fatalf("StartWorkspaceBridgeProxy(%s): %v", slotID, err)
		}
		defer bridge.Close()

		pURL, _ := url.Parse("http://" + bridge.Addr())
		cli := &http.Client{
			Timeout:   15 * time.Second,
			Transport: &http.Transport{Proxy: http.ProxyURL(pURL)},
		}
		resp, err := cli.Get("https://chatgpt.com/cdn-cgi/trace")
		if err != nil {
			t.Fatalf("HTTPS GET via %s bridge (%s) failed: %v", slotID, bridge.Addr(), err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var ipLine, locLine string
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "ip=") {
				ipLine = line
			} else if strings.HasPrefix(line, "loc=") {
				locLine = line
			}
		}
		return fmt.Sprintf("%s (%s)", ipLine, locLine)
	}

	outSlot13 := fetchTraceViaSlot("slot_13")
	outSlot12 := fetchTraceViaSlot("slot_12")
	t.Logf("Live slot_13 (usa01) HTTPS trace: %s", outSlot13)
	t.Logf("Live slot_12 (kk)    HTTPS trace: %s", outSlot12)
	if !strings.Contains(outSlot13, "ip=") || !strings.Contains(outSlot12, "ip=") || outSlot13 == outSlot12 {
		t.Fatalf("expected two distinct real overseas exit IPs across slot_13 and slot_12, got %q vs %q", outSlot13, outSlot12)
	}
}
