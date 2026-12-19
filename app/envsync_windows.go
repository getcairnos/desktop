//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	procGetCurrentProcess        = modKernel32.NewProc("GetCurrentProcess")
	procWaitForSingleObject      = modKernel32.NewProc("WaitForSingleObject")
	procGetUserDefaultUILanguage = modKernel32.NewProc("GetUserDefaultUILanguage")
	procLCIDToLocaleName         = modKernel32.NewProc("LCIDToLocaleName")
	procOpenProcessToken         = modAdvapi32.NewProc("OpenProcessToken")
	procGetTokenInformation      = modAdvapi32.NewProc("GetTokenInformation")
	procShellExecuteExW          = modShell32.NewProc("ShellExecuteExW")
	procSendMessageTimeoutW      = modUser32.NewProc("SendMessageTimeoutW")
)

const (
	tokenQuery            = 0x0008
	tokenElevationClass   = 20
	seeMaskNoCloseProcess = 0x00000040
	swHide                = 0
	hwndBroadcast         = 0xFFFF
	wmSettingChange       = 0x001A
	smtoAbortIfHung       = 0x0002
	errCancelled          = syscall.Errno(1223)

	regSubkeyTZInfo        = `SYSTEM\CurrentControlSet\Control\TimeZoneInformation`
	regSubkeyTZAutoSvc     = `SYSTEM\CurrentControlSet\Services\tzautoupdate`
	regSubkeyMUIUILangs    = `SYSTEM\CurrentControlSet\Control\MUI\UILanguages`
	regSubkeyWinNTCurrent  = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
	regSubkeyLocation      = `SOFTWARE\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\location`
	regSubkeyIntl          = `Control Panel\International`
	regSubkeyIntlGeo       = `Control Panel\International\Geo`
	regSubkeyUserProfile   = `Control Panel\International\User Profile`
	regSubkeyDesktop       = `Control Panel\Desktop`
)

type tokenElevation struct {
	TokenIsElevated uint32
}

type shellExecuteInfoW struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         uintptr
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     uintptr
	LpIDList     uintptr
	LpClass      *uint16
	HKeyClass    uintptr
	DwHotKey     uint32
	HIcon        uintptr
	HProcess     uintptr
}

type localEnvSnapshot struct {
	Timezone                 string
	BiasMinutes              int32
	HasBias                  bool
	Culture                  string
	GeoID                    int
	GeoName                  string
	WindowsEditionID         string
	InstalledUILanguages     []string
	CurrentSessionUILanguage string
	UILanguageOverride       string
	PrimaryUserLanguage      string
	UserLanguages            []string
	SignOutRequired          bool
	IsElevated               bool
	LocationDisabled         bool
	AutoTimezoneDisabled     bool
}

// IsProcessElevated returns true if the current process has an elevated Administrator token.
func IsProcessElevated() bool {
	hProc, _, _ := procGetCurrentProcess.Call()
	var hToken uintptr
	r0, _, _ := procOpenProcessToken.Call(hProc, tokenQuery, uintptr(unsafe.Pointer(&hToken)))
	if r0 == 0 || hToken == 0 {
		return false
	}
	defer procCloseHandle.Call(hToken)

	var elev tokenElevation
	var retLen uint32
	r1, _, _ := procGetTokenInformation.Call(
		hToken,
		tokenElevationClass,
		uintptr(unsafe.Pointer(&elev)),
		uintptr(unsafe.Sizeof(elev)),
		uintptr(unsafe.Pointer(&retLen)),
	)
	if r1 == 0 {
		return false
	}
	return elev.TokenIsElevated != 0
}

// getActiveSessionUILanguage queries the logged-in user's active session display language via Win32 GetUserDefaultUILanguage.
func getActiveSessionUILanguage() string {
	langID, _, _ := procGetUserDefaultUILanguage.Call()
	if langID == 0 {
		return ""
	}
	var buf [85]uint16
	n, _, _ := procLCIDToLocaleName.Call(
		uintptr(uint32(uint16(langID))),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		0,
	)
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:]))
}

