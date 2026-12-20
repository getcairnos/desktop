//go:build windows

package main

import (
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	modUser32               = syscall.NewLazyDLL("user32.dll")
	procRegisterClassExW    = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW     = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow       = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW      = modUser32.NewProc("DefWindowProcW")
	procGetMessageW         = modUser32.NewProc("GetMessageW")
	procTranslateMessage    = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW    = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage     = modUser32.NewProc("PostQuitMessage")
	procPostMessageW        = modUser32.NewProc("PostMessageW")
	procFindWindowW         = modUser32.NewProc("FindWindowW")
	procCreatePopupMenu     = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW         = modUser32.NewProc("AppendMenuW")
	procDestroyMenu         = modUser32.NewProc("DestroyMenu")
	procTrackPopupMenu      = modUser32.NewProc("TrackPopupMenu")
	procGetCursorPos        = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow = modUser32.NewProc("SetForegroundWindow")
	procRegisterWindowMsgW  = modUser32.NewProc("RegisterWindowMessageW")

	procGetModuleHandleW  = modKernel32.NewProc("GetModuleHandleW")
	procShellNotifyIconW  = modShell32.NewProc("Shell_NotifyIconW")
)

const (
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmCommand         = 0x0111
	wmLButtonDblClk  = 0x0203
	wmRButtonUp      = 0x0205
	wmPowerBroadcast = 0x0218
	wmContextMenu    = 0x007B
	wmApp            = 0x8000

	pbtAPMSuspend         = 0x0004
	pbtAPMResumeSuspend   = 0x0007
	pbtAPMResumeAutomatic = 0x0012

	wmTrayCallback = wmApp + 1
	wmCairnWake    = wmApp + 2
	wmCairnUpdate  = wmApp + 3
	wmCairnQuit    = wmApp + 4

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo = 0x00000001

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	mfGrayed    = 0x00000001
	mfDisabled  = 0x00000002
	mfChecked   = 0x00000008
	mfPopup     = 0x00000010

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmReturnCmd   = 0x0100

	menuIDOpenPanel        = 1001
	menuIDQuickPair        = 1002
	menuIDSyncMcp          = 1003
	menuIDAutoStart        = 1004
	menuIDOpenRouter       = 1005
	menuIDExit             = 1006
	menuIDEnvDomestic      = 1007
	menuIDEnvOverseasStd   = 1008
	menuIDEnvOverseasDeep  = 1009
	menuIDMuteNotif        = 1010
	menuIDRoamingSvcToggle = 1011
	menuIDSplitAIFocus     = 1012
	menuIDSplitAllOverseas = 1013
	menuIDQuickDiag        = 1014
	menuIDOpenAIDrawer     = 1015

	menuIDRouterBase = 1100
	menuIDRouterMax  = 1109
)

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type notifyIconDataW struct {
	CbSize           uint32
	Hwnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type TrayVisualState struct {
	Connected               bool
	Alert                   bool
	Pairing                 bool
	StatusLine              string
	Tooltip                 string
	RouterIP                string
	AutoStart               bool
	MuteNotifications       bool
	SavedRouters            []TrayRouterItem
	RoamingSplitMode        string
	RoamingServiceInstalled bool
	RoamingServiceRunning   bool
	BalloonTitle            string
	BalloonBody             string
}

type TrayCallbacks struct {
	GetVisualState         func() TrayVisualState
	OnOpenPanel            func()
	OnOpenAIDrawer         func()
	OnQuickDiag            func()
	OnSwitchRouter         func(routerID string)
	OnSetSplitMode         func(mode string)
	OnQuickPair            func()
	OnSyncMcp              func()
	OnSyncEnv              func(mode EnvSyncMode)
	OnToggleMute           func()
	OnToggleAuto           func()
	OnToggleRoamingService func(running bool)
	OnOpenRouter           func()
	OnPowerSuspend         func(reason string)
	OnPowerResume          func()
	OnExit                 func()
}

type TrayManager struct {
	mu          sync.Mutex
	hwnd        uintptr
	iconGreen   uintptr
	iconRed     uintptr
	iconGrey    uintptr
	iconAmber   uintptr
	taskbarMsg  uint32
	cb          TrayCallbacks
	pendingBall struct {
		title string
		body  string
	}
}

var globalTray *TrayManager

func NewTrayManager(cb TrayCallbacks) *TrayManager {
	t := &TrayManager{
		cb: cb,
	}
	globalTray = t
	return t
}

func (t *TrayManager) RequestUpdate(balloonTitle, balloonBody string) {
	t.mu.Lock()
	hwnd := t.hwnd
	if balloonTitle != "" || balloonBody != "" {
		t.pendingBall.title = balloonTitle
		t.pendingBall.body = balloonBody
	}
	t.mu.Unlock()

	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmCairnUpdate, 0, 0)
	}
}

