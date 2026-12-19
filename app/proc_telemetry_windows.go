//go:build windows

package main

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unsafe"
)

var (
	procGetExtendedTcpTable        = modIphlpapi.NewProc("GetExtendedTcpTable")
	procGetExtendedUdpTable        = modIphlpapi.NewProc("GetExtendedUdpTable")
	procOpenProcess                = modKernel32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW = modKernel32.NewProc("QueryFullProcessImageNameW")

	modVersion                  = syscall.NewLazyDLL("version.dll")
	procGetFileVersionInfoSizeW = modVersion.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfoW     = modVersion.NewProc("GetFileVersionInfoW")
	procVerQueryValueW          = modVersion.NewProc("VerQueryValueW")
)

const (
	winAFInet                        uintptr = 2
	winAFInet6                       uintptr = 23
	tcpTableOwnerPIDConnections      uintptr = 4
	udpTableOwnerPID                 uintptr = 1
	mibTCPStateTimeWait              uint32  = 11
	mibTCPStateDeleteTCB             uint32  = 12
	processQueryLimitedInformation   uintptr = 0x1000
	maxCachedDisplayNames                    = 2048
)

type mibTCPRowOwnerPID struct {
	State      uint32
	LocalAddr  uint32
	LocalPort  uint32
	RemoteAddr uint32
	RemotePort uint32
	OwningPID  uint32
}

type mibTCP6RowOwnerPID struct {
	LocalAddr     [16]byte
	LocalScopeID  uint32
	LocalPort     uint32
	RemoteAddr    [16]byte
	RemoteScopeID uint32
	RemotePort    uint32
	State         uint32
	OwningPID     uint32
}

type mibUDPRowOwnerPID struct {
	LocalAddr uint32
	LocalPort uint32
	OwningPID uint32
}

type cachedPIDPath struct {
	exeNameLower string
	fullPath     string
}

type processMetaCache struct {
	mu          sync.Mutex
	pidPaths    map[uint32]cachedPIDPath
	displayByEx map[string]string // lower fullPath -> friendly display name
}

var globalProcMetaCache = &processMetaCache{
	pidPaths:    make(map[uint32]cachedPIDPath, 256),
	displayByEx: make(map[string]string, 256),
}

func (c *processMetaCache) getOrQueryPath(pid uint32, exeName string) string {
	lowExe := strings.ToLower(strings.TrimSpace(exeName))
	c.mu.Lock()
	if ent, ok := c.pidPaths[pid]; ok && ent.exeNameLower == lowExe {
		c.mu.Unlock()
		return ent.fullPath
	}
	c.mu.Unlock()

	fullPath := queryProcessImagePath(pid)

	c.mu.Lock()
	c.pidPaths[pid] = cachedPIDPath{
		exeNameLower: lowExe,
		fullPath:     fullPath,
	}
	c.mu.Unlock()
	return fullPath
}

func (c *processMetaCache) pruneDeadPIDs(alive map[uint32]bool) {
	c.mu.Lock()
	for pid := range c.pidPaths {
		if !alive[pid] {
			delete(c.pidPaths, pid)
		}
	}
	c.mu.Unlock()
}

func (c *processMetaCache) getOrQueryDisplayName(fullPath, fallbackExe string) string {
	norm := normalizeWinPath(fullPath)
	if norm == "" {
		return fallbackDisplayNameFromExe(fallbackExe)
	}
	c.mu.Lock()
	if name, ok := c.displayByEx[norm]; ok {
		c.mu.Unlock()
		if name != "" {
			return name
		}
		return fallbackDisplayNameFromExe(fallbackExe)
	}
	c.mu.Unlock()

	resolved := queryExeDisplayName(fullPath)

	c.mu.Lock()
	if len(c.displayByEx) >= maxCachedDisplayNames {
		c.displayByEx = make(map[string]string, 256)
	}
	c.displayByEx[norm] = resolved
	c.mu.Unlock()

	if resolved != "" {
		return resolved
	}
	return fallbackDisplayNameFromExe(fallbackExe)
}

