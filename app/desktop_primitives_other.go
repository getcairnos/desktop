//go:build !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

func applyNoWindowSysProcAttr(cmd *exec.Cmd) {
	// No-op on non-Windows platforms.
}

func openLocalPathOS(path string) error {
	var bin string
	switch runtime.GOOS {
	case "darwin":
		bin = "open"
	default:
		bin = "xdg-open"
	}
	cmd := exec.Command(bin, path)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开本机路径失败：%w", err)
	}
	return nil
}
