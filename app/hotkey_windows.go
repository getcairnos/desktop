//go:build windows

package main

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"
)

const (
	// DefaultGlobalHotkey is the default system-wide shortcut to summon the assistant window.
	DefaultGlobalHotkey = "Alt+Shift+A"

	hotkeyModAlt      uint32 = 0x0001
	hotkeyModControl  uint32 = 0x0002
	hotkeyModShift    uint32 = 0x0004
	hotkeyModWin      uint32 = 0x0008
	hotkeyModNoRepeat uint32 = 0x4000

	hotkeyWinID   = 0x4341 // 'CA'
	wmHotkey      = 0x0312
	wmQuit        = 0x0012
	pmNoRemove    = 0x0000
	maxClipRunes  = 1024
)

var (
	procHotkeyRegisterHotKey     = modUser32.NewProc("RegisterHotKey")
	procHotkeyUnregisterHotKey   = modUser32.NewProc("UnregisterHotKey")
	procHotkeyGetMessageW        = modUser32.NewProc("GetMessageW")
	procHotkeyPeekMessageW       = modUser32.NewProc("PeekMessageW")
	procHotkeyPostThreadMessageW = modUser32.NewProc("PostThreadMessageW")
	procHotkeyGetCurrentThreadID = modKernel32.NewProc("GetCurrentThreadId")
)

type winHotkeyPoint struct {
	X int32
	Y int32
}

type winHotkeyMSG struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winHotkeyPoint
}

// HotkeyConfig configures the system-wide global hotkey.
type HotkeyConfig struct {
	Enabled bool   `json:"enabled"`
	Combo   string `json:"combo"`
}

// DefaultHotkeyConfig returns the default global hotkey settings.
func DefaultHotkeyConfig() HotkeyConfig {
	return HotkeyConfig{
		Enabled: true,
		Combo:   DefaultGlobalHotkey,
	}
}

// HotkeyStatus reports the live registration state of the global hotkey.
type HotkeyStatus struct {
	Enabled         bool   `json:"enabled"`
	Combo           string `json:"combo"`
	Active          bool   `json:"active"`
	Conflict        bool   `json:"conflict"`
	Message         string `json:"message,omitempty"`
	LastTriggeredAt string `json:"last_triggered_at,omitempty"`
}

// HotkeyTriggerPayload carries the privacy-minimized, DLP-sanitized context captured
// strictly at the moment the user presses the global hotkey (ADR-043).
type HotkeyTriggerPayload struct {
	TriggeredAt      string `json:"triggered_at"`
	ClipboardSnippet string `json:"clipboard_snippet,omitempty"`
	DLPHits          int    `json:"dlp_hits,omitempty"`
	EnvSummary       string `json:"env_summary,omitempty"`
}

// ParseHotkeyCombo parses a human-readable hotkey combination (such as "Alt+Shift+A",
// "Ctrl+Alt+K", or "Ctrl+Shift+F9") into Win32 modifier flags, virtual-key code, and
// canonical normalized text. Single keys without modifiers are rejected to prevent accidental triggers.
func ParseHotkeyCombo(combo string) (mods uint32, vk uint32, normalized string, err error) {
	raw := strings.TrimSpace(combo)
	if raw == "" {
		return 0, 0, "", errors.New("热键组合不能为空")
	}

	parts := strings.Split(raw, "+")
	var keyName string

	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			return 0, 0, "", fmt.Errorf("热键组合格式无效：%q", combo)
		}
		upper := strings.ToUpper(tok)
		switch upper {
		case "CTRL", "CONTROL":
			mods |= hotkeyModControl
		case "ALT":
			mods |= hotkeyModAlt
		case "SHIFT":
			mods |= hotkeyModShift
		case "WIN", "SUPER", "META":
			mods |= hotkeyModWin
		default:
			if vk != 0 {
				return 0, 0, "", fmt.Errorf("热键只能包含一个主键：%q", combo)
			}
			parsedVK, normKey, ok := parseHotkeyVirtualKey(upper)
			if !ok {
				return 0, 0, "", fmt.Errorf("不支持的热键按键：%q", tok)
			}
			vk = parsedVK
			keyName = normKey
		}
	}

	if mods == 0 {
		return 0, 0, "", errors.New("全局热键必须包含至少一个修饰键（Ctrl/Alt/Shift/Win），以防误触")
	}
	if vk == 0 {
		return 0, 0, "", errors.New("全局热键缺少主键（如 A-Z、0-9 或 F1-F12）")
	}

	ordered := make([]string, 0, 5)
	if mods&hotkeyModControl != 0 {
		ordered = append(ordered, "Ctrl")
	}
	if mods&hotkeyModAlt != 0 {
		ordered = append(ordered, "Alt")
	}
	if mods&hotkeyModShift != 0 {
		ordered = append(ordered, "Shift")
	}
	if mods&hotkeyModWin != 0 {
		ordered = append(ordered, "Win")
	}
	ordered = append(ordered, keyName)
	return mods, vk, strings.Join(ordered, "+"), nil
}

