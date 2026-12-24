package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestV1146VersionAndBadge(t *testing.T) {
	if AppVersion != "1.14.8" {
		t.Fatalf("expected AppVersion 1.14.8, got %q", AppVersion)
	}
	if !strings.Contains(panelBodyHTML, `v1.14.8 · CairnOS`) {
		t.Fatalf("panelBodyHTML missing v1.14.8 · CairnOS badge")
	}
}

func TestV1146TunnelConfigurePluginStrictSchemaStartsStoppedPluginAndPollsSlotReady(t *testing.T) {
	const (
		sshPass   = "TunV1146#Pass01"
		routerTok = "cairn_mcp_tok_v1146_poll"
		diagCode  = "CRNV-20261224-T146"
	)

	var (
		mu              sync.Mutex
		cfgPluginArgs   map[string]any
		startPluginHits int
		listProxiesHits int
		importHits      int
		testedSlotID    string
		boundSlotID     string
	)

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
				"slot_id":           vpsTunnelPinnedSlotID,
				"slot_label":        "US-Tunnel-Poll",
				"exit_ip":           "198.51.100.91",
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
			case "manage_remote_lan":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true, "installed": true},
					},
				})
			case "configure_plugin":
				mu.Lock()
				cfgPluginArgs = rpc.Params.Arguments
				mu.Unlock()
				// Simulate plugin installed but stopped -> restarted=false, plugin.running=false.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok":        true,
							"restarted": false,
							"plugin":    map[string]any{"id": "native-remote-lan", "running": false},
						},
					},
				})
			case "set_plugin_state":
				mu.Lock()
				startPluginHits++
				mu.Unlock()
				if rpc.Params.Arguments["plugin_id"] != "native-remote-lan" || rpc.Params.Arguments["action"] != "start" {
					t.Errorf("unexpected set_plugin_state args: %+v", rpc.Params.Arguments)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true, "action": "start"},
					},
				})
			case "list_proxies":
				mu.Lock()
				listProxiesHits++
				hits := listProxiesHits
				mu.Unlock()
				// Simulate native-remote-lan needing 3 polls before easytier-core exports the pinned loopback slot.
				proxies := []map[string]any{}
				if hits >= 4 {
					proxies = append(proxies, map[string]any{
						"slot_id":     vpsTunnelPinnedSlotID,
						"server_host": "127.0.0.1",
						"server_port": 15889,
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{"ok": true, "proxies": proxies},
					},
				})
			case "import_proxies":
				mu.Lock()
				importHits++
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "拒绝导入保留/内网/组播回环地址"}},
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
							"devices": []map[string]any{{"ip": "192.168.123.60"}},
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
				return fmt.Sprintf(`JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"%s","public_ip":"198.51.100.91","country":"US","city":"San Jose","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":false}`+"\n", diagCode), "", nil
			case strings.Contains(cmd, "--mode tunnel"):
				return fmt.Sprintf(`JSON_REPORT={"mode":"tunnel","ok":true,"diag_code":"%s","public_ip":"198.51.100.91","tunnel":{"ok":true,"service":"active","port":11010,"mesh_ip":"10.144.144.10","peer_uris":"udp://198.51.100.91:11010,tcp://198.51.100.91:11010","public_ip":"198.51.100.91"}}`+"\n", diagCode), "", nil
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
		detectLocalLANIP:          func(routerIP string) string { return "192.168.123.60" },
		exitProfileRetry:          5 * time.Millisecond,
		tunnelSlotPollInterval:    5 * time.Millisecond,
		tunnelSlotPollMaxAttempts: 10,
	})

	_, already, err := eng.Start(OnboardVPSStartRequest{
		Host:      "198.51.100.91",
		Password:  sshPass,
		Mode:      "tunnel",
		SlotLabel: "US-Tunnel-Poll",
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
		time.Sleep(10 * time.Millisecond)
	}
	if final.State != vpsWizardStateDone || final.ProgressPct != 100 {
		t.Fatalf("expected tunnel poll onboarding done 100%%, got state=%q pct=%d errCode=%q msg=%q", final.State, final.ProgressPct, final.ErrorCode, final.Message)
	}

	mu.Lock()
	defer mu.Unlock()
	cfgMap, _ := cfgPluginArgs["config"].(map[string]any)
	// Strictly validate against native-remote-lan/schema.json keys (no unknown "enabled" key).
	allowedSchemaKeys := map[string]bool{
		"auto_public_relay": true,
		"peer_uri":          true,
		"network_name":      true,
		"network_secret":    true,
		"egress_enabled":    true,
		"exit_node_ip":      true,
		"exit_label":        true,
		"extra_exit_nodes":  true,
		"auto_failover":     true,
		"node_ipv4":         true,
		"loopback_port":     true,
		"lan_share_enabled": true,
		"proxy_networks":    true,
		"enable_kcp_proxy":  true,
		"compression":       true,
		"mtu":               true,
		"backup_peers":      true,
		"port_forwards":     true,
	}
	for k := range cfgMap {
		if !allowedSchemaKeys[k] {
			t.Fatalf("configure_plugin passed unknown key %q not in native-remote-lan/schema.json: %+v", k, cfgMap)
		}
	}
	if egressOn, ok := cfgMap["egress_enabled"].(bool); !ok || !egressOn {
		t.Fatalf("expected configure_plugin(native-remote-lan) config.egress_enabled=true, got %+v", cfgMap)
	}
	if startPluginHits != 1 {
		t.Fatalf("expected 1 set_plugin_state(start) call when plugin was stopped, got %d", startPluginHits)
	}
	if listProxiesHits != 4 {
		t.Fatalf("expected 4 list_proxies poll hits, got %d", listProxiesHits)
	}
	if importHits != 0 {
		t.Fatalf("expected 0 import_proxies calls when polled slot appears, got %d", importHits)
	}
	if testedSlotID != vpsTunnelPinnedSlotID || boundSlotID != vpsTunnelPinnedSlotID {
		t.Fatalf("expected test & bind on %s, got tested=%q bound=%q", vpsTunnelPinnedSlotID, testedSlotID, boundSlotID)
	}
}

