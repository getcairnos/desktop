//go:build !windows

package computecore

import (
	"os/exec"
	"syscall"
	"time"
)

// ConfigureSubprocess isolates the child CLI in its own process group (Setpgid: true)
// and kills the entire negative process group (-pgid) with SIGKILL on context cancellation
// or timeout to prevent orphaned CLI / Node subprocesses on Linux/macOS.
func ConfigureSubprocess(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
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

// KillProcessTree sends SIGKILL to the entire Unix process group (-pid).
func KillProcessTree(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}
