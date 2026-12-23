package computecore

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	CLIAutoUpdateModeOff        = "off"
	CLIAutoUpdateModeNotifyOnly = "notify_only"
	CLIAutoUpdateModeAutoIdle   = "auto_idle"

	DefaultCLIAutoUpdateWindowHour = 4 // 04:00 local time low-traffic window
	DefaultNPMMaxOldSpaceMB        = 384
)

// CLIAutoUpdateConfig controls idle-window CLI version checks, 1C1G-safe auto-updates,
// zero-token smoke verification, and automatic rollback.
type CLIAutoUpdateConfig struct {
	Mode       string   `json:"mode,omitempty"`        // "auto_idle" (default) | "notify_only" | "off"
	WindowHour int      `json:"window_hour,omitempty"` // 0..23 local hour (default 4)
	Engines    []string `json:"engines,omitempty"`     // default ["claude-cli"]
}

// NormalizeCLIAutoUpdateConfig applies safe defaults without altering explicit off/notify_only.
func NormalizeCLIAutoUpdateConfig(cfg CLIAutoUpdateConfig) CLIAutoUpdateConfig {
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case CLIAutoUpdateModeOff:
		cfg.Mode = CLIAutoUpdateModeOff
	case CLIAutoUpdateModeNotifyOnly:
		cfg.Mode = CLIAutoUpdateModeNotifyOnly
	default:
		cfg.Mode = CLIAutoUpdateModeAutoIdle
	}
	if cfg.WindowHour < 0 || cfg.WindowHour > 23 {
		cfg.WindowHour = DefaultCLIAutoUpdateWindowHour
	}
	if len(cfg.Engines) == 0 {
		cfg.Engines = []string{"claude-cli"}
	}
	return cfg
}

// CLIAutoUpdateStatus is attached to heartbeats and status views for 1:1 white-box visibility.
type CLIAutoUpdateStatus struct {
	Mode           string            `json:"mode"`
	WindowHour     int               `json:"window_hour"`
	Versions       map[string]string `json:"versions,omitempty"`
	LastCheckAt    string            `json:"last_check_at,omitempty"`
	LastAction     string            `json:"last_action,omitempty"` // "up_to_date" | "updated" | "rolled_back" | "deferred_busy" | "notify_only" | "failed"
	LastResult     string            `json:"last_result,omitempty"`
	LastEngine     string            `json:"last_engine,omitempty"`
	PreviousVer    string            `json:"previous_version,omitempty"`
	CurrentVer     string            `json:"current_version,omitempty"`
	RollbackReason string            `json:"rollback_reason,omitempty"`
}

type cliEnginePackageSpec struct {
	engineID        string
	npmPkg          string
	nativeUpdateArg []string
	requiredHelp    []string
}

var officialCLISpecs = map[string]cliEnginePackageSpec{
	"claude-cli": {
		engineID:        "claude-cli",
		npmPkg:          "@anthropic-ai/claude-code",
		nativeUpdateArg: []string{"update"},
		requiredHelp:    []string{"--output-format", "--resume", "--tools"},
	},
	"codex-cli": {
		engineID:     "codex-cli",
		npmPkg:       "@openai/codex",
		requiredHelp: []string{"exec"},
	},
	"gemini-cli": {
		engineID:     "gemini-cli",
		npmPkg:       "@google/gemini-cli",
		requiredHelp: []string{"-p"},
	},
}

var reSemver = regexp.MustCompile(`\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?`)

func extractSemver(raw string) string {
	return reSemver.FindString(strings.TrimSpace(raw))
}

// CLIUpdater performs idle-window, zero-concurrency CLI updates with 1C1G memory limits,
// zero-token smoke checks, and automatic rollback on failure. It never touches ~/.claude,
// ~/.codex, or ~/.gemini OAuth credential directories.
type CLIUpdater struct {
	mu                sync.Mutex
	cfg               CLIAutoUpdateConfig
	status            CLIAutoUpdateStatus
	lastCheckedDay    map[string]string
	inProgress        bool
	nowFn             func() time.Time
	runCmdFn          func(ctx context.Context, name string, args []string, extraEnv []string) (string, error)
	maintenanceLockFn func() (release func(), ok bool)
	onAlertFn         func(level, title, detail string)
}

func defaultRunUpdateCmd(ctx context.Context, name string, args []string, extraEnv []string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	ConfigureSubprocess(cmd)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(StripUTF8BOM(out))), err
}

// NewCLIUpdater creates a new CLIUpdater with injectable hooks for deterministic testing.
func NewCLIUpdater(cfg CLIAutoUpdateConfig, maintenanceLockFn func() (func(), bool)) *CLIUpdater {
	norm := NormalizeCLIAutoUpdateConfig(cfg)
	return &CLIUpdater{
		cfg: norm,
		status: CLIAutoUpdateStatus{
			Mode:       norm.Mode,
			WindowHour: norm.WindowHour,
			Versions:   make(map[string]string),
		},
		lastCheckedDay:    make(map[string]string),
		nowFn:             time.Now,
		runCmdFn:          defaultRunUpdateCmd,
		maintenanceLockFn: maintenanceLockFn,
	}
}

