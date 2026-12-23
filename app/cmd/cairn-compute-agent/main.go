package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"cairnhelper/internal/computecore"
)

var (
	Version = "1.9.12"
	Commit  = "dev"
)

func main() {
	if err := runCLI(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "[ERROR] %v\n", err)
		os.Exit(1)
	}
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stdout)
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "init":
		return cmdInit(args[1:], stdout)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(args[1:], stdout)
	case "auth":
		return cmdAuth(args[1:], stdout, stderr)
	case "install-service":
		return cmdInstallService(args[1:])
	case "uninstall-service":
		return cmdUninstallService(args[1:])
	case "version", "-v", "--version":
		fmt.Fprintln(stdout, computecore.FormatVersionBanner("cairn-compute-agent", Version, Commit, runtime.GOOS, runtime.GOARCH))
		return nil
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("未知子命令: %s", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `cairn-compute-agent — 成蹊 CairnOS 远端 Linux/macOS 无头 CLI 算力节点

用法:
  cairn-compute-agent <command> [flags]

子命令:
  init               初始化配对并生成 0600 权限配置文件
  run                前台运行算力节点（支持 SIGHUP 热重载引擎、SIGTERM 0秒优雅下线）
  doctor             一键体检（CLI 探测、登录态、绑定安全审计、路由器连通性）
  auth               无头 OAuth 极简授权（claude | gemini | codex，私网受控回调转发）
  install-service    安装并启用 systemd 常驻服务（自动识别 root 系统级 / 非 root 用户级）
  uninstall-service  停止并彻底卸载 systemd 服务
  version            显示版本号、提交哈希与架构
`)
}

