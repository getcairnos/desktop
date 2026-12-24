//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	modIphlpapi          = syscall.NewLazyDLL("iphlpapi.dll")
	procGetAdaptersInfo  = modIphlpapi.NewProc("GetAdaptersInfo")
	procGetNetworkParams = modIphlpapi.NewProc("GetNetworkParams")
	procGetIpNetTable    = modIphlpapi.NewProc("GetIpNetTable")
	procGetIpForwardTable = modIphlpapi.NewProc("GetIpForwardTable")
	procSendARP          = modIphlpapi.NewProc("SendARP")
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

	// 4. Query Windows IPv4/IPv6 routing table (zero subprocess) to classify each adapter's route scope
	hijackByIfIndex, routeTableOK := queryPublicDefaultRouteInterfacesFn()

	// 5. Populate active non-loopback adapters with friendly names, descriptions, and route scope
	for _, iface := range upIfaces {
		ifIdx := uint32(iface.Index)
		desc := descByIndex[ifIdx]
		hijacks, scope := classifyAdapterRouteScope(ifIdx, hijackByIfIndex, routeTableOK)
		snap.Adapters = append(snap.Adapters, AdapterItem{
			Name:               iface.Name,
			Description:        desc,
			Status:             "Up",
			InterfaceIndex:     ifIdx,
			HijacksPublicRoute: hijacks,
			RouteScope:         scope,
		})
	}

	return snap
}

type winAdapterIPv4Detail struct {
	Name        string
	Description string
	Index       uint32
	Gateways    []string
	IPv4CIDRs   []string
}

// collectWindowsAdapterIPv4Details returns per-interface IPv4 addresses, gateways, and descriptions
// for all active non-loopback, non-VPN physical interfaces (zero subprocesses).
func collectWindowsAdapterIPv4Details() []winAdapterIPv4Detail {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	upByIdx := make(map[uint32]net.Interface)
	order := make([]uint32, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		idx := uint32(iface.Index)
		upByIdx[idx] = iface
		order = append(order, idx)
	}

	descByIdx := make(map[uint32]string)
	gwByIdx := make(map[uint32][]string)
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
			desc := cStringBytes(cur.Description[:])
			if desc != "" {
				descByIdx[cur.Index] = desc
			}
			if _, ok := upByIdx[cur.Index]; !ok {
				continue
			}
			seenGW := make(map[string]bool)
			for gw := &cur.GatewayList; gw != nil; gw = gw.Next {
				ip := cStringBytes(gw.IPAddress[:])
				if ip != "" && ip != "0.0.0.0" && !seenGW[ip] {
					seenGW[ip] = true
					gwByIdx[cur.Index] = append(gwByIdx[cur.Index], ip)
				}
			}
		}
	}

	var out []winAdapterIPv4Detail
	for _, idx := range order {
		iface := upByIdx[idx]
		desc := descByIdx[idx]
		lowName := strings.ToLower(strings.TrimSpace(iface.Name))
		if strings.Contains(lowName, "cairn") || strings.EqualFold(lowName, easyTierTunDevName) {
			continue
		}
		if vpn := DetectVpnAdapters([]AdapterItem{{Name: iface.Name, Description: desc, Status: "Up"}}); len(vpn.VpnTunAdapters) > 0 {
			continue
		}
		var cidrs []string
		if addrs, err := iface.Addrs(); err == nil {
			for _, addr := range addrs {
				ipNet, ok := addr.(*net.IPNet)
				if !ok || ipNet == nil || ipNet.IP.To4() == nil {
					continue
				}
				if ipNet.IP.IsLinkLocalUnicast() {
					continue
				}
				cidrs = append(cidrs, ipNet.String())
			}
		}
		out = append(out, winAdapterIPv4Detail{
			Name:        iface.Name,
			Description: desc,
			Index:       idx,
			Gateways:    gwByIdx[idx],
			IPv4CIDRs:   cidrs,
		})
	}
	return out
}

type mibIPNetRow struct {
	Index       uint32
	PhysAddrLen uint32
	PhysAddr    [8]byte
	Addr        uint32
	Type        uint32
}

const (
	mibIPNetTypeInvalid uint32 = 2
	mibIPNetTypeDynamic uint32 = 3
	mibIPNetTypeStatic  uint32 = 4
)

func formatMACBytes(b []byte) string {
	if len(b) < 6 {
		return ""
	}
	allZero := true
	for _, v := range b[:6] {
		if v != 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return ""
	}
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5])
}

// NormalizeMAC canonicalizes a MAC address string to lowercase colon-separated hex (aa:bb:cc:dd:ee:ff).
func NormalizeMAC(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.ReplaceAll(s, "-", ":")
	if s == "" {
		return ""
	}
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) < 6 {
		return ""
	}
	return formatMACBytes(hw)
}