func (t *TrayManager) RequestQuit() {
	t.mu.Lock()
	hwnd := t.hwnd
	t.mu.Unlock()

	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmCairnQuit, 0, 0)
	}
}

// Run starts the Win32 message loop on the calling goroutine (should be main goroutine).
func (t *TrayManager) Run() error {
	hInst, _, _ := procGetModuleHandleW.Call(0)

	// Solid-color status orbs: emerald green (connected), alert red (Fail-Closed / link-down guard),
	// warm amber (pairing / connecting / needs attention), slate grey (offline).
	t.iconGreen = createStatusIcon(16, 185, 129, 5, 150, 105)
	t.iconRed = createStatusIcon(239, 68, 68, 185, 28, 28)
	t.iconGrey = createStatusIcon(148, 163, 184, 100, 116, 139)
	t.iconAmber = createStatusIcon(245, 158, 11, 217, 119, 6)
	defer func() {
		destroyIcon(t.iconGreen)
		destroyIcon(t.iconRed)
		destroyIcon(t.iconGrey)
		destroyIcon(t.iconAmber)
	}()

	taskbarStr, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	msgID, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(taskbarStr)))
	t.taskbarMsg = uint32(msgID)

	classPtr, _ := syscall.UTF16PtrFromString(trayWndClassName)
	titlePtr, _ := syscall.UTF16PtrFromString(AppNameCN)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   syscall.NewCallback(trayWndProc),
		HInstance:     hInst,
		LpszClassName: classPtr,
	}
	_, _, _ = procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	hwnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		0,
		0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return err
	}

	t.mu.Lock()
	t.hwnd = hwnd
	t.mu.Unlock()

	t.addIcon()
	t.applyVisualUpdate()

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	t.deleteIcon()
	return nil
}

func (t *TrayManager) pickIcon(st TrayVisualState) uintptr {
	if st.Alert {
		return t.iconRed
	}
	if st.Connected {
		return t.iconGreen
	}
	if st.Pairing {
		return t.iconAmber
	}
	return t.iconGrey
}

func copyUTF16Fixed(dst []uint16, s string) {
	for i := range dst {
		dst[i] = 0
	}
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	n := len(u16)
	if n > len(dst) {
		n = len(dst) - 1
	}
	copy(dst[:n], u16[:n])
	dst[len(dst)-1] = 0
}

