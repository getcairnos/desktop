//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	modAdvapi32          = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = modAdvapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW = modAdvapi32.NewProc("RegQueryValueExW")
	procRegEnumKeyExW    = modAdvapi32.NewProc("RegEnumKeyExW")
	procRegSetValueExW   = modAdvapi32.NewProc("RegSetValueExW")
	procRegDeleteValueW  = modAdvapi32.NewProc("RegDeleteValueW")
	procRegCloseKey      = modAdvapi32.NewProc("RegCloseKey")
)

const (
	hkeyCurrentUser  uintptr = 0x80000001
	hkeyLocalMachine uintptr = 0x80000002

	keyRead  uint32 = 0x20019
	keyWrite uint32 = 0x20006

	regSZ       uint32 = 1
	regExpandSZ uint32 = 2
	regBinary   uint32 = 3
	regDword    uint32 = 4
	regMultiSZ  uint32 = 7

	errFileNotFound syscall.Errno = 2
	errNoMoreItems  syscall.Errno = 259
)

func regOpenKey(root uintptr, subkey string, access uint32) (uintptr, error) {
	subPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return 0, err
	}
	var handle uintptr
	r0, _, _ := procRegOpenKeyExW.Call(
		root,
		uintptr(unsafe.Pointer(subPtr)),
		0,
		uintptr(access),
		uintptr(unsafe.Pointer(&handle)),
	)
	if r0 != 0 {
		return 0, syscall.Errno(r0)
	}
	return handle, nil
}

func regCloseKey(h uintptr) {
	if h != 0 {
		_, _, _ = procRegCloseKey.Call(h)
	}
}

func regReadString(root uintptr, subkey, valueName string) (string, bool, error) {
	h, err := regOpenKey(root, subkey, keyRead)
	if err != nil {
		if err == errFileNotFound {
			return "", false, nil
		}
		return "", false, err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return "", false, err
	}

	var valType uint32
	var bufSize uint32
	r0, _, _ := procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		0,
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		if syscall.Errno(r0) == errFileNotFound {
			return "", false, nil
		}
		return "", false, syscall.Errno(r0)
	}
	if bufSize == 0 {
		return "", true, nil
	}

	buf := make([]uint16, (bufSize+1)/2+1)
	r0, _, _ = procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		return "", false, syscall.Errno(r0)
	}
	if valType != regSZ && valType != regExpandSZ {
		return "", false, fmt.Errorf("unexpected registry value type %d", valType)
	}
	return syscall.UTF16ToString(buf), true, nil
}

func regReadBinary(root uintptr, subkey, valueName string) ([]byte, bool, error) {
	h, err := regOpenKey(root, subkey, keyRead)
	if err != nil {
		if err == errFileNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return nil, false, err
	}

	var valType uint32
	var bufSize uint32
	r0, _, _ := procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		0,
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		if syscall.Errno(r0) == errFileNotFound {
			return nil, false, nil
		}
		return nil, false, syscall.Errno(r0)
	}
	if bufSize == 0 {
		return []byte{}, true, nil
	}
	if bufSize > 1024*1024 {
		return nil, false, fmt.Errorf("registry binary value too large: %d", bufSize)
	}

	buf := make([]byte, bufSize)
	r0, _, _ = procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		return nil, false, syscall.Errno(r0)
	}
	if valType != regBinary {
		return nil, false, fmt.Errorf("unexpected registry value type %d", valType)
	}
	return buf[:bufSize], true, nil
}

func regReadDword(root uintptr, subkey, valueName string) (uint32, bool, error) {
	h, err := regOpenKey(root, subkey, keyRead)
	if err != nil {
		if err == errFileNotFound {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return 0, false, err
	}

	var valType uint32
	var val uint32
	bufSize := uint32(unsafe.Sizeof(val))
	r0, _, _ := procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		uintptr(unsafe.Pointer(&val)),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		if syscall.Errno(r0) == errFileNotFound {
			return 0, false, nil
		}
		return 0, false, syscall.Errno(r0)
	}
	if valType != regDword {
		return 0, false, fmt.Errorf("unexpected registry value type %d", valType)
	}
	return val, true, nil
}

