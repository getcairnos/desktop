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
	setupAppVersion    = "1.8.0"
	setupAppNameCN     = "AI 电脑助手安装程序"
	setupTrayWndClass  = "CairnHelperTrayWnd"
	setupWmCairnQuit   = 0x8000 + 4
	setupInstallLeaf   = "CairnHelper"
	setupTargetExeName = "CairnHelper.exe"
)

var (
	setupBuildTag = "dev"

	modUser32         = syscall.NewLazyDLL("user32.dll")
	procFindWindowW   = modUser32.NewProc("FindWindowW")
	procPostMessageW  = modUser32.NewProc("PostMessageW")
	procMessageBoxW   = modUser32.NewProc("MessageBoxW")
)

func showErrorBox(msg string) {
	titlePtr, _ := syscall.UTF16PtrFromString(setupAppNameCN)
	textPtr, _ := syscall.UTF16PtrFromString(msg)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), 0x00000010) // MB_ICONERROR
}

func stopRunningTrayInstance() {
	classPtr, err := syscall.UTF16PtrFromString(setupTrayWndClass)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
	if hwnd == 0 {
		return
	}
	_, _, _ = procPostMessageW.Call(hwnd, setupWmCairnQuit, 0, 0)
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(120 * time.Millisecond)
		h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(classPtr)), 0)
		if h == 0 {
			time.Sleep(150 * time.Millisecond)
			return
		}
	}
}

func main() {
	showVersion := flag.Bool("version", false, "打印安装器版本号并退出")
	noDesktop := flag.Bool("no-desktop-shortcut", false, "不创建桌面快捷方式")
	noLaunch := flag.Bool("no-launch", false, "安装完成后不自动启动主程序")
	silent := flag.Bool("silent", false, "静默安装（出错不弹窗）")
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

	if len(embeddedHelperExe) < 1024*512 {
		fail("安装包内嵌程序数据异常，请重新下载官方安装包。")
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
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		fail(fmt.Sprintf("创建安装目录失败：%v", err))
	}

	// Gracefully stop existing CairnHelper tray instance before replacing exe.
	stopRunningTrayInstance()

	targetExe := filepath.Join(installDir, setupTargetExeName)
	tmpExe := targetExe + ".setup.tmp"
	if err := os.WriteFile(tmpExe, embeddedHelperExe, 0o755); err != nil {
		fail(fmt.Sprintf("释放程序文件失败：%v", err))
	}

	var renameErr error
	for i := 0; i < 15; i++ {
		if err := os.Rename(tmpExe, targetExe); err == nil {
			renameErr = nil
			break
		} else {
			renameErr = err
			if rmErr := os.Remove(targetExe); rmErr == nil {
				if err2 := os.Rename(tmpExe, targetExe); err2 == nil {
					renameErr = nil
					break
				} else {
					renameErr = err2
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if renameErr != nil {
		_ = os.Remove(tmpExe)
		fail(fmt.Sprintf("替换安装文件失败（请先退出正在运行的成蹊电脑助手后重试）：%v", renameErr))
	}

	args := []string{"--install", "--from-setup"}
	if *noDesktop {
		args = append(args, "--desktop-shortcut=false")
	}
	if *noLaunch {
		args = append(args, "--no-launch")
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
