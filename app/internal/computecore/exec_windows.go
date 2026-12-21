//go:build windows

package computecore

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// ConfigureSubprocess sets Windows-specific process creation flags to suppress console flashes
// and configures process-tree termination on context cancellation.
func ConfigureSubprocess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			KillProcessTree(cmd.Process.Pid)
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}

// KillProcessTree terminates a Windows process and all of its descendants.
func KillProcessTree(pid int) {
	if pid <= 0 {
		return
	}
	killCmd := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	killCmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	_ = killCmd.Run()
}
