//go:build windows

package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

//go:embed assets/cairn.ico
var embeddedCairnICO []byte

const (
	uninstallRegSubkey      = `Software\Microsoft\Windows\CurrentVersion\Uninstall\CairnHelper`
	cairnExtRegSubkey       = `Software\Classes\.cairn`
	cairnProgID             = "CairnHelper.ConnectFile"
	cairnProgIDRegSubkey    = `Software\Classes\CairnHelper.ConnectFile`
	cairnRoamProtoRegSubkey = `Software\Classes\cairn-roam`
	installDirLeafName        = "CairnHelper"
	installExeName            = "CairnHelper.exe"
	shortcutDisplayName       = "AI 电脑助手.lnk"
	legacyShortcutDisplayName = "成蹊电脑助手.lnk"
)

var companionRuntimeFiles = []string{
	"easytier-core.exe",
	"Packet.dll",
	"wintun.dll",
}

var (
	procRegCreateKeyExW = modAdvapi32.NewProc("RegCreateKeyExW")
	procRegDeleteKeyW   = modAdvapi32.NewProc("RegDeleteKeyW")

	modOle32             = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")

	procCreateToolhelp32SnapshotInstall = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstWInstall          = modKernel32.NewProc("Process32FirstW")
	procProcess32NextWInstall           = modKernel32.NewProc("Process32NextW")

	procSHChangeNotify = modShell32.NewProc("SHChangeNotify")
)

const (
	shcneAssocChanged = 0x08000000
	shcnfIDList       = 0x0000
)

type installProcessEntry32W struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

func canAcquireSingleInstanceMutexProbe() bool {
	namePtr, err := syscall.UTF16PtrFromString(singleMutexName)
	if err != nil {
		return true
	}
	h, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return false
	}
	_, _, _ = procCloseHandle.Call(h)
	return lastErr != errAlreadyExists
}

func findOtherCairnHelperPIDs(selfPID uint32) []uint32 {
	const th32csSnapProcess = 0x00000002
	invalidHandle := ^uintptr(0)
	snap, _, _ := procCreateToolhelp32SnapshotInstall.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == invalidHandle {
		return nil
	}
	defer procCloseHandle.Call(snap)

	var pe installProcessEntry32W
	pe.Size = uint32(unsafe.Sizeof(pe))
	r, _, _ := procProcess32FirstWInstall.Call(snap, uintptr(unsafe.Pointer(&pe)))
	if r == 0 {
		return nil
	}
	var pids []uint32
	for {
		exe := syscall.UTF16ToString(pe.ExeFile[:])
		if strings.EqualFold(exe, installExeName) && pe.ProcessID != selfPID {
			pids = append(pids, pe.ProcessID)
		}
		pe.Size = uint32(unsafe.Sizeof(pe))
		r, _, _ = procProcess32NextWInstall.Call(snap, uintptr(unsafe.Pointer(&pe)))
		if r == 0 {
			break
		}
	}
	return pids
}

func forceKillPIDsHidden(pids []uint32) {
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		cmd := exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", pid))
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: 0x08000000,
		}
		_ = cmd.Run()
	}
}

// InstallOptions controls --install behavior.
type InstallOptions struct {
	SourceExePath          string
	DesktopShortcut        bool
	LaunchAfter            bool
	FromSetup              bool
	AutoBootstrapWorkBuddy bool
}

// UninstallOptions controls --uninstall behavior.
type UninstallOptions struct {
	Quiet      bool
	SkipDelete bool
}

type installPaths struct {
	InstallDir      string
	InstallExe      string
	StartMenuLink   string
	DesktopLink     string
	LocalAppDataDir string
}

type installRegOps struct {
	WriteUninstall     func(installDir, installExe, version string, estimatedKB uint32) error
	DeleteUninstall    func() error
	WriteAssociations  func(installExe string) error
	DeleteAssociations func() error
	ClearAutoStart     func() error
	SyncAutoStart      func(targetExe string) (bool, error)
}

// Testable hooks so unit tests run 100% isolated in t.TempDir() and NEVER touch
// the user's running CairnHelper.exe, real shortcuts, or HKCU registry.
var (
	installPathsFn        = defaultInstallPaths
	installRegOpsFn       = defaultInstallRegOps
	installStopRunningFn  = stopRunningHelperGracefully
	installLaunchAfterFn  = launchInstalledHelper
	installSelfDeleteFn   = scheduleSelfDeleteInstallDir
	installCreateLnkFn          = createWindowsShortcut
	installUpdateLnkIconFn      = updateWindowsShortcutIcon
	installBootstrapWorkBuddyFn = maybeAutoBootstrapWorkBuddyOnInstall
	installNotifyShellIconFn    = defaultNotifyShellIconCacheChanged
)