func cmdInit(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stdout)
	routerURL := fs.String("router", "", "目标成蹊路由器地址（例如 http://10.126.126.1 或 http://192.168.103.1）")
	pairCode := fs.String("pair-code", "", "路由器生成的配对码（与 --token 二选一）")
	hostToken := fs.String("token", "", "已有的路由器 HostToken（与 --pair-code 二选一）")
	nodeName := fs.String("node-name", "", "算力节点显示名称（默认取主机名）")
	nodeID := fs.String("node-id", "", "自定义节点 ID（默认自动生成）")
	bindIP := fs.String("bind", "", "网关监听私网/组网 IP（留空则自动识别组网/内网 IP；严禁 0.0.0.0 或公网 IP）")
	port := fs.Int("port", computecore.DefaultHeadlessGatewayPort, "本地 OpenAI 兼容网关端口")
	shareScope := fs.String("share-scope", computecore.ComputeShareScopeTeamShared, "共享范围（team_shared | self_only）")
	disableGW := fs.Bool("no-gateway", false, "仅启用出站长轮询，不监听入站 OpenAI 网关端口")
	warmup7d := fs.Bool("warmup-7d", false, "开启新号前 7 天温和养号软上限（claude-cli 默认 40 次/天、10 次/小时）")
	cfgPathFlag := fs.String("config", "", "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return err
	}

	rURL := strings.TrimSpace(*routerURL)
	if rURL == "" {
		return errors.New("必须指定 --router 参数（例如 --router http://10.126.126.1）")
	}
	if !strings.HasPrefix(strings.ToLower(rURL), "http://") && !strings.HasPrefix(strings.ToLower(rURL), "https://") {
		rURL = "http://" + rURL
	}
	rURL = strings.TrimRight(rURL, "/")

	// Fail-Closed check on explicit --bind before writing any config.
	cleanBind := strings.TrimSpace(*bindIP)
	if cleanBind != "" {
		validated, err := computecore.ValidateHeadlessBindIP(cleanBind)
		if err != nil {
			return err
		}
		cleanBind = validated
	}

	if *port < 1 || *port > 65535 {
		return fmt.Errorf("无效端口号: %d", *port)
	}

	nID := strings.TrimSpace(*nodeID)
	if nID == "" {
		nID = generateNodeID(runtime.GOOS)
	}
	nName := strings.TrimSpace(*nodeName)
	if nName == "" {
		nName = defaultNodeName()
	}

	tok := strings.TrimSpace(*hostToken)
	if tok == "" {
		if strings.TrimSpace(*pairCode) == "" {
			return errors.New("必须提供 --pair-code 或 --token")
		}
		rc := computecore.NewRouterClient(rURL, "cairn-compute-agent/"+Version)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		exchanged, err := rc.ClaimPairCode(ctx, *pairCode, nID, nName, Version)
		if err != nil {
			return fmt.Errorf("兑换配对码失败: %w", err)
		}
		tok = exchanged
	}

	gwToken, err := computecore.GenerateStrongGatewayToken()
	if err != nil {
		return fmt.Errorf("生成网关随机令牌失败: %w", err)
	}

	cfg := AgentConfig{
		NodeID:               nID,
		NodeName:             nName,
		RouterURL:            rURL,
		HostToken:            tok,
		GatewayToken:         gwToken,
		BindIP:               cleanBind,
		GatewayPort:          *port,
		ShareScope:           computecore.NormalizeComputeShareScope(*shareScope, true),
		PreferredEngine:      computecore.DefaultPreferredComputeEngine,
		DisableGateway:       *disableGW,
		HeartbeatIntervalSec: 20,
	}
	if *warmup7d {
		cfg.WarmupQuota = computecore.Warmup7DayPresetConfig()
	}

	cfgPath := resolveConfigPath(*cfgPathFlag)
	if err := saveConfig(cfgPath, cfg); err != nil {
		return fmt.Errorf("保存配置文件失败 (%s): %w", cfgPath, err)
	}

	fmt.Fprintf(stdout, "[OK] 初始化完成（配置文件 0600 原子落盘）：%s\n", cfgPath)
	fmt.Fprintf(stdout, "  节点 ID      : %s\n", cfg.NodeID)
	fmt.Fprintf(stdout, "  节点名称     : %s (%s/%s)\n", cfg.NodeName, runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(stdout, "  目标路由器   : %s\n", cfg.RouterURL)
	fmt.Fprintf(stdout, "  HostToken    : %s\n", computecore.RedactSecret(cfg.HostToken))
	fmt.Fprintf(stdout, "  GatewayToken : %s\n", computecore.RedactSecret(cfg.GatewayToken))
	fmt.Fprintf(stdout, "  安全模式     : %s (物理锁死，禁止 agentic_action)\n", computecore.CLIModeInferenceOnly)
	if cfg.BindIP != "" {
		fmt.Fprintf(stdout, "  绑定监听 IP  : %s:%d\n", cfg.BindIP, cfg.GatewayPort)
	} else {
		fmt.Fprintf(stdout, "  绑定监听 IP  : 自动检测私网/异地组网 IP (端口 %d，无私网时自动 Fail-Closed 仅出站轮询)\n", cfg.GatewayPort)
	}
	return nil
}

// AgentRunner encapsulates the runtime lifecycle of cairn-compute-agent for production & tests.
type AgentRunner struct {
	Config      AgentConfig
	Stdout      io.Writer
	Stderr      io.Writer
	ScannerOpts computecore.ComputeScannerOptions
	EndpointsFn func(port int) []computecore.GatewayEndpointCandidate
	Router      *computecore.RouterClient

	mu         sync.Mutex
	logMu      sync.Mutex
	engines    []computecore.ComputeEngineInfo
	gateway    *computecore.GatewayServer
	updater    *computecore.CLIUpdater
	multiIPMgr *computecore.MultiIPBindManager
}

func (a *AgentRunner) logOutf(format string, args ...any) {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if a.Stdout != nil {
		fmt.Fprintf(a.Stdout, format, args...)
	}
}

