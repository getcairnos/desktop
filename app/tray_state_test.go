package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestComputeTrayVisualState_AllOnlineAndOfflineModes(t *testing.T) {
	t.Run("1_direct_lan_connected", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState: BusStateConnected,
			RouterIP: "192.168.101.1",
		})
		if !st.Connected {
			t.Fatalf("expected Connected=true for direct LAN bus connection")
		}
		if !strings.Contains(st.StatusLine, "已连接成蹊路由器 (192.168.101.1)") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "已连接 (192.168.101.1)") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("2a_roaming_tunnel_zero_driver_connected", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:               BusStateDisconnected,
			RouterIP:               "192.168.101.1",
			RoamingTunnelConnected: true,
			RoamingTunnelMode:      RoamingTunnelModeTunnel,
		})
		if !st.Connected {
			t.Fatalf("expected Connected=true when zero-driver roaming tunnel is connected")
		}
		if !strings.Contains(st.StatusLine, "回家漫游已连通") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "回家漫游已连通") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("2b_roaming_tunnel_tun_active", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:          BusStateDisconnected,
			RouterIP:          "192.168.101.1",
			RoamingTunActive:  true,
			RoamingTunnelMode: RoamingTunnelModeEasyTierTun,
		})
		if !st.Connected {
			t.Fatalf("expected Connected=true when CairnRoamingSvc TUN is active")
		}
		if !strings.Contains(st.StatusLine, "原IP直连") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
	})

	t.Run("2c_roaming_mode_connected_or_active_string", func(t *testing.T) {
		for _, mode := range []string{"connected", "active"} {
			st := ComputeTrayVisualState(TrayVisualStateInput{
				BusState:          BusStateDisconnected,
				RouterIP:          "192.168.101.1",
				RoamingTunnelMode: mode,
			})
			if !st.Connected {
				t.Fatalf("expected Connected=true for RoamingTunnelMode=%q", mode)
			}
		}
	})

	t.Run("3_remote_assist_connected_on_hotspot", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:               BusStateDisconnected,
			RouterIP:               "192.168.101.1",
			RemoteAssistState:      RemoteAssistStateConnected,
			RemoteAssistRouterName: "客户主路由",
		})
		if !st.Connected {
			t.Fatalf("expected Connected=true when remote assist is connected even if own router is offline")
		}
		if !strings.Contains(st.StatusLine, "远程协助中 · 客户主路由") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "远程协助中 · 客户主路由") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("4_exit_share_client_connected_on_hotspot", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:             BusStateDisconnected,
			RouterIP:             "192.168.101.1",
			ExitShareClientState: ExitClientStateConnected,
			ExitShareClientLabel: "上海家庭宽带",
		})
		if !st.Connected {
			t.Fatalf("expected Connected=true when exit share client is connected")
		}
		if !strings.Contains(st.StatusLine, "宽带共享通道已连通") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "宽带共享通道已连通") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("5_all_disconnected_returns_grey_offline", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:             BusStateDisconnected,
			RouterIP:             "192.168.101.1",
			RoamingTunnelMode:    RoamingTunnelModeUnavailable,
			RemoteAssistState:    RemoteAssistStateIdle,
			ExitShareClientState: ExitClientStateIdle,
		})
		if st.Connected || st.Pairing {
			t.Fatalf("expected grey offline (Connected=false, Pairing=false), got Connected=%v Pairing=%v", st.Connected, st.Pairing)
		}
		if !strings.Contains(st.StatusLine, "未连接成蹊路由器") {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "未连接") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("6_connecting_states_return_amber", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:               BusStateDisconnected,
			RemoteAssistState:      RemoteAssistStateConnecting,
			RemoteAssistRouterName: "客户主路由",
		})
		if st.Connected || !st.Pairing {
			t.Fatalf("expected amber connecting (Connected=false, Pairing=true), got Connected=%v Pairing=%v", st.Connected, st.Pairing)
		}
	})
}