func TestV1146TunnelImportProxiesRaceRecoversAndExhaustionReportsUnsupported(t *testing.T) {
	runCase := func(t *testing.T, recoverOnLateList bool) (OnboardVPSStatus, int, int) {
		t.Helper()
		var (
			mu         sync.Mutex
			listHits   int
			importHits int
		)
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
					"slot_id":           vpsTunnelPinnedSlotID,
					"slot_label":        "US-Tunnel-Race",
					"exit_ip":           "198.51.100.92",
					"country_name":      "United States",
					"city":              "Dallas",
					"iana_timezone":     "America/Chicago",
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
				case "manage_remote_lan":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result":  map[string]any{"structuredContent": map[string]any{"ok": true, "installed": true}},
					})
				case "configure_plugin":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result":  map[string]any{"structuredContent": map[string]any{"ok": true, "restarted": true}},
					})
				case "list_proxies":
					mu.Lock()
					listHits++
					imp := importHits
					mu.Unlock()
					proxies := []map[string]any{}
					if recoverOnLateList && imp >= 1 {
						// Slot appears right after first import_proxies race error.
						proxies = append(proxies, map[string]any{
							"slot_id": vpsTunnelPinnedSlotID,
						})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result":  map[string]any{"structuredContent": map[string]any{"ok": true, "proxies": proxies}},
					})
				case "import_proxies":
					mu.Lock()
					importHits++
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result": map[string]any{
							"isError": true,
							"content": []map[string]any{{"type": "text", "text": "拒绝导入保留/内网/组播地址 127.0.0.1"}},
						},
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
						"result":  map[string]any{"structuredContent": map[string]any{"devices": []map[string]any{{"ip": "192.168.123.61"}}}},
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
					return `JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"CRNV-RACE","public_ip":"198.51.100.92","country":"US","city":"Dallas","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":false}` + "\n", "", nil
				case strings.Contains(cmd, "--mode tunnel"):
					return `JSON_REPORT={"mode":"tunnel","ok":true,"diag_code":"CRNV-RACE","public_ip":"198.51.100.92","tunnel":{"ok":true,"service":"active","port":11010,"mesh_ip":"10.144.144.10","peer_uris":"udp://198.51.100.92:11010,tcp://198.51.100.92:11010","public_ip":"198.51.100.92"}}` + "\n", "", nil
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
					Token:    "tok_race",
					RouterIP: "192.168.123.1",
				}, nil
			},
			detectLocalLANIP:          func(routerIP string) string { return "192.168.123.61" },
			exitProfileRetry:          5 * time.Millisecond,
			tunnelSlotPollInterval:    5 * time.Millisecond,
			tunnelSlotPollMaxAttempts: 2,
		})

		_, already, err := eng.Start(OnboardVPSStartRequest{
			Host:      "198.51.100.92",
			Password:  "Race#Pass123",
			Mode:      "tunnel",
			SlotLabel: "US-Tunnel-Race",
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
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		lh, ih := listHits, importHits
		mu.Unlock()
		return final, lh, ih
	}

	// Case 1: Late slot appears right after first import_proxies rejection -> recovers cleanly.
	st1, lh1, ih1 := runCase(t, true)
	if st1.State != vpsWizardStateDone || st1.ProgressPct != 100 {
		t.Fatalf("expected late-slot recovery done, got state=%q errCode=%q msg=%q", st1.State, st1.ErrorCode, st1.Message)
	}
	if lh1 < 3 || ih1 != 1 {
		t.Fatalf("expected >=3 list_proxies hits and 1 import_proxies hit on recovery, got list=%d import=%d", lh1, ih1)
	}

	// Case 2: Slot never appears and router rejects loopback -> retries import_proxies once then returns tunnel_slot_not_supported.
	st2, _, ih2 := runCase(t, false)
	if st2.State != vpsWizardStateError || st2.ErrorCode != "tunnel_slot_not_supported" {
		t.Fatalf("expected errorCode=tunnel_slot_not_supported, got state=%q errCode=%q msg=%q", st2.State, st2.ErrorCode, st2.Message)
	}
	if ih2 != 2 {
		t.Fatalf("expected 2 import_proxies attempts before failing, got %d", ih2)
	}
}

