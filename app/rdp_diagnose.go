package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRDPPort           = 3389
	defaultRDPProbeTimeout   = 2 * time.Second
	defaultRDPDiagnoseBudget = 3500 * time.Millisecond
)

// RDPDiagnoseRequest is the payload for POST /api/roaming-service/diagnose-rdp.
type RDPDiagnoseRequest struct {
	TargetIP string `json:"target_ip"`
	Port     int    `json:"port,omitempty"`
}

// RDPDiagnoseCheck represents one white-box step in the 4-step RDP checkup.
type RDPDiagnoseCheck struct {
	Step      int    `json:"step"`
	Key       string `json:"key"`
	Title     string `json:"title"`
	Status    string `json:"status"` // "ok" | "warn" | "error"
	Pass      bool   `json:"pass"`
	Detail    string `json:"detail"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
}

// RDPDiagnoseResult is the structured response for POST /api/roaming-service/diagnose-rdp.
type RDPDiagnoseResult struct {
	OK        bool               `json:"ok"`
	Reachable bool               `json:"reachable"`
	TargetIP  string             `json:"target_ip"`
	Port      int                `json:"port"`
	LatencyMs int64              `json:"latency_ms,omitempty"`
	ElapsedMs int64              `json:"elapsed_ms"`
	CheckedAt string             `json:"checked_at"`
	Summary   string             `json:"summary"`
	Checks    []RDPDiagnoseCheck `json:"checks"`
}

// ValidateRDPDiagnoseTarget ensures targetIP is a strict IPv4 address and port is in [1, 65535] (default 3389).
func ValidateRDPDiagnoseTarget(targetIP string, port int) (string, int, error) {
	rawIP := strings.TrimSpace(targetIP)
	if rawIP == "" {
		return "", 0, errors.New("请输入公司电脑的 IPv4 地址（例如 192.168.101.100）")
	}
	if strings.ContainsAny(rawIP, "/: \t\r\n") {
		return "", 0, errors.New("目标 IP 格式无效，请填写纯 IPv4 地址（例如 192.168.101.100）")
	}
	parsed := net.ParseIP(rawIP)
	if parsed == nil || parsed.To4() == nil {
		return "", 0, errors.New("目标 IP 必须是合法的 IPv4 地址（例如 192.168.101.100）")
	}
	if port == 0 {
		port = defaultRDPPort
	}
	if port < 1 || port > 65535 {
		return "", 0, errors.New("端口号无效（有效范围 1~65535，远程桌面默认为 3389）")
	}
	return parsed.To4().String(), port, nil
}

func defaultRDPDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: defaultRDPProbeTimeout}
	return d.DialContext(ctx, network, addr)
}

func summarizeTCPDialError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "2 秒连接超时"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "2 秒连接超时"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "refused"):
		return "目标拒绝连接（3389 远程桌面服务未开启或被拦截）"
	case strings.Contains(msg, "unreachable"):
		return "路由不可达"
	default:
		return err.Error()
	}
}

// DiagnoseRDPWithDeps executes the 4-step white-box RDP checkup within 3.5 seconds using injected status & dialer.
func DiagnoseRDPWithDeps(
	ctx context.Context,
	targetIP string,
	port int,
	roamingSt RoamingStatus,
	tunnelSt RoamingTunnelStatus,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (RDPDiagnoseResult, error) {
	cleanIP, cleanPort, err := ValidateRDPDiagnoseTarget(targetIP, port)
	if err != nil {
		return RDPDiagnoseResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, defaultRDPDiagnoseBudget)
	defer cancel()

	if dialFn == nil {
		dialFn = defaultRDPDialContext
	}

	startedAt := time.Now()
	checks := make([]RDPDiagnoseCheck, 0, 4)

	// Step 1: Network location check
	atHomeLAN := roamingSt.State == RoamingStateAtHomeLAN ||
		tunnelSt.RoamingState == RoamingStateAtHomeLAN ||
		tunnelSt.Mode == RoamingTunnelModeDirectLAN
	unpaired := roamingSt.State == RoamingStateUnpaired &&
		tunnelSt.RoamingState == "" &&
		!tunnelSt.EasyTierConfigured &&
		!atHomeLAN

	var locCheck RDPDiagnoseCheck
	switch {
	case atHomeLAN:
		locCheck = RDPDiagnoseCheck{
			Step:   1,
			Key:    "network_location",
			Title:  "网络位置检查",
			Status: "warn",
			Pass:   true,
			Detail: "当前仍连接公司局域网网关，TUN 已自动休眠；测试离家远程桌面请先拔掉公司网线。",
		}
	case unpaired:
		locCheck = RDPDiagnoseCheck{
			Step:   1,
			Key:    "network_location",
			Title:  "网络位置检查",
			Status: "error",
			Pass:   false,
			Detail: "尚未配对路由器，请先在顶部完成首次配对或输入随身 AI 护航接入码。",
		}
	default:
		locCheck = RDPDiagnoseCheck{
			Step:   1,
			Key:    "network_location",
			Title:  "网络位置检查",
			Status: "ok",
			Pass:   true,
			Detail: "当前位于外部网络 / 手机热点（离家漫游态），满足原 IP 透明直连条件。",
		}
	}
	checks = append(checks, locCheck)

	// Step 2: CairnRoamingSvc & TUN readiness check
	proxySubnet := strings.TrimSpace(tunnelSt.ProxySubnet)
	if proxySubnet == "" {
		proxySubnet = deriveSlash24Subnet(tunnelSt.HomeLANIP)
	}
	tunVIP := strings.TrimSpace(tunnelSt.TunVirtualIP)

	var svcCheck RDPDiagnoseCheck
	switch {
	case !tunnelSt.ServiceRunning && tunnelSt.ServiceInstalled:
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "warn",
			Pass:   false,
			Detail: "CairnRoamingSvc 已安装但当前未运行或 IPC 正在恢复中（无需重复安装）；请点击上方「一键启动/修复服务」立即拉起并补齐自动重启策略。",
		}
	case !tunnelSt.ServiceRunning:
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "error",
			Pass:   false,
			Detail: "CairnRoamingSvc 未安装或未运行，离家时无法原 IP 直连；请先点击上方「一键安装并开启原 IP 透明直连」。",
		}
	case atHomeLAN:
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "ok",
			Pass:   true,
			Detail: fmt.Sprintf("CairnRoamingSvc 运行中 · 公司局域网自动休眠（代理子网 %s 已就绪，离家自动唤醒）。", proxySubnet),
		}
	case !tunnelSt.TunModeEnabled:
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "error",
			Pass:   false,
			Detail: "CairnRoamingSvc 已安装但当前已暂停，请先打开上方「启用原 IP 透明直连」开关。",
		}
	case tunnelSt.TunActive:
		detail := fmt.Sprintf("CairnRoamingSvc 运行中 · TUN 虚拟网卡已就绪（代理子网 %s）。", proxySubnet)
		if tunVIP != "" {
			detail = fmt.Sprintf("CairnRoamingSvc 运行中 · TUN 虚拟网卡已就绪（虚拟 IP：%s，代理子网：%s）。", tunVIP, proxySubnet)
		}
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "ok",
			Pass:   true,
			Detail: detail,
		}
	default:
		reason := firstNonEmptyTrimmed(tunnelSt.TunFallbackError, tunnelSt.ServiceLastError, tunnelSt.LastError)
		detail := "CairnRoamingSvc 运行中，但 TUN 虚拟网卡尚未就绪，请点击上方「立即重试拉起 TUN」或查看诊断日志。"
		if reason != "" {
			detail = fmt.Sprintf("CairnRoamingSvc 运行中，但 TUN 虚拟网卡尚未就绪（%s）。", reason)
		}
		svcCheck = RDPDiagnoseCheck{
			Step:   2,
			Key:    "roaming_service",
			Title:  "原 IP 透明直连服务检查",
			Status: "error",
			Pass:   false,
			Detail: detail,
		}
	}
	checks = append(checks, svcCheck)

	// Step 3: Router link quality check
	linkMode := strings.ToLower(strings.TrimSpace(firstNonEmptyTrimmed(tunnelSt.LinkMode, roamingSt.LinkMode)))
	linkLat := tunnelSt.LinkLatencyMs
	if linkLat <= 0 {
		linkLat = tunnelSt.TunnelLatencyMs
	}
	if linkLat <= 0 {
		linkLat = roamingSt.LinkLatencyMs
	}
	if linkLat <= 0 {
		linkLat = roamingSt.LatencyMs
	}

	linkOK := false
	var linkCheck RDPDiagnoseCheck
	switch {
	case atHomeLAN:
		linkOK = true
		detail := "局域网直连"
		if linkLat > 0 {
			detail = fmt.Sprintf("局域网直连 · %dms", linkLat)
		}
		linkCheck = RDPDiagnoseCheck{
			Step:      3,
			Key:       "router_link",
			Title:     "路由器链路质量检查",
			Status:    "ok",
			Pass:      true,
			Detail:    detail,
			LatencyMs: linkLat,
		}
	case tunnelSt.TunnelConnected || tunnelSt.TunActive || roamingSt.State == RoamingStateRoamingTunnelHome:
		linkOK = true
		var detail string
		switch linkMode {
		case "p2p":
			if linkLat > 0 {
				detail = fmt.Sprintf("⚡ P2P 直连 · %dms", linkLat)
			} else {
				detail = "⚡ P2P 直连"
			}
		case "relay":
			if linkLat > 0 {
				detail = fmt.Sprintf("☁️ 中继转发 · %dms", linkLat)
			} else {
				detail = "☁️ 中继转发"
			}
		default:
			if linkLat > 0 {
				detail = fmt.Sprintf("漫游通道已连通 · %dms", linkLat)
			} else {
				detail = "漫游通道已连通"
			}
		}
		linkCheck = RDPDiagnoseCheck{
			Step:      3,
			Key:       "router_link",
			Title:     "路由器链路质量检查",
			Status:    "ok",
			Pass:      true,
			Detail:    detail,
			LatencyMs: linkLat,
		}
	default:
		linkCheck = RDPDiagnoseCheck{
			Step:   3,
			Key:    "router_link",
			Title:  "路由器链路质量检查",
			Status: "error",
			Pass:   false,
			Detail: "漫游通道尚未连通，请检查当前网络或确认公司路由器已开启异地组网。",
		}
	}
	checks = append(checks, linkCheck)

	// Step 4: Live TCP probe with 2s timeout
	probeCtx, probeCancel := context.WithTimeout(ctx, defaultRDPProbeTimeout)
	probeStart := time.Now()
	conn, dialErr := dialFn(probeCtx, "tcp", net.JoinHostPort(cleanIP, strconv.Itoa(cleanPort)))
	probeCancel()

	var probeMs int64
	reachable := false
	var tcpCheck RDPDiagnoseCheck
	if dialErr == nil && conn != nil {
		_ = conn.Close()
		probeMs = time.Since(probeStart).Milliseconds()
		if probeMs <= 0 {
			probeMs = 1
		}
		reachable = true
		tcpCheck = RDPDiagnoseCheck{
			Step:      4,
			Key:       "tcp_probe",
			Title:     "目标端口 TCP 实测",
			Status:    "ok",
			Pass:      true,
			Detail:    fmt.Sprintf("✅ 目标 %s:%d 端口可达（%dms），桌面直接双击 .rdp 图标即可秒连！", cleanIP, cleanPort, probeMs),
			LatencyMs: probeMs,
		}
	} else {
		tcpCheck = RDPDiagnoseCheck{
			Step:   4,
			Key:    "tcp_probe",
			Title:  "目标端口 TCP 实测",
			Status: "error",
			Pass:   false,
			Detail: fmt.Sprintf("❌ 目标 %s:%d 端口无响应（%s）", cleanIP, cleanPort, summarizeTCPDialError(dialErr)),
		}
	}
	checks = append(checks, tcpCheck)

	// Synthesize plain-language summary
	var summary string
	if reachable {
		if atHomeLAN {
			summary = fmt.Sprintf("✅ 目标 %s:%d 端口可达（%dms），桌面直接双击 .rdp 图标即可秒连！（提示：当前仍连接公司局域网网关，测试离家远程桌面请先拔掉公司网线）", cleanIP, cleanPort, probeMs)
		} else {
			summary = fmt.Sprintf("✅ 目标 %s:%d 端口可达（%dms），桌面直接双击 .rdp 图标即可秒连！", cleanIP, cleanPort, probeMs)
		}
	} else {
		switch {
		case unpaired:
			summary = "尚未配对路由器，请先在首页完成配对或粘贴随身 AI 护航接入码后再测。"
		case !atHomeLAN && !tunnelSt.ServiceRunning && tunnelSt.ServiceInstalled:
			summary = "CairnRoamingSvc 服务已安装但当前正在重连/恢复中（无需重复安装）——请稍候 2 秒点击上方「立即重试拉起 TUN」后再测。"
		case !atHomeLAN && !tunnelSt.ServiceRunning:
			summary = "尚未安装或启动 CairnRoamingSvc 原 IP 透明直连服务——请先点击上方「一键安装并开启原 IP 透明直连」后再测。"
		case !atHomeLAN && !tunnelSt.TunModeEnabled:
			summary = "原 IP 透明直连开关已暂停——请打开上方「启用原 IP 透明直连」开关后再测。"
		case !atHomeLAN && !tunnelSt.TunActive:
			summary = "TUN 虚拟网卡尚未就绪——请点击上方「立即重试拉起 TUN」等待绿灯亮起后再测。"
		case !linkOK:
			summary = "与公司路由器的漫游通道尚未连通——请检查手机热点网络或稍等几秒重试。"
		case atHomeLAN:
			summary = fmt.Sprintf("当前位于公司局域网，但目标电脑 %s 的 %d 端口无响应——请确认对方电脑已开机、未休眠且已在系统设置中开启“允许远程桌面”。", cleanIP, cleanPort)
		default:
			summary = fmt.Sprintf("隧道已通，但目标电脑 %s 的 %d 端口无响应——请确认对方电脑已开机、未休眠且已在系统设置中开启“允许远程桌面”。", cleanIP, cleanPort)
		}
	}

	elapsedMs := time.Since(startedAt).Milliseconds()
	if elapsedMs <= 0 {
		elapsedMs = 1
	}

	return RDPDiagnoseResult{
		OK:        true,
		Reachable: reachable,
		TargetIP:  cleanIP,
		Port:      cleanPort,
		LatencyMs: probeMs,
		ElapsedMs: elapsedMs,
		CheckedAt: time.Now().Format("15:04:05"),
		Summary:   summary,
		Checks:    checks,
	}, nil
}

func firstNonEmptyTrimmed(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
