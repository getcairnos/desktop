//go:build windows

package main

import (
	"context"
	"os/exec"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

var (
	wifiNetshRunnerOverride wifiNetshRunnerFn
	modKernel32WiFi         = syscall.NewLazyDLL("kernel32.dll")
	procMultiByteToWideChar = modKernel32WiFi.NewProc("MultiByteToWideChar")
)

const (
	winCPOEMCP         = 1
	winCreateNoWindow  = 0x08000000
)

// decodeWindowsOEMOutput decodes Windows console command output (e.g. CP936/GBK on Chinese Windows)
// to UTF-8 when the raw bytes are not already valid UTF-8.
func decodeWindowsOEMOutput(raw []byte) string {
	if len(raw) == 0 || utf8.Valid(raw) {
		return string(raw)
	}
	n, _, _ := procMultiByteToWideChar.Call(
		uintptr(winCPOEMCP),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		0,
		0,
	)
	if n == 0 {
		return string(raw)
	}
	buf := make([]uint16, n)
	n2, _, _ := procMultiByteToWideChar.Call(
		uintptr(winCPOEMCP),
		0,
		uintptr(unsafe.Pointer(&raw[0])),
		uintptr(len(raw)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if n2 == 0 {
		return string(raw)
	}
	return syscall.UTF16ToString(buf[:n2])
}

func runWindowsNetshWLAN(ctx context.Context, args ...string) (string, error) {
	if wifiNetshRunnerOverride != nil {
		return wifiNetshRunnerOverride(ctx, args...)
	}
	cmd := exec.CommandContext(ctx, "netsh", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNoWindow,
	}
	raw, err := cmd.CombinedOutput()
	return decodeWindowsOEMOutput(raw), err
}

func detectWiFiRandomMAC(ctx context.Context) WiFiRandomMACStatus {
	return detectWiFiRandomMACWithRunner(ctx, true, runWindowsNetshWLAN)
}

func disableWiFiRandomMAC(ctx context.Context, ssid string) WiFiDisableRandomMACResult {
	return disableWiFiRandomMACWithRunner(ctx, true, ssid, runWindowsNetshWLAN)
}
