package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	onboardNICBackupFilename = "onboard_nic_backup.json"
	defaultStaticSubnetMask  = "255.255.255.0"
)

var (
	onboardNICBackupMu         sync.Mutex
	defaultOfflineProbeTargets = []string{
		"192.168.123.1",
		"192.168.10.1",
		"192.168.1.1",
		"192.168.0.1",
		"192.168.101.1",
		"192.168.103.1",
	}
)

// OnboardNICIPv4Config snapshots an Ethernet adapter's IPv4 configuration before static-IP switching.
type OnboardNICIPv4Config struct {
	AdapterName string   `json:"adapter_name"`
	DHCPEnabled bool     `json:"dhcp_enabled"`
	IPv4        string   `json:"ipv4,omitempty"`
	SubnetMask  string   `json:"subnet_mask,omitempty"`
	Gateway     string   `json:"gateway,omitempty"`
	DNSServers  []string `json:"dns_servers,omitempty"`
	CapturedAt  string   `json:"captured_at"`
}

// OnboardNICBackupStore persists original Ethernet IPv4 configs atomically (0600) so DHCP restore is always safe.
type OnboardNICBackupStore struct {
	Version  int                             `json:"version"`
	Adapters map[string]OnboardNICIPv4Config `json:"adapters"`
}

// OnboardOfflineRouterHit represents one reachable router admin endpoint found during offline probe.
type OnboardOfflineRouterHit struct {
	GatewayIP       string `json:"gateway_ip"`
	Stage           string `json:"stage"` // "cudy_stock" | "openwrt_clean" | "istoreos_easepi" | "cairnos_ready" | "unknown_http"
	DeviceModel     string `json:"device_model,omitempty"`
	CairnVersion    string `json:"cairn_version,omitempty"`
	NeedsOnboarding *bool  `json:"needs_onboarding,omitempty"`
	AdminURL        string `json:"admin_url"`
	Label           string `json:"label"`
}

// OnboardOfflineProbeResult is returned by GET /api/onboard/offline/probe.
type OnboardOfflineProbeResult struct {
	OK                       bool                      `json:"ok"`
	Platform                 string                    `json:"platform"`
	StaticIPSupported        bool                      `json:"static_ip_supported"`
	CheckedAt                string                    `json:"checked_at"`
	DiagnosisCode            string                    `json:"diagnosis_code"` // "no_ethernet_link" | "stock_router_found" | "cairnos_online_handoff" | "cairnos_offline" | "ethernet_no_router"
	Headline                 string                    `json:"headline"`
	Detail                   string                    `json:"detail"`
	NextAction               string                    `json:"next_action"`
	PublicInternetOK         bool                      `json:"public_internet_ok"`
	CairnRouterFound         bool                      `json:"cairn_router_found"`
	StockRouterFound         bool                      `json:"stock_router_found"`
	ReadyForWorkBuddyHandoff bool                      `json:"ready_for_workbuddy_handoff"`
	Adapters                 []OnboardNICInfo          `json:"adapters"`
	EthernetAdapters         []OnboardNICInfo          `json:"ethernet_adapters"`
	ReachableRouters         []OnboardOfflineRouterHit `json:"reachable_routers"`
	HasNICBackup             bool                      `json:"has_nic_backup"`
	BackedUpAdapters         []string                  `json:"backed_up_adapters,omitempty"`
	BackupSummary            string                    `json:"backup_summary,omitempty"`
}

// OnboardStaticIPRequest is accepted by POST /api/onboard/offline/static-ip.
type OnboardStaticIPRequest struct {
	AdapterName string `json:"adapter_name"`
	Preset      string `json:"preset,omitempty"` // "uboot_1_2" | "cudy_10_2" | "custom"
	IPv4        string `json:"ipv4,omitempty"`
	SubnetMask  string `json:"subnet_mask,omitempty"`
	Gateway     string `json:"gateway,omitempty"`
}

// OnboardRestoreDHCPRequest is accepted by POST /api/onboard/offline/restore-dhcp.
type OnboardRestoreDHCPRequest struct {
	AdapterName string `json:"adapter_name"`
}

