package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	wizardStateIdle                  = "idle"
	wizardStateRunning               = "running"
	wizardStateNeedFirstBootPassword = "need_first_boot_password"
	wizardStateNeedCudyPassword      = "need_cudy_password"
	wizardStateNeedRouterSetup       = "need_router_setup"
	wizardStateDone                  = "done"
	wizardStateError                 = "error"

	wizardDefaultCudyPassword = "12345678"
	wizardDefaultWiFiInfo     = "默认 Wi-Fi：OpenWrt（2.4G）/ OpenWrt-5G（5G），密码：12345678"
	wizardMaxLogEntries       = 20

	wizardCollisionSubnetOldIP = "192.168.1.1"
	wizardTargetSafeLANIP      = "192.168.123.1"
	wizardTargetSafeLANMask    = "255.255.255.0"
)

// OnboardWizardStartRequest is the optional JSON body for POST /api/onboard/wizard/start.
// CudyPassword is kept strictly in process memory, never persisted to disk, and never logged.
type OnboardWizardStartRequest struct {
	CudyPassword     string `json:"cudy_password,omitempty"`
	Model            string `json:"model,omitempty"`
	PairCode         string `json:"pair_code,omitempty"`
	AcceptCompliance bool   `json:"accept_compliance,omitempty"`
	AutoSetupRouter  bool   `json:"auto_setup_router,omitempty"`
}

// OnboardWizardStatus is the structured state snapshot returned by GET /api/onboard/wizard/status.
type OnboardWizardStatus struct {
	OK                bool     `json:"ok"`
	State             string   `json:"state"`
	Step              int      `json:"step"`
	StepTitle         string   `json:"step_title"`
	ProgressPct       int      `json:"progress_pct"`
	Message           string   `json:"message"`
	Logs              []string `json:"logs"`
	RouterURL         string   `json:"router_url,omitempty"`
	DetectedStage     string   `json:"detected_stage,omitempty"`
	DisconnectRisk    bool     `json:"disconnect_risk"`
	ErrorDetail       string   `json:"error_detail,omitempty"`
	NeedsPairCode     bool     `json:"needs_pair_code,omitempty"`
	DeviceModel       string   `json:"device_model,omitempty"`
	GatewayIP         string   `json:"gateway_ip,omitempty"`
	FallbackAction    string   `json:"fallback_action,omitempty"`
	IntermediatePath  string   `json:"intermediate_path,omitempty"`
	DefaultWiFiInfo   string   `json:"default_wifi_info,omitempty"`
	PasscodeSaved     bool     `json:"passcode_saved,omitempty"`
	PasscodeSavedPath string   `json:"passcode_saved_path,omitempty"`
	UpdatedAt         string   `json:"updated_at,omitempty"`
}

type OnboardWizardSetupRouterRequest struct {
	GatewayIP        string `json:"gateway_ip,omitempty"`
	Password         string `json:"password"`
	ConfirmPassword  string `json:"confirm_password"`
	AcceptCompliance bool   `json:"accept_compliance"`
}

type onboardWizardDeps struct {
	toolDeps                 *onboardToolDeps
	probeFirstBoot           func(ctx context.Context, gatewayIP string, port int) (bool, error)
	tryFirstBootAutoSet      func(ctx context.Context, gatewayIP string, port int, password string) (bool, string)
	setupRouterPassword      func(ctx context.Context, gatewayIP string, port int, password string) ([]*http.Cookie, error)
	onRouterCookies          func(baseURL string, cookies []*http.Cookie)
	switchDefaultLANSubnet   func(ctx context.Context, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (newIP string, switched bool, note string)
	tryAutoPair              func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error)
	onPaired                 func(creds PairingCache)
	onTelemetryOutcome       func(payload OnboardOutcomePayload)
	passcodeStorePathFn      func() string
	generatePasscode         func() (string, error)
	openWrtPollEvery         time.Duration
	openWrtTimeout           time.Duration
	cairnPollEvery           time.Duration
	cairnTimeout             time.Duration
	setupPollEvery           time.Duration
	setupTimeout             time.Duration
	subnetWaitBeforeRenew    time.Duration
	subnetConfirmPollEvery   time.Duration
	subnetConfirmMaxAttempts int
	nowFn                    func() time.Time
}

// OnboardWizardEngine orchestrates the deterministic 6-step native flashing & pairing flow
// with zero external AI / WorkBuddy dependencies.
type OnboardWizardEngine struct {
	mu                 sync.Mutex
	deps               onboardWizardDeps
	status             OnboardWizardStatus
	cancel             context.CancelFunc
	runSeq             uint64
	memPassword        string // in-memory only; never written to disk or logs
	acceptedCompliance bool
}

func NewOnboardWizardEngine(app *AppController) *OnboardWizardEngine {
	td := defaultOnboardToolDeps()
	e := &OnboardWizardEngine{
		deps: onboardWizardDeps{
			toolDeps: td,
			onPaired: func(creds PairingCache) {
				if app != nil {
					app.finishPairing(creds)
				}
			},
			openWrtPollEvery: 3 * time.Second,
			openWrtTimeout:   180 * time.Second,
			cairnPollEvery:   3 * time.Second,
			cairnTimeout:     90 * time.Second,
			setupPollEvery:   3 * time.Second,
			setupTimeout:     5 * time.Minute,
			nowFn:            time.Now,
		},
	}
	e.deps.probeFirstBoot = func(ctx context.Context, gatewayIP string, port int) (bool, error) {
		return detectCudyFirstBootPage(ctx, e.deps.toolDeps, gatewayIP, port)
	}
	e.deps.tryFirstBootAutoSet = func(ctx context.Context, gatewayIP string, port int, password string) (bool, string) {
		return tryCudyFirstBootAutoSetPassword(ctx, e.deps.toolDeps, gatewayIP, port, password)
	}
	e.deps.setupRouterPassword = func(ctx context.Context, gatewayIP string, port int, password string) ([]*http.Cookie, error) {
		return defaultWizardSetupRouterPassword(ctx, e.deps.toolDeps, gatewayIP, port, password)
	}
	e.deps.passcodeStorePathFn = GetRouterPasscodeStorePath
	e.deps.generatePasscode = GenerateAutoRouterPasscode
	e.deps.subnetWaitBeforeRenew = 3 * time.Second
	e.deps.subnetConfirmPollEvery = 2 * time.Second
	e.deps.subnetConfirmMaxAttempts = 15
	e.deps.switchDefaultLANSubnet = func(ctx context.Context, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (string, bool, string) {
		return defaultWizardSwitchDefaultLANSubnetWithTimings(ctx, e.deps.toolDeps, oldIP, port, cookies, mcpToken, confirmPasscode, e.deps.subnetWaitBeforeRenew, e.deps.subnetConfirmPollEvery, e.deps.subnetConfirmMaxAttempts)
	}
	e.deps.tryAutoPair = func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
		return defaultWizardTryAutoPair(ctx, e.deps.toolDeps, gatewayIP, port, pairCode)
	}
	e.deps.onTelemetryOutcome = func(payload OnboardOutcomePayload) {
		settings := ReadHelperSettingsAt(GetHelperSettingsPath())
		if !settings.TelemetryOptIn {
			return
		}
		NewTelemetryFlywheelClient("").ReportOnboardOutcomeAsync(true, payload)
	}
	e.status = e.initialIdleStatus()
	return e
}

func newOnboardWizardEngineWithDeps(deps onboardWizardDeps) *OnboardWizardEngine {
	if deps.toolDeps == nil {
		deps.toolDeps = defaultOnboardToolDeps()
	}
	if deps.probeFirstBoot == nil {
		td := deps.toolDeps
		deps.probeFirstBoot = func(ctx context.Context, gatewayIP string, port int) (bool, error) {
			return detectCudyFirstBootPage(ctx, td, gatewayIP, port)
		}
	}
	if deps.tryFirstBootAutoSet == nil {
		td := deps.toolDeps
		deps.tryFirstBootAutoSet = func(ctx context.Context, gatewayIP string, port int, password string) (bool, string) {
			return tryCudyFirstBootAutoSetPassword(ctx, td, gatewayIP, port, password)
		}
	}
	if deps.setupRouterPassword == nil {
		td := deps.toolDeps
		deps.setupRouterPassword = func(ctx context.Context, gatewayIP string, port int, password string) ([]*http.Cookie, error) {
			return defaultWizardSetupRouterPassword(ctx, td, gatewayIP, port, password)
		}
	}
	if deps.passcodeStorePathFn == nil {
		deps.passcodeStorePathFn = GetRouterPasscodeStorePath
	}
	if deps.generatePasscode == nil {
		deps.generatePasscode = GenerateAutoRouterPasscode
	}
	if deps.subnetWaitBeforeRenew <= 0 {
		deps.subnetWaitBeforeRenew = 3 * time.Second
	}
	if deps.subnetConfirmPollEvery <= 0 {
		deps.subnetConfirmPollEvery = 2 * time.Second
	}
	if deps.subnetConfirmMaxAttempts <= 0 {
		deps.subnetConfirmMaxAttempts = 15
	}
	if deps.switchDefaultLANSubnet == nil {
		td := deps.toolDeps
		waitBefore := deps.subnetWaitBeforeRenew
		pollEvery := deps.subnetConfirmPollEvery
		maxAtt := deps.subnetConfirmMaxAttempts
		deps.switchDefaultLANSubnet = func(ctx context.Context, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (string, bool, string) {
			return defaultWizardSwitchDefaultLANSubnetWithTimings(ctx, td, oldIP, port, cookies, mcpToken, confirmPasscode, waitBefore, pollEvery, maxAtt)
		}
	}
	if deps.tryAutoPair == nil {
		td := deps.toolDeps
		deps.tryAutoPair = func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
			return defaultWizardTryAutoPair(ctx, td, gatewayIP, port, pairCode)
		}
	}
	if deps.openWrtPollEvery <= 0 {
		deps.openWrtPollEvery = 3 * time.Second
	}
	if deps.openWrtTimeout <= 0 {
		deps.openWrtTimeout = 180 * time.Second
	}
	if deps.cairnPollEvery <= 0 {
		deps.cairnPollEvery = 3 * time.Second
	}
	if deps.cairnTimeout <= 0 {
		deps.cairnTimeout = 90 * time.Second
	}
	if deps.setupPollEvery <= 0 {
		deps.setupPollEvery = 3 * time.Second
	}
	if deps.setupTimeout <= 0 {
		deps.setupTimeout = 5 * time.Minute
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	e := &OnboardWizardEngine{deps: deps}
	e.status = e.initialIdleStatus()
	return e
}

func (e *OnboardWizardEngine) now() time.Time {
	if e.deps.nowFn != nil {
		return e.deps.nowFn()
	}
	return time.Now()
}

func (e *OnboardWizardEngine) initialIdleStatus() OnboardWizardStatus {
	return OnboardWizardStatus{
		OK:          true,
		State:       wizardStateIdle,
		Step:        0,
		StepTitle:   "准备就绪",
		ProgressPct: 0,
		Message:     "用网线连接电脑网口与路由器 LAN 口，点击「一键开始自动装机」即可自动完成刷机与初始化。",
		Logs:        []string{},
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
}

func (e *OnboardWizardEngine) Status() OnboardWizardStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cloneWizardStatus(e.status)
}

func cloneWizardStatus(s OnboardWizardStatus) OnboardWizardStatus {
	out := s
	if s.Logs != nil {
		out.Logs = append([]string(nil), s.Logs...)
	} else {
		out.Logs = []string{}
	}
	return out
}

// Start launches the 6-step deterministic wizard. If a run is already active (state == running),
// it enforces concurrency exclusion and returns the current status without starting a duplicate task.
func (e *OnboardWizardEngine) Start(req OnboardWizardStartRequest) OnboardWizardStatus {
	e.mu.Lock()
	if e.status.State == wizardStateRunning {
		snap := cloneWizardStatus(e.status)
		e.mu.Unlock()
		return snap
	}

	// Cancel any lingering background waiter (e.g., need_router_setup auto-poll) before starting anew.
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}

	pw := req.CudyPassword
	if pw != "" {
		e.memPassword = pw
	}
	if req.AcceptCompliance {
		e.acceptedCompliance = true
	}

	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.runSeq++
	seq := e.runSeq

	// Keep recent logs on resume from paused intervention states, reset logs on fresh start.
	var prevLogs []string
	switch e.status.State {
	case wizardStateNeedFirstBootPassword, wizardStateNeedCudyPassword, wizardStateNeedRouterSetup:
		prevLogs = append([]string(nil), e.status.Logs...)
	}

	e.status = OnboardWizardStatus{
		OK:          true,
		State:       wizardStateRunning,
		Step:        1,
		StepTitle:   "探测网卡与路由器",
		ProgressPct: 8,
		Message:     "正在探测本机网卡与直连路由器状态...",
		Logs:        prevLogs,
		UpdatedAt:   e.now().Format(time.RFC3339),
	}
	e.appendLogLocked("启动一键全自动装机向导", pw)
	snap := cloneWizardStatus(e.status)
	e.mu.Unlock()

	go e.runPipeline(ctx, seq, req)
	return snap
}

