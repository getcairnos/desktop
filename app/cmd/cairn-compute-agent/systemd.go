package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const systemdServiceName = "cairn-compute-agent.service"

func sanitizeSystemdExecArg(raw string) string {
	s := strings.TrimSpace(raw)
	for _, bad := range []string{"\r", "\n", `"`, `\`} {
		s = strings.ReplaceAll(s, bad, "")
	}
	return s
}

// RenderSystemdUnit builds a hardened systemd unit file supporting SIGHUP reload,
// graceful SIGTERM 0-second drain, automatic restart, and memory/FD caps.
func RenderSystemdUnit(binPath, configPath string, systemLevel bool) string {
	cleanBin := sanitizeSystemdExecArg(binPath)
	cleanCfg := sanitizeSystemdExecArg(configPath)
	wantedBy := "default.target"
	after := "network-online.target"
	userAndEnv := ""
	if systemLevel {
		wantedBy = "multi-user.target"
		userAndEnv = "User=root\nEnvironment=HOME=/root\n"
	}
	return fmt.Sprintf(`[Unit]
Description=CairnOS Headless CLI Compute Agent
After=%s
Wants=network-online.target

[Service]
Type=simple
%sExecStart="%s" run --config "%s"
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
RestartSec=3
KillMode=mixed
TimeoutStopSec=10
LimitNOFILE=65536
MemoryMax=1536M
NoNewPrivileges=true

[Install]
WantedBy=%s
`, after, userAndEnv, cleanBin, cleanCfg, wantedBy)
}

func systemdUnitPath(userMode bool) (string, error) {
	if !userMode {
		return filepath.Join("/etc/systemd/system", systemdServiceName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("无法定位用户目录: %w", err)
	}
	return filepath.Join(home, ".config", "systemd", "user", systemdServiceName), nil
}

func installSystemdService(configPath string, forceUser bool) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("install-service 仅支持 Linux systemd 环境（当前系统：%s）", runtime.GOOS)
	}
	userMode := forceUser || !isRootUser()
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("获取可执行文件路径失败: %w", err)
	}
	if abs, err := filepath.Abs(exePath); err == nil {
		exePath = abs
	}
	unitPath, err := systemdUnitPath(userMode)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0755); err != nil {
		return fmt.Errorf("创建 systemd 目录失败: %w", err)
	}
	unitContent := RenderSystemdUnit(exePath, configPath, !userMode)
	if err := os.WriteFile(unitPath, []byte(unitContent), 0644); err != nil {
		return fmt.Errorf("写入 unit 文件失败 (%s): %w", unitPath, err)
	}

	argsPrefix := []string{}
	if userMode {
		argsPrefix = append(argsPrefix, "--user")
	}
	for _, sub := range [][]string{
		append(append([]string{}, argsPrefix...), "daemon-reload"),
		append(append([]string{}, argsPrefix...), "enable", "--now", systemdServiceName),
	} {
		cmd := exec.Command("systemctl", sub...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl %s 失败: %v (%s)", strings.Join(sub, " "), err, strings.TrimSpace(string(out)))
		}
	}
	fmt.Printf("[OK] 已安装并启动 systemd 服务: %s (mode=%s)\n", unitPath, map[bool]string{true: "user", false: "system"}[userMode])
	return nil
}

func uninstallSystemdService(forceUser bool) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("uninstall-service 仅支持 Linux systemd 环境（当前系统：%s）", runtime.GOOS)
	}
	userMode := forceUser || !isRootUser()
	unitPath, err := systemdUnitPath(userMode)
	if err != nil {
		return err
	}
	argsPrefix := []string{}
	if userMode {
		argsPrefix = append(argsPrefix, "--user")
	}
	_ = exec.Command("systemctl", append(append([]string{}, argsPrefix...), "disable", "--now", systemdServiceName)...).Run()
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除 unit 文件失败 (%s): %w", unitPath, err)
	}
	_ = exec.Command("systemctl", append(append([]string{}, argsPrefix...), "daemon-reload")...).Run()
	fmt.Printf("[OK] 已彻底卸载 systemd 服务: %s\n", unitPath)
	return nil
}
