//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	uninstallRegSubkey  = `Software\Microsoft\Windows\CurrentVersion\Uninstall\CairnHelper`
	installDirLeafName  = "CairnHelper"
	installExeName      = "CairnHelper.exe"
	shortcutDisplayName = "成蹊电脑助手.lnk"
)

var (
	procRegCreateKeyExW = modAdvapi32.NewProc("RegCreateKeyExW")
	procRegDeleteKeyW   = modAdvapi32.NewProc("RegDeleteKeyW")

	modOle32             = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
)

// InstallOptions controls --install behavior.
type InstallOptions struct {
	SourceExePath   string
	DesktopShortcut bool
	LaunchAfter     bool
	FromSetup       bool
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
	WriteUninstall  func(installDir, installExe, version string, estimatedKB uint32) error
	DeleteUninstall func() error
	ClearAutoStart  func() error
	SyncAutoStart   func(targetExe string) (bool, error)
}

// Testable hooks so unit tests run 100% isolated in t.TempDir() and NEVER touch
// the user's running CairnHelper.exe, real shortcuts, or HKCU registry.
var (
	installPathsFn        = defaultInstallPaths
	installRegOpsFn       = defaultInstallRegOps
	installStopRunningFn  = stopRunningHelperGracefully
	installLaunchAfterFn  = launchInstalledHelper
	installSelfDeleteFn   = scheduleSelfDeleteInstallDir
	installCreateLnkFn    = createWindowsShortcut
)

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
		WriteUninstall:  writeHKCUUninstallEntry,
		DeleteUninstall: deleteHKCUUninstallEntry,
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

func deleteHKCUUninstallEntry() error {
	subPtr, err := syscall.UTF16PtrFromString(uninstallRegSubkey)
	if err != nil {
		return err
	}
	r0, _, _ := procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(subPtr)))
	if r0 != 0 && syscall.Errno(r0) != errFileNotFound {
		return syscall.Errno(r0)
	}
	return nil
}

// stopRunningHelperGracefully signals an existing CairnHelper tray window to exit cleanly
// via wmCairnQuit and waits briefly for the window to disappear.
func stopRunningHelperGracefully(maxWait time.Duration) {
	if maxWait <= 0 {
		maxWait = 4 * time.Second
	}
	classPtr, err := syscall.UTF16PtrFromString(trayWndClassName)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
	if hwnd == 0 {
		return
	}
	_, _, _ = procPostMessageW.Call(hwnd, wmCairnQuit, 0, 0)
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		time.Sleep(120 * time.Millisecond)
		h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
		if h == 0 {
			time.Sleep(150 * time.Millisecond)
			return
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
	installStopRunningFn(4 * time.Second)

	sizeBytes, err := copyFileAtomicExe(srcExe, paths.InstallExe)
	if err != nil {
		return err
	}

	if paths.StartMenuLink != "" {
		_ = os.MkdirAll(filepath.Dir(paths.StartMenuLink), 0o755)
		if err := installCreateLnkFn(paths.StartMenuLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, paths.InstallExe); err != nil {
			return fmt.Errorf("创建开始菜单快捷方式失败：%w", err)
		}
	}
	if opts.DesktopShortcut && paths.DesktopLink != "" {
		_ = installCreateLnkFn(paths.DesktopLink, paths.InstallExe, "", paths.InstallDir, AppNameCN, paths.InstallExe)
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
	// If user already enabled autostart (possibly pointing to an older Downloads/dist path),
	// refresh it to `"<InstallExe>" --silent` without forcing autostart on for opt-out users.
	if regOps.SyncAutoStart != nil {
		_, _ = regOps.SyncAutoStart(paths.InstallExe)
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
	if regOps.DeleteUninstall != nil {
		if err := regOps.DeleteUninstall(); err != nil {
			return fmt.Errorf("删除卸载注册表项失败：%w", err)
		}
	}

	// 3. Remove Start Menu and Desktop shortcuts.
	if paths.StartMenuLink != "" {
		_ = os.Remove(paths.StartMenuLink)
	}
	if paths.DesktopLink != "" {
		_ = os.Remove(paths.DesktopLink)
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
