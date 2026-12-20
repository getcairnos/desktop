//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	autoStartRegSubkey = `Software\Microsoft\Windows\CurrentVersion\Run`
	autoStartValueName = "CairnHelper"
)

type autoStartRegIO struct {
	Read  func(subkey, valueName string) (string, bool, error)
	Write func(subkey, valueName, value string) error
}

func defaultAutoStartRegIO() autoStartRegIO {
	return autoStartRegIO{
		Read: func(subkey, valueName string) (string, bool, error) {
			return regReadString(hkeyCurrentUser, subkey, valueName)
		},
		Write: func(subkey, valueName, value string) error {
			return regWriteString(hkeyCurrentUser, subkey, valueName, value)
		},
	}
}

// isGoTestExecutable guards against accidental HKCU mutations when invoked under `go test`.
func isGoTestExecutable(exePath string) bool {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(exePath)))
	return strings.HasSuffix(base, ".test.exe") || strings.HasSuffix(base, ".test")
}

// parseAutoStartCommand extracts the executable path and whether --silent is present.
func parseAutoStartCommand(cmdLine string) (exePath string, hasSilent bool) {
	trimmed := strings.TrimSpace(cmdLine)
	if trimmed == "" {
		return "", false
	}
	var rest string
	if strings.HasPrefix(trimmed, `"`) {
		endQuote := strings.Index(trimmed[1:], `"`)
		if endQuote >= 0 {
			exePath = strings.TrimSpace(trimmed[1 : 1+endQuote])
			rest = strings.TrimSpace(trimmed[2+endQuote:])
		} else {
			exePath = strings.TrimSpace(strings.Trim(trimmed, `"`))
		}
	} else {
		// Unquoted command line: split before the first " --" or "\t--" flag if present.
		lower := strings.ToLower(trimmed)
		splitIdx := -1
		for _, sep := range []string{" --", "\t--"} {
			if idx := strings.Index(lower, sep); idx >= 0 && (splitIdx < 0 || idx < splitIdx) {
				splitIdx = idx
			}
		}
		if splitIdx >= 0 {
			exePath = strings.TrimSpace(trimmed[:splitIdx])
			rest = strings.TrimSpace(trimmed[splitIdx:])
		} else {
			exePath = trimmed
		}
	}
	for _, tok := range strings.Fields(rest) {
		if strings.EqualFold(tok, "--silent") {
			hasSilent = true
			break
		}
	}
	return exePath, hasSilent
}

func autoStartCommandMatches(existingVal, targetExe string) bool {
	targetExe = strings.TrimSpace(targetExe)
	if targetExe == "" {
		return false
	}
	exe, hasSilent := parseAutoStartCommand(existingVal)
	if strings.TrimSpace(exe) == "" || !hasSilent {
		return false
	}
	return strings.EqualFold(filepath.Clean(exe), filepath.Clean(targetExe))
}

func IsAutoStartEnabled() (bool, error) {
	val, exists, err := regReadString(hkeyCurrentUser, autoStartRegSubkey, autoStartValueName)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, nil
	}
	exe, _ := parseAutoStartCommand(val)
	return strings.TrimSpace(exe) != "", nil
}

func formatAutoStartCommand(exePath string) string {
	return fmt.Sprintf(`"%s" --silent`, filepath.Clean(exePath))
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

// syncAutoStartPathAt refreshes HKCU\...\Run\CairnHelper to `"<targetExe>" --silent`
// ONLY if the entry already exists (user opted in) and either points to a stale path
// or is missing the --silent flag.
func syncAutoStartPathAt(targetExe string, io autoStartRegIO) (bool, error) {
	targetExe = strings.TrimSpace(targetExe)
	if targetExe == "" || isGoTestExecutable(targetExe) {
		return false, nil
	}
	if io.Read == nil || io.Write == nil {
		return false, nil
	}
	val, exists, err := io.Read(autoStartRegSubkey, autoStartValueName)
	if err != nil {
		return false, err
	}
	existingExe, _ := parseAutoStartCommand(val)
	if !exists || strings.TrimSpace(existingExe) == "" {
		return false, nil
	}
	if autoStartCommandMatches(val, targetExe) {
		return false, nil
	}
	desired := formatAutoStartCommand(targetExe)
	if err := io.Write(autoStartRegSubkey, autoStartValueName, desired); err != nil {
		return false, err
	}
	return true, nil
}

func syncAutoStartPathForExe(targetExe string) (bool, error) {
	return syncAutoStartPathAt(targetExe, defaultAutoStartRegIO())
}

// SyncAutoStartPathIfEnabled self-heals a stale or flagless HKCU Run entry to the
// currently running executable path with --silent. Safe no-op under `go test`.
func SyncAutoStartPathIfEnabled() (bool, error) {
	exePath, err := os.Executable()
	if err != nil {
		return false, err
	}
	return syncAutoStartPathAt(exePath, defaultAutoStartRegIO())
}
