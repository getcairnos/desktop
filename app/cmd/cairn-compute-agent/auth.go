package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"cairnhelper/internal/computecore"
)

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
	cfgPathFlag := fs.String("config", "", "配置文件路径（用于读取默认 bind_ip）")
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

	effectiveBind := strings.TrimSpace(*bindIP)
	if effectiveBind == "" {
		cfgPath := resolveConfigPath(*cfgPathFlag)
		if cfg, cfgErr := loadConfig(cfgPath); cfgErr == nil && strings.TrimSpace(cfg.BindIP) != "" {
			effectiveBind = strings.TrimSpace(cfg.BindIP)
		}
	}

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

	res, err := computecore.RunHeadlessAuth(ctx, computecore.HeadlessAuthOptions{
		Target:  target,
		BindIP:  effectiveBind,
		Timeout: time.Duration(*timeoutSec) * time.Second,
		Stdout:  stdout,
		Stderr:  stderr,
	})
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "[OK] %s 无头授权流程已完成。\n", res.Target)
	for _, p := range res.TightenedFiles {
		fmt.Fprintf(stdout, "  -> 已收紧凭证文件权限至 0600: %s\n", p)
	}

	notifyRunningAgentReload(stdout)
	return nil
}
