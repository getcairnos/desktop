package main

import (
	"strings"
	"testing"
)

func TestVerifyThreeFactorLANFingerprintChallengeErrorNotMasked(t *testing.T) {
	home := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-home-001",
	}

	cases := []struct {
		name           string
		challengeReason string
		wantPrefix     string
	}{
		{
			name:           "transient_challenge_error",
			challengeReason: "hmac_challenge_error: 路由器身份挑战失败（context deadline exceeded），拒绝降级判为已在家",
			wantPrefix:     "hmac_challenge_error",
		},
		{
			name:           "unauthorized_token",
			challengeReason: "hmac_challenge_unauthorized: 路由器拒绝身份挑战令牌，疑似非已配对路由器",
			wantPrefix:     "hmac_challenge_unauthorized",
		},
		{
			name:           "empty_response",
			challengeReason: "hmac_challenge_empty_response: 路由器身份挑战响应为空",
			wantPrefix:     "hmac_challenge_empty_response",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := VerifyThreeFactorLANFingerprintWithChallenge(
				home,
				"192.168.101.1",
				[]string{"192.168.101.1"},
				"aa:bb:cc:dd:ee:ff",
				"", // /api/session does not return gateway_id, so obsID is empty when challenge fails
				true,
				true,
				false,
				tc.challengeReason,
			)
			if res.Verified {
				t.Fatalf("expected Verified=false when challenge failed")
			}
			if strings.Contains(res.MismatchReason, "gateway_id_missing") {
				t.Fatalf("challenge reason was masked as gateway_id_missing: got %q", res.MismatchReason)
			}
			if !strings.HasPrefix(res.MismatchReason, tc.wantPrefix) {
				t.Fatalf("expected MismatchReason prefix %q, got %q", tc.wantPrefix, res.MismatchReason)
			}
		})
	}
}

func TestVerifyThreeFactorLANFingerprintLegacyFirmware404(t *testing.T) {
	const legacyReason = "router_identity_unsupported: 当前成蹊路由器固件版本较旧，暂不支持网关身份校验接口（/api/pairing/router-identity 返回 404）"

	// Bound GatewayID + legacy 404 + empty obsID -> router_identity_unsupported (not gateway_id_missing)
	boundHome := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-home-001",
	}
	resBound := VerifyThreeFactorLANFingerprintWithChallenge(
		boundHome,
		"192.168.101.1",
		[]string{"192.168.101.1"},
		"aa:bb:cc:dd:ee:ff",
		"",
		true,
		false,
		false,
		legacyReason,
	)
	if resBound.Verified {
		t.Fatalf("expected Verified=false for bound GatewayID when router-identity returns 404")
	}
	if !strings.HasPrefix(resBound.MismatchReason, "router_identity_unsupported") {
		t.Fatalf("expected router_identity_unsupported, got %q", resBound.MismatchReason)
	}

	// Unbound GatewayID + legacy 404 -> smooth Factor 1+2 pass
	unboundHome := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "",
	}
	resUnbound := VerifyThreeFactorLANFingerprintWithChallenge(
		unboundHome,
		"192.168.101.1",
		[]string{"192.168.101.1"},
		"aa:bb:cc:dd:ee:ff",
		"",
		true,
		false,
		false,
		legacyReason,
	)
	if !resUnbound.Verified {
		t.Fatalf("expected unbound legacy router to pass Factor 1+2, got mismatch=%q", resUnbound.MismatchReason)
	}
}

func TestVerifyThreeFactorLANFingerprintStillRejectsTrueMissingID(t *testing.T) {
	home := &RoamingHomeProfile{
		HomeLANIP:  "192.168.101.1",
		GatewayMAC: "aa:bb:cc:dd:ee:ff",
		GatewayID:  "gw-home-001",
	}
	res := VerifyThreeFactorLANFingerprintWithChallenge(
		home,
		"192.168.101.1",
		[]string{"192.168.101.1"},
		"aa:bb:cc:dd:ee:ff",
		"",
		true,
		false,
		false,
		"",
	)
	if res.Verified || !strings.HasPrefix(res.MismatchReason, "gateway_id_missing") {
		t.Fatalf("expected gateway_id_missing, got verified=%v reason=%q", res.Verified, res.MismatchReason)
	}
}
