//go:build windows

package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

//go:embed assets/vault.ico
var embeddedVaultICO []byte

const vaultIconFileName = "vault.ico"

var (
	procGetDynamicTimeZoneInformation = modKernel32.NewProc("GetDynamicTimeZoneInformation")
	procSetDynamicTimeZoneInformation = modKernel32.NewProc("SetDynamicTimeZoneInformation")
	procLookupPrivilegeValueW         = modAdvapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges         = modAdvapi32.NewProc("AdjustTokenPrivileges")
)

const (
	tokenAdjustPrivileges      = 0x0020
	sePrivilegeEnabled         = 0x00000002
	regSubkeyTimeZonesDatabase = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Time Zones`
)

type winSystemTime struct {
	Year         uint16
	Month        uint16
	DayOfWeek    uint16
	Day          uint16
	Hour         uint16
	Minute       uint16
	Second       uint16
	Milliseconds uint16
}

type winDynamicTimeZoneInformation struct {
	Bias                        int32
	StandardName                [32]uint16
	StandardDate                winSystemTime
	StandardBias                int32
	DaylightName                [32]uint16
	DaylightDate                winSystemTime
	DaylightBias                int32
	TimeZoneKeyName             [128]uint16
	DynamicDaylightTimeDisabled uint8
	_                           [3]byte
}

type winLUID struct {
	LowPart  uint32
	HighPart int32
}

type winLUIDAndAttributes struct {
	Luid       winLUID
	Attributes uint32
}

type winTokenPrivileges struct {
	PrivilegeCount uint32
	Privileges     [1]winLUIDAndAttributes
}

// VaultTZActiveEntry tracks one active AI Vault session inside vault_tz_state.json
// so multiple concurrent vaults never clobber each other's profile dir or dedicated mode.
type VaultTZActiveEntry struct {
	ProfileDir    string `json:"profile_dir,omitempty"`
	DedicatedMode bool   `json:"dedicated_mode"`
	SwitchedAt    string `json:"switched_at"`
}

// VaultTZState is atomically persisted before switching Windows system timezone
// so crashes, power loss, or BSODs always self-heal back to OriginalWinTZ.
type VaultTZState struct {
	VaultID       string                        `json:"vault_id"`
	ProfileDir    string                        `json:"profile_dir,omitempty"`
	OriginalWinTZ string                        `json:"original_win_tz"`
	TargetIANA    string                        `json:"target_iana"`
	TargetWinTZ   string                        `json:"target_win_tz"`
	DedicatedMode bool                          `json:"dedicated_mode"`
	SwitchedAt    string                        `json:"switched_at"`
	ActiveVaults  map[string]VaultTZActiveEntry `json:"active_vaults,omitempty"`
}

func GetVaultTZStatePath() string {
	return filepath.Join(filepath.Dir(GetRoamingServiceTokenPath()), "vault_tz_state.json")
}

func ReadVaultTZStateAt(path string) (*VaultTZState, error) {
	if strings.TrimSpace(path) == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st VaultTZState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if strings.TrimSpace(st.OriginalWinTZ) == "" {
		return nil, errors.New("时区状态文件缺少原始时区字段")
	}
	return &st, nil
}

func WriteVaultTZStateAt(path string, st VaultTZState) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("时区状态文件路径为空")
	}
	if isWindowsReparsePoint(path) {
		return errors.New("拒绝写入符号链接或重解析点目标")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := atomicReplaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func RemoveVaultTZStateAt(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func enableSeTimeZonePrivilege() error {
	hProc, _, _ := procGetCurrentProcess.Call()
	var hToken uintptr
	r0, _, err := procOpenProcessToken.Call(hProc, tokenAdjustPrivileges|tokenQuery, uintptr(unsafe.Pointer(&hToken)))
	if r0 == 0 || hToken == 0 {
		return fmt.Errorf("OpenProcessToken 失败: %v", err)
	}
	defer procCloseHandle.Call(hToken)

	privName, uErr := syscall.UTF16PtrFromString("SeTimeZonePrivilege")
	if uErr != nil {
		return uErr
	}
	var luid winLUID
	r1, _, err1 := procLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(privName)), uintptr(unsafe.Pointer(&luid)))
	if r1 == 0 {
		return fmt.Errorf("LookupPrivilegeValueW(SeTimeZonePrivilege) 失败: %v", err1)
	}

	tp := winTokenPrivileges{
		PrivilegeCount: 1,
		Privileges: [1]winLUIDAndAttributes{
			{Luid: luid, Attributes: sePrivilegeEnabled},
		},
	}
	r2, _, err2 := procAdjustTokenPrivileges.Call(
		hToken,
		0,
		uintptr(unsafe.Pointer(&tp)),
		uintptr(unsafe.Sizeof(tp)),
		0,
		0,
	)
	if r2 == 0 {
		return fmt.Errorf("AdjustTokenPrivileges 失败: %v", err2)
	}
	if err2 != nil && err2 != syscall.Errno(0) {
		// ERROR_NOT_ALL_ASSIGNED (1300) means process lacks SeTimeZonePrivilege (not elevated / not LocalSystem).
		return fmt.Errorf("当前进程缺少修改系统时区权限 (SeTimeZonePrivilege): %v", err2)
	}
	return nil
}

// GetCurrentWindowsTimezone reads the active Windows Dynamic TimeZoneKeyName via GetDynamicTimeZoneInformation.
func GetCurrentWindowsTimezone() (string, error) {
	var dtzi winDynamicTimeZoneInformation
	r0, _, err := procGetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&dtzi)))
	if r0 == 0xFFFFFFFF {
		return "", fmt.Errorf("GetDynamicTimeZoneInformation 失败: %v", err)
	}
	keyName := strings.TrimSpace(syscall.UTF16ToString(dtzi.TimeZoneKeyName[:]))
	if keyName == "" {
		if regVal, ok, rErr := regReadString(hkeyLocalMachine, regSubkeyTZInfo, "TimeZoneKeyName"); rErr == nil && ok {
			keyName = strings.TrimSpace(regVal)
		}
	}
	if keyName == "" {
		return "", errors.New("无法读取当前 Windows 系统时区名称")
	}
	return keyName, nil
}

func readRegBinaryValue(root uintptr, subkey, name string) ([]byte, error) {
	subPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return nil, err
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.Handle(root), subPtr, 0, syscall.KEY_READ, &hKey); err != nil {
		return nil, err
	}
	defer syscall.RegCloseKey(hKey)

	valPtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var typ uint32
	var size uint32
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &typ, nil, &size); err != nil {
		return nil, err
	}
	if size == 0 || size > 4096 {
		return nil, fmt.Errorf("无效的注册表二进制值大小: %d", size)
	}
	buf := make([]byte, size)
	if err := syscall.RegQueryValueEx(hKey, valPtr, nil, &typ, &buf[0], &size); err != nil {
		return nil, err
	}
	return buf[:size], nil
}

func copyVaultUTF16Fixed(dst []uint16, s string) {
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	n := len(u16)
	if n > len(dst) {
		n = len(dst) - 1
	}
	copy(dst[:n], u16[:n])
	if n < len(dst) {
		dst[n] = 0
	} else if len(dst) > 0 {
		dst[len(dst)-1] = 0
	}
}

func parseWinSystemTime(b []byte) winSystemTime {
	return winSystemTime{
		Year:         binary.LittleEndian.Uint16(b[0:2]),
		Month:        binary.LittleEndian.Uint16(b[2:4]),
		DayOfWeek:    binary.LittleEndian.Uint16(b[4:6]),
		Day:          binary.LittleEndian.Uint16(b[6:8]),
		Hour:         binary.LittleEndian.Uint16(b[8:10]),
		Minute:       binary.LittleEndian.Uint16(b[10:12]),
		Second:       binary.LittleEndian.Uint16(b[12:14]),
		Milliseconds: binary.LittleEndian.Uint16(b[14:16]),
	}
}

func loadDynamicTimeZoneInfoFromRegistry(winTZKeyName string) (winDynamicTimeZoneInformation, error) {
	key := strings.TrimSpace(winTZKeyName)
	if key == "" || strings.ContainsAny(key, `/\`) {
		return winDynamicTimeZoneInformation{}, fmt.Errorf("非法 Windows 时区名称: %q", winTZKeyName)
	}
	subkey := regSubkeyTimeZonesDatabase + `\` + key
	tziRaw, err := readRegBinaryValue(hkeyLocalMachine, subkey, "TZI")
	if err != nil || len(tziRaw) < 44 {
		return winDynamicTimeZoneInformation{}, fmt.Errorf("系统时区库未找到 %q 的 TZI 数据: %v", key, err)
	}
	stdName, _, _ := regReadString(hkeyLocalMachine, subkey, "Std")
	dltName, _, _ := regReadString(hkeyLocalMachine, subkey, "Dlt")
	if strings.TrimSpace(stdName) == "" {
		stdName = key
	}
	if strings.TrimSpace(dltName) == "" {
		dltName = stdName
	}

	var dtzi winDynamicTimeZoneInformation
	dtzi.Bias = int32(binary.LittleEndian.Uint32(tziRaw[0:4]))
	dtzi.StandardBias = int32(binary.LittleEndian.Uint32(tziRaw[4:8]))
	dtzi.DaylightBias = int32(binary.LittleEndian.Uint32(tziRaw[8:12]))
	dtzi.StandardDate = parseWinSystemTime(tziRaw[12:28])
	dtzi.DaylightDate = parseWinSystemTime(tziRaw[28:44])
	copyVaultUTF16Fixed(dtzi.StandardName[:], stdName)
	copyVaultUTF16Fixed(dtzi.DaylightName[:], dltName)
	copyVaultUTF16Fixed(dtzi.TimeZoneKeyName[:], key)
	dtzi.DynamicDaylightTimeDisabled = 0 // Enable native Windows Dynamic DST rules
	return dtzi, nil
}

// SetWindowsTimezoneNative switches the Windows system timezone using native
// SetDynamicTimeZoneInformation (with full automatic DST/Standard Time support)
// and verifies via GetDynamicTimeZoneInformation that the change took effect.
func SetWindowsTimezoneNative(winTZKeyName string) error {
	target := strings.TrimSpace(winTZKeyName)
	if target == "" {
		return errors.New("目标 Windows 时区为空")
	}
	if err := enableSeTimeZonePrivilege(); err != nil {
		return err
	}
	dtzi, err := loadDynamicTimeZoneInfoFromRegistry(target)
	if err != nil {
		return err
	}
	r0, _, lastErr := procSetDynamicTimeZoneInformation.Call(uintptr(unsafe.Pointer(&dtzi)))
	if r0 == 0 {
		return fmt.Errorf("SetDynamicTimeZoneInformation(%s) 失败: %v", target, lastErr)
	}

	// Broadcast WM_SETTINGCHANGE so running apps & taskbar clock refresh immediately.
	if intlPtr, pErr := syscall.UTF16PtrFromString("intl"); pErr == nil {
		var res uintptr
		_, _, _ = procSendMessageTimeoutW.Call(
			hwndBroadcast,
			wmSettingChange,
			0,
			uintptr(unsafe.Pointer(intlPtr)),
			smtoAbortIfHung,
			1000,
			uintptr(unsafe.Pointer(&res)),
		)
	}

	// Read-back verification (Fail-Closed).
	actual, err := GetCurrentWindowsTimezone()
	if err != nil {
		return fmt.Errorf("切换后校验系统时区失败: %w", err)
	}
	if !strings.EqualFold(actual, target) {
		return fmt.Errorf("系统时区校验不一致：期望 %q，实际 %q", target, actual)
	}
	return nil
}

// IsVaultChromeRunningForProfile inspects active chrome.exe processes in memory
// (zero subprocess, zero command-line persistence) to determine whether any Chrome
// process belonging to profileDir is still running.
func IsVaultChromeRunningForProfile(profileDir string) bool {
	target := strings.ToLower(filepath.Clean(strings.TrimSpace(profileDir)))
	if target == "" || target == "." {
		return false
	}
	const th32csSnapProcess = 0x00000002
	invalidHandle := ^uintptr(0)
	snap, _, _ := procCreateToolhelp32SnapshotInstall.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == invalidHandle {
		return false
	}
	defer procCloseHandle.Call(snap)

	var pe installProcessEntry32W
	pe.Size = uint32(unsafe.Sizeof(pe))
	r, _, _ := procProcess32FirstWInstall.Call(snap, uintptr(unsafe.Pointer(&pe)))
	if r == 0 {
		return false
	}
	for {
		exe := strings.ToLower(strings.TrimSpace(syscall.UTF16ToString(pe.ExeFile[:])))
		if exe == "chrome.exe" {
			cmdLine := readProcessCommandLineInMemory(pe.ProcessID)
			if extracted := ExtractChromeUserDataDirFromCmdLine(cmdLine); extracted != "" {
				if strings.EqualFold(filepath.Clean(extracted), target) {
					return true
				}
			}
		}
		pe.Size = uint32(unsafe.Sizeof(pe))
		r, _, _ = procProcess32NextWInstall.Call(snap, uintptr(unsafe.Pointer(&pe)))
		if r == 0 {
			break
		}
	}
	return false
}

// FindOriginalChromeBrowser locates the official Google Chrome executable on Windows
// (strictly preferring chrome.exe per ADR-061).
func FindOriginalChromeBrowser() string {
	pf := os.Getenv("ProgramFiles")
	pf86 := os.Getenv("ProgramFiles(x86)")
	localApp := os.Getenv("LOCALAPPDATA")
	candidates := make([]string, 0, 4)
	if pf != "" {
		candidates = append(candidates, filepath.Join(pf, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if pf86 != "" {
		candidates = append(candidates, filepath.Join(pf86, "Google", "Chrome", "Application", "chrome.exe"))
	}
	if localApp != "" {
		candidates = append(candidates, filepath.Join(localApp, "Google", "Chrome", "Application", "chrome.exe"))
	}
	for _, p := range candidates {
		if !filepath.IsAbs(p) {
			continue
		}
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if p := lookupAppPathFromRegistry("chrome.exe"); p != "" {
		return p
	}
	return ""
}

// BuildVaultLaunchEnv returns the child process environment for launching Chrome.
// On Windows, timezone is applied natively via SetDynamicTimeZoneInformation.
func BuildVaultLaunchEnv(ianaTZ string) []string {
	return nil
}

// OpenWindowsAdditionalClocksSettings opens Windows Date & Time Control Panel (Additional Clocks tab)
// so users in Dedicated TZ Mode can pin Beijing Time to the Windows taskbar.
func OpenWindowsAdditionalClocksSettings() error {
	cmd := exec.Command("control.exe", "timedate.cpl,,1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000,
	}
	return cmd.Start()
}

func writeVaultIconAtomic(dstPath string, data []byte) error {
	if strings.TrimSpace(dstPath) == "" || len(data) == 0 {
		return errors.New("安全舱图标路径或数据为空")
	}
	if isWindowsReparsePoint(dstPath) {
		return errors.New("拒绝写入符号链接或重解析点图标目标")
	}
	if existing, err := os.ReadFile(dstPath); err == nil && bytes.Equal(existing, data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", dstPath, time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	_ = f.Sync()
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := atomicReplaceFile(tmp, dstPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ensureVaultIconFile materializes the versioned embedded deep-emerald vault_<ver>.ico next to helperExePath
// (falling back to %LOCALAPPDATA%\CairnHelper\vault_<ver>.ico if the exe directory is not writable).
func ensureVaultIconFile(helperExePath string) (string, error) {
	if len(embeddedVaultICO) == 0 {
		return "", errors.New("内嵌安全舱图标数据为空")
	}
	if exeDir := strings.TrimSpace(filepath.Dir(helperExePath)); exeDir != "" && exeDir != "." {
		if primary, err := ensureVersionedIconFile(exeDir, "vault", AppVersion, embeddedVaultICO); err == nil {
			return primary, nil
		}
	}
	localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	if localApp == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			localApp = filepath.Join(home, "AppData", "Local")
		}
	}
	if localApp == "" {
		return "", errors.New("无法定位安全舱图标落盘目录")
	}
	fallbackDir := filepath.Join(localApp, installDirLeafName)
	return ensureVersionedIconFile(fallbackDir, "vault", AppVersion, embeddedVaultICO)
}

// CreateVaultDesktopShortcut creates a Windows .lnk shortcut on the user's Desktop
// pointing strictly to CairnHelper.exe --launch-vault <vaultID> (NEVER chrome.exe),
// using the dedicated deep-emerald vault.ico icon.
func CreateVaultDesktopShortcut(lnkPath, helperExePath, vaultID, vaultName string) error {
	if strings.TrimSpace(lnkPath) == "" || strings.TrimSpace(helperExePath) == "" || strings.TrimSpace(vaultID) == "" {
		return errors.New("快捷方式参数不完整")
	}
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return err
	}
	iconPath := helperExePath
	if vIcon, err := ensureVaultIconFile(helperExePath); err == nil && strings.TrimSpace(vIcon) != "" {
		iconPath = vIcon
	}
	args := "--launch-vault " + strings.TrimSpace(vaultID)
	desc := fmt.Sprintf("%s（独立隔离 + 出口体检 + 原生时区联动）", strings.TrimSpace(vaultName))
	if err := installCreateLnkFn(lnkPath, helperExePath, args, filepath.Dir(helperExePath), desc, iconPath); err != nil {
		return err
	}
	notifyShellIconCacheChanged()
	return nil
}

func getVaultDesktopDir() string {
	home, _ := os.UserHomeDir()
	if strings.TrimSpace(home) == "" {
		home = strings.TrimSpace(os.Getenv("USERPROFILE"))
	}
	if strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, "Desktop")
}
