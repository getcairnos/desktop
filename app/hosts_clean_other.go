//go:build !windows

package main

import "errors"

// CleanHostsConflictsElevated is only supported on Windows.
func CleanHostsConflictsElevated() error {
	return errors.New("一键提权清理 hosts 仅支持 Windows 平台")
}
