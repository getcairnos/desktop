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

func TestADR034CopyDeBrandingInvariant(t *testing.T) {
	// 1. UI HTML and JS must use unified functional copy and never contain deprecated branded copy.
	for _, want := range []string{
		`<span class="section-title">随身 AI 护航</span>`,
		`<span class="section-title">AI 诊断</span>`,
		`<div class="ai-empty-title">联动路由器 AI 助手</div>`,
	} {
		if !strings.Contains(panelBodyHTML, want) {
			t.Fatalf("panelBodyHTML missing ADR-034 unified functional copy %q", want)
		}
	}
	for _, forbidden := range []string{
		"随身成蹊",
		"出差漫游护航",
		"成蹊 AI 诊断",
		"联动路由器成蹊 AI 助手",
		"非家庭成蹊路由器",
		"家庭成蹊路由器",
		"成蹊节点",
	} {
		if strings.Contains(panelBodyHTML, forbidden) {
			t.Fatalf("panelBodyHTML must not contain deprecated branded copy %q (ADR-034)", forbidden)
		}
		if strings.Contains(panelScriptHTML, forbidden) {
			t.Fatalf("panelScriptHTML must not contain deprecated branded copy %q (ADR-034)", forbidden)
		}
	}

	// 2. Identity anchors must remain intact.
	if !strings.Contains(panelHeadCSS, `<title>成蹊 CairnOS · AI 电脑助手</title>`) {
		t.Fatalf("panelHeadCSS missing required identity anchor <title>成蹊 CairnOS · AI 电脑助手</title>")
	}
	for _, anchor := range []string{
		`<div class="router-name" id="routerDisplayName">成蹊 CairnOS</div>`,
		`id="helperVersionPill"`,
	} {
		if !strings.Contains(panelBodyHTML, anchor) {
			t.Fatalf("panelBodyHTML missing required identity anchor %q", anchor)
		}
	}

	// 3. Anti-risk LAN mismatch cards must use unified "随身 AI 护航" / "查看随身 AI 状态" copy.
	mgr := NewAntiRiskGuardManager()
	resp := mgr.EvaluateAlerts(AntiRiskEvalInput{
		RouterBaseURL:     "http://192.168.101.1",
		LANVerified:       false,
		LANMismatchReason: "gateway_mac_mismatch: 网关 MAC 不匹配",
	})
	if len(resp.Alerts) != 1 {
		t.Fatalf("expected 1 alert, got %d", len(resp.Alerts))
	}
	card := resp.Alerts[0]
	if strings.Contains(card.Title, "成蹊") || strings.Contains(card.RiskExplanation, "成蹊") || strings.Contains(card.Guidance, "成蹊") {
		t.Fatalf("external network collision card still contains redundant brand copy: %+v", card)
	}
	var sawEnable, sawView bool
	for _, act := range card.Actions {
		if strings.Contains(act.Label, "成蹊") {
			t.Fatalf("action label still contains 成蹊: %+v", act)
		}
		if act.ID == "enable_roaming_guard" && act.Label == "立即开启随身 AI 护航" {
			sawEnable = true
		}
		if act.ID == "open_roaming" && act.Label == "查看随身 AI 状态" {
			sawView = true
		}
	}
	if !sawEnable || !sawView {
		t.Fatalf("expected unified roaming action labels, got %+v", card.Actions)
	}
}
