package computecore

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultClaudeCLIMaxConcurrent enforces strict single-concurrency serialization for claude-cli.
	DefaultClaudeCLIMaxConcurrent = 1

	// DefaultGatewayUsageLimitCooldown is used when a CLI hits a 5-hour rolling usage limit
	// and no explicit reset time can be parsed from stdout/stderr.
	DefaultGatewayUsageLimitCooldown = 30 * time.Minute

	// DefaultClaudeMinInterval and DefaultClaudeMaxJitter add human-rhythm pacing (1.5s - 3.0s)
	// between consecutive claude-cli requests.
	DefaultClaudeMinInterval = 1500 * time.Millisecond
	DefaultClaudeMaxJitter   = 1500 * time.Millisecond

	// Structured OpenAI-compatible error codes shared between cairn-compute-agent and ai-service.
	ErrCodeAccountRestricted  = "account_restricted"
	ErrCodeCLIUsageLimit      = "cli_usage_limit"
	ErrCodeWarmupQuotaReached = "warmup_quota_reached"

	// WarmupPreset7Day is the recommended 7-day new-account gentle warm-up preset.
	WarmupPreset7Day           = "warmup_7d"
	DefaultWarmup7DayDailyCap  = 40
	DefaultWarmup7DayHourlyCap = 10

	minParsedResetCooldown = 1 * time.Minute
	maxParsedResetCooldown = 6 * time.Hour
)

// WarmupQuotaConfig configures soft daily/hourly request guardrails for high-risk CLI engines
// (e.g. a new Claude account during its first 7 days). Single source of truth for the compute node.
type WarmupQuotaConfig struct {
	Enabled   bool     `json:"enabled"`
	Preset    string   `json:"preset,omitempty"`     // "" | "warmup_7d" | "custom"
	DailyCap  int      `json:"daily_cap,omitempty"`  // e.g. 40 for warmup_7d
	HourlyCap int      `json:"hourly_cap,omitempty"` // e.g. 10 for warmup_7d
	Engines   []string `json:"engines,omitempty"`    // default ["claude-cli"] when empty
}

// Warmup7DayPresetConfig returns the recommended 7-day new-account warm-up soft quota preset.
func Warmup7DayPresetConfig() WarmupQuotaConfig {
	return WarmupQuotaConfig{
		Enabled:   true,
		Preset:    WarmupPreset7Day,
		DailyCap:  DefaultWarmup7DayDailyCap,
		HourlyCap: DefaultWarmup7DayHourlyCap,
		Engines:   []string{"claude-cli"},
	}
}

// NormalizeWarmupQuotaConfig normalizes preset defaults and engine IDs without altering Enabled.
func NormalizeWarmupQuotaConfig(cfg WarmupQuotaConfig) WarmupQuotaConfig {
	cfg.Preset = strings.ToLower(strings.TrimSpace(cfg.Preset))
	if cfg.Preset == WarmupPreset7Day {
		if cfg.DailyCap <= 0 {
			cfg.DailyCap = DefaultWarmup7DayDailyCap
		}
		if cfg.HourlyCap <= 0 {
			cfg.HourlyCap = DefaultWarmup7DayHourlyCap
		}
	}
	if cfg.DailyCap < 0 {
		cfg.DailyCap = 0
	}
	if cfg.HourlyCap < 0 {
		cfg.HourlyCap = 0
	}
	if len(cfg.Engines) > 0 {
		clean := make([]string, 0, len(cfg.Engines))
		seen := make(map[string]bool, len(cfg.Engines))
		for _, e := range cfg.Engines {
			id := strings.ToLower(strings.TrimSpace(e))
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			clean = append(clean, id)
		}
		cfg.Engines = clean
	}
	return cfg
}

// AppliesTo reports whether the warm-up quota guardrail applies to engineID.
func (c WarmupQuotaConfig) AppliesTo(engineID string) bool {
	if !c.Enabled {
		return false
	}
	if c.DailyCap <= 0 && c.HourlyCap <= 0 {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false
	}
	if len(c.Engines) == 0 {
		return id == "claude-cli"
	}
	for _, e := range c.Engines {
		if strings.ToLower(strings.TrimSpace(e)) == id {
			return true
		}
	}
	return false
}

// WarmupEngineUsage reports live warm-up soft quota counters for one engine.
type WarmupEngineUsage struct {
	Enabled    bool `json:"enabled"`
	HourlyUsed int  `json:"hourly_used"`
	HourlyCap  int  `json:"hourly_cap,omitempty"`
	DailyUsed  int  `json:"daily_used"`
	DailyCap   int  `json:"daily_cap,omitempty"`
}