// Cancel safely stops any running or waiting wizard task and resets state to idle.
func (e *OnboardWizardEngine) Cancel() OnboardWizardStatus {
	e.mu.Lock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.runSeq++
	e.memPassword = ""
	e.acceptedCompliance = false
	e.status = e.initialIdleStatus()
	e.status.Message = "已取消自动装机，随时可重新点击开始。"
	snap := cloneWizardStatus(e.status)
	e.mu.Unlock()
	return snap
}

// ResetToIdle safely resets a non-running wizard (e.g. done/error/paused) back to a clean idle state.
// If a wizard run is currently active (state == running), it preserves the active run untouched.
func (e *OnboardWizardEngine) ResetToIdle() OnboardWizardStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.status.State == wizardStateRunning {
		return cloneWizardStatus(e.status)
	}
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.runSeq++
	e.memPassword = ""
	e.acceptedCompliance = false
	e.status = e.initialIdleStatus()
	return cloneWizardStatus(e.status)
}

func redactWizardSecrets(text string, secrets ...string) string {
	out := text
	for _, s := range secrets {
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

func (e *OnboardWizardEngine) appendLogLocked(msg string, extraSecrets ...string) {
	secrets := make([]string, 0, len(extraSecrets)+2)
	if e.memPassword != "" {
		secrets = append(secrets, e.memPassword)
	}
	if cached, ok := GetCachedCudyStockPassword(); ok && cached != "" {
		secrets = append(secrets, cached)
	}
	secrets = append(secrets, extraSecrets...)

	clean := strings.TrimSpace(redactWizardSecrets(msg, secrets...))
	if clean == "" {
		return
	}
	entry := fmt.Sprintf("%s %s", e.now().Format("15:04:05"), clean)
	e.status.Logs = append(e.status.Logs, entry)
	if len(e.status.Logs) > wizardMaxLogEntries {
		e.status.Logs = append([]string(nil), e.status.Logs[len(e.status.Logs)-wizardMaxLogEntries:]...)
	}
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
}

func (e *OnboardWizardEngine) updateLocked(seq uint64, fn func(s *OnboardWizardStatus), logMsg string, extraSecrets ...string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.runSeq != seq {
		return false
	}
	if fn != nil {
		fn(&e.status)
	}
	secrets := make([]string, 0, len(extraSecrets)+2)
	if e.memPassword != "" {
		secrets = append(secrets, e.memPassword)
	}
	if cached, ok := GetCachedCudyStockPassword(); ok && cached != "" {
		secrets = append(secrets, cached)
	}
	secrets = append(secrets, extraSecrets...)
	e.status.Message = redactWizardSecrets(e.status.Message, secrets...)
	e.status.ErrorDetail = redactWizardSecrets(e.status.ErrorDetail, secrets...)
	if logMsg != "" {
		e.appendLogLocked(logMsg, extraSecrets...)
	} else {
		e.status.UpdatedAt = e.now().Format(time.RFC3339)
	}
	return true
}

func (e *OnboardWizardEngine) resolveCudyPassword(reqPw string) string {
	if reqPw != "" && !looksLikeRedactedPassword(reqPw) {
		return reqPw
	}
	e.mu.Lock()
	mem := e.memPassword
	e.mu.Unlock()
	if mem != "" && !looksLikeRedactedPassword(mem) {
		return mem
	}
	if cached, ok := GetCachedCudyStockPassword(); ok && !looksLikeRedactedPassword(cached) {
		return cached
	}
	return wizardDefaultCudyPassword
}

func (e *OnboardWizardEngine) clearMemoryPassword() {
	e.mu.Lock()
	e.memPassword = ""
	e.mu.Unlock()
}

func (e *OnboardWizardEngine) runPipeline(ctx context.Context, seq uint64, req OnboardWizardStartRequest) {
	startedAt := e.now()
	defer func() {
		var finalSnap OnboardWizardStatus
		var shouldReport bool
		e.mu.Lock()
		if e.runSeq == seq {
			e.memPassword = ""
			e.cancel = nil
			finalSnap = cloneWizardStatus(e.status)
			shouldReport = finalSnap.State == wizardStateDone || finalSnap.State == wizardStateError
		}
		e.mu.Unlock()
		if shouldReport && e.deps.onTelemetryOutcome != nil {
			elapsed := e.now().Sub(startedAt)
			if elapsed < 0 {
				elapsed = 0
			}
			payload := BuildOnboardOutcomePayload(
				finalSnap.DeviceModel,
				finalSnap.DetectedStage,
				finalSnap.State,
				finalSnap.Step,
				firstNonEmptyStr(finalSnap.ErrorDetail, finalSnap.Message),
				elapsed,
			)
			e.deps.onTelemetryOutcome(payload)
		}
	}()

	td := e.deps.toolDeps
	reqPw := req.CudyPassword

	// -------------------------------------------------------------------------
	// Step 1: Inspect NICs and detect connected router stage
	// -------------------------------------------------------------------------
	if ctx.Err() != nil {
		return
	}
	netRes := td.runNetInspect(ctx, false)
	if ctx.Err() != nil {
		return
	}

	disconnectRisk := netRes.DisconnectRisk
	riskLog := "本机网络环境体检完成（已检测到备用联网通道，刷机不中断外网）"
	if disconnectRisk {
		riskLog = "本机当前为单有线联网，刷机重启期间将短暂断网约 1~2 分钟，属正常现象"
	}
	if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.Step = 1
		s.StepTitle = "探测网卡与路由器"
		s.ProgressPct = 14
		s.DisconnectRisk = disconnectRisk
		s.Message = "正在识别直连路由器类型与当前固件阶段..."
	}, riskLog, reqPw) {
		return
	}

	fp, found := e.detectDirectRouter(ctx, netRes)
	if ctx.Err() != nil {
		return
	}
	if !found {
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateError
			s.Step = 1
			s.StepTitle = "探测网卡与路由器"
			s.Message = "未检测到直连路由器，请检查网线是否插在路由器 LAN 口并已通电"
			s.ErrorDetail = firstNonEmptyStr(netRes.DirectRouterVerdict.Reason, "未在 192.168.10.1 / 192.168.1.1 / 192.168.123.1 发现可响应的路由器")
		}, "探测失败：未发现直连路由器", reqPw)
		return
	}

	// Hard safety redline: never touch production gateway 192.168.101.1
	if fp.GatewayIP == cudyProtectedProdGatewayIP {
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateError
			s.Step = 1
			s.StepTitle = "探测网卡与路由器"
			s.Message = "安全拦截：禁止对生产主力路由 192.168.101.1 执行自动刷机"
			s.ErrorDetail = "请将待刷路由器通过网线直连电脑网口，勿对 192.168.101.1 执行刷写操作"
		}, "安全红线触发：已拒绝操作 192.168.101.1", reqPw)
		return
	}

	gatewayIP := fp.GatewayIP
	stage := fp.Stage
	model := strings.ToLower(strings.TrimSpace(req.Model))
	if model == "" {
		model = fp.DeviceModel
	}
	if model == "" {
		model = "cudy_tr3600_v1"
	}
	routerURL := RouterBaseURL(gatewayIP, 80) + "/"

	if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.GatewayIP = gatewayIP
		s.RouterURL = routerURL
		s.DetectedStage = stage
		s.DeviceModel = model
		s.ProgressPct = 20
	}, fmt.Sprintf("识别到直连路由器：%s（阶段：%s，机型：%s）", gatewayIP, stage, model), reqPw) {
		return
	}

	// Breakpoint resume: if already running CairnOS, skip download & flashing -> Step 6 directly
	if stage == "cairnos_ready" {
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 88
			s.Message = "路由器已运行 CairnOS，自动跳过刷机并进入初始化与配对..."
		}, "断点续跑：检测到 CairnOS 已就绪，直接跳至第 6 步", reqPw)
		e.runStep6SetupAndPair(ctx, seq, gatewayIP, fp, req.PairCode)
		return
	}

	// -------------------------------------------------------------------------
	// Step 2: Download & verify latest firmware via COS
	// -------------------------------------------------------------------------
	if ctx.Err() != nil {
		return
	}
	if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.Step = 2
		s.StepTitle = "下载并校验最新固件"
		s.ProgressPct = 26
		s.Message = "正在从官方高速源拉取并校验固件（SHA-256 强校验）..."
	}, fmt.Sprintf("开始下载/校验机型 %s 最新固件", model), reqPw) {
		return
	}

	fwRes := td.runFirmwareFetch(ctx, model, "", false)
	if ctx.Err() != nil {
		return
	}
	if !fwRes.OK || fwRes.Status != "ready" {
		errMsg := firstNonEmptyStr(fwRes.Error, fwRes.Message, "拉取或校验固件失败")
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateError
			s.Step = 2
			s.StepTitle = "下载并校验最新固件"
			s.Message = "固件下载或校验失败，请确认本机已联网后重试"
			s.ErrorDetail = errMsg
		}, "固件下载失败: "+errMsg, reqPw)
		return
	}

	var intermediatePath, cairnosTarballPath string
	for _, f := range fwRes.Files {
		switch f.Role {
		case "intermediate":
			intermediatePath = f.LocalPath
		case "cairnos":
			cairnosTarballPath = f.LocalPath
		}
	}
	boardMatch := strings.TrimSpace(fwRes.BoardNameMatch)
	if boardMatch == "" {
		boardMatch = "cudy,tr3600"
	}

	if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.ProgressPct = 35
	}, fmt.Sprintf("固件校验通过（共 %d 份文件，SHA-256 一致）", len(fwRes.Files)), reqPw) {
		return
	}

	// -------------------------------------------------------------------------
	// Step 3 & Step 4: Flash Cudy stock intermediate image & wait for OpenWrt
	// -------------------------------------------------------------------------
	if stage == "cudy_stock" {
		if ctx.Err() != nil {
			return
		}
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.Step = 3
			s.StepTitle = "刷入原厂过渡包"
			s.ProgressPct = 40
			s.Message = "正在检测原厂路由器登录状态..."
		}, "正在探测原厂管理页是否处于首次未设密态", reqPw) {
			return
		}

		// 3a. Detect first-boot uninitialized password page BEFORE any login POST (0 attempts consumed!)
		isFirstBoot, probeErr := e.deps.probeFirstBoot(ctx, gatewayIP, 80)
		if ctx.Err() != nil {
			return
		}
		if probeErr == nil && isFirstBoot {
			autoSetOK := false
			autoSetDetail := ""
			if e.deps.tryFirstBootAutoSet != nil {
				autoSetOK, autoSetDetail = e.deps.tryFirstBootAutoSet(ctx, gatewayIP, 80, wizardDefaultCudyPassword)
			}
			if ctx.Err() != nil {
				return
			}
			if autoSetOK {
				reqPw = wizardDefaultCudyPassword
				if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.Step = 3
					s.StepTitle = "刷入原厂过渡包"
					s.ProgressPct = 44
					s.RouterURL = routerURL
					s.Message = "已 0 浏览器自动完成原厂首次设密，正在继续刷入过渡固件..."
				}, firstNonEmptyStr(autoSetDetail, "已自动完成原厂首次设密，继续刷入过渡固件"), wizardDefaultCudyPassword) {
					return
				}
			} else {
				logLine := "检测到首次未设密页面，已暂停（未消耗防爆破次数）等待用户创建密码"
				if autoSetDetail != "" {
					logLine = "检测到首次未设密页面（" + autoSetDetail + "），已暂停等待用户创建密码"
				}
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.State = wizardStateNeedFirstBootPassword
					s.Step = 3
					s.StepTitle = "刷入原厂过渡包"
					s.ProgressPct = 42
					s.RouterURL = routerURL
					s.Message = fmt.Sprintf("检测到原厂新机尚未创建密码，请先打开 %s 创建管理员密码（建议填 %s），完成后点击「我已创建，继续刷机」。", routerURL, wizardDefaultCudyPassword)
					s.ErrorDetail = ""
				}, logLine, reqPw)
				return
			}
		}

		// 3b. Single-shot zero-popup flash (strictly 1 login attempt, never brute-force)
		pw := e.resolveCudyPassword(reqPw)
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.Step = 3
			s.StepTitle = "刷入原厂过渡包"
			s.ProgressPct = 46
			s.Message = "正在 0 弹窗自动上传并刷入过渡固件..."
		}, "正在提交原厂过渡包刷写（严格单次验证防锁定）", pw) {
			return
		}

		flashRes := td.runFlashCudyStock(ctx, gatewayIP, 80, model, intermediatePath, pw, "")
		if ctx.Err() != nil {
			return
		}
		if flashRes.Status == "auth_required" || flashRes.AuthRequired || flashRes.Status == "locked_out" {
			e.clearMemoryPassword()
			ClearCachedCudyStockPassword()
			msg := "原厂管理密码不匹配（已单次即停防锁定），请在下方输入正确密码后点击「提交并继续刷机」。"
			logLine := "原厂密码不匹配（单次即停），等待用户输入原厂密码"
			if flashRes.Status == "locked_out" {
				msg = "原厂管理页当前处于 60 秒防爆破锁定状态，请稍候 60 秒后输入正确密码再继续。"
				logLine = "原厂管理页处于锁定态，已立即停止"
			}
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateNeedCudyPassword
				s.Step = 3
				s.StepTitle = "刷入原厂过渡包"
				s.ProgressPct = 44
				s.RouterURL = routerURL
				s.Message = msg
				s.ErrorDetail = ""
			}, logLine, pw)
			return
		}
		if !flashRes.OK || !flashRes.FlashingStarted {
			errMsg := firstNonEmptyStr(flashRes.Error, flashRes.Message, "过渡包刷写未启动")
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateError
				s.Step = 3
				s.StepTitle = "刷入原厂过渡包"
				s.RouterURL = routerURL
				s.FallbackAction = "manual_cudy_flash"
				s.IntermediatePath = intermediatePath
				s.Message = "原厂自动上传未成功，已为你准备好手动兜底：点击下方「打开原厂页」+「定位过渡固件」，在原厂页手动上传后点击「继续自动装机」即可续跑。"
				s.ErrorDetail = errMsg
			}, "过渡包自动刷写失败，已切换手动上传兜底引导: "+errMsg, pw)
			return
		}

		// Wipe transient password immediately after flash starts
		e.clearMemoryPassword()
		ClearCachedCudyStockPassword()

		// Step 4: Poll 192.168.1.1 until clean OpenWrt comes online (every 3s, max 180s)
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.Step = 4
			s.StepTitle = "等待纯净 OpenWrt 上线"
			s.ProgressPct = 54
			s.Message = "过渡固件已开始刷写，正在等待路由器重启至纯净 OpenWrt（约 70~120 秒）..."
		}, "过渡包刷写已触发，开始轮询等待 192.168.1.1 上线", pw) {
			return
		}

		openWrtIP, nextStage, nextFP, waitOK := e.waitForOpenWrt(ctx, seq)
		if ctx.Err() != nil {
			return
		}
		if !waitOK {
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateError
				s.Step = 4
				s.StepTitle = "等待纯净 OpenWrt 上线"
				s.Message = "等待纯净 OpenWrt 上线超时（180 秒），请确认路由器指示灯与网线连接后重试"
				s.ErrorDetail = "轮询 192.168.1.1 超时未检测到 OpenWrt 管理页"
			}, "等待 192.168.1.1 超时", reqPw)
			return
		}
		gatewayIP = openWrtIP
		stage = nextStage
		if nextStage == "cairnos_ready" {
			e.runStep6SetupAndPair(ctx, seq, gatewayIP, nextFP, req.PairCode)
			return
		}
	}

	// -------------------------------------------------------------------------
	// Step 5: Install CairnOS tarball via pure-Go SSH & wait for 192.168.123.1
	// -------------------------------------------------------------------------
	if stage == "openwrt_clean" || stage == "istoreos_easepi" {
		if ctx.Err() != nil {
			return
		}
		if cairnosTarballPath == "" {
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateError
				s.Step = 5
				s.StepTitle = "安装 CairnOS 系统"
				s.Message = "固件清单中缺少 CairnOS 安装包，无法继续安装"
				s.ErrorDetail = "missing cairnos tarball artifact in manifest"
			}, "缺少 CairnOS 安装包路径", reqPw)
			return
		}
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.Step = 5
			s.StepTitle = "安装 CairnOS 系统"
			s.ProgressPct = 72
			s.GatewayIP = gatewayIP
			s.DetectedStage = stage
			s.Message = fmt.Sprintf("正在通过内置纯 Go SSH 向 %s 安装 CairnOS 系统...", gatewayIP)
		}, fmt.Sprintf("开始向 %s 流式上传并安装 CairnOS", gatewayIP), reqPw) {
			return
		}

		instRes := td.runFlashWatch(ctx, "install_tarball", gatewayIP, 80, false, cairnosTarballPath, boardMatch)
		if ctx.Err() != nil {
			return
		}
		if !instRes.OK {
			errMsg := firstNonEmptyStr(instRes.Error, instRes.Message, "SSH 安装 CairnOS 失败")
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateError
				s.Step = 5
				s.StepTitle = "安装 CairnOS 系统"
				s.Message = "SSH 安装 CairnOS 失败，请检查网线连接后重试"
				s.ErrorDetail = errMsg
			}, "SSH 安装失败: "+errMsg, reqPw)
			return
		}

		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.ProgressPct = 80
			s.Message = "CairnOS 安装脚本已执行，正在等待 192.168.123.1 管理台上线..."
		}, "install.sh 执行完成，开始轮询等待 CairnOS WebUI 上线", reqPw) {
			return
		}

		cairnIP, cairnFP, ok := e.waitForCairnOS(ctx, seq)
		if ctx.Err() != nil {
			return
		}
		if !ok {
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateError
				s.Step = 5
				s.StepTitle = "安装 CairnOS 系统"
				s.Message = "等待 CairnOS 管理台上线超时（90 秒），请稍候几秒后点击重新开始续跑"
				s.ErrorDetail = "轮询 192.168.123.1 与 192.168.1.1 均未检测到 CairnOS /api/session"
			}, "等待 CairnOS 上线超时", reqPw)
			return
		}
		gatewayIP = cairnIP
		fp = cairnFP
		stage = "cairnos_ready"
	}

	// -------------------------------------------------------------------------
	// Step 6: Router initial password setup & silent auto-pairing
	// -------------------------------------------------------------------------
	if stage == "cairnos_ready" {
		e.runStep6SetupAndPair(ctx, seq, gatewayIP, fp, req.PairCode)
		return
	}

	e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.State = wizardStateError
		s.Message = fmt.Sprintf("暂不支持当前路由器阶段（%s）自动装机", stage)
		s.ErrorDetail = fp.Detail
	}, "不支持的路由器阶段: "+stage, reqPw)
}

