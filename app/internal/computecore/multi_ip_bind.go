package computecore

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// MultiIPBindRule declares a pure-white source-IPv4 binding rule for enterprise
// multi-IP VPS environments. ListenIP is strictly restricted to private/mesh IPs
// via ValidateHeadlessBindIP, and SourceIPv4 must be an active unicast IPv4
// address assigned to a local host network interface.
type MultiIPBindRule struct {
	Name       string `json:"name"`
	ListenIP   string `json:"listen_ip"`
	ListenPort int    `json:"listen_port"`
	SourceIPv4 string `json:"source_ipv4"`
}

// MultiIPBindSummary is a read-only, secret-free runtime summary reported in heartbeats.
type MultiIPBindSummary struct {
	Name       string `json:"name"`
	ListenAddr string `json:"listen_addr"`
	SourceIPv4 string `json:"source_ipv4"`
	Active     bool   `json:"active"`
}

// HostInterfaceIPv4Set returns the set of unicast non-loopback IPv4 addresses
// currently assigned to active (UP) network interfaces on this host.
func HostInterfaceIPv4Set() map[string]bool {
	out := make(map[string]bool)
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, aErr := iface.Addrs()
		if aErr != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil {
				continue
			}
			if ip4.IsUnspecified() || ip4.IsLoopback() || ip4.IsMulticast() || ip4.IsLinkLocalMulticast() || ip4.IsLinkLocalUnicast() || ip4.Equal(net.IPv4bcast) {
				continue
			}
			out[ip4.String()] = true
		}
	}
	return out
}

// ValidateSourceIPv4 verifies that raw is a valid unicast non-loopback IPv4 literal address.
func ValidateSourceIPv4(raw string) (net.IP, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("未指定源 IPv4 地址 (source_ipv4)")
	}
	if strings.Contains(trimmed, ":") {
		return nil, fmt.Errorf("源地址 %q 必须是纯 IPv4 点分十进制地址（不支持 IPv6 或 IPv4-mapped IPv6）", trimmed)
	}
	ip := net.ParseIP(trimmed)
	if ip == nil {
		return nil, fmt.Errorf("无效的源 IPv4 地址 %q", trimmed)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("源地址 %q 必须是 IPv4 单播地址（不支持 IPv6）", trimmed)
	}
	if ip4[0] == 0 || ip4.IsUnspecified() || ip4.IsLoopback() || ip4.IsMulticast() || ip4.IsLinkLocalMulticast() || ip4.IsLinkLocalUnicast() || ip4.Equal(net.IPv4bcast) {
		return nil, fmt.Errorf("源地址 %q 不是合法的单播出口 IPv4 地址", ip4.String())
	}
	return ip4, nil
}

// ValidateMultiIPBindRules validates a slice of MultiIPBindRule entries against
// Fail-Closed headless bind policy and the host's active IPv4 address set.
func ValidateMultiIPBindRules(rules []MultiIPBindRule, hostIPv4Set map[string]bool) error {
	if len(rules) == 0 {
		return nil
	}
	seenListen := make(map[string]string, len(rules))
	for i, r := range rules {
		label := strings.TrimSpace(r.Name)
		if label == "" {
			label = fmt.Sprintf("#%d", i+1)
		}

		cleanListen, err := ValidateHeadlessBindIP(r.ListenIP)
		if err != nil {
			return fmt.Errorf("多 IP 规则 [%s] listen_ip 校验失败: %w", label, err)
		}
		if r.ListenPort < 1024 || r.ListenPort > 65535 {
			return fmt.Errorf("多 IP 规则 [%s] listen_port=%d 超出允许范围 (1024..65535)", label, r.ListenPort)
		}
		listenKey := net.JoinHostPort(cleanListen, strconv.Itoa(r.ListenPort))
		if prev, dup := seenListen[listenKey]; dup {
			return fmt.Errorf("多 IP 规则 [%s] 与 [%s] 重复占用同一监听地址 %s", label, prev, listenKey)
		}
		seenListen[listenKey] = label

		srcIP, err := ValidateSourceIPv4(r.SourceIPv4)
		if err != nil {
			return fmt.Errorf("多 IP 规则 [%s] %w", label, err)
		}
		if len(hostIPv4Set) == 0 || !hostIPv4Set[srcIP.String()] {
			return fmt.Errorf("多 IP 规则 [%s] source_ipv4=%s 未绑定在本机活跃网卡上", label, srcIP.String())
		}
	}
	return nil
}

// NewSourceBoundDialer constructs a standard net.Dialer whose outbound TCP
// connections are explicitly bound to sourceIPv4.
func NewSourceBoundDialer(sourceIPv4 string, timeout time.Duration) (*net.Dialer, error) {
	ip4, err := ValidateSourceIPv4(sourceIPv4)
	if err != nil {
		return nil, err
	}
	if timeout < 0 {
		timeout = 0
	}
	return &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		LocalAddr: &net.TCPAddr{IP: ip4},
	}, nil
}
