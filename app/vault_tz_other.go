//go:build !windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// VaultTZActiveEntry tracks one active AI Vault session inside vault_tz_state.json.
type VaultTZActiveEntry struct {
	ProfileDir    string `json:"profile_dir,omitempty"`
	DedicatedMode bool   `json:"dedicated_mode"`
	SwitchedAt    string `json:"switched_at"`
}

// VaultTZState records timezone linkage state (mainly used on Windows; kept cross-platform for compilation).
type VaultTZState struct {
	VaultID       string                        `json:"vault_id"`
	ProfileDir    string                        `json:"profile_dir,omitempty"`
	OriginalWinTZ string                        `json:"original_win_tz"`
	TargetIANA    string                        `json:"target_iana"`
	TargetWinTZ   string                        `json:"target_win_tz"`
	DedicatedMode bool                          `json:"dedicated_mode"`
	SwitchedAt    string                        `json:"switched_at"`
	ActiveVaults  map[string]VaultTZActiveEntry `json:"active_vaults,omitempty"`
}

func GetVaultTZStatePath() string {
	return filepath.Join(filepath.Dir(GetRoamingServiceTokenPath()), "vault_tz_state.json")
}

func ReadVaultTZStateAt(path string) (*VaultTZState, error) {
	if strings.TrimSpace(path) == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st VaultTZState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func WriteVaultTZStateAt(path string, st VaultTZState) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("empty state path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

func RemoveVaultTZStateAt(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func GetCurrentWindowsTimezone() (string, error) {
	return "", errors.New("windows timezone API is only available on Windows")
}

func SetWindowsTimezoneNative(winTZKeyName string) error {
	return errors.New("windows timezone API is only available on Windows")
}

func IsVaultChromeRunningForProfile(profileDir string) bool {
	return false
}

// FindOriginalChromeBrowser locates official Google Chrome on macOS/Linux.
func FindOriginalChromeBrowser() string {
	if runtime.GOOS == "darwin" {
		candidates := []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, "Applications", "Google Chrome.app", "Contents", "MacOS", "Google Chrome"))
		}
		for _, p := range candidates {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
		}
		return ""
	}
	for _, p := range []string{"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable"} {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// BuildVaultLaunchEnv injects native process-level TZ=<IANA> on macOS/Linux (ADR-061 §3.2).
func BuildVaultLaunchEnv(ianaTZ string) []string {
	tz := strings.TrimSpace(ianaTZ)
	if tz == "" {
		return nil
	}
	base := os.Environ()
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(kv, "TZ=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "TZ="+tz)
	return out
}

func OpenWindowsAdditionalClocksSettings() error {
	return errors.New("additional clocks control panel is only available on Windows")
}

func CreateVaultDesktopShortcut(lnkPath, helperExePath, vaultID, vaultName string) error {
	return nil
}

func getVaultDesktopDir() string {
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, "Desktop")
}