func (a *AgentRunner) logErrf(format string, args ...any) {
	a.logMu.Lock()
	defer a.logMu.Unlock()
	if a.Stderr != nil {
		fmt.Fprintf(a.Stderr, format, args...)
	}
}

func newAgentRunner(cfg AgentConfig, stdout, stderr io.Writer) *AgentRunner {
	opts := computecore.DefaultComputeScannerOptions()
	if strings.TrimSpace(cfg.OllamaBaseURL) != "" {
		opts.OllamaBaseURL = cfg.OllamaBaseURL
	}
	if strings.TrimSpace(cfg.LMStudioBaseURL) != "" {
		opts.LMStudioBaseURL = cfg.LMStudioBaseURL
	}
	if len(cfg.CustomEndpoints) > 0 {
		opts.CustomEndpoints = cfg.CustomEndpoints
	}
	return &AgentRunner{
		Config:      cfg,
		Stdout:      stdout,
		Stderr:      stderr,
		ScannerOpts: opts,
		EndpointsFn: computecore.DetectGatewayEndpoints,
		Router:      computecore.NewRouterClient(cfg.RouterURL, "cairn-compute-agent/"+Version),
	}
}

func (a *AgentRunner) rescanEngines(ctx context.Context) []computecore.ComputeEngineInfo {
	engs := computecore.ScanComputeEnginesWithOptions(ctx, a.ScannerOpts)
	a.mu.Lock()
	a.engines = engs
	a.mu.Unlock()
	return engs
}

func (a *AgentRunner) snapshotEngines(ctx context.Context) []computecore.ComputeEngineInfo {
	a.mu.Lock()
	if len(a.engines) > 0 {
		cp := make([]computecore.ComputeEngineInfo, len(a.engines))
		copy(cp, a.engines)
		a.mu.Unlock()
		return cp
	}
	a.mu.Unlock()
	return a.rescanEngines(ctx)
}

func (a *AgentRunner) buildHeartbeatPayload(engines []computecore.ComputeEngineInfo) computecore.ComputeNodeHeartbeatPayload {
	p := computecore.ComputeNodeHeartbeatPayload{
		NodeID:          a.Config.NodeID,
		DeviceName:      a.Config.NodeName,
		OS:              runtime.GOOS,
		Version:         Version,
		Authorized:      true,
		ShareScope:      computecore.NormalizeComputeShareScope(a.Config.ShareScope, true),
		PreferredEngine: a.Config.PreferredEngine,
		Engines:         engines,
	}
	if a.gateway != nil && a.gateway.Running() {
		gwInfo := a.gateway.HeartbeatInfo(engines)
		if gwInfo.Enabled {
			p.GatewayEnabled = true
			p.GatewayPort = gwInfo.Port
			p.GatewayEndpoints = gwInfo.Endpoints
			p.GatewayToken = gwInfo.Token
			p.GatewayModels = gwInfo.Models
		}
	}
	a.mu.Lock()
	mgr := a.multiIPMgr
	upd := a.updater
	a.mu.Unlock()
	if mgr != nil {
		p.MultiIPBinds = mgr.Summaries()
	}
	if upd != nil {
		st := upd.Snapshot()
		p.CLIAutoUpdate = &st
	}
	return p
}

