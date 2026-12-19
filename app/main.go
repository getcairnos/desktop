package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"
)

func main() {
	showVersion := flag.Bool("version", false, "打印版本号并退出")
	silent := flag.Bool("silent", false, "静默启动驻留系统托盘，不自动打开控制面板（用于开机自启）")
	doctorJSON := flag.Bool("doctor-json", false, "仅执行只读本机网络体检并输出 JSON 后退出")
	envStatusJSON := flag.Bool("env-status-json", false, "仅执行只读本机环境（时区/区域/出口一致度）查询并输出 JSON 后退出")
	mcpStdio := flag.Bool("mcp-stdio", false, "以标准 MCP stdio JSON-RPC 桥接模式运行，转发至已配对成蹊路由器 /mcp")
	mcpURL := flag.String("mcp-url", "", "MCP stdio 模式可选覆盖的目标 /mcp URL")
	mcpToken := flag.String("mcp-token", "", "MCP stdio 模式可选覆盖的 Bearer Token")
	applyEnvSystem := flag.String("apply-env-system", "", "内部提权子进程参数：应用系统级环境配置 JSON 文件路径")
	applyEnvResult := flag.String("apply-env-result", "", "内部提权子进程参数：回传结果 JSON 文件路径")
	roamingService := flag.Bool("roaming-service", false, "以 Windows 系统服务 CairnRoamingSvc 模式运行（仅供 SCM 调起）")
	installRoamingService := flag.Bool("install-roaming-service", false, "注册并启动 CairnRoamingSvc 轻量系统服务（需管理员权限）")
	installRoamingSvcAlias := flag.Bool("install-roaming-svc", false, "注册并启动 CairnRoamingSvc 轻量系统服务（需管理员权限，简写）")
	uninstallRoamingService := flag.Bool("uninstall-roaming-service", false, "停止并彻底卸载 CairnRoamingSvc 轻量系统服务（需管理员权限）")
	uninstallRoamingSvcAlias := flag.Bool("uninstall-roaming-svc", false, "停止并彻底卸载 CairnRoamingSvc 轻量系统服务（需管理员权限，简写）")
	routerIP := flag.String("router-ip", DefaultRouterIP, "成蹊路由器局域网 IP")
	routerPort := flag.Int("router-port", DefaultRouterPort, "成蹊路由器端口")
	flag.Parse()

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

	if *applyEnvSystem != "" {
		os.Exit(RunApplyEnvSystemCLI(*applyEnvSystem, *applyEnvResult))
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

	// Single-instance guard: if already running, wake existing tray instance to open its panel and exit.
	mutexHandle, primary := AcquireSingleInstance()
	if !primary {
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

	tray := NewTrayManager(TrayCallbacks{
		GetVisualState: app.VisualState,
		OnOpenPanel:    app.OpenPanel,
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
		OnOpenRouter:  app.OpenRouterAdmin,
		OnPowerResume: app.OnPowerResume,
		OnExit:        app.Shutdown,
	})
	app.SetTray(tray)

	hasCached := app.LoadCacheAndConnect()
	if !*silent {
		// Manual launch (double-click): always open control panel once tray is ready, regardless of pairing cache.
		go func() {
			time.Sleep(350 * time.Millisecond)
			if !hasCached {
				tray.RequestUpdate(AppNameCN, "已驻留系统托盘，点击「一键连接成蹊路由器」即可完成配对。")
			}
			app.OpenPanel()
		}()
	}

	_ = tray.Run()
	app.Shutdown()
}