func (u *CLIUpdater) now() time.Time {
	if u != nil && u.nowFn != nil {
		return u.nowFn()
	}
	return time.Now()
}

// Snapshot returns a thread-safe copy of the latest auto-update status.
func (u *CLIUpdater) Snapshot() CLIAutoUpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	cp := u.status
	if len(u.status.Versions) > 0 {
		cp.Versions = make(map[string]string, len(u.status.Versions))
		for k, v := range u.status.Versions {
			cp.Versions[k] = v
		}
	}
	return cp
}

func (u *CLIUpdater) engineAllowedLocked(engineID string) bool {
	id := strings.ToLower(strings.TrimSpace(engineID))
	if id == "" {
		return false
	}
	for _, allowed := range u.cfg.Engines {
		if strings.ToLower(strings.TrimSpace(allowed)) == id {
			return true
		}
	}
	return false
}

// ShouldRunInWindow reports whether now falls inside the configured daily low-traffic hour
// and at least one configured engine has not yet been checked today.
func (u *CLIUpdater) ShouldRunInWindow(now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == CLIAutoUpdateModeOff || u.inProgress {
		return false
	}
	if now.Hour() != u.cfg.WindowHour {
		return false
	}
	day := now.Format("2006-01-02")
	for _, id := range u.cfg.Engines {
		normID := strings.ToLower(strings.TrimSpace(id))
		if normID != "" && u.lastCheckedDay[normID] != day {
			return true
		}
	}
	return false
}

// ShouldRunEngineInWindow reports whether engineID is allowed and has not yet been checked today.
func (u *CLIUpdater) ShouldRunEngineInWindow(engineID string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.cfg.Mode == CLIAutoUpdateModeOff || now.Hour() != u.cfg.WindowHour {
		return false
	}
	id := strings.ToLower(strings.TrimSpace(engineID))
	if !u.engineAllowedLocked(id) {
		return false
	}
	return u.lastCheckedDay[id] != now.Format("2006-01-02")
}