// queryProcessImagePath resolves the full Win32 executable path for a PID using
// OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION) + QueryFullProcessImageNameW.
func queryProcessImagePath(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(h))

	var buf [1024]uint16
	size := uint32(len(buf))
	r0, _, _ := procQueryFullProcessImageNameW.Call(
		h,
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r0 == 0 || size == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:size])
}

// queryExeDisplayName extracts ProductName or FileDescription from the executable's PE
// version resource via version.dll (GetFileVersionInfoSizeW / GetFileVersionInfoW / VerQueryValueW).
func queryExeDisplayName(fullPath string) string {
	pathPtr, err := syscall.UTF16PtrFromString(fullPath)
	if err != nil {
		return ""
	}
	var handle uint32
	size, _, _ := procGetFileVersionInfoSizeW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(unsafe.Pointer(&handle)),
	)
	if size == 0 || size > 4*1024*1024 {
		return ""
	}

	verBuf := make([]byte, size)
	r0, _, _ := procGetFileVersionInfoW.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		0,
		size,
		uintptr(unsafe.Pointer(&verBuf[0])),
	)
	if r0 == 0 {
		return ""
	}

	// Collect candidate lang-codepage pairs starting with \VarFileInfo\Translation:
	// prioritize Simplified Chinese (0x0804), then the actual translation table entries in order,
	// then standard fallbacks (080404b0 / 080403a8 / 040904b0 / 040904e4 / 000004b0).
	var translations [][2]uint16
	if transSub, err := syscall.UTF16PtrFromString(`\VarFileInfo\Translation`); err == nil {
		var valPtr unsafe.Pointer
		var valLen uint32
		ok, _, _ := procVerQueryValueW.Call(
			uintptr(unsafe.Pointer(&verBuf[0])),
			uintptr(unsafe.Pointer(transSub)),
			uintptr(unsafe.Pointer(&valPtr)),
			uintptr(unsafe.Pointer(&valLen)),
		)
		if ok != 0 && valPtr != nil && valLen >= 4 {
			count := int(valLen) / 4
			if count > 16 {
				count = 16
			}
			pairs := unsafe.Slice((*uint16)(valPtr), count*2)
			translations = make([][2]uint16, 0, count)
			for i := 0; i < count; i++ {
				translations = append(translations, [2]uint16{pairs[i*2], pairs[i*2+1]})
			}
		}
	}
	langCPs := buildVersionLangOrder(translations)

	queryField := func(langCP, field string) string {
		sub, err := syscall.UTF16PtrFromString(`\StringFileInfo\` + langCP + `\` + field)
		if err != nil {
			return ""
		}
		var valPtr unsafe.Pointer
		var valLen uint32
		ok, _, _ := procVerQueryValueW.Call(
			uintptr(unsafe.Pointer(&verBuf[0])),
			uintptr(unsafe.Pointer(sub)),
			uintptr(unsafe.Pointer(&valPtr)),
			uintptr(unsafe.Pointer(&valLen)),
		)
		if ok == 0 || valPtr == nil || valLen == 0 {
			return ""
		}
		str := strings.TrimSpace(syscall.UTF16ToString(unsafe.Slice((*uint16)(valPtr), int(valLen))))
		if isUselessVersionString(str) {
			return ""
		}
		return str
	}

	var best string
	for _, langCP := range langCPs {
		fd := queryField(langCP, "FileDescription")
		pn := queryField(langCP, "ProductName")
		if picked := pickPEVersionDisplayName(fd, pn); picked != "" {
			best = picked
			break
		}
	}
	runtime.KeepAlive(verBuf)
	return best
}

// buildVersionLangOrder orders candidate StringFileInfo lang-codepage keys:
// 1. Simplified Chinese (langID == 0x0804) entries from \VarFileInfo\Translation
// 2. Remaining entries from \VarFileInfo\Translation in their original order
// 3. Common fallbacks (zh-CN Unicode/GBK, en-US Unicode/CP1252, Neutral Unicode)
func buildVersionLangOrder(translations [][2]uint16) []string {
	out := make([]string, 0, len(translations)+5)
	seen := make(map[string]bool, len(translations)+5)
	add := func(code string) {
		code = strings.ToLower(code)
		if !seen[code] {
			seen[code] = true
			out = append(out, code)
		}
	}

	// Pass 1: Simplified Chinese (0x0804) entries from actual PE translation table
	for _, pair := range translations {
		if pair[0] == 0x0804 {
			add(fmt.Sprintf("%04x%04x", pair[0], pair[1]))
		}
	}
	// Pass 2: Remaining actual PE translation table entries (first entry prioritized)
	for _, pair := range translations {
		add(fmt.Sprintf("%04x%04x", pair[0], pair[1]))
	}
	// Pass 3: Fallbacks when translation table is absent or incomplete
	add("080404b0")
	add("080403a8")
	add("040904b0")
	add("040904e4")
	add("000004b0")
	return out
}

// pickPEVersionDisplayName selects the best user-facing display name from FileDescription
// and ProductName within the same language block. Native Chinese (Han) names take precedence
// when only one field is localized; otherwise FileDescription is preferred (matching Windows Task Manager).
func pickPEVersionDisplayName(fileDesc, prodName string) string {
	fd := strings.TrimSpace(fileDesc)
	pn := strings.TrimSpace(prodName)
	if fd == "" {
		return pn
	}
	if pn == "" {
		return fd
	}
	fdCJK := containsHan(fd)
	pnCJK := containsHan(pn)
	if fdCJK && !pnCJK {
		return fd
	}
	if pnCJK && !fdCJK {
		return pn
	}
	return fd
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func isUselessVersionString(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len([]rune(s)) <= 1 {
		return true
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "todo:") || strings.Contains(low, "<product name>") || strings.Contains(low, "<file description>") {
		return true
	}
	return false
}

func decodeNetOrderPort(raw uint32) uint16 {
	return (uint16(byte(raw)) << 8) | uint16(byte(raw>>8))
}

func ipv4Uint32ToString(raw uint32) (string, bool) {
	b0 := byte(raw)
	b1 := byte(raw >> 8)
	b2 := byte(raw >> 16)
	b3 := byte(raw >> 24)
	if b0 == 127 {
		return "", true // loopback
	}
	if b0 == 0 && b1 == 0 && b2 == 0 && b3 == 0 {
		return "0.0.0.0", false
	}
	return fmt.Sprintf("%d.%d.%d.%d", b0, b1, b2, b3), false
}

func isLocalNoiseUDPPort(port uint16) bool {
	if port < 1024 {
		return true
	}
	switch port {
	case 1900, 3702, 5353, 5355: // SSDP, WS-Discovery, mDNS, LLMNR
		return true
	default:
		return false
	}
}

// collectHostProcessSnapshot enumerates running Windows processes + active non-loopback
// TCP/UDP sockets, filters out Windows system noise, merges parent/child/same-install-dir
// processes into HostActiveApp groups, and attributes child sockets to their parent MainExe.
func collectHostProcessSnapshot() (HostProcessSnapshot, error) {
	selfPID := uint32(os.Getpid())
	systemRoot := defaultSystemRoot()

	procs, err := snapshotRunningProcesses()
	if err != nil {
		return HostProcessSnapshot{}, err
	}

	alivePIDs := make(map[uint32]bool, len(procs))
	pidToExe := make(map[uint32]string, len(procs))
	enriched := make([]EnrichedProcessInfo, 0, len(procs))

	for _, p := range procs {
		if p.PID == 0 {
			continue
		}
		exe := strings.TrimSpace(p.ExeName)
		if exe == "" {
			continue
		}
		alivePIDs[p.PID] = true
		pidToExe[p.PID] = exe

		info := EnrichedProcessInfo{
			PID:       p.PID,
			ParentPID: p.ParentPID,
			ExeName:   exe,
		}
		// Skip expensive path/version lookups for self or known Windows system process names
		if p.PID != selfPID && !IsSystemNoiseProcessName(exe) {
			fullPath := globalProcMetaCache.getOrQueryPath(p.PID, exe)
			info.ExePath = fullPath
			if !IsSystemNoiseProcess(exe, fullPath, systemRoot) {
				info.DisplayName = globalProcMetaCache.getOrQueryDisplayName(fullPath, exe)
			}
		}
		enriched = append(enriched, info)
	}
	globalProcMetaCache.pruneDeadPIDs(alivePIDs)

	rawSockets := make([]HostSocketEntry, 0, 128)
	seen := make(map[string]bool, 128)

	// 1. IPv4 Active TCP Connections
	if rows, err := readIPv4TCPConnections(); err == nil {
		for _, row := range rows {
			if row.OwningPID == 0 || row.OwningPID == selfPID || row.State == mibTCPStateTimeWait || row.State == mibTCPStateDeleteTCB {
				continue
			}
			localIP, localLoop := ipv4Uint32ToString(row.LocalAddr)
			remoteIP, remoteLoop := ipv4Uint32ToString(row.RemoteAddr)
			if localLoop || remoteLoop || remoteIP == "0.0.0.0" {
				continue
			}
			srcPort := decodeNetOrderPort(row.LocalPort)
			dstPort := decodeNetOrderPort(row.RemotePort)
			if srcPort == 0 {
				continue
			}
			exe := pidToExe[row.OwningPID]
			if exe == "" {
				continue
			}
			key := fmt.Sprintf("tcp:%d", srcPort)
			if seen[key] {
				continue
			}
			seen[key] = true
			rawSockets = append(rawSockets, HostSocketEntry{
				Proto:       "tcp",
				SrcIP:       localIP,
				SrcPort:     srcPort,
				DstIP:       remoteIP,
				DstPort:     dstPort,
				PID:         row.OwningPID,
				ProcessName: exe,
			})
		}
	}

	// 2. IPv6 / Dual-Stack Active TCP Connections
	if rows6, err := readIPv6TCPConnections(); err == nil {
		for _, row := range rows6 {
			if row.OwningPID == 0 || row.OwningPID == selfPID || row.State == mibTCPStateTimeWait || row.State == mibTCPStateDeleteTCB {
				continue
			}
			lIP := net.IP(row.LocalAddr[:])
			rIP := net.IP(row.RemoteAddr[:])
			if lIP.IsLoopback() || rIP.IsLoopback() || rIP.IsUnspecified() || rIP.IsLinkLocalUnicast() {
				continue
			}
			srcPort := decodeNetOrderPort(row.LocalPort)
			dstPort := decodeNetOrderPort(row.RemotePort)
			if srcPort == 0 {
				continue
			}
			exe := pidToExe[row.OwningPID]
			if exe == "" {
				continue
			}
			key := fmt.Sprintf("tcp:%d", srcPort)
			if seen[key] {
				continue
			}
			seen[key] = true
			rawSockets = append(rawSockets, HostSocketEntry{
				Proto:       "tcp",
				SrcIP:       lIP.String(),
				SrcPort:     srcPort,
				DstIP:       rIP.String(),
				DstPort:     dstPort,
				PID:         row.OwningPID,
				ProcessName: exe,
			})
		}
	}

	// 3. IPv4 Active Ephemeral UDP Sockets (QUIC / HTTP3 / WebRTC / Gaming)
	if udpRows, err := readIPv4UDPSockets(); err == nil {
		for _, row := range udpRows {
			if row.OwningPID == 0 || row.OwningPID == selfPID {
				continue
			}
			localIP, localLoop := ipv4Uint32ToString(row.LocalAddr)
			if localLoop {
				continue
			}
			srcPort := decodeNetOrderPort(row.LocalPort)
			if isLocalNoiseUDPPort(srcPort) {
				continue
			}
			exe := pidToExe[row.OwningPID]
			if exe == "" {
				continue
			}
			key := fmt.Sprintf("udp:%d", srcPort)
			if seen[key] {
				continue
			}
			seen[key] = true
			rawSockets = append(rawSockets, HostSocketEntry{
				Proto:       "udp",
				SrcIP:       localIP,
				SrcPort:     srcPort,
				PID:         row.OwningPID,
				ProcessName: exe,
			})
		}
	}

	sockets, activeApps := GroupActiveAppsAndAttributeSockets(enriched, rawSockets, selfPID, systemRoot)
	return HostProcessSnapshot{
		Sockets:    sockets,
		ActiveApps: activeApps,
	}, nil
}

// collectOutboundProcessSockets enumerates active non-loopback TCP & UDP sockets mapped to
// attributed main-app ProcessName (system noise filtered out, child sockets attributed to parent app).
func collectOutboundProcessSockets() ([]HostSocketEntry, error) {
	snap, err := collectHostProcessSnapshot()
	if err != nil {
		return nil, err
	}
	return snap.Sockets, nil
}

func readIPv4TCPConnections() ([]mibTCPRowOwnerPID, error) {
	var size uint32 = 32 * 1024
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		r0, _, _ := procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			winAFInet,
			tcpTableOwnerPIDConnections,
			0,
		)
		if r0 == errBufferOverflow && size > 0 {
			size += 8192
			continue
		}
		if r0 != 0 {
			return nil, fmt.Errorf("GetExtendedTcpTable(AF_INET) failed: %d", r0)
		}
		if len(buf) < 4 {
			return nil, nil
		}
		count := *(*uint32)(unsafe.Pointer(&buf[0]))
		rowSize := int(unsafe.Sizeof(mibTCPRowOwnerPID{}))
		maxCount := (len(buf) - 4) / rowSize
		if int(count) > maxCount {
			count = uint32(maxCount)
		}
		if count == 0 {
			return nil, nil
		}
		rows := unsafe.Slice((*mibTCPRowOwnerPID)(unsafe.Pointer(&buf[4])), int(count))
		out := make([]mibTCPRowOwnerPID, len(rows))
		copy(out, rows)
		return out, nil
	}
	return nil, fmt.Errorf("GetExtendedTcpTable(AF_INET) buffer overflow")
}

func readIPv6TCPConnections() ([]mibTCP6RowOwnerPID, error) {
	var size uint32 = 32 * 1024
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		r0, _, _ := procGetExtendedTcpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			winAFInet6,
			tcpTableOwnerPIDConnections,
			0,
		)
		if r0 == errBufferOverflow && size > 0 {
			size += 8192
			continue
		}
		if r0 != 0 {
			return nil, fmt.Errorf("GetExtendedTcpTable(AF_INET6) failed: %d", r0)
		}
		if len(buf) < 4 {
			return nil, nil
		}
		count := *(*uint32)(unsafe.Pointer(&buf[0]))
		rowSize := int(unsafe.Sizeof(mibTCP6RowOwnerPID{}))
		maxCount := (len(buf) - 4) / rowSize
		if int(count) > maxCount {
			count = uint32(maxCount)
		}
		if count == 0 {
			return nil, nil
		}
		rows := unsafe.Slice((*mibTCP6RowOwnerPID)(unsafe.Pointer(&buf[4])), int(count))
		out := make([]mibTCP6RowOwnerPID, len(rows))
		copy(out, rows)
		return out, nil
	}
	return nil, fmt.Errorf("GetExtendedTcpTable(AF_INET6) buffer overflow")
}

func readIPv4UDPSockets() ([]mibUDPRowOwnerPID, error) {
	var size uint32 = 16 * 1024
	for attempt := 0; attempt < 3; attempt++ {
		buf := make([]byte, size)
		r0, _, _ := procGetExtendedUdpTable.Call(
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&size)),
			0,
			winAFInet,
			udpTableOwnerPID,
			0,
		)
		if r0 == errBufferOverflow && size > 0 {
			size += 8192
			continue
		}
		if r0 != 0 {
			return nil, fmt.Errorf("GetExtendedUdpTable(AF_INET) failed: %d", r0)
		}
		if len(buf) < 4 {
			return nil, nil
		}
		count := *(*uint32)(unsafe.Pointer(&buf[0]))
		rowSize := int(unsafe.Sizeof(mibUDPRowOwnerPID{}))
		maxCount := (len(buf) - 4) / rowSize
		if int(count) > maxCount {
			count = uint32(maxCount)
		}
		if count == 0 {
			return nil, nil
		}
		rows := unsafe.Slice((*mibUDPRowOwnerPID)(unsafe.Pointer(&buf[4])), int(count))
		out := make([]mibUDPRowOwnerPID, len(rows))
		copy(out, rows)
		return out, nil
	}
	return nil, fmt.Errorf("GetExtendedUdpTable(AF_INET) buffer overflow")
}
