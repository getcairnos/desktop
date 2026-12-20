//go:build !windows

package main

import (
	"os"
	"path/filepath"
)

func isWindowsReparsePoint(path string) bool {
	st, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeSymlink != 0
}

func isTrustedAdminOrSystemFile(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular() && st.Mode()&os.ModeSymlink == 0
}

func isTrustedAdminOrSystemDir(dir string) bool {
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir() && st.Mode()&os.ModeSymlink == 0
}

func persistRoamingServiceOwnerSID(tokenPath string) error {
	return nil
}

func hardenRoamingTokenDirACL(tokenPath string) error {
	return os.MkdirAll(filepath.Dir(tokenPath), 0700)
}

func hardenRoamingTokenFileACL(tokenPath string) error {
	return os.Chmod(tokenPath, 0600)
}

func hardenProgramDataBinDir(dir string) error {
	return os.Chmod(dir, 0700)
}

func hardenProgramDataBinFile(path string) error {
	return os.Chmod(path, 0600)
}
