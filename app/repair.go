package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	winInetSettingsSubkey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	winUserEnvSubkey      = `Environment`
)

var repairEnvProxyKeys = []string{
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"http_proxy",
	"https_proxy",
	"all_proxy",
}

// SystemProxyBackup stores the exact HKCU Internet Settings proxy values before repair
// so RestoreBackup can revert them losslessly.
type SystemProxyBackup struct {
	HasProxyEnable   bool   `json:"has_proxy_enable"`
	ProxyEnable      uint32 `json:"proxy_enable"`
	HasProxyServer   bool   `json:"has_proxy_server"`
	ProxyServer      string `json:"proxy_server,omitempty"`
	HasProxyOverride bool   `json:"has_proxy_override"`
	ProxyOverride    string `json:"proxy_override,omitempty"`
	HasAutoConfigURL bool   `json:"has_auto_config_url"`
	AutoConfigURL    string `json:"auto_config_url,omitempty"`
}

// RepairBackup is persisted atomically at %LOCALAPPDATA%\Cairn\repair_backup.json (0600).
type RepairBackup struct {
	Version     int                `json:"version"`
	BackupAt    string             `json:"backup_at"`
	SystemProxy *SystemProxyBackup `json:"system_proxy,omitempty"`
	EnvProxy    map[string]string  `json:"env_proxy,omitempty"`
}

// RepairStatusResponse is returned by GET /api/repair/status.
type RepairStatusResponse struct {
	CheckedAt     string                  `json:"checked_at"`
	HasBackup     bool                    `json:"has_backup"`
	BackupAt      string                  `json:"backup_at,omitempty"`
	BackupSummary string                  `json:"backup_summary,omitempty"`
	Conflicts     LocalOSConflictSnapshot `json:"conflicts"`
}

// RepairActionResult is returned by POST /api/repair/proxy, /api/repair/env-proxy, and /api/repair/restore.
type RepairActionResult struct {
	OK            bool     `json:"ok"`
	Action        string   `json:"action"`
	Message       string   `json:"message"`
	AppliedItems  []string `json:"applied_items,omitempty"`
	HasBackup     bool     `json:"has_backup"`
	BackupAt      string   `json:"backup_at,omitempty"`
	BackupSummary string   `json:"backup_summary,omitempty"`
}

// RepairOps abstracts Windows registry/OS side effects for hermetic unit testing.
type RepairOps interface {
	ReadSystemProxyRaw() SystemProxyBackup
	DisableSystemProxy() error
	RestoreSystemProxy(b SystemProxyBackup) error
	ReadUserEnvProxy() map[string]string
	ClearUserEnvProxy() ([]string, error)
	RestoreUserEnvProxy(vals map[string]string) error
	OpenNetworkConnectionsPanel() error
	OpenHostsDirectory() error
}

type windowsRepairOps struct{}

func (windowsRepairOps) ReadSystemProxyRaw() SystemProxyBackup {
	var b SystemProxyBackup
	if v, ok, err := regReadDword(hkeyCurrentUser, winInetSettingsSubkey, "ProxyEnable"); err == nil && ok {
		b.HasProxyEnable = true
		b.ProxyEnable = v
	}
	if s, ok, err := regReadString(hkeyCurrentUser, winInetSettingsSubkey, "ProxyServer"); err == nil && ok {
		b.HasProxyServer = true
		b.ProxyServer = s
	}
	if s, ok, err := regReadString(hkeyCurrentUser, winInetSettingsSubkey, "ProxyOverride"); err == nil && ok {
		b.HasProxyOverride = true
		b.ProxyOverride = s
	}
	if s, ok, err := regReadString(hkeyCurrentUser, winInetSettingsSubkey, "AutoConfigURL"); err == nil && ok {
		b.HasAutoConfigURL = true
		b.AutoConfigURL = s
	}
	return b
}

func (windowsRepairOps) DisableSystemProxy() error {
	if err := regWriteDword(hkeyCurrentUser, winInetSettingsSubkey, "ProxyEnable", 0); err != nil {
		return fmt.Errorf("关闭 ProxyEnable 失败: %w", err)
	}
	if err := regDeleteValue(hkeyCurrentUser, winInetSettingsSubkey, "AutoConfigURL"); err != nil {
		return fmt.Errorf("清理 AutoConfigURL 失败: %w", err)
	}
	broadcastWindowsSettingChange("Internet Settings")
	return nil
}

