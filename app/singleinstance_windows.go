//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = modKernel32.NewProc("CreateMutexW")
	procCloseHandle  = modKernel32.NewProc("CloseHandle")

	modShell32        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")

	procEnumWindows      = modUser32.NewProc("EnumWindows")
	procGetWindowTextW   = modUser32.NewProc("GetWindowTextW")
	procGetClassNameW    = modUser32.NewProc("GetClassNameW")
	procIsWindowVisible  = modUser32.NewProc("IsWindowVisible")
	procIsIconic         = modUser32.NewProc("IsIconic")
	procShowWindow       = modUser32.NewProc("ShowWindow")
	procBringWindowToTop = modUser32.NewProc("BringWindowToTop")
)

const (
	errAlreadyExists syscall.Errno = 183
	trayWndClassName               = "CairnHelperTrayWnd"
	singleMutexName                = "Local\\CairnHelper_SingleInstance_v1"

	swRestore           = 9
	PanelWindowSizeFlag = "--window-size=460,680"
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
	OpenPanelWindow(fmt.Sprintf("http://127.0.0.1:%d/", DefaultWebPanelPort))
}

func getPanelProfileDir() string {
	base := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "Cairn", "panel-profile")
}

func findPanelAppBrowser() string {
	pf86 := os.Getenv("ProgramFiles(x86)")
	pf := os.Getenv("ProgramFiles")
	localApp := os.Getenv("LOCALAPPDATA")
	candidates := []string{
		filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"),
		filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"),
		filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"),
	}
	for _, p := range candidates {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

func buildPanelBrowserArgs(rawURL, profileDir string) []string {
	args := []string{
		"--app=" + rawURL,
		PanelWindowSizeFlag,
		"--no-first-run",
		"--no-default-browser-check",
	}
	if strings.TrimSpace(profileDir) != "" {
		args = append(args, "--user-data-dir="+profileDir)
	}
	return args
}

func isPanelWindowTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	return t == AppNameCN || strings.HasPrefix(t, AppNameCN+" - ") || strings.HasPrefix(t, AppNameCN+" — ")
}

var (
	enumPanelWindowMu    sync.Mutex
	enumPanelWindowFound uintptr
	enumPanelWindowCB    = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		iconic, _, _ := procIsIconic.Call(hwnd)
		if vis == 0 && iconic == 0 {
			return 1
		}
		var clsBuf [128]uint16
		nCls, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
		if nCls > 0 {
			cls := syscall.UTF16ToString(clsBuf[:nCls])
			if cls == trayWndClassName {
				return 1
			}
		}
		var titleBuf [256]uint16
		nTitle, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&titleBuf[0])), uintptr(len(titleBuf)))
		if nTitle == 0 {
			return 1
		}
		title := syscall.UTF16ToString(titleBuf[:nTitle])
		if isPanelWindowTitle(title) {
			enumPanelWindowFound = hwnd
			return 0
		}
		return 1
	})
)

func findExistingPanelWindow() uintptr {
	enumPanelWindowMu.Lock()
	defer enumPanelWindowMu.Unlock()
	enumPanelWindowFound = 0
	_, _, _ = procEnumWindows.Call(enumPanelWindowCB, 0)
	return enumPanelWindowFound
}

func focusExistingPanelWindow() bool {
	hwnd := findExistingPanelWindow()
	if hwnd == 0 {
		return false
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	}
	_, _, _ = procBringWindowToTop.Call(hwnd)
	_, _, _ = procSetForegroundWindow.Call(hwnd)
	return true
}

// OpenPanelWindow opens the CairnHelper control panel in a single consistent-size app window.
// If an existing panel window is already open, it brings that window to the foreground instead of spawning duplicates.
func OpenPanelWindow(rawURL string) {
	if !strings.Contains(rawURL, "?") && focusExistingPanelWindow() {
		return
	}
	if browserExe := findPanelAppBrowser(); browserExe != "" {
		cmd := exec.Command(browserExe, buildPanelBrowserArgs(rawURL, getPanelProfileDir())...)
		if err := cmd.Start(); err == nil {
			return
		}
	}
	OpenURLInBrowser(rawURL)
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
