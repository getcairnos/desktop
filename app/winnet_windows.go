//go:build windows

package main

import (
	"bytes"
	"net"
	"strings"
	"syscall"
	"unsafe"
)

var (
	modIphlpapi          = syscall.NewLazyDLL("iphlpapi.dll")
	procGetAdaptersInfo  = modIphlpapi.NewProc("GetAdaptersInfo")
	procGetNetworkParams = modIphlpapi.NewProc("GetNetworkParams")
)

const errBufferOverflow = 111

type winIPAddrString struct {
	Next      *winIPAddrString
	IPAddress [16]byte
	IPMask    [16]byte
	Context   uint32
}

type winIPAdapterInfo struct {
	Next                *winIPAdapterInfo
	ComboIndex          uint32
	AdapterName         [260]byte
	Description         [132]byte
	AddressLength       uint32
	Address             [8]byte
	Index               uint32
	Type                uint32
	DhcpEnabled         uint32
	CurrentIPAddress    *winIPAddrString
	IPAddressList       winIPAddrString
	GatewayList         winIPAddrString
	DhcpServer          winIPAddrString
	HaveWins            int32
	PrimaryWinsServer   winIPAddrString
	SecondaryWinsServer winIPAddrString
	LeaseObtained       int64
	LeaseExpires        int64
}

type winFixedInfo struct {
	HostName         [132]byte
	DomainName       [132]byte
	CurrentDNSServer *winIPAddrString
	DNSServerList    winIPAddrString
	NodeType         uint32
	ScopeID          [260]byte
	EnableRouting    uint32
	EnableProxy      uint32
	EnableDNS        uint32
}

func cStringBytes(b []byte) string {
	if idx := bytes.IndexByte(b, 0); idx >= 0 {
		b = b[:idx]
	}
	return strings.TrimSpace(string(b))
}

type adapterSnapshot struct {
	Adapters        []AdapterItem
	DefaultGateways []string
	DNSServers      []string
}

func collectWindowsNetworkSnapshot() adapterSnapshot {
	snap := adapterSnapshot{
		Adapters:        []AdapterItem{},
		DefaultGateways: []string{},
		DNSServers:      []string{},
	}

	seenGW := map[string]bool{}
	seenDNS := map[string]bool{}
	descByIndex := map[uint32]string{}

	// 1. Collect all Up, non-loopback interfaces first so GetAdaptersInfo only records
	//    DefaultGateways from active physical interfaces (ignoring stale disconnected NICs and TUN/VPN adapters).
	var upIfaces []net.Interface
	upIndexToName := map[uint32]string{}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			upIfaces = append(upIfaces, iface)
			upIndexToName[uint32(iface.Index)] = iface.Name
		}
	}

	// 2. GetAdaptersInfo for descriptions and active non-VPN IPv4 gateways
	var bufLen uint32 = 16 * 1024
	buf := make([]byte, bufLen)
	r0, _, _ := procGetAdaptersInfo.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
	)
	if r0 == errBufferOverflow && bufLen > 0 {
		buf = make([]byte, bufLen)
		r0, _, _ = procGetAdaptersInfo.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&bufLen)),
		)
	}
	if r0 == 0 && len(buf) >= int(unsafe.Sizeof(winIPAdapterInfo{})) {
		for cur := (*winIPAdapterInfo)(unsafe.Pointer(&buf[0])); cur != nil; cur = cur.Next {
			desc := cStringBytes(cur.Description[:])
			if desc != "" {
				descByIndex[cur.Index] = desc
			}
			ifaceName, isUp := upIndexToName[cur.Index]
			if !isUp {
				continue
			}
			if vpn := DetectVpnAdapters([]AdapterItem{{Name: ifaceName, Description: desc, Status: "Up"}}); len(vpn.VpnTunAdapters) > 0 {
				continue
			}
			for gw := &cur.GatewayList; gw != nil; gw = gw.Next {
				ip := cStringBytes(gw.IPAddress[:])
				if ip != "" && ip != "0.0.0.0" && !seenGW[ip] {
					seenGW[ip] = true
					snap.DefaultGateways = append(snap.DefaultGateways, ip)
				}
			}
		}
	}

	// 3. GetNetworkParams for IPv4 DNS servers
	var npLen uint32 = 4096
	npBuf := make([]byte, npLen)
	r1, _, _ := procGetNetworkParams.Call(
		uintptr(unsafe.Pointer(&npBuf[0])),
		uintptr(unsafe.Pointer(&npLen)),
	)
	if r1 == errBufferOverflow && npLen > 0 {
		npBuf = make([]byte, npLen)
		r1, _, _ = procGetNetworkParams.Call(
			uintptr(unsafe.Pointer(&npBuf[0])),
			uintptr(unsafe.Pointer(&npLen)),
		)
	}
	if r1 == 0 && len(npBuf) >= int(unsafe.Sizeof(winFixedInfo{})) {
		fi := (*winFixedInfo)(unsafe.Pointer(&npBuf[0]))
		for dns := &fi.DNSServerList; dns != nil; dns = dns.Next {
			ip := cStringBytes(dns.IPAddress[:])
			if ip != "" && ip != "0.0.0.0" && !seenDNS[ip] {
				seenDNS[ip] = true
				snap.DNSServers = append(snap.DNSServers, ip)
			}
		}
	}

	// 4. Populate active non-loopback adapters with friendly names + descriptions
	for _, iface := range upIfaces {
		desc := descByIndex[uint32(iface.Index)]
		snap.Adapters = append(snap.Adapters, AdapterItem{
			Name:        iface.Name,
			Description: desc,
			Status:      "Up",
		})
	}

	return snap
}