func runHiddenCmd(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func readLocalEnvSnapshot() localEnvSnapshot {
	snap := localEnvSnapshot{
		IsElevated:           IsProcessElevated(),
		InstalledUILanguages: []string{},
		UserLanguages:        []string{},
	}

	if tz, ok, err := regReadString(hkeyLocalMachine, regSubkeyTZInfo, "TimeZoneKeyName"); err == nil && ok {
		snap.Timezone = strings.TrimSpace(tz)
	}
	if biasRaw, ok, err := regReadDword(hkeyLocalMachine, regSubkeyTZInfo, "ActiveTimeBias"); err == nil && ok {
		snap.BiasMinutes = int32(biasRaw)
		snap.HasBias = true
	} else if biasRaw, ok, err := regReadDword(hkeyLocalMachine, regSubkeyTZInfo, "Bias"); err == nil && ok {
		snap.BiasMinutes = int32(biasRaw)
		snap.HasBias = true
	}
	if snap.Timezone == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if out, err := runHiddenCmd(ctx, "tzutil", "/g"); err == nil && out != "" {
			snap.Timezone = strings.TrimSpace(out)
		}
	}

	if ed, ok, err := regReadString(hkeyLocalMachine, regSubkeyWinNTCurrent, "EditionID"); err == nil && ok {
		snap.WindowsEditionID = strings.TrimSpace(ed)
	}

	if packs, err := regEnumSubkeys(hkeyLocalMachine, regSubkeyMUIUILangs); err == nil && len(packs) > 0 {
		sort.Strings(packs)
		snap.InstalledUILanguages = packs
	}

	snap.CurrentSessionUILanguage = getActiveSessionUILanguage()

	if cult, ok, err := regReadString(hkeyCurrentUser, regSubkeyIntl, "LocaleName"); err == nil && ok {
		snap.Culture = strings.TrimSpace(cult)
	}
	if nation, ok, err := regReadString(hkeyCurrentUser, regSubkeyIntlGeo, "Nation"); err == nil && ok {
		if id, parseErr := strconv.Atoi(strings.TrimSpace(nation)); parseErr == nil {
			snap.GeoID = id
		}
	}
	if geoName, ok, err := regReadString(hkeyCurrentUser, regSubkeyIntlGeo, "Name"); err == nil && ok {
		snap.GeoName = strings.TrimSpace(geoName)
	}

	if userLangs, ok, err := regReadMultiString(hkeyCurrentUser, regSubkeyUserProfile, "Languages"); err == nil && ok && len(userLangs) > 0 {
		snap.UserLanguages = userLangs
		snap.PrimaryUserLanguage = strings.TrimSpace(userLangs[0])
	}

	var pendingLangs []string
	if pend, ok, err := regReadMultiString(hkeyCurrentUser, regSubkeyDesktop, "PreferredUILanguagesPending"); err == nil && ok && len(pend) > 0 {
		pendingLangs = pend
	}
	// PreferredUILanguages (non-pending) reflects the UI language promoted by winlogon for the active logon session.
	if pref, ok, err := regReadMultiString(hkeyCurrentUser, regSubkeyDesktop, "PreferredUILanguages"); err == nil && ok && len(pref) > 0 && strings.TrimSpace(pref[0]) != "" {
		snap.CurrentSessionUILanguage = strings.TrimSpace(pref[0])
	}

	// WindowsOverride under User Profile is the canonical backing value of Windows 11 Settings "Windows display language"
	// and Set-WinUILanguageOverride, taking effect upon next sign-in alongside PreferredUILanguagesPending.
	if winOvr, ok, err := regReadString(hkeyCurrentUser, regSubkeyUserProfile, "WindowsOverride"); err == nil && ok && strings.TrimSpace(winOvr) != "" {
		snap.UILanguageOverride = strings.TrimSpace(winOvr)
	} else if len(pendingLangs) > 0 && strings.TrimSpace(pendingLangs[0]) != "" {
		snap.UILanguageOverride = strings.TrimSpace(pendingLangs[0])
	} else if snap.PrimaryUserLanguage != "" {
		snap.UILanguageOverride = snap.PrimaryUserLanguage
	} else {
		snap.UILanguageOverride = snap.CurrentSessionUILanguage
	}

	snap.SignOutRequired = ComputeSignOutRequired(
		snap.CurrentSessionUILanguage,
		snap.UILanguageOverride,
		snap.PrimaryUserLanguage,
		pendingLangs,
	)

	if locVal, ok, err := regReadString(hkeyLocalMachine, regSubkeyLocation, "Value"); err == nil && ok {
		snap.LocationDisabled = strings.EqualFold(strings.TrimSpace(locVal), "Deny")
	}
	if startVal, ok, err := regReadDword(hkeyLocalMachine, regSubkeyTZAutoSvc, "Start"); err == nil && ok {
		snap.AutoTimezoneDisabled = startVal == 4
	}
	return snap
}

