package computecore

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
)

// IsPrivateOrMeshIP reports whether ip is strictly a private RFC1918, RFC6598 CGNAT/mesh
// (100.64.0.0/10), IPv6 ULA (fc00::/7), or loopback address.
// Public IPs, unspecified (0.0.0.0 / ::), multicast, and link-local addresses return false.
func IsPrivateOrMeshIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 10 {
			return true
		}
		if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
			return true
		}
		if ip4[0] == 192 && ip4[1] == 168 {
			return true
		}
		// RFC 6598 CGNAT / Tailscale / EasyTier / Headscale overlay
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
		return false
	}
	// IPv6 Unique Local Address (fc00::/7)
	if len(ip) == net.IPv6len && (ip[0]&0xfe) == 0xfc {
		return true
	}
	return false
}

// ValidateHeadlessBindIP enforces the Fail-Closed bind address policy for cairn-compute-agent:
// 0.0.0.0, ::, hostnames, and public IPs are unconditionally rejected.
func ValidateHeadlessBindIP(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("未指定监听地址")
	}
	if trimmed == "0.0.0.0" || trimmed == "::" || trimmed == "[::]" || strings.EqualFold(trimmed, "all") {
		return "", fmt.Errorf("安全策略拒绝：严禁将算力网关绑定到全网卡地址 %q（公网 VPS 裸奔高危），请指定私网或异地组网虚拟网卡 IP", trimmed)
	}
	clean := strings.Trim(trimmed, "[]")
	ip := net.ParseIP(clean)
	if ip == nil {
		return "", fmt.Errorf("安全策略拒绝：无效的监听 IP 地址 %q（仅允许私网/异地组网/回环字面量 IP）", trimmed)
	}
	if !IsPrivateOrMeshIP(ip) {
		return "", fmt.Errorf("安全策略拒绝：禁止将算力网关绑定到公网或非私网地址 %q，请绑定异地组网虚拟网卡（10.x / 100.64.x）或 RFC1918 内网 IP", ip.String())
	}
	if ip4 := ip.To4(); ip4 != nil {
		return ip4.String(), nil
	}
	return ip.String(), nil
}

// GatewayEndpointCandidate represents a detected host IPv4 endpoint for the OpenAI gateway.
type GatewayEndpointCandidate struct {
	IP       string `json:"ip"`
	BaseURL  string `json:"base_url"`
	Kind     string `json:"kind"` // "mesh" | "lan" | "other" | "loopback"
	Label    string `json:"label"`
	Priority int    `json:"priority"`
}

// DetectGatewayEndpoints enumerates active host IPv4 interfaces ordered by mesh > lan > other > loopback.
func DetectGatewayEndpoints(port int) []GatewayEndpointCandidate {
	port = NormalizeComputeGatewayPort(port)
	seen := make(map[string]bool)
	var out []GatewayEndpointCandidate

	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, aErr := iface.Addrs()
			if aErr != nil {
				continue
			}
			isTunnelIface := isTunnelInterfaceName(iface.Name)
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				ip4 := ip.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
					continue
				}
				ipStr := ip4.String()
				if seen[ipStr] {
					continue
				}
				seen[ipStr] = true

				kind, label, prio := classifyGatewayIPv4(ip4, iface.Name, isTunnelIface)
				out = append(out, GatewayEndpointCandidate{
					IP:       ipStr,
					BaseURL:  fmt.Sprintf("http://%s:%d/v1", ipStr, port),
					Kind:     kind,
					Label:    label,
					Priority: prio,
				})
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].IP < out[j].IP
	})

	out = append(out, GatewayEndpointCandidate{
		IP:       "127.0.0.1",
		BaseURL:  fmt.Sprintf("http://127.0.0.1:%d/v1", port),
		Kind:     "loopback",
		Label:    "仅本机测试 (127.0.0.1)",
		Priority: 99,
	})
	return out
}

func isTunnelInterfaceName(name string) bool {
	ifaceLower := strings.ToLower(strings.TrimSpace(name))
	return strings.Contains(ifaceLower, "tailscale") ||
		strings.Contains(ifaceLower, "zerotier") ||
		strings.Contains(ifaceLower, "wireguard") ||
		strings.Contains(ifaceLower, "easytier") ||
		strings.Contains(ifaceLower, "cairn") ||
		strings.HasPrefix(ifaceLower, "wg") ||
		strings.HasPrefix(ifaceLower, "tun") ||
		strings.HasPrefix(ifaceLower, "utun")
}

func classifyGatewayIPv4(ip4 net.IP, ifaceName string, isTunnelIface bool) (kind, label string, prio int) {
	// CGNAT 100.64.0.0/10 (Tailscale / EasyTier / Headscale / Mesh)
	if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
		return "mesh", fmt.Sprintf("异地组网 (%s)", ifaceName), 1
	}
	if isTunnelIface && IsPrivateOrMeshIP(ip4) {
		return "mesh", fmt.Sprintf("异地组网 (%s)", ifaceName), 2
	}
	if ip4[0] == 192 && ip4[1] == 168 {
		return "lan", fmt.Sprintf("局域网 (%s)", ifaceName), 3
	}
	if ip4[0] == 10 {
		return "lan", fmt.Sprintf("局域网/组网 (%s)", ifaceName), 4
	}
	if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
		return "lan", fmt.Sprintf("内网 (%s)", ifaceName), 5
	}
	return "other", fmt.Sprintf("网卡 (%s)", ifaceName), 10
}

// ResolveSafeHeadlessBindIP selects a safe non-public bind IP for cairn-compute-agent.
// - If explicitBind is provided, it MUST pass ValidateHeadlessBindIP (0.0.0.0 / public IP => hard error).
// - Otherwise, it inspects candidates and picks the highest-priority mesh/RFC1918 private IP.
// - If no non-loopback private/mesh IP exists, it returns ("", nil) so the caller runs in
//   Fail-Closed pure outbound long-poll mode (never exposing an inbound listener on a public VPS).
func ResolveSafeHeadlessBindIP(explicitBind string, candidates []GatewayEndpointCandidate) (string, error) {
	if strings.TrimSpace(explicitBind) != "" {
		return ValidateHeadlessBindIP(explicitBind)
	}
	for _, c := range candidates {
		if c.Kind != "mesh" && c.Kind != "lan" {
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(c.IP))
		if ip != nil && !ip.IsLoopback() && IsPrivateOrMeshIP(ip) {
			if ip4 := ip.To4(); ip4 != nil {
				return ip4.String(), nil
			}
			return ip.String(), nil
		}
	}
	return "", nil
}

// GenerateStrongGatewayToken generates a cryptographically strong 32-byte random Bearer token.
func GenerateStrongGatewayToken() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("crypto/rand failed: %w", err)
	}
	return "sk-cairn-" + hex.EncodeToString(buf[:]), nil
}
