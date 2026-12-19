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
	RoamingFailClosed      bool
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
// Green (Connected=true) is guaranteed whenever ANY active channel is online:
//  1. Paired Cairn router ToolBus connected (LAN direct or via roaming proxy)
//  2. Home roaming tunnel connected/active (zero-driver or CairnRoamingSvc TUN)
func ComputeTrayVisualState(in TrayVisualStateInput) TrayVisualState {
	ip := strings.TrimSpace(in.RouterIP)
	if ip == "" {
		ip = DefaultRouterIP
	}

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

	case roamingMode == RoamingTunnelModeConnecting:
		pairing = true
		statusLine = fmt.Sprintf("◐ 正在建立回家漫游隧道 (%s)...", ip)
		tooltip = fmt.Sprintf("%s - 正在建立回家漫游隧道...", AppNameCN)

	case in.RoamingFailClosed:
		statusLine = "● 断链熔断保护中 · AI 已拦截防泄露"
		tooltip = fmt.Sprintf("%s - 断链熔断保护中（已阻断受保护 AI 客户端公网直连）", AppNameCN)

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