// userEnvApplyScriptPS1 runs strictly in the non-elevated current logged-in user session.
// Pure ASCII + UTF-8 BOM guarantees zero GBK/UTF-8 parsing pitfalls on any Chinese or English Windows 10/11.
// Hard guarantee: NEVER calls New-WinUserLanguageList to rebuild the list; always moves the existing entry object
// (preserving all third-party IMEs / InputMethodTips) to index 0!
const userEnvApplyScriptPS1 = `param(
    [string]$TargetCulture = "",
    [int]$TargetGeoID = 0,
    [string]$TargetUILang = "",
    [string]$ResultPath = ""
)

$ErrorActionPreference = "Stop"
$res = @{
    culture_applied = $false
    geoid_applied   = $false
    ui_lang_applied = $false
    primary_lang    = ""
    ime_count       = 0
    warnings        = @()
}

if (-not [string]::IsNullOrWhiteSpace($TargetCulture)) {
    try {
        Set-Culture -CultureInfo $TargetCulture -ErrorAction Stop
        $res.culture_applied = $true
    } catch {
        $res.warnings += ("Set-Culture(" + $TargetCulture + ") failed: " + $_.Exception.Message)
    }
}

if ($TargetGeoID -gt 0) {
    try {
        Set-WinHomeLocation -GeoId $TargetGeoID -ErrorAction Stop
        $res.geoid_applied = $true
    } catch {
        $res.warnings += ("Set-WinHomeLocation(" + $TargetGeoID + ") failed: " + $_.Exception.Message)
    }
}

if (-not [string]::IsNullOrWhiteSpace($TargetUILang)) {
    try {
        # CRITICAL PowerShell 5.1 rule: Do NOT wrap Get-WinUserLanguageList in @(...)!
        # Get-WinUserLanguageList calls WriteObject(list, false), returning one Generic.List[WinUserLanguage];
        # wrapping in @(...) creates Object[1] containing the List, breaking indexing and stripping third-party IMEs.
        $rawList = Get-WinUserLanguageList
        $matchIdx = -1
        for ($i = 0; $i -lt $rawList.Count; $i++) {
            if ([string]$rawList[$i].LanguageTag -ieq $TargetUILang) {
                $matchIdx = $i
                break
            }
        }
        if ($matchIdx -lt 0) {
            $wantLower = $TargetUILang.ToLowerInvariant()
            for ($i = 0; $i -lt $rawList.Count; $i++) {
                $tagLower = ([string]$rawList[$i].LanguageTag).ToLowerInvariant()
                if (($wantLower -eq "zh-cn" -or $wantLower -eq "zh-hans-cn") -and ($tagLower -eq "zh-hans-cn" -or $tagLower -eq "zh-cn" -or $tagLower.StartsWith("zh-hans"))) {
                    $matchIdx = $i
                    break
                }
                if (($wantLower -eq "zh-hk" -or $wantLower -eq "zh-tw") -and $tagLower.StartsWith("zh-hant")) {
                    $matchIdx = $i
                    break
                }
            }
        }

        $typedList = New-Object 'System.Collections.Generic.List[Microsoft.InternationalSettings.Commands.WinUserLanguage]'
        if ($matchIdx -ge 0) {
            $typedList.Add($rawList[$matchIdx])
            for ($i = 0; $i -lt $rawList.Count; $i++) {
                if ($i -ne $matchIdx) {
                    $typedList.Add($rawList[$i])
                }
            }
        } else {
            $newList = New-WinUserLanguageList -Language $TargetUILang
            for ($i = 0; $i -lt $newList.Count; $i++) {
                $typedList.Add($newList[$i])
            }
            for ($i = 0; $i -lt $rawList.Count; $i++) {
                $typedList.Add($rawList[$i])
            }
        }

        for ($i = 0; $i -lt $typedList.Count; $i++) {
            if ($typedList[$i] -and $typedList[$i].InputMethodTips) {
                $res.ime_count += $typedList[$i].InputMethodTips.Count
            }
        }

        Set-WinUserLanguageList -LanguageList $typedList -Force -ErrorAction Stop
        $effectiveTag = $TargetUILang
        if ($typedList.Count -gt 0 -and -not [string]::IsNullOrWhiteSpace([string]$typedList[0].LanguageTag)) {
            $effectiveTag = [string]$typedList[0].LanguageTag
            $res.primary_lang = $effectiveTag
        }

        # Let Set-WinUILanguageOverride set WindowsOverride + PreferredUILanguagesPending natively.
        # Do NOT overwrite PreferredUILanguages or delete PreferredUILanguagesPending in-session:
        # winlogon promotes Pending -> PreferredUILanguages upon next sign-in, and keeping them separate
        # allows CairnHelper & Windows 11 Settings to accurately detect SignOutRequired!
        Set-WinUILanguageOverride -Language $effectiveTag -ErrorAction Stop
        $res.ui_lang_applied = $true
    } catch {
        $res.warnings += ("Set-DisplayLanguage(" + $TargetUILang + ") failed: " + $_.Exception.Message)
    }
}

$json = $res | ConvertTo-Json -Depth 4 -Compress
if (-not [string]::IsNullOrWhiteSpace($ResultPath)) {
    [System.IO.File]::WriteAllText($ResultPath, $json, [System.Text.UTF8Encoding]::new($false))
} else {
    Write-Output $json
}
`

