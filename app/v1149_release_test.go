package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestV1149VPSSSHCredCacheSlidingTTLAndSharing(t *testing.T) {
	cur := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cache := newVPSSSHCredCache(func() time.Time { return cur })

	cache.Put("198.51.100.10", 2222, "root", []byte("SuperSecret!123"))
	if !cache.HasAny() {
		t.Fatalf("expected cache.HasAny() == true after Put")
	}
	targets := cache.ListTargets()
	if len(targets) != 1 || targets[0].Host != "198.51.100.10" || targets[0].Port != 2222 || targets[0].Username != "root" {
		t.Fatalf("unexpected ListTargets: %+v", targets)
	}
	// Ensure serialized target metadata never leaks password.
	rawJSON, _ := json.Marshal(targets)
	if strings.Contains(string(rawJSON), "SuperSecret") {
		t.Fatalf("ListTargets JSON leaked password: %s", string(rawJSON))
	}

	// Advance 90 minutes (< 2h TTL): Peek must hit and renew TTL by another 2h.
	cur = cur.Add(90 * time.Minute)
	h, p, u, pw, ok := cache.Peek("198.51.100.10", 2222, "root")
	if !ok || h != "198.51.100.10" || p != 2222 || u != "root" || string(pw) != "SuperSecret!123" {
		t.Fatalf("expected Peek hit at 90m, got ok=%v h=%q p=%d u=%q", ok, h, p, u)
	}
	zeroBytes(pw)

	// Advance another 90 minutes (total 180m since Put, 90m since Peek): must STILL hit due to sliding renewal!
	cur = cur.Add(90 * time.Minute)
	_, _, _, pw2, ok := cache.Peek("198.51.100.10", 2222, "root")
	if !ok || string(pw2) != "SuperSecret!123" {
		t.Fatalf("expected sliding TTL renewal to keep entry alive at +90m after Peek")
	}
	zeroBytes(pw2)

	// Advance 121 minutes without use (> 2h TTL): must expire and be purged.
	cur = cur.Add(121 * time.Minute)
	if cache.HasAny() {
		t.Fatalf("expected entry to expire after 2h inactivity")
	}
	if _, _, _, _, ok := cache.Peek("198.51.100.10", 2222, "root"); ok {
		t.Fatalf("expected expired entry Peek to fail")
	}
}

type v1149FakeSSHRunner struct {
	onRun func(cmd string) (string, string, error)
}

func (f *v1149FakeSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	if f.onRun != nil {
		return f.onRun(cmd)
	}
	return "", "", nil
}

func (f *v1149FakeSSHRunner) Close() error { return nil }

