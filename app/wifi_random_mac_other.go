//go:build !windows

package main

import "context"

var wifiNetshRunnerOverride wifiNetshRunnerFn

func detectWiFiRandomMAC(ctx context.Context) WiFiRandomMACStatus {
	if wifiNetshRunnerOverride != nil {
		return detectWiFiRandomMACWithRunner(ctx, true, wifiNetshRunnerOverride)
	}
	return detectWiFiRandomMACWithRunner(ctx, false, nil)
}

func disableWiFiRandomMAC(ctx context.Context, ssid string) WiFiDisableRandomMACResult {
	if wifiNetshRunnerOverride != nil {
		return disableWiFiRandomMACWithRunner(ctx, true, ssid, wifiNetshRunnerOverride)
	}
	return disableWiFiRandomMACWithRunner(ctx, false, ssid, nil)
}
