package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"cairnhelper/internal/computecore"
)

// authBuildCommandFn allows unit tests to inject a mock CLI subprocess.
var authBuildCommandFn func(ctx context.Context, target string) (*exec.Cmd, error)

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	if s.w == nil {
		return len(p), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func cmdAuth(args []string, stdout, stderr io.Writer) error {
	// Support both:
	//   cairn-compute-agent auth claude --bind 10.126.126.2 --timeout 300
	//   cairn-compute-agent auth --bind 10.126.126.2 claude
	var targetArg string
	flagArgs := args
	if len(args) > 0 && !strings.HasPrefix(strings.TrimSpace(args[0]), "-") {
		targetArg = args[0]
		flagArgs = args[1:]
	}

	fs := flag.NewFlagSet("auth", flag.ContinueOnError)
	fs.SetOutput(stdout)
	bindIP := fs.String("bind", "", "临时回调转发监听私网/异地组网 IP（严禁 0.0.0.0 或公网 IP）")
	timeoutSec := fs.Int("timeout", int(computecore.DefaultHeadlessAuthTimeout.Seconds()), "授权超时时间（秒，默认 300，上限 900）")
	cfgPathFlag := fs.String("config", "", "配置文件路径（用于读取默认 bind_ip 与路由器配对信息）")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}

	if targetArg == "" && fs.NArg() > 0 {
		targetArg = fs.Arg(0)
	}
	target, err := computecore.ValidateHeadlessAuthTarget(targetArg)
	if err != nil {
		return err
	}

	if *timeoutSec < 1 || *timeoutSec > int(computecore.MaxHeadlessAuthTimeout.Seconds()) {
		return fmt.Errorf("无效的 --timeout 值 %d（允许范围 1..%d 秒）", *timeoutSec, int(computecore.MaxHeadlessAuthTimeout.Seconds()))
	}

	cfgPath := resolveConfigPath(*cfgPathFlag)
	cfg, cfgErr := loadConfig(cfgPath)

	effectiveBind := strings.TrimSpace(*bindIP)
	if effectiveBind == "" && cfgErr == nil && strings.TrimSpace(cfg.BindIP) != "" {
		effectiveBind = strings.TrimSpace(cfg.BindIP)
	}

	var ioMu sync.Mutex
	safeOut := &syncWriter{mu: &ioMu, w: stdout}
	safeErr := &syncWriter{mu: &ioMu, w: stderr}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopCh, _, cleanup := setupSignalChannels()
	defer cleanup()
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	var onAuthURL func(engine, authURL string)
	if cfgErr == nil && strings.TrimSpace(cfg.RouterURL) != "" && strings.TrimSpace(cfg.HostToken) != "" {
		rc := computecore.NewRouterClient(cfg.RouterURL, "cairn-compute-agent/"+Version)
		onAuthURL = func(engine, authURL string) {
			repCtx, repCancel := context.WithTimeout(ctx, 5*time.Second)
			defer repCancel()
			if repErr := rc.ReportPendingOAuth(repCtx, cfg.HostToken, cfg.NodeID, engine, authURL); repErr != nil {
				fmt.Fprintf(safeErr, "[WARN] 同步授权链接至路由器后台失败（不影响终端本地授权）: %v\n", repErr)
				return
			}
			fmt.Fprintf(safeOut, "[AUTH] 已同步至路由器管理后台，可直接点击授权\n")
		}
		defer func() {
			clearCtx, clearCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer clearCancel()
			_ = rc.ClearPendingOAuth(clearCtx, cfg.HostToken, cfg.NodeID, target)
		}()
	}

	res, err := computecore.RunHeadlessAuth(ctx, computecore.HeadlessAuthOptions{
		Target:         target,
		BindIP:         effectiveBind,
		Timeout:        time.Duration(*timeoutSec) * time.Second,
		Stdin:          os.Stdin,
		Stdout:         safeOut,
		Stderr:         safeErr,
		OnAuthURL:      onAuthURL,
		BuildCommandFn: authBuildCommandFn,
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(safeOut, "[OK] %s 无头授权流程已完成。\n", res.Target)
	for _, p := range res.TightenedFiles {
		fmt.Fprintf(safeOut, "  -> 已收紧凭证文件权限至 0600: %s\n", p)
	}
	if res.SettingsUpdated {
		fmt.Fprintf(safeOut, "  -> 已自动写入 Gemini 认证配置 ~/.gemini/settings.json (security.auth.selectedType=oauth-personal)\n")
	}

	notifyRunningAgentReload(safeOut)
	return nil
}