// CheckAndUpdateEngine runs one single-engine check/update cycle.
// In auto_idle mode, it strictly requires the zero-concurrency maintenance lock so active/queued
// CLI requests are never interrupted or overwritten mid-flight.
func (u *CLIUpdater) CheckAndUpdateEngine(ctx context.Context, engine ComputeEngineInfo) CLIAutoUpdateStatus {
	engID := strings.ToLower(strings.TrimSpace(engine.ID))
	u.mu.Lock()
	if u.inProgress {
		st := u.status
		u.mu.Unlock()
		return st
	}
	if !u.engineAllowedLocked(engID) {
		st := u.status
		u.mu.Unlock()
		st.LastAction = "skipped"
		st.LastResult = "引擎不在自动更新白名单中"
		st.LastEngine = engine.ID
		return st
	}
	u.inProgress = true
	cfg := u.cfg
	runCmd := u.runCmdFn
	if runCmd == nil {
		runCmd = defaultRunUpdateCmd
	}
	lockFn := u.maintenanceLockFn
	alertFn := u.onAlertFn
	now := u.now()
	if u.lastCheckedDay == nil {
		u.lastCheckedDay = make(map[string]string)
	}
	u.lastCheckedDay[engID] = now.Format("2006-01-02")
	u.status.LastCheckAt = now.Format(time.RFC3339)
	u.status.LastEngine = engine.ID
	u.mu.Unlock()

	defer func() {
		u.mu.Lock()
		u.inProgress = false
		u.mu.Unlock()
	}()

	setResult := func(action, result, prevVer, curVer, rollbackReason string) CLIAutoUpdateStatus {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.status.LastAction = action
		u.status.LastResult = result
		u.status.PreviousVer = prevVer
		u.status.CurrentVer = curVer
		u.status.RollbackReason = rollbackReason
		if curVer != "" {
			if u.status.Versions == nil {
				u.status.Versions = make(map[string]string)
			}
			u.status.Versions[engine.ID] = curVer
		}
		return u.status
	}

	if cfg.Mode == CLIAutoUpdateModeOff {
		return setResult("off", "自动更新已关闭", engine.Version, engine.Version, "")
	}
	spec, ok := officialCLISpecs[strings.ToLower(strings.TrimSpace(engine.ID))]
	if !ok {
		return setResult("skipped", "非受管官方 CLI 引擎", engine.Version, engine.Version, "")
	}
	binPath := ResolveEngineBinaryPath(engine)
	if binPath == "" {
		return setResult("skipped", "未检测到 CLI 可执行文件", "", "", "")
	}

	// Probe current version before doing anything.
	verOut, err := runCmd(ctx, binPath, []string{"--version"}, nil)
	prevVer := FirstNonEmptyStr(extractSemver(verOut), strings.TrimSpace(engine.Version))
	if err != nil && prevVer == "" {
		return setResult("failed", "读取当前版本失败: "+SummarizeSingleLine(err.Error(), 120), "", "", "")
	}

	if cfg.Mode == CLIAutoUpdateModeNotifyOnly {
		return setResult("notify_only", "仅检测模式：当前版本 "+prevVer, prevVer, prevVer, "")
	}

	// Zero-concurrency gate: refuse to update if any request is active or queued.
	var releaseLock func()
	if lockFn != nil {
		var acquired bool
		releaseLock, acquired = lockFn()
		if !acquired {
			// Reset only this engine's lastCheckedDay so we retry later in the same idle window.
			u.mu.Lock()
			delete(u.lastCheckedDay, engID)
			u.mu.Unlock()
			return setResult("deferred_busy", "当前有活跃或排队请求，已延后至空闲窗口执行更新", prevVer, prevVer, "")
		}
		defer releaseLock()
	}

	// 1C1G memory guardrail for npm installs; prefer native lightweight `claude update` when available.
	npmEnv := []string{fmt.Sprintf("NODE_OPTIONS=--max-old-space-size=%d", DefaultNPMMaxOldSpaceMB)}
	usedNPM := false
	var updateErr error
	if len(spec.nativeUpdateArg) > 0 {
		if _, err := runCmd(ctx, binPath, spec.nativeUpdateArg, nil); err != nil {
			// Fall back to npm global install with 384MB heap cap.
			usedNPM = true
			_, updateErr = runCmd(ctx, "npm", []string{"install", "-g", spec.npmPkg + "@latest"}, npmEnv)
		}
	} else {
		usedNPM = true
		_, updateErr = runCmd(ctx, "npm", []string{"install", "-g", spec.npmPkg + "@latest"}, npmEnv)
	}

	// Zero-token smoke verification: --version + --help critical flags.
	smokeErr := updateErr
	newVer := prevVer
	if smokeErr == nil {
		vOut, vErr := runCmd(ctx, binPath, []string{"--version"}, nil)
		if vErr != nil || strings.TrimSpace(vOut) == "" {
			smokeErr = fmt.Errorf("升级后 --version 冒烟失败: %v", vErr)
		} else {
			newVer = FirstNonEmptyStr(extractSemver(vOut), strings.TrimSpace(vOut))
		}
	}
	if smokeErr == nil && len(spec.requiredHelp) > 0 {
		hOut, hErr := runCmd(ctx, binPath, []string{"--help"}, nil)
		if hErr != nil {
			smokeErr = fmt.Errorf("升级后 --help 冒烟失败: %v", hErr)
		} else {
			lowerHelp := strings.ToLower(hOut)
			for _, reqFlag := range spec.requiredHelp {
				if !strings.Contains(lowerHelp, strings.ToLower(reqFlag)) {
					smokeErr = fmt.Errorf("升级后 --help 缺少关键参数 %s", reqFlag)
					break
				}
			}
		}
	}

	if smokeErr != nil {
		// Automatic rollback to prevVersion without touching OAuth credentials.
		rbDetail := smokeErr.Error()
		if prevVer != "" && spec.npmPkg != "" {
			_, rbErr := runCmd(ctx, "npm", []string{"install", "-g", spec.npmPkg + "@" + prevVer}, npmEnv)
			if rbErr != nil {
				rbDetail = fmt.Sprintf("%s；自动回滚 %s@%s 失败: %v", rbDetail, spec.npmPkg, prevVer, rbErr)
			} else {
				rbDetail = fmt.Sprintf("%s；已自动回滚至 %s", rbDetail, prevVer)
			}
		}
		if alertFn != nil {
			alertFn("warn", "CLI 自动更新冒烟失败并触发回滚", fmt.Sprintf("引擎 %s (used_npm=%v): %s", engine.ID, usedNPM, rbDetail))
		}
		return setResult("rolled_back", rbDetail, prevVer, prevVer, smokeErr.Error())
	}

	if newVer == prevVer {
		return setResult("up_to_date", "已是最新版本 "+newVer, prevVer, newVer, "")
	}
	if alertFn != nil {
		alertFn("info", "CLI 空闲期自动更新成功", fmt.Sprintf("引擎 %s 已安全升级：%s -> %s（零 Token 冒烟通过）", engine.ID, prevVer, newVer))
	}
	return setResult("updated", fmt.Sprintf("已升级 %s -> %s（冒烟通过）", prevVer, newVer), prevVer, newVer, "")
}