func parseHotkeyVirtualKey(upper string) (uint32, string, bool) {
	if len(upper) == 1 {
		ch := upper[0]
		if ch >= 'A' && ch <= 'Z' {
			return uint32(ch), upper, true
		}
		if ch >= '0' && ch <= '9' {
			return uint32(ch), upper, true
		}
	}
	switch upper {
	case "F1":
		return 0x70, "F1", true
	case "F2":
		return 0x71, "F2", true
	case "F3":
		return 0x72, "F3", true
	case "F4":
		return 0x73, "F4", true
	case "F5":
		return 0x74, "F5", true
	case "F6":
		return 0x75, "F6", true
	case "F7":
		return 0x76, "F7", true
	case "F8":
		return 0x77, "F8", true
	case "F9":
		return 0x78, "F9", true
	case "F10":
		return 0x79, "F10", true
	case "F11":
		return 0x7A, "F11", true
	case "F12":
		return 0x7B, "F12", true
	case "SPACE":
		return 0x20, "Space", true
	case "TAB":
		return 0x09, "Tab", true
	case "ENTER", "RETURN":
		return 0x0D, "Enter", true
	case "ESC", "ESCAPE":
		return 0x1B, "Esc", true
	default:
		return 0, "", false
	}
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 || s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}

// GlobalHotkeyManager manages a system-wide Windows global hotkey on a dedicated
// LockOSThread message loop goroutine with graceful conflict degradation.
type GlobalHotkeyManager struct {
	lifecycleMu     sync.Mutex
	mu              sync.Mutex
	cfg             HotkeyConfig
	status          HotkeyStatus
	dlp             *LocalDLPShield
	onTrigger       func(HotkeyTriggerPayload)
	onOpenWindow    func()
	readClipboardFn func() (string, error)
	envSummaryFn    func() string
	nowFn           func() time.Time
	customRegister  func(mods, vk uint32) error
	customUnreg     func()

	threadID uint32
	doneCh   chan struct{}
	running  bool
}

// NewGlobalHotkeyManager constructs a GlobalHotkeyManager with default clipboard reader and DLP shield.
func NewGlobalHotkeyManager(cfg HotkeyConfig, dlp *LocalDLPShield, onTrigger func(HotkeyTriggerPayload)) *GlobalHotkeyManager {
	if strings.TrimSpace(cfg.Combo) == "" {
		cfg.Combo = DefaultGlobalHotkey
	}
	if dlp == nil {
		dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
	}
	return &GlobalHotkeyManager{
		cfg: cfg,
		status: HotkeyStatus{
			Enabled: cfg.Enabled,
			Combo:   cfg.Combo,
		},
		dlp:             dlp,
		onTrigger:       onTrigger,
		readClipboardFn: ReadSystemClipboardText,
		nowFn:           time.Now,
	}
}

// SetOpenWindowFunc registers a callback that wakes the standalone app window (e.g. OpenPanelWindow).
func (m *GlobalHotkeyManager) SetOpenWindowFunc(fn func()) {
	m.mu.Lock()
	m.onOpenWindow = fn
	m.mu.Unlock()
}

// SetReadClipboardFunc overrides clipboard reading (primarily for unit tests).
func (m *GlobalHotkeyManager) SetReadClipboardFunc(fn func() (string, error)) {
	m.mu.Lock()
	if fn != nil {
		m.readClipboardFn = fn
	}
	m.mu.Unlock()
}

