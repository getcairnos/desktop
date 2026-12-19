package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

type SystemProxyCheck struct {
	ProxyEnable   bool   `json:"proxy_enable"`
	ProxyServer   string `json:"proxy_server"`
	ProxyOverride string `json:"proxy_override"`
	AutoConfigURL string `json:"auto_config_url"`
	HasConflict   bool   `json:"has_conflict"`
}

type EnvProxyVar struct {
	Name    string `json:"name"`
	Process string `json:"process"`
	User    string `json:"user"`
	Machine string `json:"machine"`
}

type EnvProxyCheck struct {
	Variables   []EnvProxyVar `json:"variables"`
	HasConflict bool          `json:"has_conflict"`
}

type AdapterItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
}

type VpnTunCheck struct {
	ActiveAdapterCount int           `json:"active_adapter_count"`
	VpnTunAdapters     []AdapterItem `json:"vpn_tun_adapters"`
	HasConflict        bool          `json:"has_conflict"`
}

type HostsOverride struct {
	IP     string `json:"ip"`
	Domain string `json:"domain"`
}

type HostsFileCheck struct {
	Path              string          `json:"path"`
	Readable          bool            `json:"readable"`
	ActiveEntryCount  int             `json:"active_entry_count"`
	AIDomainOverrides []HostsOverride `json:"ai_domain_overrides"`
	HasAIOverride     bool            `json:"has_ai_override"`
}

type RouterNetworkCheck struct {
	TargetRouterIP        string   `json:"target_router_ip"`
	SessionURL            string   `json:"session_url"`
	DefaultGateways       []string `json:"default_gateways"`
	DNSServers            []string `json:"dns_servers"`
	GatewayPointsToRouter bool     `json:"gateway_points_to_router"`
	DNSPointsToRouter     bool     `json:"dns_points_to_router"`
	RouterReachable       bool     `json:"router_reachable"`
	RouterHTTPStatus      int      `json:"router_http_status"`
	RouterLatencyMs       int64    `json:"router_latency_ms"`
	RouterError           string   `json:"router_error"`
}

type DoctorReport struct {
	Tool            string             `json:"tool"`
	Version         string             `json:"version"`
	Hostname        string             `json:"hostname"`
	CheckedAt       string             `json:"checked_at"`
	OverallStatus   string             `json:"overall_status"`
	SystemProxy     SystemProxyCheck   `json:"system_proxy"`
	EnvProxy        EnvProxyCheck      `json:"env_proxy"`
	VpnTun          VpnTunCheck        `json:"vpn_tun"`
	HostsFile       HostsFileCheck     `json:"hosts_file"`
	RouterNetwork   RouterNetworkCheck `json:"router_network"`
	Issues          []string           `json:"issues"`
	Recommendations []string           `json:"recommendations"`
}

type ProxyConflictReport struct {
	CheckedAt      string           `json:"checked_at"`
	HasConflict    bool             `json:"has_conflict"`
	SystemProxy    SystemProxyCheck `json:"system_proxy"`
	EnvProxy       EnvProxyCheck    `json:"env_proxy"`
	VpnTunAdapters VpnTunCheck      `json:"vpn_tun_adapters"`
	Suggestions    []string         `json:"suggestions"`
}

type FlushDNSResult struct {
	OK        bool   `json:"ok"`
	ExitCode  int    `json:"exit_code"`
	Output    string `json:"output"`
	FlushedAt string `json:"flushed_at"`
}

var (
	vpnAdapterRegex = regexp.MustCompile(`(?i)(easetun|wireguard|tailscale|easytier|tap-windows|openvpn|wintun|zerotier|\butun\d*\b|\btun\d*\b)`)
	aiDomainRegex   = regexp.MustCompile(`(?i)(openai\.com|anthropic\.com|claude\.ai|chatgpt\.com|googleapis\.com|generativelanguage\.googleapis\.com|github\.com|githubusercontent\.com|cursor\.sh|cursor\.com|copilot\.github\.com|huggingface\.co|deepseek\.com|google\.com)`)
)

func CheckWindowsSystemProxy() SystemProxyCheck {
	const subkey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	res := SystemProxyCheck{}
	if v, ok, err := regReadDword(hkeyCurrentUser, subkey, "ProxyEnable"); err == nil && ok {
		res.ProxyEnable = v != 0
	}
	if s, ok, err := regReadString(hkeyCurrentUser, subkey, "ProxyServer"); err == nil && ok {
		res.ProxyServer = strings.TrimSpace(s)
	}
	if s, ok, err := regReadString(hkeyCurrentUser, subkey, "ProxyOverride"); err == nil && ok {
		res.ProxyOverride = strings.TrimSpace(s)
	}
	if s, ok, err := regReadString(hkeyCurrentUser, subkey, "AutoConfigURL"); err == nil && ok {
		res.AutoConfigURL = strings.TrimSpace(s)
	}
	res.HasConflict = res.ProxyEnable || res.AutoConfigURL != ""
	return res
}

func readRegistryEnv(root uintptr, subkey, name string) string {
	if s, ok, err := regReadString(root, subkey, name); err == nil && ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if s, ok, err := regReadString(root, subkey, strings.ToLower(name)); err == nil && ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return ""
}

