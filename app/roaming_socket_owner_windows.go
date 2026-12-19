//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
)

// snapshotPlatformSocketOwners queries Windows GetExtendedTcpTable / GetExtendedUdpTable
// and enriches each socket with PID, ExeName, ExePath, and in-memory matched AI AppID.
// Command lines are matched strictly in memory and NEVER stored or exported.
func snapshotPlatformSocketOwners(engine *RoamingAIGuardEngine) map[socketOwnerKey]SocketOwnerInfo {
	out := make(map[socketOwnerKey]SocketOwnerInfo, 128)
	selfPID := uint32(os.Getpid())

	procs, err := snapshotRunningProcesses()
	if err != nil {
		return out
	}
	pidToExe := make(map[uint32]string, len(procs))
	for _, p := range procs {
		if p.PID != 0 && strings.TrimSpace(p.ExeName) != "" {
			pidToExe[p.PID] = strings.TrimSpace(p.ExeName)
		}
	}

	// Cache per-PID resolution within this snapshot pass.
	pidInfo := make(map[uint32]SocketOwnerInfo, 64)
	resolvePID := func(pid uint32) (SocketOwnerInfo, bool) {
		if pid == 0 || pid == selfPID {
			return SocketOwnerInfo{}, false
		}
		if cached, ok := pidInfo[pid]; ok {
			return cached, cached.ExeName != ""
		}
		exe := pidToExe[pid]
		fullPath := globalProcMetaCache.getOrQueryPath(pid, exe)
		if exe == "" && fullPath != "" {
			exe = filepath.Base(fullPath)
		}
		info := SocketOwnerInfo{
			PID:     pid,
			ExeName: exe,
			ExePath: fullPath,
		}
		if engine != nil && exe != "" {
			var cmdline string
			if isScriptRuntimeExe(exe) {
				// Read cmdline strictly in memory for CLI tool matching (e.g. node/python running claude-code/codex/aider).
				cmdline = readProcessCommandLineInMemory(pid)
			}
			appID, ecos, matched := engine.MatchProtectedProcess(exe, fullPath, cmdline)
			cmdline = "" // drop immediately
			if matched {
				info.AppID = appID
				info.EcosystemIDs = ecos
			}
		}
		pidInfo[pid] = info
		return info, info.ExeName != ""
	}

	// 1. IPv4 TCP connections
	if rows, err := readIPv4TCPConnections(); err == nil {
		for _, row := range rows {
			if row.OwningPID == 0 || row.OwningPID == selfPID {
				continue
			}
			localIP, isLoop := ipv4Uint32ToString(row.LocalAddr)
			if isLoop {
				continue
			}
			srcPort := decodeNetOrderPort(row.LocalPort)
			if srcPort == 0 {
				continue
			}
			if info, ok := resolvePID(row.OwningPID); ok {
				out[socketOwnerKey{proto: "tcp", srcIP: localIP, srcPort: srcPort}] = info
			}
		}
	}

	// 2. IPv4 UDP sockets
	if rows, err := readIPv4UDPSockets(); err == nil {
		for _, row := range rows {
			if row.OwningPID == 0 || row.OwningPID == selfPID {
				continue
			}
			localIP, isLoop := ipv4Uint32ToString(row.LocalAddr)
			if isLoop {
				continue
			}
			srcPort := decodeNetOrderPort(row.LocalPort)
			if srcPort == 0 {
				continue
			}
			if info, ok := resolvePID(row.OwningPID); ok {
				out[socketOwnerKey{proto: "udp", srcIP: localIP, srcPort: srcPort}] = info
			}
		}
	}

	return out
}

func isScriptRuntimeExe(exe string) bool {
	switch strings.ToLower(strings.TrimSpace(exe)) {
	case "node.exe", "python.exe", "python3.exe", "pythonw.exe", "deno.exe", "bun.exe", "cmd.exe", "powershell.exe", "pwsh.exe":
		return true
	default:
		return false
	}
}
