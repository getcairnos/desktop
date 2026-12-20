//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procStartServiceCtrlDispatcherW   = modAdvapi32.NewProc("StartServiceCtrlDispatcherW")
	procRegisterServiceCtrlHandlerExW = modAdvapi32.NewProc("RegisterServiceCtrlHandlerExW")
	procSetServiceStatus              = modAdvapi32.NewProc("SetServiceStatus")
	procOpenSCManagerW                = modAdvapi32.NewProc("OpenSCManagerW")
	procOpenServiceW                  = modAdvapi32.NewProc("OpenServiceW")
	procQueryServiceStatus            = modAdvapi32.NewProc("QueryServiceStatus")
	procQueryServiceConfigW           = modAdvapi32.NewProc("QueryServiceConfigW")
	procCloseServiceHandle            = modAdvapi32.NewProc("CloseServiceHandle")
)

const (
	winServiceOwnProcess        = 0x00000010
	winServiceStopped           = 0x00000001
	winServiceStartPending      = 0x00000002
	winServiceStopPending       = 0x00000003
	winServiceRunning           = 0x00000004
	winServiceAcceptStop        = 0x00000001
	winServiceAcceptShutdown    = 0x00000004
	winServiceAcceptPowerEvent  = 0x00000040
	winServiceControlStop       = 0x00000001
	winServiceControlInterrogat = 0x00000004
	winServiceControlShutdown   = 0x00000005
	winServiceControlPowerEvent = 0x0000000D
	winErrorCallNotImplemented  = 120

	winSCManagerConnect   = 0x0001
	winServiceQueryConfig = 0x0001
	winServiceQueryStatus = 0x0004

	winServiceAutoStart   = 0x00000002
	winServiceDemandStart = 0x00000003
	winServiceDisabled    = 0x00000004
)

type winQueryServiceConfigW struct {
	ServiceType      uint32
	StartType        uint32
	ErrorControl     uint32
	BinaryPathName   *uint16
	LoadOrderGroup   *uint16
	TagId            uint32
	Dependencies     *uint16
	ServiceStartName *uint16
	DisplayName      *uint16
}

type winServiceTableEntryW struct {
	ServiceName *uint16
	ServiceProc uintptr
}

type winServiceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

var (
	roamingSvcStopOnce sync.Once
	roamingSvcStopCh   chan struct{}
	roamingSvcHandle   uintptr
	roamingSvcSrvMu    sync.RWMutex
	roamingSvcActive   *RoamingServiceServer
)

func setRoamingSvcState(state, accepted, win32ExitCode, waitHint uint32) {
	if roamingSvcHandle == 0 {
		return
	}
	st := winServiceStatus{
		ServiceType:      winServiceOwnProcess,
		CurrentState:     state,
		ControlsAccepted: accepted,
		Win32ExitCode:    win32ExitCode,
		WaitHint:         waitHint,
	}
	_, _, _ = procSetServiceStatus.Call(roamingSvcHandle, uintptr(unsafe.Pointer(&st)))
}

func roamingSvcCtrlHandler(control, eventType, eventData, ctx uintptr) uintptr {
	switch uint32(control) {
	case winServiceControlStop, winServiceControlShutdown:
		setRoamingSvcState(winServiceStopPending, 0, 0, 5000)
		roamingSvcStopOnce.Do(func() {
			if roamingSvcStopCh != nil {
				close(roamingSvcStopCh)
			}
		})
		return 0
	case winServiceControlInterrogat:
		return 0
	case winServiceControlPowerEvent:
		roamingSvcSrvMu.RLock()
		srv := roamingSvcActive
		roamingSvcSrvMu.RUnlock()
		if srv != nil {
			// PBT_APMSUSPEND runs synchronously (bounded to 800ms) so WFP Fail-Closed lock
			// is armed BEFORE Windows enters sleep; wake events dispatch asynchronously.
			dispatchPowerEvent(srv, uint32(eventType), defaultSuspendPowerEventTimeout)
		}
		return 0
	default:
		return winErrorCallNotImplemented
	}
}

