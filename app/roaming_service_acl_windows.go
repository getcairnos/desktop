//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	procConvertStringSDToSDW = modAdvapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procConvertSDToStringSDW = modAdvapi32.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW")
	procGetSDDacl            = modAdvapi32.NewProc("GetSecurityDescriptorDacl")
	procGetSDOwner           = modAdvapi32.NewProc("GetSecurityDescriptorOwner")
	procSetNamedSecurityInfo = modAdvapi32.NewProc("SetNamedSecurityInfoW")
	procGetNamedSecurityInfo = modAdvapi32.NewProc("GetNamedSecurityInfoW")
	procConvertSidToStringW  = modAdvapi32.NewProc("ConvertSidToStringSidW")
	procLocalFree            = modKernel32.NewProc("LocalFree")
)

const (
	sddlRevision1                    uint32 = 1
	seFileObject                     uint32 = 1
	ownerSecurityInformation         uint32 = 0x00000001
	daclSecurityInformation          uint32 = 0x00000004
	protectedDACLSecurityInformation uint32 = 0x80000000
	fileAttributeReparsePoint        uint32 = 0x00000400

	windowsLocalSystemSID    = "S-1-5-18"
	windowsAdministratorsSID = "S-1-5-32-544"
)

func isWindowsReparsePoint(path string) bool {
	p, err := syscall.UTF16PtrFromString(strings.TrimSpace(path))
	if err != nil {
		return true
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil {
		return false
	}
	return attrs&fileAttributeReparsePoint != 0
}

// applySDDLToFile sets a protected Windows DACL defined by sddl onto path using native advapi32 APIs.
// No external subprocesses (e.g. icacls.exe) are spawned.
func applySDDLToFile(path, sddl string) error {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return fmt.Errorf("ACL 目标文件路径为空")
	}
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return fmt.Errorf("编码 SDDL 失败: %w", err)
	}
	var sdPtr uintptr
	r0, _, lastErr := procConvertStringSDToSDW.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		uintptr(sddlRevision1),
		uintptr(unsafe.Pointer(&sdPtr)),
		0,
	)
	runtime.KeepAlive(sddlPtr)
	if r0 == 0 || sdPtr == 0 {
		return fmt.Errorf("解析安全描述符 SDDL 失败: %v", lastErr)
	}
	defer procLocalFree.Call(sdPtr)

	var daclPresent int32
	var daclPtr uintptr
	var daclDefaulted int32
	r1, _, lastErr := procGetSDDacl.Call(
		sdPtr,
		uintptr(unsafe.Pointer(&daclPresent)),
		uintptr(unsafe.Pointer(&daclPtr)),
		uintptr(unsafe.Pointer(&daclDefaulted)),
	)
	if r1 == 0 || daclPresent == 0 || daclPtr == 0 {
		return fmt.Errorf("提取 DACL 失败: %v", lastErr)
	}

	pathPtr, err := syscall.UTF16PtrFromString(cleanPath)
	if err != nil {
		return fmt.Errorf("编码文件路径失败: %w", err)
	}
	secInfo := daclSecurityInformation | protectedDACLSecurityInformation
	r2, _, _ := procSetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(seFileObject),
		uintptr(secInfo),
		0,
		0,
		daclPtr,
		0,
	)
	runtime.KeepAlive(pathPtr)
	if r2 != 0 {
		return fmt.Errorf("应用文件 DACL 失败 (win32=%d): %w", uint32(r2), syscall.Errno(r2))
	}
	return nil
}

