package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// WeeklyValueStats captures the minimalist weekly value report card counters.
type WeeklyValueStats struct {
	WeekKey             string `json:"week_key"`
	GuardMinutes        int64  `json:"guard_minutes"`
	AutoHeals           int    `json:"auto_heals"`
	SharedCLISavedCalls int    `json:"shared_cli_saved_calls"`
	DLPInterceptions    int64  `json:"dlp_interceptions"`
	FastFixHits         int    `json:"fast_fix_hits"`
	UpdatedAt           string `json:"updated_at"`
}

type valueStatsFilePayload struct {
	Current      WeeklyValueStats  `json:"current"`
	PreviousWeek *WeeklyValueStats `json:"previous_week,omitempty"`
}

// ValueStatsTracker maintains thread-safe weekly value counters with automatic
// ISO year-week rollover and lightweight local JSON persistence (value_stats.json).
type ValueStatsTracker struct {
	mu                 sync.Mutex
	filePath           string
	nowFn              func() time.Time
	current            WeeklyValueStats
	previous           *WeeklyValueStats
	lastSyncedDLPTotal int64
}

// DefaultValueStatsPath returns the default local path for value_stats.json.
func DefaultValueStatsPath() string {
	return filepath.Join(filepath.Dir(GetHelperSettingsPath()), "value_stats.json")
}

// ISOWeekKey formats a timestamp into an ISO year-week key such as "2026-W51".
func ISOWeekKey(t time.Time) string {
	year, week := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

// NewValueStatsTracker creates a ValueStatsTracker backed by filePath.
func NewValueStatsTracker(filePath string) *ValueStatsTracker {
	p := strings.TrimSpace(filePath)
	if p == "" {
		p = DefaultValueStatsPath()
	}
	t := &ValueStatsTracker{
		filePath: p,
		nowFn:    time.Now,
	}
	t.loadLocked()
	t.rolloverIfNeededLocked(t.now())
	return t
}

func (t *ValueStatsTracker) now() time.Time {
	if t != nil && t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

func (t *ValueStatsTracker) rolloverIfNeededLocked(now time.Time) bool {
	weekKey := ISOWeekKey(now)
	if t.current.WeekKey == "" {
		t.current = WeeklyValueStats{
			WeekKey:   weekKey,
			UpdatedAt: now.Format(time.RFC3339),
		}
		return false
	}
	if t.current.WeekKey == weekKey {
		return false
	}
	prev := t.current
	t.previous = &prev
	t.current = WeeklyValueStats{
		WeekKey:   weekKey,
		UpdatedAt: now.Format(time.RFC3339),
	}
	return true
}

// AddGuardMinutes adds n minutes of active network/AI guard time for the current week.
func (t *ValueStatsTracker) AddGuardMinutes(n int64) {
	if n <= 0 {
		return
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	t.rolloverIfNeededLocked(now)
	t.current.GuardMinutes += n
	t.current.UpdatedAt = now.Format(time.RFC3339)
	_ = t.saveLocked()
}

// RecordAutoHeal records a completed self-healing repair; if fastFix is true,
// it also increments the 0-token distilled fast-fix counter.
func (t *ValueStatsTracker) RecordAutoHeal(fastFix bool) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	t.rolloverIfNeededLocked(now)
	t.current.AutoHeals++
	if fastFix {
		t.current.FastFixHits++
	}
	t.current.UpdatedAt = now.Format(time.RFC3339)
	_ = t.saveLocked()
}

// RecordSharedCLICall records one local shared CLI/compute call that saved cloud API spend.
func (t *ValueStatsTracker) RecordSharedCLICall() {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	t.rolloverIfNeededLocked(now)
	t.current.SharedCLISavedCalls++
	t.current.UpdatedAt = now.Format(time.RFC3339)
	_ = t.saveLocked()
}

// SyncDLPInterceptions synchronizes the monotonic total interception count from LocalDLPShield
// into the current ISO week's delta counter.
func (t *ValueStatsTracker) SyncDLPInterceptions(total int64) {
	if total < 0 {
		return
	}
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	rolled := t.rolloverIfNeededLocked(now)
	var delta int64
	if total >= t.lastSyncedDLPTotal {
		delta = total - t.lastSyncedDLPTotal
	} else {
		// Process restarted so the in-memory LocalDLPShield counter started from 0 again.
		delta = total
	}
	t.lastSyncedDLPTotal = total
	if delta > 0 {
		t.current.DLPInterceptions += delta
		t.current.UpdatedAt = now.Format(time.RFC3339)
		_ = t.saveLocked()
	} else if rolled {
		_ = t.saveLocked()
	}
}

// Snapshot returns the current week's value statistics (performing week rollover if needed).
func (t *ValueStatsTracker) Snapshot() WeeklyValueStats {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.rolloverIfNeededLocked(now) {
		_ = t.saveLocked()
	}
	return t.current
}

// PreviousWeekSnapshot returns an optional copy of the previous week's archived summary.
func (t *ValueStatsTracker) PreviousWeekSnapshot() *WeeklyValueStats {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.rolloverIfNeededLocked(now) {
		_ = t.saveLocked()
	}
	if t.previous == nil {
		return nil
	}
	cp := *t.previous
	return &cp
}

func (t *ValueStatsTracker) loadLocked() {
	raw, err := os.ReadFile(t.filePath)
	if err != nil {
		return
	}
	var payload valueStatsFilePayload
	if err := json.Unmarshal(stripUTF8BOM(raw), &payload); err != nil {
		return
	}
	if strings.TrimSpace(payload.Current.WeekKey) != "" {
		t.current = payload.Current
	}
	if payload.PreviousWeek != nil && strings.TrimSpace(payload.PreviousWeek.WeekKey) != "" {
		cp := *payload.PreviousWeek
		t.previous = &cp
	}
}

func (t *ValueStatsTracker) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(t.filePath), 0o755); err != nil {
		return err
	}
	payload := valueStatsFilePayload{
		Current:      t.current,
		PreviousWeek: t.previous,
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(t.filePath, data, 0o600)
}