type userEnvPSResult struct {
	CultureApplied bool     `json:"culture_applied"`
	GeoIDApplied   bool     `json:"geoid_applied"`
	UILangApplied  bool     `json:"ui_lang_applied"`
	PrimaryLang    string   `json:"primary_lang"`
	IMECount       int      `json:"ime_count"`
	Warnings       []string `json:"warnings"`
}

// applyUserEnvSettings applies Culture, GeoID/GeoName, and Windows Display Language in the current non-elevated HKCU session
// via a single hidden PowerShell call, strictly preserving all third-party IMEs.
func applyUserEnvSettings(ctx context.Context, culture string, geoID int, targetUILang string) ([]string, []string) {
	applied := []string{}
	warnings := []string{}

	culture = strings.TrimSpace(culture)
	targetUILang = strings.TrimSpace(targetUILang)
	if culture == "" && geoID <= 0 && targetUILang == "" {
		return applied, warnings
	}

	stamp := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	scriptPath := filepath.Join(os.TempDir(), "cairn-user-env-"+stamp+".ps1")
	resPath := filepath.Join(os.TempDir(), "cairn-user-res-"+stamp+".json")
	defer os.Remove(scriptPath)
	defer os.Remove(resPath)

	// Prepend UTF-8 BOM so Windows PowerShell 5.1 always parses as UTF-8 regardless of system codepage.
	bomScript := append([]byte{0xEF, 0xBB, 0xBF}, []byte(userEnvApplyScriptPS1)...)
	if err := os.WriteFile(scriptPath, bomScript, 0600); err != nil {
		warnings = append(warnings, fmt.Sprintf("创建用户态环境脚本失败：%v", err))
		return applied, warnings
	}

	psCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	args := []string{
		"-NoProfile",
		"-NonInteractive",
		"-ExecutionPolicy", "Bypass",
		"-File", scriptPath,
		"-TargetCulture", culture,
		"-TargetGeoID", strconv.Itoa(geoID),
		"-TargetUILang", targetUILang,
		"-ResultPath", resPath,
	}
	out, runErr := runHiddenCmd(psCtx, "powershell.exe", args...)

	rawRes, readErr := os.ReadFile(resPath)
	if readErr != nil {
		if runErr != nil {
			warnings = append(warnings, fmt.Sprintf("执行用户态区域/语言设置失败：%v (%s)", runErr, out))
		} else {
			warnings = append(warnings, fmt.Sprintf("读取用户态区域/语言执行回执失败：%v", readErr))
		}
		return applied, warnings
	}

	var psRes userEnvPSResult
	if err := json.Unmarshal(stripUTF8BOM(rawRes), &psRes); err != nil {
		warnings = append(warnings, fmt.Sprintf("解析用户态区域/语言回执失败：%v", err))
		return applied, warnings
	}

	if psRes.CultureApplied {
		applied = append(applied, fmt.Sprintf("区域格式已完整设为 %s", culture))
	}
	if psRes.GeoIDApplied {
		applied = append(applied, fmt.Sprintf("国家/地区（HomeLocation）已设为 GeoID %d", geoID))
	}
	if psRes.UILangApplied {
		applied = append(applied, fmt.Sprintf("Windows 系统显示语言已设为 %s（保留原有 %d 项输入法配置）", targetUILang, psRes.IMECount))
	}
	for _, w := range psRes.Warnings {
		if strings.TrimSpace(w) != "" {
			warnings = append(warnings, w)
		}
	}

	broadcastIntlSettingChange()
	return applied, warnings
}

