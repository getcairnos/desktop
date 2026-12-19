package main

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultNetChangeDebounce coalesces rapid bursts of Windows addr/route change events
	// during Wi-Fi <-> hotspot switches into a single live network probe.
	DefaultNetChangeDebounce = 300 * time.Millisecond

	// DefaultNetChangeMaxWait caps how long continuous OS route/DHCP/IPv6 event bursts
	// can defer a debounced probe, preventing starvation during interface bring-up.
	DefaultNetChangeMaxWait = 800 * time.Millisecond

	// DefaultGatewayPollInterval is used only if Windows NotifyAddrChange/NotifyRouteChange
	// fails to initialize and falls back to lightweight local gateway fingerprint polling.
	DefaultGatewayPollInterval = 3 * time.Second
)

// DebouncedTrigger coalesces bursts of events within a trailing debounce window
// into a single callback invocation, while guaranteeing execution within maxWait
// even under continuous event bursts.
type DebouncedTrigger struct {
	mu        sync.Mutex
	debounce  time.Duration
	maxWait   time.Duration
	onTrigger func()
	timer     *time.Timer
	firstFire time.Time
	seq       uint64
	stopped   bool
}

func NewDebouncedTrigger(debounce time.Duration, onTrigger func()) *DebouncedTrigger {
	if debounce <= 0 {
		debounce = DefaultNetChangeDebounce
	}
	maxWait := DefaultNetChangeMaxWait
	if debounce != DefaultNetChangeDebounce {
		maxWait = debounce * 8 / 3
		if maxWait < debounce {
			maxWait = debounce
		}
	}
	return NewDebouncedTriggerWithMaxWait(debounce, maxWait, onTrigger)
}

func NewDebouncedTriggerWithMaxWait(debounce, maxWait time.Duration, onTrigger func()) *DebouncedTrigger {
	if debounce <= 0 {
		debounce = DefaultNetChangeDebounce
	}
	if maxWait > 0 && maxWait < debounce {
		maxWait = debounce
	}
	return &DebouncedTrigger{
		debounce:  debounce,
		maxWait:   maxWait,
		onTrigger: onTrigger,
	}
}

func (d *DebouncedTrigger) Fire() {
	d.mu.Lock()
	if d.stopped || d.onTrigger == nil {
		d.mu.Unlock()
		return
	}
	now := time.Now()
	if d.firstFire.IsZero() {
		d.firstFire = now
	}
	delay := d.debounce
	if d.maxWait > 0 {
		remaining := d.maxWait - now.Sub(d.firstFire)
		if remaining <= 0 {
			if d.timer != nil {
				d.timer.Stop()
				d.timer = nil
			}
			d.firstFire = time.Time{}
			d.seq++
			fn := d.onTrigger
			d.mu.Unlock()
			go fn()
			return
		}
		if remaining < delay {
			delay = remaining
		}
	}
	d.seq++
	mySeq := d.seq
	if d.timer != nil {
		d.timer.Stop()
	}
	d.timer = time.AfterFunc(delay, func() {
		d.mu.Lock()
		if d.stopped || d.seq != mySeq {
			d.mu.Unlock()
			return
		}
		fn := d.onTrigger
		d.timer = nil
		d.firstFire = time.Time{}
		d.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
	d.mu.Unlock()
}

func (d *DebouncedTrigger) Stop() {
	d.mu.Lock()
	d.stopped = true
	d.seq++
	d.firstFire = time.Time{}
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.mu.Unlock()
}

// gatewayFingerprint produces a canonical, order-independent fingerprint of default gateway IPs.
func gatewayFingerprint(gateways []string) string {
	if len(gateways) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(gateways))
	clean := make([]string, 0, len(gateways))
	for _, gw := range gateways {
		t := strings.TrimSpace(gw)
		if t == "" || t == "0.0.0.0" {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		clean = append(clean, t)
	}
	sort.Strings(clean)
	return strings.Join(clean, ",")
}

// runGatewayFingerprintFallback polls local default gateways every interval and invokes onChange
// only when the set of default gateways actually changes.
func runGatewayFingerprintFallback(ctx context.Context, interval time.Duration, getGateways func() []string, onChange func()) {
	if interval <= 0 {
		interval = DefaultGatewayPollInterval
	}
	if getGateways == nil || onChange == nil {
		<-ctx.Done()
		return
	}
	lastFP := gatewayFingerprint(getGateways())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			curFP := gatewayFingerprint(getGateways())
			if curFP != lastFP {
				lastFP = curFP
				onChange()
			}
		}
	}
}
