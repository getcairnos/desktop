package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	DeviceTypePC     = "pc"
	DeviceTypeMobile = "mobile"
	DeviceTypeRouter = "router"
	DeviceTypeOther  = "other"

	DeviceSourceCairnAgent = "cairn_agent"
	DeviceSourceLanRDP     = "lan_rdp"
	DeviceSourceLanOther   = "lan_other"

	DeviceCapRDP        = "rdp"
	DeviceCapBridge     = "bridge"
	DeviceCapMobileExit = "mobile_exit"
)

// LanDeviceItem represents a unified online node/device entry rendered by capability.
type LanDeviceItem struct {
	Name         string   `json:"name"`
	IP           string   `json:"ip"`
	Online       bool     `json:"online"`
	IsSelf       bool     `json:"is_self,omitempty"`
	DeviceType   string   `json:"device_type"`
	Source       string   `json:"source"`
	Capabilities []string `json:"capabilities,omitempty"`
	IsCairnNode  bool     `json:"is_cairn_node,omitempty"`
	HasRDP       bool     `json:"has_rdp,omitempty"`
	ExpectedExit string   `json:"expected_exit,omitempty"`
}

// LanDevicesResponse is returned by GET /api/lan/devices.
type LanDevicesResponse struct {
	OK            bool            `json:"ok"`
	Devices       []LanDeviceItem `json:"devices"`
	OtherDevices  []LanDeviceItem `json:"other_devices"`
	RDPProbeReady bool            `json:"rdp_probe_ready"`
	Hint          string          `json:"hint,omitempty"`
	Source        string          `json:"source,omitempty"`
	Error         string          `json:"error,omitempty"`
	UpdatedAt     string          `json:"updated_at,omitempty"`
}

type routerBusClientItem struct {
	ClientID   string `json:"client_id"`
	ClientType string `json:"client_type"`
	ClientName string `json:"client_name"`
	Version    string `json:"version"`
	Online     bool   `json:"online"`
	Tools      []struct {
		Name string `json:"name"`
	} `json:"tools"`
}

// ValidatePrivateLanIPv4 strictly validates that raw is a canonical private/LAN IPv4 address
// (RFC1918 10/8, 172.16/12, 192.168/16 or CGNAT/Mesh 100.64/10) with zero shell metacharacters.
func ValidatePrivateLanIPv4(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("IP 地址不能为空")
	}
	for _, ch := range trimmed {
		if (ch < '0' || ch > '9') && ch != '.' {
			return "", fmt.Errorf("无效的 IPv4 地址格式")
		}
	}
	ip := net.ParseIP(trimmed).To4()
	if ip == nil || ip.String() != trimmed {
		return "", fmt.Errorf("仅支持标准 IPv4 地址")
	}
	if !isPrivateOrMeshIPv4(ip) {
		return "", fmt.Errorf("出于安全限制，仅允许对局域网或组网内网 IPv4 发起远程桌面连接")
	}
	return ip.String(), nil
}

func isPrivateOrMeshIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	switch {
	case v4[0] == 10:
		return true
	case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
		return true
	case v4[0] == 192 && v4[1] == 168:
		return true
	case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127:
		return true
	default:
		return false
	}
}

// LaunchWindowsRDP launches Windows Remote Desktop Connection (mstsc.exe /v:<ip>) without invoking a shell.
func LaunchWindowsRDP(rawIP string) (string, error) {
	validIP, err := ValidatePrivateLanIPv4(rawIP)
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		return validIP, fmt.Errorf("一键远程桌面仅支持 Windows 系统")
	}
	cmd := exec.Command("mstsc.exe", "/v:"+validIP)
	if err := cmd.Start(); err != nil {
		return validIP, fmt.Errorf("启动系统远程桌面 (mstsc.exe) 失败: %w", err)
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return validIP, nil
}

func localNonLoopbackIPv4Set() map[string]bool {
	out := make(map[string]bool)
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP.To4()
			case *net.IPAddr:
				ip = v.IP.To4()
			}
			if ip != nil && !ip.IsLoopback() {
				out[ip.String()] = true
			}
		}
	}
	return out
}

func defaultFastTCPDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 500 * time.Millisecond}
	return d.DialContext(ctx, network, addr)
}

// Standard 19-byte RDP TPKT / X.224 Connection Request (RDP Negotiation Request, PROTOCOL_RDP).
var rdpX224ConnReq = []byte{
	0x03, 0x00, 0x00, 0x13, // TPKT Header (version=3, reserved=0, length=19)
	0x0e, 0xe0, 0x00, 0x00, 0x00, 0x00, 0x00, // X.224 Connection Request TPDU
	0x01, 0x00, 0x08, 0x00, 0x00, 0x00, 0x00, 0x00, // RDP Negotiation Request
}

// probeRDPX224 performs a real RDP TPKT/X.224 handshake over TCP 3389 so EasyTier TUN's
// local smoltcp synthetic SYN-ACK never causes false positives on non-RDP hosts.
func probeRDPX224(ctx context.Context, ip string, dialFn func(ctx context.Context, network, addr string) (net.Conn, error)) bool {
	if dialFn == nil {
		dialFn = defaultFastTCPDial
	}
	perCtx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()

	conn, err := dialFn(perCtx, "tcp", net.JoinHostPort(ip, "3389"))
	if err != nil || conn == nil {
		return false
	}
	defer conn.Close()

	if deadline, ok := perCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(600 * time.Millisecond))
	}
	if _, err := conn.Write(rdpX224ConnReq); err != nil {
		return false
	}
	var buf [32]byte
	n, err := conn.Read(buf[:])
	if err != nil && n < 6 {
		return false
	}
	// TPKT version 3 (0x03 0x00) + X.224 Connection Confirm TPDU code (0xd0 at offset 5).
	return n >= 6 && buf[0] == 0x03 && buf[1] == 0x00 && buf[5] == 0xd0
}

func (a *AppController) canProbeLanRDP() bool {
	if a.roamingTunnel == nil {
		return true
	}
	q := a.roamingTunnel.QuickState()
	// At home LAN (direct_lan or tunnel not running) or full TUN roaming -> original LAN IP is reachable.
	if !q.TunnelRunning || q.Mode == RoamingTunnelModeDirectLAN || q.TunActive || q.Mode == RoamingTunnelModeEasyTierTun {
		return true
	}
	return false
}

// FetchLANDevices queries the paired router's MCP list_devices + /api/ai-butler/bus/clients,
// merges Cairn nodes, runs concurrent fast TCP 3389 probing when original LAN IPs are reachable,
// and partitions results into primary actionable online devices and read-only other LAN devices.
func (a *AppController) FetchLANDevices(ctx context.Context) LanDevicesResponse {
	routerIP, routerPort, creds := a.getRouterConnSnapshot()
	if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
		return LanDevicesResponse{
			OK:           false,
			Devices:      []LanDeviceItem{},
			OtherDevices: []LanDeviceItem{},
			Error:        "尚未配对成蹊路由器",
			UpdatedAt:    time.Now().Format("15:04:05"),
		}
	}

	type endpointCand struct {
		baseURL string
		source  string
	}
	var cands []endpointCand
	if a.roamingTunnel != nil {
		if activeEntry := strings.TrimRight(strings.TrimSpace(a.roamingTunnel.ActiveUnifiedEntryURL()), "/"); activeEntry != "" {
			cands = append(cands, endpointCand{baseURL: activeEntry, source: "roaming"})
		}
	}
	cands = append(cands, endpointCand{baseURL: RouterBaseURL(routerIP, routerPort), source: "direct"})

	a.mu.RLock()
	selfClientID := a.clientID
	a.mu.RUnlock()

	canProbe := a.canProbeLanRDP()
	var lastErr error
	for _, cand := range cands {
		rawDevs, err := fetchRouterDevicesViaMCP(ctx, cand.baseURL, creds.McpToken)
		if err == nil {
			busClients, _ := fetchRouterBusClients(ctx, cand.baseURL, creds.McpToken)
			primary, others := classifyAndPartitionOnlineDevices(
				ctx,
				rawDevs,
				busClients,
				localNonLoopbackIPv4Set(),
				selfClientID,
				canProbe,
				defaultFastTCPDial,
			)
			hint := ""
			if !canProbe {
				hint = "恢复原 IP 透传后可自动识别支持远程桌面的电脑"
			}
			return LanDevicesResponse{
				OK:            true,
				Devices:       primary,
				OtherDevices:  others,
				RDPProbeReady: canProbe,
				Hint:          hint,
				Source:        cand.source,
				UpdatedAt:     time.Now().Format("15:04:05"),
			}
		}
		lastErr = err
	}

	errMsg := "获取在线设备列表失败"
	if lastErr != nil {
		errMsg = lastErr.Error()
	}
	return LanDevicesResponse{
		OK:            false,
		Devices:       []LanDeviceItem{},
		OtherDevices:  []LanDeviceItem{},
		RDPProbeReady: canProbe,
		Error:         errMsg,
		UpdatedAt:     time.Now().Format("15:04:05"),
	}
}

