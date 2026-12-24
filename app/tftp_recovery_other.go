//go:build !windows

package main

import "errors"

// RunTFTPNetPrepDirect is only supported on Windows.
func RunTFTPNetPrepDirect(_ string) error {
	return errors.New("当前系统暂不支持自动配置 TFTP 恢复网卡，请手动将有线网卡设为 192.168.1.88/24（网关留空）")
}

// RunTFTPNetRestoreDirect is only supported on Windows.
func RunTFTPNetRestoreDirect(_ string) error {
	return errors.New("当前系统暂不支持自动恢复网卡，请手动改回自动获取 IP (DHCP)")
}

// RunTFTPNetPrepElevated is only supported on Windows.
func RunTFTPNetPrepElevated(adapterName string) error {
	return RunTFTPNetPrepDirect(adapterName)
}

// RunTFTPNetRestoreElevated is only supported on Windows.
func RunTFTPNetRestoreElevated(adapterName string) error {
	return RunTFTPNetRestoreDirect(adapterName)
}
