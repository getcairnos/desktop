//go:build windows

package main

import (
	"fmt"
	"io"
)

func notifyRunningAgentReload(stdout io.Writer) {
	fmt.Fprintf(stdout, "[INFO] Windows 环境无需 SIGHUP，运行中的 cairn-compute-agent 将在下一次心跳周期自动识别最新登录凭证。\n")
}