func extractBusClientHostKey(c routerBusClientItem) string {
	// Extract host name from "成蹊电脑助手 (I712700)" or "host-i712700".
	name := strings.TrimSpace(c.ClientName)
	if idx := strings.LastIndex(name, "("); idx >= 0 {
		if end := strings.LastIndex(name, ")"); end > idx+1 {
			inner := strings.TrimSpace(name[idx+1 : end])
			if inner != "" {
				return strings.ToLower(inner)
			}
		}
	}
	cid := strings.ToLower(strings.TrimSpace(c.ClientID))
	cid = strings.TrimPrefix(cid, "host-")
	cid = strings.TrimPrefix(cid, "mobile-")
	return cid
}

func isMobileBusClient(c routerBusClientItem) bool {
	ct := strings.ToLower(strings.TrimSpace(c.ClientType))
	if ct == "mobile" || ct == "android" || ct == "ios" || strings.Contains(ct, "phone") {
		return true
	}
	for _, t := range c.Tools {
		if strings.EqualFold(strings.TrimSpace(t.Name), DeviceCapMobileExit) {
			return true
		}
	}
	return false
}

func appendUniqueCap(caps []string, c string) []string {
	for _, existing := range caps {
		if existing == c {
			return caps
		}
	}
	return append(caps, c)
}

func hasCapability(caps []string, target string) bool {
	for _, c := range caps {
		if c == target {
			return true
		}
	}
	return false
}

func inferLanDeviceType(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return DeviceTypeOther
	}
	for _, kw := range []string{
		"iphone", "ipad", "ipod", "android", "xiaomi", "redmi", "huawei",
		"oppo", "vivo", "pixel", "samsung", "oneplus", "honor", "meizu",
		"realme", "iqoo", "phone", "mobile",
		"苹果", "华为", "小米", "红米", "荣耀", "手机", "平板",
	} {
		if strings.Contains(lower, kw) {
			return DeviceTypeMobile
		}
	}
	for _, kw := range []string{
		"openwrt", "router", "cairn", "easepi", "cudy", "tp-link", "tplink",
		"unifi", "mikrotik", "asus", "ac86u", "ax86u", "ax3000", "ax6000",
		"netgear", "linksys", "mercusys", "tenda", "gateway", "ap-", "-ap",
		"华硕", "路由器", "光猫", "网关",
	} {
		if strings.Contains(lower, kw) {
			return DeviceTypeRouter
		}
	}
	for _, kw := range []string{"desktop-", "laptop-", "macbook", "imac", "thinkpad", "win10", "win11", "workstation"} {
		if strings.Contains(lower, kw) {
			return DeviceTypePC
		}
	}
	return DeviceTypeOther
}