func versionIconTag(version string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(version) {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	s := strings.ToLower(b.String())
	if s == "" {
		return "v1"
	}
	if !strings.HasPrefix(s, "v") {
		return "v" + s
	}
	return s
}

func cairnVersionedIconFileName(version string) string {
	return fmt.Sprintf("cairn_%s.ico", versionIconTag(version))
}

func vaultVersionedIconFileName(version string) string {
	return fmt.Sprintf("vault_%s.ico", versionIconTag(version))
}

// ensureVersionedIconFile atomically writes <dir>/<prefix>_<verTag>.ico so Windows Explorer
// never serves stale iconcache_48.db thumbnails across upgrades, and removes older <prefix>_v*.ico files.
func ensureVersionedIconFile(dir, prefix, version string, data []byte) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." || len(data) == 0 {
		return "", errors.New("版本化图标目录或数据为空")
	}
	fileName := fmt.Sprintf("%s_%s.ico", prefix, versionIconTag(version))
	dstPath := filepath.Join(dir, fileName)
	if err := writeVaultIconAtomic(dstPath, data); err != nil {
		return "", err
	}
	// Best-effort cleanup of older versioned icon files (e.g. cairn_v1100.ico).
	if entries, err := os.ReadDir(dir); err == nil {
		wantLower := strings.ToLower(fileName)
		oldPrefix := strings.ToLower(prefix) + "_v"
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			nLow := strings.ToLower(entry.Name())
			if strings.HasPrefix(nLow, oldPrefix) && strings.HasSuffix(nLow, ".ico") && nLow != wantLower {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
	return dstPath, nil
}

func refreshVaultDesktopShortcutIcons(desktopDir, vaultIconPath string) int {
	desktopDir = strings.TrimSpace(desktopDir)
	vaultIconPath = strings.TrimSpace(vaultIconPath)
	if desktopDir == "" || vaultIconPath == "" || installUpdateLnkIconFn == nil {
		return 0
	}
	entries, err := os.ReadDir(desktopDir)
	if err != nil {
		return 0
	}
	updated := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "AI 安全舱 · ") || !strings.HasSuffix(strings.ToLower(name), ".lnk") {
			continue
		}
		lnkPath := filepath.Join(desktopDir, name)
		if err := installUpdateLnkIconFn(lnkPath, vaultIconPath); err == nil {
			updated++
		}
	}
	return updated
}

func defaultNotifyShellIconCacheChanged() {
	_, _, _ = procSHChangeNotify.Call(
		uintptr(shcneAssocChanged),
		uintptr(shcnfIDList),
		0,
		0,
	)
}

func notifyShellIconCacheChanged() {
	if installNotifyShellIconFn != nil {
		installNotifyShellIconFn()
	}
}

// maybeAutoBootstrapWorkBuddyOnInstall silently configures cairn-desktop MCP and cairn-onboard Skill
// only when WorkBuddy itself (~/.workbuddy or %APPDATA%\WorkBuddy) is already installed on this machine,
// avoiding stray ~/.workbuddy directory creation for CodeBuddy-only or non-WorkBuddy users.
func maybeAutoBootstrapWorkBuddyOnInstall(installExe string) {
	env := DefaultPathsEnv()
	hasWorkBuddyDir := (strings.TrimSpace(env.UserProfile) != "" && dirExists(filepath.Join(env.UserProfile, ".workbuddy"))) ||
		(strings.TrimSpace(env.AppData) != "" && dirExists(filepath.Join(env.AppData, "WorkBuddy")))
	if !hasWorkBuddyDir {
		return
	}
	_, _ = BootstrapWorkBuddyOnboardingWithEnv(env, installExe)
}

func legacyShortcutPathFor(currentLink string) string {
	if strings.TrimSpace(currentLink) == "" {
		return ""
	}
	legacy := filepath.Join(filepath.Dir(currentLink), legacyShortcutDisplayName)
	if strings.EqualFold(filepath.Clean(legacy), filepath.Clean(currentLink)) {
		return ""
	}
	return legacy
}

func defaultInstallPaths() (installPaths, error) {
	localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localApp == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return installPaths{}, errors.New("无法定位 LOCALAPPDATA 目录")
		}
		localApp = filepath.Join(home, "AppData", "Local")
	}
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		home, _ := os.UserHomeDir()
		if home != "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		home = strings.TrimSpace(os.Getenv("USERPROFILE"))
	}

	installDir := filepath.Join(localApp, installDirLeafName)
	startMenu := ""
	if appData != "" {
		startMenu = filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", shortcutDisplayName)
	}
	desktop := ""
	if home != "" {
		desktop = filepath.Join(home, "Desktop", shortcutDisplayName)
	}
	return installPaths{
		InstallDir:      installDir,
		InstallExe:      filepath.Join(installDir, installExeName),
		StartMenuLink:   startMenu,
		DesktopLink:     desktop,
		LocalAppDataDir: localApp,
	}, nil
}

func defaultInstallRegOps() installRegOps {
	return installRegOps{
		WriteUninstall:     writeHKCUUninstallEntry,
		DeleteUninstall:    deleteHKCUUninstallEntry,
		WriteAssociations:  writeHKCUConnectAssociations,
		DeleteAssociations: deleteHKCUConnectAssociations,
		ClearAutoStart: func() error {
			return SetAutoStart(false)
		},
		SyncAutoStart: syncAutoStartPathForExe,
	}
}

