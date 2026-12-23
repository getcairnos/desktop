package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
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

	wizardDefaultCudyPassword = "95020994"
	wizardMaxLogEntries       = 20
)

// OnboardWizardStartRequest is the optional JSON body for POST /api/onboard/wizard/start.
// CudyPassword is kept strictly in process memory, never persisted to disk, and never logged.
type OnboardWizardStartRequest struct {
	CudyPassword string `json:"cudy_password,omitempty"`
	Model        string `json:"model,omitempty"`
	PairCode     string `json:"pair_code,omitempty"`
}

// OnboardWizardStatus is the structured state snapshot returned by GET /api/onboard/wizard/status.
type OnboardWizardStatus struct {
	OK             bool     `json:"ok"`
	State          string   `json:"state"`
	Step           int      `json:"step"`
	StepTitle      string   `json:"step_title"`
	ProgressPct    int      `json:"progress_pct"`
	Message        string   `json:"message"`
	Logs           []string `json:"logs"`
	RouterURL      string   `json:"router_url,omitempty"`
	DetectedStage  string   `json:"detected_stage,omitempty"`
	DisconnectRisk bool     `json:"disconnect_risk"`
	ErrorDetail    string   `json:"error_detail,omitempty"`
	NeedsPairCode  bool     `json:"needs_pair_code,omitempty"`
	DeviceModel    string   `json:"device_model,omitempty"`
	GatewayIP      string   `json:"gateway_ip,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type onboardWizardDeps struct {
	toolDeps         *onboardToolDeps
	probeFirstBoot   func(ctx context.Context, gatewayIP string, port int) (bool, error)
	tryAutoPair      func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error)
	onPaired         func(creds PairingCache)
	openWrtPollEvery time.Duration
	openWrtTimeout   time.Duration
	cairnPollEvery   time.Duration
	cairnTimeout     time.Duration
	setupPollEvery   time.Duration
	setupTimeout     time.Duration
	nowFn            func() time.Time
}

// OnboardWizardEngine orchestrates the deterministic 6-step native flashing & pairing flow
// with zero external AI / WorkBuddy dependencies.
type OnboardWizardEngine struct {
	mu          sync.Mutex
	deps        onboardWizardDeps
	status      OnboardWizardStatus
	cancel      context.CancelFunc
	runSeq      uint64
	memPassword string // in-memory only; never written to disk or logs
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
	e.deps.tryAutoPair = func(ctx context.Context, gatewayIP string, port int, pairCode string) (PairingCache, bool, error) {
		return defaultWizardTryAutoPair(ctx, e.deps.toolDeps, gatewayIP, port, pairCode)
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
	e.status = e.initialIdleStatus()
	e.status.Message = "已取消自动装机，随时可重新点击开始。"
	snap := cloneWizardStatus(e.status)
	e.mu.Unlock()
	return snap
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
	defer func() {
		e.mu.Lock()
		if e.runSeq == seq {
			e.memPassword = ""
			e.cancel = nil
		}
		e.mu.Unlock()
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
			e.updateLocked(seq, func(s *OnboardWizardStatus) {
				s.State = wizardStateNeedFirstBootPassword
				s.Step = 3
				s.StepTitle = "刷入原厂过渡包"
				s.ProgressPct = 42
				s.RouterURL = routerURL
				s.Message = fmt.Sprintf("检测到原厂新机尚未创建密码，请先打开 %s 创建管理员密码（建议填 %s），完成后点击「我已创建，继续刷机」。", routerURL, wizardDefaultCudyPassword)
				s.ErrorDetail = ""
			}, "检测到首次未设密页面，已暂停（未消耗防爆破次数）等待用户创建密码", reqPw)
			return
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
				s.Message = "原厂过渡包刷写失败，已安全中止"
				s.ErrorDetail = errMsg
			}, "过渡包刷写失败: "+errMsg, pw)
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
		for _, ip := range []string{"192.168.123.1", "192.168.1.1"} {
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

	if fp.NeedsOnboarding != nil && *fp.NeedsOnboarding {
		if !e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateNeedRouterSetup
			s.Step = 6
			s.StepTitle = "路由器设密与自动配对"
			s.ProgressPct = 92
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.DetectedStage = "cairnos_ready"
			s.NeedsPairCode = false
			s.Message = fmt.Sprintf("请打开路由器设密页（%s）设置管理员密码并保持默认勾选「同时授权本机电脑助手」，设完后本页将自动完成配对…", routerURL)
			s.ErrorDetail = ""
		}, "路由器尚未初始化设密，等待用户完成设密（后台每 3 秒自动检测）") {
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
	}, "正在执行本地自动配对") {
		return
	}

	creds, needsPairCode, err := e.deps.tryAutoPair(ctx, gatewayIP, 80, pairCode)
	if ctx.Err() != nil {
		return
	}
	if err == nil && strings.TrimSpace(creds.McpToken) != "" {
		if e.deps.onPaired != nil {
			e.deps.onPaired(creds)
		}
		e.updateLocked(seq, func(s *OnboardWizardStatus) {
			s.State = wizardStateDone
			s.Step = 6
			s.StepTitle = "装机与配对已完成"
			s.ProgressPct = 100
			s.GatewayIP = gatewayIP
			s.RouterURL = routerURL
			s.NeedsPairCode = false
			s.ErrorDetail = ""
			s.Message = "全部 6 步自动装机与配对已完成！现在可以直接畅享稳定 AI 网络。"
		}, "自动配对成功，一键全自动装机全部完成")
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

func (wp *WebPanelServer) wizardEngine() *OnboardWizardEngine {
	wp.wizardOnce.Do(func() {
		if wp.wizard == nil {
			wp.wizard = NewOnboardWizardEngine(wp.app)
		}
	})
	return wp.wizard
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
