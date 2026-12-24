package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type v1145MockSSHRunner struct {
	runFn func(cmd string) (string, string, error)
}

func (r *v1145MockSSHRunner) Run(ctx context.Context, cmd string) (string, string, error) {
	if r.runFn != nil {
		return r.runFn(cmd)
	}
	return "", "", nil
}

func (r *v1145MockSSHRunner) Close() error { return nil }

func TestV1145VersionAndUXAssets(t *testing.T) {
	if AppVersion != "1.14.7" {
		t.Fatalf("expected AppVersion 1.14.7, got %q", AppVersion)
	}

	for _, want := range []string{
		`v1.14.7 · CairnOS`,
		`id="btnVPSDeployModeTunnel"`,
		`id="btnVPSDeployModeEgress"`,
		`id="btnWizVpsModeTunnel"`,
		`id="btnWizVpsModeEgress"`,
		`id="vpsCollapseBar"`,
		`id="btnVPSExpandForm"`,
		`id="vpsFormCollapsible"`,
		`EasyTier 加密隧道（推荐）`,
		`标准 HTTPS 固定出口`,
		`接入另一台云服务器 ▾`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Errorf("panelBodyHTML missing v1.14.5 element %q", want)
		}
	}

	for _, want := range []string{
		`.vps-collapse-bar`,
		`.vps-deploy-mode-seg`,
	} {
		if !strings.Contains(panelHeadCSS, want) {
			t.Errorf("panelHeadCSS missing v1.14.5 style %q", want)
		}
	}

	for _, want := range []string{
		`var vpsDeployMode = 'tunnel'`,
		`var wizVpsDeployMode = 'tunnel'`,
		`function sanitizeNonPasswordInput(`,
		`function bindInputSanitizer(`,
		`function setVPSDeployMode(`,
		`function setWizVpsDeployMode(`,
		`function setVPSFormCollapsed(`,
		`setHint($('vpsOnboardHint'), '', '');`,
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Errorf("panelScriptHTML missing v1.14.5 hook %q", want)
		}
	}
}

func TestV1145InputWhitespaceSanitizationAndDefaultTunnelMode(t *testing.T) {
	// Default mode is "tunnel" when omitted.
	p, err := validateVPSStartRequest(OnboardVPSStartRequest{
		Host:      "  198.51. 100.10 \t\n",
		Username:  "  root  ",
		Password:  "  Pass With Spaces  ",
		SlotLabel: "  US-Node-01  ",
	})
	if err != nil {
		t.Fatalf("validateVPSStartRequest failed: %v", err)
	}
	if p.Host != "198.51.100.10" {
		t.Fatalf("expected stripped host 198.51.100.10, got %q", p.Host)
	}
	if p.Username != "root" {
		t.Fatalf("expected trimmed username root, got %q", p.Username)
	}
	if p.SlotLabel != "US-Node-01" {
		t.Fatalf("expected trimmed slot label US-Node-01, got %q", p.SlotLabel)
	}
	if p.Mode != "tunnel" {
		t.Fatalf("expected default mode 'tunnel', got %q", p.Mode)
	}

	// Explicit egress mode still works.
	pEgress, err := validateVPSStartRequest(OnboardVPSStartRequest{
		Host:     "198.51.100.11",
		Password: "secret",
		Mode:     " egress ",
	})
	if err != nil {
		t.Fatalf("validateVPSStartRequest egress failed: %v", err)
	}
	if pEgress.Mode != "egress" {
		t.Fatalf("expected explicit mode 'egress', got %q", pEgress.Mode)
	}
}

