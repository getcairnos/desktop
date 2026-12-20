package main

import (
	"net/http"
	"net/http/httptest"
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
		if st.StatusLine != "● 已连接 · 局域网直连" {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "已连接 (192.168.101.1)") || !strings.Contains(st.Tooltip, FormatAppVersionDisplay()) {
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
		if !strings.Contains(st.StatusLine, "漫游已连通") {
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

	t.Run("3_all_disconnected_returns_grey_offline", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:          BusStateDisconnected,
			RouterIP:          "192.168.101.1",
			RoamingTunnelMode: RoamingTunnelModeUnavailable,
		})
		if st.Connected || st.Pairing {
			t.Fatalf("expected grey offline (Connected=false, Pairing=false), got Connected=%v Pairing=%v", st.Connected, st.Pairing)
		}
		if st.StatusLine != "○ 未连接" {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
		if !strings.Contains(st.Tooltip, "未连接") {
			t.Fatalf("unexpected Tooltip: %q", st.Tooltip)
		}
	})

	t.Run("4_connecting_states_return_amber", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:          BusStateDisconnected,
			RouterIP:          "192.168.101.1",
			RoamingTunnelMode: RoamingTunnelModeConnecting,
		})
		if st.Connected || st.Alert || !st.Pairing {
			t.Fatalf("expected amber connecting (Connected=false, Alert=false, Pairing=true), got Connected=%v Alert=%v Pairing=%v", st.Connected, st.Alert, st.Pairing)
		}
	})

	t.Run("7_roaming_fail_closed_returns_red_alert", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:          BusStateDisconnected,
			RoamingFailClosed: true,
		})
		if !st.Alert || st.Connected || st.Pairing {
			t.Fatalf("expected red alert (Alert=true, Connected=false, Pairing=false), got Alert=%v Connected=%v Pairing=%v", st.Alert, st.Connected, st.Pairing)
		}
		if st.StatusLine != "● 熔断保护中" {
			t.Fatalf("unexpected StatusLine: %q", st.StatusLine)
		}
	})

	t.Run("7b_roaming_fail_closed_overrides_connecting_and_online", func(t *testing.T) {
		// Fail-Closed while tunnel is auto-reconnecting must stay red (not amber).
		stConn := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:          BusStateDisconnected,
			RoamingTunnelMode: RoamingTunnelModeConnecting,
			RoamingFailClosed: true,
		})
		if !stConn.Alert || stConn.Connected || stConn.Pairing {
			t.Fatalf("expected red alert to override connecting amber, got Alert=%v Connected=%v Pairing=%v", stConn.Alert, stConn.Connected, stConn.Pairing)
		}
		// Fail-Closed during slot-pin drift while tunnel is still online must stay red (not green).
		stOnline := ComputeTrayVisualState(TrayVisualStateInput{
			BusState:               BusStateConnected,
			RoamingTunnelConnected: true,
			RoamingFailClosed:      true,
		})
		if !stOnline.Alert || stOnline.Connected || stOnline.Pairing {
			t.Fatalf("expected red alert to override online green, got Alert=%v Connected=%v Pairing=%v", stOnline.Alert, stOnline.Connected, stOnline.Pairing)
		}
	})

	t.Run("8_auth_expired_returns_amber_attention", func(t *testing.T) {
		st := ComputeTrayVisualState(TrayVisualStateInput{
			BusState: BusStateAuthExpired,
		})
		if st.Connected || st.Alert || !st.Pairing {
			t.Fatalf("expected amber attention for AuthExpired, got Connected=%v Alert=%v Pairing=%v", st.Connected, st.Alert, st.Pairing)
		}
	})

	t.Run("9_pickIcon_priority_red_green_amber_grey", func(t *testing.T) {
		tm := &TrayManager{
			iconGreen: 101,
			iconRed:   102,
			iconAmber: 103,
			iconGrey:  104,
		}
		if got := tm.pickIcon(TrayVisualState{Alert: true, Connected: true}); got != tm.iconRed {
			t.Fatalf("expected red icon on Alert, got %d", got)
		}
		if got := tm.pickIcon(TrayVisualState{Connected: true}); got != tm.iconGreen {
			t.Fatalf("expected green icon on Connected, got %d", got)
		}
		if got := tm.pickIcon(TrayVisualState{Pairing: true}); got != tm.iconAmber {
			t.Fatalf("expected amber icon on Pairing, got %d", got)
		}
		if got := tm.pickIcon(TrayVisualState{}); got != tm.iconGrey {
			t.Fatalf("expected grey icon on Offline, got %d", got)
		}
	})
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