func (e *OnboardWizardEngine) detectDirectRouter(ctx context.Context, netRes OnboardNetInspectResult) (OnboardFingerprintResult, bool) {
	td := e.deps.toolDeps
	seen := map[string]bool{}
	candidates := make([]string, 0, 5)
	addCandidate := func(ip string) {
		ip = strings.TrimSpace(ip)
		if ip == "" || ip == cudyProtectedProdGatewayIP || seen[ip] {
			return
		}
		seen[ip] = true
		candidates = append(candidates, ip)
	}

	if netRes.DirectRouterVerdict.DirectConnected {
		addCandidate(netRes.DirectRouterVerdict.TargetGateway)
	}
	// Standard onboarding targets (never 192.168.101.1)
	addCandidate("192.168.10.1")
	addCandidate("192.168.1.1")
	addCandidate("192.168.123.1")
	addCandidate("192.168.103.1")

	for _, ip := range candidates {
		if ctx.Err() != nil {
			return OnboardFingerprintResult{}, false
		}
		fp := td.runRouterFingerprint(ctx, ip, 80)
		if !fp.OK {
			continue
		}
		switch fp.Stage {
		case "cudy_stock", "openwrt_clean", "cairnos_ready", "istoreos_easepi":
			return fp, true
		}
	}
	return OnboardFingerprintResult{}, false
}

