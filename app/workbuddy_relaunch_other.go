//go:build !windows

package main

// WorkBuddyRelaunchResult describes the outcome of RelaunchWorkBuddy.
type WorkBuddyRelaunchResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action,omitempty"`
	ExePath string `json:"exe_path,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// RelaunchWorkBuddy is a non-Windows stub.
func RelaunchWorkBuddy() WorkBuddyRelaunchResult {
	return WorkBuddyRelaunchResult{
		OK:     false,
		Action: "unsupported",
		Error:  "一键重启/打开 WorkBuddy 仅在 Windows 平台自动执行，请手动重启 WorkBuddy",
	}
}
