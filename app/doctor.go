package main

import (
	"bufio"
	"context"
	"encoding/binary"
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
	Name               string `json:"name"`
	Description        string `json:"description"`
	Status             string `json:"status"`
	InterfaceIndex     uint32 `json:"interface_index,omitempty"`
	HijacksPublicRoute bool   `json:"hijacks_public_route,omitempty"`
	RouteScope         string `json:"route_scope,omitempty"` // "public_default" | "private_only" | "unknown"
}

type VpnTunCheck struct {
	ActiveAdapterCount  int           `json:"active_adapter_count"`
	VpnTunAdapters      []AdapterItem `json:"vpn_tun_adapters"`
	PrivateOnlyAdapters []AdapterItem `json:"private_only_adapters,omitempty"`
	PrivateOnlySummary  string        `json:"private_only_summary,omitempty"`
	HasConflict         bool          `json:"has_conflict"`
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
	DevProxy        DevProxyReport     `json:"dev_proxy"`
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
	aiDomainRegex   = regexp.MustCompile(`(?i)(^|\.)(openai\.com|anthropic\.com|claude\.ai|chatgpt\.com|googleapis\.com|generativelanguage\.googleapis\.com|aiplatform\.googleapis\.com|gemini\.google\.com|aistudio\.google\.com|github\.com|githubusercontent\.com|cursor\.sh|cursor\.com|copilot\.github\.com|huggingface\.co|deepseek\.com|google\.com|discord\.com|telegram\.org)$`)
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

func lookupProcessEnvCaseInsensitive(name string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv(strings.ToLower(name))); v != "" {
		return v
	}
	for _, kv := range os.Environ() {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			if strings.EqualFold(kv[:idx], name) {
				if val := strings.TrimSpace(kv[idx+1:]); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func CheckEnvProxy() EnvProxyCheck {
	names := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"}
	out := EnvProxyCheck{
		Variables: []EnvProxyVar{},
	}
	for _, name := range names {
		procVal := lookupProcessEnvCaseInsensitive(name)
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
	matched := []AdapterItem{}
	var privateOnly []AdapterItem
	var privateNames []string
	hasConflict := false
	for _, ad := range adapters {
		if st := strings.TrimSpace(ad.Status); st != "" && !strings.EqualFold(st, "up") {
			continue
		}
		if vpnAdapterRegex.MatchString(ad.Name) || vpnAdapterRegex.MatchString(ad.Description) {
			hijacks, scope := NormalizeRouteScope(ad.HijacksPublicRoute, ad.RouteScope)
			ad.HijacksPublicRoute = hijacks
			ad.RouteScope = scope
			matched = append(matched, ad)
			if !hijacks && scope == RouteScopePrivateOnly {
				privateOnly = append(privateOnly, ad)
				if lbl := firstNonEmptyStr(strings.TrimSpace(ad.Name), strings.TrimSpace(ad.Description)); lbl != "" {
					privateNames = append(privateNames, lbl)
				}
			} else {
				hasConflict = true
			}
		}
	}
	privateSummary := ""
	if len(privateNames) > 0 {
		privateSummary = fmt.Sprintf("私网虚拟网卡（%s，未劫持公网出口）", strings.Join(privateNames, "、"))
	}
	return VpnTunCheck{
		ActiveAdapterCount:  len(adapters),
		VpnTunAdapters:      matched,
		PrivateOnlyAdapters: privateOnly,
		PrivateOnlySummary:  privateSummary,
		HasConflict:         hasConflict,
	}
}

func isHostsBlockIP(ip string) bool {
	s := strings.TrimSpace(ip)
	return s == "127.0.0.1" || s == "0.0.0.0" || s == "::1" || s == "::"
}

func isBrowserUpdateHostsDomain(domain string) bool {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	switch d {
	case "update.googleapis.com",
		"dl.google.com",
		"clients2.google.com",
		"clients2.googleusercontent.com",
		"edgedl.me.gvt1.com",
		"tools.google.com":
		return true
	default:
		return false
	}
}

func isAIConflictHostsEntry(ip, domain string) bool {
	d := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if d == "" {
		return false
	}
	if isHostsBlockIP(ip) && isBrowserUpdateHostsDomain(d) {
		return false
	}
	return aiDomainRegex.MatchString(d)
}

func DefaultSystemHostsPath() string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	return filepath.Join(sysRoot, "System32", "drivers", "etc", "hosts")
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
			if isAIConflictHostsEntry(ip, dom) {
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
		hostsPath = DefaultSystemHostsPath()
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

type WinHTTPProxyCheck struct {
	Enabled     bool   `json:"enabled"`
	ProxyServer string `json:"proxy_server,omitempty"`
	Source      string `json:"source,omitempty"` // "registry" | "netsh"
}

// LocalOSConflictSnapshot unifies all 5 categories of local OS network/proxy conflicts
// across doctor.go, device_env_reporter.go, repair.go, and anti_risk.go (single source of truth).
type LocalOSConflictSnapshot struct {
	SystemProxy          SystemProxyCheck      `json:"system_proxy"`
	WinHTTPProxy         WinHTTPProxyCheck     `json:"winhttp_proxy"`
	EnvProxy             EnvProxyCheck         `json:"env_proxy"`
	VpnTun               VpnTunCheck           `json:"vpn_tun"`
	ConflictingAdapters  []DeviceEnvVPNAdapter `json:"conflicting_adapters"`
	PrivateVPNAdapters   []DeviceEnvVPNAdapter `json:"private_vpn_adapters,omitempty"`
	HostsFile            HostsFileCheck        `json:"hosts_file"`
	HostsOverrideDomains []string              `json:"hosts_override_domains"`
	DefaultGateways      []string              `json:"default_gateways"`
	DNSServers           []string              `json:"dns_servers"`
	DNSBypass            bool                  `json:"dns_bypass"`
	DualNICDNS           *DualNICDNSStatus     `json:"dual_nic_dns,omitempty"`
	DoHBypass            bool                  `json:"doh_bypass"`
	DoHServers           []string              `json:"doh_servers,omitempty"`
	IPv6DirectLeak       bool                  `json:"ipv6_direct_leak"`
	IPv6GlobalAddrs      []string              `json:"ipv6_global_addrs,omitempty"`
	AnyConflict          bool                  `json:"any_conflict"`
}

// WindowsDoHCheck captures Windows DNS-over-HTTPS policy & per-interface DoH settings.
type WindowsDoHCheck struct {
	EnableAutoDoh       uint32   `json:"enable_auto_doh"`
	InterfaceDoHServers []string `json:"interface_doh_servers,omitempty"`
	HasBypass           bool     `json:"has_bypass"`
}

// EvaluateWindowsDoHBypass returns true when connected to a Cairn router and Windows DoH policy
// (EnableAutoDoh >= 2) or per-interface DohFlags targeting non-router DNS servers could bypass
// the router's smart DNS split-routing.
func EvaluateWindowsDoHBypass(connected bool, routerIP string, enableAutoDoh uint32, interfaceDoHServers []string) bool {
	if !connected {
		return false
	}
	if enableAutoDoh >= 2 {
		return true
	}
	rip := strings.TrimSpace(routerIP)
	for _, srv := range interfaceDoHServers {
		s := strings.TrimSpace(srv)
		if s == "" {
			continue
		}
		if rip == "" || !strings.EqualFold(s, rip) {
			return true
		}
	}
	return false
}

// CheckWindowsDoHBypass inspects HKLM\SYSTEM\CurrentControlSet\Services\Dnscache\Parameters\EnableAutoDoh
// and per-interface DohInterfaceSettings\Doh\*\DohFlags (read-only, zero network calls).
func CheckWindowsDoHBypass(connected bool, routerIP string) WindowsDoHCheck {
	const dnscacheParams = `SYSTEM\CurrentControlSet\Services\Dnscache\Parameters`
	const ifaceParamsRoot = `SYSTEM\CurrentControlSet\Services\Dnscache\InterfaceSpecificParameters`

	var res WindowsDoHCheck
	if v, ok, err := regReadDword(hkeyLocalMachine, dnscacheParams, "EnableAutoDoh"); err == nil && ok {
		res.EnableAutoDoh = v
	}

	seen := make(map[string]struct{})
	if guids, err := regEnumSubkeys(hkeyLocalMachine, ifaceParamsRoot); err == nil {
		for _, guid := range guids {
			dohRoot := ifaceParamsRoot + `\` + guid + `\DohInterfaceSettings\Doh`
			servers, err := regEnumSubkeys(hkeyLocalMachine, dohRoot)
			if err != nil {
				continue
			}
			for _, srv := range servers {
				if flags, ok, err := regReadDword(hkeyLocalMachine, dohRoot+`\`+srv, "DohFlags"); err == nil && ok && flags > 0 {
					s := strings.TrimSpace(srv)
					if s != "" {
						if _, exists := seen[s]; !exists {
							seen[s] = struct{}{}
							res.InterfaceDoHServers = append(res.InterfaceDoHServers, s)
						}
					}
				}
			}
		}
	}

	res.HasBypass = EvaluateWindowsDoHBypass(connected, routerIP, res.EnableAutoDoh, res.InterfaceDoHServers)
	return res
}

// ParseWinHTTPSettingsBinary parses HKLM\...\Internet Settings\Connections\WinHttpSettings (REG_BINARY).
// Byte 8..11 holds flags (bit 0x02 = manual proxy enabled); byte 12..15 holds ASCII proxy string length.
func ParseWinHTTPSettingsBinary(data []byte) (bool, string) {
	if len(data) < 16 {
		return false, ""
	}
	flags := binary.LittleEndian.Uint32(data[8:12])
	if flags&0x02 == 0 {
		return false, ""
	}
	strLen := int(binary.LittleEndian.Uint32(data[12:16]))
	if strLen <= 0 || 16+strLen > len(data) {
		return true, ""
	}
	server := strings.TrimSpace(string(data[16 : 16+strLen]))
	if server == "" {
		return false, ""
	}
	return true, server
}

// ParseNetshWinHTTPProxyOutput parses `netsh winhttp show proxy` output (English & Chinese Windows).
func ParseNetshWinHTTPProxyOutput(out string) (bool, string) {
	low := strings.ToLower(out)
	if strings.Contains(low, "direct access") || strings.Contains(out, "直接访问") {
		return false, ""
	}
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		lowLine := strings.ToLower(line)
		if strings.Contains(lowLine, "proxy server") || strings.Contains(line, "代理服务器") {
			if idx := strings.IndexAny(line, ":："); idx >= 0 {
				val := strings.TrimSpace(line[idx+1:])
				if val != "" && !strings.EqualFold(val, "(none)") && val != "无" {
					return true, val
				}
			}
		}
	}
	return false, ""
}

// CheckWinHTTPProxy checks whether Windows WinHTTP service-level proxy is configured.
// Reads the registry binary value directly (<0.1ms, zero subprocess) and falls back to netsh only if unreadable.
func CheckWinHTTPProxy() WinHTTPProxyCheck {
	const subkey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Internet Settings\Connections`
	if data, ok, err := regReadBinary(hkeyLocalMachine, subkey, "WinHttpSettings"); err == nil && ok {
		enabled, srv := ParseWinHTTPSettingsBinary(data)
		return WinHTTPProxyCheck{
			Enabled:     enabled,
			ProxyServer: srv,
			Source:      "registry",
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := runHiddenCmd(ctx, "netsh", "winhttp", "show", "proxy")
	if err == nil && out != "" {
		enabled, srv := ParseNetshWinHTTPProxyOutput(out)
		return WinHTTPProxyCheck{
			Enabled:     enabled,
			ProxyServer: srv,
			Source:      "netsh",
		}
	}
	return WinHTTPProxyCheck{Source: "registry"}
}

// EvaluateDNSBypass returns true when connected to a Cairn router and the active NIC DNS servers
// do not point exclusively to the Cairn router IP (indicating manual static DNS override or a
// secondary NIC introducing a foreign-subnet DNS server that splits/leaks DNS queries).
func EvaluateDNSBypass(connected bool, routerIP string, dnsServers []string) bool {
	if !connected {
		return false
	}
	rip := strings.TrimSpace(routerIP)
	if rip == "" || len(dnsServers) == 0 {
		return false
	}
	hasRouter := false
	for _, s := range dnsServers {
		clean := strings.TrimSpace(s)
		if clean == "" {
			continue
		}
		if strings.EqualFold(clean, rip) {
			hasRouter = true
			continue
		}
		return true
	}
	return !hasRouter
}

func extractUniqueHostsDomains(h HostsFileCheck) []string {
	if !h.HasAIOverride || len(h.AIDomainOverrides) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(h.AIDomainOverrides))
	out := make([]string, 0, len(h.AIDomainOverrides))
	for _, o := range h.AIDomainOverrides {
		d := strings.ToLower(strings.TrimSpace(o.Domain))
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// CollectLocalOSConflicts is the unified single-source-of-truth collector for all 5 local OS conflict classes:
// 1) System/WinHTTP proxy, 2) Env proxy, 3) Third-party VPN/TUN, 4) DNS bypass / hosts AI override, 5) IPv6 direct leak.
func CollectLocalOSConflicts(routerIP string, connected bool, ownRoamingActive bool) LocalOSConflictSnapshot {
	return CollectLocalOSConflictsWithTrusted(routerIP, connected, ownRoamingActive, nil)
}

// CollectLocalOSConflictsWithTrusted collects local OS conflicts while applying Layer-1 route-scope
// classification and Layer-2 user-trusted virtual adapter filtering (with public-route hijack guardrail).
func CollectLocalOSConflictsWithTrusted(routerIP string, connected bool, ownRoamingActive bool, trustedAdapters []string) LocalOSConflictSnapshot {
	sysProxy := CheckWindowsSystemProxy()
	winHTTP := CheckWinHTTPProxy()
	envProxy := CheckEnvProxy()
	netSnap := collectWindowsNetworkSnapshot()
	vpnCheck := DetectVpnAdapters(netSnap.Adapters)
	conflictingVPN, privateVPN := FilterConflictingVPNAdaptersWithTrusted(netSnap.Adapters, ownRoamingActive, trustedAdapters)
	hostsCheck := CheckHostsFile("")
	hostsDomains := extractUniqueHostsDomains(hostsCheck)
	dohCheck := CheckWindowsDoHBypass(connected, routerIP)
	dnsBypass := EvaluateDNSBypass(connected, routerIP, netSnap.DNSServers) || dohCheck.HasBypass
	ipv6Leak, ipv6Addrs := DetectIPv6DirectLeak(netSnap.Adapters)

	anyConflict := sysProxy.HasConflict || winHTTP.Enabled || envProxy.HasConflict ||
		len(conflictingVPN) > 0 || hostsCheck.HasAIOverride || dnsBypass || dohCheck.HasBypass || ipv6Leak

	return LocalOSConflictSnapshot{
		SystemProxy:          sysProxy,
		WinHTTPProxy:         winHTTP,
		EnvProxy:             envProxy,
		VpnTun:               vpnCheck,
		ConflictingAdapters:  conflictingVPN,
		PrivateVPNAdapters:   privateVPN,
		HostsFile:            hostsCheck,
		HostsOverrideDomains: hostsDomains,
		DefaultGateways:      netSnap.DefaultGateways,
		DNSServers:           netSnap.DNSServers,
		DNSBypass:            dnsBypass,
		DoHBypass:            dohCheck.HasBypass,
		DoHServers:           dohCheck.InterfaceDoHServers,
		IPv6DirectLeak:       ipv6Leak,
		IPv6GlobalAddrs:      ipv6Addrs,
		AnyConflict:          anyConflict,
	}
}

func RunProxyConflictCheck() ProxyConflictReport {
	local := CollectLocalOSConflicts("", false, false)
	sysProxy := local.SystemProxy
	envProxy := local.EnvProxy
	vpnCheck := local.VpnTun

	suggestions := []string{}
	if sysProxy.HasConflict {
		suggestions = append(suggestions, "检测到 Windows 系统代理或 PAC 自动配置处于开启状态，建议在「Windows 设置 → 网络和 Internet → 代理」中关闭系统代理，由路由器统一接管分流。")
	}
	if envProxy.HasConflict {
		suggestions = append(suggestions, "检测到终端环境变量代理（HTTP_PROXY/HTTPS_PROXY/ALL_PROXY），可能与路由器透明分流冲突，建议清理残留环境变量。")
	}
	if vpnCheck.HasConflict {
		names := make([]string, 0, len(vpnCheck.VpnTunAdapters))
		for _, a := range vpnCheck.VpnTunAdapters {
			if !a.HijacksPublicRoute && a.RouteScope == RouteScopePrivateOnly {
				continue
			}
			names = append(names, a.Name)
		}
		if len(names) > 0 {
			suggestions = append(suggestions, fmt.Sprintf("检测到活跃的第三方 VPN/TUN 虚拟网卡（%s），可能抢占本机路由表导致延迟或断流，使用路由器时建议关闭冲突客户端。", strings.Join(names, ", ")))
		}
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

	local := CollectLocalOSConflicts(routerIP, false, false)
	sysProxy := local.SystemProxy
	envProxy := local.EnvProxy
	vpnCheck := local.VpnTun
	hostsCheck := local.HostsFile

	client := NewRouterClient(routerIP, routerPort)
	probe := client.ProbeSession(ctx)

	routerCheck := RouterNetworkCheck{
		TargetRouterIP:        routerIP,
		SessionURL:            probe.SessionURL,
		DefaultGateways:       local.DefaultGateways,
		DNSServers:            local.DNSServers,
		GatewayPointsToRouter: containsString(local.DefaultGateways, routerIP),
		DNSPointsToRouter:     containsString(local.DNSServers, routerIP),
		RouterReachable:       probe.Reachable,
		RouterHTTPStatus:      probe.HTTPStatus,
		RouterLatencyMs:       probe.LatencyMs,
		RouterError:           probe.Error,
	}

	issues := []string{}
	recs := []string{}

	if sysProxy.HasConflict {
		issues = append(issues, fmt.Sprintf("Windows 系统代理残留已启用（ProxyServer=%s AutoConfigURL=%s）", sysProxy.ProxyServer, sysProxy.AutoConfigURL))
		recs = append(recs, "关闭 Windows 系统代理，避免与路由器透明网关重复代理。")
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
	devProxy := ScanDevProxies()
	if devProxy.HasConflict {
		issues = append(issues, devProxy.Summary)
		recs = append(recs, "可在「设备与引擎 → 系统代理」中一键备份并清理 git/npm/pip 终端代理残留。")
	}
	if vpnCheck.HasConflict {
		var names []string
		for _, a := range vpnCheck.VpnTunAdapters {
			if !a.HijacksPublicRoute && a.RouteScope == RouteScopePrivateOnly {
				continue
			}
			names = append(names, a.Name)
		}
		if len(names) > 0 {
			issues = append(issues, "检测到活跃第三方 VPN/TUN 虚拟网卡："+strings.Join(names, ", "))
			recs = append(recs, "若正在使用路由器分流，请退出或暂停本机第三方 VPN/TUN 客户端。")
		}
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
		issues = append(issues, fmt.Sprintf("当前默认网关（%s）未指向路由器（%s）", gws, routerIP))
		recs = append(recs, fmt.Sprintf("确认本机已通过网线或局域网接入路由器（%s）。", routerIP))
	}
	if !routerCheck.DNSPointsToRouter {
		dnss := "无"
		if len(routerCheck.DNSServers) > 0 {
			dnss = strings.Join(routerCheck.DNSServers, ", ")
		}
		issues = append(issues, fmt.Sprintf("当前 DNS（%s）未指向路由器（%s）", dnss, routerIP))
		recs = append(recs, fmt.Sprintf("建议将网卡 DNS 设为自动获取（DHCP）或指向 %s 以启用路由器智能 DNS 分流。", routerIP))
	}
	if !routerCheck.RouterReachable {
		issues = append(issues, fmt.Sprintf("路由器管理接口不可达（%s）", routerCheck.SessionURL))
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
		DevProxy:        devProxy,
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