func (e *OnboardWizardEngine) waitForOpenWrt(ctx context.Context, seq uint64) (string, string, OnboardFingerprintResult, bool) {
	td := e.deps.toolDeps
	deadline := e.now().Add(e.deps.openWrtTimeout)
	pollEvery := e.deps.openWrtPollEvery
	attempt := 0

	for {
		if ctx.Err() != nil {
			return "", "", OnboardFingerprintResult{}, false
		}
		attempt++
		refreshDHCP := attempt%3 == 0
		res := td.runFlashWatch(ctx, "poll", "192.168.1.1", 80, refreshDHCP, "", "")
		if res.OK {
			switch res.WatchStatus {
			case "openwrt_ready":
				fp := OnboardFingerprintResult{OK: true, GatewayIP: "192.168.1.1", Port: 80, Stage: "openwrt_clean"}
				if res.Fingerprint != nil {
					fp = *res.Fingerprint
				}
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.GatewayIP = fp.GatewayIP
					s.DetectedStage = "openwrt_clean"
					s.ProgressPct = 68
				}, "检测到纯净 OpenWrt (192.168.1.1) 已上线")
				return fp.GatewayIP, "openwrt_clean", fp, true
			case "cairnos_ready":
				fp := OnboardFingerprintResult{OK: true, GatewayIP: firstNonEmptyStr(res.GatewayIP, "192.168.1.1"), Port: 80, Stage: "cairnos_ready"}
				if res.Fingerprint != nil {
					fp = *res.Fingerprint
				}
				return fp.GatewayIP, "cairnos_ready", fp, true
			}
		}

		if !e.now().Before(deadline) {
			return "", "", OnboardFingerprintResult{}, false
		}

		// Smoothly advance progress 54 -> 67 during reboot wait
		pct := 54 + (attempt * 2)
		if pct > 67 {
			pct = 67
		}
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.ProgressPct = pct
		}, "")

		timer := time.NewTimer(pollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", "", OnboardFingerprintResult{}, false
		case <-timer.C:
		}
	}
}

func (e *OnboardWizardEngine) waitForCairnOS(ctx context.Context, seq uint64) (string, OnboardFingerprintResult, bool) {
	td := e.deps.toolDeps
	deadline := e.now().Add(e.deps.cairnTimeout)
	pollEvery := e.deps.cairnPollEvery
	attempt := 0

	for {
		if ctx.Err() != nil {
			return "", OnboardFingerprintResult{}, false
		}
		attempt++
		refreshDHCP := attempt%3 == 0
		if refreshDHCP {
			_ = td.runNetInspect(ctx, true)
		}
		for _, ip := range []string{"192.168.1.1", "192.168.123.1", "192.168.103.1"} {
			if ctx.Err() != nil {
				return "", OnboardFingerprintResult{}, false
			}
			fp := td.runRouterFingerprint(ctx, ip, 80)
			if fp.OK && fp.Stage == "cairnos_ready" {
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.GatewayIP = fp.GatewayIP
					s.RouterURL = RouterBaseURL(fp.GatewayIP, 80) + "/"
					s.DetectedStage = "cairnos_ready"
					s.ProgressPct = 88
				}, fmt.Sprintf("检测到 CairnOS 管理台已上线（%s）", fp.GatewayIP))
				return fp.GatewayIP, fp, true
			}
		}

		if !e.now().Before(deadline) {
			return "", OnboardFingerprintResult{}, false
		}

		pct := 80 + attempt
		if pct > 87 {
			pct = 87
		}
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.ProgressPct = pct
		}, "")

		timer := time.NewTimer(pollEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", OnboardFingerprintResult{}, false
		case <-timer.C:
		}
	}
}

func (e *OnboardWizardEngine) runStep6SetupAndPair(ctx context.Context, seq uint64, gatewayIP string, fp OnboardFingerprintResult, pairCode string) {
	td := e.deps.toolDeps
	routerURL := RouterBaseURL(gatewayIP, 80) + "/"
	wasFreshOnboarding := fp.NeedsOnboarding != nil && *fp.NeedsOnboarding

	var setupCookies []*http.Cookie
	var activePasscode string
	var savedPasscodePath string
	var passcodeSaved bool

	e.mu.Lock()
	preAccepted := e.acceptedCompliance
	curModel := e.status.DeviceModel
	e.mu.Unlock()

	if wasFreshOnboarding && preAccepted {
		// Zero-interrupt automatic password generation + router onboarding + local 0600 save
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateRunning
			s.Step = 6
			s.StepTitle = "自动设密与静默配对"
			s.ProgressPct = 92
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.DetectedStage = "cairnos_ready"
			s.NeedsPairCode = false
			s.ErrorDetail = ""
			s.Message = "路由器已上线！正在自动生成本机专属强密码、完成初始化设密与静默配对（全程免人工输入）..."
		}, "检测到新装路由器未初始化，已提前同意协议，正在自动生成每机唯一强密码并提交初始化") {
			return
		}

		genPass, genErr := e.deps.generatePasscode()
		if genErr == nil {
			cookies, setupErr := e.deps.setupRouterPassword(ctx, gatewayIP, 80, genPass)
			if ctx.Err() != nil {
				return
			}
			if setupErr == nil {
				setupCookies = cookies
				activePasscode = genPass
				if e.deps.onRouterCookies != nil && len(cookies) > 0 {
					e.deps.onRouterCookies(RouterBaseURL(gatewayIP, 80), cookies)
				}
				storePath := strings.TrimSpace(e.deps.passcodeStorePathFn())
				var passcodeSaveWarn string
				if storePath != "" {
					if saveErr := SaveRouterPasscodeAt(storePath, SavedRouterPasscode{
						Passcode:  genPass,
						GatewayIP: gatewayIP,
						Model:     curModel,
						UpdatedAt: e.now().UTC().Format(time.RFC3339),
					}); saveErr == nil {
						passcodeSaved = true
						savedPasscodePath = storePath
					} else {
						passcodeSaveWarn = redactWizardSecrets(saveErr.Error(), genPass)
					}
				}
				setupLog := "路由器自动初始化设密成功（专属强密码已 0600 安全落盘本机，零日志输出），触发静默配对"
				setupMsg := "已自动为路由器设置专属强密码并安全保存在本机，正在完成静默配对..."
				if passcodeSaveWarn != "" {
					setupLog = "路由器自动初始化设密成功，但本地落盘保存密码失败（" + passcodeSaveWarn + "），请检查本机用户目录写入权限；正在继续静默配对"
					setupMsg = "路由器已设密，但本地自动存档失败（请检查目录写入权限），正在继续静默配对..."
				}
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.ProgressPct = 95
					s.PasscodeSaved = passcodeSaved
					s.PasscodeSavedPath = savedPasscodePath
					s.Message = setupMsg
				}, setupLog, genPass)
				wasFreshOnboarding = false // completed automatically; proceed directly to auto-pair & subnet switch
			} else {
				safeErr := redactWizardSecrets(setupErr.Error(), genPass)
				e.updateLocked(seq, func(_ *OnboardWizardStatus) {}, "自动初始化设密未能完成（已回退手动设密兜底）："+safeErr, genPass)
			}
		} else {
			e.updateLocked(seq, func(_ *OnboardWizardStatus) {}, "生成随机强密码失败（已回退手动设密兜底）："+genErr.Error())
		}
	}

	if wasFreshOnboarding {
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateNeedRouterSetup
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 92
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.DetectedStage = "cairnos_ready"
			s.NeedsPairCode = false
			s.Message = "路由器已上线！请直接在下方设置管理员密码，设置完成后将自动配对（无需跳转浏览器）。"
			s.ErrorDetail = ""
		}, "路由器尚未初始化设密，等待在助手内直接设置管理密码") {
			return
		}

		deadline := e.now().Add(e.deps.setupTimeout)
		for {
			timer := time.NewTimer(e.deps.setupPollEvery)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}

			cur := td.runRouterFingerprint(ctx, gatewayIP, 80)
			if cur.OK && cur.Stage == "cairnos_ready" && cur.NeedsOnboarding != nil && !*cur.NeedsOnboarding {
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.State = wizardStateRunning
					s.ProgressPct = 96
					s.Message = "检测到路由器已完成设密，正在自动完成本机配对..."
				}, "检测到路由器初始化设密已完成，触发自动静默配对")
				break
			}
			if !e.now().Before(deadline) {
				e.updateLocked(seq, func(s *OnboardWizardStatus) {
					s.State = wizardStateNeedRouterSetup
					s.Message = "仍在等待路由器设密完成；设好密码后点击「继续自动装机」即可立即完成配对。"
				}, "等待设密轮询达到单轮上限，保持待操作提示")
				return
			}
		}
	}

	// Attempt automatic silent pairing (or pair_code claim if provided)
	if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.State = wizardStateRunning
		s.Step = 6
		s.StepTitle = "路由器设密与自动配对"
		s.ProgressPct = 96
		s.GatewayIP = gatewayIP
		s.RouterURL = routerURL
		s.Message = "正在与路由器建立安全配对..."
	}, "正在执行本地自动配对", activePasscode) {
		return
	}

	creds, needsPairCode, err := e.deps.tryAutoPair(ctx, gatewayIP, 80, pairCode)
	if ctx.Err() != nil {
		return
	}
	if err == nil && strings.TrimSpace(creds.McpToken) != "" {
		var subnetSwitchNote string
		var subnetFallbackNote string
		shouldSwitchSubnet := (fp.NeedsOnboarding != nil && *fp.NeedsOnboarding) && strings.TrimSpace(gatewayIP) == wizardCollisionSubnetOldIP
		if shouldSwitchSubnet && e.deps.switchDefaultLANSubnet != nil {
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.ProgressPct = 98
				s.Message = "正在将新装路由器网段从 192.168.1.1 安全切换至 192.168.123.1/24（防与光猫冲突）..."
			}, "检测到新装路由器仍处于默认 192.168.1.1，开始安全切换至 192.168.123.1/24", activePasscode)
			if newIP, switched, note := e.deps.switchDefaultLANSubnet(ctx, gatewayIP, 80, setupCookies, creds.McpToken, activePasscode); switched && newIP != "" {
				creds = rewritePairingCredsRouterIP(creds, newIP, 80)
				gatewayIP = newIP
				routerURL = RouterBaseURL(newIP, 80) + "/"
				subnetSwitchNote = note
				if e.deps.onRouterCookies != nil && len(setupCookies) > 0 {
					e.deps.onRouterCookies(RouterBaseURL(newIP, 80), setupCookies)
				}
				if passcodeSaved && savedPasscodePath != "" && activePasscode != "" {
					_ = SaveRouterPasscodeAt(savedPasscodePath, SavedRouterPasscode{
						Passcode:  activePasscode,
						GatewayIP: newIP,
						Model:     curModel,
						UpdatedAt: e.now().UTC().Format(time.RFC3339),
					})
				}
			} else {
				fallbackMsg := strings.TrimSpace(note)
				if fallbackMsg == "" {
					fallbackMsg = "未自动切至 192.168.123.1，已安全保留 192.168.1.1（稍后可在路由器后台手动调整 LAN 网段）"
				}
				subnetFallbackNote = fallbackMsg
				e.updateLocked(seq, func(_ *OnboardWizardStatus) {}, fallbackMsg, activePasscode)
			}
		}
		if e.deps.onPaired != nil {
			e.deps.onPaired(creds)
		}
		doneMsg := fmt.Sprintf("已成功刷入成蹊 CairnOS（管理地址 %s），默认 Wi-Fi：OpenWrt / OpenWrt-5G（12345678）。", routerURL)
		doneLog := "自动配对成功，已成功刷入成蹊 CairnOS（管理地址 " + routerURL + "，" + wizardDefaultWiFiInfo + "）"
		if subnetSwitchNote != "" {
			doneMsg = fmt.Sprintf("已成功刷入成蹊 CairnOS（管理地址已自动切至 %s 防光猫撞 IP），默认 Wi-Fi：OpenWrt / OpenWrt-5G（12345678）。", routerURL)
			doneLog = subnetSwitchNote + "；" + doneLog
		} else if subnetFallbackNote != "" {
			doneMsg = fmt.Sprintf("已成功刷入成蹊 CairnOS（当前仍使用 %s；网段自动切换回退：%s），默认 Wi-Fi：OpenWrt / OpenWrt-5G（12345678）。", routerURL, subnetFallbackNote)
			doneLog = subnetFallbackNote + "；" + doneLog
		}
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateDone
			s.Step = 6
			s.StepTitle = "已成功刷入成蹊 CairnOS 并完成配对"
			s.ProgressPct = 100
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.NeedsPairCode = false
			s.FallbackAction = ""
			s.ErrorDetail = ""
			s.DefaultWiFiInfo = wizardDefaultWiFiInfo
			if passcodeSaved {
				s.PasscodeSaved = true
				s.PasscodeSavedPath = savedPasscodePath
			}
			s.Message = doneMsg
		}, doneLog, activePasscode)
		return
	}

	if needsPairCode {
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateNeedRouterSetup
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 95
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.NeedsPairCode = true
			s.ErrorDetail = ""
			s.Message = "路由器已完成设密，请输入路由器管理台显示的 8 位配对码完成最后一步配对。"
		}, "路由器已设密但未命中免弹窗窗口，提示用户输入 8 位配对码")
		return
	}

	errMsg := "自动配对失败"
	if err != nil {
		errMsg = err.Error()
	}
	e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.State = wizardStateError
		s.Step = 6
		s.StepTitle = "路由器设密与自动配对"
		s.Message = "自动配对失败，请重试或使用 8 位配对码接入"
		s.ErrorDetail = errMsg
	}, "自动配对失败: "+errMsg)
}

