package main

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultResumeHealDebounce coalesces rapid Windows WM_POWERBROADCAST + NotifyAddrChange/NotifyRouteChange
	// bursts right after laptop lid-open or Wi-Fi/hotspot switch before probing the router and EasyTier tunnel.
	DefaultResumeHealDebounce = 2500 * time.Millisecond

	// DefaultResumeHealCooldown enforces a minimum spacing between completed auto-heal runs so flaky networks
	// never trigger reconnect storms.
	DefaultResumeHealCooldown = 15 * time.Second

	// DefaultResumeHealTimeout bounds a single background auto-heal probe + reconnect cycle.
	DefaultResumeHealTimeout = 12 * time.Second
)

// ResumeHealEvent records the latest silent auto-heal result triggered by sleep/wake or network switch.
// Strictly white-box and sanitized: never stores public IPs, tokens, or credentials.
type ResumeHealEvent struct {
	Trigger           string `json:"trigger"`                       // "power_resume" | "network_change"
	TriggeredAt       string `json:"triggered_at"`                  // RFC3339 UTC
	CompletedAt       string `json:"completed_at"`                  // RFC3339 UTC
	Outcome           string `json:"outcome"`                       // "healthy" | "reconnected" | "degraded" | "skipped_lan" | "skipped_idle"
	ActionTaken       string `json:"action_taken"`                  // concise human-readable action
	RouterReachable   bool   `json:"router_reachable"`
	ExitProfileReady  bool   `json:"exit_profile_ready"`
	TunnelReconnected bool   `json:"tunnel_reconnected"`
	Summary           string `json:"summary"`                       // compact single-line summary
}

// ResumeHealStatus is exposed in /api/status and onboard_diag_summary.
type ResumeHealStatus struct {
	InProgress bool             `json:"in_progress"`
	TotalHeals int              `json:"total_heals"`
	LastEvent  *ResumeHealEvent `json:"last_event,omitempty"`
}

// ResumeAutoHealCoordinator debounces and rate-limits sleep/wake and network-change auto-heal cycles.
// Platform-agnostic pure-Go state machine; Windows wires WM_POWERBROADCAST & NotifyAddrChange/NotifyRouteChange,
// while non-Windows platforms degrade gracefully without OS-specific hooks.
type ResumeAutoHealCoordinator struct {
	mu             sync.Mutex
	debounce       time.Duration
	minCooldown    time.Duration
	runTimeout     time.Duration
	nowFn          func() time.Time
	healFn         func(ctx context.Context, trigger string) ResumeHealEvent
	onDoneFn       func(ev ResumeHealEvent)
	timer          *time.Timer
	timerGen       uint64
	pendingTrigger string
	running        bool
	rerunNeeded    bool
	rerunTrigger   string
	lastRunAt      time.Time
	lastEvent      *ResumeHealEvent
	totalHeals     int
	stopped        bool
	baseCtx        context.Context
	cancelBase     context.CancelFunc
}

