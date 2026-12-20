//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

const swShowNormal = 1

func applyNoWindowSysProcAttr(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
}

func openLocalPathOS(path string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	sei := shellExecuteInfoW{
		CbSize: uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		LpVerb: verbPtr,
		LpFile: filePtr,
		NShow:  swShowNormal,
	}
	r0, _, lastErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r0 == 0 {
		return fmt.Errorf("打开本机路径失败：%v", lastErr)
	}
	return nil
}
