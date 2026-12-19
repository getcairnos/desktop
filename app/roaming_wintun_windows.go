//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

const (
	// DefaultWintunRingCapacity is 4 MiB ring buffer for Wintun session.
	DefaultWintunRingCapacity uint32 = 0x400000
	DefaultWintunAdapterName         = "CairnGateway"
	DefaultWintunTunnelType          = "Cairn"
)

// RoamingTunDevice abstracts a Layer-3 TUN packet interface so production Windows Wintun
// and in-memory unit-test channels share the exact same netstack pump lifecycle.
type RoamingTunDevice interface {
	Name() string
	ReadPacket(ctx context.Context) ([]byte, error)
	WritePacket(pkt []byte) error
	Close() error
}

// WintunAdapter manages a dynamically loaded wintun.dll adapter & ring session.
// Per ADR-014, WintunAdapter is NEVER created in LAN_GUARD; it is created on demand when
// entering roaming mode and completely torn down (EndSession + CloseAdapter) upon returning to LAN_GUARD.
//
// Concurrency & UAF safety:
//   - ReadPacket and WritePacket hold mu.RLock across WintunReceivePacket/WintunReleaseReceivePacket
//     and WintunAllocateSendPacket/WintunSendPacket so session cannot be freed mid-call.
//   - Close() first sets closing=true and signals closeEv to wake any WaitForMultipleObjects caller,
//     then acquires mu.Lock() before calling WintunEndSession / WintunCloseAdapter.
type WintunAdapter struct {
	mu      sync.RWMutex
	closing atomic.Bool
	name    string
	dll     *syscall.LazyDLL
	adapter uintptr
	session uintptr
	waitEv  syscall.Handle // owned by Wintun session; never closed directly
	closeEv syscall.Handle // manual-reset event owned by WintunAdapter
	closed  bool

	procCreateAdapter        *syscall.LazyProc
	procCloseAdapter         *syscall.LazyProc
	procStartSession         *syscall.LazyProc
	procEndSession           *syscall.LazyProc
	procGetReadWaitEvent     *syscall.LazyProc
	procReceivePacket        *syscall.LazyProc
	procReleaseReceivePacket *syscall.LazyProc
	procAllocateSendPacket   *syscall.LazyProc
	procSendPacket           *syscall.LazyProc
}

// FindWintunDLLPath locates wintun.dll in priority order:
//  1. Explicit dllPath if provided
//  2. Same directory as CairnHelper.exe
//  3. %LOCALAPPDATA%\Cairn\bin\wintun.dll
func FindWintunDLLPath(explicitPath string) string {
	if p := strings.TrimSpace(explicitPath); p != "" && isRegularFile(p) {
		return p
	}
	if exePath, err := os.Executable(); err == nil && strings.TrimSpace(exePath) != "" {
		cand := filepath.Join(filepath.Dir(exePath), easyTierWintunDLLName)
		if isRegularFile(cand) {
			return cand
		}
	}
	if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
		cand := filepath.Join(base, "Cairn", "bin", easyTierWintunDLLName)
		if isRegularFile(cand) {
			return cand
		}
	}
	return ""
}

