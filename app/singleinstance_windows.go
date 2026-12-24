//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	modKernel32      = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW = modKernel32.NewProc("CreateMutexW")
	procCloseHandle  = modKernel32.NewProc("CloseHandle")

	modShell32        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")

	procEnumWindows           = modUser32.NewProc("EnumWindows")
	procGetWindowTextW        = modUser32.NewProc("GetWindowTextW")
	procGetClassNameW         = modUser32.NewProc("GetClassNameW")
	procGetWindowThreadProcessId = modUser32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible       = modUser32.NewProc("IsWindowVisible")
	procIsIconic              = modUser32.NewProc("IsIconic")
	procIsZoomed              = modUser32.NewProc("IsZoomed")
	procGetWindowRect         = modUser32.NewProc("GetWindowRect")
	procSetWindowPos          = modUser32.NewProc("SetWindowPos")
	procShowWindow            = modUser32.NewProc("ShowWindow")
	procBringWindowToTop      = modUser32.NewProc("BringWindowToTop")
	procSystemParametersInfoW = modUser32.NewProc("SystemParametersInfoW")
	procGetDpiForSystem       = modUser32.NewProc("GetDpiForSystem")
	procGetDC                 = modUser32.NewProc("GetDC")
	procReleaseDC             = modUser32.NewProc("ReleaseDC")
	procGetDeviceCaps         = modGdi32.NewProc("GetDeviceCaps")
)

const (
	errAlreadyExists syscall.Errno = 183
	trayWndClassName               = "CairnHelperTrayWnd"
	singleMutexName                = "Local\\CairnHelper_SingleInstance_v1"

	wmClose             = 0x0010
	swRestore           = 9
	swpNoZOrder         = 0x0004
	swpNoActivate       = 0x0010
	spiGetWorkArea      = 0x0030
	logPixelsX          = 88
	defaultSystemDPI    = 96
	PanelWindowWidth    = 436
	PanelWindowHeight   = 640
	PanelWindowSizeFlag = "--window-size=436,640"
)

type winWorkAreaRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// AcquireSingleInstance creates a named Win32 mutex.
// If another instance is already running, it closes the duplicate handle and returns (0, false)
// so main() can decide whether to forward connect payloads/errors or wake the existing instance.
func AcquireSingleInstance() (uintptr, bool) {
	namePtr, err := syscall.UTF16PtrFromString(singleMutexName)
	if err != nil {
		return 0, true
	}
	handle, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if handle != 0 && lastErr == errAlreadyExists {
		_, _, _ = procCloseHandle.Call(handle)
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
	OpenPanelWindow(strings.TrimRight(resolveRunningPanelURL(), "/") + "/")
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

func lookupAppPathFromRegistry(exeName string) string {
	subkey := `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + exeName
	for _, root := range []uintptr{hkeyLocalMachine, hkeyCurrentUser} {
		val, ok, err := regReadString(root, subkey, "")
		if err != nil || !ok {
			continue
		}
		cleaned := strings.Trim(strings.TrimSpace(val), `"`)
		if cleaned == "" {
			continue
		}
		if fi, statErr := os.Stat(cleaned); statErr == nil && !fi.IsDir() {
			return cleaned
		}
	}
	return ""
}

func findPanelAppBrowser() string {
	pf86 := os.Getenv("ProgramFiles(x86)")
	pf := os.Getenv("ProgramFiles")
	localApp := os.Getenv("LOCALAPPDATA")
	candidates := make([]string, 0, 6)
	if pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if pf != "" {
		candidates = append(candidates, filepath.Join(pf, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if localApp != "" {
		candidates = append(candidates, filepath.Join(localApp, "Microsoft", "Edge", "Application", "msedge.exe"))
	}
	if pf != "" {
		candidates = append(candidates, filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if localApp != "" {
		candidates = append(candidates, filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"))
	}
	for _, p := range candidates {
		if !filepath.IsAbs(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	for _, exeName := range []string{"msedge.exe", "chrome.exe"} {
		if p := lookupAppPathFromRegistry(exeName); p != "" {
			return p
		}
	}
	return ""
}

func getPrimarySystemDPI() int {
	if err := procGetDpiForSystem.Find(); err == nil {
		dpi, _, _ := procGetDpiForSystem.Call()
		if dpi >= 72 && dpi <= 960 {
			return int(dpi)
		}
	}
	hdc, _, _ := procGetDC.Call(0)
	if hdc != 0 {
		defer procReleaseDC.Call(0, hdc)
		dpi, _, _ := procGetDeviceCaps.Call(hdc, logPixelsX)
		if dpi >= 72 && dpi <= 960 {
			return int(dpi)
		}
	}
	return defaultSystemDPI
}

// computeCenteredWindowPosition converts a primary monitor work area (in pixels matching
// the current process DPI awareness) into 96-DPI logical pixels (DIPs) expected by
// Edge/Chrome --window-size and --window-position flags, and returns the centered (x, y).
func computeCenteredWindowPosition(workLeft, workTop, workRight, workBottom, dpi, winW, winH int) (int, int, bool) {
	if workRight <= workLeft || workBottom <= workTop || winW <= 0 || winH <= 0 {
		return 0, 0, false
	}
	if dpi < 72 || dpi > 960 {
		dpi = defaultSystemDPI
	}
	scaleToDIP := func(v int) int {
		if dpi == defaultSystemDPI {
			return v
		}
		if v >= 0 {
			return (v*defaultSystemDPI + dpi/2) / dpi
		}
		return (v*defaultSystemDPI - dpi/2) / dpi
	}
	leftDIP := scaleToDIP(workLeft)
	topDIP := scaleToDIP(workTop)
	rightDIP := scaleToDIP(workRight)
	bottomDIP := scaleToDIP(workBottom)
	workW := rightDIP - leftDIP
	workH := bottomDIP - topDIP
	if workW <= 0 || workH <= 0 {
		return 0, 0, false
	}
	x := leftDIP + (workW-winW)/2
	y := topDIP + (workH-winH)/2
	if x < leftDIP {
		x = leftDIP
	}
	if y < topDIP {
		y = topDIP
	}
	return x, y, true
}

func getCenteredPanelWindowPosition(winW, winH int) (int, int, bool) {
	var rc winWorkAreaRect
	ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&rc)), 0)
	if ok == 0 {
		return 0, 0, false
	}
	return computeCenteredWindowPosition(
		int(rc.Left), int(rc.Top), int(rc.Right), int(rc.Bottom),
		getPrimarySystemDPI(),
		winW, winH,
	)
}

func buildPanelBrowserArgs(rawURL, profileDir string) []string {
	args := []string{
		"--app=" + rawURL,
		PanelWindowSizeFlag,
	}
	if x, y, ok := getCenteredPanelWindowPosition(PanelWindowWidth, PanelWindowHeight); ok {
		args = append(args, fmt.Sprintf("--window-position=%d,%d", x, y))
	}
	args = append(args,
		"--no-first-run",
		"--no-default-browser-check",
	)
	if strings.TrimSpace(profileDir) != "" {
		args = append(args, "--user-data-dir="+profileDir)
	}
	return args
}

var normalBrowserTitleSuffixes = []string{
	"- google chrome",
	"— google chrome",
	"- microsoft edge",
	"— microsoft edge",
	"- chromium",
	"— chromium",
	"- brave",
	"— brave",
	"- vivaldi",
	"— vivaldi",
	"- opera",
	"— opera",
	"- mozilla firefox",
	"— mozilla firefox",
}

func hasNormalBrowserTitleSuffix(title string) bool {
	cleaned := strings.ReplaceAll(strings.TrimSpace(title), "\u200b", "")
	lower := strings.ToLower(cleaned)
	if lower == "" {
		return false
	}
	for _, suffix := range normalBrowserTitleSuffixes {
		if strings.Contains(lower, suffix) {
			return true
		}
	}
	return false
}

// isPanelWindowTitle strictly matches ONLY the standalone --app window title ("成蹊 CairnOS · AI 电脑助手" / "AI 电脑助手").
// Regular browser tab windows (e.g. "成蹊 CairnOS · AI 电脑助手 - Google Chrome" or "AI 电脑助手 - Microsoft Edge")
// MUST NEVER match, otherwise clicking the tray icon would focus a full browser tab instead of
// launching/focusing the standalone 436x580 desktop app window.
func isPanelWindowTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	if hasNormalBrowserTitleSuffix(t) {
		return false
	}
	return t == PanelWindowTitle || t == AppNameCN
}

// splitWindowsCmdLineArgs tokenizes a Windows command line into arguments,
// preserving spaces inside double-quoted segments and stripping outer quotes.
func splitWindowsCmdLineArgs(cmdLine string) []string {
	var args []string
	var cur strings.Builder
	inQuotes := false
	hasToken := false
	for i := 0; i < len(cmdLine); i++ {
		ch := cmdLine[i]
		switch ch {
		case '"':
			inQuotes = !inQuotes
			hasToken = true
		case ' ', '\t', '\r', '\n':
			if inQuotes {
				cur.WriteByte(ch)
			} else if hasToken {
				args = append(args, cur.String())
				cur.Reset()
				hasToken = false
			}
		default:
			cur.WriteByte(ch)
			hasToken = true
		}
	}
	if hasToken {
		args = append(args, cur.String())
	}
	return args
}

func normalizeWinPathForCompare(p string) string {
	s := strings.Trim(strings.TrimSpace(p), `"`)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "/", `\`)
	s = filepath.Clean(s)
	s = strings.TrimRight(s, `\`)
	return strings.ToLower(s)
}

func extractUserDataDirFromCmdLine(cmdLine string) string {
	args := splitWindowsCmdLineArgs(cmdLine)
	for i := 0; i < len(args); i++ {
		tok := args[i]
		low := strings.ToLower(tok)
		const prefix = "--user-data-dir="
		if strings.HasPrefix(low, prefix) {
			return strings.Trim(strings.TrimSpace(tok[len(prefix):]), `"`)
		}
		if low == "--user-data-dir" && i+1 < len(args) {
			return strings.Trim(strings.TrimSpace(args[i+1]), `"`)
		}
	}
	return ""
}

func hasMatchingPanelProfileFlag(cmdLine, profileDir string) bool {
	want := normalizeWinPathForCompare(profileDir)
	if want == "" {
		return false
	}
	got := normalizeWinPathForCompare(extractUserDataDirFromCmdLine(cmdLine))
	if got == "" {
		return false
	}
	// Belt-and-suspenders guard: never match AI Vault or Workspace profiles.
	if strings.Contains(got, `\aivaults`) || strings.Contains(got, `\workspaces`) {
		return false
	}
	return got == want
}

// shouldClosePanelWindow strictly determines whether a top-level Win32 window belongs
// to CairnHelper's dedicated standalone --app panel and is safe to close with WM_CLOSE.
// It NEVER matches normal browser tabs (Chrome/Edge/Firefox/etc.) or AI Vault / Workspace windows.
func shouldClosePanelWindow(cls, title, cmdLine, profileDir string) bool {
	if cls != panelBrowserWndClassName {
		return false
	}
	trimmedTitle := strings.TrimSpace(title)
	if trimmedTitle == "" {
		return false
	}
	if hasNormalBrowserTitleSuffix(trimmedTitle) {
		return false
	}
	trimmedCmd := strings.TrimSpace(cmdLine)
	if trimmedCmd != "" {
		if normalizeWinPathForCompare(profileDir) != "" {
			return hasMatchingPanelProfileFlag(trimmedCmd, profileDir)
		}
		lowCmd := strings.ToLower(trimmedCmd)
		if strings.Contains(lowCmd, "aivaults") || strings.Contains(lowCmd, "workspaces") {
			return false
		}
		return isPanelWindowTitle(trimmedTitle) && strings.Contains(lowCmd, "--app=")
	}
	// Fallback when PEB command line cannot be read: require exact standalone --app title (zero browser suffix).
	return isPanelWindowTitle(trimmedTitle)
}

const panelBrowserWndClassName = "Chrome_WidgetWin_1"

var (
	enumPanelWindowMu      sync.Mutex
	enumPanelWindowFound   uintptr
	enumPanelWindowExclude uintptr
	enumPanelWindowCB      = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		if enumPanelWindowExclude != 0 && hwnd == enumPanelWindowExclude {
			return 1
		}
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		iconic, _, _ := procIsIconic.Call(hwnd)
		if vis == 0 && iconic == 0 {
			return 1
		}
		var clsBuf [128]uint16
		nCls, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
		if nCls == 0 {
			return 1
		}
		cls := syscall.UTF16ToString(clsBuf[:nCls])
		if cls != panelBrowserWndClassName {
			return 1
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

	enumClosePanelTargets    []uintptr
	enumClosePanelProfileDir string
	enumClosePanelWindowCB   = syscall.NewCallback(func(hwnd uintptr, lparam uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		iconic, _, _ := procIsIconic.Call(hwnd)
		if vis == 0 && iconic == 0 {
			return 1
		}
		var clsBuf [128]uint16
		nCls, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&clsBuf[0])), uintptr(len(clsBuf)))
		if nCls == 0 {
			return 1
		}
		cls := syscall.UTF16ToString(clsBuf[:nCls])
		if cls != panelBrowserWndClassName {
			return 1
		}
		var titleBuf [256]uint16
		nTitle, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&titleBuf[0])), uintptr(len(titleBuf)))
		if nTitle == 0 {
			return 1
		}
		title := syscall.UTF16ToString(titleBuf[:nTitle])
		if hasNormalBrowserTitleSuffix(title) {
			return 1
		}
		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		cmdLine := readProcessCommandLineInMemory(pid)
		if shouldClosePanelWindow(cls, title, cmdLine, enumClosePanelProfileDir) {
			enumClosePanelTargets = append(enumClosePanelTargets, hwnd)
		}
		return 1
	})
)