// applyOwnerAndSDDLToFile sets both Owner (from O:...) and Protected DACL (from D:P...) on path.
func applyOwnerAndSDDLToFile(path, sddl string) error {
	cleanPath := strings.TrimSpace(path)
	if cleanPath == "" {
		return fmt.Errorf("ACL 目标文件路径为空")
	}
	sddlPtr, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		return fmt.Errorf("编码 SDDL 失败: %w", err)
	}
	var sdPtr uintptr
	r0, _, lastErr := procConvertStringSDToSDW.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		uintptr(sddlRevision1),
		uintptr(unsafe.Pointer(&sdPtr)),
		0,
	)
	runtime.KeepAlive(sddlPtr)
	if r0 == 0 || sdPtr == 0 {
		return fmt.Errorf("解析安全描述符 SDDL 失败: %v", lastErr)
	}
	defer procLocalFree.Call(sdPtr)

	var ownerPtr uintptr
	var ownerDefaulted int32
	rOwn, _, lastErr := procGetSDOwner.Call(sdPtr, uintptr(unsafe.Pointer(&ownerPtr)), uintptr(unsafe.Pointer(&ownerDefaulted)))
	if rOwn == 0 || ownerPtr == 0 {
		return fmt.Errorf("提取 Owner SID 失败: %v", lastErr)
	}
	var daclPresent int32
	var daclPtr uintptr
	var daclDefaulted int32
	r1, _, lastErr := procGetSDDacl.Call(
		sdPtr,
		uintptr(unsafe.Pointer(&daclPresent)),
		uintptr(unsafe.Pointer(&daclPtr)),
		uintptr(unsafe.Pointer(&daclDefaulted)),
	)
	if r1 == 0 || daclPresent == 0 || daclPtr == 0 {
		return fmt.Errorf("提取 DACL 失败: %v", lastErr)
	}

	pathPtr, err := syscall.UTF16PtrFromString(cleanPath)
	if err != nil {
		return fmt.Errorf("编码文件路径失败: %w", err)
	}
	secInfo := ownerSecurityInformation | daclSecurityInformation | protectedDACLSecurityInformation
	r2, _, _ := procSetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(seFileObject),
		uintptr(secInfo),
		ownerPtr,
		0,
		daclPtr,
		0,
	)
	runtime.KeepAlive(pathPtr)
	if r2 != 0 {
		return fmt.Errorf("应用文件属主与 DACL 失败 (win32=%d): %w", uint32(r2), syscall.Errno(r2))
	}
	return nil
}

// readFileDACLSDDL queries the current NTFS DACL of path in SDDL string form.
func readFileDACLSDDL(path string) (string, error) {
	pathPtr, err := syscall.UTF16PtrFromString(strings.TrimSpace(path))
	if err != nil {
		return "", err
	}
	var sdPtr uintptr
	r0, _, _ := procGetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(seFileObject),
		uintptr(daclSecurityInformation),
		0,
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&sdPtr)),
	)
	runtime.KeepAlive(pathPtr)
	if r0 != 0 || sdPtr == 0 {
		return "", fmt.Errorf("读取文件安全描述符失败 (win32=%d): %w", uint32(r0), syscall.Errno(r0))
	}
	defer procLocalFree.Call(sdPtr)

	var strPtr *uint16
	r1, _, lastErr := procConvertSDToStringSDW.Call(
		sdPtr,
		uintptr(sddlRevision1),
		uintptr(daclSecurityInformation),
		uintptr(unsafe.Pointer(&strPtr)),
		0,
	)
	if r1 == 0 || strPtr == nil {
		return "", fmt.Errorf("转换安全描述符为 SDDL 失败: %v", lastErr)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(strPtr)))
	return utf16PtrToString(strPtr), nil
}

func getCurrentProcessUserSID() string {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return ""
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return ""
	}
	s, err := tu.User.Sid.String()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func getFileOwnerSID(path string) string {
	pathPtr, err := syscall.UTF16PtrFromString(strings.TrimSpace(path))
	if err != nil {
		return ""
	}
	var ownerSid uintptr
	var sdPtr uintptr
	r0, _, _ := procGetNamedSecurityInfo.Call(
		uintptr(unsafe.Pointer(pathPtr)),
		uintptr(seFileObject),
		uintptr(ownerSecurityInformation),
		uintptr(unsafe.Pointer(&ownerSid)),
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&sdPtr)),
	)
	runtime.KeepAlive(pathPtr)
	if r0 != 0 || sdPtr == 0 {
		return ""
	}
	defer procLocalFree.Call(sdPtr)
	if ownerSid == 0 {
		return ""
	}
	var sidStrPtr *uint16
	r1, _, _ := procConvertSidToStringW.Call(ownerSid, uintptr(unsafe.Pointer(&sidStrPtr)))
	if r1 == 0 || sidStrPtr == nil {
		return ""
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(sidStrPtr)))
	return strings.TrimSpace(utf16PtrToString(sidStrPtr))
}

func isAdminOrSystemSID(sid string) bool {
	s := strings.TrimSpace(sid)
	return strings.EqualFold(s, windowsLocalSystemSID) || strings.EqualFold(s, windowsAdministratorsSID)
}