func TestV1145VPSDefaultTunnelModeEndToEndAndZeroSecretLeak(t *testing.T) {
	const (
		sshPass   = "TunSSH#Pass99"
		routerTok = "cairn_mcp_tok_v1145_tunnel"
		diagCode  = "CRNV-20261223-TUN1"
	)

	var (
		mu              sync.Mutex
		sshCmds         []string
		capturedNetName string
		capturedSecret  string
		cfgPluginCalled bool
		cfgPluginArgs   map[string]any
		testedSlotID    string
		boundSlotID     string
	)

	mockRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/license/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "license_state": "active"})
			return
		case "/api/ext/exit-profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                true,
				"ready":             true,
				"fixed_residential": true,
				"slot_id":           "slot_tun_01",
				"slot_label":        "US-Tunnel-01",
				"exit_ip":           "198.51.100.88",
				"country_name":      "United States",
				"city":              "Los Angeles",
				"iana_timezone":     "America/Los_Angeles",
			})
			return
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
			case "manage_remote_lan":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok":        true,
							"installed": true,
						},
					},
				})
			case "configure_plugin":
				mu.Lock()
				cfgPluginCalled = true
				cfgPluginArgs = rpc.Params.Arguments
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true, "restarted": true},
					},
				})
			case "list_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok": true,
							"proxies": []map[string]any{
								{"slot_id": "slot_tun_01", "server_host": "127.0.0.1", "server_port": 15889},
							},
						},
					},
				})
			case "test_proxies":
				mu.Lock()
				testedSlotID, _ = rpc.Params.Arguments["slot_id"].(string)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			case "list_devices":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"devices": []map[string]any{{"ip": "192.168.123.50"}},
						},
					},
				})
			case "bind_device":
				mu.Lock()
				boundSlotID, _ = rpc.Params.Arguments["slot_id"].(string)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			default:
				t.Errorf("unexpected MCP tool call: %s", rpc.Params.Name)
			}
		}
	}))
	defer mockRouter.Close()

	runner := &v1145MockSSHRunner{
		runFn: func(cmd string) (string, string, error) {
			mu.Lock()
			sshCmds = append(sshCmds, cmd)
			mu.Unlock()
			switch {
			case strings.Contains(cmd, "curl -fsSL"):
				return "", "", nil
			case strings.Contains(cmd, "--check-only"):
				return fmt.Sprintf(`JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"%s","public_ip":"198.51.100.88","country":"US","city":"Los Angeles","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40.5,"port_443_free":false}`+"\n", diagCode), "", nil
			case strings.Contains(cmd, "--mode tunnel"):
				// Extract --network-name and --network-secret to verify real setup.sh contract.
				if idx := strings.Index(cmd, "--network-name '"); idx >= 0 {
					rest := cmd[idx+len("--network-name '"):]
					if end := strings.Index(rest, "'"); end > 0 {
						mu.Lock()
						capturedNetName = rest[:end]
						mu.Unlock()
					}
				}
				if idx := strings.Index(cmd, "--network-secret '"); idx >= 0 {
					rest := cmd[idx+len("--network-secret '"):]
					if end := strings.Index(rest, "'"); end > 0 {
						mu.Lock()
						capturedSecret = rest[:end]
						mu.Unlock()
					}
				}
				return fmt.Sprintf(`JSON_REPORT={"mode":"tunnel","ok":true,"diag_code":"%s","public_ip":"198.51.100.88","tunnel":{"ok":true,"service":"active","port":11010,"rpc_port":15888,"tcp_listen":true,"udp_listen":true,"rpc_listen":true,"mesh_ip":"10.144.144.10","peer_uris":"udp://198.51.100.88:11010,tcp://198.51.100.88:11010","bbr":true,"compression":"none","exit_node":true,"retired_legacy_443":false,"public_ip":"198.51.100.88"}}`+"\n", diagCode), "", nil
			default:
				return "", "", fmt.Errorf("unexpected ssh cmd: %s", cmd)
			}
		},
	}

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return runner, nil
		},
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  mockRouter.URL,
				McpURL:   mockRouter.URL + "/mcp",
				Token:    routerTok,
				RouterIP: "192.168.123.1",
			}, nil
		},
		detectLocalLANIP: func(routerIP string) string { return "192.168.123.50" },
		exitProfileRetry: 10 * time.Millisecond,
	})

	// Omit Mode to verify default is "tunnel" and port_443_free=false does NOT block tunnel mode.
	_, already, err := eng.Start(OnboardVPSStartRequest{
		Host:      "198.51.100.88",
		Password:  sshPass,
		SlotLabel: "US-Tunnel-01",
	})
	if err != nil || already {
		t.Fatalf("Start failed: already=%v err=%v", already, err)
	}

	var final OnboardVPSStatus
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		final = eng.Status()
		if final.State == vpsWizardStateDone || final.State == vpsWizardStateError {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.State != vpsWizardStateDone || final.ProgressPct != 100 {
		t.Fatalf("expected tunnel onboarding done 100%%, got state=%q pct=%d msg=%q detail=%q", final.State, final.ProgressPct, final.Message, final.ErrorDetail)
	}

	mu.Lock()
	defer mu.Unlock()
	if !strings.HasPrefix(capturedNetName, "cairn-tun-") || len(capturedSecret) < 16 {
		t.Fatalf("expected real setup.sh --network-name/--network-secret args, got name=%q secretLen=%d", capturedNetName, len(capturedSecret))
	}
	if !cfgPluginCalled {
		t.Fatalf("expected configure_plugin(native-remote-lan) to be called")
	}
	if pid, _ := cfgPluginArgs["plugin_id"].(string); pid != "native-remote-lan" {
		t.Fatalf("expected plugin_id=native-remote-lan, got %q", pid)
	}
	cfgMap, _ := cfgPluginArgs["config"].(map[string]any)
	if _, hasUnknownEnabled := cfgMap["enabled"]; hasUnknownEnabled {
		t.Fatalf("native-remote-lan schema has no 'enabled' field, must not pass it: %+v", cfgMap)
	}
	if cfgMap["peer_uri"] != "udp://198.51.100.88:11010,tcp://198.51.100.88:11010" ||
		cfgMap["exit_node_ip"] != "10.144.144.10" ||
		cfgMap["egress_enabled"] != true ||
		cfgMap["auto_public_relay"] != false {
		t.Fatalf("unexpected native-remote-lan config: %+v", cfgMap)
	}
	if testedSlotID != "slot_tun_01" || boundSlotID != "slot_tun_01" {
		t.Fatalf("expected test & bind on slot_tun_01, got tested=%q bound=%q", testedSlotID, boundSlotID)
	}

	// Ensure zero secret leakage in serialized status/logs.
	rawStatus, _ := json.Marshal(final)
	statusStr := string(rawStatus)
	for _, sec := range []string{sshPass, routerTok, capturedSecret} {
		if sec != "" && strings.Contains(statusStr, sec) {
			t.Fatalf("secret leaked into OnboardVPSStatus: %q", sec)
		}
	}
}