// isCudyFirstBootHTML checks whether a Cudy stock LuCI page is in the first-time
// "Create an administrator password" state (English or Chinese).
func isCudyFirstBootHTML(body string) bool {
	if strings.TrimSpace(body) == "" {
		return false
	}
	low := strings.ToLower(body)
	if strings.Contains(low, "create an administrator password") {
		return true
	}
	if strings.Contains(body, "创建管理员密码") {
		return true
	}
	if strings.Contains(low, "luci_password_create") || strings.Contains(low, "cbi-create-password") {
		return true
	}
	return false
}

// detectCudyFirstBootPage performs a read-only GET on /cgi-bin/luci/ (following at most 1
// same-origin meta-refresh hop) to detect the uninitialized first-boot password creation screen
// WITHOUT submitting any login POST or consuming any anti-bruteforce attempts.
func detectCudyFirstBootPage(ctx context.Context, td *onboardToolDeps, gatewayIP string, port int) (bool, error) {
	cleanIP, err := validateRFC1918IP(gatewayIP)
	if err != nil {
		return false, err
	}
	cleanPort, err := validateOnboardPort(port)
	if err != nil {
		return false, err
	}
	baseURL := RouterBaseURL(cleanIP, cleanPort)
	client := td.newDirectLANClient(8 * time.Second)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+cudyLuciLoginPath, nil)
	if err != nil {
		return false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, cudyMaxHTMLResponseBytes))
	resp.Body.Close()
	body := string(raw)
	if isCudyFirstBootHTML(body) {
		return true, nil
	}

	// Follow at most 1 same-origin <meta http-equiv="refresh"> hop
	if hopURL := extractMetaRefreshSameOriginURL(resp.Request, baseURL, body); hopURL != "" {
		hopReq, hErr := http.NewRequestWithContext(ctx, http.MethodGet, hopURL, nil)
		if hErr == nil {
			if hopResp, dErr := client.Do(hopReq); dErr == nil {
				hopRaw, _ := io.ReadAll(io.LimitReader(hopResp.Body, cudyMaxHTMLResponseBytes))
				hopResp.Body.Close()
				if isCudyFirstBootHTML(string(hopRaw)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func defaultWizardTryAutoPair(ctx context.Context, td *onboardToolDeps, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
	rc := NewRouterClient(gatewayIP, port)
	rc.HTTP = td.newDirectLANClient(12 * time.Second)

	if strings.TrimSpace(pairCode) != "" {
		creds, err := rc.ClaimPairCode(ctx, pairCode, DefaultClientID(), HostDisplayName())
		if err != nil {
			return PairingCache{}, true, err
		}
		return creds, false, nil
	}

	// Mode A: POST /api/pairing/request — if router pre-authorization window is active (CairnOS #22),
	// it returns mcp_token immediately with zero popups!
	reqID, imm, err := rc.CreatePairRequest(ctx, DefaultClientID(), HostDisplayName())
	if err != nil {
		return PairingCache{}, true, err
	}
	if imm != nil && strings.TrimSpace(imm.McpToken) != "" {
		return *imm, false, nil
	}
	if reqID == "" {
		return PairingCache{}, true, fmt.Errorf("路由器未返回自动配对凭据")
	}

	// Brief 4-second check in case router approves asynchronously, otherwise ask for 8-digit pair code
	creds, waitErr := rc.WaitWebApproval(ctx, reqID, 2*time.Second, 4*time.Second, nil)
	if waitErr == nil && strings.TrimSpace(creds.McpToken) != "" {
		return creds, false, nil
	}
	return PairingCache{}, true, nil
}

// -----------------------------------------------------------------------------
// WebPanel HTTP Handlers (strict 127.0.0.1 same-origin protected)
// -----------------------------------------------------------------------------

// validateCairnOSAdminPassword mirrors CairnOS's validateAdminPasscode rules
// (8~64 printable ASCII characters, no whitespace or control characters).
// Never echoes the password value in error messages.
func validateCairnOSAdminPassword(pass string) error {
	if len(pass) < 8 || len(pass) > 64 {
		return fmt.Errorf("路由器管理密码长度须为 8~64 位字符")
	}
	for i := 0; i < len(pass); i++ {
		if pass[i] <= 0x20 || pass[i] >= 0x7f {
			return fmt.Errorf("路由器管理密码仅支持可见英文、数字及符号，不能包含空格或控制字符")
		}
	}
	return nil
}

func defaultWizardSetupRouterPassword(ctx context.Context, td *onboardToolDeps, gatewayIP string, port int, password string) ([]*http.Cookie, error) {
	cleanIP, err := validateRFC1918IP(gatewayIP)
	if err != nil {
		return nil, err
	}
	if cleanIP == cudyProtectedProdGatewayIP {
		return nil, fmt.Errorf("安全拦截：禁止对生产主力路由 %s 执行初始化设密", cudyProtectedProdGatewayIP)
	}
	if port <= 0 {
		port = 80
	}
	baseURL := RouterBaseURL(cleanIP, port)
	bodyBytes, err := json.Marshal(map[string]any{
		"passcode":                password,
		"accept_compliance":       true,
		"authorize_local_desktop": true,
	})
	if err != nil {
		return nil, fmt.Errorf("构造初始化设密请求失败")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/onboarding/complete", strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, fmt.Errorf("创建路由器设密请求失败")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	client := newRouterManageHTTPClient(15 * time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接路由器设密接口失败，请确认网线连接正常: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	if resp.StatusCode != http.StatusOK {
		if msg, _ := doc["error"].(string); strings.TrimSpace(msg) != "" {
			return nil, fmt.Errorf("%s", strings.TrimSpace(msg))
		}
		return nil, fmt.Errorf("路由器设密返回 HTTP %d", resp.StatusCode)
	}
	return resp.Cookies(), nil
}

// rewritePairingCredsRouterIP updates RouterIP, McpURL, and direct LAN BusURL after a confirmed
// LAN subnet switch (while preserving any local loopback roaming BusURL).
func rewritePairingCredsRouterIP(creds PairingCache, newIP string, port int) PairingCache {
	if port <= 0 {
		port = DefaultRouterPort
	}
	creds.RouterIP = newIP
	creds.RouterPort = port
	creds.McpURL = McpEndpointURL(newIP, port, DefaultMcpPath)
	if loopbackBaseFromBusURL(creds.BusURL) == "" {
		creds.BusURL = BusEndpointURL(newIP, port)
	}
	return creds
}

// refreshEthernetDHCPWithRunner runs ipconfig /release + /renew ONLY for the specified
// physical ethernet adapter names so Windows sends a fresh DHCPDISCOVER on LAN subnet changes.
// It never touches Wi-Fi or unrelated adapters.
func refreshEthernetDHCPWithRunner(
	ctx context.Context,
	ethernetNames []string,
	runCmd func(ctx context.Context, name string, args ...string) (string, error),
) []string {
	if runCmd == nil {
		return []string{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	refreshed := make([]string, 0, len(ethernetNames))
	seen := make(map[string]struct{}, len(ethernetNames))
	for _, rawName := range ethernetNames {
		name := strings.TrimSpace(rawName)
		if name == "" || strings.ContainsAny(name, "\r\n\x00*?") || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "-") {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		relCtx, relCancel := context.WithTimeout(ctx, 8*time.Second)
		_, _ = runCmd(relCtx, "ipconfig", "/release", name)
		relCancel()
		renCtx, renCancel := context.WithTimeout(ctx, 12*time.Second)
		_, err := runCmd(renCtx, "ipconfig", "/renew", name)
		renCancel()
		if err == nil {
			refreshed = append(refreshed, name)
		}
	}
	return refreshed
}

// ipv4Slash24Prefix returns "a.b.c." for a valid IPv4 string, or "" otherwise.
func ipv4Slash24Prefix(ipStr string) string {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return ""
	}
	v4 := ip.To4()
	if v4 == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.", v4[0], v4[1], v4[2])
}

// findDirectRouterEthernetAdapters captures the exact physical ethernet adapter name(s)
// connected to oldIP (matching Gateway == oldIP or same /24 prefix) BEFORE safe-apply.
// It strictly ignores Wi-Fi and unrelated adapter types.
func findDirectRouterEthernetAdapters(ctx context.Context, td *onboardToolDeps, oldIP string) []string {
	if td == nil || td.collectNICs == nil {
		return nil
	}
	nics := td.collectNICs(ctx)
	cleanOldIP := strings.TrimSpace(oldIP)
	prefix := ipv4Slash24Prefix(cleanOldIP)
	var targeted []string
	var fallbackUpEth []string
	seen := make(map[string]struct{})
	addUnique := func(dst *[]string, name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		*dst = append(*dst, name)
	}
	for _, nic := range nics {
		if nic.Type != "ethernet" || strings.TrimSpace(nic.Name) == "" {
			continue
		}
		if strings.TrimSpace(nic.Gateway) == cleanOldIP || (prefix != "" && strings.HasPrefix(strings.TrimSpace(nic.IPv4), prefix)) {
			addUnique(&targeted, nic.Name)
		} else if nic.Status == "up" {
			fallbackUpEth = append(fallbackUpEth, strings.TrimSpace(nic.Name))
		}
	}
	if len(targeted) > 0 {
		return targeted
	}
	var out []string
	for _, name := range fallbackUpEth {
		addUnique(&out, name)
	}
	return out
}

// findEthernetIPv4InSubnet locates an IPv4 address in targetGatewayIP's /24 subnet on one of the
// targeted physical ethernet adapters (or, as a secondary match, any physical ethernet adapter in
// that /24). It never returns Wi-Fi or non-ethernet IPv4 addresses.
func findEthernetIPv4InSubnet(ctx context.Context, td *onboardToolDeps, preferredNames []string, targetGatewayIP string) net.IP {
	if td == nil || td.collectNICs == nil {
		return nil
	}
	prefix := ipv4Slash24Prefix(targetGatewayIP)
	if prefix == "" {
		return nil
	}
	preferredSet := make(map[string]struct{}, len(preferredNames))
	for _, n := range preferredNames {
		if tn := strings.TrimSpace(n); tn != "" {
			preferredSet[tn] = struct{}{}
		}
	}
	nics := td.collectNICs(ctx)
	var fallbackIP net.IP
	for _, nic := range nics {
		if nic.Type != "ethernet" {
			continue
		}
		ipStr := strings.TrimSpace(nic.IPv4)
		if !strings.HasPrefix(ipStr, prefix) {
			continue
		}
		parsed := net.ParseIP(ipStr)
		if parsed == nil {
			continue
		}
		v4 := parsed.To4()
		if v4 == nil || v4.String() == strings.TrimSpace(targetGatewayIP) {
			continue
		}
		if _, ok := preferredSet[strings.TrimSpace(nic.Name)]; ok {
			return v4
		}
		if fallbackIP == nil {
			fallbackIP = v4
		}
	}
	return fallbackIP
}

func buildBoundConfirmClient(td *onboardToolDeps, timeout time.Duration, localIP net.IP) *http.Client {
	if td != nil && td.confirmClientFactory != nil {
		if c := td.confirmClientFactory(timeout, localIP); c != nil {
			return c
		}
	}
	if td != nil {
		return td.newDirectLANClientWithLocalIP(timeout, localIP)
	}
	return (&onboardToolDeps{}).newDirectLANClientWithLocalIP(timeout, localIP)
}

// renewDirectRouterEthernetDHCP renews DHCP ONLY on the physical ethernet adapter connected
// to oldIP (matching Gateway == oldIP or same /24 prefix), avoiding slow full-NIC iteration.
func renewDirectRouterEthernetDHCP(ctx context.Context, td *onboardToolDeps, oldIP string) {
	if td == nil || td.refreshDHCP == nil {
		return
	}
	targeted := findDirectRouterEthernetAdapters(ctx, td, oldIP)
	if len(targeted) > 0 {
		_ = td.refreshDHCP(ctx, targeted)
	}
}

const (
	wizardSafeApplyDialTimeout    = 3 * time.Second
	wizardSafeApplyRequestTimeout = 8 * time.Second
)

// newSafeApplyHTTPClient builds the direct-LAN HTTP client for POST /api/network/safe-apply.
// Keeping dial timeout (3s) strictly shorter than the overall request timeout (8s) ensures:
//   - unreachable hosts fail fast during dial (Op=="dial") and are NOT treated as post-send disconnects;
//   - a router that accepts safe-apply and immediately reloads br-lan times out within 8s instead of
//     hanging 30s and missing the 90s safe-confirm watchdog window.
func newSafeApplyHTTPClient(td *onboardToolDeps) *http.Client {
	if td != nil && td.lanTransport != nil {
		return td.newDirectLANClient(wizardSafeApplyRequestTimeout)
	}
	return &http.Client{
		Timeout: wizardSafeApplyRequestTimeout,
		Transport: &http.Transport{
			Proxy:       nil, // Direct LAN only; never route through system/VPN proxy
			DialContext: newDirectLANDialer(wizardSafeApplyDialTimeout, nil).DialContext,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// isSafeApplyExpectedDisconnectErr distinguishes a post-request transport disconnect/timeout
// (expected when the router immediately reloads br-lan from 192.168.1.1 to 192.168.123.1) from
// a failure to connect to the router at all (connection refused, no route, dial timeout, cancel).
func isSafeApplyExpectedDisconnectErr(err error, requestSent bool) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && strings.EqualFold(opErr.Op, "dial") {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, neverConnectSig := range []string{
		"connection refused",
		"connectex",
		"no route to host",
		"network is unreachable",
		"host is unreachable",
		"no such host",
		"dial tcp",
		"dial udp",
	} {
		if strings.Contains(msg, neverConnectSig) {
			return false
		}
	}
	if requestSent {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if opErr != nil {
		switch strings.ToLower(opErr.Op) {
		case "read", "readfrom", "write":
			return true
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	for _, disconnectSig := range []string{
		"wsarecv",
		"connection aborted",
		"connection reset",
		"broken pipe",
		"an established connection was aborted",
		"forcibly closed",
		"server closed idle connection",
		"client.timeout exceeded",
		"awaiting headers",
		"use of closed network connection",
		"eof",
	} {
		if strings.Contains(msg, disconnectSig) {
			return true
		}
	}
	return false
}

// defaultWizardSwitchDefaultLANSubnet safely migrates a freshly-installed CairnOS router
// off the default 192.168.1.1 subnet (which collides with Chinese ISP optical modems) onto
// 192.168.123.1/24 via CairnOS's dual-address watchdog API (/api/network/safe-apply + safe-confirm).
// Strict safety guard: ONLY executes when oldIP == "192.168.1.1"; any other IP is a guaranteed no-op.
// Never silently swallows errors: any non-200 status, JSON error, or timeout returns a clear
// redacted diagnostic note for the wizard log (never containing the passcode).
func defaultWizardSwitchDefaultLANSubnet(ctx context.Context, td *onboardToolDeps, oldIP string, port int, cookies []*http.Cookie, mcpToken string, confirmPasscode string) (string, bool, string) {
	return defaultWizardSwitchDefaultLANSubnetWithTimings(ctx, td, oldIP, port, cookies, mcpToken, confirmPasscode, 4500*time.Millisecond, 2*time.Second, 15)
}

func defaultWizardSwitchDefaultLANSubnetWithTimings(
	ctx context.Context,
	td *onboardToolDeps,
	oldIP string,
	port int,
	cookies []*http.Cookie,
	mcpToken string,
	confirmPasscode string,
	waitBeforeRenew time.Duration,
	pollEvery time.Duration,
	maxAttempts int,
) (string, bool, string) {
	if strings.TrimSpace(oldIP) != wizardCollisionSubnetOldIP {
		return oldIP, false, ""
	}
	if port <= 0 {
		port = 80
	}
	if waitBeforeRenew <= 0 {
		waitBeforeRenew = 4500 * time.Millisecond
	}
	if pollEvery <= 0 {
		pollEvery = 2 * time.Second
	}
	if maxAttempts <= 0 {
		maxAttempts = 15
	}
	oldBase := RouterBaseURL(wizardCollisionSubnetOldIP, port)
	newBase := RouterBaseURL(wizardTargetSafeLANIP, port)

	// Capture the exact physical Ethernet adapter(s) connected to 192.168.1.1 BEFORE safe-apply
	// reloads netifd/dnsmasq, so we strictly release/renew ONLY those Ethernet NIC(s) and never Wi-Fi.
	targetedEthNames := findDirectRouterEthernetAdapters(ctx, td, oldIP)

	client := newSafeApplyHTTPClient(td)
	defer client.CloseIdleConnections()

	applyBody := map[string]any{
		"action": "lan",
		"payload": map[string]any{
			"ipaddr":  wizardTargetSafeLANIP,
			"netmask": wizardTargetSafeLANMask,
		},
	}
	if strings.TrimSpace(confirmPasscode) != "" {
		applyBody["confirm_passcode"] = confirmPasscode
	}
	applyPayload, err := json.Marshal(applyBody)
	if err != nil {
		return oldIP, false, "构造网段切换请求失败，已安全保留 192.168.1.1"
	}
	var applyRequestSent atomic.Bool
	traceCtx := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				applyRequestSent.Store(true)
			}
		},
	})
	applyReq, err := http.NewRequestWithContext(traceCtx, http.MethodPost, oldBase+"/api/network/safe-apply", bytes.NewReader(applyPayload))
	if err != nil {
		return oldIP, false, "创建网段切换请求失败，已安全保留 192.168.1.1"
	}
	applyReq.Header.Set("Content-Type", "application/json")
	applyReq.Header.Set("Origin", oldBase)
	applyReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
	if strings.TrimSpace(confirmPasscode) != "" {
		applyReq.Header.Set("X-Cairn-Confirm", confirmPasscode)
	}
	for _, c := range cookies {
		if c != nil {
			applyReq.AddCookie(c)
		}
	}
	if len(cookies) == 0 && strings.TrimSpace(mcpToken) != "" {
		applyReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(mcpToken))
	}

	applyDisconnected := false
	var confirmPayload []byte

	applyResp, err := client.Do(applyReq)
	if err != nil {
		if isSafeApplyExpectedDisconnectErr(err, applyRequestSent.Load()) {
			applyDisconnected = true
			confirmPayload = []byte(`{}`)
			log.Printf("[onboard] safe-apply 发出后旧连接断开（%s）：路由器已开始切换网段导致旧连接中断，继续执行以太网 DHCP 续租与 192.168.123.1 确认", redactWizardSecrets(err.Error(), confirmPasscode))
		} else {
			return oldIP, false, redactWizardSecrets(fmt.Sprintf("请求切换 192.168.123.1 失败（%v），已安全保留 192.168.1.1", err), confirmPasscode)
		}
	} else {
		applyRaw, readErr := io.ReadAll(io.LimitReader(applyResp.Body, 32*1024))
		applyResp.Body.Close()
		if applyResp.StatusCode != http.StatusOK {
			var errDoc map[string]any
			_ = json.Unmarshal(applyRaw, &errDoc)
			reason := extractJSONString(errDoc, "error")
			if reason == "" {
				reason = cudyResponseSnippet(string(applyRaw), 120)
			}
			reason = redactWizardSecrets(reason, confirmPasscode)
			if reason != "" {
				return oldIP, false, fmt.Sprintf("路由器拒绝切换 192.168.123.1（HTTP %d：%s），已安全保留 192.168.1.1", applyResp.StatusCode, reason)
			}
			return oldIP, false, fmt.Sprintf("路由器拒绝切换 192.168.123.1（HTTP %d），已安全保留 192.168.1.1", applyResp.StatusCode)
		}
		if readErr != nil && isSafeApplyExpectedDisconnectErr(readErr, true) {
			applyDisconnected = true
			confirmPayload = []byte(`{}`)
			log.Printf("[onboard] safe-apply 响应体读取阶段旧连接断开（%s）：路由器已开始切换网段，继续执行以太网 DHCP 续租与 192.168.123.1 确认", redactWizardSecrets(readErr.Error(), confirmPasscode))
		} else {
			var applyDoc map[string]any
			if err := json.Unmarshal(applyRaw, &applyDoc); err != nil {
				return oldIP, false, fmt.Sprintf("解析 safe-apply 响应 JSON 失败（%v），已安全保留 192.168.1.1", err)
			}
			changeID := extractJSONString(applyDoc, "id")
			confirmToken := extractJSONString(applyDoc, "confirm_token")
			if changeID == "" || confirmToken == "" {
				return oldIP, false, "safe-apply 响应缺少 id 或 confirm_token，已安全保留 192.168.1.1"
			}
			confirmPayload, err = json.Marshal(map[string]any{
				"id":            changeID,
				"confirm_token": confirmToken,
			})
			if err != nil {
				return oldIP, false, "构造 safe-confirm 请求失败，已安全保留 192.168.1.1"
			}
		}
	}

	// Wait ~4.5s for router netifd/dnsmasq reload, then release+renew ONLY the targeted ethernet NIC(s).
	waitTimer := time.NewTimer(waitBeforeRenew)
	select {
	case <-ctx.Done():
		waitTimer.Stop()
		return oldIP, false, "网段切换等待阶段被取消或超时，已安全保留 192.168.1.1"
	case <-waitTimer.C:
	}

	refreshTargetedEthernet := func() {
		if td == nil || td.refreshDHCP == nil {
			return
		}
		if len(targetedEthNames) > 0 {
			_ = td.refreshDHCP(ctx, targetedEthNames)
			return
		}
		renewDirectRouterEthernetDHCP(ctx, td, oldIP)
	}
	refreshTargetedEthernet()

	boundLocalIP := findEthernetIPv4InSubnet(ctx, td, targetedEthNames, wizardTargetSafeLANIP)
	confirmClient := buildBoundConfirmClient(td, 3*time.Second, boundLocalIP)
	defer func() {
		if confirmClient != nil {
			confirmClient.CloseIdleConnections()
		}
	}()
	retriedDHCP := false
	retryDHCPAttempt := 3
	if maxAttempts <= 4 {
		retryDHCPAttempt = 1
	}

	confirmed := false
	lastConfirmErr := ""
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx.Err() != nil {
			lastConfirmErr = ctx.Err().Error()
			break
		}
		if boundLocalIP == nil {
			if attempt >= retryDHCPAttempt && !retriedDHCP {
				retriedDHCP = true
				refreshTargetedEthernet()
			}
			if ethIP := findEthernetIPv4InSubnet(ctx, td, targetedEthNames, wizardTargetSafeLANIP); ethIP != nil {
				boundLocalIP = ethIP
				if confirmClient != nil {
					confirmClient.CloseIdleConnections()
				}
				confirmClient = buildBoundConfirmClient(td, 3*time.Second, boundLocalIP)
			}
		}
		cReq, cErr := http.NewRequestWithContext(ctx, http.MethodPost, newBase+"/api/network/safe-confirm", bytes.NewReader(confirmPayload))
		if cErr == nil {
			cReq.Header.Set("Content-Type", "application/json")
			if applyDisconnected {
				// When safe-apply disconnected before returning id/confirm_token, confirm via
				// CairnOS's same-origin authenticated session path (handleNetworkSafeConfirm).
				cReq.Header.Set("Origin", newBase)
				for _, c := range cookies {
					if c != nil {
						cReq.AddCookie(c)
					}
				}
				if len(cookies) == 0 && strings.TrimSpace(mcpToken) != "" {
					cReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(mcpToken))
				}
			} else {
				cReq.Header.Set("Origin", oldBase)
			}
			cReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
			if cResp, dErr := confirmClient.Do(cReq); dErr == nil {
				cRaw, _ := io.ReadAll(io.LimitReader(cResp.Body, 8*1024))
				cResp.Body.Close()
				if cResp.StatusCode == http.StatusOK {
					confirmed = true
					break
				}
				lastConfirmErr = fmt.Sprintf("HTTP %d %s", cResp.StatusCode, cudyResponseSnippet(string(cRaw), 80))
			} else {
				lastConfirmErr = dErr.Error()
			}
		}
		if attempt < maxAttempts-1 {
			t := time.NewTimer(pollEvery)
			select {
			case <-ctx.Done():
				t.Stop()
				return oldIP, false, "轮询确认 192.168.123.1 超时，已安全保留 192.168.1.1（路由器看门狗将自动回滚）"
			case <-t.C:
			}
		}
	}

	if !confirmed {
		detail := redactWizardSecrets(strings.TrimSpace(lastConfirmErr), confirmPasscode)
		if detail != "" {
			return oldIP, false, fmt.Sprintf("新网段 192.168.123.1 在 %d 次探测后未确认（%s），已安全保留 192.168.1.1（路由器看门狗将自动保持原网段连通）", maxAttempts, detail)
		}
		return oldIP, false, "新网段 192.168.123.1 暂未完成确认，已安全保留 192.168.1.1（路由器看门狗将自动保持原网段连通）"
	}

	// Best-effort finish transition so the old 192.168.1.1 secondary address is cleaned up promptly.
	// Reuses the LocalAddr-bound confirmClient so dual-NIC Windows never leaks this call out Wi-Fi.
	if finReq, fErr := http.NewRequestWithContext(ctx, http.MethodPost, newBase+"/api/network/lan-transition/finish", bytes.NewReader([]byte(`{}`))); fErr == nil {
		finReq.Header.Set("Content-Type", "application/json")
		finReq.Header.Set("Origin", newBase)
		finReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))
		for _, c := range cookies {
			if c != nil {
				finReq.AddCookie(c)
			}
		}
		if len(cookies) == 0 && strings.TrimSpace(mcpToken) != "" {
			finReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(mcpToken))
		}
		if finResp, dErr := confirmClient.Do(finReq); dErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(finResp.Body, 4*1024))
			finResp.Body.Close()
		}
	}

	return wizardTargetSafeLANIP, true, "已自动将新装路由器网段从 192.168.1.1 切换至 192.168.123.1/24（避免与光猫冲突）"
}