// findDirectSubnetInterfaceIndices returns active non-loopback interface indices whose IPv4 subnet contains ip.
func findDirectSubnetInterfaceIndices(ip net.IP) map[uint32]bool {
	res := map[uint32]bool{}
	v4 := ip.To4()
	if v4 == nil {
		return res
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return res
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok || ipNet == nil || ipNet.IP.To4() == nil {
				continue
			}
			if ipNet.Contains(v4) {
				res[uint32(iface.Index)] = true
				break
			}
		}
	}
	return res
}

// LookupARPMACForIP queries the local Windows IPv4 ARP table via iphlpapi!GetIpNetTable
// and returns the normalized MAC address (aa:bb:cc:dd:ee:ff) for the target IPv4 address.
// In dual-NIC environments (e.g. Wi-Fi primary router + wired new router), it strictly prefers
// ARP entries belonging to the active interface directly connected to ipStr's subnet.
// Performs zero network requests and spawns zero subprocesses.
func LookupARPMACForIP(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
	if ip == nil {
		return ""
	}
	targetAddr := uint32(ip[0]) | uint32(ip[1])<<8 | uint32(ip[2])<<16 | uint32(ip[3])<<24
	preferredIfIndices := findDirectSubnetInterfaceIndices(ip)

	var bufLen uint32 = 16 * 1024
	buf := make([]byte, bufLen)
	r0, _, _ := procGetIpNetTable.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
		0,
	)
	const errInsufficientBuffer = 122
	if (r0 == errInsufficientBuffer || r0 == errBufferOverflow) && bufLen > 0 && bufLen <= 4*1024*1024 {
		buf = make([]byte, bufLen)
		r0, _, _ = procGetIpNetTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&bufLen)),
			0,
		)
	}
	if r0 != 0 || len(buf) < 4 {
		return ""
	}
	numEntries := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := unsafe.Sizeof(mibIPNetRow{})
	offset := uintptr(4)
	fallbackMAC := ""
	for i := uint32(0); i < numEntries; i++ {
		if int(offset+rowSize) > len(buf) {
			break
		}
		row := (*mibIPNetRow)(unsafe.Pointer(&buf[offset]))
		offset += rowSize
		if row.Addr != targetAddr {
			continue
		}
		if row.Type != mibIPNetTypeDynamic && row.Type != mibIPNetTypeStatic {
			continue
		}
		if row.PhysAddrLen >= 6 {
			if mac := formatMACBytes(row.PhysAddr[:6]); mac != "" {
				if preferredIfIndices[row.Index] {
					return mac
				}
				if fallbackMAC == "" {
					fallbackMAC = mac
				}
			}
		}
	}
	return fallbackMAC
}

type mibIPForwardRow struct {
	ForwardDest      uint32
	ForwardMask      uint32
	ForwardPolicy    uint32
	ForwardNextHop   uint32
	ForwardIfIndex   uint32
	ForwardType      uint32
	ForwardProto     uint32
	ForwardAge       uint32
	ForwardNextHopAS uint32
	ForwardMetric1   uint32
	ForwardMetric2   uint32
	ForwardMetric3   uint32
	ForwardMetric4   uint32
	ForwardMetric5   uint32
}

// LookupPrimaryDefaultGatewayIP queries Windows IPv4 routing table via iphlpapi!GetIpForwardTable
// and returns the next-hop IPv4 address of the lowest-metric 0.0.0.0/0 default route.
// Used by AI Vault preflight to gently warn on dual-NIC setups where default egress points to a different router.
func LookupPrimaryDefaultGatewayIP() string {
	var bufLen uint32 = 16 * 1024
	buf := make([]byte, bufLen)
	r0, _, _ := procGetIpForwardTable.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufLen)),
		0,
	)
	const errInsufficientBuffer = 122
	if (r0 == errInsufficientBuffer || r0 == errBufferOverflow) && bufLen > 0 && bufLen <= 4*1024*1024 {
		buf = make([]byte, bufLen)
		r0, _, _ = procGetIpForwardTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&bufLen)),
			0,
		)
	}
	if r0 != 0 || len(buf) < 4 {
		return ""
	}
	numEntries := *(*uint32)(unsafe.Pointer(&buf[0]))
	rowSize := unsafe.Sizeof(mibIPForwardRow{})
	offset := uintptr(4)
	bestMetric := ^uint32(0)
	bestGW := ""
	for i := uint32(0); i < numEntries; i++ {
		if int(offset+rowSize) > len(buf) {
			break
		}
		row := (*mibIPForwardRow)(unsafe.Pointer(&buf[offset]))
		offset += rowSize
		if row.ForwardDest != 0 || row.ForwardMask != 0 {
			continue
		}
		if row.ForwardNextHop == 0 {
			continue
		}
		gw := net.IPv4(
			byte(row.ForwardNextHop),
			byte(row.ForwardNextHop>>8),
			byte(row.ForwardNextHop>>16),
			byte(row.ForwardNextHop>>24),
		).String()
		if gw == "0.0.0.0" {
			continue
		}
		if row.ForwardMetric1 < bestMetric {
			bestMetric = row.ForwardMetric1
			bestGW = gw
		}
	}
	return bestGW
}