func broadcastIntlSettingChange() {
	intlPtr, _ := syscall.UTF16PtrFromString("intl")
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

// OpenWindowsLanguageSettings opens the native Windows Time & Language -> Language & Region page.
func OpenWindowsLanguageSettings() {
	OpenURLInBrowser("ms-settings:regionlanguage")
}

// TriggerWindowsSignOut logs out the current interactive Windows session so display language changes take global effect.
// ONLY invoked when the user explicitly clicks the dedicated sign-out button and confirms.
func TriggerWindowsSignOut() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runHiddenCmd(ctx, "shutdown.exe", "/l")
	if err != nil {
		if out != "" {
			return fmt.Errorf("%s (%v)", out, err)
		}
		return err
	}
	return nil
}

// ApplyEnvSystemSpec executes privileged system-level changes (tzutil, tzautoupdate, location policy, IPv6).
// Must be invoked when the process is elevated (either already admin or inside the --apply-env-system worker).
func ApplyEnvSystemSpec(ctx context.Context, spec EnvSystemApplySpec) EnvSystemApplyResult {
	res := EnvSystemApplyResult{
		OK:       true,
		Applied:  []string{},
		Warnings: []string{},
		Elevated: IsProcessElevated(),
	}
	if !res.Elevated {
		res.OK = false
		res.Error = "缺少管理员权限，无法修改系统时区与系统级策略"
		return res
	}

	// 1. Toggle tzautoupdate service so Windows won't override manual timezone.
	if spec.DisableAutoTimezone {
		if err := regWriteDword(hkeyLocalMachine, regSubkeyTZAutoSvc, "Start", 4); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("关闭自动时区注册表失败：%v", err))
		} else {
			_, _ = runHiddenCmd(ctx, "sc", "stop", "tzautoupdate")
			res.Applied = append(res.Applied, "已关闭系统自动时区（tzautoupdate）")
		}
	} else {
		if err := regWriteDword(hkeyLocalMachine, regSubkeyTZAutoSvc, "Start", 3); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("恢复自动时区注册表失败：%v", err))
		} else {
			_, _ = runHiddenCmd(ctx, "sc", "start", "tzautoupdate")
			res.Applied = append(res.Applied, "已恢复系统自动时区（tzautoupdate）")
		}
	}

	// 2. Apply Windows TimeZone via tzutil /s.
	if strings.TrimSpace(spec.Timezone) != "" {
		out, err := runHiddenCmd(ctx, "tzutil", "/s", strings.TrimSpace(spec.Timezone))
		if err != nil {
			res.OK = false
			if out != "" {
				res.Error = fmt.Sprintf("切换时区失败（%s）：%s", spec.Timezone, out)
			} else {
				res.Error = fmt.Sprintf("切换时区失败（%s）：%v", spec.Timezone, err)
			}
		} else {
			res.Applied = append(res.Applied, fmt.Sprintf("系统时区已设为 %s", spec.Timezone))
		}
	}

	// 3. System location ConsentStore policy.
	locVal := "Allow"
	locLabel := "已恢复系统定位权限"
	if spec.DisableLocation {
		locVal = "Deny"
		locLabel = "已关闭系统定位权限"
	}
	if err := regWriteString(hkeyLocalMachine, regSubkeyLocation, "Value", locVal); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("设置系统定位策略失败：%v", err))
	} else {
		res.Applied = append(res.Applied, locLabel)
	}

	// 4. Toggle IPv6 adapter binding (without disconnecting Wi-Fi or modifying routes/proxies).
	psCmd := "Enable-NetAdapterBinding -Name '*' -ComponentID ms_tcpip6 -ErrorAction SilentlyContinue"
	ipv6Label := "已恢复网卡 IPv6 绑定"
	if spec.DisableIPv6 {
		psCmd = "Disable-NetAdapterBinding -Name '*' -ComponentID ms_tcpip6 -ErrorAction SilentlyContinue"
		ipv6Label = "已关闭网卡 IPv6 绑定"
	}
	psCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := runHiddenCmd(psCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", psCmd); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("调整 IPv6 绑定出现警告（不影响继续）：%v", err))
	} else {
		res.Applied = append(res.Applied, ipv6Label)
	}

	return res
}