func TestV1145ForceReinstallReplacesDuplicateSlotAndDeduplicatesErrors(t *testing.T) {
	// 1. humanizeVPSDeployFailure on io.EOF must NOT blame root privileges.
	eofMsg := humanizeVPSDeployFailure(setupJSONReport{}, io.EOF, "", nil)
	if !strings.Contains(eofMsg, "意外断开") || strings.Contains(eofMsg, "root 权限") {
		t.Fatalf("unexpected EOF deploy failure message: %q", eofMsg)
	}
	wrapEOFMsg := humanizeVPSDeployFailure(setupJSONReport{}, fmt.Errorf("read: %w", io.ErrUnexpectedEOF), "", nil)
	if !strings.Contains(wrapEOFMsg, "意外断开") || strings.Contains(wrapEOFMsg, "root 权限") {
		t.Fatalf("unexpected wrapped EOF deploy failure message: %q", wrapEOFMsg)
	}

	// 2. ForceReinstall duplicate IP auto-replacement via list_proxies -> delete_proxy -> retry import_proxies.
	var (
		mu             sync.Mutex
		importAttempts int
		deletedSlotID  string
	)
	transitPayload := `{"v":1,"label":"US-VPS","protocol":"https","address":"198.51.100.44","port":443,"username":"u1","password":"P@ss#12345","tls_pin_sha256":"` + strings.Repeat("a", 64) + `"}`
	transitURI := "cairntransit://v1/" + base64.RawURLEncoding.EncodeToString([]byte(transitPayload))

	mockRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/license/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "license_state": "active"})
		case "/api/ext/exit-profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":                true,
				"ready":             true,
				"fixed_residential": true,
				"slot_id":           "slot_new_02",
				"slot_label":        "US-VPS",
				"exit_ip":           "198.51.100.44",
				"country_name":      "United States",
				"city":              "San Jose",
				"iana_timezone":     "America/Los_Angeles",
			})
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
			case "import_proxies":
				mu.Lock()
				importAttempts++
				att := importAttempts
				mu.Unlock()
				if att == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result": map[string]any{
							"isError": true,
							"content": []map[string]any{
								{"type": "text", "text": `{"error":"全部 1 条代理 IP 均已存在，已拦截重复导入：198.51.100.44:443(与slot_old_01重复)"}`},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok": true,
							"new_proxies": []map[string]any{
								{"slot_id": "slot_new_02"},
							},
						},
					},
				})
			case "list_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok": true,
							"proxies": []map[string]any{
								{"slot_id": "slot_old_01", "server_host": "198.51.100.44", "server_port": 443},
							},
						},
					},
				})
			case "delete_proxy":
				mu.Lock()
				deletedSlotID, _ = rpc.Params.Arguments["slot_id"].(string)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			case "test_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			case "list_devices":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"devices": []map[string]any{{"ip": "192.168.123.60"}},
						},
					},
				})
			case "bind_device":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
				})
			}
		}
	}))
	defer mockRouter.Close()

	runner := &v1145MockSSHRunner{
		runFn: func(cmd string) (string, string, error) {
			switch {
			case strings.Contains(cmd, "curl -fsSL"):
				return "", "", nil
			case strings.Contains(cmd, "--check-only"):
				return `JSON_REPORT={"mode":"check-only","ok":true,"public_ip":"198.51.100.44","country":"US","city":"San Jose","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":true}` + "\n", "", nil
			case strings.Contains(cmd, "--mode egress"):
				return `JSON_REPORT={"mode":"egress","ok":true,"egress":{"ok":true,"port":443,"cred_file":"/etc/cairn-egress/import-uri.txt"}}` + "\n", "", nil
			case strings.Contains(cmd, "cat '/etc/cairn-egress/import-uri.txt'"):
				return transitURI + "\n", "", nil
			default:
				return "", "", nil
			}
		},
	}

	eng := newOnboardVPSWizardEngineWithDeps(onboardVPSWizardDeps{
		dialSSH: func(ctx context.Context, host string, port int, username, authType string, password, privateKey []byte) (vpsSSHRunner, error) {
			return runner, nil
		},
		getRouterConn: func() (vpsRouterConnInfo, error) {
			return vpsRouterConnInfo{
				BaseURL:  mockRouter.URL,
				McpURL:   mockRouter.URL + "/mcp",
				Token:    "tok_dup_test",
				RouterIP: "192.168.123.1",
			}, nil
		},
		detectLocalLANIP: func(routerIP string) string { return "192.168.123.60" },
		exitProfileRetry: 10 * time.Millisecond,
	})

	_, _, err := eng.Start(OnboardVPSStartRequest{
		Host:           "198.51.100.44",
		Password:       "rootpass",
		Mode:           "egress",
		SlotLabel:      "US-VPS",
		ForceReinstall: true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	var final OnboardVPSStatus
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		final = eng.Status()
		if final.State == vpsWizardStateDone || final.State == vpsWizardStateError {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.State != vpsWizardStateDone {
		t.Fatalf("expected ForceReinstall duplicate replacement to succeed, got state=%q msg=%q", final.State, final.Message)
	}
	mu.Lock()
	if deletedSlotID != "slot_old_01" || importAttempts != 2 {
		mu.Unlock()
		t.Fatalf("expected delete_proxy(slot_old_01) and 2 import attempts, got deleted=%q attempts=%d", deletedSlotID, importAttempts)
	}
	mu.Unlock()

	// 3. Verify Step 3 failure message is NOT duplicated.
	if cleaned := cleanMCPToolErrorText("import_proxies", errors.New("路由器 MCP import_proxies 执行失败：全部 1 条代理 IP 均已存在")); strings.Contains(cleaned, "路由器 MCP import_proxies 执行失败") {
		t.Fatalf("cleanMCPToolErrorText failed to strip duplicate prefix: %q", cleaned)
	}
}

func TestV1145AutoMigrateRouterIPAndBrowserInheritRefresh(t *testing.T) {
	const (
		oldIP      = "192.168.1.1"
		newIP      = "192.168.123.1"
		strangerIP = "192.168.88.1"
		validTok   = "cairn_mcp_tok_v1145_migrate"
	)

	tmpDir := t.TempDir()
	cachePath := filepath.Join(tmpDir, "pairing.json")
	settingsPath := filepath.Join(tmpDir, "settings.json")

	// Mock new router endpoint for /api/pairing/inherit-ext
	newRouterSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/pairing/inherit-ext" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"ext_token": "ext_tok_v1145_fresh",
				"router_ip": oldIP, // Even if router echoes stale IP, desktop helper must return live migrated IP!
				"role":      "admin",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer newRouterSrv.Close()

	// Case A: Non-loopback BusURL migrates along with RouterIP & McpURL; stranger router is rejected.
	app := &AppController{
		routerIP:              oldIP,
		routerPort:            80,
		clientName:            "Test-PC",
		cachePath:             cachePath,
		settingsPath:          settingsPath,
		routerMigrateCooldown: time.Millisecond,
		creds: &PairingCache{
			RouterIP:   oldIP,
			RouterPort: 80,
			McpToken:   validTok,
			McpURL:     "http://192.168.1.1/mcp",
			BusURL:     "http://192.168.1.1/api/bus",
		},
		savedRouters: []SavedRouterProfile{
			{
				ID:         SavedRouterID(oldIP, 80),
				Name:       "CairnOS (192.168.1.1)",
				RouterIP:   oldIP,
				RouterPort: 80,
				McpToken:   validTok,
				McpURL:     "http://192.168.1.1/mcp",
				BusURL:     "http://192.168.1.1/api/bus",
			},
		},
	}

	// Step 1: Stranger router ONLY -> must NOT migrate!
	app.routerDiscoverFn = func(ctx context.Context) []DiscoveredRouter {
		return []DiscoveredRouter{{IP: strangerIP, Port: 80, LatencyMs: 2}}
	}
	app.routerVerifyTokenFn = func(ctx context.Context, routerIP string, routerPort int, token string) bool {
		return routerIP == newIP && token == validTok
	}
	migrated, gotIP, err := app.TryAutoMigrateRouterIP(context.Background(), true)
	if err != nil || migrated || gotIP != "" {
		t.Fatalf("expected stranger router rejected, got migrated=%v ip=%q err=%v", migrated, gotIP, err)
	}
	if app.routerIP != oldIP {
		t.Fatalf("routerIP must remain %s when only stranger found, got %s", oldIP, app.routerIP)
	}

	// Step 2: Stranger + real migrated router -> skips stranger, migrates to newIP!
	app.routerDiscoverFn = func(ctx context.Context) []DiscoveredRouter {
		return []DiscoveredRouter{
			{IP: strangerIP, Port: 80, LatencyMs: 1},
			{IP: newIP, Port: 80, LatencyMs: 3},
		}
	}
	migrated, gotIP, err = app.TryAutoMigrateRouterIP(context.Background(), true)
	if err != nil || !migrated || gotIP != newIP {
		t.Fatalf("expected migration to %s, got migrated=%v ip=%q err=%v", newIP, migrated, gotIP, err)
	}
	snapIP, snapPort, snapCreds := app.getRouterConnSnapshot()
	if snapIP != newIP || snapPort != 80 || snapCreds == nil ||
		snapCreds.RouterIP != newIP ||
		snapCreds.McpURL != "http://192.168.123.1/mcp" ||
		snapCreds.BusURL != "http://192.168.123.1/api/bus" {
		t.Fatalf("unexpected migrated snapshot: ip=%s port=%d creds=%+v", snapIP, snapPort, snapCreds)
	}
	// Verify persisted pairing.json updated.
	persisted, pErr := ReadPairingCacheAt(cachePath)
	if pErr != nil || persisted == nil || persisted.RouterIP != newIP || persisted.McpURL != "http://192.168.123.1/mcp" {
		t.Fatalf("expected pairing.json migrated to %s, got %+v err=%v", newIP, persisted, pErr)
	}

	// Verify /api/local/status returns the latest migrated router_ip & router_origin.
	wp := &WebPanelServer{app: app}
	reqSt := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18619/api/local/status", nil)
	reqSt.RemoteAddr = "127.0.0.1:54321"
	reqSt.Host = "127.0.0.1:18619"
	reqSt.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	recSt := httptest.NewRecorder()
	wp.handleLocalStatus(recSt, reqSt)
	if recSt.Code != http.StatusOK {
		t.Fatalf("handleLocalStatus status=%d body=%s", recSt.Code, recSt.Body.String())
	}
	var stBody map[string]any
	_ = json.Unmarshal(recSt.Body.Bytes(), &stBody)
	if stBody["router_ip"] != newIP || stBody["router_origin"] != "http://192.168.123.1" {
		t.Fatalf("expected /api/local/status to return migrated router %s, got %+v", newIP, stBody)
	}

	// Verify /api/local/pairing/inherit-ext returns the latest migrated router_ip & router_origin.
	bridge := NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		ip, port, creds := app.getRouterConnSnapshot()
		return &RouterClient{
			RouterIP:   ip,
			RouterPort: port,
			BaseURL:    newRouterSrv.URL,
			HTTP:       newRouterSrv.Client(),
		}, creds.McpToken, ip, port, nil
	})
	SetExtTrustBridge(app, bridge)
	reqInh := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18619/api/local/pairing/inherit-ext", bytes.NewReader([]byte(`{"client_name":"AI浏览器助手"}`)))
	reqInh.RemoteAddr = "127.0.0.1:54322"
	reqInh.Host = "127.0.0.1:18619"
	reqInh.Header.Set("Origin", OfficialBrowserExtensionOrigin)
	recInh := httptest.NewRecorder()
	wp.handleLocalPairingInheritExt(recInh, reqInh)
	if recInh.Code != http.StatusOK {
		t.Fatalf("handleLocalPairingInheritExt status=%d body=%s", recInh.Code, recInh.Body.String())
	}
	var inhBody map[string]any
	_ = json.Unmarshal(recInh.Body.Bytes(), &inhBody)
	if inhBody["router_ip"] != newIP || inhBody["router_origin"] != "http://192.168.123.1" || inhBody["ext_token"] != "ext_tok_v1145_fresh" {
		t.Fatalf("expected /api/local/pairing/inherit-ext to return migrated router %s, got %+v", newIP, inhBody)
	}

	// Case B: Loopback BusURL MUST be preserved untouched during migration!
	appLoop := &AppController{
		routerIP:              oldIP,
		routerPort:            80,
		cachePath:             filepath.Join(tmpDir, "pairing_loop.json"),
		settingsPath:          filepath.Join(tmpDir, "settings_loop.json"),
		routerMigrateCooldown: time.Millisecond,
		creds: &PairingCache{
			RouterIP:   oldIP,
			RouterPort: 80,
			McpToken:   validTok,
			McpURL:     "http://192.168.1.1/mcp",
			BusURL:     "http://127.0.0.1:18080/api/bus",
		},
		routerDiscoverFn: func(ctx context.Context) []DiscoveredRouter {
			return []DiscoveredRouter{{IP: newIP, Port: 80, LatencyMs: 2}}
		},
		routerVerifyTokenFn: func(ctx context.Context, routerIP string, routerPort int, token string) bool {
			return routerIP == newIP && token == validTok
		},
	}
	migratedLoop, _, errLoop := appLoop.TryAutoMigrateRouterIP(context.Background(), true)
	if errLoop != nil || !migratedLoop {
		t.Fatalf("expected loopback migration to succeed, got migrated=%v err=%v", migratedLoop, errLoop)
	}
	_, _, loopCreds := appLoop.getRouterConnSnapshot()
	if loopCreds.RouterIP != newIP || loopCreds.McpURL != "http://192.168.123.1/mcp" || loopCreds.BusURL != "http://127.0.0.1:18080/api/bus" {
		t.Fatalf("expected loopback BusURL preserved, got %+v", loopCreds)
	}
}

