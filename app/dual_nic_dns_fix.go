package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// ActiveNICDNSInfo describes an active physical (non-loopback, non-VPN) network interface
// and its IPv4 addressing, gateway, DNS, and Wi-Fi state for dual-NIC DNS conflict analysis.
type ActiveNICDNSInfo struct {
	Name           string   `json:"name"`
	Description    string   `json:"description,omitempty"`
	InterfaceIndex uint32   `json:"interface_index,omitempty"`
	IsWiFi         bool     `json:"is_wifi"`
	WiFiSSID       string   `json:"wifi_ssid,omitempty"`
	WiFiProfile    string   `json:"wifi_profile,omitempty"`
	IPv4Addrs      []string `json:"ipv4_addrs,omitempty"`
	Gateways       []string `json:"gateways,omitempty"`
	DNSServers     []string `json:"dns_servers,omitempty"`
	DNSIsStatic    bool     `json:"dns_is_static"`
	IsCairnPrimary bool     `json:"is_cairn_primary"`
}

// DisconnectedWiFiBackup stores the Wi-Fi interface and profile/SSID disconnected during repair
// so Restore can reconnect without having deleted any Wi-Fi profile or saved password.
type DisconnectedWiFiBackup struct {
	InterfaceName string `json:"interface_name"`
	SSID          string `json:"ssid,omitempty"`
	Profile       string `json:"profile,omitempty"`
}

// DNSConflictSnapshot persists the pre-fix NIC DNS / Wi-Fi state atomically (0600)
// in %LOCALAPPDATA%\Cairn\dns_conflict_snapshot.json and in memory for one-click restore.
type DNSConflictSnapshot struct {
	Version          int                      `json:"version"`
	SavedAt          string                   `json:"saved_at"`
	RouterIP         string                   `json:"router_ip,omitempty"`
	StaticDNSBackups []DNSAdapterBackup       `json:"static_dns_backups,omitempty"`
	WiFiBackups      []DisconnectedWiFiBackup `json:"wifi_backups,omitempty"`
	Summary          string                   `json:"summary,omitempty"`
}

// DualNICDNSStatus summarizes the current dual-NIC / foreign-subnet DNS conflict analysis.
type DualNICDNSStatus struct {
	CheckedAt            string             `json:"checked_at"`
	RouterIP             string             `json:"router_ip,omitempty"`
	HasConflict          bool               `json:"has_conflict"`
	ConflictType         string             `json:"conflict_type,omitempty"` // "secondary_wifi_dns" | "primary_static_dns" | "both" | "single_nic_foreign" | "secondary_wired_dns"
	CanAutoFix           bool               `json:"can_auto_fix"`
	SafetyBlocked        bool               `json:"safety_blocked,omitempty"`
	SafetyReason         string             `json:"safety_reason,omitempty"`
	Summary              string             `json:"summary,omitempty"`
	ActionPlan           string             `json:"action_plan,omitempty"`
	PrimaryNICs          []ActiveNICDNSInfo `json:"primary_nics,omitempty"`
	ConflictWiFiNICs     []ActiveNICDNSInfo `json:"conflict_wifi_nics,omitempty"`
	StaticDNSPrimaryNICs []ActiveNICDNSInfo `json:"static_dns_primary_nics,omitempty"`
	ForeignDNSServers    []string           `json:"foreign_dns_servers,omitempty"`
	HasSnapshot          bool               `json:"has_snapshot"`
	SnapshotSavedAt      string             `json:"snapshot_saved_at,omitempty"`
	SnapshotSummary      string             `json:"snapshot_summary,omitempty"`
}

// DualNICDNSFixResult is returned by POST /api/fix/dns-conflict and POST /api/fix/dns-conflict/restore.
type DualNICDNSFixResult struct {
	OK              bool              `json:"ok"`
	Action          string            `json:"action"` // "fix_dns_conflict" | "restore_dns_conflict"
	Message         string            `json:"message"`
	AppliedItems    []string          `json:"applied_items,omitempty"`
	NeedsAdmin      bool              `json:"needs_admin,omitempty"`
	AdminHint       string            `json:"admin_hint,omitempty"`
	SafetyBlocked   bool              `json:"safety_blocked,omitempty"`
	HasSnapshot     bool              `json:"has_snapshot"`
	SnapshotSavedAt string            `json:"snapshot_saved_at,omitempty"`
	SnapshotSummary string            `json:"snapshot_summary,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
	Status          *DualNICDNSStatus `json:"status,omitempty"`
}

// DualNICDNSFixOps abstracts Windows NIC/DNS/Wi-Fi commands for hermetic unit testing.
// SECURITY: Implementations MUST pass arguments as exec.Command argv arrays, never via shell string interpolation.
type DualNICDNSFixOps interface {
	ListActiveNICs(ctx context.Context) ([]ActiveNICDNSInfo, error)
	DisconnectWiFi(ctx context.Context, ifaceName string) error
	ConnectWiFi(ctx context.Context, ifaceName, profile, ssid string) error
	ResetNICDNSToDHCP(ctx context.Context, ifaceName string) error
	SetNICStaticDNS(ctx context.Context, ifaceName string, servers []string) error
	FlushDNS(ctx context.Context) FlushDNSResult
}

var errElevationRequired = errors.New("requires administrator elevation")

const adminElevationHintText = "修改网卡静态 DNS 需要管理员权限。请右键点击 AI 电脑助手图标，选择「以管理员身份运行」后再重试，或点击「打开网络连接面板」手动将 IPv4 DNS 设为自动获取。"

// validateNetshArg validates an interface name, Wi-Fi profile, or SSID before passing it to netsh.
// Rejects control characters and shell/netsh metacharacters to prevent argument/command injection.
func validateNetshArg(label, val string) error {
	s := strings.TrimSpace(val)
	if s == "" {
		return fmt.Errorf("%s 不能为空", label)
	}
	if utf8.RuneCountInString(s) > 128 {
		return fmt.Errorf("%s 长度超限", label)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s 包含非法控制字符", label)
		}
		switch r {
		case '"', '\'', '`', ';', '&', '|', '$', '<', '>', '\\', '=':
			return fmt.Errorf("%s 包含非法字符 %q", label, r)
		}
	}
	return nil
}

