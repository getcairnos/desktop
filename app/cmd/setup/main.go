//go:build windows

package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	setupAppVersion      = "1.14.9"
	setupAppNameCN       = "AI 电脑助手安装程序"
	setupTrayWndClass    = "CairnHelperTrayWnd"
	setupSingleMutexName = "Local\\CairnHelper_SingleInstance_v1"
	setupWmCairnQuit     = 0x8000 + 4
	setupInstallLeaf     = "CairnHelper"
	setupTargetExeName   = "CairnHelper.exe"

	setupErrAlreadyExists  syscall.Errno = 183
	setupTH32CSnapProcess                = 0x00000002
	setupInvalidHandleVal  uintptr       = ^uintptr(0)
)

type setupEmbeddedAsset struct {
	Name    string
	MinSize int
	Data    []byte
}

func setupEmbeddedAssets() []setupEmbeddedAsset {
	return []setupEmbeddedAsset{
		{Name: setupTargetExeName, MinSize: 512 * 1024, Data: embeddedHelperExe},
		{Name: "easytier-core.exe", MinSize: 1024 * 1024, Data: embeddedEasyTierExe},
		{Name: "Packet.dll", MinSize: 32 * 1024, Data: embeddedPacketDLL},
		{Name: "wintun.dll", MinSize: 64 * 1024, Data: embeddedWintunDLL},
	}
}

func validateEmbeddedAssets(assets []setupEmbeddedAsset) error {
	for _, asset := range assets {
		if len(asset.Data) < asset.MinSize {
			return fmt.Errorf("安装包内嵌组件 %s 数据异常或缺失（%d 字节），请重新下载官方安装包", asset.Name, len(asset.Data))
		}
	}
	return nil
}

func cleanupOldSetupBackups(targetPath string) {
	dir := filepath.Dir(targetPath)
	baseLower := strings.ToLower(filepath.Base(targetPath))
	exactOld := baseLower + ".old"
	prefixOld := exactOld + "."
	entries, err := os.ReadDir(dir)
	if err != nil {
		_ = os.Remove(targetPath + ".old")
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		nameLower := strings.ToLower(entry.Name())
		if nameLower == exactOld || strings.HasPrefix(nameLower, prefixOld) {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

func extractEmbeddedFile(installDir, name string, data []byte) error {
	cleanName := filepath.Base(strings.TrimSpace(name))
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		return fmt.Errorf("非法释放文件名: %q", name)
	}
	targetPath := filepath.Join(installDir, cleanName)
	tmpPath := targetPath + ".setup.tmp"
	if err := os.WriteFile(tmpPath, data, 0o755); err != nil {
		return fmt.Errorf("释放 %s 失败：%w", cleanName, err)
	}

	cleanupOldSetupBackups(targetPath)

	var renameErr error
	for i := 0; i < 15; i++ {
		if err := os.Rename(tmpPath, targetPath); err == nil {
			renameErr = nil
			break
		} else {
			renameErr = err
			if rmErr := os.Remove(targetPath); rmErr == nil {
				if err2 := os.Rename(tmpPath, targetPath); err2 == nil {
					renameErr = nil
					break
				} else {
					renameErr = err2
				}
			} else {
				// Windows allows renaming a locked/running executable out of the way to .old.<ts>
				// before moving the new binary into place (same pattern as self_update.go).
				oldPath := fmt.Sprintf("%s.old.%d", targetPath, time.Now().UnixNano())
				if mvErr := os.Rename(targetPath, oldPath); mvErr == nil {
					if err2 := os.Rename(tmpPath, targetPath); err2 == nil {
						renameErr = nil
						_ = os.Remove(oldPath)
						break
					} else {
						_ = os.Rename(oldPath, targetPath)
						renameErr = err2
					}
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if renameErr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("替换 %s 失败（请先退出正在运行的 AI 电脑助手后重试）：%w", cleanName, renameErr)
	}
	return nil
}

func extractAllAssets(installDir string, assets []setupEmbeddedAsset) error {
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return fmt.Errorf("创建安装目录失败：%w", err)
	}
	for _, asset := range assets {
		if err := extractEmbeddedFile(installDir, asset.Name, asset.Data); err != nil {
			return err
		}
	}
	return nil
}

var (
	setupBuildTag = "dev"

	modUser32        = syscall.NewLazyDLL("user32.dll")
	procFindWindowW  = modUser32.NewProc("FindWindowW")
	procPostMessageW = modUser32.NewProc("PostMessageW")
	procMessageBoxW  = modUser32.NewProc("MessageBoxW")

	modKernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW             = modKernel32.NewProc("CreateMutexW")
	procCloseHandle              = modKernel32.NewProc("CloseHandle")
	procCreateToolhelp32Snapshot = modKernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = modKernel32.NewProc("Process32FirstW")
	procProcess32NextW           = modKernel32.NewProc("Process32NextW")
)

type setupProcessEntry32W struct {
	Size              uint32
	CntUsage          uint32
	ProcessID         uint32
	DefaultHeapID     uintptr
	ModuleID          uint32
	CntThreads        uint32
	ParentProcessID   uint32
	PriClassBase      int32
	Flags             uint32
	ExeFile           [260]uint16
}

func canAcquireSingleInstanceMutex() bool {
	namePtr, err := syscall.UTF16PtrFromString(setupSingleMutexName)
	if err != nil {
		return true
	}
	h, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return false
	}
	_, _, _ = procCloseHandle.Call(h)
	return lastErr != setupErrAlreadyExists
}

func findRunningCairnHelperPIDs() []uint32 {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(setupTH32CSnapProcess, 0)
	if snap == 0 || snap == setupInvalidHandleVal {
		return nil
	}
	defer procCloseHandle.Call(snap)

	var pe setupProcessEntry32W
	pe.Size = uint32(unsafe.Sizeof(pe))
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	if r == 0 {
		return nil
	}
	var pids []uint32
	for {
		exe := syscall.UTF16ToString(pe.ExeFile[:])
		if strings.EqualFold(exe, setupTargetExeName) {
			pids = append(pids, pe.ProcessID)
		}
		pe.Size = uint32(unsafe.Sizeof(pe))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&pe)))
		if r == 0 {
			break
		}
	}
	return pids
}