func isProtectedDACLWithoutBroadGroups(sddl string) bool {
	s := strings.ToUpper(strings.TrimSpace(sddl))
	if !strings.HasPrefix(s, "D:P") {
		return false
	}
	for _, forbidden := range []string{";BU)", ";WD)", ";AU)", ";AN)", ";IU)", "S-1-1-0", "S-1-5-32-545", "S-1-5-11", "S-1-5-7", "S-1-5-4"} {
		if strings.Contains(s, forbidden) {
			return false
		}
	}
	return true
}

// isTrustedAdminOrSystemFile verifies path is a non-reparse regular file owned strictly by
// SYSTEM or Administrators with a protected DACL that grants no access to Users/Everyone/AuthUsers.
func isTrustedAdminOrSystemFile(path string) bool {
	clean := strings.TrimSpace(path)
	if clean == "" || isWindowsReparsePoint(clean) {
		return false
	}
	st, err := os.Lstat(clean)
	if err != nil || !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !isAdminOrSystemSID(getFileOwnerSID(clean)) {
		return false
	}
	sddl, err := readFileDACLSDDL(clean)
	if err != nil {
		return false
	}
	return isProtectedDACLWithoutBroadGroups(sddl)
}

// isTrustedAdminOrSystemDir verifies dir is a non-reparse directory owned strictly by
// SYSTEM or Administrators with a protected DACL that grants no access to Users/Everyone/AuthUsers.
func isTrustedAdminOrSystemDir(dir string) bool {
	clean := strings.TrimSpace(dir)
	if clean == "" || isWindowsReparsePoint(clean) {
		return false
	}
	st, err := os.Lstat(clean)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return false
	}
	if !isAdminOrSystemSID(getFileOwnerSID(clean)) {
		return false
	}
	sddl, err := readFileDACLSDDL(clean)
	if err != nil {
		return false
	}
	return isProtectedDACLWithoutBroadGroups(sddl)
}

// resolveTrustedOwnerSIDForService returns the single interactive user SID permitted read-only
// access to roaming_svc_token when CairnRoamingSvc runs under LocalSystem.
// It ONLY trusts roaming_svc_owner.sid when that file is proven to be a non-reparse regular file
// owned by SYSTEM/Administrators with a protected DACL (preventing low-priv squatting/spoofing).
func resolveTrustedOwnerSIDForService(tokenPath string) (trustedSID string, allowWrite bool) {
	curSID := getCurrentProcessUserSID()
	if strings.EqualFold(curSID, windowsLocalSystemSID) {
		ownerPath := GetRoamingServiceOwnerSIDPath(tokenPath)
		if isTrustedAdminOrSystemFile(ownerPath) {
			if raw, err := os.ReadFile(ownerPath); err == nil {
				cand := strings.TrimSpace(string(raw))
				if isTrustedSingleUserSID(cand) {
					return cand, false
				}
			}
		}
		if selfExe, err := os.Executable(); err == nil && strings.TrimSpace(selfExe) != "" && !isWindowsReparsePoint(selfExe) {
			if ownerSID := getFileOwnerSID(selfExe); isTrustedSingleUserSID(ownerSID) {
				return ownerSID, false
			}
		}
		return "", false
	}
	if isTrustedSingleUserSID(curSID) {
		return curSID, true
	}
	return "", false
}