func TestV1146TunnelEmptyMeshIPDefaultsToDHCP101441441AndCalibratesDiscoveredPeerIP(t *testing.T) {
	var (
		mu             sync.Mutex
		cfgCalls       []map[string]any
		relayStatusHit int
	)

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
				"slot_id":           vpsTunnelPinnedSlotID,
				"slot_label":        "US-Tunnel-DHCP",
				"exit_ip":           "198.51.100.95",
				"country_name":      "United States",
				"city":              "Seattle",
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
			case "manage_remote_lan":
				mu.Lock()
				relayStatusHit++
				hit := relayStatusHit
				mu.Unlock()
				if hit == 1 {
					// Initial Step 2 preflight: installed, unconfigured.
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc.ID,
						"result":  map[string]any{"structuredContent": map[string]any{"ok": true, "installed": true}},
					})
					return
				}
				// Post-configure discovery: router is 10.144.144.20/24, remote VPS got DHCP 10.144.144.2.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok":        true,
							"installed": true,
							"config":    map[string]any{"node_ipv4": "10.144.144.20/24"},
							"status": map[string]any{
								"tables": map[string]any{
									"exit_nodes": []map[string]any{
										{"name": "router-local", "ipv4": "10.144.144.20", "role": "本机", "status": "在线"},
										{"name": "cairn-tunnel-vps", "ipv4": "10.144.144.2", "role": "出口节点", "status": "在线"},
									},
								},
							},
						},
					},
				})
			case "configure_plugin":
				mu.Lock()
				if c, ok := rpc.Params.Arguments["config"].(map[string]any); ok {
					cp := make(map[string]any, len(c))
					for k, v := range c {
						cp[k] = v
					}
					cfgCalls = append(cfgCalls, cp)
				}
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result":  map[string]any{"structuredContent": map[string]any{"ok": true, "restarted": true}},
				})
			case "list_proxies":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc.ID,
					"result": map[string]any{
						"structuredContent": map[string]any{
							"ok": true,
							"proxies": []map[string]any{
								{"slot_id": vpsTunnelPinnedSlotID, "server_host": "127.0.0.1", "server_port": 15889},
							},
						},
					},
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
					"result":  map[string]any{"structuredContent": map[string]any{"devices": []map[string]any{{"ip": "192.168.123.62"}}}},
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
				return `JSON_REPORT={"mode":"check-only","ok":true,"diag_code":"CRNV-DHCP","public_ip":"198.51.100.95","country":"US","city":"Seattle","virt":"kvm","ram_total_mb":2048,"disk_free_gb":40,"port_443_free":false}` + "\n", "", nil
			case strings.Contains(cmd, "--mode tunnel"):
				// setup.sh returns empty mesh_ip because --dhcp assigns IP only after peer joins.
				return `JSON_REPORT={"mode":"tunnel","ok":true,"diag_code":"CRNV-DHCP","public_ip":"198.51.100.95","tunnel":{"ok":true,"service":"active","port":11010,"mesh_ip":"","peer_uris":"udp://198.51.100.95:11010,tcp://198.51.100.95:11010","public_ip":"198.51.100.95"}}` + "\n", "", nil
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
				Token:    "tok_dhcp",
				RouterIP: "192.168.123.1",
			}, nil
		},
		detectLocalLANIP:          func(routerIP string) string { return "192.168.123.62" },
		exitProfileRetry:          5 * time.Millisecond,
		tunnelSlotPollInterval:    5 * time.Millisecond,
		tunnelSlotPollMaxAttempts: 5,
	})

	_, already, err := eng.Start(OnboardVPSStartRequest{
		Host:      "198.51.100.95",
		Password:  "Dhcp#Pass123",
		Mode:      "tunnel",
		SlotLabel: "US-Tunnel-DHCP",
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
		time.Sleep(10 * time.Millisecond)
	}
	if final.State != vpsWizardStateDone || final.ProgressPct != 100 {
		t.Fatalf("expected dhcp tunnel onboarding done, got state=%q errCode=%q msg=%q", final.State, final.ErrorCode, final.Message)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(cfgCalls) != 2 {
		t.Fatalf("expected 2 configure_plugin calls (initial 10.144.144.1 + calibrated 10.144.144.2), got %d: %+v", len(cfgCalls), cfgCalls)
	}
	if cfgCalls[0]["exit_node_ip"] != "10.144.144.1" {
		t.Fatalf("expected initial exit_node_ip=10.144.144.1 when mesh_ip is empty, got %v", cfgCalls[0]["exit_node_ip"])
	}
	if cfgCalls[1]["exit_node_ip"] != "10.144.144.2" {
		t.Fatalf("expected calibrated exit_node_ip=10.144.144.2 from manage_remote_lan, got %v", cfgCalls[1]["exit_node_ip"])
	}
}

func TestV1146ExtractOnlineRemoteTunnelExitIPHandlesRealNativeRemoteLanStatuses(t *testing.T) {
	// 1. Active exit "● 使用中" must be preferred over "● 在线(仅内网)", and "○ 使用中(离线)" must be ignored.
	res := map[string]any{
		"structuredContent": map[string]any{
			"config": map[string]any{"node_ipv4": "10.144.144.20/24"},
			"status": map[string]any{
				"tables": map[string]any{
					"exit_nodes": []any{
						map[string]any{"name": "router", "ipv4": "10.144.144.20", "role": "本机", "status": "● 使用中"},
						map[string]any{"name": "old-exit", "ipv4": "10.144.144.10", "role": "主出口", "status": "○ 使用中(离线)"},
						map[string]any{"name": "phone", "ipv4": "10.144.144.99", "role": "内网成员", "status": "● 在线(仅内网)"},
						map[string]any{"name": "vps-exit", "ipv4": "10.144.144.1", "role": "主出口", "status": "● 使用中"},
					},
				},
			},
		},
	}
	if got := extractOnlineRemoteTunnelExitIP(res); got != "10.144.144.1" {
		t.Fatalf("expected active exit 10.144.144.1, got %q", got)
	}

	// 2. Offline-only remote peers return empty string (never treat "○ 使用中(离线)" as online).
	offlineRes := map[string]any{
		"structuredContent": map[string]any{
			"config": map[string]any{"node_ipv4": "10.144.144.20/24"},
			"status": map[string]any{
				"tables": map[string]any{
					"exit_nodes": []any{
						map[string]any{"name": "old-exit", "ipv4": "10.144.144.10", "role": "主出口", "status": "○ 使用中(离线)"},
						map[string]any{"name": "down-exit", "ipv4": "10.144.144.11", "role": "备用出口", "status": "○ 离线"},
					},
				},
			},
		},
	}
	if got := extractOnlineRemoteTunnelExitIP(offlineRes); got != "" {
		t.Fatalf("expected empty IP when all remote peers are offline, got %q", got)
	}
}
