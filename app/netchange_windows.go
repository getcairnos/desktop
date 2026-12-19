//go:build windows

package main

import (
	"context"
	"syscall"
	"unsafe"
)

var (
	procNotifyAddrChange       = modIphlpapi.NewProc("NotifyAddrChange")
	procNotifyRouteChange      = modIphlpapi.NewProc("NotifyRouteChange")
	procCancelIPChangeNotify   = modIphlpapi.NewProc("CancelIPChangeNotify")
	modKernel32Net             = syscall.NewLazyDLL("kernel32.dll")
	procCreateEventW           = modKernel32Net.NewProc("CreateEventW")
	procSetEvent               = modKernel32Net.NewProc("SetEvent")
	procResetEvent             = modKernel32Net.NewProc("ResetEvent")
	procWaitForMultipleObjects = modKernel32Net.NewProc("WaitForMultipleObjects")
)

const (
	winErrorIOPending = 997
	winWaitObject0    = 0x00000000
	winWaitInfinite   = 0xFFFFFFFF
)

func createWinManualResetEvent() (syscall.Handle, error) {
	r0, _, err := procCreateEventW.Call(0, 1, 0, 0)
	if r0 == 0 {
		if err != nil {
			return 0, err
		}
		return 0, syscall.EINVAL
	}
	return syscall.Handle(r0), nil
}

func defaultGatewaysSnapshot() []string {
	gws, _ := defaultRoamingNetSnapshot()
	return gws
}

// startNetworkChangeWatcher starts a pure event-driven Windows IP/route change listener via
// iphlpapi.dll NotifyAddrChange & NotifyRouteChange with OVERLAPPED + WaitForMultipleObjects
// (0% CPU idle, immediate cancellation on ctx.Done()).
// Returns (true, done) when native OS event monitoring is active; if initialization fails,
// falls back to lightweight local default-gateway fingerprint polling every 3s and returns (false, done).
func startNetworkChangeWatcher(ctx context.Context, onChange func()) (bool, <-chan struct{}) {
	done := make(chan struct{})
	if onChange == nil {
		close(done)
		return false, done
	}

	stopEv, err1 := createWinManualResetEvent()
	addrEv, err2 := createWinManualResetEvent()
	routeEv, err3 := createWinManualResetEvent()
	if err1 != nil || err2 != nil || err3 != nil {
		if stopEv != 0 {
			_ = syscall.CloseHandle(stopEv)
		}
		if addrEv != 0 {
			_ = syscall.CloseHandle(addrEv)
		}
		if routeEv != 0 {
			_ = syscall.CloseHandle(routeEv)
		}
		go func() {
			defer close(done)
			runGatewayFingerprintFallback(ctx, DefaultGatewayPollInterval, defaultGatewaysSnapshot, onChange)
		}()
		return false, done
	}

	var addrOv syscall.Overlapped
	var routeOv syscall.Overlapped
	var addrHandle syscall.Handle
	var routeHandle syscall.Handle

	armAddr := func() bool {
		_, _, _ = procResetEvent.Call(uintptr(addrEv))
		addrOv = syscall.Overlapped{HEvent: addrEv}
		r0, _, _ := procNotifyAddrChange.Call(
			uintptr(unsafe.Pointer(&addrHandle)),
			uintptr(unsafe.Pointer(&addrOv)),
		)
		return r0 == 0 || r0 == winErrorIOPending
	}
	armRoute := func() bool {
		_, _, _ = procResetEvent.Call(uintptr(routeEv))
		routeOv = syscall.Overlapped{HEvent: routeEv}
		r0, _, _ := procNotifyRouteChange.Call(
			uintptr(unsafe.Pointer(&routeHandle)),
			uintptr(unsafe.Pointer(&routeOv)),
		)
		return r0 == 0 || r0 == winErrorIOPending
	}

	addrArmed := armAddr()
	routeArmed := armRoute()
	if !addrArmed && !routeArmed {
		_ = syscall.CloseHandle(stopEv)
		_ = syscall.CloseHandle(addrEv)
		_ = syscall.CloseHandle(routeEv)
		go func() {
			defer close(done)
			runGatewayFingerprintFallback(ctx, DefaultGatewayPollInterval, defaultGatewaysSnapshot, onChange)
		}()
		return false, done
	}

	go func() {
		defer close(done)
		defer syscall.CloseHandle(stopEv)
		defer syscall.CloseHandle(addrEv)
		defer syscall.CloseHandle(routeEv)
		defer func() {
			if addrArmed {
				_, _, _ = procCancelIPChangeNotify.Call(uintptr(unsafe.Pointer(&addrOv)))
			}
			if routeArmed {
				_, _, _ = procCancelIPChangeNotify.Call(uintptr(unsafe.Pointer(&routeOv)))
			}
		}()

		stopDone := make(chan struct{})
		defer close(stopDone)
		go func() {
			select {
			case <-ctx.Done():
				_, _, _ = procSetEvent.Call(uintptr(stopEv))
			case <-stopDone:
			}
		}()

		handles := [3]syscall.Handle{stopEv, addrEv, routeEv}
		for {
			if ctx.Err() != nil {
				return
			}
			if !addrArmed {
				addrArmed = armAddr()
			}
			if !routeArmed {
				routeArmed = armRoute()
			}
			if !addrArmed && !routeArmed {
				runGatewayFingerprintFallback(ctx, DefaultGatewayPollInterval, defaultGatewaysSnapshot, onChange)
				return
			}

			r0, _, _ := procWaitForMultipleObjects.Call(
				uintptr(len(handles)),
				uintptr(unsafe.Pointer(&handles[0])),
				0,
				uintptr(winWaitInfinite),
			)
			switch r0 {
			case winWaitObject0:
				// stopEv signaled via ctx.Done()
				return
			case winWaitObject0 + 1:
				addrArmed = false
				onChange()
			case winWaitObject0 + 2:
				routeArmed = false
				onChange()
			default:
				if ctx.Err() != nil {
					return
				}
				runGatewayFingerprintFallback(ctx, DefaultGatewayPollInterval, defaultGatewaysSnapshot, onChange)
				return
			}
		}
	}()

	return true, done
}
