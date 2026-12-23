package main

import (
	"fmt"
	"strings"
)

// TrayRouterItem represents a saved Cairn router shown in the tray quick-switch menu.
type TrayRouterItem struct {
	ID       string
	Name     string
	RouterIP string
	Active   bool
}

const maxTraySavedRouters = 5

// TrayVisualStateInput aggregates all connection channels that determine whether
// the system tray icon should show green (online), red (Fail-Closed alert),
// amber (connecting/pairing/attention), or grey (offline).
type TrayVisualStateInput struct {
	BusState          BusState
	Pairing           bool
	PairMessage       string
	RouterIP          string
	AutoStart         bool
	MuteNotifications bool

	// Saved paired routers (up to 5 shown in tray context menu for one-click switch)
	SavedRouters []TrayRouterItem
	// Active roaming split mode: "ai_focus" | "all_overseas"
	RoamingSplitMode string

	// Home roaming tunnel (zero-driver --no-tun or CairnRoamingSvc TUN)
	RoamingTunnelConnected bool
	RoamingTunnelMode      string
	RoamingTunActive       bool
	RoamingGuardState      string
	RoamingFailClosed      bool
	// CairnRoamingSvc Windows service state (for tray context menu shortcut)
	RoamingServiceInstalled bool
	RoamingServiceRunning   bool
	// AI Vault timezone status label shown in tray hover tooltip
	VaultTZLabel string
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

// ComputeTrayVisualState is a pure function computing tray icon state (green/red/amber/grey),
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
	alert := false
	pairing := false
	statusLine := "○ 未连接"
	tooltip := fmt.Sprintf("%s - 未连接（点击一键申请接入）", AppNameCN)

	switch {
	case in.Pairing:
		pairing = true
		statusLine = "◐ 正在申请接入..."
		if msg := strings.TrimSpace(in.PairMessage); msg != "" {
			tooltip = fmt.Sprintf("%s - %s", AppNameCN, msg)
		} else {
			tooltip = fmt.Sprintf("%s - 已发送接入申请，等待管理员批准...", AppNameCN)
		}

	case in.RoamingFailClosed:
		alert = true
		statusLine = "● 熔断保护中"
		tooltip = fmt.Sprintf("%s - 断链熔断保护中（已安全阻断受保护 AI 直连，防出口漂移）", AppNameCN)
	case busConnected:
		connected = true
		if roamingOnline {
			statusLine = "● 已连接 · 漫游护航"
			tooltip = fmt.Sprintf("%s - 已连接 (%s) · 出差 AI 专注护航中", AppNameCN, ip)
		} else {
			statusLine = "● 已连接 · 局域网直连"
			tooltip = fmt.Sprintf("%s - 已连接 (%s) · 局域网安心直连", AppNameCN, ip)
		}

	case roamingOnline:
		connected = true
		if in.RoamingTunActive || roamingMode == RoamingTunnelModeEasyTierTun {
			statusLine = "● 漫游已连通 · 原IP直连"
			tooltip = fmt.Sprintf("%s - 回家漫游已连通 (%s) · 出差 AI 专注护航中", AppNameCN, ip)
		} else {
			statusLine = "● 漫游已连通 · 护航中"
			tooltip = fmt.Sprintf("%s - 回家漫游已连通 (%s) · 出差 AI 专注护航中", AppNameCN, ip)
		}

	case roamingMode == RoamingTunnelModeConnecting:
		pairing = true
		statusLine = "◐ 正在建立回连..."
		tooltip = fmt.Sprintf("%s - 正在建立安全回连通道 (%s)...", AppNameCN, ip)

	case in.BusState == BusStateAuthExpired:
		pairing = true
		statusLine = "○ 授权已过期"
		tooltip = fmt.Sprintf("%s - 授权已过期，点击重新申请接入", AppNameCN)

	case in.BusState == BusStateConnecting:
		pairing = true
		statusLine = "◐ 正在连接路由..."
		tooltip = fmt.Sprintf("%s - 正在连接路由器 (%s)...", AppNameCN, ip)
	}

	if tzLbl := strings.TrimSpace(in.VaultTZLabel); tzLbl != "" && !strings.Contains(tooltip, tzLbl) {
		tooltip = tooltip + " · " + tzLbl
	}
	if ver := FormatAppVersionDisplay(); ver != "" && !strings.Contains(tooltip, ver) {
		tooltip = tooltip + " · " + ver
	}

	var savedRouters []TrayRouterItem
	if len(in.SavedRouters) > 0 {
		limit := len(in.SavedRouters)
		if limit > maxTraySavedRouters {
			limit = maxTraySavedRouters
		}
		savedRouters = make([]TrayRouterItem, limit)
		copy(savedRouters, in.SavedRouters[:limit])
	}

	return TrayVisualState{
		Connected:               connected,
		Alert:                   alert,
		Pairing:                 pairing,
		StatusLine:              statusLine,
		Tooltip:                 tooltip,
		RouterIP:                ip,
		AutoStart:               in.AutoStart,
		MuteNotifications:       in.MuteNotifications,
		SavedRouters:            savedRouters,
		RoamingSplitMode:        NormalizeRoamingSplitMode(in.RoamingSplitMode),
		RoamingServiceInstalled: in.RoamingServiceInstalled,
		RoamingServiceRunning:   in.RoamingServiceRunning,
	}
}