func TestRemoteAssistStateChangeTriggersTrayCallback(t *testing.T) {
	mgr := NewRemoteAssistManager()
	var notifyCount atomic.Int32
	mgr.SetOnStateChanged(func() {
		notifyCount.Add(1)
	})

	now := time.Now()
	mgr.nowFn = func() time.Time { return now }
	mgr.findBinaryFn = func() string { return "C:\\fake\\easytier-core.exe" }
	portSeq := 42000
	mgr.pickPortFn = func() (int, error) {
		portSeq++
		return portSeq, nil
	}
	mgr.startProcessFn = func(ctx context.Context, binPath string, args []string, extraEnv []string) (*exec.Cmd, *limitedBuffer, error) {
		return nil, newLimitedBuffer(1024), nil
	}
	mgr.probeSessionFn = func(ctx context.Context, localPort int) bool {
		return true
	}
	mgr.openBrowserFn = func(string) {}
	mgr.probeInterval = 20 * time.Millisecond
	mgr.readyWindow = 2 * time.Second

	payload := RemoteAssistPayload{
		Version:       1,
		Type:          "remote_assist",
		NetworkName:   "cairn-assist-test",
		NetworkSecret: "secret-123",
		Peers:         []string{"tcp://public.easytier.top:11010"},
		RouterLANIP:   "192.168.101.1",
		RouterPort:    80,
		RouterName:    "远端测试路由",
		AssistToken:   "tok-xyz",
		ExpiresAt:     now.Add(10 * time.Minute).Unix(),
	}
	raw, _ := json.Marshal(payload)
	code := RemoteAssistScheme + RemoteAssistVersionPrefix + base64.RawURLEncoding.EncodeToString(raw)

	if _, err := mgr.Connect(code); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.Status().State == RemoteAssistStateConnected {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if mgr.Status().State != RemoteAssistStateConnected {
		t.Fatalf("expected connected state, got %s", mgr.Status().State)
	}
	beforeDisc := notifyCount.Load()
	if beforeDisc < 2 {
		t.Fatalf("expected at least 2 state change notifications (connecting + connected), got %d", beforeDisc)
	}

	mgr.Disconnect()
	afterDisc := notifyCount.Load()
	if afterDisc <= beforeDisc {
		t.Fatalf("expected Disconnect to trigger immediate state change notification (before=%d, after=%d)", beforeDisc, afterDisc)
	}
}

func TestToolBusSentinelUsesUnifiedRoamingEntryAndWakesImmediately(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/register"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/poll"):
			time.Sleep(30 * time.Millisecond)
			_, _ = w.Write([]byte(`{"ok":true,"invocations":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var useRoaming atomic.Bool
	connectedCh := make(chan struct{}, 1)

	sentinel := NewToolBusSentinel("host-test", "TestHost", func(st BusState, detail string) {
		if st == BusStateConnected {
			select {
			case connectedCh <- struct{}{}:
			default:
			}
		}
	}, nil)
	sentinel.pollTimeout = 1
	sentinel.SetBusBaseResolver(func() string {
		if useRoaming.Load() {
			return srv.URL + "/api/ai-butler/bus"
		}
		return ""
	})

	// Simulate credentials pointing to an unreachable LAN IP:port while away on mobile hotspot.
	creds := PairingCache{
		RouterIP:   "127.0.0.1",
		RouterPort: 1, // unreachable
		McpToken:   "test-token",
		BusURL:     "http://127.0.0.1:1/api/ai-butler/bus",
	}
	sentinel.Start(creds, nil)
	defer sentinel.Stop()

	// Let initial LAN connect fail and enter retry backoff, then activate roaming unified entry & wake.
	time.Sleep(120 * time.Millisecond)
	useRoaming.Store(true)
	sentinel.TriggerReconnect()

	select {
	case <-connectedCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected ToolBusSentinel to wake and connect immediately via roaming unified entry")
	}
}