func TestV1145VerifyPairedRouterTokenRejectsStrangerAndCaptivePortal(t *testing.T) {
	const goodTok = "cairn_mcp_tok_real_router"

	// 1. Stranger CairnOS router: /api/ext/ping returns 200 (unauth), /mcp returns 401.
	stranger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ext/ping" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "product": "cairn"})
			return
		}
		if r.URL.Path == "/mcp" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stranger.Close()
	if verifyPairedRouterTokenAtURL(context.Background(), stranger.Client(), stranger.URL+"/mcp", goodTok) {
		t.Fatalf("stranger router returning 401 on /mcp MUST be rejected even if /api/ext/ping is 200")
	}

	// 2. Captive portal returning 200 HTML on /mcp MUST be rejected.
	portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>Login Portal</body></html>"))
	}))
	defer portal.Close()
	if verifyPairedRouterTokenAtURL(context.Background(), portal.Client(), portal.URL+"/mcp", goodTok) {
		t.Fatalf("captive portal returning 200 HTML MUST be rejected")
	}

	// 3. Real paired router returning 200 JSON-RPC 2.0 on matching Bearer token MUST pass.
	realRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodTok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"result":  map[string]any{"structuredContent": map[string]any{"ok": true}},
		})
	}))
	defer realRouter.Close()
	if !verifyPairedRouterTokenAtURL(context.Background(), realRouter.Client(), realRouter.URL+"/mcp", goodTok) {
		t.Fatalf("real paired router with matching Bearer token MUST pass verification")
	}
	if verifyPairedRouterTokenAtURL(context.Background(), realRouter.Client(), realRouter.URL+"/mcp", "wrong_token") {
		t.Fatalf("wrong Bearer token MUST be rejected")
	}
}