func validateIPv4Addr(raw string) (string, error) {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil || ip.To4() == nil {
		return "", fmt.Errorf("无效的 IPv4 地址: %q", raw)
	}
	return ip.To4().String(), nil
}

func isElevationRequiredError(output string, err error) bool {
	if errors.Is(err, errElevationRequired) {
		return true
	}
	combined := strings.ToLower(output)
	if err != nil {
		combined += " " + strings.ToLower(err.Error())
	}
	for _, kw := range []string{
		"requires elevation",
		"run as administrator",
		"access is denied",
		"需要提升",
		"以管理员身份运行",
		"拒绝访问",
	} {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return false
}

// parseNetshInterfaceDNS extracts all IPv4 DNS servers from `netsh interface ipv4 show dnsservers`
// and reports whether they are statically configured (not via DHCP).
func parseNetshInterfaceDNS(out string) ([]string, bool) {
	low := strings.ToLower(out)
	isDHCP := strings.Contains(low, "dhcp")
	var servers []string
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		for _, tok := range strings.Fields(scanner.Text()) {
			clean := strings.Trim(tok, ",;()[]")
			ip := net.ParseIP(clean)
			if ip != nil && ip.To4() != nil {
				s := ip.To4().String()
				if _, ok := seen[s]; !ok {
					seen[s] = struct{}{}
					servers = append(servers, s)
				}
			}
		}
	}
	isStatic := !isDHCP && len(servers) > 0
	return servers, isStatic
}

type wlanInterfaceInfo struct {
	Name      string
	Connected bool
	SSID      string
	Profile   string
}

// parseNetshWlanInterfaces parses both English and Chinese output of `netsh wlan show interfaces`.
func parseNetshWlanInterfaces(out string) map[string]wlanInterfaceInfo {
	res := make(map[string]wlanInterfaceInfo)
	var cur *wlanInterfaceInfo
	flush := func() {
		if cur != nil && strings.TrimSpace(cur.Name) != "" {
			res[strings.ToLower(strings.TrimSpace(cur.Name))] = *cur
		}
		cur = nil
	}
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		idx := strings.IndexAny(line, ":：")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if strings.HasPrefix(line[idx:], "：") {
			val = strings.TrimSpace(line[idx+len("："):])
		}
		lowKey := strings.ToLower(key)
		switch {
		case lowKey == "name" || key == "名称" || key == "名稱":
			flush()
			cur = &wlanInterfaceInfo{Name: val}
		case cur == nil:
			continue
		case lowKey == "state" || key == "状态" || key == "狀態":
			lowVal := strings.ToLower(val)
			if lowVal == "connected" || strings.Contains(val, "已连接") || strings.Contains(val, "已連線") {
				cur.Connected = true
			}
		case lowKey == "ssid":
			// Strictly match "SSID", never "BSSID" or "AP BSSID".
			cur.SSID = val
		case lowKey == "profile" || key == "配置文件" || key == "設定檔":
			cur.Profile = val
		}
	}
	flush()
	return res
}

type windowsDualNICDNSFixOps struct{}

// runHiddenNetshCmd executes netsh with an argv slice (never shell interpolation)
// and decodes Windows OEMCP/GBK console output to UTF-8 so Chinese Windows messages parse reliably.
func runHiddenNetshCmd(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "netsh", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNoWindow,
	}
	raw, err := cmd.CombinedOutput()
	return strings.TrimSpace(decodeWindowsOEMOutput(raw)), err
}

func (windowsDualNICDNSFixOps) ListActiveNICs(ctx context.Context) ([]ActiveNICDNSInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	details := collectWindowsAdapterIPv4Details()
	wlanMap := make(map[string]wlanInterfaceInfo)
	wlanCtx, wlanCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	if wlanOut, err := runHiddenNetshCmd(wlanCtx, "wlan", "show", "interfaces"); err == nil && wlanOut != "" {
		wlanMap = parseNetshWlanInterfaces(wlanOut)
	}
	wlanCancel()

	out := make([]ActiveNICDNSInfo, 0, len(details))
	for _, d := range details {
		name := strings.TrimSpace(d.Name)
		if name == "" {
			continue
		}
		info := ActiveNICDNSInfo{
			Name:           name,
			Description:    d.Description,
			InterfaceIndex: d.Index,
			IPv4Addrs:      append([]string(nil), d.IPv4CIDRs...),
			Gateways:       append([]string(nil), d.Gateways...),
		}
		if w, ok := wlanMap[strings.ToLower(name)]; ok && w.Connected {
			info.IsWiFi = true
			info.WiFiSSID = w.SSID
			info.WiFiProfile = w.Profile
		}
		if validateNetshArg("网卡名称", name) == nil {
			dnsCtx, dnsCancel := context.WithTimeout(ctx, 2*time.Second)
			if dnsOut, err := runHiddenNetshCmd(dnsCtx, "interface", "ipv4", "show", "dnsservers", "name="+name); err == nil {
				info.DNSServers, info.DNSIsStatic = parseNetshInterfaceDNS(dnsOut)
			}
			dnsCancel()
		}
		out = append(out, info)
	}
	return out, nil
}

func (windowsDualNICDNSFixOps) DisconnectWiFi(ctx context.Context, ifaceName string) error {
	if err := validateNetshArg("无线网卡名称", ifaceName); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runHiddenNetshCmd(cmdCtx, "wlan", "disconnect", "interface="+strings.TrimSpace(ifaceName))
	if err != nil {
		if isElevationRequiredError(out, err) {
			return fmt.Errorf("%w: %s", errElevationRequired, strings.TrimSpace(out))
		}
		return fmt.Errorf("断开无线网卡 %s 失败: %v (%s)", ifaceName, err, strings.TrimSpace(out))
	}
	return nil
}