func findAllPanelWindowsToClose(profileDir string) []uintptr {
	enumPanelWindowMu.Lock()
	defer enumPanelWindowMu.Unlock()
	enumClosePanelTargets = nil
	enumClosePanelProfileDir = profileDir
	_, _, _ = procEnumWindows.Call(enumClosePanelWindowCB, 0)
	targets := append([]uintptr(nil), enumClosePanelTargets...)
	enumClosePanelTargets = nil
	enumClosePanelProfileDir = ""
	return targets
}

// ClosePanelWindows gracefully closes all open CairnHelper standalone --app panel windows
// by posting Win32 WM_CLOSE. Regular browser windows and AI Vault windows are strictly excluded.
func ClosePanelWindows() int {
	targets := findAllPanelWindowsToClose(getPanelProfileDir())
	for _, hwnd := range targets {
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
	return len(targets)
}

func findExistingPanelWindow() uintptr {
	return findPanelWindowExcluding(0)
}

func findPanelWindowExcluding(excludeHwnd uintptr) uintptr {
	enumPanelWindowMu.Lock()
	defer enumPanelWindowMu.Unlock()
	enumPanelWindowFound = 0
	enumPanelWindowExclude = excludeHwnd
	_, _, _ = procEnumWindows.Call(enumPanelWindowCB, 0)
	enumPanelWindowExclude = 0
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

// sanitizePanelProfilePlacement strips cached window_placement / app_window_placement
// entries from the dedicated panel-profile Default/Preferences JSON before launching
// Edge/Chrome in --app mode, so stale maximized or off-center coordinates never override
// --window-size=436,580 --window-position=X,Y.
func sanitizePanelProfilePlacement(profileDir string) {
	if strings.TrimSpace(profileDir) == "" {
		return
	}
	prefPath := filepath.Join(profileDir, "Default", "Preferences")
	raw, err := os.ReadFile(prefPath)
	if err != nil || len(raw) == 0 {
		return
	}
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return
	}
	browserSection, ok := doc["browser"].(map[string]any)
	if !ok || browserSection == nil {
		return
	}
	changed := false
	for _, key := range []string{"app_window_placement", "window_placement", "window_placement_popup"} {
		if _, exists := browserSection[key]; exists {
			delete(browserSection, key)
			changed = true
		}
	}
	if !changed {
		return
	}
	updated, err := json.Marshal(doc)
	if err != nil {
		return
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(prefPath), "Preferences-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(updated); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, prefPath); err != nil {
		_ = os.Remove(tmpPath)
		_ = os.WriteFile(prefPath, updated, 0o600)
	}
}

// computeTargetPanelPixelBounds returns the desired (x, y, width, height) in screen pixels
// matching the current process DPI awareness for a centered 436x580 DIP panel window.
func computeTargetPanelPixelBounds(workLeft, workTop, workRight, workBottom, dpi, winWDIP, winHDIP int) (x, y, w, h int, ok bool) {
	if workRight <= workLeft || workBottom <= workTop || winWDIP <= 0 || winHDIP <= 0 {
		return 0, 0, 0, 0, false
	}
	if dpi < 72 || dpi > 960 {
		dpi = defaultSystemDPI
	}
	scaleFromDIP := func(v int) int {
		if dpi == defaultSystemDPI {
			return v
		}
		return (v*dpi + defaultSystemDPI/2) / defaultSystemDPI
	}
	w = scaleFromDIP(winWDIP)
	h = scaleFromDIP(winHDIP)
	workW := workRight - workLeft
	workH := workBottom - workTop
	if w > workW {
		w = workW
	}
	if h > workH {
		h = workH
	}
	x = workLeft + (workW-w)/2
	y = workTop + (workH-h)/2
	if x < workLeft {
		x = workLeft
	}
	if y < workTop {
		y = workTop
	}
	return x, y, w, h, true
}

func enforcePanelWindowBoundsIfNeeded(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	var work winWorkAreaRect
	okWork, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&work)), 0)
	if okWork == 0 {
		return false
	}
	tx, ty, tw, th, ok := computeTargetPanelPixelBounds(
		int(work.Left), int(work.Top), int(work.Right), int(work.Bottom),
		getPrimarySystemDPI(),
		PanelWindowWidth, PanelWindowHeight,
	)
	if !ok {
		return false
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	}
	zoomed, _, _ := procIsZoomed.Call(hwnd)
	var cur winWorkAreaRect
	okRect, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&cur)))
	if okRect == 0 {
		return false
	}
	curW := int(cur.Right - cur.Left)
	curH := int(cur.Bottom - cur.Top)
	diffW := curW - tw
	if diffW < 0 {
		diffW = -diffW
	}
	diffH := curH - th
	if diffH < 0 {
		diffH = -diffH
	}
	if zoomed == 0 && iconic == 0 && diffW <= 48 && diffH <= 48 {
		return true
	}
	if zoomed != 0 {
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
	}
	_, _, _ = procSetWindowPos.Call(
		hwnd,
		0,
		uintptr(tx),
		uintptr(ty),
		uintptr(tw),
		uintptr(th),
		swpNoZOrder|swpNoActivate,
	)
	return true
}