func regCreateKey(root uintptr, subkey string) (uintptr, error) {
	subPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return 0, err
	}
	var handle uintptr
	var disposition uint32
	r0, _, _ := procRegCreateKeyExW.Call(
		root,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		0,
		0,
		uintptr(keyWrite),
		0,
		uintptr(unsafe.Pointer(&handle)),
		uintptr(unsafe.Pointer(&disposition)),
	)
	if r0 != 0 {
		return 0, syscall.Errno(r0)
	}
	return handle, nil
}

func regSetStringOnHandle(h uintptr, name, value string) error {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	valUTF16, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	r0, _, _ := procRegSetValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(regSZ),
		uintptr(unsafe.Pointer(&valUTF16[0])),
		uintptr(len(valUTF16)*2),
	)
	if r0 != 0 {
		return syscall.Errno(r0)
	}
	return nil
}

func regSetDwordOnHandle(h uintptr, name string, value uint32) error {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	r0, _, _ := procRegSetValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(regDword),
		uintptr(unsafe.Pointer(&value)),
		4,
	)
	if r0 != 0 {
		return syscall.Errno(r0)
	}
	return nil
}

func writeHKCUUninstallEntry(installDir, installExe, version string, estimatedKB uint32) error {
	h, err := regCreateKey(hkeyCurrentUser, uninstallRegSubkey)
	if err != nil {
		return fmt.Errorf("创建卸载注册表项失败：%w", err)
	}
	defer regCloseKey(h)

	strVals := map[string]string{
		"DisplayName":          AppNameCN,
		"DisplayVersion":       version,
		"Publisher":            "CairnOS",
		"InstallLocation":      installDir,
		"DisplayIcon":          fmt.Sprintf(`"%s",0`, installExe),
		"UninstallString":      fmt.Sprintf(`"%s" --uninstall`, installExe),
		"QuietUninstallString": fmt.Sprintf(`"%s" --uninstall --quiet`, installExe),
		"URLInfoAbout":         "https://github.com/getcairnos/desktop",
	}
	for k, v := range strVals {
		if err := regSetStringOnHandle(h, k, v); err != nil {
			return fmt.Errorf("写入注册表值 %s 失败：%w", k, err)
		}
	}
	if err := regSetDwordOnHandle(h, "NoModify", 1); err != nil {
		return err
	}
	if err := regSetDwordOnHandle(h, "NoRepair", 1); err != nil {
		return err
	}
	if estimatedKB > 0 {
		_ = regSetDwordOnHandle(h, "EstimatedSize", estimatedKB)
	}
	return nil
}

func regDeleteKeyIfExists(root uintptr, subkey string) error {
	subPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return err
	}
	r0, _, _ := procRegDeleteKeyW.Call(root, uintptr(unsafe.Pointer(subPtr)))
	if r0 != 0 && syscall.Errno(r0) != errFileNotFound {
		return syscall.Errno(r0)
	}
	return nil
}

func regSetKeyString(root uintptr, subkey, name, value string) error {
	h, err := regCreateKey(root, subkey)
	if err != nil {
		return err
	}
	defer regCloseKey(h)
	return regSetStringOnHandle(h, name, value)
}

func buildConnectAssociationEntries(installExe string) (map[string]map[string]string, error) {
	exe := strings.TrimSpace(installExe)
	if exe == "" || strings.ContainsAny(exe, "\"\r\n\x00") {
		return nil, errors.New("安装程序路径无效，拒绝写入文件与协议关联")
	}
	iconVal := fmt.Sprintf(`"%s",0`, exe)
	fileCmd := fmt.Sprintf(`"%s" --connect-file "%%1"`, exe)
	uriCmd := fmt.Sprintf(`"%s" --connect-uri "%%1"`, exe)
	return map[string]map[string]string{
		cairnExtRegSubkey: {
			"": cairnProgID,
		},
		cairnProgIDRegSubkey: {
			"": "成蹊 CairnOS 连接配置文件",
		},
		cairnProgIDRegSubkey + `\DefaultIcon`: {
			"": iconVal,
		},
		cairnProgIDRegSubkey + `\shell\open\command`: {
			"": fileCmd,
		},
		cairnRoamProtoRegSubkey: {
			"":             "URL:CairnOS Roaming Protocol",
			"URL Protocol": "",
		},
		cairnRoamProtoRegSubkey + `\DefaultIcon`: {
			"": iconVal,
		},
		cairnRoamProtoRegSubkey + `\shell\open\command`: {
			"": uriCmd,
		},
	}, nil
}