// Run starts the agent until ctx is cancelled, sending a synchronous 0-second offline drain on exit.
func (a *AgentRunner) Run(ctx context.Context, reloadCh <-chan os.Signal) error {
	if len(a.Config.MultiIPBinds) > 0 {
		bindAuthToken := strings.TrimSpace(a.Config.GatewayToken)
		if bindAuthToken == "" {
			var gErr error
			bindAuthToken, gErr = computecore.GenerateStrongGatewayToken()
			if gErr != nil {
				return fmt.Errorf("生成多 IP 源地址绑定鉴权令牌失败: %w", gErr)
			}
		}
		mgr, mErr := computecore.StartMultiIPBindManager(computecore.MultiIPBindManagerOptions{
			Rules:     a.Config.MultiIPBinds,
			AuthToken: bindAuthToken,
		})
		if mErr != nil {
			return fmt.Errorf("多 IP 源地址绑定安全校验/启动未通过 (Fail-Closed): %w", mErr)
		}
		a.mu.Lock()
		a.multiIPMgr = mgr
		a.mu.Unlock()
		a.logOutf("[INFO] 多 IP 源地址绑定服务已启动: %d 条私网监听规则 (token=%s)\n",
			len(mgr.Summaries()), computecore.RedactSecret(bindAuthToken))
	}
	stopMultiIPMgr := func() {
		a.mu.Lock()
		mgr := a.multiIPMgr
		a.multiIPMgr = nil
		a.mu.Unlock()
		if mgr != nil {
			shCtx, shCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = mgr.Shutdown(shCtx)
			shCancel()
		}
	}
	engines := a.rescanEngines(ctx)
	readyCount := 0
	for _, e := range engines {
		if e.Ready {
			readyCount++
		}
	}
	a.logOutf("[INFO] cairn-compute-agent v%s (%s/%s) 启动: node=%s ready_engines=%d router=%s\n",
		Version, runtime.GOOS, runtime.GOARCH, a.Config.NodeID, readyCount, a.Config.RouterURL)

	// Configure Fail-Closed OpenAI gateway listener (strict private/mesh bind + ForceInferenceOnly).
	if !a.Config.DisableGateway {
		cands := a.EndpointsFn(a.Config.GatewayPort)
		bindIP, err := computecore.ResolveSafeHeadlessBindIP(a.Config.BindIP, cands)
		if err != nil {
			stopMultiIPMgr()
			return err
		}
		if bindIP == "" {
			a.logErrf("[WARN] 未检测到私网或异地组网虚拟网卡 IP，已按 Fail-Closed 安全策略禁用入站 OpenAI 网关监听，仅运行纯出站长轮询模式。\n")
		} else {
			gwToken := strings.TrimSpace(a.Config.GatewayToken)
			if gwToken == "" {
				var gErr error
				gwToken, gErr = computecore.GenerateStrongGatewayToken()
				if gErr != nil {
					stopMultiIPMgr()
					return gErr
				}
			}
			queueWait := computecore.DefaultGatewayQueueWaitTimeout
			if a.Config.QueueWaitTimeoutSec > 0 {
				queueWait = time.Duration(a.Config.QueueWaitTimeoutSec) * time.Second
			}
			a.gateway = computecore.NewGatewayServer(a.snapshotEngines, nil)
			if err := a.gateway.ApplyConfig(computecore.GatewayConfig{
				Enabled:            true,
				BindIP:             bindIP,
				Port:               a.Config.GatewayPort,
				Token:              gwToken,
				DisableTools:       true,
				ForceInferenceOnly: true, // ADR-045 physical lock
				StrictPrivateBind:  true, // Fail-Closed private bind lock
				SessionCache:       true,
				MaxConcurrent:      computecore.DefaultGatewayMaxConcurrent,
				QueueWaitTimeout:   queueWait,
				WarmupQuota:        a.Config.WarmupQuota,
			}); err != nil {
				stopMultiIPMgr()
				return fmt.Errorf("启动私网算力网关失败: %w", err)
			}
			a.logOutf("[INFO] 私网 OpenAI 兼容网关已监听: %s (mode=%s, token=%s)\n",
				a.gateway.ListenAddr(), computecore.CLIModeInferenceOnly, computecore.RedactSecret(gwToken))
		}
	}

	sendHB := func(rescan bool) {
		var engs []computecore.ComputeEngineInfo
		if rescan {
			engs = a.rescanEngines(ctx)
		} else {
			engs = a.snapshotEngines(ctx)
		}
		payload := a.buildHeartbeatPayload(engs)
		pendingJob, err := a.Router.SendHeartbeat(ctx, a.Config.HostToken, payload)
		if err != nil && ctx.Err() == nil {
			a.logErrf("[WARN] 心跳上报失败: %v\n", err)
			return
		}
		if pendingJob != nil {
			a.executeAndSubmitJob(ctx, *pendingJob, engs)
		}
	}

	// Initialize lightweight idle-window CLI auto-updater (1C1G safe + zero-token smoke + auto-rollback).
	lockFn := func() (func(), bool) {
		if a.gateway != nil {
			return a.gateway.TryAcquireMaintenanceLock()
		}
		return func() {}, true
	}
	upd := computecore.NewCLIUpdater(a.Config.CLIAutoUpdate, lockFn)
	a.mu.Lock()
	a.updater = upd
	a.mu.Unlock()

	// Send initial heartbeat immediately.
	sendHB(false)

	hbInterval := time.Duration(a.Config.HeartbeatIntervalSec) * time.Second
	if hbInterval < 5*time.Second {
		hbInterval = computecore.DefaultComputeHeartbeatEvery
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Goroutine 1: periodic heartbeat + SIGHUP hot engine rescan
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-reloadCh:
				a.logOutf("[INFO] 收到 SIGHUP，热重载扫描本地 CLI 引擎并重置人工恢复熔断...\n")
				if a.gateway != nil {
					a.gateway.ClearEngineHardCircuit("")
				}
				sendHB(true)
			case <-ticker.C:
				if upd != nil && upd.ShouldRunInWindow(time.Now()) {
					wg.Add(1)
					go func() {
						defer wg.Done()
						now := time.Now()
						curEngs := a.snapshotEngines(ctx)
						for _, e := range curEngs {
							if ctx.Err() != nil {
								return
							}
							if e.Kind == "cli" && e.Installed && upd.ShouldRunEngineInWindow(e.ID, now) {
								st := upd.CheckAndUpdateEngine(ctx, e)
								if st.LastAction == "updated" || st.LastAction == "rolled_back" {
									a.logOutf("[INFO] CLI 自动更新 (%s): action=%s result=%s\n", e.ID, st.LastAction, st.LastResult)
								}
							}
						}
					}()
				}
				sendHB(true)
			}
		}
	}()

	// Goroutine 2: outbound long-poll worker
	go func() {
		defer wg.Done()
		for {
			if ctx.Err() != nil {
				return
			}
			engs := a.snapshotEngines(ctx)
			hasReady := false
			for _, e := range engs {
				if e.Ready {
					hasReady = true
					break
				}
			}
			if !hasReady {
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
				continue
			}
			job, err := a.Router.PollJob(ctx, a.Config.HostToken, a.Config.NodeID, computecore.DefaultComputePollWaitMs)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if computecore.IsHTTPStatus(err, http.StatusNotFound) {
					sendHB(false)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(3 * time.Second):
				}
				continue
			}
			if job != nil {
				a.executeAndSubmitJob(ctx, *job, engs)
			}
		}
	}()

	<-ctx.Done()

	// Graceful shutdown: synchronously call /offline for 0-second router draining before stopping gateway.
	offlineCtx, offlineCancel := context.WithTimeout(context.Background(), 3*time.Second)
	if err := a.Router.SendOffline(offlineCtx, a.Config.HostToken, computecore.ComputeNodeOfflinePayload{
		NodeID:        a.Config.NodeID,
		DeviceName:    a.Config.NodeName,
		OS:            runtime.GOOS,
		Version:       Version,
		Reason:        "sigterm",
		OfflineReason: "sigterm",
		Draining:      true,
		Offline:       true,
	}); err != nil {
		a.logErrf("[WARN] 优雅下线通知失败: %v\n", err)
	} else {
		a.logOutf("[INFO] 已向路由器发送 0 秒下线排空通知 (/offline)\n")
	}
	offlineCancel()

	wg.Wait()
	if a.gateway != nil {
		a.gateway.Stop()
	}
	stopMultiIPMgr()
	return nil
}