// OnboardNICActionResult is returned by static-IP set and DHCP restore actions.
type OnboardNICActionResult struct {
	OK                 bool     `json:"ok"`
	Action             string   `json:"action"` // "set_static_ip" | "restore_dhcp"
	Platform           string   `json:"platform"`
	Supported          bool     `json:"supported"`
	AdapterName        string   `json:"adapter_name,omitempty"`
	AppliedIPv4        string   `json:"applied_ipv4,omitempty"`
	AppliedSubnetMask  string   `json:"applied_subnet_mask,omitempty"`
	AppliedGateway     string   `json:"applied_gateway,omitempty"`
	BackupSaved        bool     `json:"backup_saved,omitempty"`
	BackupPath         string   `json:"backup_path,omitempty"`
	NeedsAdminHint     bool     `json:"needs_admin_hint,omitempty"`
	Message            string   `json:"message,omitempty"`
	Error              string   `json:"error,omitempty"`
	BackedUpAdapters   []string `json:"backed_up_adapters,omitempty"`
}

// onboardOfflineNetOps abstracts OS-level Ethernet IPv4 config operations for hermetic unit testing.
type onboardOfflineNetOps interface {
	Supported() bool
	ReadEthernetIPv4Config(ctx context.Context, adapterName string) (OnboardNICIPv4Config, error)
	ApplyEthernetStaticIP(ctx context.Context, adapterName, ipv4, mask, gateway string) error
	RestoreEthernetDHCP(ctx context.Context, adapterName string) error
}

type onboardOfflineDeps struct {
	onboard     *onboardToolDeps
	netOps      onboardOfflineNetOps
	backupPath  func() string
	probeQuick  func(ctx context.Context) bool
	platformStr string
}

func defaultOnboardOfflineDeps() *onboardOfflineDeps {
	return &onboardOfflineDeps{
		onboard:     defaultOnboardToolDeps(),
		netOps:      defaultPlatformOfflineNetOps(),
		backupPath:  GetOnboardNICBackupPath,
		probeQuick:  probeQuickInternetCrossPlatform,
		platformStr: runtime.GOOS,
	}
}

func GetOnboardNICBackupPath() string {
	baseDir := filepath.Dir(GetPairingCachePath())
	return filepath.Join(baseDir, onboardNICBackupFilename)
}

func probeQuickInternetCrossPlatform(ctx context.Context) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	dialer := &net.Dialer{Timeout: 1200 * time.Millisecond}
	for _, addr := range []string{"223.5.5.5:53", "119.29.29.29:53"} {
		dctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		conn, err := dialer.DialContext(dctx, "tcp", addr)
		cancel()
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}

// validateEthernetAdapterName rejects control characters and shell metacharacters.
func validateEthernetAdapterName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("请先选择要操作的有线以太网网卡")
	}
	if len(name) > 128 {
		return "", errors.New("网卡名称过长，已拒绝操作")
	}
	if strings.ContainsAny(name, "\r\n\t\x00\"';&|`$<>\\") {
		return "", errors.New("安全限制：网卡名称包含非法字符，已拒绝操作")
	}
	for _, r := range name {
		if r < 0x20 {
			return "", errors.New("安全限制：网卡名称包含非法控制字符，已拒绝操作")
		}
	}
	return name, nil
}

// validateIPv4SubnetMask ensures mask is a contiguous dotted-quad IPv4 mask between /8 and /30.
func validateIPv4SubnetMask(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return defaultStaticSubnetMask, nil
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return "", fmt.Errorf("子网掩码 %q 不是合法 IPv4 掩码", s)
	}
	v4 := ip.To4()
	if v4 == nil {
		return "", fmt.Errorf("子网掩码 %q 必须为 IPv4 格式", s)
	}
	m := net.IPv4Mask(v4[0], v4[1], v4[2], v4[3])
	ones, bits := m.Size()
	if bits != 32 || ones < 8 || ones > 30 {
		return "", fmt.Errorf("子网掩码 %q 不合法（需为连续掩码，如 255.255.255.0）", s)
	}
	return v4.String(), nil
}

