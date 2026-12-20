package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	RoamingSentinelStateProtectedLAN     = "protected_lan"
	RoamingSentinelStateProtectedRoaming = "protected_roaming"
	RoamingSentinelStateUnprotectedAway  = "unprotected_away"
	RoamingSentinelStateUnpaired         = "unpaired"

	defaultRoamingSentinelAutoCooldown = 60 * time.Second
)

// RoamingRiskAlert represents a proactive pre-access warning when the laptop leaves its paired
// Cairn router LAN without Roaming AI Guard active, preventing sudden exit IP drift on high-risk
// AI accounts (Claude / ChatGPT / Gemini).
type RoamingRiskAlert struct {
	Active            bool   `json:"active"`
	Severity          string `json:"severity"` // "ok" | "warn" | "high"
	Title             string `json:"title"`
	Message           string `json:"message"`
	RecommendedAction string `json:"recommended_action,omitempty"`
	AutoTriggered     bool   `json:"auto_triggered,omitempty"`
	CheckedAt         string `json:"checked_at"`
}

// RoamingSentinelStatus is the white-box status snapshot of the proactive anti-ban sentinel.
// Strictly adheres to the fixed-exit-IP principle: never suggests changing or rotating landing
// exit IPs; only guides or auto-starts Roaming AI Guard to lock back to the original router exit.
type RoamingSentinelStatus struct {
	State             string `json:"state"` // "protected_lan" | "protected_roaming" | "unprotected_away" | "unpaired"
	LeftHomeRouter    bool   `json:"left_home_router"`
	ExitConsistent    bool   `json:"exit_consistent"`
	AlertActive       bool   `json:"alert_active"`
	Severity          string `json:"severity"` // "ok" | "warn" | "high"
	Title             string `json:"title"`
	Message           string `json:"message"`
	RecommendedAction string `json:"recommended_action,omitempty"`
	AutoTriggered     bool   `json:"auto_triggered,omitempty"`
	CheckedAt         string `json:"checked_at"`
}

// RoamingSentinelInput carries the sanitized network & tunnel state for sentinel evaluation.
type RoamingSentinelInput struct {
	RouterPaired        bool
	RouterConnected     bool
	LANVerified         bool
	RoamingTunnelActive bool
	RoamingFailClosed   bool
	TargetRegion        string
	NetworkLabel        string
}

// RoamingSentinel evaluates whether the host has left its paired Cairn router LAN without
// Roaming AI Guard active, raises proactive alerts, and optionally auto-starts the roaming
// tunnel (with cooldown debouncing) to lock back to the original fixed router exit IP.
type RoamingSentinel struct {
	mu                sync.Mutex
	autoGuardEnabled  bool
	autoStartTunnelFn func() error
	cooldown          time.Duration
	lastAutoTriggerAt time.Time
	nowFn             func() time.Time
	lastStatus        RoamingSentinelStatus
	lastAlert         *RoamingRiskAlert
}

func NewRoamingSentinel(autoStartTunnelFn func() error) *RoamingSentinel {
	return &RoamingSentinel{
		autoStartTunnelFn: autoStartTunnelFn,
		cooldown:          defaultRoamingSentinelAutoCooldown,
		nowFn:             time.Now,
	}
}

func (s *RoamingSentinel) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *RoamingSentinel) SetAutoGuardEnabled(enabled bool) {
	s.mu.Lock()
	s.autoGuardEnabled = enabled
	s.mu.Unlock()
}

func (s *RoamingSentinel) AutoGuardEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autoGuardEnabled
}

func (s *RoamingSentinel) SetAutoStartTunnelFn(fn func() error) {
	s.mu.Lock()
	s.autoStartTunnelFn = fn
	s.mu.Unlock()
}