func classifyAndPartitionOnlineDevices(
	ctx context.Context,
	rawDevices []LanDeviceItem,
	busClients []routerBusClientItem,
	selfIPs map[string]bool,
	selfClientID string,
	canProbeRDP bool,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) ([]LanDeviceItem, []LanDeviceItem) {
	if dialFn == nil {
		dialFn = defaultFastTCPDial
	}

	// Build map of online Cairn bus clients by normalized hostname key.
	busByHost := make(map[string]routerBusClientItem)
	matchedBusIDs := make(map[string]bool)
	for _, bc := range busClients {
		if !bc.Online {
			continue
		}
		if key := extractBusClientHostKey(bc); key != "" {
			busByHost[key] = bc
		}
	}

	// Only keep online LAN devices and enrich with self + Cairn agent metadata.
	online := make([]LanDeviceItem, 0, len(rawDevices))
	for _, d := range rawDevices {
		if !d.Online {
			continue
		}
		item := d
		if item.DeviceType == "" {
			item.DeviceType = inferLanDeviceType(item.Name)
		}
		if item.Source == "" {
			item.Source = DeviceSourceLanOther
		}
		if selfIPs[item.IP] {
			item.IsSelf = true
		}

		nameKey := strings.ToLower(strings.TrimSpace(item.Name))
		if bc, ok := busByHost[nameKey]; ok {
			matchedBusIDs[bc.ClientID] = true
			item.IsCairnNode = true
			item.Source = DeviceSourceCairnAgent
			if selfClientID != "" && strings.EqualFold(bc.ClientID, selfClientID) {
				item.IsSelf = true
			}
			if isMobileBusClient(bc) {
				item.DeviceType = DeviceTypeMobile
				item.Capabilities = appendUniqueCap(item.Capabilities, DeviceCapMobileExit)
			} else {
				item.DeviceType = DeviceTypePC
				item.Capabilities = appendUniqueCap(item.Capabilities, DeviceCapBridge)
			}
		}
		online = append(online, item)
	}

	// Include any online Cairn bus clients not present in LAN DHCP table (e.g. mobile_exit or remote agent).
	for _, bc := range busClients {
		if !bc.Online || matchedBusIDs[bc.ClientID] {
			continue
		}
		isMob := isMobileBusClient(bc)
		devType := DeviceTypePC
		caps := []string{DeviceCapBridge}
		if isMob {
			devType = DeviceTypeMobile
			caps = []string{DeviceCapMobileExit}
		}
		displayName := strings.TrimSpace(bc.ClientName)
		if displayName == "" {
			displayName = bc.ClientID
		}
		online = append(online, LanDeviceItem{
			Name:         displayName,
			IP:           "",
			Online:       true,
			IsSelf:       selfClientID != "" && strings.EqualFold(bc.ClientID, selfClientID),
			DeviceType:   devType,
			Source:       DeviceSourceCairnAgent,
			Capabilities: caps,
			IsCairnNode:  true,
		})
	}

	// Concurrent fast RDP X.224 probe on TCP 3389 for online non-self, non-mobile, non-router LAN devices
	// when original LAN IP is reachable (immune to EasyTier smoltcp synthetic SYN-ACK false positives).
	if canProbeRDP {
		probeCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		defer cancel()

		sem := make(chan struct{}, 16)
		var wg sync.WaitGroup
		rdpHits := make([]bool, len(online))

		for i := range online {
			dev := online[i]
			if dev.IsSelf || dev.IP == "" || dev.DeviceType == DeviceTypeMobile || dev.DeviceType == DeviceTypeRouter {
				continue
			}
			if _, err := ValidatePrivateLanIPv4(dev.IP); err != nil {
				continue
			}
			wg.Add(1)
			go func(idx int, ip string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				if probeRDPX224(probeCtx, ip, dialFn) {
					rdpHits[idx] = true
				}
			}(i, dev.IP)
		}
		wg.Wait()

		for i := range online {
			if rdpHits[i] {
				online[i].HasRDP = true
				online[i].DeviceType = DeviceTypePC
				online[i].Capabilities = appendUniqueCap(online[i].Capabilities, DeviceCapRDP)
				if !online[i].IsCairnNode {
					online[i].Source = DeviceSourceLanRDP
				}
			}
		}
	}

	primary := make([]LanDeviceItem, 0, len(online))
	others := make([]LanDeviceItem, 0, len(online))
	for _, dev := range online {
		if dev.IsCairnNode || dev.HasRDP || hasCapability(dev.Capabilities, DeviceCapMobileExit) {
			primary = append(primary, dev)
		} else {
			others = append(others, dev)
		}
	}

	sort.SliceStable(primary, func(i, j int) bool {
		if primary[i].IsSelf != primary[j].IsSelf {
			return primary[i].IsSelf
		}
		if primary[i].HasRDP != primary[j].HasRDP {
			return primary[i].HasRDP
		}
		if primary[i].IsCairnNode != primary[j].IsCairnNode {
			return primary[i].IsCairnNode
		}
		return compareIPv4Strings(primary[i].IP, primary[j].IP)
	})
	sort.SliceStable(others, func(i, j int) bool {
		return compareIPv4Strings(others[i].IP, others[j].IP)
	})

	return primary, others
}