var connectAssociationDeleteOrder = []string{
	cairnExtRegSubkey,
	cairnProgIDRegSubkey + `\shell\open\command`,
	cairnProgIDRegSubkey + `\shell\open`,
	cairnProgIDRegSubkey + `\shell`,
	cairnProgIDRegSubkey + `\DefaultIcon`,
	cairnProgIDRegSubkey,
	cairnRoamProtoRegSubkey + `\shell\open\command`,
	cairnRoamProtoRegSubkey + `\shell\open`,
	cairnRoamProtoRegSubkey + `\shell`,
	cairnRoamProtoRegSubkey + `\DefaultIcon`,
	cairnRoamProtoRegSubkey,
}

func writeHKCUConnectAssociations(installExe string) error {
	entries, err := buildConnectAssociationEntries(installExe)
	if err != nil {
		return err
	}
	for subkey, vals := range entries {
		for name, val := range vals {
			if err := regSetKeyString(hkeyCurrentUser, subkey, name, val); err != nil {
				return fmt.Errorf("写入注册表关联 %s 失败：%w", subkey, err)
			}
		}
	}
	return nil
}

func deleteHKCUConnectAssociations() error {
	var firstErr error
	for _, subkey := range connectAssociationDeleteOrder {
		if err := regDeleteKeyIfExists(hkeyCurrentUser, subkey); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func deleteHKCUUninstallEntry() error {
	_ = deleteHKCUConnectAssociations()
	return regDeleteKeyIfExists(hkeyCurrentUser, uninstallRegSubkey)
}

// stopRunningHelperGracefully signals an existing CairnHelper tray window to exit cleanly
// via wmCairnQuit and polls until all other CairnHelper.exe processes exit and the
// Local\CairnHelper_SingleInstance_v1 mutex is acquirable (with graceful retry + hidden taskkill fallback).
func stopRunningHelperGracefully(maxWait time.Duration) {
	if maxWait <= 0 {
		maxWait = 5 * time.Second
	}
	selfPID := uint32(os.Getpid())
	postQuit := func() {
		classPtr, err := syscall.UTF16PtrFromString(trayWndClassName)
		if err != nil {
			return
		}
		hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmCairnQuit, 0, 0)
		}
	}
	isGone := func() bool {
		return canAcquireSingleInstanceMutexProbe() && len(findOtherCairnHelperPIDs(selfPID)) == 0
	}

	if isGone() {
		return
	}
	postQuit()
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if isGone() {
			return
		}
	}
	// Graceful retry before force-killing lingering processes from other directories.
	postQuit()
	time.Sleep(500 * time.Millisecond)
	if isGone() {
		return
	}
	if others := findOtherCairnHelperPIDs(selfPID); len(others) > 0 {
		forceKillPIDsHidden(others)
		ClosePanelWindows()
		killDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(killDeadline) {
			time.Sleep(150 * time.Millisecond)
			if isGone() {
				return
			}
		}
	}
}

