//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// WorkBuddyRelaunchResult describes the outcome of RelaunchWorkBuddy.
type WorkBuddyRelaunchResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action,omitempty"` // "relaunched" | "launched" | "not_found" | "error"
	ExePath string `json:"exe_path,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

func findWorkBuddyExecutable() string {
	pf := strings.TrimSpace(os.Getenv("ProgramFiles"))
	pf86 := strings.TrimSpace(os.Getenv("ProgramFiles(x86)"))
	localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))

	candidates := make([]string, 0, 8)
	if pf != "" {
		candidates = append(candidates, filepath.Join(pf, "WorkBuddy", "WorkBuddy.exe"))
	}
	if pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "WorkBuddy", "WorkBuddy.exe"))
	}
	if localApp != "" {
		candidates = append(candidates,
			filepath.Join(localApp, "Programs", "WorkBuddy", "WorkBuddy.exe"),
			filepath.Join(localApp, "WorkBuddy", "WorkBuddy.exe"),
		)
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if p := lookupAppPathFromRegistry("WorkBuddy.exe"); p != "" {
		return p
	}
	// Fallback: scan versioned subdir under %ProgramFiles%\WorkBuddy\versions\*\WorkBuddy-app.exe
	if pf != "" {
		if matches, err := filepath.Glob(filepath.Join(pf, "WorkBuddy", "versions", "*", "WorkBuddy-app.exe")); err == nil && len(matches) > 0 {
			return matches[len(matches)-1]
		}
	}
	return ""
}

func isWorkBuddyProcessRunning() bool {
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq WorkBuddy-app.exe", "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err == nil && strings.Contains(strings.ToLower(string(out)), "workbuddy-app.exe") {
		return true
	}
	cmd2 := exec.Command("tasklist", "/FI", "IMAGENAME eq WorkBuddy.exe", "/NH")
	cmd2.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out2, err2 := cmd2.Output()
	return err2 == nil && strings.Contains(strings.ToLower(string(out2)), "workbuddy.exe")
}

// RelaunchWorkBuddy restarts WorkBuddy if running (so ~/.workbuddy/mcp.json reloads cleanly)
// or launches it directly if not running.
func RelaunchWorkBuddy() WorkBuddyRelaunchResult {
	exe := findWorkBuddyExecutable()
	if exe == "" {
		return WorkBuddyRelaunchResult{
			OK:     false,
			Action: "not_found",
			Error:  "未找到本机 WorkBuddy 可执行程序，请手动打开或重启 WorkBuddy",
		}
	}

	wasRunning := isWorkBuddyProcessRunning()
	if wasRunning {
		// Gracefully close WorkBuddy UI processes first (do NOT touch WorkBuddyUpdateService).
		for _, img := range []string{"WorkBuddy-app.exe", "WorkBuddy.exe"} {
			c := exec.Command("taskkill", "/IM", img, "/T", "/F")
			c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			_ = c.Run()
		}
		time.Sleep(800 * time.Millisecond)
	}

	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return WorkBuddyRelaunchResult{
			OK:      false,
			Action:  "error",
			ExePath: exe,
			Error:   fmt.Sprintf("启动 WorkBuddy 失败：%v", err),
		}
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	if wasRunning {
		return WorkBuddyRelaunchResult{
			OK:      true,
			Action:  "relaunched",
			ExePath: exe,
			Message: "已重启 WorkBuddy！请在左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 cairn-desktop 点信任，然后新开对话。",
		}
	}
	return WorkBuddyRelaunchResult{
		OK:      true,
		Action:  "launched",
		ExePath: exe,
		Message: "已打开 WorkBuddy！请在左下角「+」→ 连接器 → 右上角白色「自定义连接器」找到 cairn-desktop 点信任，然后新开对话。",
	}
}