type warmupEngineBucket struct {
	dayKey     string
	dayCount   int
	hourStamps []time.Time
}

type warmupQuotaTracker struct {
	mu      sync.Mutex
	buckets map[string]*warmupEngineBucket
}

func newWarmupQuotaTracker() *warmupQuotaTracker {
	return &warmupQuotaTracker{
		buckets: make(map[string]*warmupEngineBucket),
	}
}

func (t *warmupQuotaTracker) pruneLocked(b *warmupEngineBucket, now time.Time) {
	day := now.Format("2006-01-02")
	if b.dayKey != day {
		b.dayKey = day
		b.dayCount = 0
	}
	cutoff := now.Add(-time.Hour)
	idx := 0
	for idx < len(b.hourStamps) && !b.hourStamps[idx].After(cutoff) {
		idx++
	}
	if idx > 0 {
		b.hourStamps = append([]time.Time(nil), b.hourStamps[idx:]...)
	}
}

// CheckAndAdmit checks hourly/daily soft caps and records the request if admitted.
func (t *warmupQuotaTracker) CheckAndAdmit(engineID string, cfg WarmupQuotaConfig, now time.Time) (allowed bool, retryAfter time.Duration, msg string) {
	norm := NormalizeWarmupQuotaConfig(cfg)
	if !norm.AppliesTo(engineID) {
		return true, 0, ""
	}
	id := strings.ToLower(strings.TrimSpace(engineID))
	t.mu.Lock()
	defer t.mu.Unlock()

	b := t.buckets[id]
	if b == nil {
		b = &warmupEngineBucket{dayKey: now.Format("2006-01-02")}
		t.buckets[id] = b
	}
	t.pruneLocked(b, now)

	if norm.HourlyCap > 0 && len(b.hourStamps) >= norm.HourlyCap {
		wait := b.hourStamps[0].Add(time.Hour).Sub(now)
		if wait < 60*time.Second {
			wait = 60 * time.Second
		}
		return false, wait, fmt.Sprintf("引擎 %s 已达温和养号每小时软上限（%d/%d），请稍后再试或自动回退按量 API", engineID, len(b.hourStamps), norm.HourlyCap)
	}
	if norm.DailyCap > 0 && b.dayCount >= norm.DailyCap {
		nextDay := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
		wait := nextDay.Sub(now)
		if wait < 60*time.Second {
			wait = 60 * time.Second
		}
		if wait > 24*time.Hour {
			wait = 24 * time.Hour
		}
		return false, wait, fmt.Sprintf("引擎 %s 已达温和养号每日软上限（%d/%d），已暂停新请求以保护账号", engineID, b.dayCount, norm.DailyCap)
	}

	b.hourStamps = append(b.hourStamps, now)
	b.dayCount++
	return true, 0, ""
}

// UsageFor returns the current warm-up usage counters for engineID without mutating counts.
func (t *warmupQuotaTracker) UsageFor(engineID string, cfg WarmupQuotaConfig, now time.Time) WarmupEngineUsage {
	norm := NormalizeWarmupQuotaConfig(cfg)
	out := WarmupEngineUsage{
		Enabled:   norm.AppliesTo(engineID),
		HourlyCap: norm.HourlyCap,
		DailyCap:  norm.DailyCap,
	}
	id := strings.ToLower(strings.TrimSpace(engineID))
	t.mu.Lock()
	defer t.mu.Unlock()
	if b := t.buckets[id]; b != nil {
		t.pruneLocked(b, now)
		out.HourlyUsed = len(b.hourStamps)
		out.DailyUsed = b.dayCount
	}
	return out
}

// Reset clears in-memory warm-up counters for engineID (or all engines if engineID is empty).
func (t *warmupQuotaTracker) Reset(engineID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		t.buckets = make(map[string]*warmupEngineBucket)
		return
	}
	delete(t.buckets, id)
}

// CLIErrorKind classifies CLI stdout/stderr failure modes for accurate circuit-breaking.
type CLIErrorKind string

const (
	CLIErrorNone              CLIErrorKind = ""
	CLIErrorAccountRestricted CLIErrorKind = ErrCodeAccountRestricted
	CLIErrorUsageLimit        CLIErrorKind = ErrCodeCLIUsageLimit
)