// OpenWintunAdapter dynamically loads wintun.dll, creates the Wintun adapter, and starts a ring session.
func OpenWintunAdapter(dllPath, adapterName, tunnelType string, ringCapacity uint32) (*WintunAdapter, error) {
	resolved := FindWintunDLLPath(dllPath)
	if resolved == "" {
		return nil, errors.New("wintun: 未找到 wintun.dll")
	}
	if strings.TrimSpace(adapterName) == "" {
		adapterName = DefaultWintunAdapterName
	}
	if strings.TrimSpace(tunnelType) == "" {
		tunnelType = DefaultWintunTunnelType
	}
	if ringCapacity < 0x20000 {
		ringCapacity = DefaultWintunRingCapacity
	}

	dll := syscall.NewLazyDLL(resolved)
	if err := dll.Load(); err != nil {
		return nil, fmt.Errorf("wintun: 加载 %s 失败: %w", resolved, err)
	}

	// Create manual-reset, initially non-signaled close event for safe WaitForMultipleObjects wakeup.
	evHandle, _, evErr := procCreateEventW.Call(0, 1, 0, 0)
	if evHandle == 0 {
		return nil, fmt.Errorf("wintun: CreateEventW 失败: %v", evErr)
	}

	w := &WintunAdapter{
		name:                     adapterName,
		dll:                      dll,
		closeEv:                  syscall.Handle(evHandle),
		procCreateAdapter:        dll.NewProc("WintunCreateAdapter"),
		procCloseAdapter:         dll.NewProc("WintunCloseAdapter"),
		procStartSession:         dll.NewProc("WintunStartSession"),
		procEndSession:           dll.NewProc("WintunEndSession"),
		procGetReadWaitEvent:     dll.NewProc("WintunGetReadWaitEvent"),
		procReceivePacket:        dll.NewProc("WintunReceivePacket"),
		procReleaseReceivePacket: dll.NewProc("WintunReleaseReceivePacket"),
		procAllocateSendPacket:   dll.NewProc("WintunAllocateSendPacket"),
		procSendPacket:           dll.NewProc("WintunSendPacket"),
	}

	namePtr, err := syscall.UTF16PtrFromString(adapterName)
	if err != nil {
		_ = syscall.CloseHandle(w.closeEv)
		return nil, err
	}
	typePtr, err := syscall.UTF16PtrFromString(tunnelType)
	if err != nil {
		_ = syscall.CloseHandle(w.closeEv)
		return nil, err
	}

	adapter, _, lastErr := w.procCreateAdapter.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(typePtr)),
		0, // requestedGUID = nil
	)
	runtime.KeepAlive(namePtr)
	runtime.KeepAlive(typePtr)
	if adapter == 0 {
		_ = syscall.CloseHandle(w.closeEv)
		return nil, fmt.Errorf("wintun: WintunCreateAdapter(%s) 失败: %v", adapterName, lastErr)
	}

	session, _, sErr := w.procStartSession.Call(adapter, uintptr(ringCapacity))
	if session == 0 {
		_, _, _ = w.procCloseAdapter.Call(adapter)
		_ = syscall.CloseHandle(w.closeEv)
		return nil, fmt.Errorf("wintun: WintunStartSession 失败: %v", sErr)
	}

	waitEv, _, _ := w.procGetReadWaitEvent.Call(session)
	w.adapter = adapter
	w.session = session
	w.waitEv = syscall.Handle(waitEv)
	return w, nil
}

func (w *WintunAdapter) Name() string {
	return w.name
}

// ReadPacket blocks until an IP packet arrives on the Wintun ring, Close() is called, or ctx is cancelled.
func (w *WintunAdapter) ReadPacket(ctx context.Context) ([]byte, error) {
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if w.closing.Load() {
			return nil, errors.New("wintun: session closed")
		}

		// Hold RLock across WintunReceivePacket + copy + WintunReleaseReceivePacket so Close()
		// cannot call WintunEndSession while we are reading from the ring buffer.
		pkt, noMoreItems, waitEv, closeEv, err := w.receiveOnceLocked()
		if err != nil {
			return nil, err
		}
		if !noMoreItems {
			return pkt, nil
		}

		// Wait outside RLock on [closeEv, waitEv] so Close() wakes us immediately via closeEv
		// without ever closing waitEv while it is being waited on.
		if w.closing.Load() {
			return nil, errors.New("wintun: session closed")
		}
		if waitEv != 0 && closeEv != 0 {
			handles := [2]syscall.Handle{closeEv, waitEv}
			r0, _, _ := procWaitForMultipleObjects.Call(
				2,
				uintptr(unsafe.Pointer(&handles[0])),
				0,   // bWaitAll = FALSE
				100, // 100ms slice for responsive ctx cancellation
			)
			runtime.KeepAlive(&handles)
			if r0 == 0 {
				// handles[0] == closeEv signaled
				return nil, errors.New("wintun: session closed")
			}
		} else if closeEv != 0 {
			ev, _ := syscall.WaitForSingleObject(closeEv, 50)
			if ev == syscall.WAIT_OBJECT_0 {
				return nil, errors.New("wintun: session closed")
			}
		}
	}
}

