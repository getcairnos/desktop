package main

import (
	"fmt"
	"strings"
)

// TrayVisualStateInput aggregates all connection channels that determine whether
// the system tray icon should show green (online), amber (connecting/pairing), or grey (offline).
type TrayVisualStateInput struct {
	BusState          BusState
	Pairing           bool
	PairMessage       string
	RouterIP          string
	AutoStart         bool
	MuteNotifications bool

	// Home roaming tunnel (zero-driver --no-tun or CairnRoamingSvc TUN)
	RoamingTunnelConnected bool
	RoamingTunnelMode      string
	RoamingTunActive       bool
	RoamingGuardState      string

	// Ephemeral remote assist session (helping another user's router)
	RemoteAssistState      string
	RemoteAssistRouterName string

	// Ephemeral broadband exit share client session (borrowing another user's exit)
	ExitShareClientState string
	ExitShareClientLabel string
}

// isRoamingTunnelOnline returns true when any home-roaming tunnel path is connected/active.
func isRoamingTunnelOnline(in TrayVisualStateInput) bool {
	if in.RoamingTunnelConnected || in.RoamingTunActive {
		return true
	}
	mode := strings.ToLower(strings.TrimSpace(in.RoamingTunnelMode))
	switch mode {
	case RoamingTunnelModeTunnel, RoamingTunnelModeEasyTierTun, "connected", "active":
		return true
	}
	return strings.EqualFold(strings.TrimSpace(in.RoamingGuardState), RoamingStateRoamingTunnelHome)
}

// ComputeTrayVisualState is a pure function computing tray icon state (green/amber/grey),
// first context-menu status line, and hover tooltip from all active channels.
//
// Green (Connected=true) is guaranteed whenever ANY of the 4 channels is online:
//  1. Paired Cairn router ToolBus connected (LAN direct or via roaming proxy)
//  2. Home roaming tunnel connected/active (zero-driver or CairnRoamingSvc TUN)
//  3. Remote assist session connected
//  4. Broadband exit share client connected
func ComputeTrayVisualState(in TrayVisualStateInput) TrayVisualState {
	ip := strings.TrimSpace(in.RouterIP)
	if ip == "" {
		ip = DefaultRouterIP
	}

	assistState := strings.ToLower(strings.TrimSpace(in.RemoteAssistState))
	assistRouter := strings.TrimSpace(in.RemoteAssistRouterName)
	if assistRouter == "" {
		assistRouter = "对方成蹊路由器"
	}

	exitState := strings.ToLower(strings.TrimSpace(in.ExitShareClientState))
	exitLabel := strings.TrimSpace(in.ExitShareClientLabel)

	roamingOnline := isRoamingTunnelOnline(in)
	roamingMode := strings.ToLower(strings.TrimSpace(in.RoamingTunnelMode))
	busConnected := in.BusState == BusStateConnected

	connected := false
	pairing := false
	statusLine := fmt.Sprintf("○ 未连接成蹊路由器 (%s)", ip)
	tooltip := fmt.Sprintf("%s - 未连接", AppNameCN)

	switch {
	case in.Pairing:
		pairing = true
		statusLine = "◐ 正在配对成蹊路由器..."
		if msg := strings.TrimSpace(in.PairMessage); msg != "" {
			tooltip = fmt.Sprintf("%s - %s", AppNameCN, msg)
		} else {
			tooltip = fmt.Sprintf("%s - 等待路由器网页点击允许...", AppNameCN)
		}

	case assistState == RemoteAssistStateConnected:
		connected = true
		statusLine = fmt.Sprintf("● 远程协助中 · %s", assistRouter)
		tooltip = fmt.Sprintf("%s - 远程协助中 · %s", AppNameCN, assistRouter)

	case busConnected:
		connected = true
		if roamingOnline {
			statusLine = fmt.Sprintf("● 已连接成蹊路由器 (%s · 回家漫游)", ip)
			tooltip = fmt.Sprintf("%s - 已连接 (%s · 回家漫游)", AppNameCN, ip)
		} else {
			statusLine = fmt.Sprintf("● 已连接成蹊路由器 (%s)", ip)
			tooltip = fmt.Sprintf("%s - 已连接 (%s)", AppNameCN, ip)
		}

	case roamingOnline:
		connected = true
		if in.RoamingTunActive || roamingMode == RoamingTunnelModeEasyTierTun {
			statusLine = fmt.Sprintf("● 回家漫游已连通 · 原IP直连 (%s)", ip)
			tooltip = fmt.Sprintf("%s - 回家漫游已连通 (%s)", AppNameCN, ip)
		} else {
			statusLine = fmt.Sprintf("● 回家漫游已连通 (%s)", ip)
			tooltip = fmt.Sprintf("%s - 回家漫游已连通 (%s)", AppNameCN, ip)
		}

	case exitState == ExitClientStateConnected:
		connected = true
		if exitLabel != "" {
			statusLine = fmt.Sprintf("● 宽带共享通道已连通 · %s", exitLabel)
		} else {
			statusLine = "● 宽带共享通道已连通"
		}
		tooltip = fmt.Sprintf("%s - 宽带共享通道已连通", AppNameCN)

	case assistState == RemoteAssistStateConnecting:
		pairing = true
		statusLine = fmt.Sprintf("◐ 正在建立远程协助通道 (%s)...", assistRouter)
		tooltip = fmt.Sprintf("%s - 正在建立远程协助通道...", AppNameCN)

	case exitState == ExitClientStateConnecting:
		pairing = true
		statusLine = "◐ 正在建立宽带共享通道..."
		tooltip = fmt.Sprintf("%s - 正在建立宽带共享通道...", AppNameCN)

	case roamingMode == RoamingTunnelModeConnecting:
		pairing = true
		statusLine = fmt.Sprintf("◐ 正在建立回家漫游隧道 (%s)...", ip)
		tooltip = fmt.Sprintf("%s - 正在建立回家漫游隧道...", AppNameCN)

	case in.BusState == BusStateAuthExpired:
		statusLine = "○ 凭证已失效 (401)，请重新配对"
		tooltip = fmt.Sprintf("%s - 凭证已失效，点击重新配对", AppNameCN)

	case in.BusState == BusStateConnecting:
		pairing = true
		statusLine = fmt.Sprintf("◐ 正在连接成蹊路由器 (%s)...", ip)
		tooltip = fmt.Sprintf("%s - 连接中...", AppNameCN)
	}

	return TrayVisualState{
		Connected:         connected,
		Pairing:           pairing,
		StatusLine:        statusLine,
		Tooltip:           tooltip,
		RouterIP:          ip,
		AutoStart:         in.AutoStart,
		MuteNotifications: in.MuteNotifications,
	}
}
