//go:build windows

package main

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	procOpenClipboard    = modUser32.NewProc("OpenClipboard")
	procCloseClipboard   = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard   = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData = modUser32.NewProc("GetClipboardData")
	procSetClipboardData = modUser32.NewProc("SetClipboardData")

	procGlobalAlloc  = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree   = modKernel32.NewProc("GlobalFree")
	procGlobalLock     = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock   = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize     = modKernel32.NewProc("GlobalSize")
	procRtlMoveMemory  = modKernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

func openClipboardWithRetry() error {
	for i := 0; i < 4; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		if i < 3 {
			time.Sleep(15 * time.Millisecond)
			continue
		}
		return fmt.Errorf("无法打开系统剪贴板：%v", err)
	}
	return errors.New("无法打开系统剪贴板")
}

// ReadSystemClipboardText reads plain UTF-16 text from the Windows clipboard using pure Win32 APIs.
func ReadSystemClipboardText() (string, error) {
	if err := openClipboardWithRetry(); err != nil {
		return "", err
	}
	defer procCloseClipboard.Call()

	hMem, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hMem == 0 {
		return "", nil
	}

	memSize, _, _ := procGlobalSize.Call(hMem)
	if memSize == 0 {
		return "", nil
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return "", fmt.Errorf("锁定剪贴板内存失败：%v", err)
	}
	defer procGlobalUnlock.Call(hMem)

	// Bound scan to both allocated global size and MaxSynergyClipboardBytes (+1 for NUL).
	// ASCII uses 1 UTF-16 unit per UTF-8 byte, so capUnits must be MaxSynergyClipboardBytes + 1.
	totalUnits := int(memSize / 2)
	capUnits := MaxSynergyClipboardBytes + 1
	readUnits := totalUnits
	truncated := false
	if readUnits > capUnits {
		readUnits = capUnits
		truncated = true
	}
	if readUnits <= 0 {
		return "", nil
	}

	buf := make([]uint16, readUnits)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(readUnits*2))

	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	if truncated && n == len(buf) {
		return "", fmt.Errorf("剪贴板文本超过 %d KB 上限", MaxSynergyClipboardBytes/1024)
	}
	text := string(utf16.Decode(buf[:n]))
	if len(text) > MaxSynergyClipboardBytes {
		return "", fmt.Errorf("剪贴板文本超过 %d KB 上限", MaxSynergyClipboardBytes/1024)
	}
	return text, nil
}

// WriteSystemClipboardText writes plain UTF-16 text to the Windows clipboard using pure Win32 APIs.
func WriteSystemClipboardText(text string) error {
	if len(text) > MaxSynergyClipboardBytes {
		return fmt.Errorf("文本超过 %d KB 上限，已拒绝写入剪贴板", MaxSynergyClipboardBytes/1024)
	}
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return fmt.Errorf("剪贴板文本包含非法空字节：%w", err)
	}
	byteLen := uintptr(len(u16) * 2)

	if err := openClipboardWithRetry(); err != nil {
		return err
	}
	defer procCloseClipboard.Call()

	rEmpty, _, errEmpty := procEmptyClipboard.Call()
	if rEmpty == 0 {
		return fmt.Errorf("清空系统剪贴板失败：%v", errEmpty)
	}

	hMem, _, errAlloc := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("分配剪贴板内存失败：%v", errAlloc)
	}

	ptr, _, errLock := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("锁定剪贴板内存失败：%v", errLock)
	}

	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), byteLen)
	_, _, _ = procGlobalUnlock.Call(hMem)

	// Once SetClipboardData succeeds, the system owns hMem and MUST NOT be freed by us.
	// If SetClipboardData fails, we MUST free hMem to avoid memory leaks.
	rSet, _, errSet := procSetClipboardData.Call(cfUnicodeText, hMem)
	if rSet == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return fmt.Errorf("写入系统剪贴板失败：%v", errSet)
	}
	return nil
}
