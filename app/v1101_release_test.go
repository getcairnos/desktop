package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRouterSwitchAndFinishPairingClearsAuthExpiredAndStaleRoamingProfile(t *testing.T) {
	tmp := t.TempDir()
	app := NewAppController("192.168.101.1", 80)
	defer app.Shutdown()

	app.cachePath = filepath.Join(tmp, "pairing.json")
	app.settingsPath = filepath.Join(tmp, "helper_settings.json")
	app.syncMcpClientsFn = func(mcpURL, token, serverName string) []McpClientSyncResult { return nil }

	roamingPath := filepath.Join(tmp, "roaming_profile.json")
	app.roaming.mu.Lock()
	app.roaming.cachePath = roamingPath
	app.roaming.mu.Unlock()

	// Seed Router A's roaming profile (with EasyTier enabled + GatewayMAC) and simulate an active tunnel + auth_expired state.
	profA := RoamingHomeProfile{
		GatewayID:      "gw-router-a",
		GatewayMAC:     "aa:bb:cc:dd:ee:01",
		HomeLANIP:      "192.168.101.1",
		HomeRouterPort: 80,
		MeshEnabled:    true,
		EasyTierRoaming: &EasyTierRoamingConfig{
			Enabled:      true,
			NetworkName:  "cairn-router-a",
			RouterMeshIP: "10.126.126.1",
		},
	}
	if err := app.roaming.SetHomeProfile(profA); err != nil {
		t.Fatalf("SetHomeProfile failed: %v", err)
	}
	if _, err := os.Stat(roamingPath); err != nil {
		t.Fatalf("expected roaming_profile.json written: %v", err)
	}

	// Simulate active tunnel entry belonging to Router A while paired to Router B.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	app.roamingTunnel.mu.Lock()
	app.roamingTunnel.proxyLn = ln
	app.roamingTunnel.localProxyPort = ln.Addr().(*net.TCPAddr).Port
	app.roamingTunnel.activeMode = RoamingTunnelModeTunnel
	app.roamingTunnel.tunnelConnected = true
	app.roamingTunnel.tunnelRunning = true
	app.roamingTunnel.mu.Unlock()

	if rawEntry := app.roamingTunnel.ActiveUnifiedEntryURL(); rawEntry == "" {
		t.Fatalf("expected raw ActiveUnifiedEntryURL() to be non-empty in test setup")
	}

	app.mu.Lock()
	app.busState = BusStateAuthExpired
	app.busDetail = "路由器凭证已失效（HTTP 401）"
	app.creds = &PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-router-b",
	}
	app.routerIP = "192.168.103.1"
	app.mu.Unlock()

	// Guard must NEVER return Router A's tunnel entry for Router B!
	if got := app.activeTunnelEntryForCurrentRouter(); got != "" {
		t.Fatalf("expected activeTunnelEntryForCurrentRouter() == \"\" when profile is Router A (192.168.101.1) and current router is Router B (192.168.103.1), got %q", got)
	}

	// Re-pair / finishPairing to Router B (which has remote_lan.enabled == false).
	routerB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/roaming-profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"home_lan_ip": "192.168.103.1",
				"easytier_roaming": map[string]any{
					"enabled": false,
				},
			})
		case "/api/ai-butler/bus/register":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/ai-butler/bus/poll":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "invocations": []any{}})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer routerB.Close()

	app.finishPairing(PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-router-b-fresh",
		McpURL:     routerB.URL + "/mcp",
		BusURL:     routerB.URL + "/api/ai-butler/bus",
	})

	// 1. busState must immediately leave auth_expired (connecting or connected).
	snap := app.StatusSnapshot()
	if snap.BusState == BusStateAuthExpired {
		t.Fatalf("finishPairing must clear BusStateAuthExpired, still got %q (%s)", snap.BusState, snap.BusDetail)
	}

	// 2. Old roaming_profile.json from Router A must be cleared immediately even though Router B has remote_lan.enabled == false.
	if prof := app.roaming.HomeProfileWithSecret(); prof != nil && strings.EqualFold(prof.HomeLANIP, "192.168.101.1") {
		t.Fatalf("expected stale Router A HomeProfile cleared, still got %+v", prof)
	}
	if _, err := os.Stat(roamingPath); !os.IsNotExist(err) {
		t.Fatalf("expected stale roaming_profile.json removed on router switch, stat err=%v", err)
	}
}