// resolveStaticIPParams normalizes presets ("uboot_1_2", "cudy_10_2") or custom RFC1918 IPv4 parameters.
func resolveStaticIPParams(req OnboardStaticIPRequest) (ipv4, mask, gateway string, err error) {
	preset := strings.ToLower(strings.TrimSpace(req.Preset))
	rawIP := strings.TrimSpace(req.IPv4)
	rawMask := strings.TrimSpace(req.SubnetMask)
	rawGW := strings.TrimSpace(req.Gateway)

	switch preset {
	case "uboot_1_2":
		rawIP = "192.168.1.2"
		rawMask = defaultStaticSubnetMask
		if rawGW == "" {
			rawGW = "192.168.1.1"
		}
	case "cudy_10_2":
		rawIP = "192.168.10.2"
		rawMask = defaultStaticSubnetMask
		if rawGW == "" {
			rawGW = "192.168.10.1"
		}
	case "", "custom":
		// use caller-provided fields
	default:
		return "", "", "", fmt.Errorf("不支持的静态 IP 预设档位 %q", req.Preset)
	}

	ipv4, err = validateRFC1918IP(rawIP)
	if err != nil {
		return "", "", "", fmt.Errorf("静态 IP 不合法：%w", err)
	}
	mask, err = validateIPv4SubnetMask(rawMask)
	if err != nil {
		return "", "", "", err
	}
	if rawGW != "" {
		gateway, err = validateRFC1918IP(rawGW)
		if err != nil {
			return "", "", "", fmt.Errorf("默认网关不合法：%w", err)
		}
		if gateway == ipv4 {
			return "", "", "", errors.New("静态 IP 不能与默认网关相同")
		}
	}
	return ipv4, mask, gateway, nil
}

// buildNetshStaticIPArgs builds an argument slice for `netsh` without any shell interpolation.
func buildNetshStaticIPArgs(adapterName, ipv4, mask, gateway string) []string {
	args := []string{
		"interface", "ipv4", "set", "address",
		"name=" + adapterName,
		"source=static",
		"address=" + ipv4,
		"mask=" + mask,
	}
	if strings.TrimSpace(gateway) != "" {
		args = append(args, "gateway="+strings.TrimSpace(gateway))
	}
	return args
}

// buildNetshRestoreDHCPArgs builds safe argument slices for restoring IPv4 & DNS to DHCP.
func buildNetshRestoreDHCPArgs(adapterName string) (addrArgs []string, dnsArgs []string) {
	addrArgs = []string{"interface", "ipv4", "set", "address", "name=" + adapterName, "source=dhcp"}
	dnsArgs = []string{"interface", "ipv4", "set", "dnsservers", "name=" + adapterName, "source=dhcp"}
	return addrArgs, dnsArgs
}

func loadOnboardNICBackupStore(path string) (*OnboardNICBackupStore, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &OnboardNICBackupStore{Version: 1, Adapters: map[string]OnboardNICIPv4Config{}}, nil
		}
		return nil, err
	}
	var store OnboardNICBackupStore
	if err := json.Unmarshal(stripUTF8BOM(raw), &store); err != nil {
		return nil, err
	}
	if store.Version <= 0 {
		store.Version = 1
	}
	if store.Adapters == nil {
		store.Adapters = map[string]OnboardNICIPv4Config{}
	}
	return &store, nil
}

func saveOnboardNICBackupStoreAtomic(path string, store *OnboardNICBackupStore) error {
	if store == nil {
		return errors.New("backup store is nil")
	}
	if store.Version <= 0 {
		store.Version = 1
	}
	if store.Adapters == nil {
		store.Adapters = map[string]OnboardNICIPv4Config{}
	}
	raw, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writeFileAtomicMode(path, raw, 0o600)
}