// SetEnvSummaryFunc configures a lightweight callback returning current environment summary text.
func (m *GlobalHotkeyManager) SetEnvSummaryFunc(fn func() string) {
	m.mu.Lock()
	m.envSummaryFn = fn
	m.mu.Unlock()
}

// SetRegisterFuncs overrides OS hotkey registration for deterministic testing.
func (m *GlobalHotkeyManager) SetRegisterFuncs(regFn func(mods, vk uint32) error, unregFn func()) {
	m.mu.Lock()
	m.customRegister = regFn
	m.customUnreg = unregFn
	m.mu.Unlock()
}

func (m *GlobalHotkeyManager) now() time.Time {
	if m != nil && m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

// Status returns a thread-safe snapshot of the current hotkey registration status.
func (m *GlobalHotkeyManager) Status() HotkeyStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// Start registers the configured global hotkey if enabled. On hotkey conflict it degrades
// gracefully (Conflict: true, Active: false) and never panics or returns a fatal crash error.
func (m *GlobalHotkeyManager) Start() error {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	return m.startLocked()
}

func (m *GlobalHotkeyManager) startLocked() error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	cfg := m.cfg
	customReg := m.customRegister
	m.mu.Unlock()

	if !cfg.Enabled {
		m.mu.Lock()
		m.status = HotkeyStatus{
			Enabled:         false,
			Combo:           cfg.Combo,
			Active:          false,
			Conflict:        false,
			Message:         "全局热键未启用",
			LastTriggeredAt: m.status.LastTriggeredAt,
		}
		m.mu.Unlock()
		return nil
	}

	mods, vk, normalized, err := ParseHotkeyCombo(cfg.Combo)
	if err != nil {
		m.mu.Lock()
		m.status = HotkeyStatus{
			Enabled:         true,
			Combo:           cfg.Combo,
			Active:          false,
			Conflict:        false,
			Message:         err.Error(),
			LastTriggeredAt: m.status.LastTriggeredAt,
		}
		m.mu.Unlock()
		return nil
	}

	// Custom registration hook path (used in unit tests to avoid touching real OS hotkeys).
	if customReg != nil {
		regErr := customReg(mods, vk)
		m.mu.Lock()
		defer m.mu.Unlock()
		if regErr != nil {
			m.status = HotkeyStatus{
				Enabled:         true,
				Combo:           normalized,
				Active:          false,
				Conflict:        true,
				Message:         fmt.Sprintf("热键 %s 已被其他软件占用，请在设置中更换组合键", normalized),
				LastTriggeredAt: m.status.LastTriggeredAt,
			}
			return nil
		}
		m.running = true
		m.status = HotkeyStatus{
			Enabled:         true,
			Combo:           normalized,
			Active:          true,
			Conflict:        false,
			Message:         fmt.Sprintf("全局热键 %s 已生效", normalized),
			LastTriggeredAt: m.status.LastTriggeredAt,
		}
		return nil
	}

	type regResult struct {
		tid uint32
		err error
	}
	readyCh := make(chan regResult, 1)
	doneCh := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(doneCh)

		tidRaw, _, _ := procHotkeyGetCurrentThreadID.Call()
		tid := uint32(tidRaw)

		r1, _, callErr := procHotkeyRegisterHotKey.Call(
			0,
			uintptr(hotkeyWinID),
			uintptr(mods|hotkeyModNoRepeat),
			uintptr(vk),
		)
		if r1 == 0 {
			readyCh <- regResult{tid: 0, err: callErr}
			return
		}
		defer procHotkeyUnregisterHotKey.Call(0, uintptr(hotkeyWinID))

		// Force-initialize this OS thread's Win32 message queue BEFORE signaling readyCh
		// so an immediate Stop() -> PostThreadMessageW(WM_QUIT) can never race and drop WM_QUIT.
		var msg winHotkeyMSG
		_, _, _ = procHotkeyPeekMessageW.Call(
			uintptr(unsafe.Pointer(&msg)),
			0,
			0,
			0,
			uintptr(pmNoRemove),
		)

		readyCh <- regResult{tid: tid, err: nil}

		for {
			ret, _, _ := procHotkeyGetMessageW.Call(
				uintptr(unsafe.Pointer(&msg)),
				0,
				0,
				0,
			)
			// GetMessageW returns 0 on WM_QUIT and -1 (int32) on error.
			if int32(ret) <= 0 {
				break
			}
			if msg.Message == wmHotkey && int(msg.WParam) == hotkeyWinID {
				go m.handleTrigger()
			}
		}
	}()

	res := <-readyCh
	m.mu.Lock()
	defer m.mu.Unlock()
	if res.err != nil {
		m.running = false
		m.threadID = 0
		m.doneCh = nil
		m.status = HotkeyStatus{
			Enabled:         true,
			Combo:           normalized,
			Active:          false,
			Conflict:        true,
			Message:         fmt.Sprintf("热键 %s 已被其他软件占用，请在设置中更换组合键", normalized),
			LastTriggeredAt: m.status.LastTriggeredAt,
		}
		return nil
	}

	m.running = true
	m.threadID = res.tid
	m.doneCh = doneCh
	m.cfg.Combo = normalized
	m.status = HotkeyStatus{
		Enabled:         true,
		Combo:           normalized,
		Active:          true,
		Conflict:        false,
		Message:         fmt.Sprintf("全局热键 %s 已生效", normalized),
		LastTriggeredAt: m.status.LastTriggeredAt,
	}
	return nil
}