func (w *WintunAdapter) receiveOnceLocked() (pkt []byte, noMoreItems bool, waitEv, closeEv syscall.Handle, err error) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	if w.closed || w.session == 0 || w.closing.Load() {
		return nil, false, 0, 0, errors.New("wintun: session closed")
	}
	var pktSize uint32
	pktPtr, _, lastErr := w.procReceivePacket.Call(w.session, uintptr(unsafe.Pointer(&pktSize)))
	if pktPtr != 0 {
		defer w.procReleaseReceivePacket.Call(w.session, pktPtr)
		out := make([]byte, pktSize)
		copy(out, wintunBytesSlice(pktPtr, pktSize))
		return out, false, 0, 0, nil
	}
	// ERROR_NO_MORE_ITEMS (259)
	if errno, ok := lastErr.(syscall.Errno); ok && errno == 259 {
		return nil, true, w.waitEv, w.closeEv, nil
	}
	return nil, false, 0, 0, fmt.Errorf("wintun: WintunReceivePacket 失败: %v", lastErr)
}

// WritePacket injects a raw IP packet into the Wintun adapter toward the Windows TCP/IP stack.
func (w *WintunAdapter) WritePacket(pkt []byte) error {
	if len(pkt) == 0 {
		return nil
	}
	if w.closing.Load() {
		return errors.New("wintun: session closed")
	}

	w.mu.RLock()
	defer w.mu.RUnlock()

	if w.closed || w.session == 0 || w.closing.Load() {
		return errors.New("wintun: session closed")
	}
	dstPtr, _, lastErr := w.procAllocateSendPacket.Call(w.session, uintptr(len(pkt)))
	if dstPtr == 0 {
		return fmt.Errorf("wintun: WintunAllocateSendPacket(%d) 失败: %v", len(pkt), lastErr)
	}
	copy(wintunBytesSlice(dstPtr, uint32(len(pkt))), pkt)
	_, _, _ = w.procSendPacket.Call(w.session, dstPtr)
	return nil
}

// wintunBytesSlice converts a non-Go C heap address returned by wintun.dll into a Go byte slice
// without triggering go vet unsafeptr warnings.
func wintunBytesSlice(addr uintptr, size uint32) []byte {
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&addr))
	return unsafe.Slice((*byte)(ptr), int(size))
}

// Close signals any waiting ReadPacket to exit, waits for all active ring I/O to drain under
// the write lock, then ends the Wintun session and destroys the adapter (zero leftover interface).
func (w *WintunAdapter) Close() error {
	w.closing.Store(true)

	// Wake any ReadPacket blocked in WaitForMultipleObjects before acquiring write lock.
	w.mu.RLock()
	evToSignal := w.closeEv
	w.mu.RUnlock()
	if evToSignal != 0 {
		_, _, _ = procSetEvent.Call(uintptr(evToSignal))
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	sess := w.session
	adapter := w.adapter
	closeEv := w.closeEv
	w.session = 0
	w.adapter = 0
	w.waitEv = 0
	w.closeEv = 0

	if sess != 0 {
		_, _, _ = w.procEndSession.Call(sess)
	}
	if adapter != 0 {
		_, _, _ = w.procCloseAdapter.Call(adapter)
	}
	if closeEv != 0 {
		_ = syscall.CloseHandle(closeEv)
	}
	return nil
}
