//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

func runSelfElevatedHostsCleanFlag(flagArg string) error {
	if !isAllowedHostsElevateFlag(flagArg) {
		return fmt.Errorf("拒绝执行未授权的 hosts 提权参数")
	}
	selfExe, err := os.Executable()
	if err != nil || strings.TrimSpace(selfExe) == "" {
		return fmt.Errorf("无法定位当前程序路径：%v", err)
	}
	if absExe, absErr := filepath.Abs(selfExe); absErr == nil && strings.TrimSpace(absExe) != "" {
		selfExe = absExe
	}
	if st, statErr := os.Stat(selfExe); statErr != nil || st.IsDir() {
		return fmt.Errorf("当前程序文件不可用，请重新打开助手后重试")
	}
	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return fmt.Errorf("准备系统授权请求失败：%w", err)
	}
	filePtr, err := syscall.UTF16PtrFromString(selfExe)
	if err != nil {
		return fmt.Errorf("准备程序路径失败：%w", err)
	}
	paramPtr, err := syscall.UTF16PtrFromString(flagArg)
	if err != nil {
		return fmt.Errorf("准备 hosts 清理参数失败：%w", err)
	}

	sei := shellExecuteInfoW{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:        seeMaskNoCloseProcess,
		LpVerb:       verbPtr,
		LpFile:       filePtr,
		LpParameters: paramPtr,
		NShow:        swHide,
	}

	r0, _, lastErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r0 == 0 {
		if lastErr == errCancelled {
			return ErrHostsCleanElevationCancelled
		}
		return fmt.Errorf("拉起系统管理员授权失败：%v", lastErr)
	}
	if sei.HProcess != 0 {
		defer syscall.CloseHandle(syscall.Handle(sei.HProcess))
		waitEvent, waitErr := syscall.WaitForSingleObject(syscall.Handle(sei.HProcess), 25000)
		if waitEvent == syscall.WAIT_TIMEOUT {
			return fmt.Errorf("等待 hosts 清理完成超时，请稍后刷新查看状态")
		}
		if waitErr != nil || waitEvent == syscall.WAIT_FAILED {
			return fmt.Errorf("等待 hosts 清理子进程状态失败：%v", waitErr)
		}
		var exitCode uint32
		if err := syscall.GetExitCodeProcess(syscall.Handle(sei.HProcess), &exitCode); err != nil {
			return fmt.Errorf("无法确认 hosts 清理操作结果：%w", err)
		}
		if exitCode != 0 {
			return fmt.Errorf("hosts 清理未能成功完成（退出码 %d），请重试或检查安全软件拦截", exitCode)
		}
	}
	return nil
}

// CleanHostsConflictsElevated cleans system hosts AI conflict entries using a one-shot UAC prompt if needed.
func CleanHostsConflictsElevated() error {
	if IsProcessElevated() {
		_, err := CleanSystemHostsConflictsDirect()
		return err
	}
	return runSelfElevatedHostsCleanFlag(CleanHostsConflictsFlag)
}