// SetupRouterAndPair performs in-app CairnOS first-time admin password setup over direct LAN
// (POST /api/onboarding/complete with authorize_local_desktop=true) and immediately invokes
// tryAutoPair so Step 6 jumps from 92% -> 100% Done with zero browser jump.
// Password is NEVER logged or persisted to disk.
func (e *OnboardWizardEngine) SetupRouterAndPair(ctx context.Context, req OnboardWizardSetupRouterRequest) (OnboardWizardStatus, int, error) {
	if !req.AcceptCompliance {
		return e.Status(), http.StatusBadRequest, fmt.Errorf("请先勾选同意《用户服务协议》")
	}
	pass := req.Password
	confirm := req.ConfirmPassword
	if err := validateCairnOSAdminPassword(pass); err != nil {
		return e.Status(), http.StatusBadRequest, err
	}
	if pass != confirm {
		return e.Status(), http.StatusBadRequest, fmt.Errorf("两次输入的管理密码不一致，请核对后重试")
	}

	e.mu.Lock()
	if e.status.State == wizardStateRunning && e.status.Step >= 1 && e.status.Step < 6 {
		e.mu.Unlock()
		return e.Status(), http.StatusConflict, fmt.Errorf("当前正在执行刷机流程，请等待路由器上线后再设置管理密码")
	}
	gw := strings.TrimSpace(req.GatewayIP)
	if gw == "" {
		gw = strings.TrimSpace(e.status.GatewayIP)
	}
	if gw == "" {
		gw = "192.168.123.1"
	}
	e.mu.Unlock()

	cleanIP, err := validateRFC1918IP(gw)
	if err != nil {
		return e.Status(), http.StatusBadRequest, err
	}
	if cleanIP == cudyProtectedProdGatewayIP {
		return e.Status(), http.StatusForbidden, fmt.Errorf("安全拦截：禁止对生产主力路由 %s 执行初始化设密", cudyProtectedProdGatewayIP)
	}

	// Cancel any lingering background setup poller and claim the active sequence
	e.mu.Lock()
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	e.runSeq++
	seq := e.runSeq
	routerURL := RouterBaseURL(cleanIP, 80) + "/"
	e.status.OK = true
	e.status.State = wizardStateRunning
	e.status.Step = 6
	e.status.StepTitle = "路由器设密与自动配对"
	e.status.ProgressPct = 94
	e.status.GatewayIP = cleanIP
	e.status.RouterURL = routerURL
	e.status.NeedsPairCode = false
	e.status.ErrorDetail = ""
	e.status.Message = "正在通过局域网直连提交路由器管理密码并授权本机..."
	e.status.UpdatedAt = e.now().Format(time.RFC3339)
	e.appendLogLocked("正在向路由器提交初始化管理密码（密码零落盘、不打日志）")
	e.mu.Unlock()

	cookies, setupErr := e.deps.setupRouterPassword(ctx, cleanIP, 80, pass)
	if setupErr != nil {
		safeErr := redactWizardSecrets(setupErr.Error(), pass)
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateNeedRouterSetup
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 92
			s.GatewayIP = cleanIP
			s.RouterURL = routerURL
			s.ErrorDetail = safeErr
			s.Message = "设置路由器管理密码失败，请核对提示后重试或点击「打开路由器设密页」。"
		}, "路由器初始化设密失败: "+safeErr, pass)
		return e.Status(), http.StatusBadRequest, fmt.Errorf("%s", safeErr)
	}

	if e.deps.onRouterCookies != nil && len(cookies) > 0 {
		e.deps.onRouterCookies(RouterBaseURL(cleanIP, 80), cookies)
	}

	passcodeSaved := false
	savedPasscodePath := ""
	e.mu.Lock()
	curModel := e.status.DeviceModel
	e.mu.Unlock()
	if storePath := strings.TrimSpace(e.deps.passcodeStorePathFn()); storePath != "" {
		if saveErr := SaveRouterPasscodeAt(storePath, SavedRouterPasscode{
			Passcode:  pass,
			GatewayIP: cleanIP,
			Model:     curModel,
			UpdatedAt: e.now().UTC().Format(time.RFC3339),
		}); saveErr == nil {
			passcodeSaved = true
			savedPasscodePath = storePath
		}
	}

	e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.State = wizardStateRunning
		s.Step = 6
		s.StepTitle = "路由器设密与自动配对"
		s.ProgressPct = 96
		s.GatewayIP = cleanIP
		s.RouterURL = routerURL
		s.PasscodeSaved = passcodeSaved
		s.PasscodeSavedPath = savedPasscodePath
		s.ErrorDetail = ""
		s.Message = "路由器管理密码设置成功，正在自动完成本机配对..."
	}, "路由器管理密码设置成功，触发自动静默配对", pass)

	creds, needsPairCode, pairErr := e.deps.tryAutoPair(ctx, cleanIP, 80, "")
	if pairErr == nil && strings.TrimSpace(creds.McpToken) != "" {
		var subnetSwitchNote string
		var subnetFallbackNote string
		if cleanIP == wizardCollisionSubnetOldIP && e.deps.switchDefaultLANSubnet != nil {
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.ProgressPct = 98
				s.Message = "配对成功，正在将新装路由器网段从 192.168.1.1 安全切换至 192.168.123.1/24（防与光猫冲突）..."
			}, "检测到新装路由器仍处于默认 192.168.1.1，开始安全切换至 192.168.123.1/24", pass)
			if newIP, switched, note := e.deps.switchDefaultLANSubnet(ctx, cleanIP, 80, cookies, creds.McpToken, pass); switched && newIP != "" {
				creds = rewritePairingCredsRouterIP(creds, newIP, 80)
				cleanIP = newIP
				routerURL = RouterBaseURL(newIP, 80) + "/"
				subnetSwitchNote = note
				if e.deps.onRouterCookies != nil && len(cookies) > 0 {
					e.deps.onRouterCookies(RouterBaseURL(newIP, 80), cookies)
				}
				if passcodeSaved && savedPasscodePath != "" {
					_ = SaveRouterPasscodeAt(savedPasscodePath, SavedRouterPasscode{
						Passcode:  pass,
						GatewayIP: newIP,
						Model:     curModel,
						UpdatedAt: e.now().UTC().Format(time.RFC3339),
					})
				}
			} else {
				fallbackMsg := strings.TrimSpace(note)
				if fallbackMsg == "" {
					fallbackMsg = "未自动切至 192.168.123.1，已安全保留 192.168.1.1（稍后可在路由器后台手动调整 LAN 网段）"
				}
				subnetFallbackNote = fallbackMsg
				e.updateLocked(seq, func(_ *OnboardWizardStatus) {}, fallbackMsg, pass)
			}
		}
		if e.deps.onPaired != nil {
			e.deps.onPaired(creds)
		}
		doneMsg := "全部 6 步自动装机与配对已完成！" + wizardDefaultWiFiInfo + "，现在可以直接畅享稳定 AI 网络。"
		doneLog := "自动配对成功，一键全自动装机全部完成（" + wizardDefaultWiFiInfo + "）"
		if subnetSwitchNote != "" {
			doneMsg = "全部 6 步自动装机与配对已完成！管理地址已自动切至 " + cleanIP + "（防光猫撞 IP），" + wizardDefaultWiFiInfo + "。"
			doneLog = subnetSwitchNote + "；" + doneLog
		} else if subnetFallbackNote != "" {
			doneMsg = "全部 6 步自动装机与配对已完成！当前仍使用 " + cleanIP + "（网段自动切换回退：" + subnetFallbackNote + "），" + wizardDefaultWiFiInfo + "。"
			doneLog = subnetFallbackNote + "；" + doneLog
		}
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateDone
			s.Step = 6
			s.StepTitle = "装机与配对已完成"
			s.ProgressPct = 100
			s.GatewayIP = cleanIP
			s.RouterURL = routerURL
			s.NeedsPairCode = false
			s.FallbackAction = ""
			s.ErrorDetail = ""
			s.DefaultWiFiInfo = wizardDefaultWiFiInfo
			s.Message = doneMsg
		}, doneLog)
		return e.Status(), http.StatusOK, nil
	}

	if needsPairCode {
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateNeedRouterSetup
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 95
			s.GatewayIP = cleanIP
			s.RouterURL = routerURL
			s.NeedsPairCode = true
			s.ErrorDetail = ""
			s.Message = "路由器管理密码已设置完成！请输入路由器管理台显示的 8 位配对码完成最后一步配对。"
		}, "路由器设密已完成，请使用 8 位配对码完成配对")
		return e.Status(), http.StatusOK, nil
	}

	errMsg := "自动配对失败"
	if pairErr != nil {
		errMsg = redactWizardSecrets(pairErr.Error(), pass)
	}
	e.updateLocked(seq, func(s *OnboardWizardStatus) {
		s.State = wizardStateError
		s.Step = 6
		s.StepTitle = "路由器设密与自动配对"
		s.Message = "密码已设置，但自动配对失败，请点击「我已设密，继续配对」重试"
		s.ErrorDetail = errMsg
	}, "自动配对失败: "+errMsg, pass)
	return e.Status(), http.StatusBadGateway, fmt.Errorf("%s", errMsg)
}

