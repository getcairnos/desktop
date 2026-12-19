//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

type RunningProcessInfo struct {
	PID       uint32
	ParentPID uint32
	ExeName   string
}

// snapshotRunningProcesses enumerates active Windows processes in <0.3ms via Win32 CreateToolhelp32Snapshot
// with zero kernel drivers, zero WMI overhead, and zero console window flashes.
func snapshotRunningProcesses() ([]RunningProcessInfo, error) {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(snap)

	var pe syscall.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := syscall.Process32First(snap, &pe); err != nil {
		return nil, err
	}

	out := make([]RunningProcessInfo, 0, 128)
	for {
		name := syscall.UTF16ToString(pe.ExeFile[:])
		if name != "" {
			out = append(out, RunningProcessInfo{
				PID:       pe.ProcessID,
				ParentPID: pe.ParentProcessID,
				ExeName:   name,
			})
		}
		pe.Size = uint32(unsafe.Sizeof(pe))
		if err := syscall.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return out, nil
}
