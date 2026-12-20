package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// LANFingerprintResult captures the outcome of three-factor home LAN verification:
// Factor 1: Gateway IP matches home router IP/subnet
// Factor 2: Local ARP table MAC for gateway IP matches recorded home router MAC
// Factor 3: Router /api/session or /api/pairing/router-identity gateway_id + HMAC-SHA256 challenge
type LANFingerprintResult struct {
	Verified           bool   `json:"lan_verified"`
	ChallengeVerified  bool   `json:"lan_challenge_verified"`
	MismatchReason     string `json:"lan_mismatch_reason,omitempty"`
	ExpectedGatewayIP  string `json:"expected_gateway_ip,omitempty"`
	ObservedGatewayIP  string `json:"observed_gateway_ip,omitempty"`
	ExpectedGatewayMAC string `json:"expected_gateway_mac,omitempty"`
	ObservedGatewayMAC string `json:"observed_gateway_mac,omitempty"`
	ExpectedGatewayID  string `json:"expected_gateway_id,omitempty"`
	ObservedGatewayID  string `json:"observed_gateway_id,omitempty"`
}

// ComputeRouterIdentityHMAC computes hex(HMAC-SHA256(token, routerID + "|" + nonce)).
func ComputeRouterIdentityHMAC(token, routerID, nonce string) string {
	mac := hmac.New(sha256.New, []byte(strings.TrimSpace(token)))
	mac.Write([]byte(strings.TrimSpace(routerID) + "|" + strings.TrimSpace(nonce)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyRouterIdentityChallenge verifies the router's HMAC-SHA256 challenge-response using
// constant-time hmac.Equal comparison, preventing same-IP rogue/hotel gateways from spoofing
// the paired home Cairn router.
func VerifyRouterIdentityChallenge(token, expectedRouterID, observedRouterID, nonce, observedHMAC string) (bool, string) {
	tok := strings.TrimSpace(token)
	n := strings.TrimSpace(nonce)
	expID := strings.TrimSpace(expectedRouterID)
	obsID := strings.TrimSpace(observedRouterID)
	obsHex := strings.ToLower(strings.TrimSpace(observedHMAC))

	if tok == "" || n == "" {
		return false, "hmac_challenge_invalid_input: 缺少配对令牌或随机挑战值"
	}
	if obsID == "" {
		return false, "hmac_challenge_missing_router_id: 路由器身份响应缺少 router_id"
	}
	if expID != "" && !strings.EqualFold(expID, obsID) {
		return false, fmt.Sprintf("gateway_id_mismatch: 网关身份 ID 不匹配（期望 %s，当前 %s），疑似接入其他路由器", expID, obsID)
	}
	if obsHex == "" {
		return false, "hmac_challenge_missing_signature: 路由器身份响应缺少 HMAC 签名"
	}

	expectedHex := ComputeRouterIdentityHMAC(tok, obsID, n)
	expBytes, err1 := hex.DecodeString(expectedHex)
	obsBytes, err2 := hex.DecodeString(obsHex)
	if err1 != nil || err2 != nil || len(obsBytes) == 0 || !hmac.Equal(expBytes, obsBytes) {
		return false, "hmac_challenge_failed: 路由器 HMAC-SHA256 身份挑战校验失败，疑似同网段伪造网关"
	}
	return true, ""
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
	return VerifyThreeFactorLANFingerprintWithChallenge(
		home,
		homeLANIP,
		localGateways,
		observedARPMAC,
		observedGatewayID,
		lanReachable,
		false,
		false,
		"",
	)
}

// VerifyThreeFactorLANFingerprintWithChallenge performs the full three-factor check and enforces
// the mandatory HMAC-SHA256 challenge result whenever the router identity endpoint was probed.
func VerifyThreeFactorLANFingerprintWithChallenge(
	home *RoamingHomeProfile,
	homeLANIP string,
	localGateways []string,
	observedARPMAC string,
	observedGatewayID string,
	lanReachable bool,
	challengeAttempted bool,
	challengeOK bool,
	challengeReason string,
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
	// When GatewayMAC is already bound, an unresolved/empty ARP MAC must NEVER silently downgrade.
	if expectedMAC != "" {
		if obsMAC == "" {
			res.Verified = false
			res.MismatchReason = fmt.Sprintf("gateway_mac_unresolved: 已绑定家庭网关 MAC（%s），但本机 ARP 表未解析到网关 MAC，拒绝降级判为已在家", expectedMAC)
			return res
		}
		if !strings.EqualFold(expectedMAC, obsMAC) {
			res.Verified = false
			res.MismatchReason = fmt.Sprintf("gateway_mac_mismatch: 网关 MAC 不匹配（期望 %s，当前 %s），疑似同网段外部网络撞车", expectedMAC, obsMAC)
			return res
		}
	}

	// Factor 3: Router HTTP reachability + gateway_id identity verification.
	if !lanReachable {
		res.Verified = false
		res.MismatchReason = fmt.Sprintf("router_unreachable_on_same_subnet: 同网段网关 %s 未响应成蹊路由身份接口", matchedGW)
		return res
	}

	// Factor 3a: Mandatory cryptographic HMAC-SHA256 challenge when router identity endpoint was probed.
	// Checked BEFORE expectedID/obsID missing check so real challenge errors (hmac_challenge_error,
	// hmac_challenge_unauthorized, gateway_id_mismatch, etc.) are never masked as gateway_id_missing.
	if challengeAttempted {
		res.ChallengeVerified = challengeOK
		if !challengeOK {
			res.Verified = false
			res.MismatchReason = firstNonEmptyStr(strings.TrimSpace(challengeReason), "hmac_challenge_failed: 路由器 HMAC-SHA256 身份挑战校验失败，疑似同网段伪造网关")
			return res
		}
	}

	// Factor 3b: When GatewayID is already bound, a missing/empty observed ID must NEVER silently downgrade.
	if expectedID != "" {
		if obsID == "" {
			res.Verified = false
			if strings.TrimSpace(challengeReason) != "" {
				res.MismatchReason = strings.TrimSpace(challengeReason)
			} else {
				res.MismatchReason = fmt.Sprintf("gateway_id_missing: 已绑定网关身份 ID（%s），但当前网关未返回身份标识，拒绝降级判为已在家", expectedID)
			}
			return res
		}
		if !strings.EqualFold(expectedID, obsID) {
			res.Verified = false
			res.MismatchReason = fmt.Sprintf("gateway_id_mismatch: 网关身份 ID 不匹配（期望 %s，当前 %s），疑似接入其他路由器", expectedID, obsID)
			return res
		}
	}

	res.Verified = true
	return res
}