func (wp *WebPanelServer) wizardEngine() *OnboardWizardEngine {
	wp.wizardOnce.Do(func() {
		if wp.wizard == nil {
			wp.wizard = NewOnboardWizardEngine(wp.app)
			wp.wizard.deps.onRouterCookies = wp.setRouterAdminCookies
		}
	})
	return wp.wizard
}

func (wp *WebPanelServer) handleOnboardWizardSetupRouter(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardWizardSetupRouterRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
	defer cancel()
	st, code, setupErr := wp.wizardEngine().SetupRouterAndPair(ctx, req)
	if setupErr != nil {
		writeJSON(w, code, map[string]any{
			"ok":     false,
			"error":  setupErr.Error(),
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardWizardStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	var req OnboardWizardStartRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "读取请求失败"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求 JSON 格式不正确"})
			return
		}
	}
	if req.CudyPassword != "" && (len(req.CudyPassword) < 8 || len(req.CudyPassword) > 64) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "Cudy 原厂管理密码长度必须在 8~64 位之间"})
		return
	}
	st := wp.wizardEngine().Start(req)
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardWizardStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	st := wp.wizardEngine().Status()
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardWizardCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	st := wp.wizardEngine().Cancel()
	writeJSON(w, http.StatusOK, st)
}

func (wp *WebPanelServer) handleOnboardWizardRevealFirmware(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	st := wp.wizardEngine().Status()
	target := strings.TrimSpace(st.IntermediatePath)
	if target == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "当前尚未下载过渡固件，请先点击「一键开始自动装机」"})
		return
	}
	// Verify target stays within allowed firmware base directories before revealing in Explorer
	absTarget, err := filepath.Abs(target)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "固件路径无效"})
		return
	}
	realTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "固件文件不存在或已移动"})
		return
	}
	td := wp.wizardEngine().deps.toolDeps
	allowed := false
	for _, base := range td.allowedFlashBaseDirs() {
		absBase, bErr := filepath.Abs(base)
		if bErr != nil {
			continue
		}
		realBase, sErr := filepath.EvalSymlinks(absBase)
		if sErr != nil {
			realBase = absBase
		}
		if isPathWithinBaseDir(realBase, realTarget) {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "安全限制：仅允许定位官方固件缓存目录内的文件"})
		return
	}
	revealFn := td.revealInExplorer
	if revealFn == nil {
		revealFn = revealInExplorerPlatform
	}
	if err := revealFn(realTarget); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": realTarget})
}