func TestV1149ComputeDeployReusesSharedSSHCredCacheAndEnablesAIServiceMasterSwitch(t *testing.T) {
	var (
		mu              sync.Mutex
		configuredCalls []map[string]any
		dialedPassword  string
	)

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			var rpc struct {
				ID     any `json:"id"`
				Params struct {
					Name      string         `json:"name"`
					Arguments map[string]any `json:"arguments"`
				} `json:"params"`
			}
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			switch rpc.Params.Name {
			case "list_plugins":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"plugins": []map[string]any{
								{"plugin_id": "ai-service", "running": true},
							},
						},
					},
				})
			case "get_plugin_config_schema":
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"plugin_id": "ai-service",
							"config":    map[string]any{"enabled": false},
						},
					},
				})
			case "configure_plugin":
				mu.Lock()
				configuredCalls = append(configuredCalls, rpc.Params.Arguments)
				mu.Unlock()
				writeJSON(w, http.StatusOK, map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true},
					},
				})
			default:
				writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": rpc.ID, "result": map[string]any{}})
			}
		case "/api/ai-bus/status":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true,
				"nodes": []map[string]any{
					{"node_id": "node-1", "device_name": "US-Node", "os": "linux", "online": true},
				},
			})
		case "/api/ai-bus/compute-node/linux-onboarding":
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                         true,
				"pair_code":                  "PAIR-1234",
				"router_url":                 "http://10.126.126.1",
				"install_script_url":         "https://raw.githubusercontent.com/getcairnos/desktop/main/scripts/install-compute-agent.sh",
				"install_script_fallback_url": "https://cairnos-1251061640.cos.ap-guangzhou.myqcloud.com/apps/install-compute-agent.sh",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer routerSrv.Close()

	sharedCache := newVPSSSHCredCache(time.Now)
	sharedCache.Put("198.51.100.88", 22, "root", []byte("SharedMemoryPW#9"))

	eng := newComputeNodeVPSDeployEngineWithDeps(computeNodeVPSDeployDeps{
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL: routerSrv.URL,
				McpURL:  routerSrv.URL + "/mcp",
				Token:   "tok-test",
			}, nil
		},
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			mu.Lock()
			dialedPassword = string(password)
			mu.Unlock()
			return &v1149FakeSSHRunner{
				onRun: func(cmd string) (string, string, error) {
					if strings.Contains(cmd, "uname -s") {
						return "OS=Linux\nARCH=x86_64\nMEM_KB=2048000\nSWAP_KB=0\n", "", nil
					}
					return "ok", "", nil
				},
			}, nil
		},
		statusPollMax:     1,
		statusPollStep:    10 * time.Millisecond,
		allowLoopbackHTTP: true,
	})
	eng.SetCredCache(sharedCache)

	// Start with EMPTY password: must seamlessly reuse shared memory credential!
	_, _, err := eng.Start(ComputeNodeVPSStartRequest{
		Host:     "198.51.100.88",
		Port:     22,
		Username: "root",
		Password: "",
	})
	if err != nil {
		t.Fatalf("expected Start with empty password to reuse shared SSH cache, got err: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := eng.Status()
		if st.State == computeVPSStateDone || st.State == computeVPSStateError {
			if st.State != computeVPSStateDone {
				t.Fatalf("expected deploy done, got state=%s err=%s detail=%s", st.State, st.Message, st.ErrorDetail)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	gotPW := dialedPassword
	calls := append([]map[string]any(nil), configuredCalls...)
	mu.Unlock()

	if gotPW != "SharedMemoryPW#9" {
		t.Fatalf("expected dialSSH to receive cached password, got %q", gotPW)
	}
	if len(calls) != 1 {
		t.Fatalf("expected 1 configure_plugin call to enable ai-service master switch, got %d", len(calls))
	}
	if calls[0]["plugin_id"] != "ai-service" {
		t.Fatalf("expected plugin_id=ai-service, got %v", calls[0]["plugin_id"])
	}
	cfgObj, _ := calls[0]["config"].(map[string]any)
	if cfgObj["enabled"] != true {
		t.Fatalf("expected configure_plugin config.enabled=true, got %#v", cfgObj)
	}
}

func TestV1149GeminiVerifyCommandEnsuresSettingsJSON(t *testing.T) {
	cmd, err := buildComputeVPSAuthVerifyCommand("root", "gemini", 120)
	if err != nil {
		t.Fatalf("buildComputeVPSAuthVerifyCommand: %v", err)
	}
	for _, needle := range []string{
		"/root/.gemini/oauth_creds.json",
		"/root/.gemini/settings.json",
		"oauth-personal",
		"selectedType",
	} {
		if !strings.Contains(cmd, needle) {
			t.Fatalf("expected Gemini verify command to contain %q, got: %s", needle, cmd)
		}
	}
}

func TestV1149UIAndCopyInvariants(t *testing.T) {
	if AppVersion != "1.14.9" {
		t.Fatalf("expected AppVersion=1.14.9, got %q", AppVersion)
	}

	// Item 4, 5, 6, 7, 8, 9 HTML/CSS/JS markers
	htmlMarkers := []string{
		`id="btnTopbarBack"`,
		`id="btnFooterCopyRouterPass"`,
		`id="btnComputeVPSAuthCopyURL"`,
		`id="computeVPSAuthCopyNote"`,
		`id="computeVPSAuthReqNote"`,
		`Claude Code 需 Pro/Max 会员 · Codex 需实体海外手机验证+Plus/Pro · Gemini 需美区等支持地区 Google 账号`,
		`id="computeVPSCachedCredNote"`,
		`在云主机安装 AI CLI（Claude Code / Codex / Gemini CLI）`,
		`v1.14.9 · CairnOS`,
	}
	for _, m := range htmlMarkers {
		if !strings.Contains(panelBodyHTML, m) {
			t.Errorf("panelBodyHTML missing v1.14.9 marker %q", m)
		}
	}

	cssMarkers := []string{
		`.topbar-back-btn`,
		`font-size: 14px;`,
		`font-weight: 600;`,
		`font-weight: 700;`,
		`font-size: 13.5px;`,
		`line-height: 1.6;`,
		`.compute-vps-auth-req-note`,
		`.compute-vps-auth-copy-note`,
		`.compute-vps-cached-cred-note`,
	}
	for _, m := range cssMarkers {
		if !strings.Contains(panelHeadCSS, m) {
			t.Errorf("panelHeadCSS missing v1.14.9 marker %q", m)
		}
	}

	jsMarkers := []string{
		`navHistoryStack`,
		`navigateBackInApp`,
		`ArrowLeft`,
		`copy_router_password`,
		`btnComputeVPSAuthCopyURL`,
		`cached_ssh_targets`,
	}
	for _, m := range jsMarkers {
		if !strings.Contains(panelScriptHTML, m) {
			t.Errorf("panelScriptHTML missing v1.14.9 marker %q", m)
		}
	}

	// Item 10: removed TFTP switch/router cable clause
	if strings.Contains(panelScriptHTML, `若曾借用交换机/主路由请拔下连接主路由的网线`) {
		t.Errorf("panelScriptHTML still contains removed TFTP switch/router cable hint")
	}

	// Item 10: production COS bucket migration
	for name, val := range map[string]string{
		"DefaultCOSLatestJSONURL":                   DefaultCOSLatestJSONURL,
		"DefaultCOSDesktopBaseURL":                  DefaultCOSDesktopBaseURL,
		"DefaultExtensionCOSManifestURL":            DefaultExtensionCOSManifestURL,
		"DefaultOnboardFirmwareManifestURL":         DefaultOnboardFirmwareManifestURL,
		"vpsSetupScriptCOSURL":                      vpsSetupScriptCOSURL,
		"computeVPSDefaultInstallScriptFallbackURL": computeVPSDefaultInstallScriptFallbackURL,
		"defaultAssistantKBCOSURL":                  defaultAssistantKBCOSURL,
	} {
		if strings.Contains(val, "cairn-test-1251061640") {
			t.Errorf("%s still points to old test bucket: %s", name, val)
		}
		if !strings.Contains(val, "cairnos-1251061640") {
			t.Errorf("%s should point to production bucket cairnos-1251061640: %s", name, val)
		}
	}
}

func TestV1149L0CopyRouterPasswordIntents(t *testing.T) {
	store := NewAssistantKBStore(t.TempDir(), nil)
	eng := NewAssistantEngine(store, nil, nil)
	for _, q := range []string{"路由器密码", "管理密码", "后台密码", "忘记密码"} {
		resp := eng.Query(context.Background(), q)
		if resp.Tier != "L0" || resp.UIAction != "copy_router_password" {
			t.Errorf("query %q: got tier=%q action=%q, want L0 + copy_router_password", q, resp.Tier, resp.UIAction)
		}
	}
}
