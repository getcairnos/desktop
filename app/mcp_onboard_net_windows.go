//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"
)

const (
	winIfTypeEthernet = 6
	winIfTypeIEEE80211 = 71
)

func classifyWindowsAdapterType(ifType uint32, name, desc string) string {
	combined := strings.ToLower(strings.TrimSpace(name + " " + desc))
	// USB tethering / RNDIS / Mobile USB Ethernet
	if strings.Contains(combined, "rndis") ||
		strings.Contains(combined, "apple mobile device ethernet") ||
		strings.Contains(combined, "android") && strings.Contains(combined, "usb") ||
		strings.Contains(combined, "usb") && (strings.Contains(combined, "network") || strings.Contains(combined, "tether") || strings.Contains(combined, "ncm")) {
		return "usb"
	}
	// Wi-Fi / WLAN
	if ifType == winIfTypeIEEE80211 ||
		strings.Contains(combined, "wi-fi") ||
		strings.Contains(combined, "wifi") ||
		strings.Contains(combined, "wlan") ||
		strings.Contains(combined, "wireless") ||
		strings.Contains(combined, "802.11") ||
		strings.Contains(combined, "无线") {
		return "wifi"
	}
	return "ethernet"
}

func isVirtualOrNonPhysicalAdapter(name, desc string) bool {
	if vpn := DetectVpnAdapters([]AdapterItem{{Name: name, Description: desc, Status: "Up"}}); len(vpn.VpnTunAdapters) > 0 {
		return true
	}
	combined := strings.ToLower(strings.TrimSpace(name + " " + desc))
	virtualKeywords := []string{
		"loopback",
		"hyper-v",
		"vethernet",
		"vmware",
		"virtualbox",
		"vboxnet",
		"wsl",
		"bluetooth",
		"teredo",
		"isatap",
		"6to4",
		"wan miniport",
		"microsoft wi-fi direct",
		"microsoft kernel debug",
		"npcap",
		"docker",
		"bridge",
	}
	for _, kw := range virtualKeywords {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return false
}

func collectPhysicalNICsPlatform(ctx context.Context) []OnboardNICInfo {
	ifaces, err := net.Interfaces()
	if err != nil {
		return []OnboardNICInfo{}
	}

	type adapterMeta struct {
		desc    string
		ifType  uint32
		ipv4    string
		gateway string
	}
	metaByIdx := map[uint32]adapterMeta{}

	var bufLen uint32 = 16 * 1024
	buf := make([]byte, bufLen)
	r0, _, _ := procGetAdaptersInfo.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r0 == errBufferOverflow && bufLen > 0 && bufLen <= 4*1024*1024 {
		buf = make([]byte, bufLen)
		r0, _, _ = procGetAdaptersInfo.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&bufLen)),
		)
	}
	if r0 == 0 && len(buf) >= int(unsafe.Sizeof(winIPAdapterInfo{})) {
		for cur := (*winIPAdapterInfo)(unsafe.Pointer(&buf[0])); cur != nil; cur = cur.Next {
			m := adapterMeta{
				desc:   cStringBytes(cur.Description[:]),
				ifType: cur.Type,
			}
			for ipNode := &cur.IPAddressList; ipNode != nil; ipNode = ipNode.Next {
				ip := cStringBytes(ipNode.IPAddress[:])
				if ip != "" && ip != "0.0.0.0" {
					m.ipv4 = ip
					break
				}
			}
			for gwNode := &cur.GatewayList; gwNode != nil; gwNode = gwNode.Next {
				gw := cStringBytes(gwNode.IPAddress[:])
				if gw != "" && gw != "0.0.0.0" {
					m.gateway = gw
					break
				}
			}
			metaByIdx[cur.Index] = m
		}
	}

	publicRouteIfs, routeTableOK := queryPublicDefaultRouteInterfacesFn()
	globalInternetOK := probeQuickInternetOK(ctx)

	out := make([]OnboardNICInfo, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		meta := metaByIdx[uint32(iface.Index)]
		if isVirtualOrNonPhysicalAdapter(iface.Name, meta.desc) {
			continue
		}

		ipv4 := meta.ipv4
		if ipv4 == "" {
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
		}

		status := "down"
		if iface.Flags&net.FlagUp != 0 {
			status = "up"
		}
		nicType := classifyWindowsAdapterType(meta.ifType, iface.Name, meta.desc)

		internetOK := false
		if status == "up" && meta.gateway != "" && globalInternetOK && !strings.HasPrefix(ipv4, "192.168.10.") {
			if routeTableOK {
				internetOK = publicRouteIfs[uint32(iface.Index)]
			} else {
				internetOK = true
			}
		}

		out = append(out, OnboardNICInfo{
			Name:        iface.Name,
			Description: meta.desc,
			Type:        nicType,
			Status:      status,
			IPv4:        ipv4,
			Gateway:     meta.gateway,
			InternetOK:  internetOK,
		})
	}
	return out
}

func probeQuickInternetOK(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	dialer := &net.Dialer{Timeout: 1200 * time.Millisecond}
	for _, addr := range []string{"223.5.5.5:53", "119.29.29.29:53"} {
		dctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		conn, err := dialer.DialContext(dctx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// refreshEthernetDHCPPlatform renews DHCP leases ONLY for the specified physical ethernet adapter names.
// It never touches Wi-Fi or USB tethering adapters.
func refreshEthernetDHCPPlatform(ctx context.Context, ethernetNames []string) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	refreshed := make([]string, 0, len(ethernetNames))
	for _, rawName := range ethernetNames {
		name := strings.TrimSpace(rawName)
		if name == "" || strings.ContainsAny(name, "\r\n\x00") {
			continue
		}
		cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := runHiddenCmd(cmdCtx, "ipconfig", "/renew", name)
		cancel()
		if err == nil {
			refreshed = append(refreshed, name)
		}
	}
	return refreshed
}

// revealInExplorerPlatform highlights a verified local firmware file in Windows Explorer
// without ever invoking cmd.exe or PowerShell.
func revealInExplorerPlatform(rawPath string) error {
	p := strings.TrimSpace(rawPath)
	if p == "" || strings.ContainsAny(p, "\r\n\x00\",;&|`$") {
		return errors.New("安全限制：文件路径包含非法控制或分隔字符")
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return fmt.Errorf("解析文件路径失败: %w", err)
	}
	realPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return fmt.Errorf("解析真实文件路径失败: %w", err)
	}
	if strings.ContainsAny(realPath, "\r\n\x00\",;&|`$") {
		return errors.New("安全限制：解析后的文件路径包含非法字符")
	}
	st, err := os.Stat(realPath)
	if err != nil || st.IsDir() {
		return errors.New("目标文件不存在或为目录")
	}
	cmd := exec.Command("explorer.exe", "/select,"+realPath)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("调用资源管理器定位文件失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
