package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	onboardCopilotNoticeFilename = "onboard_copilot_notice.json"
	onboardCopilotNoticeTTL      = 30 * time.Minute
)

var onboardCopilotNoticeMu sync.Mutex

// OnboardCopilotNotice is a short-lived UI highlight banner pushed by WorkBuddy via onboard_notify_user.
type OnboardCopilotNotice struct {
	ID        string `json:"id"`
	Stage     string `json:"stage,omitempty"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
	Dismissed bool   `json:"dismissed"`
}

// OnboardNotifyUserResult is returned by MCP tool onboard_notify_user.
type OnboardNotifyUserResult struct {
	OK                bool                  `json:"ok"`
	Notice            *OnboardCopilotNotice `json:"notice,omitempty"`
	CurrentStage      int                   `json:"current_stage,omitempty"`
	CurrentStageKey   string                `json:"current_stage_key,omitempty"`
	CurrentStageTitle string                `json:"current_stage_title,omitempty"`
	NextAction        string                `json:"next_action,omitempty"`
	Error             string                `json:"error,omitempty"`
}

func GetOnboardCopilotNoticePath() string {
	baseDir := filepath.Dir(GetPairingCachePath())
	return filepath.Join(baseDir, onboardCopilotNoticeFilename)
}

func truncateNoticeRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func WriteOnboardCopilotNoticeAt(path, stage, title, message string) (OnboardCopilotNotice, error) {
	cleanTitle := truncateNoticeRunes(title, 120)
	cleanMsg := truncateNoticeRunes(message, 400)
	cleanStage := truncateNoticeRunes(stage, 48)
	if cleanTitle == "" || cleanMsg == "" {
		return OnboardCopilotNotice{}, fmt.Errorf("title 和 message 不能为空")
	}
	now := time.Now()
	notice := OnboardCopilotNotice{
		ID:        fmt.Sprintf("notice-%d", now.UnixNano()),
		Stage:     cleanStage,
		Title:     cleanTitle,
		Message:   cleanMsg,
		CreatedAt: now.Format(time.RFC3339),
		Dismissed: false,
	}
	raw, err := json.MarshalIndent(notice, "", "  ")
	if err != nil {
		return OnboardCopilotNotice{}, err
	}
	raw = append(raw, '\n')
	onboardCopilotNoticeMu.Lock()
	defer onboardCopilotNoticeMu.Unlock()
	if err := writeFileAtomicMode(path, raw, 0o600); err != nil {
		return OnboardCopilotNotice{}, err
	}
	return notice, nil
}

func ReadActiveOnboardCopilotNoticeAt(path string, now time.Time) (*OnboardCopilotNotice, bool) {
	onboardCopilotNoticeMu.Lock()
	raw, err := os.ReadFile(path)
	onboardCopilotNoticeMu.Unlock()
	if err != nil {
		return nil, false
	}
	var notice OnboardCopilotNotice
	if err := json.Unmarshal(stripUTF8BOM(raw), &notice); err != nil {
		return nil, false
	}
	if notice.Dismissed || strings.TrimSpace(notice.Title) == "" || strings.TrimSpace(notice.Message) == "" {
		return nil, false
	}
	if ts, err := time.Parse(time.RFC3339, notice.CreatedAt); err == nil {
		if now.Sub(ts) > onboardCopilotNoticeTTL {
			return nil, false
		}
	}
	return &notice, true
}

func DismissOnboardCopilotNoticeAt(path string) error {
	onboardCopilotNoticeMu.Lock()
	defer onboardCopilotNoticeMu.Unlock()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var notice OnboardCopilotNotice
	if err := json.Unmarshal(stripUTF8BOM(raw), &notice); err != nil {
		_ = os.Remove(path)
		return nil
	}
	notice.Dismissed = true
	out, err := json.MarshalIndent(notice, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	return writeFileAtomicMode(path, out, 0o600)
}

func (s *LocalMCPServer) runOnboardNotifyUser(ctx context.Context, stage, title, message string) OnboardNotifyUserResult {
	noticePath := GetOnboardCopilotNoticePath()
	if s != nil && s.onboard != nil && s.onboard.pairingPath != nil {
		if p := strings.TrimSpace(s.onboard.pairingPath()); p != "" {
			noticePath = filepath.Join(filepath.Dir(p), onboardCopilotNoticeFilename)
		}
	}
	notice, err := WriteOnboardCopilotNoticeAt(noticePath, stage, title, message)
	if err != nil {
		return OnboardNotifyUserResult{OK: false, Error: err.Error()}
	}

	offline := s.offline
	if offline == nil {
		offline = defaultOnboardOfflineDeps()
		if s.onboard != nil {
			offline.onboard = s.onboard
		}
	}
	env := DefaultPathsEnv()
	if s.onboard != nil && s.onboard.pathsEnv != nil {
		env = s.onboard.pathsEnv()
	}
	prog := CollectOnboardProgressLive(ctx, env, s.app, offline)

	return OnboardNotifyUserResult{
		OK:                true,
		Notice:            &notice,
		CurrentStage:      prog.CurrentStage,
		CurrentStageKey:   prog.CurrentStageKey,
		CurrentStageTitle: prog.CurrentStageTitle,
		NextAction:        prog.NextAction,
	}
}