func summarizeOnboardNICBackup(store *OnboardNICBackupStore) (bool, []string, string) {
	if store == nil || len(store.Adapters) == 0 {
		return false, nil, ""
	}
	names := make([]string, 0, len(store.Adapters))
	for name := range store.Adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		cfg := store.Adapters[n]
		if cfg.DHCPEnabled {
			parts = append(parts, fmt.Sprintf("%s(原自动获取DHCP)", n))
		} else if cfg.IPv4 != "" {
			parts = append(parts, fmt.Sprintf("%s(原 %s)", n, cfg.IPv4))
		} else {
			parts = append(parts, n)
		}
	}
	return true, names, "已备份：" + strings.Join(parts, "、")
}

func isElevationError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "elevation") ||
		strings.Contains(low, "administrator") ||
		strings.Contains(low, "access is denied") ||
		strings.Contains(low, "请求的操作需要提升") ||
		strings.Contains(low, "拒绝访问") ||
		strings.Contains(low, "管理员")
}

func offlineRouterHitLabel(fp OnboardFingerprintResult) string {
	switch fp.Stage {
	case "cairnos_ready":
		if fp.CairnVersion != "" {
			return fmt.Sprintf("成蹊 CairnOS (%s)", fp.CairnVersion)
		}
		return "成蹊 CairnOS 管理台"
	case "cudy_stock":
		return "Cudy 原厂管理台（可刷过渡固件）"
	case "openwrt_clean":
		return "纯净 OpenWrt 后台（可装成蹊系统）"
	case "istoreos_easepi":
		return "iStoreOS / EasePi 后台"
	default:
		return "局域网管理页面"
	}
}

func isFlashStagingSubnetIP(ip string) bool {
	s := strings.TrimSpace(ip)
	return strings.HasPrefix(s, "192.168.10.") ||
		strings.HasPrefix(s, "192.168.1.") ||
		strings.HasPrefix(s, "192.168.100.")
}

