//go:build !windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func notifyRunningAgentReload(stdout io.Writer) {
	selfPID := os.Getpid()
	out, err := exec.Command("pgrep", "-f", "cairn-compute-agent.*run").Output()
	if err != nil {
		fmt.Fprintf(stdout, "[INFO] 未检测到运行中的 cairn-compute-agent 守护进程；启动服务后将自动加载最新凭证。\n")
		return
	}
	var signaled []string
	for _, field := range strings.Fields(string(out)) {
		pid, pErr := strconv.Atoi(strings.TrimSpace(field))
		if pErr != nil || pid <= 0 || pid == selfPID {
			continue
		}
		if sErr := syscall.Kill(pid, syscall.SIGHUP); sErr == nil {
			signaled = append(signaled, strconv.Itoa(pid))
		}
	}
	if len(signaled) > 0 {
		fmt.Fprintf(stdout, "[OK] 已向运行中的 cairn-compute-agent (PID %s) 发送 SIGHUP 热重载引擎状态。\n", strings.Join(signaled, ","))
	} else {
		fmt.Fprintf(stdout, "[INFO] 未检测到可通知的运行中 cairn-compute-agent 守护进程；可手动执行 systemctl reload cairn-compute-agent 或等待下次心跳自动刷新。\n")
	}
}
