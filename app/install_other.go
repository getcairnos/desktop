//go:build !windows

package main

import "errors"

type InstallOptions struct {
	SourceExePath          string
	DesktopShortcut        bool
	LaunchAfter            bool
	FromSetup              bool
	AutoBootstrapWorkBuddy bool
}

type UninstallOptions struct {
	Quiet      bool
	SkipDelete bool
}

func InstallHelperUserLevel(opts InstallOptions) error {
	return errors.New("当前系统暂不支持 Windows 用户级安装")
}

func UninstallHelperUserLevel(opts UninstallOptions) error {
	return errors.New("当前系统暂不支持 Windows 用户级卸载")
}

func SyncInstalledDisplayVersionIfPresent() (bool, error) {
	return false, nil
}

func SyncInstalledShortcutsAndIconsIfPresent() (bool, error) {
	return false, nil
}

func refreshInstalledShortcutsAfterSelfUpdate(exePath string) {}

func notifyShellIconCacheChanged() {}