// WarmARPMACForIP sends a single lightweight native Windows ARP resolution via iphlpapi!SendARP
// (bounded to 300ms, zero subprocesses) to warm a cold ARP cache entry before three-factor LAN
// fingerprint verification. Returns the normalized MAC address on success, or "" on failure/timeout.
func WarmARPMACForIP(ctx context.Context, ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr)).To4()
	if ip == nil {
		return ""
	}
	destIP := uint32(ip[0]) | uint32(ip[1])<<8 | uint32(ip[2])<<16 | uint32(ip[3])<<24
	if ctx == nil {
		ctx = context.Background()
	}

	resCh := make(chan string, 1)
	go func() {
		var macBuf [8]byte
		macLen := uint32(6)
		r0, _, _ := procSendARP.Call(
			uintptr(destIP),
			0,
			uintptr(unsafe.Pointer(&macBuf[0])),
			uintptr(unsafe.Pointer(&macLen)),
		)
		if r0 == 0 && macLen >= 6 {
			resCh <- formatMACBytes(macBuf[:6])
			return
		}
		resCh <- ""
	}()

	timer := time.NewTimer(300 * time.Millisecond)
	defer timer.Stop()
	select {
	case mac := <-resCh:
		return mac
	case <-ctx.Done():
		return ""
	case <-timer.C:
		return ""
	}
}

// isGlobalPublicIPv6 returns true if ip is a public global unicast IPv6 address in 2000::/3
// (non-loopback, non-link-local, non-ULA).
func isGlobalPublicIPv6(ip net.IP) bool {
	if ip == nil || ip.To4() != nil {
		return false
	}
	ip16 := ip.To16()
	if len(ip16) != net.IPv6len {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// Exclude RFC 4193 Unique Local Addresses (fc00::/7) which are local-only.
	if ip.IsPrivate() {
		return false
	}
	// Strictly match global unicast 2000::/3 (top 3 bits == 001).
	return ip16[0]&0xe0 == 0x20 && ip.IsGlobalUnicast()
}

// DetectIPv6DirectLeak checks local active non-tunnel network interfaces for global unicast IPv6 addresses.
// Strictly zero public network requests (ADR-012 compliant).
func DetectIPv6DirectLeak(adapters []AdapterItem) (bool, []string) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false, nil
	}
	vpnCheck := DetectVpnAdapters(adapters)
	vpnNames := make(map[string]struct{}, len(vpnCheck.VpnTunAdapters)+1)
	for _, a := range vpnCheck.VpnTunAdapters {
		vpnNames[strings.ToLower(strings.TrimSpace(a.Name))] = struct{}{}
	}
	vpnNames[strings.ToLower(easyTierTunDevName)] = struct{}{}

	var leaked []string
	seen := make(map[string]struct{})
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lowName := strings.ToLower(strings.TrimSpace(iface.Name))
		if _, isVPN := vpnNames[lowName]; isVPN || strings.Contains(lowName, "cairn") {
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
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if isGlobalPublicIPv6(ip) {
				s := ip.String()
				if _, ok := seen[s]; !ok {
					seen[s] = struct{}{}
					leaked = append(leaked, s)
				}
			}
		}
	}
	return len(leaked) > 0, leaked
}

// ReadWindowsOSVersion returns a human-readable Windows version string from the registry.
func ReadWindowsOSVersion() string {
	const subkey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	product, _, _ := regReadString(hkeyLocalMachine, subkey, "ProductName")
	displayVer, _, _ := regReadString(hkeyLocalMachine, subkey, "DisplayVersion")
	buildStr, _, _ := regReadString(hkeyLocalMachine, subkey, "CurrentBuildNumber")
	product = strings.TrimSpace(product)
	displayVer = strings.TrimSpace(displayVer)
	buildStr = strings.TrimSpace(buildStr)
	if buildNum, err := strconv.Atoi(buildStr); err == nil && buildNum >= 22000 {
		product = strings.Replace(product, "Windows 10", "Windows 11", 1)
	}
	parts := make([]string, 0, 3)
	if product != "" {
		parts = append(parts, product)
	}
	if displayVer != "" {
		parts = append(parts, displayVer)
	}
	if buildStr != "" {
		parts = append(parts, "Build "+buildStr)
	}
	if len(parts) == 0 {
		return "Windows"
	}
	return strings.Join(parts, " ")
}