func roamingSvcMain(argc uint32, argv uintptr) uintptr {
	namePtr, err := syscall.UTF16PtrFromString(RoamingServiceName)
	if err != nil {
		return 0
	}
	handlerCb := syscall.NewCallback(roamingSvcCtrlHandler)
	h, _, _ := procRegisterServiceCtrlHandlerExW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		handlerCb,
		0,
	)
	if h == 0 {
		return 0
	}
	roamingSvcHandle = h
	roamingSvcStopCh = make(chan struct{})
	roamingSvcStopOnce = sync.Once{}

	setRoamingSvcState(winServiceStartPending, 0, 0, 5000)

	srv := NewRoamingServiceServer(RoamingServiceListenAddr, GetRoamingServiceTokenPath())
	if err := srv.Start(); err != nil {
		_ = CleanupOrphanedWFPRules()
		setRoamingSvcState(winServiceStopped, 0, 1, 0)
		return 0
	}

	roamingSvcSrvMu.Lock()
	roamingSvcActive = srv
	roamingSvcSrvMu.Unlock()

	defer func() {
		roamingSvcSrvMu.Lock()
		roamingSvcActive = nil
		roamingSvcSrvMu.Unlock()
		srv.Stop()
		_ = CleanupOrphanedWFPRules()
	}()

	setRoamingSvcState(winServiceRunning, winServiceAcceptStop|winServiceAcceptShutdown|winServiceAcceptPowerEvent, 0, 0)

	<-roamingSvcStopCh

	setRoamingSvcState(winServiceStopPending, 0, 0, 5000)
	srv.Stop()
	setRoamingSvcState(winServiceStopped, 0, 0, 0)
	return 0
}

// QueryRoamingServiceSCMStatus reads CairnRoamingSvc state, start type, and binary path from Windows SCM
// using standard non-elevated read permissions (SERVICE_QUERY_STATUS | SERVICE_QUERY_CONFIG).
func QueryRoamingServiceSCMStatus() RoamingServiceSCMStatus {
	out := RoamingServiceSCMStatus{
		State:         "not_installed",
		BinaryMatches: true,
	}
	scm, _, _ := procOpenSCManagerW.Call(0, 0, uintptr(winSCManagerConnect))
	if scm == 0 {
		if isServiceRegisteredInRegistry(RoamingServiceName) {
			out.Installed = true
			out.State = "unknown"
		}
		return out
	}
	defer procCloseServiceHandle.Call(scm)

	namePtr, err := syscall.UTF16PtrFromString(RoamingServiceName)
	if err != nil {
		return out
	}
	svc, _, _ := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(namePtr)), uintptr(winServiceQueryStatus|winServiceQueryConfig))
	if svc == 0 {
		// Fall back to status-only open if config read is restricted.
		svc, _, _ = procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(namePtr)), uintptr(winServiceQueryStatus))
	}
	if svc == 0 {
		if isServiceRegisteredInRegistry(RoamingServiceName) {
			out.Installed = true
			out.State = "unknown"
		}
		return out
	}
	defer procCloseServiceHandle.Call(svc)

	out.Installed = true
	out.State = "unknown"

	var st winServiceStatus
	if r0, _, _ := procQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st))); r0 != 0 {
		out.Win32ExitCode = st.Win32ExitCode
		switch st.CurrentState {
		case winServiceRunning:
			out.State = "running"
		case winServiceStartPending:
			out.State = "start_pending"
		case winServiceStopPending:
			out.State = "stop_pending"
		case winServiceStopped:
			out.State = "stopped"
		default:
			out.State = "unknown"
		}
	}

	var needed uint32
	_, _, _ = procQueryServiceConfigW.Call(svc, 0, 0, uintptr(unsafe.Pointer(&needed)))
	if needed > 0 && needed <= 65536 {
		buf := make([]byte, needed)
		if r0, _, _ := procQueryServiceConfigW.Call(svc, uintptr(unsafe.Pointer(&buf[0])), uintptr(needed), uintptr(unsafe.Pointer(&needed))); r0 != 0 {
			cfg := (*winQueryServiceConfigW)(unsafe.Pointer(&buf[0]))
			switch cfg.StartType {
			case winServiceAutoStart:
				out.StartType = "auto"
			case winServiceDemandStart:
				out.StartType = "demand"
			case winServiceDisabled:
				out.StartType = "disabled"
			}
			if cfg.BinaryPathName != nil {
				rawBin := utf16PtrToString(cfg.BinaryPathName)
				out.BinaryPath = extractExePathFromSCMCommand(rawBin)
				if curExe, err := os.Executable(); err == nil && strings.TrimSpace(curExe) != "" && out.BinaryPath != "" {
					if absCur, aErr := filepath.Abs(curExe); aErr == nil {
						curExe = absCur
					}
					if absBin, aErr := filepath.Abs(out.BinaryPath); aErr == nil {
						out.BinaryPath = absBin
					}
					out.BinaryMatches = strings.EqualFold(filepath.Clean(curExe), filepath.Clean(out.BinaryPath))
				}
			}
		}
	}
	return out
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var slice []uint16
	for ptr := p; *ptr != 0; ptr = (*uint16)(unsafe.Pointer(uintptr(unsafe.Pointer(ptr)) + 2)) {
		slice = append(slice, *ptr)
		if len(slice) >= 4096 {
			break
		}
	}
	return syscall.UTF16ToString(slice)
}

