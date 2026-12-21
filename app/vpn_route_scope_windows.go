//go:build windows

package main

import (
	"encoding/binary"
	"syscall"
	"unsafe"
)

var (
	procGetIpForwardTable2 = modIphlpapi.NewProc("GetIpForwardTable2")
	procFreeMibTable       = modIphlpapi.NewProc("FreeMibTable")
)

const (
	afUnspec = 0
	afInet   = 2
	afInet6  = 23

	routeMetricUnreachable = 0xFFFFFFFF
)

// mibIPForwardRow2 mirrors Windows MIB_IPFORWARD_ROW2 (netioapi.h) on 64-bit/32-bit Windows.
// Exact size is 104 bytes:
//   - InterfaceLuid (8) + InterfaceIndex (4) = 12
//   - DestinationPrefix: SOCKADDR_INET (28) + PrefixLength (1) + pad (3) = 32 -> offset 12..44
//   - NextHop: SOCKADDR_INET (28) -> offset 44..72
//   - SitePrefixLength (1) + pad (3) = 4 -> offset 72..76
//   - ValidLifetime (4) + PreferredLifetime (4) + Metric (4) + Protocol (4) = 16 -> offset 76..92
//   - Loopback (1) + AutoconfigureAddress (1) + Publish (1) + Immortal (1) = 4 -> offset 92..96
//   - Age (4) + Origin (4) = 8 -> offset 96..104
type mibIPForwardRow2 struct {
	InterfaceLuid        uint64
	InterfaceIndex       uint32
	DestinationPrefix    [28]byte
	DestinationPrefixLen uint8
	_                    [3]byte
	NextHop              [28]byte
	SitePrefixLength     uint8
	_                    [3]byte
	ValidLifetime        uint32
	PreferredLifetime    uint32
	Metric               uint32
	Protocol             int32
	Loopback             uint8
	AutoconfigureAddress uint8
	Publish              uint8
	Immortal             uint8
	Age                  uint32
	Origin               int32
}

type mibIPForwardTable2 struct {
	NumEntries uint32
	_          uint32
	Table      [1]mibIPForwardRow2
}

func isRowPublicDefaultRoute(row *mibIPForwardRow2) bool {
	if row == nil || row.InterfaceIndex == 0 {
		return false
	}
	// Exclude loopback, expired/invalid, or unreachable routes.
	if row.Loopback != 0 || row.ValidLifetime == 0 || row.Metric == routeMetricUnreachable {
		return false
	}
	family := binary.LittleEndian.Uint16(row.DestinationPrefix[0:2])
	switch family {
	case afInet:
		var ip4 [4]byte
		copy(ip4[:], row.DestinationPrefix[4:8])
		return isPublicDefaultIPv4Route(ip4, row.DestinationPrefixLen)
	case afInet6:
		var ip6 [16]byte
		copy(ip6[:], row.DestinationPrefix[8:24])
		return isPublicDefaultIPv6Route(ip6, row.DestinationPrefixLen)
	default:
		return false
	}
}

// queryPublicDefaultRouteInterfaces reads the live Windows IPv4 + IPv6 routing table via
// iphlpapi.dll!GetIpForwardTable2 (zero subprocess overhead) and returns the set of
// InterfaceIndex values that own an active public default route.
func queryPublicDefaultRouteInterfaces() (map[uint32]bool, bool) {
	if err := procGetIpForwardTable2.Find(); err != nil {
		return nil, false
	}
	if err := procFreeMibTable.Find(); err != nil {
		return nil, false
	}

	var tablePtr *mibIPForwardTable2
	r0, _, _ := procGetIpForwardTable2.Call(
		uintptr(afUnspec),
		uintptr(unsafe.Pointer(&tablePtr)),
	)
	if r0 != 0 || tablePtr == nil {
		return nil, false
	}
	defer procFreeMibTable.Call(uintptr(unsafe.Pointer(tablePtr)))

	numEntries := int(tablePtr.NumEntries)
	if numEntries < 0 || numEntries > 1<<20 {
		return nil, false
	}
	hijackByIfIndex := make(map[uint32]bool)
	if numEntries == 0 {
		return hijackByIfIndex, true
	}

	rows := unsafe.Slice(&tablePtr.Table[0], numEntries)
	for i := range rows {
		if isRowPublicDefaultRoute(&rows[i]) {
			hijackByIfIndex[rows[i].InterfaceIndex] = true
		}
	}
	return hijackByIfIndex, true
}

// Ensure syscall import is used for clarity if needed in future expansions.
var _ = syscall.Errno(0)
