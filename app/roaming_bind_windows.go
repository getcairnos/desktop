//go:build windows

package main

import (
	"encoding/binary"
	"net"
	"strings"
	"syscall"
	"time"
)

const (
	// winIPUnicastIf is IP_UNICAST_IF (31) on Windows IPPROTO_IP.
	// Per Microsoft Docs, IPv4 IP_UNICAST_IF expects the interface index in network byte order (big-endian).
	winIPUnicastIf = 31
)

// BindControlPhysicalInterface returns a net.Dialer.Control hook that pins outbound IPv4 sockets
// to the specified physical NIC interface index via IP_UNICAST_IF so control-plane, router probe,
// upstream local DNS, and L2 domestic direct traffic can never loop back into the Wintun adapter.
func BindControlPhysicalInterface(ifaceIndex uint32) func(network, address string, c syscall.RawConn) error {
	if ifaceIndex == 0 {
		return nil
	}
	return func(network, address string, c syscall.RawConn) error {
		if strings.HasSuffix(network, "6") {
			return nil
		}
		var sockErr error
		ctrlErr := c.Control(func(fd uintptr) {
			// Convert host uint32 interface index to network byte order (big-endian) for IP_UNICAST_IF.
			var be [4]byte
			binary.BigEndian.PutUint32(be[:], ifaceIndex)
			val := int(binary.LittleEndian.Uint32(be[:]))
			sockErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, winIPUnicastIf, val)
		})
		if ctrlErr != nil {
			return ctrlErr
		}
		return sockErr
	}
}

// NewPhysicalBoundDialer constructs a net.Dialer bound to ifaceIndex (when > 0) to prevent TUN loops.
func NewPhysicalBoundDialer(ifaceIndex uint32, timeout time.Duration) *net.Dialer {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		Control:   BindControlPhysicalInterface(ifaceIndex),
	}
}

// FindDefaultPhysicalInterfaceIndex returns the OS interface index of the first active, non-loopback,
// non-VPN/TUN physical IPv4 interface suitable for anti-loop IP_UNICAST_IF binding.
func FindDefaultPhysicalInterfaceIndex() uint32 {
	ifaces, err := net.Interfaces()
	if err != nil {
		return 0
	}
	snap := collectWindowsNetworkSnapshot()
	descByName := make(map[string]string, len(snap.Adapters))
	for _, ad := range snap.Adapters {
		if ad.Name != "" && ad.Description != "" {
			descByName[ad.Name] = ad.Description
		}
	}
	var items []AdapterItem
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		items = append(items, AdapterItem{Name: iface.Name, Description: descByName[iface.Name], Status: "Up"})
	}
	vpn := DetectVpnAdapters(items)
	vpnNames := make(map[string]struct{}, len(vpn.VpnTunAdapters))
	for _, a := range vpn.VpnTunAdapters {
		vpnNames[a.Name] = struct{}{}
	}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isEasyTierTunInterfaceName(iface.Name) {
			continue
		}
		if _, isVPN := vpnNames[iface.Name]; isVPN {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP.To4()
			case *net.IPAddr:
				ip = v.IP.To4()
			}
			if ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
				if iface.Index > 0 {
					return uint32(iface.Index)
				}
			}
		}
	}
	return 0
}
