//go:build !windows

package main

import "sync"

const (
	esContinuous          uintptr = 0x80000000
	esSystemRequired      uintptr = 0x00000001
	keepAwakeEnableFlags  uintptr = esContinuous | esSystemRequired
	keepAwakeReleaseFlags uintptr = esContinuous
)

func systemSetThreadExecutionState(flags uintptr) error {
	_ = flags
	return nil
}

// KeepAwakeGuard is a no-op stub on non-Windows platforms while supporting test hook injection.
type KeepAwakeGuard struct {
	mu      sync.Mutex
	active  bool
	applyFn func(flags uintptr) error
}

func NewKeepAwakeGuard(applyFn func(flags uintptr) error) *KeepAwakeGuard {
	return &KeepAwakeGuard{
		applyFn: applyFn,
	}
}

func (g *KeepAwakeGuard) SetHook(applyFn func(flags uintptr) error) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.applyFn = applyFn
	g.mu.Unlock()
}

func (g *KeepAwakeGuard) Active() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

func (g *KeepAwakeGuard) SetActive(enable bool) error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if enable == g.active {
		return nil
	}
	fn := g.applyFn
	if fn == nil {
		fn = systemSetThreadExecutionState
	}
	flags := keepAwakeReleaseFlags
	if enable {
		flags = keepAwakeEnableFlags
	}
	if err := fn(flags); err != nil {
		return err
	}
	g.active = enable
	return nil
}

func (g *KeepAwakeGuard) Release() error {
	return g.SetActive(false)
}
