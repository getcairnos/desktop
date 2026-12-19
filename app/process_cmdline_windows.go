//go:build windows

package main

import (
	"strings"
	"syscall"
	"unsafe"
)

var (
	modNtdll                     = syscall.NewLazyDLL("ntdll.dll")
	procNtQueryInformationProcess = modNtdll.NewProc("NtQueryInformationProcess")
	procReadProcessMemory        = modKernel32.NewProc("ReadProcessMemory")
)

const (
	processQueryInformation uintptr = 0x0400
	processVMRead           uintptr = 0x0010
	maxCmdLineBytes                 = 16 * 1024
)

type processBasicInformation struct {
	ExitStatus                   uintptr
	PebBaseAddress               uintptr
	AffinityMask                 uintptr
	BasePriority                 uintptr
	UniqueProcessID              uintptr
	InheritedFromUniqueProcessID uintptr
}

type unicodeString struct {
	Length        uint16
	MaximumLength uint16
	_             uint32
	Buffer        uintptr
}

// readProcessCommandLineInMemory reads a same-user process's command line directly from its PEB
// via Win32 NtQueryInformationProcess + ReadProcessMemory (zero subprocess, zero WMI).
// SECURITY/PRIVACY: The returned string MUST ONLY be matched in memory and immediately discarded.
// NEVER persist it to disk, NEVER log it, and NEVER transmit it over the network.
func readProcessCommandLineInMemory(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, _, _ := procOpenProcess.Call(processQueryInformation|processVMRead, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(h))

	var pbi processBasicInformation
	var retLen uint32
	r0, _, _ := procNtQueryInformationProcess.Call(
		h,
		0, // ProcessBasicInformation
		uintptr(unsafe.Pointer(&pbi)),
		uintptr(unsafe.Sizeof(pbi)),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r0 != 0 || pbi.PebBaseAddress == 0 {
		return ""
	}

	// On 64-bit Windows, PEB.ProcessParameters is at offset 0x20.
	const pebProcessParamsOffset uintptr = 0x20
	var procParamsPtr uintptr
	var bytesRead uintptr
	ok, _, _ := procReadProcessMemory.Call(
		h,
		pbi.PebBaseAddress+pebProcessParamsOffset,
		uintptr(unsafe.Pointer(&procParamsPtr)),
		unsafe.Sizeof(procParamsPtr),
		uintptr(unsafe.Pointer(&bytesRead)),
	)
	if ok == 0 || procParamsPtr == 0 {
		return ""
	}

	// On 64-bit Windows, RTL_USER_PROCESS_PARAMETERS.CommandLine (UNICODE_STRING) is at offset 0x70.
	const rtlCommandLineOffset uintptr = 0x70
	var cmdUS unicodeString
	ok, _, _ = procReadProcessMemory.Call(
		h,
		procParamsPtr+rtlCommandLineOffset,
		uintptr(unsafe.Pointer(&cmdUS)),
		unsafe.Sizeof(cmdUS),
		uintptr(unsafe.Pointer(&bytesRead)),
	)
	if ok == 0 || cmdUS.Length == 0 || cmdUS.Buffer == 0 {
		return ""
	}

	readBytes := int(cmdUS.Length)
	if readBytes > maxCmdLineBytes {
		readBytes = maxCmdLineBytes
	}
	u16Buf := make([]uint16, readBytes/2+1)
	ok, _, _ = procReadProcessMemory.Call(
		h,
		cmdUS.Buffer,
		uintptr(unsafe.Pointer(&u16Buf[0])),
		uintptr(readBytes),
		uintptr(unsafe.Pointer(&bytesRead)),
	)
	if ok == 0 || bytesRead == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(u16Buf[:bytesRead/2]))
}
