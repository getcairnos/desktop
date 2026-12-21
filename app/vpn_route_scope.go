package main

import (
	"net"
	"strings"
)

const (
	RouteScopePublicDefault = "public_default"
	RouteScopePrivateOnly   = "private_only"
	RouteScopeUnknown       = "unknown"

	MaxTrustedVirtualAdapters   = 64
	MaxTrustedVirtualAdapterLen = 128
)

var queryPublicDefaultRouteInterfacesFn = queryPublicDefaultRouteInterfaces

// isPublicDefaultIPv4Route returns true if (ip4, prefixLen) represents an IPv4
// public default route (0.0.0.0/0) or VPN split-default route (0.0.0.0/1 or 128.0.0.0/1).
func isPublicDefaultIPv4Route(ip4 [4]byte, prefixLen uint8) bool {
	switch prefixLen {
	case 0:
		return ip4[0] == 0 && ip4[1] == 0 && ip4[2] == 0 && ip4[3] == 0
	case 1:
		return (ip4[0] == 0 || ip4[0] == 128) && ip4[1] == 0 && ip4[2] == 0 && ip4[3] == 0
	default:
		return false
	}
}

// isPublicDefaultIPv6Route returns true if (ip6, prefixLen) represents an IPv6
// public default route (::/0) or VPN split-default route (::/1 or 8000::/1).
func isPublicDefaultIPv6Route(ip6 [16]byte, prefixLen uint8) bool {
	switch prefixLen {
	case 0:
		for _, b := range ip6 {
			if b != 0 {
				return false
			}
		}
		return true
	case 1:
		if ip6[0] != 0x00 && ip6[0] != 0x80 {
			return false
		}
		for _, b := range ip6[1:] {
			if b != 0 {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// isPublicDefaultIPNet is a convenience helper for net.IPNet checks in tests and diagnostics.
func isPublicDefaultIPNet(ip net.IP, prefixLen uint8) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		var b [4]byte
		copy(b[:], v4)
		return isPublicDefaultIPv4Route(b, prefixLen)
	}
	if v6 := ip.To16(); v6 != nil {
		var b [16]byte
		copy(b[:], v6)
		return isPublicDefaultIPv6Route(b, prefixLen)
	}
	return false
}

// classifyAdapterRouteScope determines whether an adapter hijacks the public default route
// based on the OS routing table snapshot.
func classifyAdapterRouteScope(ifIndex uint32, hijackByIfIndex map[uint32]bool, routeTableOK bool) (bool, string) {
	if !routeTableOK || ifIndex == 0 {
		return false, RouteScopeUnknown
	}
	if hijackByIfIndex[ifIndex] {
		return true, RouteScopePublicDefault
	}
	return false, RouteScopePrivateOnly
}

// NormalizeRouteScope canonicalizes an adapter's route scope and hijack flag.
func NormalizeRouteScope(hijacks bool, rawScope string) (bool, string) {
	if hijacks {
		return true, RouteScopePublicDefault
	}
	switch strings.ToLower(strings.TrimSpace(rawScope)) {
	case RouteScopePublicDefault:
		return true, RouteScopePublicDefault
	case RouteScopePrivateOnly:
		return false, RouteScopePrivateOnly
	default:
		return false, RouteScopeUnknown
	}
}

// NormalizeTrustedVirtualAdapters trims, deduplicates (case-insensitively), and bounds
// the persisted list of user-trusted virtual adapter names.
func NormalizeTrustedVirtualAdapters(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s := strings.TrimSpace(item)
		if s == "" {
			continue
		}
		if len([]rune(s)) > MaxTrustedVirtualAdapterLen {
			s = strings.TrimSpace(string([]rune(s)[:MaxTrustedVirtualAdapterLen]))
			if s == "" {
				continue
			}
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
		if len(out) >= MaxTrustedVirtualAdapters {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsTrustedVirtualAdapter reports whether the adapter matches any entry in the trusted list
// (case-insensitive match on adapter name or description).
func IsTrustedVirtualAdapter(name, description string, trusted []string) bool {
	if len(trusted) == 0 {
		return false
	}
	cleanName := strings.TrimSpace(name)
	cleanDesc := strings.TrimSpace(description)
	if cleanName == "" && cleanDesc == "" {
		return false
	}
	for _, item := range trusted {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if cleanName != "" && strings.EqualFold(cleanName, t) {
			return true
		}
		if cleanDesc != "" && strings.EqualFold(cleanDesc, t) {
			return true
		}
	}
	return false
}