func regWriteString(root uintptr, subkey, valueName, value string) error {
	h, err := regOpenKey(root, subkey, keyWrite)
	if err != nil {
		return err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return err
	}
	valUTF16, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	byteLen := uint32(len(valUTF16) * 2)
	r0, _, _ := procRegSetValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(regSZ),
		uintptr(unsafe.Pointer(&valUTF16[0])),
		uintptr(byteLen),
	)
	if r0 != 0 {
		return syscall.Errno(r0)
	}
	return nil
}

func regWriteDword(root uintptr, subkey, valueName string, value uint32) error {
	h, err := regOpenKey(root, subkey, keyWrite)
	if err != nil {
		return err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return err
	}
	v := value
	r0, _, _ := procRegSetValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(regDword),
		uintptr(unsafe.Pointer(&v)),
		uintptr(unsafe.Sizeof(v)),
	)
	if r0 != 0 {
		return syscall.Errno(r0)
	}
	return nil
}

func regDeleteValue(root uintptr, subkey, valueName string) error {
	h, err := regOpenKey(root, subkey, keyWrite)
	if err != nil {
		return err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return err
	}
	r0, _, _ := procRegDeleteValueW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
	)
	if r0 != 0 && syscall.Errno(r0) != errFileNotFound {
		return syscall.Errno(r0)
	}
	return nil
}

func regReadMultiString(root uintptr, subkey, valueName string) ([]string, bool, error) {
	h, err := regOpenKey(root, subkey, keyRead)
	if err != nil {
		if err == errFileNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer regCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return nil, false, err
	}

	var valType uint32
	var bufSize uint32
	r0, _, _ := procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		0,
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		if syscall.Errno(r0) == errFileNotFound {
			return nil, false, nil
		}
		return nil, false, syscall.Errno(r0)
	}
	if bufSize == 0 {
		return []string{}, true, nil
	}

	buf := make([]uint16, (bufSize+1)/2+2)
	r0, _, _ = procRegQueryValueExW.Call(
		h,
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(unsafe.Pointer(&valType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bufSize)),
	)
	if r0 != 0 {
		return nil, false, syscall.Errno(r0)
	}

	u16Len := int(bufSize) / 2
	if u16Len > len(buf) {
		u16Len = len(buf)
	}
	rawSlice := buf[:u16Len]

	if valType == regSZ || valType == regExpandSZ {
		s := syscall.UTF16ToString(rawSlice)
		if s == "" {
			return []string{}, true, nil
		}
		return []string{s}, true, nil
	}
	if valType != regMultiSZ {
		return nil, false, fmt.Errorf("unexpected registry value type %d", valType)
	}

	var out []string
	start := 0
	for i, ch := range rawSlice {
		if ch == 0 {
			if i > start {
				s := syscall.UTF16ToString(rawSlice[start : i+1])
				if s != "" {
					out = append(out, s)
				}
			}
			start = i + 1
		}
	}
	if start < len(rawSlice) {
		s := syscall.UTF16ToString(rawSlice[start:])
		if s != "" {
			out = append(out, s)
		}
	}
	return out, true, nil
}

func regEnumSubkeys(root uintptr, subkey string) ([]string, error) {
	h, err := regOpenKey(root, subkey, keyRead)
	if err != nil {
		if err == errFileNotFound {
			return nil, nil
		}
		return nil, err
	}
	defer regCloseKey(h)

	var out []string
	buf := make([]uint16, 260)
	for idx := uint32(0); idx < 512; idx++ {
		nameLen := uint32(len(buf))
		r0, _, _ := procRegEnumKeyExW.Call(
			h,
			uintptr(idx),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&nameLen)),
			0,
			0,
			0,
			0,
		)
		if r0 != 0 {
			if syscall.Errno(r0) == errNoMoreItems {
				break
			}
			return out, syscall.Errno(r0)
		}
		name := syscall.UTF16ToString(buf[:nameLen])
		if name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}