// persistRoamingServiceOwnerSID records the installing user's SID alongside the token path
// inside a protected SYSTEM+Administrators-only directory & file. Any pre-existing file is removed
// and recreated with O_EXCL to prevent pre-creation owner squatting by unprivileged users.
func persistRoamingServiceOwnerSID(tokenPath string) error {
	curSID := getCurrentProcessUserSID()
	if !isTrustedSingleUserSID(curSID) {
		return nil
	}
	dir := filepath.Dir(tokenPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if isWindowsReparsePoint(dir) {
		return fmt.Errorf("拒绝在重解析点目录中写入服务属主元数据: %s", dir)
	}
	// Tighten directory Owner (BA) + protected DACL so unprivileged Users cannot create or squat files.
	dirSDDL := "O:BA" + BuildRoamingTokenDirSDDL(curSID, false)
	if err := applyOwnerAndSDDLToFile(dir, dirSDDL); err != nil {
		if err2 := applySDDLToFile(dir, BuildRoamingTokenDirSDDL(curSID, false)); err2 != nil {
			return fmt.Errorf("收紧服务目录 ACL 失败: %w", err2)
		}
	}

	ownerPath := GetRoamingServiceOwnerSIDPath(tokenPath)
	_ = os.Remove(ownerPath)
	f, err := os.OpenFile(ownerPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("创建服务属主元数据文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(ownerPath)
		return err
	}
	adminOnlySDDL := "O:BA" + BuildRoamingTokenSDDL("", false)
	if err := applyOwnerAndSDDLToFile(ownerPath, adminOnlySDDL); err != nil {
		_ = os.Remove(ownerPath)
		return fmt.Errorf("收紧服务属主元数据属主与 ACL 失败: %w", err)
	}
	if err := os.WriteFile(ownerPath, []byte(curSID+"\n"), 0600); err != nil {
		_ = os.Remove(ownerPath)
		return err
	}
	return applyOwnerAndSDDLToFile(ownerPath, adminOnlySDDL)
}

// hardenRoamingTokenDirACL tightens the parent directory of roaming_svc_token BEFORE any token
// temp file is created, preventing unprivileged Users from creating or squatting files in %PROGRAMDATA%\Cairn.
func hardenRoamingTokenDirACL(tokenPath string) error {
	dir := filepath.Dir(tokenPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if isWindowsReparsePoint(dir) {
		return fmt.Errorf("安全拦截：服务 Token 目录不允许为符号链接或重解析点 (%s)", dir)
	}
	trustedSID, allowWrite := resolveTrustedOwnerSIDForService(tokenPath)
	return applySDDLToFile(dir, BuildRoamingTokenDirSDDL(trustedSID, allowWrite))
}

// hardenRoamingTokenFileACL enforces a strict protected Windows DACL on roaming_svc_token:
//   - Disables inherited ACEs from %PROGRAMDATA% (D:P) so Users / Everyone / Authenticated Users
//     have ZERO read/write access.
//   - Always grants Full Control to SYSTEM (SY) and Administrators (BA).
//   - Under LocalSystem, grants Read-Only (FR) exclusively to the verified installer user SID
//     (only if roaming_svc_owner.sid is owned by SYSTEM/Administrators with a protected DACL,
//     or fallback to non-reparse CairnHelper.exe owner SID).
//   - Under non-SYSTEM contexts (standalone / tests), grants access to the current user SID only.
func hardenRoamingTokenFileACL(tokenPath string) error {
	if isWindowsReparsePoint(tokenPath) {
		return fmt.Errorf("安全拦截：Token 文件不允许为符号链接或重解析点")
	}
	trustedSID, allowWrite := resolveTrustedOwnerSIDForService(tokenPath)
	return applySDDLToFile(tokenPath, BuildRoamingTokenSDDL(trustedSID, allowWrite))
}

// hardenProgramDataBinDir locks %PROGRAMDATA%\Cairn\bin strictly to SYSTEM + Administrators
// (O:BA + protected DACL D:P with zero Users/Everyone/Authenticated Users access).
func hardenProgramDataBinDir(dir string) error {
	if isWindowsReparsePoint(dir) {
		return fmt.Errorf("安全拦截：拒绝在重解析点目录中部署服务引擎 (%s)", dir)
	}
	const adminOnlyDirSDDL = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	if err := applyOwnerAndSDDLToFile(dir, adminOnlyDirSDDL); err != nil {
		return fmt.Errorf("收紧服务引擎目录属主与 ACL 失败: %w", err)
	}
	return nil
}

// hardenProgramDataBinFile locks an individual staged binary/DLL inside %PROGRAMDATA%\Cairn\bin
// strictly to SYSTEM + Administrators.
func hardenProgramDataBinFile(path string) error {
	if isWindowsReparsePoint(path) {
		return fmt.Errorf("安全拦截：拒绝修改重解析点文件 (%s)", path)
	}
	const adminOnlyFileSDDL = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
	if err := applyOwnerAndSDDLToFile(path, adminOnlyFileSDDL); err != nil {
		return fmt.Errorf("收紧服务引擎文件属主与 ACL 失败: %w", err)
	}
	return nil
}