func extractExePathFromSCMCommand(cmd string) string {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "\"") {
		if end := strings.Index(s[1:], "\""); end >= 0 {
			return strings.TrimSpace(s[1 : 1+end])
		}
	}
	fields := strings.Fields(s)
	if len(fields) > 0 {
		return strings.TrimSpace(fields[0])
	}
	return s
}

// IsRoamingServiceInstalled checks Windows SCM (and HKLM registry fallback) with standard
// non-elevated read permissions to accurately determine whether CairnRoamingSvc is registered.
// Transient IPC timeouts on 127.0.0.1:18089 must NEVER cause an installed service to be reported as uninstalled.
func IsRoamingServiceInstalled() bool {
	if isServiceRegisteredInSCM(RoamingServiceName) {
		return true
	}
	return isServiceRegisteredInRegistry(RoamingServiceName)
}

func isServiceRegisteredInSCM(serviceName string) bool {
	scm, _, _ := procOpenSCManagerW.Call(0, 0, uintptr(winSCManagerConnect))
	if scm == 0 {
		return false
	}
	defer procCloseServiceHandle.Call(scm)

	namePtr, err := syscall.UTF16PtrFromString(serviceName)
	if err != nil {
		return false
	}
	svc, _, _ := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(namePtr)), uintptr(winServiceQueryStatus))
	if svc == 0 {
		return false
	}
	_, _, _ = procCloseServiceHandle.Call(svc)
	return true
}

