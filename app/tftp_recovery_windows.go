//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// buildTFTPFirewallAddArgs builds Windows Firewall inbound allow rules under the shared
// rule name tftpRecoveryFirewallRuleName so Windows 10/11 Public/Private/Domain profiles
// (profile=any) allow both UDP 69 RRQ packets and ephemeral UDP transfer ports for selfExe.
// Deletion by name removes all rules cleanly in one command.
func buildTFTPFirewallAddArgs(selfExe string) [][]string {
	rules := [][]string{
		{
			"advfirewall", "firewall", "add", "rule",
			"name=" + tftpRecoveryFirewallRuleName,
			"dir=in",
			"action=allow",
			"profile=any",
			"protocol=UDP",
			"localport=69",
		},
	}
	if cleanExe := strings.TrimSpace(selfExe); cleanExe != "" {
		rules = append(rules, []string{
			"advfirewall", "firewall", "add", "rule",
			"name=" + tftpRecoveryFirewallRuleName,
			"dir=in",
			"action=allow",
			"profile=any",
			"protocol=UDP",
			"program=" + cleanExe,
		})
	}
	return rules
}

func buildTFTPFirewallDeleteArgs() []string {
	return []string{
		"advfirewall", "firewall", "delete", "rule",
		"name=" + tftpRecoveryFirewallRuleName,
	}
}

// RunTFTPNetPrepDirect executes the privileged TFTP network preparation directly:
// 1. Backs up adapter IPv4 config to onboard_nic_backup.json
// 2. Sets chosen wired adapter to 192.168.1.88/24 with BLANK gateway (Wi-Fi untouched)
// 3. Adds temporary Windows Firewall inbound rule CairnHelper-TFTP-Recovery for UDP 69
func RunTFTPNetPrepDirect(adapterName string) error {
	cleanAdapter, err := validateEthernetAdapterName(adapterName)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ops := windowsOfflineNetOps{}
	backupPath := GetOnboardNICBackupPath()

	onboardNICBackupMu.Lock()
	store, loadErr := loadOnboardNICBackupStore(backupPath)
	if loadErr != nil {
		store = &OnboardNICBackupStore{Version: 1, Adapters: map[string]OnboardNICIPv4Config{}}
	}
	if _, alreadyBacked := store.Adapters[cleanAdapter]; !alreadyBacked {
		cfg, rErr := ops.ReadEthernetIPv4Config(ctx, cleanAdapter)
		if rErr != nil {
			cfg = OnboardNICIPv4Config{
				AdapterName: cleanAdapter,
				DHCPEnabled: true,
				CapturedAt:  time.Now().Format(time.RFC3339),
			}
		}
		store.Adapters[cleanAdapter] = cfg
		if sErr := saveOnboardNICBackupStoreAtomic(backupPath, store); sErr != nil {
			onboardNICBackupMu.Unlock()
			return fmt.Errorf("保存网卡原始配置备份失败: %w", sErr)
		}
	}
	onboardNICBackupMu.Unlock()

	// Set static IP 192.168.1.88 / 255.255.255.0 with BLANK gateway so Wi-Fi internet stays untouched
	if err := ops.ApplyEthernetStaticIP(ctx, cleanAdapter, tftpDefaultServerIP, tftpDefaultSubnetMask, ""); err != nil {
		return fmt.Errorf("设置静态 IP 192.168.1.88 失败: %w", err)
	}

	// Remove any stale rules with the same name first, then add fresh UDP 69 + program inbound rules (profile=any)
	selfExe := ""
	if exePath, exeErr := os.Executable(); exeErr == nil && strings.TrimSpace(exePath) != "" {
		if absExe, absErr := filepath.Abs(exePath); absErr == nil && strings.TrimSpace(absExe) != "" {
			selfExe = absExe
		} else {
			selfExe = exePath
		}
	}
	_, _ = runHiddenCmd(ctx, "netsh", buildTFTPFirewallDeleteArgs()...)
	for _, fwArgs := range buildTFTPFirewallAddArgs(selfExe) {
		if out, err := runHiddenCmd(ctx, "netsh", fwArgs...); err != nil {
			_, _ = runHiddenCmd(ctx, "netsh", buildTFTPFirewallDeleteArgs()...)
			return fmt.Errorf("添加防火墙 UDP 69 / 程序临时放行规则失败: %w (%s)", err, strings.TrimSpace(out))
		}
	}
	return nil
}