func (windowsDualNICDNSFixOps) ConnectWiFi(ctx context.Context, ifaceName, profile, ssid string) error {
	if err := validateNetshArg("无线网卡名称", ifaceName); err != nil {
		return err
	}
	targetProfile := strings.TrimSpace(profile)
	if targetProfile == "" {
		targetProfile = strings.TrimSpace(ssid)
	}
	if err := validateNetshArg("Wi-Fi 配置文件", targetProfile); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	args := []string{"wlan", "connect", "name=" + targetProfile, "interface=" + strings.TrimSpace(ifaceName)}
	if cleanSSID := strings.TrimSpace(ssid); cleanSSID != "" && validateNetshArg("Wi-Fi SSID", cleanSSID) == nil {
		args = append(args, "ssid="+cleanSSID)
	}
	out, err := runHiddenNetshCmd(cmdCtx, args...)
	if err != nil {
		if isElevationRequiredError(out, err) {
			return fmt.Errorf("%w: %s", errElevationRequired, strings.TrimSpace(out))
		}
		return fmt.Errorf("重连无线网卡 %s（%s）失败: %v (%s)", ifaceName, targetProfile, err, strings.TrimSpace(out))
	}
	return nil
}

func (windowsDualNICDNSFixOps) ResetNICDNSToDHCP(ctx context.Context, ifaceName string) error {
	if err := validateNetshArg("网卡名称", ifaceName); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := runHiddenNetshCmd(cmdCtx, "interface", "ipv4", "set", "dnsservers", "name="+strings.TrimSpace(ifaceName), "source=dhcp")
	if err != nil {
		if isElevationRequiredError(out, err) {
			return fmt.Errorf("%w: %s", errElevationRequired, strings.TrimSpace(out))
		}
		return fmt.Errorf("恢复网卡 %s DNS 为自动获取失败: %v (%s)", ifaceName, err, strings.TrimSpace(out))
	}
	return nil
}

func (windowsDualNICDNSFixOps) SetNICStaticDNS(ctx context.Context, ifaceName string, servers []string) error {
	if err := validateNetshArg("网卡名称", ifaceName); err != nil {
		return err
	}
	if len(servers) == 0 {
		return fmt.Errorf("静态 DNS 列表为空")
	}
	validServers := make([]string, 0, len(servers))
	for _, s := range servers {
		clean, err := validateIPv4Addr(s)
		if err != nil {
			return err
		}
		validServers = append(validServers, clean)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cleanName := strings.TrimSpace(ifaceName)
	out, err := runHiddenNetshCmd(cmdCtx, "interface", "ipv4", "set", "dnsservers", "name="+cleanName, "static", validServers[0], "primary")
	if err != nil {
		if isElevationRequiredError(out, err) {
			return fmt.Errorf("%w: %s", errElevationRequired, strings.TrimSpace(out))
		}
		return fmt.Errorf("还原网卡 %s 主 DNS 失败: %v (%s)", cleanName, err, strings.TrimSpace(out))
	}
	for i := 1; i < len(validServers); i++ {
		idxArg := fmt.Sprintf("index=%d", i+1)
		out2, err2 := runHiddenNetshCmd(cmdCtx, "interface", "ipv4", "add", "dnsservers", "name="+cleanName, validServers[i], idxArg)
		if err2 != nil {
			if isElevationRequiredError(out2, err2) {
				return fmt.Errorf("%w: %s", errElevationRequired, strings.TrimSpace(out2))
			}
			return fmt.Errorf("还原网卡 %s 备用 DNS 失败: %v (%s)", cleanName, err2, strings.TrimSpace(out2))
		}
	}
	return nil
}

func (windowsDualNICDNSFixOps) FlushDNS(ctx context.Context) FlushDNSResult {
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return FlushDNS(cmdCtx)
}

// isCairnPrimaryNIC returns true ONLY when the interface has a valid default gateway pointing
// to routerIP (or a valid non-empty gateway within the routerIP subnet). A gateway-less static
// LAN port MUST NEVER qualify as an internet-capable primary NIC for disconnecting Wi-Fi.
func isCairnPrimaryNIC(routerIP string, nic ActiveNICDNSInfo) bool {
	rip := net.ParseIP(strings.TrimSpace(routerIP)).To4()
	if rip == nil {
		return false
	}
	ripStr := rip.String()
	hasValidGW := false
	for _, gw := range nic.Gateways {
		clean := strings.TrimSpace(gw)
		if clean == "" || clean == "0.0.0.0" {
			continue
		}
		hasValidGW = true
		if strings.EqualFold(clean, ripStr) {
			return true
		}
	}
	if !hasValidGW {
		return false
	}
	for _, cidr := range nic.IPv4Addrs {
		_, ipNet, err := net.ParseCIDR(strings.TrimSpace(cidr))
		if err == nil && ipNet != nil && ipNet.Contains(rip) {
			return true
		}
	}
	return false
}

func isWiFiReversibleForAutoDisconnect(nic ActiveNICDNSInfo) bool {
	if validateNetshArg("无线网卡名称", nic.Name) != nil {
		return false
	}
	targetProfile := strings.TrimSpace(nic.WiFiProfile)
	if targetProfile == "" {
		targetProfile = strings.TrimSpace(nic.WiFiSSID)
	}
	return validateNetshArg("Wi-Fi 配置文件", targetProfile) == nil
}

func hasForeignDNS(routerIP string, servers []string) []string {
	rip := strings.TrimSpace(routerIP)
	var foreign []string
	seen := make(map[string]struct{})
	for _, s := range servers {
		clean := strings.TrimSpace(s)
		if clean == "" || strings.EqualFold(clean, rip) {
			continue
		}
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			foreign = append(foreign, clean)
		}
	}
	return foreign
}