func enforcePanelWindowBoundsAsync(prevHwnd uintptr) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(120 * time.Millisecond)
		hwnd := findPanelWindowExcluding(prevHwnd)
		if hwnd == 0 {
			continue
		}
		if enforcePanelWindowBoundsIfNeeded(hwnd) {
			return
		}
	}
	if prevHwnd != 0 {
		_ = enforcePanelWindowBoundsIfNeeded(prevHwnd)
	}
}

// OpenPanelWindow opens the CairnHelper control panel in a single consistent-size app window.
// If an existing standalone panel window is already open, it brings that window to the foreground
// instead of spawning duplicates.
func OpenPanelWindow(rawURL string) {
	if !strings.Contains(rawURL, "?") && focusExistingPanelWindow() {
		return
	}
	if browserExe := findPanelAppBrowser(); browserExe != "" {
		profileDir := getPanelProfileDir()
		sanitizePanelProfilePlacement(profileDir)
		prevHwnd := findExistingPanelWindow()
		cmd := exec.Command(browserExe, buildPanelBrowserArgs(rawURL, profileDir)...)
		if err := cmd.Start(); err == nil {
			if cmd.Process != nil {
				_ = cmd.Process.Release()
			}
			go enforcePanelWindowBoundsAsync(prevHwnd)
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
