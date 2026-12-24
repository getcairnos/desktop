//go:build windows

package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

type windowsOfflineNetOps struct{}

func defaultPlatformOfflineNetOps() onboardOfflineNetOps {
	return windowsOfflineNetOps{}
}

func (windowsOfflineNetOps) Supported() bool {
	return true
}

func parseNetshIPv4ShowConfig(adapterName, raw string) OnboardNICIPv4Config {
	cfg := OnboardNICIPv4Config{
		AdapterName: adapterName,
		DHCPEnabled: true,
		CapturedAt:  time.Now().Format(time.RFC3339),
	}
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		low := strings.ToLower(trimmed)
		if trimmed == "" {
			continue
		}
		if strings.Contains(low, "dhcp") && (strings.Contains(low, ":") || strings.Contains(trimmed, "：")) {
			if strings.Contains(low, "no") || strings.Contains(trimmed, "否") {
				cfg.DHCPEnabled = false
			} else if strings.Contains(low, "yes") || strings.Contains(trimmed, "是") {
				cfg.DHCPEnabled = true
			}
			continue
		}
		if (strings.Contains(low, "ip address") || strings.Contains(trimmed, "IP 地址")) && cfg.IPv4 == "" {
			if ip := extractFirstIPv4(trimmed); ip != "" {
				cfg.IPv4 = ip
			}
			continue
		}
		if (strings.Contains(low, "subnet prefix") || strings.Contains(trimmed, "子网前缀")) && cfg.SubnetMask == "" {
			if idx := strings.Index(low, "mask"); idx >= 0 {
				if ip := extractFirstIPv4(trimmed[idx:]); ip != "" {
					cfg.SubnetMask = ip
				}
			} else if idx := strings.Index(trimmed, "掩码"); idx >= 0 {
				if ip := extractFirstIPv4(trimmed[idx:]); ip != "" {
					cfg.SubnetMask = ip
				}
			}
			continue
		}
		if (strings.Contains(low, "default gateway") || strings.Contains(trimmed, "默认网关")) && cfg.Gateway == "" {
			if ip := extractFirstIPv4(trimmed); ip != "" {
				cfg.Gateway = ip
			}
		}
	}
	return cfg
}

func extractFirstIPv4(s string) string {
	for _, tok := range strings.Fields(s) {
		clean := strings.Trim(tok, ",;()[]/:：")
		if ip := net.ParseIP(clean); ip != nil && ip.To4() != nil {
			return ip.To4().String()
		}
	}
	return ""
}

func (windowsOfflineNetOps) ReadEthernetIPv4Config(ctx context.Context, adapterName string) (OnboardNICIPv4Config, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runHiddenCmd(cctx, "netsh", "interface", "ipv4", "show", "config", "name="+adapterName)
	if err != nil {
		return OnboardNICIPv4Config{}, err
	}
	cfg := parseNetshIPv4ShowConfig(adapterName, out)
	if dnsOut, dnsErr := runHiddenCmd(cctx, "netsh", "interface", "ipv4", "show", "dnsservers", "name="+adapterName); dnsErr == nil {
		cfg.DNSServers = parseNetshStaticDNSServers(dnsOut)
	}
	return cfg, nil
}

func (windowsOfflineNetOps) ApplyEthernetStaticIP(ctx context.Context, adapterName, ipv4, mask, gateway string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := buildNetshStaticIPArgs(adapterName, ipv4, mask, gateway)
	out, err := runHiddenCmd(cctx, "netsh", args...)
	if err != nil {
		detail := strings.TrimSpace(out)
		if detail != "" {
			return fmt.Errorf("%w (%s)", err, detail)
		}
		return err
	}
	return nil
}

// isNetshDHCPAlreadyEnabledOutput detects Windows netsh output (Chinese or English)
// indicating DHCP is already enabled on the target interface, which netsh reports with exit code 1.
func isNetshDHCPAlreadyEnabledOutput(out string) bool {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return false
	}
	low := strings.ToLower(trimmed)
	return strings.Contains(low, "already enabled") ||
		strings.Contains(trimmed, "已启用 DHCP") ||
		strings.Contains(trimmed, "已经在此接口上启用") ||
		(strings.Contains(low, "dhcp") && strings.Contains(trimmed, "已启用"))
}

func (w windowsOfflineNetOps) RestoreEthernetDHCP(ctx context.Context, adapterName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	addrArgs, dnsArgs := buildNetshRestoreDHCPArgs(adapterName)
	if out, err := runHiddenCmd(cctx, "netsh", addrArgs...); err != nil {
		if !isNetshDHCPAlreadyEnabledOutput(out) {
			// Double-check live adapter config: if DHCP is already enabled, treat as idempotent success.
			if cfg, rErr := w.ReadEthernetIPv4Config(cctx, adapterName); rErr != nil || !cfg.DHCPEnabled {
				detail := strings.TrimSpace(out)
				if detail != "" {
					return fmt.Errorf("%w (%s)", err, detail)
				}
				return err
			}
		}
	}
	// Best-effort restore DNS to DHCP and renew lease
	_, _ = runHiddenCmd(cctx, "netsh", dnsArgs...)
	_, _ = runHiddenCmd(cctx, "ipconfig", "/renew", adapterName)
	return nil
}