func NewResumeAutoHealCoordinator(
	debounce time.Duration,
	minCooldown time.Duration,
	healFn func(ctx context.Context, trigger string) ResumeHealEvent,
) *ResumeAutoHealCoordinator {
	if debounce <= 0 {
		debounce = DefaultResumeHealDebounce
	}
	if minCooldown <= 0 {
		minCooldown = DefaultResumeHealCooldown
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &ResumeAutoHealCoordinator{
		debounce:    debounce,
		minCooldown: minCooldown,
		runTimeout:  DefaultResumeHealTimeout,
		nowFn:       time.Now,
		healFn:      healFn,
		baseCtx:     ctx,
		cancelBase:  cancel,
	}
}

func (c *ResumeAutoHealCoordinator) SetOnDone(fn func(ev ResumeHealEvent)) {
	c.mu.Lock()
	c.onDoneFn = fn
	c.mu.Unlock()
}

func normalizeResumeTrigger(trigger string) string {
	switch strings.ToLower(strings.TrimSpace(trigger)) {
	case "power_resume", "resume", "wake":
		return "power_resume"
	default:
		return "network_change"
	}
}

func mergeResumeTriggers(existing, incoming string) string {
	inc := normalizeResumeTrigger(incoming)
	if existing == "" {
		return inc
	}
	// Preserve higher-priority power_resume when network_change bursts follow immediately after wake.
	if existing == "power_resume" || inc == "power_resume" {
		return "power_resume"
	}
	return inc
}

// Notify schedules a debounced, cooldown-guarded auto-heal cycle.
func (c *ResumeAutoHealCoordinator) Notify(trigger string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped || c.healFn == nil {
		return
	}
	trig := normalizeResumeTrigger(trigger)
	if c.running {
		c.rerunNeeded = true
		c.rerunTrigger = mergeResumeTriggers(c.rerunTrigger, trig)
		return
	}
	c.pendingTrigger = mergeResumeTriggers(c.pendingTrigger, trig)
	delay := c.computeNextDelayLocked()
	c.armTimerLocked(delay)
}

func (c *ResumeAutoHealCoordinator) computeNextDelayLocked() time.Duration {
	delay := c.debounce
	if !c.lastRunAt.IsZero() {
		elapsed := c.nowFn().Sub(c.lastRunAt)
		if elapsed < c.minCooldown {
			rem := c.minCooldown - elapsed
			if rem > delay {
				delay = rem
			}
		}
	}
	if delay < 0 {
		delay = 0
	}
	return delay
}

func (c *ResumeAutoHealCoordinator) armTimerLocked(delay time.Duration) {
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timerGen++
	gen := c.timerGen
	c.timer = time.AfterFunc(delay, func() {
		c.fireScheduled(gen)
	})
}

func (c *ResumeAutoHealCoordinator) fireScheduled(gen uint64) {
	c.mu.Lock()
	if c.stopped || c.running || c.healFn == nil || gen != c.timerGen {
		c.mu.Unlock()
		return
	}
	trigger := c.pendingTrigger
	if trigger == "" {
		trigger = "network_change"
	}
	c.pendingTrigger = ""
	c.timer = nil
	c.running = true
	fn := c.healFn
	timeout := c.runTimeout
	baseCtx := c.baseCtx
	startedAt := c.nowFn().UTC()
	c.mu.Unlock()

	if timeout <= 0 {
		timeout = DefaultResumeHealTimeout
	}
	ctx, cancel := context.WithTimeout(baseCtx, timeout)
	ev := fn(ctx, trigger)
	cancel()

	finishedAt := c.nowFn().UTC()
	if strings.TrimSpace(ev.Trigger) == "" {
		ev.Trigger = trigger
	}
	if strings.TrimSpace(ev.TriggeredAt) == "" {
		ev.TriggeredAt = startedAt.Format(time.RFC3339)
	}
	if strings.TrimSpace(ev.CompletedAt) == "" {
		ev.CompletedAt = finishedAt.Format(time.RFC3339)
	}

	c.mu.Lock()
	c.running = false
	c.lastRunAt = finishedAt
	evCopy := ev
	c.lastEvent = &evCopy
	if ev.TunnelReconnected || ev.Outcome == "reconnected" {
		c.totalHeals++
	}
	stoppedNow := c.stopped
	onDone := c.onDoneFn
	if !stoppedNow && c.rerunNeeded {
		nextTrig := c.rerunTrigger
		c.rerunNeeded = false
		c.rerunTrigger = ""
		c.pendingTrigger = mergeResumeTriggers(c.pendingTrigger, nextTrig)
		c.armTimerLocked(c.computeNextDelayLocked())
	}
	c.mu.Unlock()

	if !stoppedNow && onDone != nil {
		onDone(evCopy)
	}
}

// Status returns a concurrency-safe snapshot of the latest auto-heal status.
func (c *ResumeAutoHealCoordinator) Status() ResumeHealStatus {
	if c == nil {
		return ResumeHealStatus{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := ResumeHealStatus{
		InProgress: c.running,
		TotalHeals: c.totalHeals,
	}
	if c.lastEvent != nil {
		cp := *c.lastEvent
		st.LastEvent = &cp
	}
	return st
}

// Stop cancels pending timers and active heal contexts cleanly on app shutdown.
func (c *ResumeAutoHealCoordinator) Stop() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.stopped = true
	c.timerGen++
	c.rerunNeeded = false
	c.pendingTrigger = ""
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	cancel := c.cancelBase
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}