func hasForeignGateway(routerIP string, gateways []string) bool {
	rip := strings.TrimSpace(routerIP)
	for _, gw := range gateways {
		clean := strings.TrimSpace(gw)
		if clean != "" && clean != "0.0.0.0" && !strings.EqualFold(clean, rip) {
			return true
		}
	}
	return false
}

// AnalyzeDualNICDNSConflict inspects active physical NICs against the paired Cairn router IP
// and classifies whether there is a dual-NIC secondary Wi-Fi DNS conflict, a primary static DNS
// override, or a single-NIC safety-blocked scenario.
func AnalyzeDualNICDNSConflict(routerIP string, nics []ActiveNICDNSInfo) DualNICDNSStatus {
	now := time.Now().Format(time.RFC3339)
	cleanRouterIP, err := validateIPv4Addr(routerIP)
	if err != nil {
		return DualNICDNSStatus{
			CheckedAt: now,
			Summary:   "尚未配对 AI 路由器，暂不执行双网卡 DNS 冲突检测。",
		}
	}

	var primaryNICs []ActiveNICDNSInfo
	var secondaryNICs []ActiveNICDNSInfo
	foreignDNSSet := make(map[string]struct{})
	addForeign := func(list []string) {
		for _, ip := range list {
			foreignDNSSet[ip] = struct{}{}
		}
	}

	activeCount := 0
	for _, raw := range nics {
		nic := raw
		if len(nic.IPv4Addrs) == 0 && len(nic.Gateways) == 0 && len(nic.DNSServers) == 0 && !nic.IsWiFi {
			continue
		}
		activeCount++
		nic.IsCairnPrimary = isCairnPrimaryNIC(cleanRouterIP, nic)
		addForeign(hasForeignDNS(cleanRouterIP, nic.DNSServers))
		if nic.IsCairnPrimary {
			primaryNICs = append(primaryNICs, nic)
		} else {
			secondaryNICs = append(secondaryNICs, nic)
		}
	}

	foreignDNS := make([]string, 0, len(foreignDNSSet))
	for ip := range foreignDNSSet {
		foreignDNS = append(foreignDNS, ip)
	}
	sort.Strings(foreignDNS)

	st := DualNICDNSStatus{
		CheckedAt:         now,
		RouterIP:          cleanRouterIP,
		PrimaryNICs:       primaryNICs,
		ForeignDNSServers: foreignDNS,
	}

	// CRITICAL SAFETY INVARIANT:
	// If there is NO active primary NIC connected to the Cairn router, NEVER disconnect any NIC.
	if len(primaryNICs) == 0 {
		if len(foreignDNS) > 0 || len(secondaryNICs) > 0 {
			st.HasConflict = true
			st.ConflictType = "single_nic_foreign"
			st.CanAutoFix = false
			st.SafetyBlocked = true
			st.SafetyReason = fmt.Sprintf("当前电脑未检测到已连接 AI 路由器（%s）的主网卡，为防止误断唯一上网通道，已禁止自动断开任何网卡。请先用网线或 Wi-Fi 连接到 AI 路由器后再试。", cleanRouterIP)
			st.Summary = st.SafetyReason
		} else {
			st.Summary = "未检测到活跃网卡 DNS 冲突。"
		}
		return st
	}

	// Case A: Primary Cairn NIC has manually configured static foreign DNS.
	var staticPrimary []ActiveNICDNSInfo
	for _, p := range primaryNICs {
		if p.DNSIsStatic {
			fDNS := hasForeignDNS(cleanRouterIP, p.DNSServers)
			if len(fDNS) > 0 || !containsString(p.DNSServers, cleanRouterIP) {
				staticPrimary = append(staticPrimary, p)
			}
		}
	}

	// Case B: Secondary Wi-Fi NIC introduces foreign-subnet DNS (only safe when >= 2 active NICs and >= 1 primary Cairn NIC).
	var conflictWiFi []ActiveNICDNSInfo
	var nonReversibleWiFi []ActiveNICDNSInfo
	var conflictWired []ActiveNICDNSInfo
	if activeCount >= 2 {
		for _, s := range secondaryNICs {
			fDNS := hasForeignDNS(cleanRouterIP, s.DNSServers)
			if len(fDNS) == 0 && !hasForeignGateway(cleanRouterIP, s.Gateways) {
				continue
			}
			if s.IsWiFi {
				if isWiFiReversibleForAutoDisconnect(s) {
					conflictWiFi = append(conflictWiFi, s)
				} else {
					nonReversibleWiFi = append(nonReversibleWiFi, s)
				}
			} else if len(fDNS) > 0 {
				conflictWired = append(conflictWired, s)
			}
		}
	}

	st.StaticDNSPrimaryNICs = staticPrimary
	st.ConflictWiFiNICs = conflictWiFi

	hasStatic := len(staticPrimary) > 0
	hasWiFi := len(conflictWiFi) > 0
	hasNonRevWiFi := len(nonReversibleWiFi) > 0
	hasWired := len(conflictWired) > 0

	if !hasStatic && !hasWiFi && !hasNonRevWiFi && !hasWired {
		st.HasConflict = false
		st.Summary = fmt.Sprintf("本机 DNS 仅指向 AI 路由器（%s），未检测到双网卡或异网段 DNS 冲突。", cleanRouterIP)
		return st
	}

	st.HasConflict = true
	var summaryParts []string
	var planParts []string

	if hasWiFi {
		wifiDesc := make([]string, 0, len(conflictWiFi))
		for _, w := range conflictWiFi {
			lbl := w.Name
			if strings.TrimSpace(w.WiFiSSID) != "" {
				lbl = fmt.Sprintf("%s（%s）", w.Name, w.WiFiSSID)
			}
			wifiDesc = append(wifiDesc, lbl)
		}
		summaryParts = append(summaryParts, fmt.Sprintf("检测到副 Wi-Fi 网卡 %s 引入异网段 DNS（%s），可能导致部分海外网站解析异常", strings.Join(wifiDesc, "、"), strings.Join(foreignDNS, ", ")))
		planParts = append(planParts, fmt.Sprintf("安全断开冲突副 Wi-Fi %s（保留密码与配置，随时可一键还原）", strings.Join(wifiDesc, "、")))
	}
	if hasNonRevWiFi {
		wifiDesc := make([]string, 0, len(nonReversibleWiFi))
		for _, w := range nonReversibleWiFi {
			lbl := w.Name
			if strings.TrimSpace(w.WiFiSSID) != "" {
				lbl = fmt.Sprintf("%s（%s）", w.Name, w.WiFiSSID)
			}
			wifiDesc = append(wifiDesc, lbl)
		}
		summaryParts = append(summaryParts, fmt.Sprintf("检测到副 Wi-Fi %s 引入异网段 DNS（名称含特殊字符，为保证可还原请手动断开）", strings.Join(wifiDesc, "、")))
	}
	if hasStatic {
		nicNames := make([]string, 0, len(staticPrimary))
		for _, p := range staticPrimary {
			nicNames = append(nicNames, p.Name)
		}
		summaryParts = append(summaryParts, fmt.Sprintf("主网卡 %s 手动配置了非路由器静态 DNS（%s）", strings.Join(nicNames, "、"), strings.Join(foreignDNS, ", ")))
		planParts = append(planParts, fmt.Sprintf("将主网卡 %s 的 IPv4 DNS 恢复为自动获取（DHCP）", strings.Join(nicNames, "、")))
	}
	if hasWired {
		wiredNames := make([]string, 0, len(conflictWired))
		for _, w := range conflictWired {
			wiredNames = append(wiredNames, w.Name)
		}
		summaryParts = append(summaryParts, fmt.Sprintf("检测到副有线网卡 %s 存在异网段 DNS", strings.Join(wiredNames, "、")))
	}

	switch {
	case hasWiFi && hasStatic:
		st.ConflictType = "both"
		st.CanAutoFix = true
	case hasWiFi:
		st.ConflictType = "secondary_wifi_dns"
		st.CanAutoFix = true
	case hasStatic:
		st.ConflictType = "primary_static_dns"
		st.CanAutoFix = true
	default:
		st.ConflictType = "secondary_wired_dns"
		st.CanAutoFix = false
	}

	st.Summary = strings.Join(summaryParts, "；")
	if len(planParts) > 0 {
		st.ActionPlan = "将执行：" + strings.Join(planParts, "，并") + "，最后刷新本机 DNS 缓存（ipconfig /flushdns）。"
	}
	return st
}

func GetDNSConflictSnapshotPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if strings.TrimSpace(base) == "" {
		if home, err := os.UserHomeDir(); err == nil {
			base = filepath.Join(home, "AppData", "Local")
		}
	}
	return filepath.Join(base, "Cairn", "dns_conflict_snapshot.json")
}

func formatDNSConflictSnapshotSummary(s *DNSConflictSnapshot) string {
	if s == nil {
		return ""
	}
	var parts []string
	if len(s.WiFiBackups) > 0 {
		labels := make([]string, 0, len(s.WiFiBackups))
		for _, w := range s.WiFiBackups {
			if w.SSID != "" {
				labels = append(labels, fmt.Sprintf("%s(%s)", w.InterfaceName, w.SSID))
			} else {
				labels = append(labels, w.InterfaceName)
			}
		}
		parts = append(parts, "已断开副 Wi-Fi: "+strings.Join(labels, ", "))
	}
	if len(s.StaticDNSBackups) > 0 {
		labels := make([]string, 0, len(s.StaticDNSBackups))
		for _, d := range s.StaticDNSBackups {
			labels = append(labels, fmt.Sprintf("%s(%s)", d.AdapterName, strings.Join(d.StaticDNS, "/")))
		}
		parts = append(parts, "原静态 DNS: "+strings.Join(labels, ", "))
	}
	return strings.Join(parts, "；")
}

func readDNSConflictSnapshotAt(path string) (*DNSConflictSnapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s DNSConflictSnapshot
	if err := json.Unmarshal(stripUTF8BOM(data), &s); err != nil {
		return nil, err
	}
	if len(s.StaticDNSBackups) == 0 && len(s.WiFiBackups) == 0 {
		return nil, os.ErrNotExist
	}
	return &s, nil
}

func saveDNSConflictSnapshotAtomic(path string, s DNSConflictSnapshot) error {
	if s.Version <= 0 {
		s.Version = 1
	}
	if strings.TrimSpace(s.SavedAt) == "" {
		s.SavedAt = time.Now().Format(time.RFC3339)
	}
	s.Summary = formatDNSConflictSnapshotSummary(&s)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmpPath := fmt.Sprintf("%s.tmp.%d.%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmpPath, raw, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return os.WriteFile(path, raw, 0600)
	}
	return nil
}

// DualNICDNSFixManager coordinates safe, reversible one-click fixing of Windows dual-NIC / foreign DNS conflicts.
type DualNICDNSFixManager struct {
	mu           sync.Mutex
	snapshotPath string
	snapshot     *DNSConflictSnapshot
	ops          DualNICDNSFixOps
	hasCustomOps bool
	onChanged    func()
}

func NewDualNICDNSFixManager(snapshotPath string, onChanged func()) *DualNICDNSFixManager {
	if strings.TrimSpace(snapshotPath) == "" {
		snapshotPath = GetDNSConflictSnapshotPath()
	}
	m := &DualNICDNSFixManager{
		snapshotPath: snapshotPath,
		ops:          windowsDualNICDNSFixOps{},
		onChanged:    onChanged,
	}
	if snap, err := readDNSConflictSnapshotAt(snapshotPath); err == nil && snap != nil {
		m.snapshot = snap
	}
	return m
}

