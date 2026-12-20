package main

import (
	"strings"
	"testing"
)

func TestAntiRiskLANMismatchBranches(t *testing.T) {
	mgr := NewAntiRiskGuardManager()

	findAction := func(card AntiRiskAlertCard, id string) *AntiRiskCardAction {
		for i := range card.Actions {
			if card.Actions[i].ID == id {
				return &card.Actions[i]
			}
		}
		return nil
	}

	t.Run("legacy_firmware_404", func(t *testing.T) {
		resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
			RouterBaseURL:     "http://192.168.101.1",
			LANVerified:       false,
			LANMismatchReason: "router_identity_unsupported: 当前成蹊路由器固件版本较旧",
		})
		if len(resp.Alerts) != 1 || resp.Alerts[0].ID != "local:lan_mismatch" {
			t.Fatalf("expected 1 local:lan_mismatch card, got %+v", resp.Alerts)
		}
		card := resp.Alerts[0]
		if card.Severity != "warn" {
			t.Fatalf("expected severity=warn for legacy firmware, got %q", card.Severity)
		}
		if findAction(card, "recheck_alerts") == nil {
			t.Fatalf("expected recheck_alerts button")
		}
		up := findAction(card, "upgrade_router_firmware")
		if up == nil || up.Kind != "jump" || !strings.Contains(up.JumpURL, "#settings/system") {
			t.Fatalf("expected upgrade_router_firmware jump action to #settings/system, got %+v", up)
		}
	})

	t.Run("hmac_challenge_unauthorized", func(t *testing.T) {
		resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
			RouterBaseURL:     "http://192.168.101.1",
			LANVerified:       false,
			LANMismatchReason: "hmac_challenge_unauthorized: 路由器拒绝身份挑战令牌",
		})
		card := resp.Alerts[0]
		if rc := findAction(card, "recheck_alerts"); rc == nil || rc.Style != "primary" {
			t.Fatalf("expected primary recheck_alerts button, got %+v", rc)
		}
		rp := findAction(card, "repair_re_pair")
		if rp == nil || rp.JumpURL != "#pairDrawerCard" {
			t.Fatalf("expected repair_re_pair jump to #pairDrawerCard, got %+v", rp)
		}
		if findAction(card, "open_roaming") == nil {
			t.Fatalf("expected open_roaming action")
		}
	})

	t.Run("transient_challenge_error", func(t *testing.T) {
		resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
			RouterBaseURL:     "http://192.168.101.1",
			LANVerified:       false,
			LANMismatchReason: "hmac_challenge_error: timeout",
		})
		card := resp.Alerts[0]
		if card.Severity != "warn" {
			t.Fatalf("expected severity=warn for transient error, got %q", card.Severity)
		}
		if rc := findAction(card, "recheck_alerts"); rc == nil || rc.Style != "primary" {
			t.Fatalf("expected primary recheck_alerts button, got %+v", rc)
		}
		if findAction(card, "open_roaming") == nil {
			t.Fatalf("expected open_roaming button")
		}
	})

	t.Run("gateway_id_mismatch", func(t *testing.T) {
		resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
			RouterBaseURL:     "http://192.168.101.1",
			LANVerified:       false,
			LANMismatchReason: "gateway_id_mismatch: 期望 old，当前 new",
		})
		card := resp.Alerts[0]
		rb := findAction(card, "rebind_home_router")
		if rb == nil || rb.Kind != "rebind_home" || rb.Endpoint != "/api/roaming/rebind-home" {
			t.Fatalf("expected rebind_home_router action, got %+v", rb)
		}
		if findAction(card, "recheck_alerts") == nil {
			t.Fatalf("expected recheck_alerts button")
		}
		if findAction(card, "open_roaming") == nil {
			t.Fatalf("expected open_roaming button")
		}
	})

	t.Run("external_network_collision", func(t *testing.T) {
		resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
			RouterBaseURL:     "http://192.168.101.1",
			LANVerified:       false,
			LANMismatchReason: "gateway_mac_mismatch: 网关 MAC 不匹配",
		})
		card := resp.Alerts[0]
		if card.Severity != "critical" {
			t.Fatalf("expected severity=critical, got %q", card.Severity)
		}
		er := findAction(card, "enable_roaming_guard")
		if er == nil || er.Kind != "enable_roaming" || er.Style != "primary" {
			t.Fatalf("expected primary enable_roaming_guard action, got %+v", er)
		}
		if findAction(card, "recheck_alerts") == nil {
			t.Fatalf("expected recheck_alerts button")
		}
	})
}

func TestWebPanelScriptContainsLANMismatchActionHandlers(t *testing.T) {
	for _, want := range []string{
		"data-ar-rebind-home",
		"data-ar-enable-roaming",
		"/api/roaming/rebind-home",
		"/api/roaming/status?refresh=1",
		"#pairDrawerCard",
	} {
		if !strings.Contains(panelScriptHTML, want) {
			t.Fatalf("expected panelScriptHTML to contain %q", want)
		}
	}
}