func TestToolBusSentinelFallsBackToDirectLANOnTunnel401(t *testing.T) {
	var tunnel401Hits atomic.Int32
	var directRegisterHits atomic.Int32

	staleTunnelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tunnel401Hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"ok":false,"error":"unauthorized"}`))
	}))
	defer staleTunnelSrv.Close()

	directLanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ai-butler/bus/register":
			directRegisterHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/api/ai-butler/bus/poll":
			time.Sleep(50 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "invocations": []any{}})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer directLanSrv.Close()

	connectedCh := make(chan struct{}, 1)
	authExpiredCh := make(chan struct{}, 1)

	sentinel := NewToolBusSentinel("test-client", "test-host", func(st BusState, detail string) {
		if st == BusStateConnected {
			select {
			case connectedCh <- struct{}{}:
			default:
			}
		} else if st == BusStateAuthExpired {
			select {
			case authExpiredCh <- struct{}{}:
			default:
			}
		}
	}, nil)
	sentinel.pollTimeout = 1
	sentinel.SetBusBaseResolver(func() string {
		return staleTunnelSrv.URL + "/api/ai-butler/bus"
	})

	sentinel.Start(PairingCache{
		RouterIP:   "192.168.103.1",
		RouterPort: 80,
		McpToken:   "tok-router-b",
		BusURL:     directLanSrv.URL + "/api/ai-butler/bus",
	}, nil)
	defer sentinel.Stop()

	select {
	case <-connectedCh:
		// Success!
	case <-authExpiredCh:
		t.Fatal("ToolBusSentinel emitted BusStateAuthExpired instead of falling back to direct LAN URL on tunnel 401")
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for direct LAN fallback (tunnel401=%d directRegister=%d)", tunnel401Hits.Load(), directRegisterHits.Load())
	}
	if tunnel401Hits.Load() == 0 || directRegisterHits.Load() == 0 {
		t.Fatalf("expected both tunnel 401 and direct fallback register hits, got tunnel=%d direct=%d", tunnel401Hits.Load(), directRegisterHits.Load())
	}
}

func TestV1101PureWhiteUIAndUltraCleanVPSForm(t *testing.T) {
	// Zero sensitive copy in WebPanel HTML & JS
	for _, forbidden := range []string{
		"海外主机",
		"美国住宅",
		"固定住宅出口",
		"lisahost",
		"不确定主机配置或线路适配",
		"支持 Ctrl+V 粘贴二维码截图",
	} {
		if strings.Contains(panelBodyHTML, forbidden) {
			t.Errorf("panelBodyHTML must not contain forbidden copy %q", forbidden)
		}
		if strings.Contains(panelScriptHTML, forbidden) {
			t.Errorf("panelScriptHTML must not contain forbidden copy %q", forbidden)
		}
	}

	// Required clean 2-field VPS form + collapsed advanced options + WorkBuddy handoff + Overview CTA
	for _, required := range []string{
		"一键接入云服务器（VPS）",
		"服务器公网 IP",
		"服务器登录密码（root 密码）",
		"高级选项（端口 / 私钥 / 备注）",
		"不懂云控制台？交给 WorkBuddy 代操作",
		"去一键接入云服务器 →",
		"id=\"overviewExitCtaBar\"",
		"id=\"vpsAdvancedDetails\"",
		"id=\"btnVPSWorkBuddyHandoff\"",
	} {
		if !strings.Contains(panelBodyHTML, required) {
			t.Errorf("panelBodyHTML missing required v1.10.1 element/copy %q", required)
		}
	}

	if !strings.Contains(panelScriptHTML, "isObviousMobileDevice") {
		t.Errorf("panelScriptHTML missing mobile device RDP button filter")
	}
}