// applyEnvSystemWithElevation applies system-level settings directly if elevated,
// otherwise triggers a one-shot UAC runas self-elevation (--apply-env-system) and reads back JSON.
func applyEnvSystemWithElevation(ctx context.Context, spec EnvSystemApplySpec) EnvSystemApplyResult {
	if IsProcessElevated() {
		return ApplyEnvSystemSpec(ctx, spec)
	}

	selfExe, err := os.Executable()
	if err != nil {
		return EnvSystemApplyResult{
			OK:    false,
			Error: fmt.Sprintf("无法定位当前程序路径：%v", err),
		}
	}

	stamp := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	specPath := filepath.Join(os.TempDir(), "cairn-env-spec-"+stamp+".json")
	resPath := filepath.Join(os.TempDir(), "cairn-env-res-"+stamp+".json")
	defer os.Remove(specPath)
	defer os.Remove(resPath)

	specBytes, err := json.Marshal(spec)
	if err != nil {
		return EnvSystemApplyResult{OK: false, Error: err.Error()}
	}
	if err := os.WriteFile(specPath, specBytes, 0600); err != nil {
		return EnvSystemApplyResult{OK: false, Error: fmt.Sprintf("写入提权任务文件失败：%v", err)}
	}

	params := fmt.Sprintf(`--apply-env-system "%s" --apply-env-result "%s"`, specPath, resPath)
	verbPtr, _ := syscall.UTF16PtrFromString("runas")
	filePtr, _ := syscall.UTF16PtrFromString(selfExe)
	paramPtr, _ := syscall.UTF16PtrFromString(params)

	sei := shellExecuteInfoW{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:        seeMaskNoCloseProcess,
		LpVerb:       verbPtr,
		LpFile:       filePtr,
		LpParameters: paramPtr,
		NShow:        swHide,
	}

	r0, _, lastErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if r0 == 0 {
		if lastErr == errCancelled {
			return EnvSystemApplyResult{
				OK:        false,
				Cancelled: true,
				Error:     "用户取消了管理员权限授权（UAC），系统级设置未修改",
			}
		}
		return EnvSystemApplyResult{
			OK:    false,
			Error: fmt.Sprintf("拉起管理员权限子进程失败：%v", lastErr),
		}
	}

	if sei.HProcess != 0 {
		_, _, _ = procWaitForSingleObject.Call(sei.HProcess, 35000)
		_, _, _ = procCloseHandle.Call(sei.HProcess)
	}

	raw, err := os.ReadFile(resPath)
	if err != nil {
		return EnvSystemApplyResult{
			OK:    false,
			Error: fmt.Sprintf("管理员提权子进程未返回结果文件：%v", err),
		}
	}
	var res EnvSystemApplyResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return EnvSystemApplyResult{
			OK:    false,
			Error: fmt.Sprintf("解析管理员提权结果失败：%v", err),
		}
	}
	return res
}

// RunApplyEnvSystemCLI is the internal entry point for --apply-env-system elevated worker processes.
func RunApplyEnvSystemCLI(specPath, resultPath string) int {
	raw, err := os.ReadFile(specPath)
	var res EnvSystemApplyResult
	if err != nil {
		res = EnvSystemApplyResult{
			OK:    false,
			Error: fmt.Sprintf("读取系统任务配置失败：%v", err),
		}
	} else {
		var spec EnvSystemApplySpec
		if unmarshalErr := json.Unmarshal(raw, &spec); unmarshalErr != nil {
			res = EnvSystemApplyResult{
				OK:    false,
				Error: fmt.Sprintf("解析系统任务配置失败：%v", unmarshalErr),
			}
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			res = ApplyEnvSystemSpec(ctx, spec)
		}
	}

	outBytes, _ := json.MarshalIndent(res, "", "  ")
	if strings.TrimSpace(resultPath) != "" {
		_ = os.WriteFile(resultPath, outBytes, 0600)
	} else {
		_, _ = os.Stdout.Write(append(outBytes, '\n'))
	}
	if !res.OK {
		return 1
	}
	return 0
}