func CheckEnvProxy() EnvProxyCheck {
	names := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"}
	out := EnvProxyCheck{
		Variables: []EnvProxyVar{},
	}
	for _, name := range names {
		procVal := strings.TrimSpace(os.Getenv(name))
		if procVal == "" {
			procVal = strings.TrimSpace(os.Getenv(strings.ToLower(name)))
		}
		userVal := readRegistryEnv(hkeyCurrentUser, `Environment`, name)
		machVal := readRegistryEnv(hkeyLocalMachine, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, name)
		if procVal != "" || userVal != "" || machVal != "" {
			out.Variables = append(out.Variables, EnvProxyVar{
				Name:    name,
				Process: procVal,
				User:    userVal,
				Machine: machVal,
			})
			if name != "NO_PROXY" {
				out.HasConflict = true
			}
		}
	}
	return out
}

func DetectVpnAdapters(adapters []AdapterItem) VpnTunCheck {
	conflicts := []AdapterItem{}
	for _, ad := range adapters {
		if st := strings.TrimSpace(ad.Status); st != "" && !strings.EqualFold(st, "up") {
			continue
		}
		if vpnAdapterRegex.MatchString(ad.Name) || vpnAdapterRegex.MatchString(ad.Description) {
			conflicts = append(conflicts, ad)
		}
	}
	return VpnTunCheck{
		ActiveAdapterCount: len(adapters),
		VpnTunAdapters:     conflicts,
		HasConflict:        len(conflicts) > 0,
	}
}

func ParseHostsContent(path, content string) HostsFileCheck {
	out := HostsFileCheck{
		Path:              path,
		Readable:          true,
		AIDomainOverrides: []HostsOverride{},
	}
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		out.ActiveEntryCount++
		ip := fields[0]
		for _, dom := range fields[1:] {
			if aiDomainRegex.MatchString(dom) {
				out.AIDomainOverrides = append(out.AIDomainOverrides, HostsOverride{
					IP:     ip,
					Domain: dom,
				})
			}
		}
	}
	out.HasAIOverride = len(out.AIDomainOverrides) > 0
	return out
}