// Stop unregisters the global hotkey and cleanly terminates the Win32 message loop goroutine.
func (m *GlobalHotkeyManager) Stop() {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
}

func (m *GlobalHotkeyManager) stopLocked() {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return
	}
	tid := m.threadID
	doneCh := m.doneCh
	customUnreg := m.customUnreg
	m.running = false
	m.threadID = 0
	m.doneCh = nil
	m.status.Active = false
	m.mu.Unlock()

	if customUnreg != nil {
		customUnreg()
		return
	}
	if tid != 0 {
		deadline := time.Now().Add(2 * time.Second)
		for {
			r1, _, _ := procHotkeyPostThreadMessageW.Call(uintptr(tid), uintptr(wmQuit), 0, 0)
			if r1 != 0 {
				break
			}
			if doneCh != nil {
				select {
				case <-doneCh:
					return
				default:
				}
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
	}
}

// UpdateConfig safely stops any active hotkey, updates configuration, and re-registers if enabled.
func (m *GlobalHotkeyManager) UpdateConfig(cfg HotkeyConfig) HotkeyStatus {
	m.lifecycleMu.Lock()
	defer m.lifecycleMu.Unlock()
	m.stopLocked()
	if strings.TrimSpace(cfg.Combo) == "" {
		cfg.Combo = DefaultGlobalHotkey
	}
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
	_ = m.startLocked()
	return m.Status()
}

// SimulateTrigger executes the exact same privacy-minimized trigger pipeline as pressing the hotkey.
func (m *GlobalHotkeyManager) SimulateTrigger() HotkeyTriggerPayload {
	return m.handleTrigger()
}

func (m *GlobalHotkeyManager) handleTrigger() HotkeyTriggerPayload {
	m.mu.Lock()
	dlp := m.dlp
	readClip := m.readClipboardFn
	envSummaryFn := m.envSummaryFn
	onOpenWindow := m.onOpenWindow
	onTrigger := m.onTrigger
	nowStr := m.now().Format(time.RFC3339)
	m.status.LastTriggeredAt = nowStr
	m.mu.Unlock()

	var snippet string
	var dlpHits int
	// ADR-043: Read clipboard ONLY upon explicit user hotkey press, then immediately sanitize via LocalDLPShield.
	if readClip != nil {
		if rawClip, err := readClip(); err == nil && strings.TrimSpace(rawClip) != "" {
			if dlp != nil {
				sanitized, _, hits := dlp.Sanitize(rawClip)
				snippet = truncateRunes(strings.TrimSpace(sanitized), maxClipRunes)
				dlpHits = hits
			} else {
				snippet = truncateRunes(strings.TrimSpace(rawClip), maxClipRunes)
			}
		}
	}

	var envSummary string
	if envSummaryFn != nil {
		envSummary = strings.TrimSpace(envSummaryFn())
	}

	payload := HotkeyTriggerPayload{
		TriggeredAt:      nowStr,
		ClipboardSnippet: snippet,
		DLPHits:          dlpHits,
		EnvSummary:       envSummary,
	}

	if onOpenWindow != nil {
		onOpenWindow()
	}
	if onTrigger != nil {
		onTrigger(payload)
	}
	return payload
}
