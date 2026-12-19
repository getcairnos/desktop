//go:build windows

package main

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
)

const (
	esContinuous          uintptr = 0x80000000
	esSystemRequired      uintptr = 0x00000001
	keepAwakeEnableFlags  uintptr = esContinuous | esSystemRequired // 0x80000001: prevent system sleep while allowing display off
	keepAwakeReleaseFlags uintptr = esContinuous                    // 0x80000000: release keep-awake lock
)

var (
	kernel32KeepAwakeDLL        = syscall.NewLazyDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32KeepAwakeDLL.NewProc("SetThreadExecutionState")
)

func systemSetThreadExecutionState(flags uintptr) error {
	r1, _, err := procSetThreadExecutionState.Call(flags)
	if r1 == 0 {
		if err != nil && err != syscall.Errno(0) {
			return err
		}
		return fmt.Errorf("SetThreadExecutionState(0x%x) failed", flags)
	}
	return nil
}

// KeepAwakeGuard prevents Windows from entering system sleep while compute sharing is active,
// without setting ES_DISPLAY_REQUIRED so the display can still turn off to save power.
// Because SetThreadExecutionState is thread-affine on Windows, acquire and release are always
// executed on the same OS-locked goroutine.
type KeepAwakeGuard struct {
	mu      sync.Mutex
	active  bool
	applyFn func(flags uintptr) error
	stopCh  chan struct{}
	doneCh  chan struct{}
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
	if enable {
		if g.active {
			g.mu.Unlock()
			return nil
		}
		fn := g.applyFn
		if fn == nil {
			fn = systemSetThreadExecutionState
		}
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		readyCh := make(chan error, 1)

		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer close(doneCh)

			if err := fn(keepAwakeEnableFlags); err != nil {
				readyCh <- err
				return
			}
			readyCh <- nil
			<-stopCh
			_ = fn(keepAwakeReleaseFlags)
		}()

		err := <-readyCh
		if err != nil {
			<-doneCh
			g.mu.Unlock()
			return err
		}
		g.active = true
		g.stopCh = stopCh
		g.doneCh = doneCh
		g.mu.Unlock()
		return nil
	}

	if !g.active {
		g.mu.Unlock()
		return nil
	}
	stopCh := g.stopCh
	doneCh := g.doneCh
	g.active = false
	g.stopCh = nil
	g.doneCh = nil
	g.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
	return nil
}

func (g *KeepAwakeGuard) Release() error {
	return g.SetActive(false)
}