// CLIErrorClassification describes a classified CLI failure.
type CLIErrorClassification struct {
	Kind       CLIErrorKind
	HTTPStatus int
	ErrorType  string
	Code       string
	Reason     string
	RetryAfter time.Duration
	ResetAt    time.Time
}

var (
	reRFC3339Time  = regexp.MustCompile(`20\d{2}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	reRelHourMin   = regexp.MustCompile(`(?i)\b(?:in|after|wait)\s+(?:(\d+)\s*(?:h|hr|hrs|hour|hours)\s*)?(?:(\d+)\s*(?:m|min|mins|minute|minutes))\b`)
	reRelHourOnly  = regexp.MustCompile(`(?i)\b(?:in|after|wait)\s+(\d+)\s*(?:h|hr|hrs|hour|hours)\b`)
	reRelSecOnly   = regexp.MustCompile(`(?i)\b(?:in|after|wait)\s+(\d+)\s*(?:s|sec|secs|second|seconds)\b`)
	reClockResetAt = regexp.MustCompile(`(?i)\b(?:resets?|reset|try again)\s+(?:at\s+)?(?:(\d{1,2}):(\d{2})\s*(am|pm)?|(\d{1,2})\s*(am|pm))\b`)
	reHTTP429      = regexp.MustCompile(`(?i)(?:\b(?:http(?:/[0-9.]+)?|status|code|error)\s*[:=]?\s*429\b|\b429\s+(?:too\s+many|rate\s+limit))`)
)

// ClassifyCLIError distinguishes permanent account restriction / auth revocation (hard circuit, HTTP 403)
// from 5-hour rolling usage / rate limits (long cooldown + Retry-After, HTTP 429).
func ClassifyCLIError(raw string, now time.Time, defaultUsageCooldown time.Duration) CLIErrorClassification {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if lower == "" {
		return CLIErrorClassification{}
	}

	// Priority 1: Account restricted / disabled / auth revoked -> HARD CIRCUIT (HTTP 403).
	for _, needle := range []string{
		"claude.ai/restricted",
		"account restricted",
		"account is restricted",
		"account has been restricted",
		"account disabled",
		"account has been disabled",
		"account suspended",
		"account banned",
		"organization has been disabled",
		"invalid_grant",
		"authentication_error",
		"oauth token revoked",
		"token has been revoked",
		"unauthorized",
		"not logged in",
		"please run /login",
		"login required",
	} {
		if strings.Contains(lower, needle) {
			return CLIErrorClassification{
				Kind:       CLIErrorAccountRestricted,
				HTTPStatus: 403,
				ErrorType:  "permission_error",
				Code:       ErrCodeAccountRestricted,
				Reason:     needle,
			}
		}
	}

	// Priority 2: 5-hour rolling usage limit / rate limit -> LONG COOLDOWN (HTTP 429).
	matchedUsageReason := ""
	for _, needle := range []string{
		"usage limit",
		"5-hour",
		"5 hour",
		"five hour",
		"limit reached",
		"reached your limit",
		"session limit",
		"rate limit",
		"rate_limit",
		"too many requests",
		"resets at",
		"reset at",
		"quota exceeded",
		"insufficient_quota",
		"overloaded",
	} {
		if strings.Contains(lower, needle) {
			matchedUsageReason = needle
			break
		}
	}
	if matchedUsageReason == "" && reHTTP429.MatchString(raw) {
		matchedUsageReason = "http_429"
	}
	if matchedUsageReason != "" {
		if defaultUsageCooldown <= 0 {
			defaultUsageCooldown = DefaultGatewayUsageLimitCooldown
		}
		wait, resetAt, ok := ParseResetDuration(raw, now)
		if !ok || wait <= 0 {
			wait = defaultUsageCooldown
			resetAt = now.Add(wait)
		}
		return CLIErrorClassification{
			Kind:       CLIErrorUsageLimit,
			HTTPStatus: 429,
			ErrorType:  "rate_limit_error",
			Code:       ErrCodeCLIUsageLimit,
			Reason:     matchedUsageReason,
			RetryAfter: wait,
			ResetAt:    resetAt,
		}
	}

	return CLIErrorClassification{}
}

// ParseResetDuration attempts to extract a reset timestamp or relative wait duration
// from CLI rate-limit / usage-limit output.
func ParseResetDuration(raw string, now time.Time) (time.Duration, time.Time, bool) {
	if now.IsZero() {
		now = time.Now()
	}
	clamp := func(d time.Duration) (time.Duration, time.Time, bool) {
		if d <= 0 {
			return 0, time.Time{}, false
		}
		if d < minParsedResetCooldown {
			d = minParsedResetCooldown
		}
		if d > maxParsedResetCooldown {
			d = maxParsedResetCooldown
		}
		return d, now.Add(d), true
	}

	// 1. ISO-8601 / RFC3339 timestamp
	if m := reRFC3339Time.FindString(raw); m != "" {
		if ts, err := time.Parse(time.RFC3339, m); err == nil && ts.After(now) {
			return clamp(ts.Sub(now))
		}
	}

	// 2. Relative hours + minutes (e.g. "in 2 hours 15 minutes", "in 45 minutes")
	if m := reRelHourMin.FindStringSubmatch(raw); len(m) == 3 {
		var dur time.Duration
		if m[1] != "" {
			if h, err := strconv.Atoi(m[1]); err == nil && h > 0 {
				dur += time.Duration(h) * time.Hour
			}
		}
		if m[2] != "" {
			if min, err := strconv.Atoi(m[2]); err == nil && min > 0 {
				dur += time.Duration(min) * time.Minute
			}
		}
		if dur > 0 {
			return clamp(dur)
		}
	}

	// 3. Relative hours only (e.g. "in 3 hours")
	if m := reRelHourOnly.FindStringSubmatch(raw); len(m) == 2 {
		if h, err := strconv.Atoi(m[1]); err == nil && h > 0 {
			return clamp(time.Duration(h) * time.Hour)
		}
	}

	// 4. Relative seconds (e.g. "in 120 seconds")
	if m := reRelSecOnly.FindStringSubmatch(raw); len(m) == 2 {
		if sec, err := strconv.Atoi(m[1]); err == nil && sec > 0 {
			return clamp(time.Duration(sec) * time.Second)
		}
	}

	// 5. Clock time (e.g. "resets at 3:00 PM", "resets at 15:30", "resets 4pm")
	// Requires either HH:MM or explicit AM/PM so phrases like "try again 5 times" never match.
	if m := reClockResetAt.FindStringSubmatch(raw); len(m) == 6 {
		var hourStr, minStr, ampm string
		if m[1] != "" {
			hourStr, minStr, ampm = m[1], m[2], strings.ToLower(m[3])
		} else {
			hourStr, ampm = m[4], strings.ToLower(m[5])
		}
		hour, hErr := strconv.Atoi(hourStr)
		min := 0
		if minStr != "" {
			var mErr error
			min, mErr = strconv.Atoi(minStr)
			if mErr != nil || min < 0 || min > 59 {
				return 0, time.Time{}, false
			}
		}
		if hErr != nil || hour < 0 || hour > 23 {
			return 0, time.Time{}, false
		}
		if ampm == "pm" && hour >= 1 && hour <= 11 {
			hour += 12
		} else if ampm == "am" && hour == 12 {
			hour = 0
		}
		if hour > 23 {
			return 0, time.Time{}, false
		}
		cand := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, now.Location())
		if !cand.After(now) {
			if ampm == "" && hour >= 1 && hour <= 11 {
				candPM := cand.Add(12 * time.Hour)
				if candPM.After(now) && candPM.Sub(now) <= maxParsedResetCooldown {
					return clamp(candPM.Sub(now))
				}
			}
			cand = cand.Add(24 * time.Hour)
		}
		if cand.Sub(now) <= maxParsedResetCooldown {
			return clamp(cand.Sub(now))
		}
	}

	return 0, time.Time{}, false
}

// RetryAfterSeconds rounds a duration up to positive integer seconds for HTTP Retry-After.
func RetryAfterSeconds(d time.Duration) int {
	sec := int(math.Ceil(d.Seconds()))
	if sec < 1 {
		return 1
	}
	return sec
}

// EngineHealthState exposes per-engine hard-circuit, cooldown, and warm-up quota state in /health and status views.
type EngineHealthState struct {
	Engine           string `json:"engine"`
	State            string `json:"state"` // "ready" | "cooldown" | "account_restricted" | "installed_unauthed"
	Code             string `json:"code,omitempty"`
	Reason           string `json:"reason,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Until            string `json:"until,omitempty"`
	RemainingSeconds int    `json:"remaining_seconds,omitempty"`
	TrippedAt        string `json:"tripped_at,omitempty"`
	HourlyUsed       int    `json:"hourly_used,omitempty"`
	HourlyCap        int    `json:"hourly_cap,omitempty"`
	DailyUsed        int    `json:"daily_used,omitempty"`
	DailyCap         int    `json:"daily_cap,omitempty"`
}