// Evaluate inspects the current network/tunnel state, updates the alert status, and optionally
// auto-starts Roaming AI Guard (with cooldown debounce) to lock back to the paired router's
// fixed exit IP.
func (s *RoamingSentinel) Evaluate(in RoamingSentinelInput) RoamingSentinelStatus {
	now := s.now()
	checkedAt := now.Format(time.RFC3339)

	var st RoamingSentinelStatus
	switch {
	case !in.RouterPaired:
		st = RoamingSentinelStatus{
			State:          RoamingSentinelStateUnpaired,
			LeftHomeRouter: false,
			ExitConsistent: false,
			AlertActive:    false,
			Severity:       "ok",
			Title:          "尚未配对成蹊路由器",
			Message:        "配对公司或家庭成蹊路由器后，外出移动时可锁定原固定出口 IP，保护强风控 AI 账号安全。",
			CheckedAt:      checkedAt,
		}

	case in.LANVerified || in.RouterConnected:
		st = RoamingSentinelStatus{
			State:          RoamingSentinelStateProtectedLAN,
			LeftHomeRouter: false,
			ExitConsistent: true,
			AlertActive:    false,
			Severity:       "ok",
			Title:          "局域网直连 · 固定出口一致",
			Message:        "当前位于原成蹊路由器局域网内，AI 工具固定出口 IP 保持一致，账号环境稳定安全。",
			CheckedAt:      checkedAt,
		}

	case in.RoamingTunnelActive:
		if in.RoamingFailClosed {
			st = RoamingSentinelStatus{
				State:             RoamingSentinelStateProtectedRoaming,
				LeftHomeRouter:    true,
				ExitConsistent:    true,
				AlertActive:       true,
				Severity:          "warn",
				Title:             "外出护航 · 防抢跑熔断保护中",
				Message:           "已离开原成蹊路由器局域网，随身 AI 护航通道暂未连通，已自动阻断直连避免出口 IP 漂移，请检查网络后重连原路由器。",
				RecommendedAction: "enable_roaming_guard",
				CheckedAt:         checkedAt,
			}
		} else {
			st = RoamingSentinelStatus{
				State:          RoamingSentinelStateProtectedRoaming,
				LeftHomeRouter: true,
				ExitConsistent: true,
				AlertActive:    false,
				Severity:       "ok",
				Title:          "随身 AI 护航已锁定固定出口",
				Message:        "已离开原路由器局域网，当前通过随身 AI 护航回连原成蹊路由器，固定出口 IP 保持一致。",
				CheckedAt:      checkedAt,
			}
		}

	default:
		// Paired, left home/company router LAN, and Roaming AI Guard is NOT active.
		netHint := ""
		if lbl := strings.TrimSpace(in.NetworkLabel); lbl != "" {
			netHint = fmt.Sprintf("（当前网络：%s）", lbl)
		}
		st = RoamingSentinelStatus{
			State:             RoamingSentinelStateUnprotectedAway,
			LeftHomeRouter:    true,
			ExitConsistent:    false,
			AlertActive:       true,
			Severity:          "high",
			Title:             "已离开成蹊路由器 · 固定出口未锁定",
			Message:           fmt.Sprintf("检测到电脑已离开原成蹊路由器局域网%s且随身 AI 护航未开启。直接访问强风控 AI 账号可能因出口 IP 突变触发风控，请立即开启「随身 AI 护航」锁定回原路由器固定出口 IP。", netHint),
			RecommendedAction: "enable_roaming_guard",
			CheckedAt:         checkedAt,
		}

		// Optionally auto-start Roaming AI Guard with debounce cooldown
		s.mu.Lock()
		shouldTrigger := s.autoGuardEnabled && s.autoStartTunnelFn != nil &&
			(s.lastAutoTriggerAt.IsZero() || now.Sub(s.lastAutoTriggerAt) >= s.cooldown)
		var triggerFn func() error
		if shouldTrigger {
			s.lastAutoTriggerAt = now
			triggerFn = s.autoStartTunnelFn
		}
		s.mu.Unlock()

		if triggerFn != nil {
			if err := triggerFn(); err == nil {
				st.AutoTriggered = true
				st.Severity = "warn"
				st.Title = "已自动拉起随身 AI 护航"
				st.Message = "检测到离开原成蹊路由器局域网，已自动开启「随身 AI 护航」锁定回原路由器固定出口 IP，保护强风控 AI 账号安全。"
			}
		}
	}

	s.mu.Lock()
	s.lastStatus = st
	if st.AlertActive {
		s.lastAlert = &RoamingRiskAlert{
			Active:            true,
			Severity:          st.Severity,
			Title:             st.Title,
			Message:           st.Message,
			RecommendedAction: st.RecommendedAction,
			AutoTriggered:     st.AutoTriggered,
			CheckedAt:         st.CheckedAt,
		}
	} else {
		s.lastAlert = nil
	}
	s.mu.Unlock()

	return st
}

// EvaluateFromSnapshot evaluates sentinel status directly from an AutopilotEnvSnapshot.
func (s *RoamingSentinel) EvaluateFromSnapshot(snap AutopilotEnvSnapshot) RoamingSentinelStatus {
	return s.Evaluate(RoamingSentinelInput{
		RouterPaired:        snap.RouterPaired,
		RouterConnected:     snap.RouterConnected,
		LANVerified:         snap.LANVerified,
		RoamingTunnelActive: snap.RoamingTunnelActive,
		RoamingFailClosed:   snap.RoamingFailClosed,
		TargetRegion:        snap.TargetRegion,
	})
}

// Status returns the most recently evaluated sentinel status.
func (s *RoamingSentinel) Status() RoamingSentinelStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastStatus
}

// ActiveAlert returns a copy of the active pre-access risk alert, or nil if none is active.
func (s *RoamingSentinel) ActiveAlert() *RoamingRiskAlert {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastAlert == nil {
		return nil
	}
	cp := *s.lastAlert
	return &cp
}