func postQuitToTrayWindow() {
	classPtr, err := syscall.UTF16PtrFromString(setupTrayWndClass)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, setupWmCairnQuit, 0, 0)
	}
}

func forceKillCairnHelperProcesses() {
	cmd := exec.Command("taskkill", "/F", "/IM", setupTargetExeName)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	_ = cmd.Run()
}

func isOldCairnHelperGone() bool {
	return canAcquireSingleInstanceMutex() && len(findRunningCairnHelperPIDs()) == 0
}

func showErrorBox(msg string) {
	titlePtr, _ := syscall.UTF16PtrFromString(setupAppNameCN)
	textPtr, _ := syscall.UTF16PtrFromString(msg)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x00000010) // MB_ICONERROR
}

func stopRunningTrayInstance() {
	if isOldCairnHelperGone() {
		return
	}
	postQuitToTrayWindow()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if isOldCairnHelperGone() {
			return
		}
	}
	// One graceful retry before forced termination.
	postQuitToTrayWindow()
	time.Sleep(500 * time.Millisecond)
	if isOldCairnHelperGone() {
		return
	}
	// Force-kill lingering CairnHelper.exe (including instances running from other directories)
	// so the newly installed v1.9.1 never collides with Local\CairnHelper_SingleInstance_v1.
	forceKillCairnHelperProcesses()
	killDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(killDeadline) {
		time.Sleep(150 * time.Millisecond)
		if isOldCairnHelperGone() {
			return
		}
	}
}

func main() {
	showVersion := flag.Bool("version", false, "打印安装器版本号并退出")
	noDesktop := flag.Bool("no-desktop-shortcut", false, "不创建桌面快捷方式")
	noLaunch := flag.Bool("no-launch", false, "安装完成后不自动启动主程序")
	noWorkBuddyBootstrap := flag.Bool("no-workbuddy-bootstrap", false, "安装完成后不自动检测并配置 WorkBuddy")
	silent := flag.Bool("silent", false, "静默安装（出错不弹窗）")
	extractOnlyDir := flag.String("extract-only", "", "仅将内嵌全部组件释放到指定目录后退出（用于离线校验，不修改注册表或启动主程序）")
	flag.Parse()

	if *showVersion {
		fmt.Printf("CairnHelper-Setup v%s (%s)\n", setupAppVersion, setupBuildTag)
		return
	}

	fail := func(msg string) {
		fmt.Fprintln(os.Stderr, msg)
		if !*silent {
			showErrorBox(msg)
		}
		os.Exit(1)
	}

	assets := setupEmbeddedAssets()
	if err := validateEmbeddedAssets(assets); err != nil {
		fail(err.Error())
	}

	if dir := strings.TrimSpace(*extractOnlyDir); dir != "" {
		if err := extractAllAssets(dir, assets); err != nil {
			fail(err.Error())
		}
		return
	}

	localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localApp == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			fail("无法定位当前用户安装目录（LOCALAPPDATA）。")
		}
		localApp = filepath.Join(home, "AppData", "Local")
	}

	installDir := filepath.Join(localApp, setupInstallLeaf)

	// Gracefully stop existing CairnHelper tray instance (and any child easytier-core.exe) before replacing files.
	stopRunningTrayInstance()

	if err := extractAllAssets(installDir, assets); err != nil {
		fail(err.Error())
	}

	targetExe := filepath.Join(installDir, setupTargetExeName)
	args := []string{"--install", "--from-setup"}
	if *noDesktop {
		args = append(args, "--desktop-shortcut=false")
	}
	if *noLaunch {
		args = append(args, "--no-launch")
	}
	if *noWorkBuddyBootstrap {
		args = append(args, "--auto-bootstrap-workbuddy=false")
	}

	cmd := exec.Command(targetExe, args...)
	cmd.Dir = installDir
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			fail(fmt.Sprintf("完成安装配置失败：%s", detail))
		}
		fail(fmt.Sprintf("完成安装配置失败：%v", err))
	}
}