func (m *DualNICDNSFixManager) SetOpsForTest(ops DualNICDNSFixOps) {
	m.mu.Lock()
	m.ops = ops
	m.hasCustomOps = ops != nil
	m.mu.Unlock()
}

func (m *DualNICDNSFixManager) HasCustomOps() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasCustomOps
}

func (m *DualNICDNSFixManager) loadSnapshotLocked() *DNSConflictSnapshot {
	if m.snapshot != nil && (len(m.snapshot.WiFiBackups) > 0 || len(m.snapshot.StaticDNSBackups) > 0) {
		return m.snapshot
	}
	if snap, err := readDNSConflictSnapshotAt(m.snapshotPath); err == nil && snap != nil {
		m.snapshot = snap
		return snap
	}
	return nil
}

func (m *DualNICDNSFixManager) HasSnapshot() (bool, string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	snap := m.loadSnapshotLocked()
	if snap == nil {
		return false, "", ""
	}
	return true, snap.SavedAt, formatDNSConflictSnapshotSummary(snap)
}

func (m *DualNICDNSFixManager) Inspect(ctx context.Context, routerIP string) DualNICDNSStatus {
	m.mu.Lock()
	ops := m.ops
	snap := m.loadSnapshotLocked()
	m.mu.Unlock()

	nics, _ := ops.ListActiveNICs(ctx)
	st := AnalyzeDualNICDNSConflict(routerIP, nics)
	if snap != nil {
		st.HasSnapshot = true
		st.SnapshotSavedAt = snap.SavedAt
		st.SnapshotSummary = formatDNSConflictSnapshotSummary(snap)
	}
	return st
}