// RunTFTPNetRestoreDirect executes the privileged TFTP network cleanup directly:
// 1. Restores specified adapter (or all backed-up adapters in onboard_nic_backup.json) to DHCP
// 2. Removes restored adapters from onboard_nic_backup.json
// 3. Deletes temporary Windows Firewall rule CairnHelper-TFTP-Recovery
func RunTFTPNetRestoreDirect(adapterName string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	ops := windowsOfflineNetOps{}
	backupPath := GetOnboardNICBackupPath()

	var targets []string
	cleanAdapter := strings.TrimSpace(adapterName)
	if cleanAdapter != "" {
		validated, err := validateEthernetAdapterName(cleanAdapter)
		if err != nil {
			return err
		}
		targets = append(targets, validated)
	}

	onboardNICBackupMu.Lock()
	store, _ := loadOnboardNICBackupStore(backupPath)
	if len(targets) == 0 && store != nil {
		for name := range store.Adapters {
			targets = append(targets, name)
		}
	}
	onboardNICBackupMu.Unlock()

	var firstErr error
	succeeded := make([]string, 0, len(targets))
	for _, name := range targets {
		if err := ops.RestoreEthernetDHCP(ctx, name); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("恢复网卡 %q DHCP 失败: %w", name, err)
			}
		} else {
			succeeded = append(succeeded, name)
		}
	}

	if store != nil && len(succeeded) > 0 {
		onboardNICBackupMu.Lock()
		if freshStore, err := loadOnboardNICBackupStore(backupPath); err == nil && freshStore != nil {
			for _, name := range succeeded {
				delete(freshStore.Adapters, name)
			}
			_ = saveOnboardNICBackupStoreAtomic(backupPath, freshStore)
		}
		onboardNICBackupMu.Unlock()
	}

	// Always delete the temporary TFTP firewall rule (best-effort if already absent)
	_, _ = runHiddenCmd(ctx, "netsh", buildTFTPFirewallDeleteArgs()...)
	return firstErr
}

func runSelfElevatedTFTPFlag(flagArg, adapterName string) error {
	if flagArg != TFTPNetPrepFlag && flagArg != TFTPNetRestoreFlag {
		return fmt.Errorf("拒绝执行未授权的 TFTP 提权参数")
	}
	selfExe, err := os.Executable()
	if err != nil || strings.TrimSpace(selfExe) == "" {
		return fmt.Errorf("无法定位当前程序路径: %v", err)
	}
	if absExe, absErr := filepath.Abs(selfExe); absErr == nil && strings.TrimSpace(absExe) != "" {
		selfExe = absExe
	}
	if st, statErr := os.Stat(selfExe); statErr != nil || st.IsDir() {
		return fmt.Errorf("当前程序文件不可用")
	}

	params := flagArg
	if cleanAdapter := strings.TrimSpace(adapterName); cleanAdapter != "" {
		validated, vErr := validateEthernetAdapterName(cleanAdapter)
		if vErr != nil {
			return vErr
		}
		params = fmt.Sprintf("%s --adapter %s", flagArg, syscall.EscapeArg(validated))
	}

	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(selfExe)
	if err != nil {
		return err
	}
	paramPtr, err := syscall.UTF16PtrFromString(params)
	if err != nil {
		return err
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
			return ErrTFTPElevationCancelled
		}
		return fmt.Errorf("拉起管理员授权失败: %v", lastErr)
	}
	if sei.HProcess != 0 {
		defer syscall.CloseHandle(syscall.Handle(sei.HProcess))
		waitEvent, waitErr := syscall.WaitForSingleObject(syscall.Handle(sei.HProcess), 30000)
		if waitEvent == syscall.WAIT_TIMEOUT {
			return fmt.Errorf("等待网络配置操作超时，请稍后重试")
		}
		if waitErr != nil || waitEvent == syscall.WAIT_FAILED {
			return fmt.Errorf("等待提权子进程状态失败: %v", waitErr)
		}
		var exitCode uint32
		if err := syscall.GetExitCodeProcess(syscall.Handle(sei.HProcess), &exitCode); err != nil {
			return fmt.Errorf("无法确认操作退出码: %w", err)
		}
		if exitCode != 0 {
			return fmt.Errorf("网络配置未能成功完成（退出码 %d）", exitCode)
		}
	}
	return nil
}

// RunTFTPNetPrepElevated prepares wired NIC & firewall for TFTP recovery via UAC if needed.
func RunTFTPNetPrepElevated(adapterName string) error {
	if IsProcessElevated() {
		return RunTFTPNetPrepDirect(adapterName)
	}
	return runSelfElevatedTFTPFlag(TFTPNetPrepFlag, adapterName)
}

// RunTFTPNetRestoreElevated restores wired NIC DHCP & deletes firewall rule via UAC if needed.
func RunTFTPNetRestoreElevated(adapterName string) error {
	if IsProcessElevated() {
		return RunTFTPNetRestoreDirect(adapterName)
	}
	return runSelfElevatedTFTPFlag(TFTPNetRestoreFlag, adapterName)
}