func (windowsRepairOps) RestoreSystemProxy(b SystemProxyBackup) error {
	if b.HasProxyEnable {
		if err := regWriteDword(hkeyCurrentUser, winInetSettingsSubkey, "ProxyEnable", b.ProxyEnable); err != nil {
			return err
		}
	} else {
		_ = regWriteDword(hkeyCurrentUser, winInetSettingsSubkey, "ProxyEnable", 0)
	}
	if b.HasProxyServer {
		if err := regWriteString(hkeyCurrentUser, winInetSettingsSubkey, "ProxyServer", b.ProxyServer); err != nil {
			return err
		}
	}
	if b.HasProxyOverride {
		if err := regWriteString(hkeyCurrentUser, winInetSettingsSubkey, "ProxyOverride", b.ProxyOverride); err != nil {
			return err
		}
	}
	if b.HasAutoConfigURL {
		if err := regWriteString(hkeyCurrentUser, winInetSettingsSubkey, "AutoConfigURL", b.AutoConfigURL); err != nil {
			return err
		}
	} else {
		_ = regDeleteValue(hkeyCurrentUser, winInetSettingsSubkey, "AutoConfigURL")
	}
	broadcastWindowsSettingChange("Internet Settings")
	return nil
}

func (windowsRepairOps) ReadUserEnvProxy() map[string]string {
	out := make(map[string]string)
	for _, k := range repairEnvProxyKeys {
		if s, ok, err := regReadString(hkeyCurrentUser, winUserEnvSubkey, k); err == nil && ok && strings.TrimSpace(s) != "" {
			out[k] = s
		}
	}
	return out
}

func (windowsRepairOps) ClearUserEnvProxy() ([]string, error) {
	var cleared []string
	for _, k := range repairEnvProxyKeys {
		if _, ok, err := regReadString(hkeyCurrentUser, winUserEnvSubkey, k); err == nil && ok {
			if delErr := regDeleteValue(hkeyCurrentUser, winUserEnvSubkey, k); delErr != nil {
				return cleared, fmt.Errorf("删除用户环境变量 %s 失败: %w", k, delErr)
			}
			cleared = append(cleared, k)
		}
		_ = os.Unsetenv(k)
	}
	broadcastWindowsSettingChange("Environment")
	return cleared, nil
}

func (windowsRepairOps) RestoreUserEnvProxy(vals map[string]string) error {
	for k, v := range vals {
		if err := regWriteString(hkeyCurrentUser, winUserEnvSubkey, k, v); err != nil {
			return fmt.Errorf("还原用户环境变量 %s 失败: %w", k, err)
		}
		_ = os.Setenv(k, v)
	}
	broadcastWindowsSettingChange("Environment")
	return nil
}

func (windowsRepairOps) OpenNetworkConnectionsPanel() error {
	cmd := exec.Command("control.exe", "ncpa.cpl")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    false,
		CreationFlags: 0,
	}
	return cmd.Start()
}

func (windowsRepairOps) OpenHostsDirectory() error {
	hostsPath := DefaultSystemHostsPath()
	cmd := exec.Command("explorer.exe", "/select,"+hostsPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    false,
		CreationFlags: 0,
	}
	return cmd.Start()
}

func broadcastWindowsSettingChange(area string) {
	ptr, err := syscall.UTF16PtrFromString(area)
	if err != nil {
		return
	}
	var res uintptr
	_, _, _ = procSendMessageTimeoutW.Call(
		hwndBroadcast,
		wmSettingChange,
		0,
		uintptr(unsafe.Pointer(ptr)),
		smtoAbortIfHung,
		1000,
		uintptr(unsafe.Pointer(&res)),
	)
}

func GetRepairBackupPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "repair_backup.json")
}

func ReadRepairBackupAt(path string) (*RepairBackup, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b RepairBackup
	if err := json.Unmarshal(stripUTF8BOM(data), &b); err != nil {
		return nil, err
	}
	if b.SystemProxy == nil && len(b.EnvProxy) == 0 {
		return nil, os.ErrNotExist
	}
	return &b, nil
}

func SaveRepairBackupAtomic(path string, b RepairBackup) error {
	if b.Version <= 0 {
		b.Version = 1
	}
	if strings.TrimSpace(b.BackupAt) == "" {
		b.BackupAt = time.Now().Format(time.RFC3339)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return os.WriteFile(path, raw, 0600)
	}
	return nil
}