// Fix safely resolves dual-NIC Wi-Fi DNS conflicts and/or primary NIC static DNS overrides
// after persisting a reversible snapshot in memory and on disk.
func (m *DualNICDNSFixManager) Fix(ctx context.Context, routerIP string) (DualNICDNSFixResult, error) {
	m.mu.Lock()
	ops := m.ops
	snapPath := m.snapshotPath
	onChanged := m.onChanged

	nics, err := ops.ListActiveNICs(ctx)
	if err != nil {
		m.mu.Unlock()
		return DualNICDNSFixResult{
			OK:      false,
			Action:  "fix_dns_conflict",
			Message: fmt.Sprintf("读取本机网卡 DNS 状态失败: %v", err),
		}, err
	}

	st := AnalyzeDualNICDNSConflict(routerIP, nics)
	existingSnap := m.loadSnapshotLocked()
	if existingSnap != nil {
		st.HasSnapshot = true
		st.SnapshotSavedAt = existingSnap.SavedAt
		st.SnapshotSummary = formatDNSConflictSnapshotSummary(existingSnap)
	}

	// Hard safety gate: NEVER disconnect the only active NIC or act when no Cairn primary NIC is present.
	if st.SafetyBlocked {
		m.mu.Unlock()
		return DualNICDNSFixResult{
			OK:              false,
			Action:          "fix_dns_conflict",
			Message:         st.SafetyReason,
			SafetyBlocked:   true,
			HasSnapshot:     st.HasSnapshot,
			SnapshotSavedAt: st.SnapshotSavedAt,
			SnapshotSummary: st.SnapshotSummary,
			Status:          &st,
		}, errors.New(st.SafetyReason)
	}

	if !st.HasConflict {
		_ = ops.FlushDNS(ctx)
		m.mu.Unlock()
		return DualNICDNSFixResult{
			OK:              true,
			Action:          "fix_dns_conflict",
			Message:         "未检测到双网卡或异网段静态 DNS 冲突，已刷新本机 DNS 缓存。",
			AppliedItems:    []string{"ipconfig /flushdns"},
			HasSnapshot:     st.HasSnapshot,
			SnapshotSavedAt: st.SnapshotSavedAt,
			SnapshotSummary: st.SnapshotSummary,
			Status:          &st,
		}, nil
	}

	if !st.CanAutoFix {
		m.mu.Unlock()
		msg := st.Summary + "（为避免误影响有线内网连接，请手动核查副有线网卡 DNS 设置）"
		return DualNICDNSFixResult{
			OK:              false,
			Action:          "fix_dns_conflict",
			Message:         msg,
			HasSnapshot:     st.HasSnapshot,
			SnapshotSavedAt: st.SnapshotSavedAt,
			SnapshotSummary: st.SnapshotSummary,
			Status:          &st,
		}, errors.New(msg)
	}

	// Build pre-fix snapshot (preserving any earlier un-restored original entries).
	nextSnap := DNSConflictSnapshot{
		Version:  1,
		SavedAt:  time.Now().Format(time.RFC3339),
		RouterIP: st.RouterIP,
	}
	if existingSnap != nil {
		nextSnap.StaticDNSBackups = append([]DNSAdapterBackup(nil), existingSnap.StaticDNSBackups...)
		nextSnap.WiFiBackups = append([]DisconnectedWiFiBackup(nil), existingSnap.WiFiBackups...)
	}

	hasWiFiBackup := func(iface string) bool {
		for _, b := range nextSnap.WiFiBackups {
			if strings.EqualFold(b.InterfaceName, iface) {
				return true
			}
		}
		return false
	}
	hasStaticBackup := func(iface string) bool {
		for _, b := range nextSnap.StaticDNSBackups {
			if strings.EqualFold(b.AdapterName, iface) {
				return true
			}
		}
		return false
	}

	// Record planned Wi-Fi disconnects and static DNS resets before mutating OS state.
	plannedWiFi := make([]DisconnectedWiFiBackup, 0, len(st.ConflictWiFiNICs))
	if len(st.PrimaryNICs) >= 1 && len(nics) >= 2 {
		for _, w := range st.ConflictWiFiNICs {
			if w.IsCairnPrimary {
				continue // defensive double-check: never disconnect a Cairn primary NIC
			}
			b := DisconnectedWiFiBackup{
				InterfaceName: w.Name,
				SSID:          w.WiFiSSID,
				Profile:       w.WiFiProfile,
			}
			plannedWiFi = append(plannedWiFi, b)
			if !hasWiFiBackup(w.Name) {
				nextSnap.WiFiBackups = append(nextSnap.WiFiBackups, b)
			}
		}
	}

	plannedStatic := make([]DNSAdapterBackup, 0, len(st.StaticDNSPrimaryNICs))
	for _, p := range st.StaticDNSPrimaryNICs {
		b := DNSAdapterBackup{
			AdapterName: p.Name,
			StaticDNS:   append([]string(nil), p.DNSServers...),
		}
		plannedStatic = append(plannedStatic, b)
		if !hasStaticBackup(p.Name) {
			nextSnap.StaticDNSBackups = append(nextSnap.StaticDNSBackups, b)
		}
	}

	nextSnap.Summary = formatDNSConflictSnapshotSummary(&nextSnap)
	if err := saveDNSConflictSnapshotAtomic(snapPath, nextSnap); err != nil {
		m.mu.Unlock()
		return DualNICDNSFixResult{
			OK:      false,
			Action:  "fix_dns_conflict",
			Message: fmt.Sprintf("保存修复前快照失败，已中止操作以确保可逆: %v", err),
		}, err
	}
	cp := nextSnap
	m.snapshot = &cp

	var applied []string
	var appliedWiFi []DisconnectedWiFiBackup
	var appliedStatic []DNSAdapterBackup
	var warnings []string
	var needsAdmin bool
	var firstErr error

	// Case B: Safely disconnect conflicting secondary Wi-Fi (profile & password preserved).
	for _, w := range plannedWiFi {
		if err := ops.DisconnectWiFi(ctx, w.InterfaceName); err != nil {
			if isElevationRequiredError("", err) {
				needsAdmin = true
			}
			warnings = append(warnings, err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		appliedWiFi = append(appliedWiFi, w)
		lbl := w.InterfaceName
		if w.SSID != "" {
			lbl = fmt.Sprintf("%s（%s）", w.InterfaceName, w.SSID)
		}
		applied = append(applied, "已断开副 Wi-Fi: "+lbl)
	}

	// Case A: Reset primary NIC static DNS to DHCP.
	for _, p := range plannedStatic {
		if err := ops.ResetNICDNSToDHCP(ctx, p.AdapterName); err != nil {
			if isElevationRequiredError("", err) {
				needsAdmin = true
			}
			warnings = append(warnings, err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		appliedStatic = append(appliedStatic, p)
		applied = append(applied, "已恢复自动获取 DNS: "+p.AdapterName)
	}

	if len(applied) == 0 && firstErr != nil {
		// Nothing was actually mutated: restore prior snapshot verbatim (or remove if none existed).
		if existingSnap != nil {
			prevCopy := *existingSnap
			m.snapshot = &prevCopy
			_ = saveDNSConflictSnapshotAtomic(snapPath, prevCopy)
		} else {
			m.snapshot = nil
			_ = os.Remove(snapPath)
		}
		m.mu.Unlock()
		res := DualNICDNSFixResult{
			OK:              false,
			Action:          "fix_dns_conflict",
			NeedsAdmin:      needsAdmin,
			Warnings:        warnings,
			HasSnapshot:     existingSnap != nil,
			Status:          &st,
		}
		if existingSnap != nil {
			res.SnapshotSavedAt = existingSnap.SavedAt
			res.SnapshotSummary = formatDNSConflictSnapshotSummary(existingSnap)
		}
		if needsAdmin {
			res.AdminHint = adminElevationHintText
			res.Message = adminElevationHintText
		} else {
			res.Message = firstErr.Error()
		}
		return res, firstErr
	}

	// If partial failure occurred, reconcile snapshot so it ONLY records prior snapshot entries
	// plus mutations that actually succeeded (preventing Restore from failing on untouched items).
	finalSnap := nextSnap
	if firstErr != nil {
		reconciled := DNSConflictSnapshot{
			Version:  1,
			SavedAt:  nextSnap.SavedAt,
			RouterIP: st.RouterIP,
		}
		if existingSnap != nil {
			reconciled.StaticDNSBackups = append([]DNSAdapterBackup(nil), existingSnap.StaticDNSBackups...)
			reconciled.WiFiBackups = append([]DisconnectedWiFiBackup(nil), existingSnap.WiFiBackups...)
		}
		for _, w := range appliedWiFi {
			exists := false
			for _, b := range reconciled.WiFiBackups {
				if strings.EqualFold(b.InterfaceName, w.InterfaceName) {
					exists = true
					break
				}
			}
			if !exists {
				reconciled.WiFiBackups = append(reconciled.WiFiBackups, w)
			}
		}
		for _, d := range appliedStatic {
			exists := false
			for _, b := range reconciled.StaticDNSBackups {
				if strings.EqualFold(b.AdapterName, d.AdapterName) {
					exists = true
					break
				}
			}
			if !exists {
				reconciled.StaticDNSBackups = append(reconciled.StaticDNSBackups, d)
			}
		}
		reconciled.Summary = formatDNSConflictSnapshotSummary(&reconciled)
		_ = saveDNSConflictSnapshotAtomic(snapPath, reconciled)
		rcp := reconciled
		m.snapshot = &rcp
		finalSnap = reconciled
	}

	_ = ops.FlushDNS(ctx)
	applied = append(applied, "已刷新本机 DNS 缓存 (ipconfig /flushdns)")

	// Re-inspect post-fix state.
	postNICs, _ := ops.ListActiveNICs(ctx)
	postSt := AnalyzeDualNICDNSConflict(routerIP, postNICs)
	postSt.HasSnapshot = true
	postSt.SnapshotSavedAt = finalSnap.SavedAt
	postSt.SnapshotSummary = finalSnap.Summary
	m.mu.Unlock()

	if onChanged != nil {
		onChanged()
	}

	res := DualNICDNSFixResult{
		OK:              firstErr == nil,
		Action:          "fix_dns_conflict",
		AppliedItems:    applied,
		NeedsAdmin:      needsAdmin,
		Warnings:        warnings,
		HasSnapshot:     true,
		SnapshotSavedAt: finalSnap.SavedAt,
		SnapshotSummary: finalSnap.Summary,
		Status:          &postSt,
	}
	if firstErr == nil {
		res.Message = "已修复本机 DNS 冲突并刷新 DNS 缓存，可随时点击「还原」恢复原状。"
	} else if needsAdmin {
		res.AdminHint = adminElevationHintText
		res.Message = "已完成部分修复并刷新 DNS 缓存，但恢复静态 DNS 需要管理员权限：" + adminElevationHintText
	} else {
		res.Message = fmt.Sprintf("已完成部分修复并刷新 DNS 缓存，部分项失败: %v", firstErr)
	}
	return res, firstErr
}

// Restore reverts the NIC static DNS and/or reconnects the previously disconnected Wi-Fi interface.
func (m *DualNICDNSFixManager) Restore(ctx context.Context) (DualNICDNSFixResult, error) {
	m.mu.Lock()
	ops := m.ops
	snapPath := m.snapshotPath
	onChanged := m.onChanged

	snap := m.loadSnapshotLocked()
	if snap == nil {
		m.mu.Unlock()
		err := errors.New("未找到可还原的 DNS/网卡修复快照")
		return DualNICDNSFixResult{
			OK:      false,
			Action:  "restore_dns_conflict",
			Message: err.Error(),
		}, err
	}

	var applied []string
	var warnings []string
	var needsAdmin bool
	var firstErr error

	for _, d := range snap.StaticDNSBackups {
		if err := ops.SetNICStaticDNS(ctx, d.AdapterName, d.StaticDNS); err != nil {
			if isElevationRequiredError("", err) {
				needsAdmin = true
			}
			warnings = append(warnings, err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		applied = append(applied, fmt.Sprintf("已还原静态 DNS: %s (%s)", d.AdapterName, strings.Join(d.StaticDNS, ", ")))
	}

	for _, w := range snap.WiFiBackups {
		if err := ops.ConnectWiFi(ctx, w.InterfaceName, w.Profile, w.SSID); err != nil {
			if isElevationRequiredError("", err) {
				needsAdmin = true
			}
			warnings = append(warnings, err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		lbl := w.InterfaceName
		if w.SSID != "" {
			lbl = fmt.Sprintf("%s（%s）", w.InterfaceName, w.SSID)
		}
		applied = append(applied, "已重连副 Wi-Fi: "+lbl)
	}

	_ = ops.FlushDNS(ctx)
	applied = append(applied, "已刷新本机 DNS 缓存 (ipconfig /flushdns)")

	if firstErr == nil {
		m.snapshot = nil
		_ = os.Remove(snapPath)
	}
	hasSnapAfter := m.snapshot != nil
	savedAtAfter := ""
	summaryAfter := ""
	if m.snapshot != nil {
		savedAtAfter = m.snapshot.SavedAt
		summaryAfter = formatDNSConflictSnapshotSummary(m.snapshot)
	}
	m.mu.Unlock()

	if onChanged != nil {
		onChanged()
	}

	res := DualNICDNSFixResult{
		OK:              firstErr == nil,
		Action:          "restore_dns_conflict",
		AppliedItems:    applied,
		NeedsAdmin:      needsAdmin,
		Warnings:        warnings,
		HasSnapshot:     hasSnapAfter,
		SnapshotSavedAt: savedAtAfter,
		SnapshotSummary: summaryAfter,
	}
	if firstErr == nil {
		res.Message = "已一键还原修复前的网卡 DNS / Wi-Fi 连接状态并刷新 DNS 缓存。"
	} else if needsAdmin {
		res.AdminHint = adminElevationHintText
		res.Message = "还原静态 DNS 需要管理员权限：" + adminElevationHintText
	} else {
		res.Message = fmt.Sprintf("还原过程中出现错误: %v", firstErr)
	}
	return res, firstErr
}

// --- WebPanel HTTP Handlers ---

func (wp *WebPanelServer) handleFixDNSConflictStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	st := wp.app.GetDualNICDNSStatus(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": st,
	})
}

func (wp *WebPanelServer) handleFixDNSConflict(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, err := wp.app.FixDualNICDNSConflict(ctx)
	if err != nil {
		statusCode := http.StatusBadRequest
		if res.NeedsAdmin {
			statusCode = http.StatusForbidden
		}
		writeJSON(w, statusCode, map[string]any{
			"ok":             false,
			"error":          res.Message,
			"message":        res.Message,
			"needs_admin":    res.NeedsAdmin,
			"admin_hint":     res.AdminHint,
			"safety_blocked": res.SafetyBlocked,
			"result":         res,
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (wp *WebPanelServer) handleFixDNSConflictRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if !wp.requireOnboardSameOrigin(w, r, true) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	res, err := wp.app.RestoreDualNICDNSSnapshot(ctx)
	if err != nil {
		statusCode := http.StatusBadRequest
		if res.NeedsAdmin {
			statusCode = http.StatusForbidden
		}
		writeJSON(w, statusCode, map[string]any{
			"ok":          false,
			"error":       res.Message,
			"message":     res.Message,
			"needs_admin": res.NeedsAdmin,
			"admin_hint":  res.AdminHint,
			"result":      res,
		})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
