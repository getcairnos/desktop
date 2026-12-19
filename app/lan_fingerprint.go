package main

import (
	"fmt"
	"strings"
)

// LANFingerprintResult captures the outcome of three-factor home LAN verification:
// Factor 1: Gateway IP matches home router IP/subnet
// Factor 2: Local ARP table MAC for gateway IP matches recorded home router MAC
// Factor 3: Router /api/session or /api/ai-butler/roaming-profile gateway_id matches recorded home gateway_id
type LANFingerprintResult struct {
	Verified           bool   `json:"lan_verified"`
	MismatchReason     string `json:"lan_mismatch_reason,omitempty"`
	ExpectedGatewayIP  string `json:"expected_gateway_ip,omitempty"`
	ObservedGatewayIP  string `json:"observed_gateway_ip,omitempty"`
	ExpectedGatewayMAC string `json:"expected_gateway_mac,omitempty"`
	ObservedGatewayMAC string `json:"observed_gateway_mac,omitempty"`
	ExpectedGatewayID  string `json:"expected_gateway_id,omitempty"`
	ObservedGatewayID  string `json:"observed_gateway_id,omitempty"`
}

// VerifyThreeFactorLANFingerprint checks whether the current network is genuinely the paired home
// Cairn router LAN and not a hotel/cafe Wi-Fi colliding on the same subnet (e.g. 192.168.101.1).
func VerifyThreeFactorLANFingerprint(
	home *RoamingHomeProfile,
	homeLANIP string,
	localGateways []string,
	observedARPMAC string,
	observedGatewayID string,
	lanReachable bool,
) LANFingerprintResult {
	expectedIP := strings.TrimSpace(homeLANIP)
	var expectedMAC, expectedID string
	if home != nil {
		if expectedIP == "" {
			expectedIP = strings.TrimSpace(home.HomeLANIP)
		}
		expectedMAC = NormalizeMAC(home.GatewayMAC)
		expectedID = strings.TrimSpace(home.GatewayID)
	}
	obsMAC := NormalizeMAC(observedARPMAC)
	obsID := strings.TrimSpace(observedGatewayID)

	res := LANFingerprintResult{
		ExpectedGatewayIP:  expectedIP,
		ExpectedGatewayMAC: expectedMAC,
		ObservedGatewayMAC: obsMAC,
		ExpectedGatewayID:  expectedID,
		ObservedGatewayID:  obsID,
	}

	if expectedIP == "" {
		return res
	}

	// Factor 1: Gateway IP must match home router IP or /24 subnet.
	matchedGW := ""
	for _, gw := range localGateways {
		g := strings.TrimSpace(gw)
		if g == "" {
			continue
		}
		if strings.EqualFold(g, expectedIP) || sameIPv4Slash24(g, expectedIP) {
			matchedGW = g
			break
		}
	}
	res.ObservedGatewayIP = matchedGW
	if matchedGW == "" {
		// Simply on a different subnet (normal roaming), not a subnet collision mismatch.
		return res
	}

	// Factor 2: Local ARP MAC verification (catches hotel/office routers reusing 192.168.101.1).
	if expectedMAC != "" && obsMAC != "" && !strings.EqualFold(expectedMAC, obsMAC) {
		res.Verified = false
		res.MismatchReason = fmt.Sprintf("gateway_mac_mismatch: 网关 MAC 不匹配（期望 %s，当前 %s），疑似同网段外部网络撞车", expectedMAC, obsMAC)
		return res
	}

	// Factor 3: Router HTTP reachability + gateway_id identity verification.
	if !lanReachable {
		res.Verified = false
		res.MismatchReason = fmt.Sprintf("router_unreachable_on_same_subnet: 同网段网关 %s 未响应成蹊路由身份接口", matchedGW)
		return res
	}
	if expectedID != "" && obsID != "" && !strings.EqualFold(expectedID, obsID) {
		res.Verified = false
		res.MismatchReason = fmt.Sprintf("gateway_id_mismatch: 网关身份 ID 不匹配（期望 %s，当前 %s），疑似接入其他路由器", expectedID, obsID)
		return res
	}

	res.Verified = true
	return res
}
