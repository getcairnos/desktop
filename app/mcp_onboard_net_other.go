//go:build !windows

package main

import (
	"context"
	"errors"
	"net"
	"strings"
)

func collectPhysicalNICsPlatform(_ context.Context) []OnboardNICInfo {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []OnboardNICInfo{}
	}
	out := make([]OnboardNICInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		ipv4 := ""
		if addrs, aerr := iface.Addrs(); aerr == nil {
			for _, a := range addrs {
				if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil {
					if v4 := ipNet.IP.To4(); v4 != nil && !v4.IsLoopback() {
						ipv4 = v4.String()
						break
					}
				}
			}
		}
		status := "down"
		if iface.Flags&net.FlagUp != 0 {
			status = "up"
		}
		nicType := "ethernet"
		low := strings.ToLower(iface.Name)
		if strings.Contains(low, "wl") || strings.Contains(low, "wifi") {
			nicType = "wifi"
		} else if strings.Contains(low, "usb") {
			nicType = "usb"
		}
		out = append(out, OnboardNICInfo{
			Name:   iface.Name,
			Type:   nicType,
			Status: status,
			IPv4:   ipv4,
		})
	}
	return out
}

func refreshEthernetDHCPPlatform(_ context.Context, _ []string) []string {
	return []string{}
}

func revealInExplorerPlatform(_ string) error {
	return errors.New("reveal_in_explorer 仅在 Windows 平台受支持")
}