func (t *TrayManager) addIcon() {
	st := t.cb.GetVisualState()
	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		Hwnd:             t.hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            t.pickIcon(st),
	}
	copyUTF16Fixed(nid.SzTip[:], st.Tooltip)
	_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayManager) deleteIcon() {
	nid := notifyIconDataW{
		CbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		Hwnd:   t.hwnd,
		UID:    1,
	}
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayManager) applyVisualUpdate() {
	st := t.cb.GetVisualState()

	t.mu.Lock()
	bTitle := t.pendingBall.title
	bBody := t.pendingBall.body
	t.pendingBall.title = ""
	t.pendingBall.body = ""
	t.mu.Unlock()

	nid := notifyIconDataW{
		CbSize: uint32(unsafe.Sizeof(notifyIconDataW{})),
		Hwnd:   t.hwnd,
		UID:    1,
		UFlags: nifIcon | nifTip,
		HIcon:  t.pickIcon(st),
	}
	copyUTF16Fixed(nid.SzTip[:], st.Tooltip)

	if bTitle != "" || bBody != "" {
		nid.UFlags |= nifInfo
		nid.DwInfoFlags = niifInfo
		if bTitle == "" {
			bTitle = AppNameCN
		}
		copyUTF16Fixed(nid.SzInfoTitle[:], bTitle)
		copyUTF16Fixed(nid.SzInfo[:], bBody)
	}

	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func appendMenuItem(hMenu uintptr, flags uint32, id uintptr, text string) {
	if flags&mfSeparator != 0 {
		_, _, _ = procAppendMenuW.Call(hMenu, uintptr(mfSeparator), 0, 0)
		return
	}
	ptr, _ := syscall.UTF16PtrFromString(text)
	_, _, _ = procAppendMenuW.Call(hMenu, uintptr(flags), id, uintptr(unsafe.Pointer(ptr)))
}

func formatTrayRouterMenuLabel(item TrayRouterItem) string {
	name := strings.TrimSpace(item.Name)
	ip := strings.TrimSpace(item.RouterIP)
	if name == "" {
		name = ip
	}
	if name == "" {
		name = item.ID
	}
	if ip != "" && !strings.Contains(name, ip) {
		return "切换路由器：" + name + " (" + ip + ")"
	}
	return "切换路由器：" + name
}

func resolveTrayRouterMenuCmd(cmd uintptr, routers []TrayRouterItem) (TrayRouterItem, bool) {
	if cmd < menuIDRouterBase || cmd > menuIDRouterMax {
		return TrayRouterItem{}, false
	}
	idx := int(cmd - menuIDRouterBase)
	if idx < 0 || idx >= len(routers) || idx >= maxTraySavedRouters {
		return TrayRouterItem{}, false
	}
	return routers[idx], true
}

func formatTrayStatusHeader(st TrayVisualState) string {
	header := strings.TrimSpace(st.StatusLine)
	if header == "" {
		if st.Connected {
			return "● 已连接"
		}
		return "○ 未连接"
	}
	return header
}

func formatTrayOpenRouterLabel() string {
	return "打开路由器后台"
}

func (t *TrayManager) showContextMenu() {
	st := t.cb.GetVisualState()
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	appendMenuItem(hMenu, mfString|mfGrayed|mfDisabled, 0, formatTrayStatusHeader(st))
	appendMenuItem(hMenu, mfSeparator, 0, "")
	appendMenuItem(hMenu, mfString, menuIDOpenPanel, "打开主面板")
	appendMenuItem(hMenu, mfString, menuIDOpenAIDrawer, "AI 诊断")
	appendMenuItem(hMenu, mfString, menuIDQuickDiag, "一键本机体检")
	if !st.Connected {
		appendMenuItem(hMenu, mfString, menuIDQuickPair, "一键连接路由器")
	}

	shownRouters := st.SavedRouters
	if len(shownRouters) > maxTraySavedRouters {
		shownRouters = shownRouters[:maxTraySavedRouters]
	}

	// Build collapsed "更多工具" submenu (DestroyMenu on parent hMenu recursively frees hMoreMenu).
	hMoreMenu, _, _ := procCreatePopupMenu.Call()
	if hMoreMenu != 0 {
		splitMode := NormalizeRoamingSplitMode(st.RoamingSplitMode)
		aiFocusFlags := uint32(mfString)
		if splitMode == RoamingSplitModeAIFocus {
			aiFocusFlags |= mfChecked
		}
		appendMenuItem(hMoreMenu, aiFocusFlags, menuIDSplitAIFocus, "AI 专注护航")

		allOverseasFlags := uint32(mfString)
		if splitMode == RoamingSplitModeAllOverseas {
			allOverseasFlags |= mfChecked
		}
		appendMenuItem(hMoreMenu, allOverseasFlags, menuIDSplitAllOverseas, "全海外回连")

		roamSvcFlags := uint32(mfString)
		roamSvcLabel := "开启出差防抢跑护航服务"
		if st.RoamingServiceRunning {
			roamSvcFlags |= mfChecked
			roamSvcLabel = "出差防抢跑护航服务（运行中 · 点击停用）"
		} else if st.RoamingServiceInstalled {
			roamSvcLabel = "重新启动出差防抢跑护航服务"
		}
		appendMenuItem(hMoreMenu, roamSvcFlags, menuIDRoamingSvcToggle, roamSvcLabel)

		if len(shownRouters) > 1 {
			appendMenuItem(hMoreMenu, mfSeparator, 0, "")
			for i, r := range shownRouters {
				rFlags := uint32(mfString)
				if r.Active {
					rFlags |= mfChecked
				}
				appendMenuItem(hMoreMenu, rFlags, uintptr(menuIDRouterBase+i), formatTrayRouterMenuLabel(r))
			}
		}

		appendMenuItem(hMoreMenu, mfSeparator, 0, "")
		appendMenuItem(hMoreMenu, mfString, menuIDSyncMcp, "同步本机 AI 工具 MCP")

		muteFlags := uint32(mfString)
		if st.MuteNotifications {
			muteFlags |= mfChecked
		}
		appendMenuItem(hMoreMenu, muteFlags, menuIDMuteNotif, "免打扰模式")

		appendMenuItem(hMoreMenu, mfSeparator, 0, "")
		appendMenuItem(hMoreMenu, mfString, menuIDEnvDomestic, "切回国内办公环境（北京时间+中文）")
		appendMenuItem(hMoreMenu, mfString, menuIDEnvOverseasStd, "对齐海外标准环境（同步时区·保中文）")
		appendMenuItem(hMoreMenu, mfString, menuIDEnvOverseasDeep, "对齐海外深度环境（同步时区+系统语言）")

		if verLabel := FormatAppVersionDisplay(); verLabel != "" {
			appendMenuItem(hMoreMenu, mfSeparator, 0, "")
			appendMenuItem(hMoreMenu, mfString|mfGrayed|mfDisabled, 0, "版本 "+verLabel)
		}

		appendMenuItem(hMenu, mfSeparator, 0, "")
		appendMenuItem(hMenu, mfString|mfPopup, hMoreMenu, "更多工具")
	}

	appendMenuItem(hMenu, mfSeparator, 0, "")

	autoFlags := uint32(mfString)
	if st.AutoStart {
		autoFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoFlags, menuIDAutoStart, "开机自动启动")

	appendMenuItem(hMenu, mfString, menuIDOpenRouter, formatTrayOpenRouterLabel())
	appendMenuItem(hMenu, mfString, menuIDExit, "退出")

	var pt winPoint
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(t.hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		uintptr(tpmRightButton|tpmBottomAlign|tpmReturnCmd),
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		t.hwnd,
		0,
	)
	_, _, _ = procPostMessageW.Call(t.hwnd, wmNull, 0, 0)

	if targetRouter, ok := resolveTrayRouterMenuCmd(cmd, shownRouters); ok {
		if t.cb.OnSwitchRouter != nil {
			go t.cb.OnSwitchRouter(targetRouter.ID)
		}
		return
	}

	switch cmd {
	case menuIDOpenPanel:
		if t.cb.OnOpenPanel != nil {
			go t.cb.OnOpenPanel()
		}
	case menuIDOpenAIDrawer:
		if t.cb.OnOpenAIDrawer != nil {
			go t.cb.OnOpenAIDrawer()
		}
	case menuIDQuickDiag:
		if t.cb.OnQuickDiag != nil {
			go t.cb.OnQuickDiag()
		}
	case menuIDSplitAIFocus:
		if t.cb.OnSetSplitMode != nil {
			go t.cb.OnSetSplitMode(RoamingSplitModeAIFocus)
		}
	case menuIDSplitAllOverseas:
		if t.cb.OnSetSplitMode != nil {
			go t.cb.OnSetSplitMode(RoamingSplitModeAllOverseas)
		}
	case menuIDRoamingSvcToggle:
		if t.cb.OnToggleRoamingService != nil {
			go t.cb.OnToggleRoamingService(st.RoamingServiceRunning)
		}
	case menuIDQuickPair:
		if t.cb.OnQuickPair != nil {
			go t.cb.OnQuickPair()
		}
	case menuIDSyncMcp:
		if t.cb.OnSyncMcp != nil {
			go t.cb.OnSyncMcp()
		}
	case menuIDEnvDomestic:
		if t.cb.OnSyncEnv != nil {
			go t.cb.OnSyncEnv(EnvModeDomestic)
		}
	case menuIDEnvOverseasStd:
		if t.cb.OnSyncEnv != nil {
			go t.cb.OnSyncEnv(EnvModeOverseasStandard)
		}
	case menuIDEnvOverseasDeep:
		if t.cb.OnSyncEnv != nil {
			go t.cb.OnSyncEnv(EnvModeOverseasDeep)
		}
	case menuIDMuteNotif:
		if t.cb.OnToggleMute != nil {
			go t.cb.OnToggleMute()
		}
	case menuIDAutoStart:
		if t.cb.OnToggleAuto != nil {
			go t.cb.OnToggleAuto()
		}
	case menuIDOpenRouter:
		if t.cb.OnOpenRouter != nil {
			go t.cb.OnOpenRouter()
		}
	case menuIDExit:
		if t.cb.OnExit != nil {
			go t.cb.OnExit()
		}
		_, _, _ = procDestroyWindow.Call(t.hwnd)
	}
}

func trayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	t := globalTray
	if t != nil {
		if t.taskbarMsg != 0 && msg == t.taskbarMsg {
			t.addIcon()
			return 0
		}
		switch msg {
		case wmTrayCallback:
			switch uint32(lParam & 0xFFFF) {
			case wmLButtonDblClk:
				if t.cb.OnOpenPanel != nil {
					go t.cb.OnOpenPanel()
				}
				return 0
			case wmRButtonUp, wmContextMenu:
				t.showContextMenu()
				return 0
			}
		case wmCairnWake:
			if t.cb.OnOpenPanel != nil {
				go t.cb.OnOpenPanel()
			}
			return 0
		case wmCairnUpdate:
			t.applyVisualUpdate()
			return 0
		case wmPowerBroadcast:
			switch uint32(wParam) {
			case pbtAPMSuspend:
				if t.cb.OnPowerSuspend != nil {
					t.cb.OnPowerSuspend("suspend")
				}
			case pbtAPMResumeSuspend, pbtAPMResumeAutomatic:
				if t.cb.OnPowerResume != nil {
					go t.cb.OnPowerResume()
				}
			}
			return 1
		case wmQueryEndSession:
			if t.cb.OnPowerSuspend != nil {
				t.cb.OnPowerSuspend("shutdown")
			}
			return 1
		case wmEndSession:
			if wParam == 0 && t.cb.OnPowerResume != nil {
				go t.cb.OnPowerResume()
			}
			return 0
		case wmCairnQuit:
			_, _, _ = procDestroyWindow.Call(hwnd)
			return 0
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}