func launchInstalledHelper(exePath string) error {
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

// isSafeUninstallDir verifies installDir is strictly a CairnHelper folder under expected localAppData.
func isSafeUninstallDir(installDir, localAppData string) bool {
	if strings.TrimSpace(installDir) == "" || strings.TrimSpace(localAppData) == "" {
		return false
	}
	dirAbs, err := filepath.Abs(installDir)
	if err != nil {
		return false
	}
	baseAbs, err := filepath.Abs(localAppData)
	if err != nil {
		return false
	}
	expected := filepath.Join(baseAbs, installDirLeafName)
	return strings.EqualFold(filepath.Clean(dirAbs), filepath.Clean(expected))
}

func scheduleSelfDeleteInstallDir(installDir string) error {
	if strings.ContainsAny(installDir, "\"\r\n") {
		return errors.New("安装目录路径包含非法字符，拒绝执行延迟清理")
	}
	// Hidden delayed rmdir after current process exits; pass raw CmdLine via SysProcAttr
	// so Go's EscapeArg never converts quotes into \" when installDir contains spaces.
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
		CmdLine:       fmt.Sprintf(`cmd.exe /C ping -n 2 127.0.0.1 >nul & rmdir /s /q "%s"`, installDir),
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

func copyFileAtomicExe(srcPath, dstPath string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return 0, err
	}
	srcAbs, _ := filepath.Abs(srcPath)
	dstAbs, _ := filepath.Abs(dstPath)
	if strings.EqualFold(srcAbs, dstAbs) {
		info, err := os.Stat(dstPath)
		if err != nil {
			return 0, err
		}
		return info.Size(), nil
	}

	in, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	tmpPath := dstPath + ".new"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return 0, closeErr
	}

	// Retry rename briefly in case an old CairnHelper.exe is still releasing its file handle.
	CleanupStaleUpdateBackups(dstPath)
	var lastErr error
	for i := 0; i < 15; i++ {
		if err := os.Rename(tmpPath, dstPath); err == nil {
			return n, nil
		} else {
			lastErr = err
			// On Windows, replacing an existing file via os.Rename may require removing dst first.
			if rmErr := os.Remove(dstPath); rmErr == nil {
				if err2 := os.Rename(tmpPath, dstPath); err2 == nil {
					return n, nil
				} else {
					lastErr = err2
				}
			} else {
				// If dstPath is still locked, rename it aside to .old.<ts> (same pattern as self_update.go).
				oldPath := fmt.Sprintf("%s.old.%d", dstPath, time.Now().UnixNano())
				if mvErr := os.Rename(dstPath, oldPath); mvErr == nil {
					if err2 := os.Rename(tmpPath, dstPath); err2 == nil {
						_ = os.Remove(oldPath)
						return n, nil
					} else {
						_ = os.Rename(oldPath, dstPath)
						lastErr = err2
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = os.Remove(tmpPath)
	return 0, fmt.Errorf("无法写入目标程序 %s：%w", dstPath, lastErr)
}

// InstallHelperUserLevel performs a zero-UAC user-level installation into %LOCALAPPDATA%\CairnHelper.
func InstallHelperUserLevel(opts InstallOptions) error {
	paths, err := installPathsFn()
	if err != nil {
		return err
	}
	srcExe := strings.TrimSpace(opts.SourceExePath)
	if srcExe == "" {
		srcExe, err = os.Executable()
		if err != nil {
			return fmt.Errorf("无法定位当前程序路径：%w", err)
		}
	}

	// Stop any running instance gracefully before overwriting binary.
	installStopRunningFn(5 * time.Second)

	sizeBytes, err := copyFileAtomicExe(srcExe, paths.InstallExe)
	if err != nil {
		return err
	}
	// Also copy companion roaming engine files if present alongside srcExe (e.g. installing from portable zip).
	srcDir := filepath.Dir(srcExe)
	for _, compName := range companionRuntimeFiles {
		srcComp := filepath.Join(srcDir, compName)
		if info, statErr := os.Stat(srcComp); statErr == nil && !info.IsDir() {
			compBytes, cErr := copyFileAtomicExe(srcComp, filepath.Join(paths.InstallDir, compName))
			if cErr != nil {
				return fmt.Errorf("复制漫游组件 %s 失败：%w", compName, cErr)
			}
			sizeBytes += compBytes
		}
	}

	cairnIconPath := paths.InstallExe
	if vCairn, iErr := ensureVersionedIconFile(paths.InstallDir, "cairn", AppVersion, embeddedCairnICO); iErr == nil && vCairn != "" {
		cairnIconPath = vCairn
	}
	vaultIconPath := ""
	if vVault, iErr := ensureVersionedIconFile(paths.InstallDir, "vault", AppVersion, embeddedVaultICO); iErr == nil && vVault != "" {
		vaultIconPath = vVault
	}

	if paths.StartMenuLink != "" {
		_ = os.MkdirAll(filepath.Dir(paths.StartMenuLink), 0o755)
		if err := installCreateLnkFn(paths.StartMenuLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, cairnIconPath); err != nil {
			return fmt.Errorf("创建开始菜单快捷方式失败：%w", err)
		}
		if legacy := legacyShortcutPathFor(paths.StartMenuLink); legacy != "" {
			_ = os.Remove(legacy)
		}
	}
	if opts.DesktopShortcut && paths.DesktopLink != "" {
		if err := installCreateLnkFn(paths.DesktopLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, cairnIconPath); err == nil {
			if legacy := legacyShortcutPathFor(paths.DesktopLink); legacy != "" {
				_ = os.Remove(legacy)
			}
		}
	}
	if paths.DesktopLink != "" && vaultIconPath != "" {
		refreshVaultDesktopShortcutIcons(filepath.Dir(paths.DesktopLink), vaultIconPath)
	}

	regOps := installRegOpsFn()
	estKB := uint32((sizeBytes + 1023) / 1024)
	if estKB == 0 {
		estKB = 12288
	}
	if regOps.WriteUninstall != nil {
		if err := regOps.WriteUninstall(paths.InstallDir, paths.InstallExe, AppVersion, estKB); err != nil {
			return err
		}
	}
	if regOps.WriteAssociations != nil {
		if err := regOps.WriteAssociations(paths.InstallExe); err != nil {
			return err
		}
	}
	// If user already enabled autostart (possibly pointing to an older Downloads/dist path),
	// refresh it to `"<InstallExe>" --silent` without forcing autostart on for opt-out users.
	if regOps.SyncAutoStart != nil {
		_, _ = regOps.SyncAutoStart(paths.InstallExe)
	}

	// Notify Windows Explorer to refresh exe/shortcut icon cache after install/upgrade.
	notifyShellIconCacheChanged()

	// Zero-disturbance WorkBuddy auto-bootstrap during setup: only when WorkBuddy is already installed.
	if opts.FromSetup && opts.AutoBootstrapWorkBuddy && installBootstrapWorkBuddyFn != nil {
		installBootstrapWorkBuddyFn(paths.InstallExe)
	}

	if opts.LaunchAfter {
		if err := installLaunchAfterFn(paths.InstallExe); err != nil {
			return fmt.Errorf("安装已完成，但自动启动主面板失败：%w", err)
		}
	}
	return nil
}

// UninstallHelperUserLevel cleanly removes shortcuts, autostart, HKCU uninstall key, and %LOCALAPPDATA%\CairnHelper.
func UninstallHelperUserLevel(opts UninstallOptions) error {
	paths, err := installPathsFn()
	if err != nil {
		return err
	}
	if !isSafeUninstallDir(paths.InstallDir, paths.LocalAppDataDir) {
		return fmt.Errorf("安全校验失败：拒绝清理非预期安装目录 %s", paths.InstallDir)
	}

	// 1. Gracefully stop running tray instance.
	installStopRunningFn(4 * time.Second)

	// 2. Remove autostart and HKCU uninstall registry entry.
	regOps := installRegOpsFn()
	if regOps.ClearAutoStart != nil {
		_ = regOps.ClearAutoStart()
	}
	if regOps.DeleteAssociations != nil {
		_ = regOps.DeleteAssociations()
	}
	if regOps.DeleteUninstall != nil {
		if err := regOps.DeleteUninstall(); err != nil {
			return fmt.Errorf("删除卸载注册表项失败：%w", err)
		}
	}

	// 3. Remove Start Menu and Desktop shortcuts (including legacy shortcut name).
	if paths.StartMenuLink != "" {
		_ = os.Remove(paths.StartMenuLink)
		if legacy := legacyShortcutPathFor(paths.StartMenuLink); legacy != "" {
			_ = os.Remove(legacy)
		}
	}
	if paths.DesktopLink != "" {
		_ = os.Remove(paths.DesktopLink)
		if legacy := legacyShortcutPathFor(paths.DesktopLink); legacy != "" {
			_ = os.Remove(legacy)
		}
	}

	if opts.SkipDelete {
		return nil
	}

	// 4. Remove install directory (self-delete via delayed cmd if running from inside installDir).
	curExe, _ := os.Executable()
	curAbs, _ := filepath.Abs(curExe)
	dirAbs, _ := filepath.Abs(paths.InstallDir)
	if curAbs != "" && strings.HasPrefix(strings.ToLower(curAbs), strings.ToLower(dirAbs+string(os.PathSeparator))) {
		return installSelfDeleteFn(paths.InstallDir)
	}
	if err := os.RemoveAll(paths.InstallDir); err != nil && !os.IsNotExist(err) {
		return installSelfDeleteFn(paths.InstallDir)
	}
	return nil
}

type uninstallVersionRegIO struct {
	Read  func(subkey, valueName string) (string, bool, error)
	Write func(subkey, valueName, value string) error
}

func defaultUninstallVersionRegIO() uninstallVersionRegIO {
	return uninstallVersionRegIO{
		Read: func(subkey, valueName string) (string, bool, error) {
			return regReadString(hkeyCurrentUser, subkey, valueName)
		},
		Write: func(subkey, valueName, value string) error {
			return regWriteString(hkeyCurrentUser, subkey, valueName, value)
		},
	}
}

// syncInstalledDisplayVersionAt refreshes HKCU Uninstall DisplayVersion to appVersion
// when the uninstall key exists and its InstallLocation matches the running executable's directory.
func syncInstalledDisplayVersionAt(currentExe, appVersion string, io uninstallVersionRegIO) (bool, error) {
	currentExe = strings.TrimSpace(currentExe)
	appVersion = strings.TrimSpace(appVersion)
	if currentExe == "" || appVersion == "" || isGoTestExecutable(currentExe) {
		return false, nil
	}
	if io.Read == nil || io.Write == nil {
		return false, nil
	}
	installLoc, exists, err := io.Read(uninstallRegSubkey, "InstallLocation")
	if err != nil {
		return false, err
	}
	if !exists || strings.TrimSpace(installLoc) == "" {
		return false, nil
	}
	curDir := filepath.Clean(filepath.Dir(currentExe))
	regDir := filepath.Clean(strings.TrimSpace(installLoc))
	if !strings.EqualFold(curDir, regDir) {
		return false, nil
	}
	curDisplayVer, verExists, err := io.Read(uninstallRegSubkey, "DisplayVersion")
	if err != nil {
		return false, err
	}
	if verExists && strings.TrimSpace(curDisplayVer) == appVersion {
		return false, nil
	}
	if err := io.Write(uninstallRegSubkey, "DisplayVersion", appVersion); err != nil {
		return false, err
	}
	return true, nil
}

// SyncInstalledDisplayVersionIfPresent keeps Windows Apps & Features DisplayVersion aligned
// with AppVersion after in-place self-updates. Safe no-op under `go test`.
func SyncInstalledDisplayVersionIfPresent() (bool, error) {
	exePath, err := os.Executable()
	if err != nil {
		return false, err
	}
	return syncInstalledDisplayVersionAt(exePath, AppVersion, defaultUninstallVersionRegIO())
}

// syncInstalledShortcutsAndIconsAt materializes versioned .ico files, cleans legacy shortcuts,
// recreates AI 电脑助手.lnk with the versioned black-gold icon, refreshes existing AI 安全舱 · *.lnk
// shortcuts to the versioned emerald vault icon, and notifies Explorer to rebuild icon thumbnails.
func syncInstalledShortcutsAndIconsAt(currentExe, appVersion string, paths installPaths, force bool) (bool, error) {
	currentExe = strings.TrimSpace(currentExe)
	appVersion = strings.TrimSpace(appVersion)
	if currentExe == "" || appVersion == "" || isGoTestExecutable(currentExe) {
		return false, nil
	}
	if !strings.EqualFold(filepath.Clean(filepath.Dir(currentExe)), filepath.Clean(paths.InstallDir)) {
		return false, nil
	}

	cairnWant := filepath.Join(paths.InstallDir, cairnVersionedIconFileName(appVersion))
	vaultWant := filepath.Join(paths.InstallDir, vaultVersionedIconFileName(appVersion))
	legacyStart := legacyShortcutPathFor(paths.StartMenuLink)
	legacyDesk := legacyShortcutPathFor(paths.DesktopLink)

	_, cairnErr := os.Stat(cairnWant)
	_, vaultErr := os.Stat(vaultWant)
	hasLegacyStart := legacyStart != "" && fileExists(legacyStart)
	hasLegacyDesk := legacyDesk != "" && fileExists(legacyDesk)

	if !force && cairnErr == nil && vaultErr == nil && !hasLegacyStart && !hasLegacyDesk {
		return false, nil
	}

	cairnIconPath := paths.InstallExe
	if vCairn, err := ensureVersionedIconFile(paths.InstallDir, "cairn", appVersion, embeddedCairnICO); err == nil && vCairn != "" {
		cairnIconPath = vCairn
	}
	vaultIconPath := ""
	if vVault, err := ensureVersionedIconFile(paths.InstallDir, "vault", appVersion, embeddedVaultICO); err == nil && vVault != "" {
		vaultIconPath = vVault
	}

	if paths.StartMenuLink != "" && (fileExists(paths.StartMenuLink) || hasLegacyStart) {
		_ = os.MkdirAll(filepath.Dir(paths.StartMenuLink), 0o755)
		if err := installCreateLnkFn(paths.StartMenuLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, cairnIconPath); err == nil && hasLegacyStart {
			_ = os.Remove(legacyStart)
		}
	}
	if paths.DesktopLink != "" && (fileExists(paths.DesktopLink) || hasLegacyDesk) {
		if err := installCreateLnkFn(paths.DesktopLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, cairnIconPath); err == nil && hasLegacyDesk {
			_ = os.Remove(legacyDesk)
		}
	}
	if paths.DesktopLink != "" && vaultIconPath != "" {
		refreshVaultDesktopShortcutIcons(filepath.Dir(paths.DesktopLink), vaultIconPath)
	}
	notifyShellIconCacheChanged()
	return true, nil
}

// SyncInstalledShortcutsAndIconsIfPresent ensures versioned .ico files and refreshed shortcuts
// are applied after in-place self-updates when running from %LOCALAPPDATA%\CairnHelper.
func SyncInstalledShortcutsAndIconsIfPresent() (bool, error) {
	exePath, err := os.Executable()
	if err != nil {
		return false, err
	}
	paths, err := installPathsFn()
	if err != nil {
		return false, err
	}
	return syncInstalledShortcutsAndIconsAt(exePath, AppVersion, paths, false)
}

func refreshInstalledShortcutsAfterSelfUpdate(exePath string) {
	if paths, err := installPathsFn(); err == nil {
		if refreshed, _ := syncInstalledShortcutsAndIconsAt(exePath, AppVersion, paths, true); refreshed {
			return
		}
	}
	notifyShellIconCacheChanged()
}

// --- Pure Go COM IShellLinkW + IPersistFile shortcut creator (zero PowerShell) ---

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidShellLink = winGUID{0x00021401, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW = winGUID{0x000214F9, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistFile = winGUID{0x0000010b, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

type comObject struct {
	vtbl *uintptr
}

func comVtblMethod(obj *comObject, index uintptr) uintptr {
	return *(*uintptr)(unsafe.Pointer(uintptr(unsafe.Pointer(obj.vtbl)) + index*unsafe.Sizeof(uintptr(0))))
}

func createWindowsShortcut(lnkPath, targetPath, args, workDir, description, iconPath string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var sl *comObject
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&sl)),
	)
	if hr != 0 || sl == nil {
		return fmt.Errorf("CoCreateInstance(IShellLinkW) failed: 0x%x", hr)
	}
	defer syscall.SyscallN(comVtblMethod(sl, 2), uintptr(unsafe.Pointer(sl))) // IUnknown::Release

	// IShellLinkW vtable indices:
	// 0:QueryInterface, 1:AddRef, 2:Release, ..., 7:SetDescription, 9:SetWorkingDirectory,
	// 11:SetArguments, 17:SetIconLocation, 20:SetPath
	callStr := func(vIdx uintptr, val string) error {
		if val == "" {
			return nil
		}
		p, err := syscall.UTF16PtrFromString(val)
		if err != nil {
			return err
		}
		r, _, _ := syscall.SyscallN(comVtblMethod(sl, vIdx), uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(p)))
		if r != 0 {
			return fmt.Errorf("IShellLinkW[%d] failed: 0x%x", vIdx, r)
		}
		return nil
	}

	if err := callStr(20, targetPath); err != nil {
		return err
	}
	_ = callStr(11, args)
	_ = callStr(9, workDir)
	_ = callStr(7, description)
	if iconPath != "" {
		if p, err := syscall.UTF16PtrFromString(iconPath); err == nil {
			_, _, _ = syscall.SyscallN(comVtblMethod(sl, 17), uintptr(unsafe.Pointer(sl)), uintptr(unsafe.Pointer(p)), 0)
		}
	}

	// QueryInterface for IPersistFile
	var pf *comObject
	rQI, _, _ := syscall.SyscallN(
		comVtblMethod(sl, 0),
		uintptr(unsafe.Pointer(sl)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&pf)),
	)
	if rQI != 0 || pf == nil {
		return fmt.Errorf("QueryInterface(IPersistFile) failed: 0x%x", rQI)
	}
	defer syscall.SyscallN(comVtblMethod(pf, 2), uintptr(unsafe.Pointer(pf))) // Release

	// IPersistFile::Save is vtable index 6
	lnkPtr, err := syscall.UTF16PtrFromString(lnkPath)
	if err != nil {
		return err
	}
	rSave, _, _ := syscall.SyscallN(
		comVtblMethod(pf, 6),
		uintptr(unsafe.Pointer(pf)),
		uintptr(unsafe.Pointer(lnkPtr)),
		1, // fRemember = TRUE
	)
	if rSave != 0 {
		return fmt.Errorf("IPersistFile::Save failed: 0x%x", rSave)
	}
	return nil
}

// updateWindowsShortcutIcon loads an existing .lnk via COM IPersistFile::Load, updates its
// IconLocation to iconPath,0 via IShellLinkW::SetIconLocation, and saves in-place while
// preserving target, arguments, working directory, and description.
func updateWindowsShortcutIcon(lnkPath, iconPath string) error {
	if strings.TrimSpace(lnkPath) == "" || strings.TrimSpace(iconPath) == "" {
		return errors.New("快捷方式或图标路径为空")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var sl *comObject
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&sl)),
	)
	if hr != 0 || sl == nil {
		return fmt.Errorf("CoCreateInstance(IShellLinkW) failed: 0x%x", hr)
	}
	defer syscall.SyscallN(comVtblMethod(sl, 2), uintptr(unsafe.Pointer(sl)))

	var pf *comObject
	rQI, _, _ := syscall.SyscallN(
		comVtblMethod(sl, 0),
		uintptr(unsafe.Pointer(sl)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&pf)),
	)
	if rQI != 0 || pf == nil {
		return fmt.Errorf("QueryInterface(IPersistFile) failed: 0x%x", rQI)
	}
	defer syscall.SyscallN(comVtblMethod(pf, 2), uintptr(unsafe.Pointer(pf)))

	lnkPtr, err := syscall.UTF16PtrFromString(lnkPath)
	if err != nil {
		return err
	}
	// IPersistFile::Load is vtable index 5; STGM_READWRITE = 0x00000002.
	rLoad, _, _ := syscall.SyscallN(
		comVtblMethod(pf, 5),
		uintptr(unsafe.Pointer(pf)),
		uintptr(unsafe.Pointer(lnkPtr)),
		0x00000002,
	)
	if rLoad != 0 {
		// Fallback to STGM_READ = 0 if exclusive RW open fails.
		rLoad, _, _ = syscall.SyscallN(
			comVtblMethod(pf, 5),
			uintptr(unsafe.Pointer(pf)),
			uintptr(unsafe.Pointer(lnkPtr)),
			0,
		)
		if rLoad != 0 {
			return fmt.Errorf("IPersistFile::Load failed: 0x%x", rLoad)
		}
	}

	iconPtr, err := syscall.UTF16PtrFromString(iconPath)
	if err != nil {
		return err
	}
	rIcon, _, _ := syscall.SyscallN(
		comVtblMethod(sl, 17),
		uintptr(unsafe.Pointer(sl)),
		uintptr(unsafe.Pointer(iconPtr)),
		0,
	)
	if rIcon != 0 {
		return fmt.Errorf("IShellLinkW::SetIconLocation failed: 0x%x", rIcon)
	}

	rSave, _, _ := syscall.SyscallN(
		comVtblMethod(pf, 6),
		uintptr(unsafe.Pointer(pf)),
		uintptr(unsafe.Pointer(lnkPtr)),
		1,
	)
	if rSave != 0 {
		return fmt.Errorf("IPersistFile::Save failed: 0x%x", rSave)
	}
	return nil
}
