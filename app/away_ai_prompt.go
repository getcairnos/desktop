package main

import (
	"fmt"
	"strings"
	"time"
)

const AwayAIPromptDismissCooldown = 24 * time.Hour

// AwayAIPromptStatus describes the just-in-time context-aware guidance shown when the user
// is away from the paired Cairn LAN and launches an overseas AI client without roaming active.
type AwayAIPromptStatus struct {
	Active         bool   `json:"active"`
	AppName        string `json:"app_name,omitempty"`
	RouterIP       string `json:"router_ip,omitempty"`
	Message        string `json:"message,omitempty"`
	DismissedUntil string `json:"dismissed_until,omitempty"`
}

// AwayAIPromptInput holds the pure inputs for evaluating AwayAIPromptStatus.
type AwayAIPromptInput struct {
	Now                time.Time
	HasPairedRouter    bool
	RouterIP           string
	OnCairnLAN         bool
	RoamingConnected   bool
	RoamingAutoEnabled bool
	DetectedAIAppName  string
	DismissedUntil     time.Time
}

// ComputeAwayAIPrompt evaluates whether the away-from-LAN AI guidance should be active.
// Strict trigger condition:
//   hasPairedRouter && !onCairnLAN && !roamingConnected && !roamingAutoEnabled && detectedAIApp != ""
//   && now is not inside the 24h dismiss cooldown window.
func ComputeAwayAIPrompt(in AwayAIPromptInput) AwayAIPromptStatus {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	appName := strings.TrimSpace(in.DetectedAIAppName)
	if !in.HasPairedRouter || in.OnCairnLAN || in.RoamingConnected || in.RoamingAutoEnabled || appName == "" {
		return AwayAIPromptStatus{Active: false}
	}
	if !in.DismissedUntil.IsZero() && now.Before(in.DismissedUntil) {
		return AwayAIPromptStatus{
			Active:         false,
			DismissedUntil: in.DismissedUntil.UTC().Format(time.RFC3339),
		}
	}
	return AwayAIPromptStatus{
		Active:   true,
		AppName:  appName,
		RouterIP: strings.TrimSpace(in.RouterIP),
		Message:  fmt.Sprintf("为避免出口 IP 变化触发账号风控，是否开启「随身 AI 护航」经我的路由器安全访问？"),
	}
}

// PickOverseasAIAppName selects the first matched overseas AI client/tool from process catalog results.
func PickOverseasAIAppName(matched []MatchedAIProcess) string {
	for _, m := range matched {
		eco := strings.ToLower(strings.TrimSpace(m.EcosystemID))
		switch eco {
		case "claude", "openai", "cursor", "windsurf", "google", "anthropic", "gemini":
			name := strings.TrimSpace(m.DisplayName)
			if name == "" {
				name = strings.TrimSpace(m.AppID)
			}
			if name != "" {
				return name
			}
		}
	}
	return ""
}