func TestTrayP14A_SavedRoutersSplitModeAndQuickDiag(t *testing.T) {
	routers := []TrayRouterItem{
		{ID: "r1", Name: "客厅路由", RouterIP: "192.168.101.1", Active: true},
		{ID: "r2", Name: "办公室路由", RouterIP: "192.168.103.1", Active: false},
		{ID: "r3", Name: "实验室路由", RouterIP: "192.168.104.1", Active: false},
		{ID: "r4", Name: "备机 A", RouterIP: "192.168.105.1", Active: false},
		{ID: "r5", Name: "备机 B", RouterIP: "192.168.106.1", Active: false},
		{ID: "r6", Name: "超出上限不展示", RouterIP: "192.168.107.1", Active: false},
	}

	st := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:         BusStateConnected,
		RouterIP:         "192.168.101.1",
		SavedRouters:     routers,
		RoamingSplitMode: RoamingSplitModeAllOverseas,
	})
	if len(st.SavedRouters) != 5 {
		t.Fatalf("expected SavedRouters capped at 5, got %d", len(st.SavedRouters))
	}
	if !st.SavedRouters[0].Active || st.SavedRouters[1].Active {
		t.Fatalf("unexpected active router flags: %+v", st.SavedRouters)
	}
	if st.RoamingSplitMode != RoamingSplitModeAllOverseas {
		t.Fatalf("expected RoamingSplitMode=%q, got %q", RoamingSplitModeAllOverseas, st.RoamingSplitMode)
	}

	// Mutating original slice must not affect computed state.
	routers[0].Name = "mutated"
	if st.SavedRouters[0].Name != "客厅路由" {
		t.Fatalf("expected SavedRouters to be defensively copied, got %q", st.SavedRouters[0].Name)
	}

	// Default split mode normalization.
	stDefault := ComputeTrayVisualState(TrayVisualStateInput{
		BusState:         BusStateDisconnected,
		RoamingSplitMode: "",
	})
	if stDefault.RoamingSplitMode != RoamingSplitModeAIFocus {
		t.Fatalf("expected default split mode %q, got %q", RoamingSplitModeAIFocus, stDefault.RoamingSplitMode)
	}

	// Dynamic menu ID resolution & label formatting.
	if item, ok := resolveTrayRouterMenuCmd(menuIDRouterBase+1, st.SavedRouters); !ok || item.ID != "r2" {
		t.Fatalf("expected r2 at menuIDRouterBase+1, got %+v (ok=%v)", item, ok)
	}
	if _, ok := resolveTrayRouterMenuCmd(menuIDRouterBase+5, st.SavedRouters); ok {
		t.Fatalf("expected out-of-range router menu ID to return ok=false")
	}
	if _, ok := resolveTrayRouterMenuCmd(menuIDOpenPanel, st.SavedRouters); ok {
		t.Fatalf("expected non-router menu ID to return ok=false")
	}
	lbl := formatTrayRouterMenuLabel(st.SavedRouters[1])
	if !strings.Contains(lbl, "办公室路由") || !strings.Contains(lbl, "192.168.103.1") {
		t.Fatalf("unexpected tray router menu label: %q", lbl)
	}

	// Quick diag balloon formatting with CRND code.
	balloon := FormatQuickDiagBalloon(FullDiagReport{
		OverallStatus:  "warn",
		Summary:        "检测到本机代理变量残留",
		RouterDiagCode: "CRND-20261219-AB12CD",
	})
	if !strings.Contains(balloon, "存在提醒") || !strings.Contains(balloon, "CRND-20261219-AB12CD") {
		t.Fatalf("unexpected quick diag balloon: %q", balloon)
	}
}

func TestTrayContextMenuLabelsCompact(t *testing.T) {
	states := []TrayVisualStateInput{
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1"},
		{BusState: BusStateConnected, RouterIP: "192.168.101.1"},
		{BusState: BusStateConnected, RouterIP: "192.168.101.1", RoamingTunnelConnected: true},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingTunActive: true, RoamingTunnelMode: RoamingTunnelModeEasyTierTun},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingTunnelConnected: true},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingFailClosed: true},
		{BusState: BusStateConnecting, RouterIP: "192.168.101.1"},
		{BusState: BusStateAuthExpired, RouterIP: "192.168.101.1"},
		{Pairing: true, RouterIP: "192.168.101.1"},
		{BusState: BusStateDisconnected, RouterIP: "192.168.101.1", RoamingTunnelMode: RoamingTunnelModeConnecting},
	}

	ver := FormatAppVersionDisplay()
	for i, in := range states {
		st := ComputeTrayVisualState(in)
		header := formatTrayStatusHeader(st)
		if strings.Contains(header, "192.168.101.1") {
			t.Fatalf("case %d: top tray status header must not contain router IP: %q", i, header)
		}
		if ver != "" && strings.Contains(header, ver) {
			t.Fatalf("case %d: top tray status header must not contain version tag: %q", i, header)
		}
		if len([]rune(header)) > 16 {
			t.Fatalf("case %d: top tray status header too wide (%d runes): %q", i, len([]rune(header)), header)
		}
		if ver != "" && !strings.Contains(st.Tooltip, ver) {
			t.Fatalf("case %d: hover tooltip should preserve version %q, got %q", i, ver, st.Tooltip)
		}
	}

	if lbl := formatTrayOpenRouterLabel(); lbl != "打开路由器后台" {
		t.Fatalf("expected compact open router label %q, got %q", "打开路由器后台", lbl)
	}
}