func formatRepairBackupSummary(b *RepairBackup) string {
	if b == nil {
		return ""
	}
	var parts []string
	if b.SystemProxy != nil {
		detail := "系统代理"
		if b.SystemProxy.ProxyServer != "" {
			detail += fmt.Sprintf("(%s)", b.SystemProxy.ProxyServer)
		} else if b.SystemProxy.AutoConfigURL != "" {
			detail += "(PAC)"
		}
		parts = append(parts, detail)
	}
	if len(b.EnvProxy) > 0 {
		keys := make([]string, 0, len(b.EnvProxy))
		for k := range b.EnvProxy {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts = append(parts, "环境变量("+strings.Join(keys, ",")+")")
	}
	return strings.Join(parts, " + ")
}

// RepairManager coordinates user-confirmed, reversible one-click local conflict repairs.
// It NEVER kills third-party processes and NEVER touches IME/input method settings.
type RepairManager struct {
	mu          sync.Mutex
	backupPath  string
	ops         RepairOps
	onChanged   func()
	collectFn   func(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot
}

func NewRepairManager(backupPath string, onChanged func()) *RepairManager {
	if strings.TrimSpace(backupPath) == "" {
		backupPath = GetRepairBackupPath()
	}
	return &RepairManager{
		backupPath: backupPath,
		ops:        windowsRepairOps{},
		onChanged:  onChanged,
		collectFn:  CollectLocalOSConflicts,
	}
}

func (m *RepairManager) Status(routerIP string, connected bool, ownRoamingActive bool) RepairStatusResponse {
	m.mu.Lock()
	bPath := m.backupPath
	collectFn := m.collectFn
	m.mu.Unlock()

	var conflicts LocalOSConflictSnapshot
	if collectFn != nil {
		conflicts = collectFn(routerIP, connected, ownRoamingActive)
	}

	resp := RepairStatusResponse{
		CheckedAt: time.Now().Format(time.RFC3339),
		Conflicts: conflicts,
	}
	if b, err := ReadRepairBackupAt(bPath); err == nil && b != nil {
		resp.HasBackup = true
		resp.BackupAt = b.BackupAt
		resp.BackupSummary = formatRepairBackupSummary(b)
	}
	return resp
}

// RepairSystemProxy backs up HKCU Internet Settings atomically, disables system proxy, and triggers env report.
func (m *RepairManager) RepairSystemProxy() (RepairActionResult, error) {
	m.mu.Lock()
	bPath := m.backupPath
	ops := m.ops
	onChanged := m.onChanged

	cur := ops.ReadSystemProxyRaw()
	existing, _ := ReadRepairBackupAt(bPath)
	nextBackup := RepairBackup{
		Version:  1,
		BackupAt: time.Now().Format(time.RFC3339),
	}
	if existing != nil {
		nextBackup = *existing
		nextBackup.BackupAt = time.Now().Format(time.RFC3339)
	}
	// Preserve original pre-repair snapshot if already backed up; otherwise capture current state.
	if nextBackup.SystemProxy == nil {
		cp := cur
		nextBackup.SystemProxy = &cp
	}
	if err := SaveRepairBackupAtomic(bPath, nextBackup); err != nil {
		m.mu.Unlock()
		return RepairActionResult{OK: false, Action: "repair_proxy"}, fmt.Errorf("原子备份系统代理配置失败: %w", err)
	}
	if err := ops.DisableSystemProxy(); err != nil {
		m.mu.Unlock()
		return RepairActionResult{OK: false, Action: "repair_proxy"}, err
	}
	m.mu.Unlock()

	if onChanged != nil {
		onChanged()
	}

	return RepairActionResult{
		OK:            true,
		Action:        "repair_proxy",
		Message:       "已自动备份原有设置并关闭 Windows 系统代理，可随时一键还原。",
		AppliedItems:  []string{"ProxyEnable=0", "AutoConfigURL=(cleared)"},
		HasBackup:     true,
		BackupAt:      nextBackup.BackupAt,
		BackupSummary: formatRepairBackupSummary(&nextBackup),
	}, nil
}

// RepairEnvProxy backs up HKCU Environment proxy variables atomically, clears them, broadcasts WM_SETTINGCHANGE, and triggers env report.
func (m *RepairManager) RepairEnvProxy() (RepairActionResult, error) {
	m.mu.Lock()
	bPath := m.backupPath
	ops := m.ops
	onChanged := m.onChanged

	curEnv := ops.ReadUserEnvProxy()
	existing, _ := ReadRepairBackupAt(bPath)
	nextBackup := RepairBackup{
		Version:  1,
		BackupAt: time.Now().Format(time.RFC3339),
	}
	if existing != nil {
		nextBackup = *existing
		nextBackup.BackupAt = time.Now().Format(time.RFC3339)
	}
	if len(curEnv) > 0 {
		if nextBackup.EnvProxy == nil {
			nextBackup.EnvProxy = make(map[string]string, len(curEnv))
		}
		for k, v := range curEnv {
			if _, already := nextBackup.EnvProxy[k]; !already {
				nextBackup.EnvProxy[k] = v
			}
		}
		if err := SaveRepairBackupAtomic(bPath, nextBackup); err != nil {
			m.mu.Unlock()
			return RepairActionResult{OK: false, Action: "repair_env_proxy"}, fmt.Errorf("原子备份环境变量代理失败: %w", err)
		}
	}

	cleared, err := ops.ClearUserEnvProxy()
	if err != nil {
		m.mu.Unlock()
		return RepairActionResult{OK: false, Action: "repair_env_proxy"}, err
	}
	m.mu.Unlock()

	if onChanged != nil {
		onChanged()
	}

	hasBackup := nextBackup.SystemProxy != nil || len(nextBackup.EnvProxy) > 0
	msg := "已备份并清理用户环境变量代理（HTTP_PROXY / HTTPS_PROXY / ALL_PROXY），新终端窗口即刻生效。"
	if len(cleared) == 0 {
		msg = "未发现 HKCU 用户级环境变量代理残留（已同步清理当前进程环境）。"
	}
	return RepairActionResult{
		OK:            true,
		Action:        "repair_env_proxy",
		Message:       msg,
		AppliedItems:  cleared,
		HasBackup:     hasBackup,
		BackupAt:      nextBackup.BackupAt,
		BackupSummary: formatRepairBackupSummary(&nextBackup),
	}, nil
}

// RestoreBackup restores previously backed-up system proxy and user environment proxy settings.
func (m *RepairManager) RestoreBackup() (RepairActionResult, error) {
	m.mu.Lock()
	bPath := m.backupPath
	ops := m.ops
	onChanged := m.onChanged

	backup, err := ReadRepairBackupAt(bPath)
	if err != nil || backup == nil {
		m.mu.Unlock()
		return RepairActionResult{OK: false, Action: "restore"}, fmt.Errorf("未找到可还原的修复备份")
	}

	var restored []string
	if backup.SystemProxy != nil {
		if err := ops.RestoreSystemProxy(*backup.SystemProxy); err != nil {
			m.mu.Unlock()
			return RepairActionResult{OK: false, Action: "restore"}, fmt.Errorf("还原系统代理失败: %w", err)
		}
		restored = append(restored, "Windows 系统代理")
	}
	if len(backup.EnvProxy) > 0 {
		if err := ops.RestoreUserEnvProxy(backup.EnvProxy); err != nil {
			m.mu.Unlock()
			return RepairActionResult{OK: false, Action: "restore"}, fmt.Errorf("还原环境变量代理失败: %w", err)
		}
		restored = append(restored, "用户环境变量代理")
	}
	_ = os.Remove(bPath)
	m.mu.Unlock()

	if onChanged != nil {
		onChanged()
	}

	return RepairActionResult{
		OK:           true,
		Action:       "restore",
		Message:      fmt.Sprintf("已从备份一键还原：%s。", strings.Join(restored, "、")),
		AppliedItems: restored,
		HasBackup:    false,
	}, nil
}

// OpenNetPanel opens Windows Network Connections (ncpa.cpl) so the user can safely disable
// conflicting third-party VPN/TUN adapters without force-killing processes.
func (m *RepairManager) OpenNetPanel() error {
	m.mu.Lock()
	ops := m.ops
	m.mu.Unlock()
	return ops.OpenNetworkConnectionsPanel()
}

// OpenHostsDirectory opens Windows Explorer selecting the system hosts file without modifying it.
func (m *RepairManager) OpenHostsDirectory() error {
	m.mu.Lock()
	ops := m.ops
	m.mu.Unlock()
	return ops.OpenHostsDirectory()
}