func isServiceRegisteredInRegistry(serviceName string) bool {
	subkey, err := syscall.UTF16PtrFromString(`SYSTEM\CurrentControlSet\Services\` + serviceName)
	if err != nil {
		return false
	}
	var hKey syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, subkey, 0, syscall.KEY_READ, &hKey); err != nil {
		return false
	}
	_ = syscall.RegCloseKey(hKey)
	return true
}

// RunRoamingServiceSCM starts CairnRoamingSvc under Windows Service Control Manager (SCM).
func RunRoamingServiceSCM() int {
	namePtr, err := syscall.UTF16PtrFromString(RoamingServiceName)
	if err != nil {
		return 1
	}
	mainCb := syscall.NewCallback(roamingSvcMain)
	table := []winServiceTableEntryW{
		{ServiceName: namePtr, ServiceProc: mainCb},
		{ServiceName: nil, ServiceProc: 0},
	}
	r0, _, _ := procStartServiceCtrlDispatcherW.Call(uintptr(unsafe.Pointer(&table[0])))
	if r0 == 0 {
		return 1
	}
	return 0
}

func runHiddenSC(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sc.exe", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// InstallRoamingServiceDirect registers (or updates) and starts CairnRoamingSvc via sc.exe.
// Must be invoked in an elevated context.
func InstallRoamingServiceDirect() error {
	exePath, err := os.Executable()
	if err != nil || strings.TrimSpace(exePath) == "" {
		return fmt.Errorf("无法定位当前程序路径: %w", err)
	}
	if absPath, absErr := filepath.Abs(exePath); absErr == nil && strings.TrimSpace(absPath) != "" {
		exePath = absPath
	}
	binPath := fmt.Sprintf("\"%s\" --roaming-service", exePath)

	// Check if service already exists; if so, stop and reconfigure its binPath.
	if _, qErr := runHiddenSC("query", RoamingServiceName); qErr == nil {
		_, _ = runHiddenSC("stop", RoamingServiceName)
		time.Sleep(600 * time.Millisecond)
		if out, cErr := runHiddenSC("config", RoamingServiceName, "binPath=", binPath, "start=", "auto", "DisplayName=", RoamingServiceDisplayName); cErr != nil {
			return fmt.Errorf("更新服务配置失败: %v (%s)", cErr, out)
		}
	} else {
		if out, cErr := runHiddenSC("create", RoamingServiceName, "binPath=", binPath, "start=", "auto", "DisplayName=", RoamingServiceDisplayName); cErr != nil {
			return fmt.Errorf("创建系统服务失败: %v (%s)", cErr, out)
		}
	}
	_, _ = runHiddenSC("description", RoamingServiceName, RoamingServiceDescription)
	// Configure fast automatic crash/failure recovery (0.5s / 1s / 1.5s, 60s reset) so self-update hot-reloads never stall.
	_, _ = runHiddenSC("failure", RoamingServiceName, "reset=", "60", "actions=", "restart/500/restart/1000/restart/1500")
	_, _ = runHiddenSC("failureflag", RoamingServiceName, "1")

	// Record the installing user's SID in a SYSTEM+Administrators-only file so LocalSystem
	// CairnRoamingSvc can scope roaming_svc_token DACL strictly to SYSTEM, Administrators, and this user.
	if err := persistRoamingServiceOwnerSID(GetRoamingServiceTokenPath()); err != nil {
		return fmt.Errorf("初始化服务鉴权安全目录失败: %w", err)
	}

	// Best-effort stage easytier-core.exe + Packet.dll + wintun.dll into %PROGRAMDATA%\Cairn\bin
	// with strict SYSTEM+Administrators DACL so LocalSystem CairnRoamingSvc never hits a per-user %LOCALAPPDATA% 403.
	_ = stageEasyTierBinariesToProgramData(exePath)

	if out, sErr := runHiddenSC("start", RoamingServiceName); sErr != nil {
		// If already running (error 1056), treat as success.
		if !strings.Contains(out, "1056") {
			return fmt.Errorf("启动系统服务失败: %v (%s)", sErr, out)
		}
	}
	return nil
}

// UninstallRoamingServiceDirect stops and deletes CairnRoamingSvc via sc.exe,
// guarantees zero leftover WFP rules, and removes its token file.
// Must be invoked in an elevated context.
func UninstallRoamingServiceDirect() error {
	// Best-effort graceful disarm of WFP rules & stop of TUN before stopping service
	client := NewRoamingServiceClient("", "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_, _ = client.DisarmGuard(ctx)
	_, _ = client.StopTun(ctx)
	cancel()

	_, _ = runHiddenSC("stop", RoamingServiceName)
	time.Sleep(600 * time.Millisecond)

	if _, qErr := runHiddenSC("query", RoamingServiceName); qErr == nil {
		if out, dErr := runHiddenSC("delete", RoamingServiceName); dErr != nil {
			_ = CleanupOrphanedWFPRules()
			return fmt.Errorf("删除系统服务失败: %v (%s)", dErr, out)
		}
	}
	// Final elevated safeguard: remove any orphaned Cairn WFP sublayer/rules.
	_ = CleanupOrphanedWFPRules()
	tokPath := GetRoamingServiceTokenPath()
	_ = os.Remove(tokPath)
	_ = os.Remove(GetRoamingServiceOwnerSIDPath(tokPath))
	if progDataBin := GetProgramDataEasyTierBinDir(); progDataBin != "" && !isWindowsReparsePoint(progDataBin) {
		_ = os.RemoveAll(progDataBin)
	}
	return nil
}

func runSelfElevatedFlag(flagArg string) error {
	if !isAllowedRoamingServiceElevateFlag(flagArg) {
		return fmt.Errorf("拒绝执行未授权的服务提权参数")
	}
	selfExe, err := os.Executable()
	if err != nil || strings.TrimSpace(selfExe) == "" {
		return fmt.Errorf("无法定位当前程序路径：%v", err)
	}
	if absExe, absErr := filepath.Abs(selfExe); absErr == nil && strings.TrimSpace(absExe) != "" {
		selfExe = absExe
	}
	if st, statErr := os.Stat(selfExe); statErr != nil || st.IsDir() {
		return fmt.Errorf("当前程序文件不可用，请重新打开助手后重试")
	}
	verbPtr, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return fmt.Errorf("准备系统授权请求失败：%w", err)
	}
	filePtr, err := syscall.UTF16PtrFromString(selfExe)
	if err != nil {
		return fmt.Errorf("准备程序路径失败：%w", err)
	}
	paramPtr, err := syscall.UTF16PtrFromString(flagArg)
	if err != nil {
		return fmt.Errorf("准备服务参数失败：%w", err)
	}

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
			return ErrRoamingServiceElevationCancelled
		}
		return fmt.Errorf("拉起系统管理员授权失败：%v", lastErr)
	}
	if sei.HProcess != 0 {
		defer syscall.CloseHandle(syscall.Handle(sei.HProcess))
		waitEvent, waitErr := syscall.WaitForSingleObject(syscall.Handle(sei.HProcess), 25000)
		if waitEvent == syscall.WAIT_TIMEOUT {
			return fmt.Errorf("等待护航服务配置完成超时，请稍后刷新查看状态")
		}
		if waitErr != nil || waitEvent == syscall.WAIT_FAILED {
			return fmt.Errorf("等待护航服务子进程状态失败：%v", waitErr)
		}
		var exitCode uint32
		if err := syscall.GetExitCodeProcess(syscall.Handle(sei.HProcess), &exitCode); err != nil {
			return fmt.Errorf("无法确认护航服务操作结果：%w", err)
		}
		if exitCode != 0 {
			return fmt.Errorf("护航服务操作未能成功完成（退出码 %d），请重试或检查安全软件拦截", exitCode)
		}
	}
	return nil
}

// InstallRoamingServiceElevated installs and starts CairnRoamingSvc with a one-shot UAC prompt if needed.
func InstallRoamingServiceElevated() error {
	if IsProcessElevated() {
		if err := InstallRoamingServiceDirect(); err != nil {
			return err
		}
	} else {
		if err := runSelfElevatedFlag(RoamingServiceInstallFlag); err != nil {
			return err
		}
	}
	// Wait for the newly started SCM service IPC server to become reachable.
	client := NewRoamingServiceClient("", "")
	deadline := time.Now().Add(8 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
		st, err := client.Status(ctx)
		cancel()
		if err == nil && st.Running {
			return nil
		}
		lastErr = err
		time.Sleep(250 * time.Millisecond)
	}
	if lastErr != nil {
		return fmt.Errorf("护航服务已注册但尚未就绪: %v", lastErr)
	}
	return fmt.Errorf("护航服务启动超时，请稍后重试")
}

// UninstallRoamingServiceElevated stops and removes CairnRoamingSvc with a one-shot UAC prompt if needed.
func UninstallRoamingServiceElevated() error {
	if IsProcessElevated() {
		return UninstallRoamingServiceDirect()
	}
	return runSelfElevatedFlag(RoamingServiceUninstallFlag)
}