// RunOfflineRouterProbe scans physical adapters and probes common stock + CairnOS router gateways concurrently.
func (d *onboardOfflineDeps) RunOfflineRouterProbe(ctx context.Context, paired bool) OnboardOfflineProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	onboard := d.onboard
	if onboard == nil {
		onboard = defaultOnboardToolDeps()
	}

	nics := onboard.collectNICs(ctx)
	ethAdapters := make([]OnboardNICInfo, 0, len(nics))
	publicInternet := false
	hasUpEthernet := false
	wiredFlashStaging := false
	wifiGateways := map[string]bool{}
	ethGateways := map[string]bool{}
	targetSet := map[string]bool{}
	targets := make([]string, 0, len(defaultOfflineProbeTargets)+2)
	addTarget := func(ip string) {
		clean, err := validateRFC1918IP(ip)
		if err != nil || targetSet[clean] {
			return
		}
		targetSet[clean] = true
		targets = append(targets, clean)
	}

	for _, nic := range nics {
		if nic.Status == "up" && nic.InternetOK {
			publicInternet = true
		}
		if nic.Type == "ethernet" {
			ethAdapters = append(ethAdapters, nic)
			if nic.Status == "up" {
				hasUpEthernet = true
				if isFlashStagingSubnetIP(nic.IPv4) || isFlashStagingSubnetIP(nic.Gateway) {
					wiredFlashStaging = true
				}
				if nic.Gateway != "" {
					if cleanGW, err := validateRFC1918IP(nic.Gateway); err == nil {
						ethGateways[cleanGW] = true
					}
				}
			}
		} else if nic.Type == "wifi" && nic.Status == "up" && nic.Gateway != "" {
			if cleanGW, err := validateRFC1918IP(nic.Gateway); err == nil {
				wifiGateways[cleanGW] = true
			}
		}
	}

	for _, t := range defaultOfflineProbeTargets {
		// When unpaired, never blind-scan legacy 192.168.101.1 (prevents cross-talk with an old WLAN router).
		if !paired && t == "192.168.101.1" {
			continue
		}
		addTarget(t)
	}
	for gw := range ethGateways {
		addTarget(gw)
	}
	// Only add Wi-Fi gateways when not in unpaired wired flash-staging mode.
	if paired || !wiredFlashStaging {
		for gw := range wifiGateways {
			if !paired && gw == "192.168.101.1" {
				continue
			}
			addTarget(gw)
		}
	}
	if !publicInternet && d.probeQuick != nil {
		publicInternet = d.probeQuick(ctx)
	}

	// Concurrent direct-LAN fingerprinting (Proxy: nil inside runRouterFingerprint)
	probeCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	var wg sync.WaitGroup
	var mu sync.Mutex
	hits := make([]OnboardOfflineRouterHit, 0, len(targets))

	for _, gw := range targets {
		wg.Add(1)
		go func(ip string) {
			defer wg.Done()
			fp := onboard.runRouterFingerprint(probeCtx, ip, 80)
			if !fp.OK || fp.Stage == "unreachable" || fp.Stage == "error" {
				return
			}
			hit := OnboardOfflineRouterHit{
				GatewayIP:       fp.GatewayIP,
				Stage:           fp.Stage,
				DeviceModel:     fp.DeviceModel,
				CairnVersion:    fp.CairnVersion,
				NeedsOnboarding: fp.NeedsOnboarding,
				AdminURL:        RouterBaseURL(fp.GatewayIP, 80),
				Label:           offlineRouterHitLabel(fp),
			}
			mu.Lock()
			hits = append(hits, hit)
			mu.Unlock()
		}(gw)
	}
	wg.Wait()

	// Sort hits: cairnos_ready first, then stock/openwrt, then unknown_http, tie-break by IP
	stageRank := func(st string) int {
		switch st {
		case "cairnos_ready":
			return 0
		case "cudy_stock", "openwrt_clean", "istoreos_easepi":
			return 1
		default:
			return 2
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		ri, rj := stageRank(hits[i].Stage), stageRank(hits[j].Stage)
		if ri != rj {
			return ri < rj
		}
		return hits[i].GatewayIP < hits[j].GatewayIP
	})

	var cairnHit, stockHit *OnboardOfflineRouterHit
	for i := range hits {
		if hits[i].Stage == "cairnos_ready" && cairnHit == nil {
			cairnHit = &hits[i]
		}
		if (hits[i].Stage == "cudy_stock" || hits[i].Stage == "openwrt_clean" || hits[i].Stage == "istoreos_easepi") && stockHit == nil {
			stockHit = &hits[i]
		}
	}

	// Wired flashing priority isolation: when unpaired with an up Ethernet NIC in a flash-staging
	// subnet and a stock/intermediate router is found, never let a WLAN or legacy 192.168.101.1
	// CairnOS router hijack cairnFound / readyHandoff.
	if !paired && wiredFlashStaging && stockHit != nil {
		cairnHit = nil
		filtered := make([]OnboardOfflineRouterHit, 0, len(hits))
		for _, h := range hits {
			if h.Stage == "cairnos_ready" && (h.GatewayIP == "192.168.101.1" || (wifiGateways[h.GatewayIP] && !ethGateways[h.GatewayIP])) {
				continue
			}
			filtered = append(filtered, h)
		}
		hits = filtered
	}

	stockFound := stockHit != nil
	cairnFound := paired || cairnHit != nil
	readyHandoff := !stockFound && cairnFound && publicInternet

	code := "ethernet_no_router"
	headline := "有线网口已连通，但暂未探测到路由器后台"
	detail := "可能路由器仍在重启（约 1~2 分钟），或处于 U-Boot/原厂固定网段尚未分配 IP。"
	nextAction := "可稍等 30 秒重试探测；若正在救砖/刷机，可在下方将有线网卡临时设为 192.168.1.2/24，完成后一键恢复自动获取。"

	switch {
	case readyHandoff:
		code = "cairnos_online_handoff"
		gwLabel := ""
		if cairnHit != nil {
			gwLabel = "（" + cairnHit.GatewayIP + "）"
		}
		headline = "网络已通 · 成蹊 CairnOS 已就绪" + gwLabel
		detail = "已检测到成蹊 CairnOS 路由器且本机公网访问正常，断网阶段已完成。"
		nextAction = "点击下方「网络已通 · 复制开场白继续」回到 WorkBuddy，AI 会自动读取当前进度继续后续配置。"
	case cairnHit != nil:
		code = "cairnos_offline"
		headline = fmt.Sprintf("检测到成蹊 CairnOS（%s），暂未连通公网", cairnHit.GatewayIP)
		if cairnHit.NeedsOnboarding != nil && *cairnHit.NeedsOnboarding {
			detail = "成蹊系统已启动，尚未完成首次密码初始化或宽带 WAN 口未接通。"
			nextAction = fmt.Sprintf("先打开 %s 设置管理密码并接入宽带网线到 WAN 口，通网后即可交回 WorkBuddy。", cairnHit.AdminURL)
		} else {
			detail = "成蹊系统已在线，但本机暂未检测到公网连通。"
			nextAction = "请确认光猫/上级宽带网线已插入路由器 WAN 口，稍后再次点击「一键探测」。"
		}
	case stockHit != nil:
		code = "stock_router_found"
		headline = fmt.Sprintf("检测到原厂/过渡后台（%s），可升级刷机", stockHit.GatewayIP)
		detail = fmt.Sprintf("识别为 %s，当前可离线直接访问 %s 完成本地固件上传。", stockHit.Label, stockHit.AdminURL)
		nextAction = fmt.Sprintf("打开 %s 上传已下载到本地的固件包；刷机重启后再次点击「一键探测」。", stockHit.AdminURL)
	case !hasUpEthernet:
		code = "no_ethernet_link"
		headline = "未检测到已插好的有线网线"
		if len(ethAdapters) == 0 {
			detail = "当前电脑未识别到物理有线以太网网卡（如轻薄本需插 USB 转网口）。"
		} else {
			detail = fmt.Sprintf("检测到 %d 个有线网口，但均处于未插线/断开状态。", len(ethAdapters))
		}
		nextAction = "请用网线将电脑网口与路由器 LAN 口直连（确认路由器已通电），插紧后重新点击「一键探测」。"
	}

	var hasBackup bool
	var backedUpNames []string
	var backupSummary string
	if d.backupPath != nil {
		if store, err := loadOnboardNICBackupStore(d.backupPath()); err == nil {
			hasBackup, backedUpNames, backupSummary = summarizeOnboardNICBackup(store)
		}
	}

	platform := d.platformStr
	if platform == "" {
		platform = runtime.GOOS
	}
	staticSupported := d.netOps != nil && d.netOps.Supported()

	return OnboardOfflineProbeResult{
		OK:                       true,
		Platform:                 platform,
		StaticIPSupported:        staticSupported,
		CheckedAt:                time.Now().Format(time.RFC3339),
		DiagnosisCode:            code,
		Headline:                 headline,
		Detail:                   detail,
		NextAction:               nextAction,
		PublicInternetOK:         publicInternet,
		CairnRouterFound:         cairnFound,
		StockRouterFound:         stockFound,
		ReadyForWorkBuddyHandoff: readyHandoff,
		Adapters:                 nics,
		EthernetAdapters:         ethAdapters,
		ReachableRouters:         hits,
		HasNICBackup:             hasBackup,
		BackedUpAdapters:         backedUpNames,
		BackupSummary:            backupSummary,
	}
}

