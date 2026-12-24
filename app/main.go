package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func main() {
	showVersion := flag.Bool("version", false, "打印版本号并退出")
	silent := flag.Bool("silent", false, "静默启动驻留系统托盘，不自动打开控制面板（用于开机自启）")
	doctorJSON := flag.Bool("doctor-json", false, "仅执行只读本机网络体检并输出 JSON 后退出")
	envStatusJSON := flag.Bool("env-status-json", false, "仅执行只读本机环境（时区/区域/出口一致度）查询并输出 JSON 后退出")
	mcpStdio := flag.Bool("mcp-stdio", false, "以标准 MCP stdio JSON-RPC 桥接模式运行，转发至已配对成蹊路由器 /mcp")
	mcpLocalStdio := flag.Bool("mcp-local-stdio", false, "以标准本机桌面原语 MCP stdio JSON-RPC 模式运行（受安全工作区、快照与端侧脱敏盾保护）")
	bootstrapWorkBuddy := flag.Bool("bootstrap-workbuddy", false, "向 WorkBuddy 无损注入 cairn-desktop 本地 MCP 与开箱引导 Skill 并输出 JSON 结果")
	mcpURL := flag.String("mcp-url", "", "MCP stdio 模式可选覆盖的目标 /mcp URL")
	mcpToken := flag.String("mcp-token", "", "MCP stdio 模式可选覆盖的 Bearer Token")
	applyEnvSystem := flag.String("apply-env-system", "", "内部提权子进程参数：应用系统级环境配置 JSON 文件路径")
	applyEnvResult := flag.String("apply-env-result", "", "内部提权子进程参数：回传结果 JSON 文件路径")
	roamingService := flag.Bool("roaming-service", false, "以 Windows 系统服务 CairnRoamingSvc 模式运行（仅供 SCM 调起）")
	installRoamingService := flag.Bool("install-roaming-service", false, "注册并启动 CairnRoamingSvc 轻量系统服务（需管理员权限）")
	installRoamingSvcAlias := flag.Bool("install-roaming-svc", false, "注册并启动 CairnRoamingSvc 轻量系统服务（需管理员权限，简写）")
	uninstallRoamingService := flag.Bool("uninstall-roaming-service", false, "停止并彻底卸载 CairnRoamingSvc 轻量系统服务（需管理员权限）")
	uninstallRoamingSvcAlias := flag.Bool("uninstall-roaming-svc", false, "停止并彻底卸载 CairnRoamingSvc 轻量系统服务（需管理员权限，简写）")
	cleanHostsConflicts := flag.Bool("clean-hosts-conflicts", false, "内部提权参数：备份并注释本机 hosts 中的 AI 域名冲突条目后退出（需管理员权限）")
	tftpNetPrep := flag.Bool("tftp-net-prep", false, "内部提权参数：备份有线网卡并设为 192.168.1.88/24（无网关）且放行 UDP 69")
	tftpNetRestore := flag.Bool("tftp-net-restore", false, "内部提权参数：恢复有线网卡 DHCP 并清理 TFTP 临时防火墙规则")
	tftpAdapter := flag.String("adapter", "", "配合 --tftp-net-prep / --tftp-net-restore 使用的目标有线网卡名称")
	doInstall := flag.Bool("install", false, "无 UAC 安装至当前用户目录并创建快捷方式与标准卸载项")
	doUninstall := flag.Bool("uninstall", false, "彻底卸载当前用户安装的 AI 电脑助手（零残留）")
	desktopShortcut := flag.Bool("desktop-shortcut", true, "配合 --install 使用：是否创建桌面快捷方式")
	noLaunch := flag.Bool("no-launch", false, "配合 --install 使用：安装完成后不自动启动主面板")
	fromSetup := flag.Bool("from-setup", false, "内部参数：由单文件安装器调用")
	autoBootstrapWB := flag.Bool("auto-bootstrap-workbuddy", true, "配合 --install --from-setup 使用：若本机已安装 WorkBuddy 则静默自动注入开箱 MCP 与 Skill")
	quietUninstall := flag.Bool("quiet", false, "配合 --uninstall 使用：静默卸载")
	connectFile := flag.String("connect-file", "", "导入 .cairn 连接配置文件并自动连接")
	connectURI := flag.String("connect-uri", "", "导入 cairn-roam:// 协议链接并自动连接")
	launchVault := flag.String("launch-vault", "", "启动指定 ID 的 AI 安全舱（含前置体检与原生时区联动）")
	routerIP := flag.String("router-ip", DefaultRouterIP, "成蹊路由器局域网 IP")
	routerPort := flag.Int("router-port", DefaultRouterPort, "成蹊路由器端口")
	headlessPanel := flag.Bool("headless-panel", false, "无托盘隔离模式启动 Web 面板与本机 AI 固定入口（用于自动化验收）")
	panelPort := flag.Int("panel-port", DefaultWebPanelPort, "配合 --headless-panel 使用的 Web 面板回环端口")
	facadePort := flag.Int("facade-port", 0, "可选覆盖本机 AI 固定入口回环端口（默认 18621）")
	flag.Parse()

	if *headlessPanel {
		if *facadePort > 0 && *facadePort <= 65535 {
			_ = os.Setenv("CAIRN_AI_FACADE_PORT", fmt.Sprintf("%d", *facadePort))
		}
		app := NewAppController(*routerIP, *routerPort)
		panel, err := StartWebPanelServerOnPort(app, *panelPort)
		if err != nil {
			fmt.Fprintf(os.Stderr, "启动无托盘 Web 面板失败: %v\n", err)
			os.Exit(1)
		}
		app.SetPanel(panel)
		app.LoadCacheAndConnect()
		facadeSt := app.GetAIFacadeStatus()
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
			"ok":          true,
			"panel_url":   panel.URL(),
			"facade_url":  facadeSt.BaseURL,
			"facade_mode": facadeSt.Mode,
			"listening":   facadeSt.Listening,
		})
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
		<-sigCh
		app.Shutdown()
		return
	}

	if *roamingService {
		os.Exit(RunRoamingServiceSCM())
	}

	if *installRoamingService || *installRoamingSvcAlias {
		if err := InstallRoamingServiceDirect(); err != nil {
			fmt.Fprintf(os.Stderr, "安装服务失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *uninstallRoamingService || *uninstallRoamingSvcAlias {
		if err := UninstallRoamingServiceDirect(); err != nil {
			fmt.Fprintf(os.Stderr, "卸载服务失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *cleanHostsConflicts {
		if _, err := CleanSystemHostsConflictsDirect(); err != nil {
			fmt.Fprintf(os.Stderr, "清理冲突 hosts 失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *tftpNetPrep {
		if err := RunTFTPNetPrepDirect(*tftpAdapter); err != nil {
			fmt.Fprintf(os.Stderr, "配置 TFTP 恢复网卡失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *tftpNetRestore {
		if err := RunTFTPNetRestoreDirect(*tftpAdapter); err != nil {
			fmt.Fprintf(os.Stderr, "恢复 TFTP 网卡与防火墙失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *doInstall {
		if err := InstallHelperUserLevel(InstallOptions{
			DesktopShortcut:        *desktopShortcut,
			LaunchAfter:            !*noLaunch,
			FromSetup:              *fromSetup,
			AutoBootstrapWorkBuddy: *autoBootstrapWB,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "安装失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *doUninstall {
		if err := UninstallHelperUserLevel(UninstallOptions{
			Quiet: *quietUninstall,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "卸载失败: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if *applyEnvSystem != "" {
		os.Exit(RunApplyEnvSystemCLI(*applyEnvSystem, *applyEnvResult))
	}

	if *bootstrapWorkBuddy {
		res, err := BootstrapWorkBuddyOnboarding("")
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if err != nil {
			os.Exit(1)
		}
		return
	}

	if *mcpLocalStdio {
		os.Exit(RunLocalMcpStdio(context.Background(), os.Stdin, os.Stdout))
	}

	if *mcpStdio {
		os.Exit(RunMcpStdioBridge(context.Background(), os.Stdin, os.Stdout, *mcpURL, *mcpToken, *routerIP, *routerPort))
	}

	if *showVersion {
		fmt.Printf("%s %s\n", AppNameEN, FormatAppVersionDisplay())
		return
	}

	if *doctorJSON {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		report := RunNetworkDoctor(ctx, *routerIP, *routerPort)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
		return
	}

	if *envStatusJSON {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		cached, _ := ReadPairingCacheAt(GetPairingCachePath())
		settings := ReadHelperSettingsAt(GetHelperSettingsPath())
		status := GetEnvSyncStatusWithRegion(ctx, *routerIP, *routerPort, cached, settings.TargetRegion)
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(status)
		return
	}

	startupConnect, startupConnectErr := ParseStartupConnectRequest(*connectFile, *connectURI, flag.Args())

	// Single-instance guard: if already running, forward vault launch / connect payload/error (if any) or wake existing tray instance and exit.
	mutexHandle, primary := AcquireSingleInstance()
	if !primary {
		if vid := strings.TrimSpace(*launchVault); vid != "" {
			if err := ForwardLaunchVaultToRunningInstance("", vid); err != nil {
				wakeExistingInstance()
			}
		} else if startupConnect.Code != "" {
			if err := ForwardConnectToRunningInstance("", startupConnect.Code, startupConnect.Source); err != nil {
				wakeExistingInstance()
			}
		} else if startupConnectErr != nil {
			if err := ForwardConnectErrorToRunningInstance("", startupConnectErr.Error(), "startup-error"); err != nil {
				wakeExistingInstance()
			}
		} else {
			wakeExistingInstance()
		}
		return
	}
	var releaseOnce sync.Once
	releaseMutex := func() {
		releaseOnce.Do(func() {
			ReleaseSingleInstance(mutexHandle)
			mutexHandle = 0
		})
	}
	defer releaseMutex()

	// Self-heal stale autostart path / missing --silent, stale Uninstall DisplayVersion, and versioned shortcut icons after in-place updates.
	_, _ = SyncAutoStartPathIfEnabled()
	_, _ = SyncInstalledDisplayVersionIfPresent()
	_, _ = SyncInstalledShortcutsAndIconsIfPresent()

	// Win32 message loop requires thread affinity.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	app := NewAppController(*routerIP, *routerPort)
	app.SetSingleInstanceRelease(releaseMutex)

	panel, err := StartWebPanelServer(app)
	if err != nil {
		return
	}
	app.SetPanel(panel)

	var tray *TrayManager
	var quickDiagBusy atomic.Bool
	tray = NewTrayManager(TrayCallbacks{
		GetVisualState: app.VisualState,
		OnOpenPanel:    app.OpenPanel,
		OnOpenAIDrawer: app.OpenAIDrawer,
		OnQuickDiag: func() {
			if !quickDiagBusy.CompareAndSwap(false, true) {
				return
			}
			defer quickDiagBusy.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rep := app.BuildFullDiagReport(ctx)
			tray.RequestUpdate(AppNameCN+" · 全链路体检", FormatQuickDiagBalloon(rep))
		},
		OnSwitchRouter: func(routerID string) {
			snap, err := app.SwitchSavedRouter(routerID)
			if err != nil {
				tray.RequestUpdate(AppNameCN, "切换路由器失败："+err.Error())
				return
			}
			tray.RequestUpdate(AppNameCN, fmt.Sprintf("已切换至成蹊 CairnOS (%s)", snap.RouterIP))
		},
		OnSetSplitMode: func(mode string) {
			norm := NormalizeRoamingSplitMode(mode)
			if _, err := app.SetRoamingGuardConfig(&norm, nil); err != nil {
				tray.RequestUpdate(AppNameCN, "切换护航模式失败："+err.Error())
				return
			}
			tray.RequestUpdate(AppNameCN, "已切换护航模式："+RoamingSplitModeLabel(norm))
		},
		OnQuickPair: func() {
			go func() {
				if err := app.StartWebApprovalPairing(""); err == nil {
					app.OpenRouterAdmin()
				}
			}()
		},
		OnSyncMcp: func() {
			_, _ = app.SyncMcpNow()
		},
		OnSyncEnv: func(mode EnvSyncMode) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			_ = app.SyncEnvMode(ctx, mode)
		},
		OnToggleMute: func() {
			_ = app.ToggleNotificationsMuted()
		},
		OnToggleAuto: func() {
			_, _ = app.ToggleAutoStart()
		},
		OnToggleRoamingService: func(running bool) {
			if running {
				if _, err := app.UninstallRoamingService(); err == nil {
					tray.RequestUpdate(AppNameCN, "已停用并清理出差防抢跑护航服务。")
				} else if !errors.Is(err, ErrRoamingServiceElevationCancelled) && !errors.Is(err, ErrRoamingServiceOpInProgress) {
					tray.RequestUpdate(AppNameCN, "停用护航服务失败："+err.Error())
				}
				return
			}
			if _, err := app.InstallRoamingService(); err == nil {
				tray.RequestUpdate(AppNameCN, "已开启出差防抢跑护航服务，离家或休眠唤醒将自动保护 AI 账号。")
			} else if !errors.Is(err, ErrRoamingServiceElevationCancelled) && !errors.Is(err, ErrRoamingServiceOpInProgress) {
				tray.RequestUpdate(AppNameCN, "开启护航服务失败："+err.Error())
			}
		},
		OnOpenRouter:   app.OpenRouterAdmin,
		OnPowerSuspend: app.OnPowerSuspend,
		OnPowerResume:  app.OnPowerResume,
		OnExit:         app.Shutdown,
	})
	app.SetTray(tray)

	app.LoadCacheAndConnect()
	if vid := strings.TrimSpace(*launchVault); vid != "" {
		go func() {
			time.Sleep(300 * time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			_ = app.VaultManager().LaunchVault(ctx, vid, true)
		}()
	} else if startupConnect.Code != "" {
		go func() {
			time.Sleep(250 * time.Millisecond)
			app.ImportConnectCodeAsync(startupConnect.Code, startupConnect.Source, true)
		}()
	} else if startupConnectErr != nil {
		app.setPairingError("导入连接失败：" + startupConnectErr.Error())
		go func() {
			time.Sleep(250 * time.Millisecond)
			app.OpenPanel()
		}()
	} else if !*silent {
		// Manual launch (double-click): open the control panel cleanly with zero intrusive dialogs or balloons.
		go func() {
			time.Sleep(250 * time.Millisecond)
			app.OpenPanel()
		}()
	}

	_ = tray.Run()
	app.Shutdown()
}
