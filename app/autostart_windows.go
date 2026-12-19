//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
)

const (
	autoStartRegSubkey = `Software\Microsoft\Windows\CurrentVersion\Run`
	autoStartValueName = "CairnHelper"
)

func IsAutoStartEnabled() (bool, error) {
	val, exists, err := regReadString(hkeyCurrentUser, autoStartRegSubkey, autoStartValueName)
	if err != nil {
		return false, err
	}
	return exists && strings.TrimSpace(val) != "", nil
}

func formatAutoStartCommand(exePath string) string {
	return fmt.Sprintf(`"%s" --silent`, exePath)
}

func SetAutoStart(enabled bool) error {
	if !enabled {
		return regDeleteValue(hkeyCurrentUser, autoStartRegSubkey, autoStartValueName)
	}
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("无法获取程序路径：%w", err)
	}
	cmdLine := formatAutoStartCommand(exePath)
	return regWriteString(hkeyCurrentUser, autoStartRegSubkey, autoStartValueName, cmdLine)
}