func CheckHostsFile(customPath string) HostsFileCheck {
	hostsPath := customPath
	if hostsPath == "" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		hostsPath = filepath.Join(sysRoot, "System32", "drivers", "etc", "hosts")
	}
	data, err := os.ReadFile(hostsPath)
	if err != nil {
		return HostsFileCheck{
			Path:              hostsPath,
			Readable:          false,
			AIDomainOverrides: []HostsOverride{},
		}
	}
	return ParseHostsContent(hostsPath, string(data))
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if strings.EqualFold(strings.TrimSpace(s), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func RunProxyConflictCheck() ProxyConflictReport {
	sysProxy := CheckWindowsSystemProxy()
	envProxy := CheckEnvProxy()
	netSnap := collectWindowsNetworkSnapshot()
	vpnCheck := DetectVpnAdapters(netSnap.Adapters)

	suggestions := []string{}
	if sysProxy.HasConflict {
		suggestions = append(suggestions, "检测到 Windows 系统代理或 PAC 自动配置处于开启状态，建议在「Windows 设置 → 网络和 Internet → 代理」中关闭系统代理，由成蹊路由器统一接管分流。")
	}
	if envProxy.HasConflict {
		suggestions = append(suggestions, "检测到终端环境变量代理（HTTP_PROXY/HTTPS_PROXY/ALL_PROXY），可能与成蹊路由器透明分流冲突，建议清理残留环境变量。")
	}
	if vpnCheck.HasConflict {
		names := make([]string, 0, len(vpnCheck.VpnTunAdapters))
		for _, a := range vpnCheck.VpnTunAdapters {
			names = append(names, a.Name)
		}
		suggestions = append(suggestions, fmt.Sprintf("检测到活跃的第三方 VPN/TUN 虚拟网卡（%s），可能抢占本机路由表导致延迟或断流，使用成蹊路由器时建议关闭冲突客户端。", strings.Join(names, ", ")))
	}

	return ProxyConflictReport{
		CheckedAt:      time.Now().Format(time.RFC3339),
		HasConflict:    sysProxy.HasConflict || envProxy.HasConflict || vpnCheck.HasConflict,
		SystemProxy:    sysProxy,
		EnvProxy:       envProxy,
		VpnTunAdapters: vpnCheck,
		Suggestions:    suggestions,
	}
}

func RunNetworkDoctor(ctx context.Context, routerIP string, routerPort int) DoctorReport {
	if strings.TrimSpace(routerIP) == "" {
		routerIP = DefaultRouterIP
	}
	if routerPort <= 0 {
		routerPort = DefaultRouterPort
	}

	sysProxy := CheckWindowsSystemProxy()
	envProxy := CheckEnvProxy()
	netSnap := collectWindowsNetworkSnapshot()
	vpnCheck := DetectVpnAdapters(netSnap.Adapters)
	hostsCheck := CheckHostsFile("")

	client := NewRouterClient(routerIP, routerPort)
	probe := client.ProbeSession(ctx)

	routerCheck := RouterNetworkCheck{
		TargetRouterIP:        routerIP,
		SessionURL:            probe.SessionURL,
		DefaultGateways:       netSnap.DefaultGateways,
		DNSServers:            netSnap.DNSServers,
		GatewayPointsToRouter: containsString(netSnap.DefaultGateways, routerIP),
		DNSPointsToRouter:     containsString(netSnap.DNSServers, routerIP),
		RouterReachable:       probe.Reachable,
		RouterHTTPStatus:      probe.HTTPStatus,
		RouterLatencyMs:       probe.LatencyMs,
		RouterError:           probe.Error,
	}

	issues := []string{}
	recs := []string{}

	if sysProxy.HasConflict {
		issues = append(issues, fmt.Sprintf("Windows 系统代理残留已启用（ProxyServer=%s AutoConfigURL=%s）", sysProxy.ProxyServer, sysProxy.AutoConfigURL))
		recs = append(recs, "关闭 Windows 系统代理，避免与成蹊路由器透明网关重复代理。")
	}
	if envProxy.HasConflict {
		var names []string
		for _, v := range envProxy.Variables {
			if v.Name != "NO_PROXY" {
				names = append(names, v.Name)
			}
		}
		issues = append(issues, "存在环境变量代理："+strings.Join(names, ", "))
		recs = append(recs, "清理终端/系统中的 HTTP_PROXY、HTTPS_PROXY、ALL_PROXY 环境变量。")
	}
	if vpnCheck.HasConflict {
		var names []string
		for _, a := range vpnCheck.VpnTunAdapters {
			names = append(names, a.Name)
		}
		issues = append(issues, "检测到活跃第三方 VPN/TUN 虚拟网卡："+strings.Join(names, ", "))
		recs = append(recs, "若正在使用成蹊路由器分流，请退出或暂停本机第三方 VPN/TUN 客户端。")
	}
	if hostsCheck.HasAIOverride {
		seen := map[string]bool{}
		var doms []string
		for _, o := range hostsCheck.AIDomainOverrides {
			if !seen[o.Domain] {
				seen[o.Domain] = true
				doms = append(doms, o.Domain)
			}
		}
		issues = append(issues, "本机 hosts 文件包含 AI/常用域名覆盖："+strings.Join(doms, ", "))
		recs = append(recs, `检查 C:\Windows\System32\drivers\etc\hosts，清理过期的 AI/代理域名强制解析条目。`)
	}
	if !routerCheck.GatewayPointsToRouter {
		gws := "无"
		if len(routerCheck.DefaultGateways) > 0 {
			gws = strings.Join(routerCheck.DefaultGateways, ", ")
		}
		issues = append(issues, fmt.Sprintf("当前默认网关（%s）未指向成蹊路由器（%s）", gws, routerIP))
		recs = append(recs, fmt.Sprintf("确认本机已通过网线或局域网接入成蹊路由器（%s）。", routerIP))
	}
	if !routerCheck.DNSPointsToRouter {
		dnss := "无"
		if len(routerCheck.DNSServers) > 0 {
			dnss = strings.Join(routerCheck.DNSServers, ", ")
		}
		issues = append(issues, fmt.Sprintf("当前 DNS（%s）未指向成蹊路由器（%s）", dnss, routerIP))
		recs = append(recs, fmt.Sprintf("建议将网卡 DNS 设为自动获取（DHCP）或指向 %s 以启用路由器智能 DNS 分流。", routerIP))
	}
	if !routerCheck.RouterReachable {
		issues = append(issues, fmt.Sprintf("成蹊路由器管理接口不可达（%s）", routerCheck.SessionURL))
		recs = append(recs, fmt.Sprintf("检查网线连接及目标路由器地址（当前：%s）。", routerIP))
	}

	overall := "healthy"
	if len(issues) > 0 {
		if !routerCheck.RouterReachable {
			overall = "attention"
		} else {
			overall = "warning"
		}
	}

	hostname := os.Getenv("COMPUTERNAME")
	if hostname == "" {
		hostname, _ = os.Hostname()
	}

	return DoctorReport{
		Tool:            AppNameEN,
		Version:         AppVersion,
		Hostname:        hostname,
		CheckedAt:       time.Now().Format(time.RFC3339),
		OverallStatus:   overall,
		SystemProxy:     sysProxy,
		EnvProxy:        envProxy,
		VpnTun:          vpnCheck,
		HostsFile:       hostsCheck,
		RouterNetwork:   routerCheck,
		Issues:          issues,
		Recommendations: recs,
	}
}

func FlushDNS(ctx context.Context) FlushDNSResult {
	cmd := exec.CommandContext(ctx, "ipconfig", "/flushdns")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x08000000, // CREATE_NO_WINDOW
	}
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = 1
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		}
	}
	return FlushDNSResult{
		OK:        exitCode == 0,
		ExitCode:  exitCode,
		Output:    strings.TrimSpace(string(out)),
		FlushedAt: time.Now().Format(time.RFC3339),
	}
}