func fetchRouterBusClients(ctx context.Context, baseURL, token string) ([]routerBusClientItem, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	urlStr := strings.TrimRight(baseURL, "/") + "/api/ai-butler/bus/clients"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if tok := strings.TrimSpace(token); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{
		Timeout: 4 * time.Second,
		Transport: &http.Transport{
			Proxy:       nil,
			DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var out struct {
		OK      bool                  `json:"ok"`
		Clients []routerBusClientItem `json:"clients"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&out); err != nil {
		return nil, err
	}
	return out.Clients, nil
}

func fetchRouterDevicesViaMCP(ctx context.Context, baseURL, token string) ([]LanDeviceItem, error) {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "list_devices",
			"arguments": map[string]any{},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	mcpURL := strings.TrimRight(baseURL, "/") + DefaultMcpPath
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, mcpURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))

	client := &http.Client{
		Timeout: 6 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 3 * time.Second,
			}).DialContext,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("路由器设备接口返回 HTTP %d", resp.StatusCode)
	}

	var rpcResp struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Devices []struct {
				IP           string `json:"ip"`
				Name         string `json:"name"`
				Hostname     string `json:"hostname"`
				Online       bool   `json:"online"`
				ExpectedExit string `json:"expected_exit"`
			} `json:"devices"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpcResp); err != nil {
		return nil, fmt.Errorf("解析路由器设备列表失败: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("路由器返回错误: %s", rpcResp.Error.Message)
	}

	type rawDev struct {
		IP           string `json:"ip"`
		Name         string `json:"name"`
		Hostname     string `json:"hostname"`
		Online       bool   `json:"online"`
		ExpectedExit string `json:"expected_exit"`
	}
	var parsedDevs []rawDev
	if len(rpcResp.Result.Devices) > 0 {
		for _, d := range rpcResp.Result.Devices {
			parsedDevs = append(parsedDevs, rawDev{
				IP: d.IP, Name: d.Name, Hostname: d.Hostname, Online: d.Online, ExpectedExit: d.ExpectedExit,
			})
		}
	} else {
		for _, c := range rpcResp.Result.Content {
			text := strings.TrimSpace(c.Text)
			if text == "" {
				continue
			}
			var inner struct {
				Devices []rawDev `json:"devices"`
			}
			if err := json.Unmarshal([]byte(text), &inner); err == nil && len(inner.Devices) > 0 {
				parsedDevs = inner.Devices
				break
			}
		}
	}

	out := make([]LanDeviceItem, 0, len(parsedDevs))
	seen := make(map[string]bool, len(parsedDevs))
	for _, d := range parsedDevs {
		ip := strings.TrimSpace(d.IP)
		if ip == "" || seen[ip] {
			continue
		}
		seen[ip] = true
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = strings.TrimSpace(d.Hostname)
		}
		if name == "" {
			name = ip
		}
		out = append(out, LanDeviceItem{
			Name:         name,
			IP:           ip,
			Online:       d.Online,
			ExpectedExit: strings.TrimSpace(d.ExpectedExit),
		})
	}
	return out, nil
}

func compareIPv4Strings(a, b string) bool {
	ipa := net.ParseIP(a).To4()
	ipb := net.ParseIP(b).To4()
	if ipa == nil || ipb == nil {
		return a < b
	}
	return bytes.Compare(ipa, ipb) < 0
}