func (d *onboardOfflineDeps) findVerifiedPhysicalEthernet(ctx context.Context, requestedName string) (OnboardNICInfo, error) {
	cleanName, err := validateEthernetAdapterName(requestedName)
	if err != nil {
		return OnboardNICInfo{}, err
	}
	onboard := d.onboard
	if onboard == nil {
		onboard = defaultOnboardToolDeps()
	}
	nics := onboard.collectNICs(ctx)
	for _, nic := range nics {
		if strings.EqualFold(strings.TrimSpace(nic.Name), cleanName) {
			if nic.Type != "ethernet" {
				return OnboardNICInfo{}, fmt.Errorf("安全拦截：网卡 %q 类型为 %s，为防止误断 Wi-Fi/热点，仅允许操作有线以太网网卡", nic.Name, nic.Type)
			}
			return nic, nil
		}
	}
	return OnboardNICInfo{}, fmt.Errorf("未找到名为 %q 的物理有线以太网网卡，请先点击「一键探测」刷新网卡列表", cleanName)
}

// SetEthernetStaticIP backs up the adapter's original IPv4 config atomically before switching it to a static RFC1918 IP.
func (d *onboardOfflineDeps) SetEthernetStaticIP(ctx context.Context, req OnboardStaticIPRequest) OnboardNICActionResult {
	platform := d.platformStr
	if platform == "" {
		platform = runtime.GOOS
	}
	if d.netOps == nil || !d.netOps.Supported() {
		return OnboardNICActionResult{
			OK:        false,
			Action:    "set_static_ip",
			Platform:  platform,
			Supported: false,
			Error:     "一键切换静态 IP 仅在 Windows 平台自动执行，当前系统请在系统网络设置中手动配置并切回 DHCP。",
		}
	}

	nic, err := d.findVerifiedPhysicalEthernet(ctx, req.AdapterName)
	if err != nil {
		return OnboardNICActionResult{
			OK:        false,
			Action:    "set_static_ip",
			Platform:  platform,
			Supported: true,
			Error:     err.Error(),
		}
	}

	ipv4, mask, gateway, err := resolveStaticIPParams(req)
	if err != nil {
		return OnboardNICActionResult{
			OK:          false,
			Action:      "set_static_ip",
			Platform:    platform,
			Supported:   true,
			AdapterName: nic.Name,
			Error:       err.Error(),
		}
	}

	// Mandatory pre-change backup: abort if backup cannot be persisted safely.
	bPath := GetOnboardNICBackupPath()
	if d.backupPath != nil {
		bPath = d.backupPath()
	}
	onboardNICBackupMu.Lock()
	store, err := loadOnboardNICBackupStore(bPath)
	if err != nil {
		onboardNICBackupMu.Unlock()
		return OnboardNICActionResult{
			OK:          false,
			Action:      "set_static_ip",
			Platform:    platform,
			Supported:   true,
			AdapterName: nic.Name,
			Error:       fmt.Sprintf("读取网卡原始备份失败，已中止切换以防丢失配置：%v", err),
		}
	}

	// Preserve the earliest pre-modification snapshot if already backed up.
	if _, exists := store.Adapters[nic.Name]; !exists {
		origCfg, rErr := d.netOps.ReadEthernetIPv4Config(ctx, nic.Name)
		if rErr != nil {
			origCfg = OnboardNICIPv4Config{
				AdapterName: nic.Name,
				DHCPEnabled: true,
				IPv4:        nic.IPv4,
				Gateway:     nic.Gateway,
				CapturedAt:  time.Now().Format(time.RFC3339),
			}
		}
		if origCfg.AdapterName == "" {
			origCfg.AdapterName = nic.Name
		}
		if origCfg.CapturedAt == "" {
			origCfg.CapturedAt = time.Now().Format(time.RFC3339)
		}
		store.Adapters[nic.Name] = origCfg
		if err := saveOnboardNICBackupStoreAtomic(bPath, store); err != nil {
			onboardNICBackupMu.Unlock()
			return OnboardNICActionResult{
				OK:          false,
				Action:      "set_static_ip",
				Platform:    platform,
				Supported:   true,
				AdapterName: nic.Name,
				Error:       fmt.Sprintf("备份网卡原始配置失败，已安全中止静态 IP 切换：%v", err),
			}
		}
	}
	_, backedUpNames, _ := summarizeOnboardNICBackup(store)
	onboardNICBackupMu.Unlock()

	if err := d.netOps.ApplyEthernetStaticIP(ctx, nic.Name, ipv4, mask, gateway); err != nil {
		needsAdmin := isElevationError(err)
		errMsg := fmt.Sprintf("设置网卡 %q 静态 IP 失败：%v", nic.Name, err)
		if needsAdmin {
			errMsg = fmt.Sprintf("设置网卡 %q 静态 IP 需要管理员权限：请右键以管理员身份运行电脑助手，或在系统「更改适配器选项」中手动设置（已保留原始配置备份）。", nic.Name)
		}
		return OnboardNICActionResult{
			OK:               false,
			Action:           "set_static_ip",
			Platform:         platform,
			Supported:        true,
			AdapterName:      nic.Name,
			BackupSaved:      true,
			BackupPath:       bPath,
			NeedsAdminHint:   needsAdmin,
			Error:            errMsg,
			BackedUpAdapters: backedUpNames,
		}
	}

	msg := fmt.Sprintf("已备份原始配置并将有线网卡「%s」设为 %s / %s", nic.Name, ipv4, mask)
	if gateway != "" {
		msg += fmt.Sprintf("（网关 %s）", gateway)
	}
	msg += "。刷机完成后请点击「一键恢复自动获取（DHCP）」。"

	return OnboardNICActionResult{
		OK:                true,
		Action:            "set_static_ip",
		Platform:          platform,
		Supported:         true,
		AdapterName:       nic.Name,
		AppliedIPv4:       ipv4,
		AppliedSubnetMask: mask,
		AppliedGateway:    gateway,
		BackupSaved:       true,
		BackupPath:        bPath,
		Message:           msg,
		BackedUpAdapters:  backedUpNames,
	}
}