func (a *AgentRunner) executeAndSubmitJob(ctx context.Context, job computecore.ComputeJobPayload, engines []computecore.ComputeEngineInfo) {
	inferHTTP := &http.Client{
		Timeout:   75 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	res := computecore.ExecuteComputeJob(ctx, a.Config.NodeID, job, a.Config.PreferredEngine, engines, inferHTTP)
	submitCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = a.Router.SubmitJobResult(submitCtx, a.Config.HostToken, res)
}

func cmdRun(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stdout)
	cfgPathFlag := fs.String("config", "", "配置文件路径")
	bindOverride := fs.String("bind", "", "覆盖监听私网/组网 IP")
	portOverride := fs.Int("port", 0, "覆盖网关端口")
	warmup7d := fs.Bool("warmup-7d", false, "本次运行强制开启新号前 7 天温和养号软上限（40 次/天、10 次/小时）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfgPath := resolveConfigPath(*cfgPathFlag)
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*bindOverride) != "" {
		cfg.BindIP = strings.TrimSpace(*bindOverride)
	}
	if *portOverride > 0 {
		cfg.GatewayPort = *portOverride
	}
	if *warmup7d {
		cfg.WarmupQuota = computecore.Warmup7DayPresetConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh, reloadCh, cleanup := setupSignalChannels()
	defer cleanup()

	go func() {
		select {
		case sig := <-stopCh:
			fmt.Fprintf(stdout, "\n[INFO] 收到退出信号 (%v)，正在执行 0 秒优雅摘除...\n", sig)
			cancel()
		case <-ctx.Done():
		}
	}()

	runner := newAgentRunner(cfg, stdout, stderr)
	return runner.Run(ctx, reloadCh)
}

func cmdDoctor(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stdout)
	cfgPathFlag := fs.String("config", "", "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfgPath := resolveConfigPath(*cfgPathFlag)
	fmt.Fprintf(stdout, "=== cairn-compute-agent 体检报告 ===\n")
	fmt.Fprintf(stdout, "版本与架构 : %s\n", computecore.FormatVersionBanner("cairn-compute-agent", Version, Commit, runtime.GOOS, runtime.GOARCH))
	fmt.Fprintf(stdout, "安全边界   : %s (物理锁死，禁止 agentic_action)\n", computecore.CLIModeInferenceOnly)
	fmt.Fprintf(stdout, "配置文件   : %s\n", cfgPath)

	cfg, cfgErr := loadConfig(cfgPath)
	if cfgErr != nil {
		fmt.Fprintf(stdout, "配置状态   : [FAIL] %v\n", cfgErr)
	} else {
		fmt.Fprintf(stdout, "配置状态   : [OK] node=%s (%s) router=%s token=%s gw_token=%s\n",
			cfg.NodeID, cfg.NodeName, cfg.RouterURL,
			computecore.RedactSecret(cfg.HostToken),
			computecore.RedactSecret(cfg.GatewayToken))
		cands := computecore.DetectGatewayEndpoints(cfg.GatewayPort)
		bindIP, bErr := computecore.ResolveSafeHeadlessBindIP(cfg.BindIP, cands)
		if bErr != nil {
			fmt.Fprintf(stdout, "绑定安全   : [FAIL] %v\n", bErr)
		} else if bindIP == "" {
			fmt.Fprintf(stdout, "绑定安全   : [SAFE/FAIL-CLOSED] 未检测到私网/组网 IP，将仅启用出站长轮询（不开放入站监听）\n")
		} else {
			fmt.Fprintf(stdout, "绑定安全   : [OK] 仅绑定私网/组网地址 %s:%d（严禁 0.0.0.0/公网）\n", bindIP, cfg.GatewayPort)
		}
		if cfg.WarmupQuota.Enabled {
			fmt.Fprintf(stdout, "养号软上限 : [ON] preset=%s daily_cap=%d hourly_cap=%d\n",
				computecore.FirstNonEmptyStr(cfg.WarmupQuota.Preset, "custom"),
				cfg.WarmupQuota.DailyCap, cfg.WarmupQuota.HourlyCap)
		} else {
			fmt.Fprintf(stdout, "养号软上限 : [OFF] 可通过 --warmup-7d 或 config.json warmup_quota 开启（推荐新号前 7 天 40次/天、10次/小时）\n")
		}
		fmt.Fprintf(stdout, "CLI 自动更新: mode=%s window=%02d:00（空闲零并发 + 384MB 防 OOM + 冒烟失败自动回滚）\n",
			cfg.CLIAutoUpdate.Mode, cfg.CLIAutoUpdate.WindowHour)
		if len(cfg.MultiIPBinds) > 0 {
			if vErr := computecore.ValidateMultiIPBindRules(cfg.MultiIPBinds, computecore.HostInterfaceIPv4Set()); vErr != nil {
				fmt.Fprintf(stdout, "多IP源绑定 : [FAIL] %d 条规则安全校验未通过: %v\n", len(cfg.MultiIPBinds), vErr)
			} else {
				fmt.Fprintf(stdout, "多IP源绑定 : [OK] %d 条纯白源地址绑定规则校验通过（仅私网监听 + 本机源 IPv4）\n", len(cfg.MultiIPBinds))
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	engines := computecore.ScanComputeEngines(ctx)
	fmt.Fprintf(stdout, "\n本地算力引擎探测:\n")
	readyCnt := 0
	for _, e := range engines {
		state := "未安装"
		if e.Ready {
			state = "就绪"
			readyCnt++
		} else if e.Installed {
			state = "已安装(未登录)"
		}
		verSuffix := ""
		if strings.TrimSpace(e.Version) != "" {
			verSuffix = " ver=" + e.Version
		}
		fmt.Fprintf(stdout, "  - %-14s [%s] auth_ready=%v vision=%v%s | %s\n", e.ID, state, e.AuthReady, e.SupportsVision, verSuffix, e.Detail)
	}
	fmt.Fprintf(stdout, "就绪引擎数 : %d\n", readyCnt)
	if readyCnt == 0 {
		printBareMetalCLIGuidance(stdout, engines)
	}

	if cfgErr == nil {
		rc := computecore.NewRouterClient(cfg.RouterURL, "cairn-compute-agent/"+Version)
		ok, status, latMs, err := rc.ProbeSession(ctx, 4*time.Second)
		if ok {
			fmt.Fprintf(stdout, "路由器连通 : [OK] %s/api/session (HTTP %d, %dms)\n", cfg.RouterURL, status, latMs)
		} else {
			fmt.Fprintf(stdout, "路由器连通 : [FAIL] %s/api/session (%v)\n", cfg.RouterURL, err)
		}
	}
	return nil
}

func printBareMetalCLIGuidance(w io.Writer, engines []computecore.ComputeEngineInfo) {
	printBareMetalCLIGuidanceWithLookPath(w, engines, exec.LookPath)
}

func printBareMetalCLIGuidanceWithLookPath(w io.Writer, engines []computecore.ComputeEngineInfo, lookPath func(string) (string, error)) {
	if w == nil {
		return
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	fmt.Fprintf(w, "\n=== 裸机 VPS 官方 CLI 体检与接入引导 (纯白 BYOA) ===\n")
	fmt.Fprintf(w, "当前尚未检测到已登录就绪的官方 CLI 算力引擎，请按以下步骤完成环境准备：\n")

	// 1. Detect Node.js & npm runtime
	nodePath, nodeErr := lookPath("node")
	npmPath, npmErr := lookPath("npm")
	fmt.Fprintf(w, "\n1. 运行时环境检查 (Node.js 20+):\n")
	if nodeErr == nil && strings.TrimSpace(nodePath) != "" {
		fmt.Fprintf(w, "   - node : [OK] %s\n", nodePath)
	} else {
		fmt.Fprintf(w, "   - node : [未检测到] 请从官方渠道安装 Node.js 20+ (https://nodejs.org/)\n")
	}
	if npmErr == nil && strings.TrimSpace(npmPath) != "" {
		fmt.Fprintf(w, "   - npm  : [OK] %s\n", npmPath)
	} else {
		fmt.Fprintf(w, "   - npm  : [未检测到] 随官方 Node.js 20+ 一并安装即可使用\n")
	}

	// 2. Inspect official CLI engines: distinguish uninstalled vs installed-but-unauthenticated
	byID := make(map[string]computecore.ComputeEngineInfo, len(engines))
	for _, e := range engines {
		byID[e.ID] = e
	}
	officialCLIs := []struct {
		id         string
		short      string
		label      string
		installCmd string
	}{
		{id: "claude-cli", short: "claude", label: "Claude Code CLI", installCmd: "npm install -g @anthropic-ai/claude-code"},
		{id: "gemini-cli", short: "gemini", label: "Gemini CLI", installCmd: "npm install -g @google/gemini-cli"},
		{id: "codex-cli", short: "codex", label: "Codex CLI", installCmd: "npm install -g @openai/codex"},
	}

	fmt.Fprintf(w, "\n2. 官方 CLI 状态与安装建议 (claude / gemini / codex):\n")
	for _, spec := range officialCLIs {
		info, ok := byID[spec.id]
		installCmd := spec.installCmd
		if ok && strings.TrimSpace(info.InstallCmd) != "" {
			installCmd = strings.TrimSpace(info.InstallCmd)
		}
		if ok && info.Installed && !info.AuthReady {
			fmt.Fprintf(w, "   - %-15s [已安装但未登录] 请直接执行下方无头授权命令登录自有账号\n", spec.label)
		} else if ok && info.Ready {
			fmt.Fprintf(w, "   - %-15s [已就绪]\n", spec.label)
		} else {
			fmt.Fprintf(w, "   - %-15s [未安装] 官方安装命令: %s\n", spec.label, installCmd)
		}
	}

	// 3. Headless OAuth guidance
	fmt.Fprintf(w, "\n3. 无头 VPS 一键 OAuth 授权命令:\n")
	fmt.Fprintf(w, "   - Claude : cairn-compute-agent auth claude\n")
	fmt.Fprintf(w, "   - Gemini : cairn-compute-agent auth gemini\n")
	fmt.Fprintf(w, "   - Codex  : cairn-compute-agent auth codex\n")

	// 4. Hot reload after install/login
	fmt.Fprintf(w, "\n4. 安装或登录完成后热重载算力节点（无需重启服务）:\n")
	fmt.Fprintf(w, "   - systemd : systemctl reload cairn-compute-agent\n")
	fmt.Fprintf(w, "   - 手动信号 : kill -HUP <cairn-compute-agent PID>\n")

	// 5. Pure-white BYOA neutral disclaimer
	fmt.Fprintf(w, "\n合规说明 (BYOA): 请由用户自行合法安装官方 CLI 并登录个人或企业自有订阅账号；\n")
	fmt.Fprintf(w, "成蹊算力节点仅提供纯白中立的本地推理桥接，不内置、不提供、不代管任何第三方账号或密钥。\n")
}

func cmdInstallService(args []string) error {
	fs := flag.NewFlagSet("install-service", flag.ContinueOnError)
	cfgPathFlag := fs.String("config", "", "配置文件路径")
	userMode := fs.Bool("user", false, "强制安装为非 root 用户级 systemd 服务")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return installSystemdService(resolveConfigPath(*cfgPathFlag), *userMode)
}

func cmdUninstallService(args []string) error {
	fs := flag.NewFlagSet("uninstall-service", flag.ContinueOnError)
	userMode := fs.Bool("user", false, "强制卸载用户级 systemd 服务")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return uninstallSystemdService(*userMode)
}
