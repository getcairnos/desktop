//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = modKernel32.NewProc("CreateMutexW")
	procCloseHandle  = modKernel32.NewProc("CloseHandle")

	modShell32        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")
)

const (
	errAlreadyExists syscall.Errno = 183
	trayWndClassName               = "CairnHelperTrayWnd"
	singleMutexName                = "Local\\CairnHelper_SingleInstance_v1"
)

// AcquireSingleInstance creates a named Win32 mutex.
// If another instance is already running, it wakes that instance to open its Web panel and returns (0, false).
func AcquireSingleInstance() (uintptr, bool) {
	namePtr, err := syscall.UTF16PtrFromString(singleMutexName)
	if err != nil {
		return 0, true
	}
	handle, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if handle != 0 && lastErr == errAlreadyExists {
		_, _, _ = procCloseHandle.Call(handle)
		wakeExistingInstance()
		return 0, false
	}
	return handle, true
}

func ReleaseSingleInstance(handle uintptr) {
	if handle != 0 {
		_, _, _ = procCloseHandle.Call(handle)
	}
}

func wakeExistingInstance() {
	classPtr, err := syscall.UTF16PtrFromString(trayWndClassName)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmCairnWake, 0, 0)
		return
	}
	OpenURLInBrowser(fmt.Sprintf("http://127.0.0.1:%d/", DefaultWebPanelPort))
}

// OpenURLInBrowser opens a URL in the user's default browser via Win32 ShellExecuteW (zero console window).
func OpenURLInBrowser(rawURL string) {
	verbPtr, _ := syscall.UTF16PtrFromString("open")
	urlPtr, err := syscall.UTF16PtrFromString(rawURL)
	if err != nil {
		return
	}
	_, _, _ = procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(urlPtr)),
		0,
		0,
		1, // SW_SHOWNORMAL
	)
}
