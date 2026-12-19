//go:build !windows

package main

import "errors"

func IsRoamingServiceInstalled() bool {
	return false
}

func QueryRoamingServiceSCMStatus() RoamingServiceSCMStatus {
	return RoamingServiceSCMStatus{
		Installed:     false,
		State:         "not_installed",
		BinaryMatches: true,
	}
}

func RunRoamingServiceSCM() int {
	return 1
}

func InstallRoamingServiceDirect() error {
	return errors.New("Windows 系统服务仅支持在 Windows 平台安装")
}

func UninstallRoamingServiceDirect() error {
	return errors.New("Windows 系统服务仅支持在 Windows 平台卸载")
}

func InstallRoamingServiceElevated() error {
	return errors.New("Windows 系统服务仅支持在 Windows 平台安装")
}

func UninstallRoamingServiceElevated() error {
	return errors.New("Windows 系统服务仅支持在 Windows 平台卸载")
}

func PromptStartupRoamingInstallNative(title, body string) bool {
	return false
}