// RestoreEthernetDHCP restores a verified physical Ethernet adapter to automatic DHCP (IPv4 + DNS).
func (d *onboardOfflineDeps) RestoreEthernetDHCP(ctx context.Context, req OnboardRestoreDHCPRequest) OnboardNICActionResult {
	platform := d.platformStr
	if platform == "" {
		platform = runtime.GOOS
	}
	if d.netOps == nil || !d.netOps.Supported() {
		return OnboardNICActionResult{
			OK:        false,
			Action:    "restore_dhcp",
			Platform:  platform,
			Supported: false,
			Error:     "一键恢复自动获取（DHCP）仅在 Windows 平台自动执行，当前系统请在系统网络设置中手动开启 DHCP。",
		}
	}

	nic, err := d.findVerifiedPhysicalEthernet(ctx, req.AdapterName)
	if err != nil {
		return OnboardNICActionResult{
			OK:        false,
			Action:    "restore_dhcp",
			Platform:  platform,
			Supported: true,
			Error:     err.Error(),
		}
	}

	if err := d.netOps.RestoreEthernetDHCP(ctx, nic.Name); err != nil {
		needsAdmin := isElevationError(err)
		errMsg := fmt.Sprintf("恢复网卡 %q 为自动获取（DHCP）失败：%v", nic.Name, err)
		if needsAdmin {
			errMsg = fmt.Sprintf("恢复网卡 %q 为 DHCP 需要管理员权限：请以管理员身份运行电脑助手，或在系统「网络适配器」中将 IPv4 改回自动获取。", nic.Name)
		}
		return OnboardNICActionResult{
			OK:             false,
			Action:         "restore_dhcp",
			Platform:       platform,
			Supported:      true,
			AdapterName:    nic.Name,
			NeedsAdminHint: needsAdmin,
			Error:          errMsg,
		}
	}

	// Remove restored adapter from backup store cleanly (best-effort)
	bPath := GetOnboardNICBackupPath()
	if d.backupPath != nil {
		bPath = d.backupPath()
	}
	var backedUpNames []string
	onboardNICBackupMu.Lock()
	if store, sErr := loadOnboardNICBackupStore(bPath); sErr == nil && store != nil {
		delete(store.Adapters, nic.Name)
		_ = saveOnboardNICBackupStoreAtomic(bPath, store)
		_, backedUpNames, _ = summarizeOnboardNICBackup(store)
	}
	onboardNICBackupMu.Unlock()

	return OnboardNICActionResult{
		OK:               true,
		Action:           "restore_dhcp",
		Platform:         platform,
		Supported:        true,
		AdapterName:      nic.Name,
		Message:          fmt.Sprintf("已将有线网卡「%s」恢复为自动获取 IP 与 DNS（DHCP），正在向路由器重新申请地址。", nic.Name),
		BackedUpAdapters: backedUpNames,
	}
}
