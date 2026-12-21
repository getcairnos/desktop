package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComputeAwayAIPrompt_AllConditions(t *testing.T) {
	baseNow := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	// 1. On Cairn LAN -> must NOT trigger even if overseas AI app is running.
	stLAN := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         true,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "Claude",
	})
	if stLAN.Active {
		t.Fatalf("expected inactive on Cairn LAN, got %+v", stLAN)
	}

	// 2. Away from Cairn LAN, no AI app detected -> must NOT trigger.
	stNoAI := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "",
	})
	if stNoAI.Active {
		t.Fatalf("expected inactive without AI app, got %+v", stNoAI)
	}

	// 3. Away from Cairn LAN + overseas AI app detected + roaming off -> MUST trigger.
	stActive := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "Cursor",
	})
	if !stActive.Active || stActive.AppName != "Cursor" || stActive.RouterIP != "192.168.101.1" || stActive.Message == "" {
		t.Fatalf("expected active prompt for Cursor away from LAN, got %+v", stActive)
	}

	// 4. Roaming already connected -> must NOT trigger.
	stConnected := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   true,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "Claude",
	})
	if stConnected.Active {
		t.Fatalf("expected inactive when roaming tunnel is connected, got %+v", stConnected)
	}

	// 5. Roaming auto already enabled -> must NOT trigger.
	stAuto := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: true,
		DetectedAIAppName:  "Antigravity",
	})
	if stAuto.Active {
		t.Fatalf("expected inactive when roaming auto is already enabled, got %+v", stAuto)
	}

	// 6. Unpaired device -> must NOT trigger.
	stUnpaired := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow,
		HasPairedRouter:    false,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "ChatGPT",
	})
	if stUnpaired.Active {
		t.Fatalf("expected inactive when never paired with a Cairn router, got %+v", stUnpaired)
	}

	// 7. Inside 24h dismiss cooldown -> must NOT trigger; after 24h -> triggers again.
	dismissedUntil := baseNow.Add(AwayAIPromptDismissCooldown)
	stCooldown := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow.Add(23 * time.Hour),
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "Claude",
		DismissedUntil:     dismissedUntil,
	})
	if stCooldown.Active {
		t.Fatalf("expected inactive during 24h dismiss cooldown, got %+v", stCooldown)
	}

	stAfterCooldown := ComputeAwayAIPrompt(AwayAIPromptInput{
		Now:                baseNow.Add(24*time.Hour + time.Minute),
		HasPairedRouter:    true,
		RouterIP:           "192.168.101.1",
		OnCairnLAN:         false,
		RoamingConnected:   false,
		RoamingAutoEnabled: false,
		DetectedAIAppName:  "Claude",
		DismissedUntil:     dismissedUntil,
	})
	if !stAfterCooldown.Active || stAfterCooldown.AppName != "Claude" {
		t.Fatalf("expected active again after 24h cooldown expires, got %+v", stAfterCooldown)
	}
}

func TestPickOverseasAIAppName(t *testing.T) {
	// Discord/Telegram are non-AI; Antigravity/Claude/Cursor/Codex/Gemini should match.
	onlyChat := []MatchedAIProcess{
		{AppID: "discord", DisplayName: "Discord", EcosystemID: "discord"},
		{AppID: "telegram", DisplayName: "Telegram", EcosystemID: "telegram"},
	}
	if got := PickOverseasAIAppName(onlyChat); got != "" {
		t.Fatalf("expected empty for non-AI apps, got %q", got)
	}

	cat := DefaultAIProcessFingerprintCatalog()
	matched := cat.MatchProcesses([]RunningProcessInfo{{PID: 77, ExeName: "Antigravity.exe"}}, nil)
	if got := PickOverseasAIAppName(matched); got != "Antigravity" {
		t.Fatalf("expected Antigravity from catalog match, got %q (matched=%+v)", got, matched)
	}
}

func TestAwayAIPromptDismissEndpointAndPersistence(t *testing.T) {
	origQuery := queryRoamingServiceSCMStatusFn
	defer func() { queryRoamingServiceSCMStatusFn = origQuery }()
	queryRoamingServiceSCMStatusFn = func() RoamingServiceSCMStatus {
		return RoamingServiceSCMStatus{Installed: false, State: "not_installed"}
	}

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	settingsPath := filepath.Join(t.TempDir(), "helper_settings.json")

	app := NewAppController("192.168.101.1", 80)
	app.settingsPath = settingsPath
	app.creds = &PairingCache{RouterIP: "192.168.101.1", RouterPort: 80, McpToken: "tok-test"}
	app.busState = BusStateDisconnected
	app.awayAIDetectedAppOvr = "Claude"
	app.awayAINowFn = func() time.Time { return now }
	defer app.Shutdown()

	snap := app.StatusSnapshot()
	if snap.Version != AppVersion {
		t.Fatalf("expected AppVersion %s, got %q", AppVersion, snap.Version)
	}
	if snap.OnCairnLAN {
		t.Fatalf("expected on_cairn_lan=false when disconnected")
	}
	if !snap.AwayAIPrompt.Active || snap.AwayAIPrompt.AppName != "Claude" {
		t.Fatalf("expected away_ai_prompt active for Claude, got %+v", snap.AwayAIPrompt)
	}

	wp := &WebPanelServer{app: app}

	// 1. Reject GET with 405.
	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:18618/api/roaming/away-prompt/dismiss", nil)
	reqGet.RemoteAddr = "127.0.0.1:50001"
	recGet := httptest.NewRecorder()
	wp.handleRoamingAwayPromptDismiss(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET dismiss, got %d", recGet.Code)
	}

	// 2. Reject cross-origin POST with 403.
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/away-prompt/dismiss", nil)
	reqCross.RemoteAddr = "127.0.0.1:50002"
	reqCross.Header.Set("Origin", "https://evil.example")
	recCross := httptest.NewRecorder()
	wp.handleRoamingAwayPromptDismiss(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin dismiss, got %d", recCross.Code)
	}

	// 3. Accept same-origin loopback POST -> suppresses for 24h and persists to settings.
	reqOK := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:18618/api/roaming/away-prompt/dismiss", nil)
	reqOK.RemoteAddr = "127.0.0.1:50003"
	reqOK.Header.Set("Origin", "http://127.0.0.1:18618")
	recOK := httptest.NewRecorder()
	wp.handleRoamingAwayPromptDismiss(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid dismiss, got %d body=%s", recOK.Code, recOK.Body.String())
	}
	var body struct {
		OK           bool               `json:"ok"`
		AwayAIPrompt AwayAIPromptStatus `json:"away_ai_prompt"`
		Status       StatusSnapshot     `json:"status"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode dismiss response failed: %v", err)
	}
	if !body.OK || body.AwayAIPrompt.Active || body.Status.AwayAIPrompt.Active {
		t.Fatalf("expected dismissed prompt to be inactive, got %+v", body)
	}

	// Verify persistence on disk.
	persisted := ReadHelperSettingsAt(settingsPath)
	if strings.TrimSpace(persisted.AwayAIPromptDismissedUntil) == "" {
		t.Fatalf("expected away_ai_prompt_dismissed_until persisted to %s", settingsPath)
	}

	// Advance clock past 24h -> prompt becomes active again.
	now = now.Add(24*time.Hour + time.Minute)
	snapLater := app.StatusSnapshot()
	if !snapLater.AwayAIPrompt.Active || snapLater.AwayAIPrompt.AppName != "Claude" {
		t.Fatalf("expected away_ai_prompt active again after 24h, got %+v", snapLater.AwayAIPrompt)
	}
}

func TestWebPanelV134NoviceUXAndSingleSourceOfTruth(t *testing.T) {
	html := panelHeadCSS + panelBodyHTML + panelScriptHTML

	idxOverview := strings.Index(panelBodyHTML, `id="paneOverview"`)
	idxRoaming := strings.Index(panelBodyHTML, `id="paneRoaming"`)
	idxAI := strings.Index(panelBodyHTML, `id="paneAI"`)
	idxDevices := strings.Index(panelBodyHTML, `id="paneDevices"`)
	idxSettings := strings.Index(panelBodyHTML, `id="paneSettings"`)
	if !(idxOverview > 0 && idxOverview < idxRoaming && idxRoaming < idxAI && idxAI < idxDevices && idxDevices < idxSettings) {
		t.Fatalf("unexpected 5-tab pane indices: overview=%d roaming=%d ai=%d devices=%d settings=%d", idxOverview, idxRoaming, idxAI, idxDevices, idxSettings)
	}

	overviewPane := panelBodyHTML[idxOverview:idxRoaming]
	roamingPane := panelBodyHTML[idxRoaming:idxAI]
	settingsPane := panelBodyHTML[idxSettings:]

	// Tab 1 (Overview) & Tab 2 (Roaming) MUST NOT contain red uninstall button, compute badge, or technical roaming service row (ADR-027).
	for _, forbiddenInFront := range []string{
		`id="btnUninstallRoamingSvc"`,
		`id="roamingServiceActionRow"`,
		`id="rlComputeBadge"`,
		`btn-ghost-danger`,
		`算力：检测中`,
	} {
		if strings.Contains(overviewPane, forbiddenInFront) || strings.Contains(roamingPane, forbiddenInFront) {
			t.Fatalf("Overview/Roaming tabs must NOT contain %q (ADR-027)", forbiddenInFront)
		}
	}

	// Tab 1 (Overview) MUST contain calm guidance, quick connect CTA, and gentle away-AI card.
	for _, requiredInOverview := range []string{
		`id="awayAIPromptCard"`,
		`id="btnAwayAIEnable"`,
		`id="btnAwayAIDismiss"`,
		`id="btnQuickConnectRouter"`,
		`一键申请接入（无需输码）`,
		`id="routerCalmRow"`,
	} {
		if !strings.Contains(overviewPane, requiredInOverview) {
			t.Fatalf("Tab 1 (#paneOverview) missing required element %q", requiredInOverview)
		}
	}
	// Tab 2 (Roaming) MUST directly present #popoverRoamingCard (no longer buried under collapse toggle).
	if !strings.Contains(roamingPane, `id="popoverRoamingCard"`) {
		t.Fatalf("Tab 2 (#paneRoaming) missing required #popoverRoamingCard")
	}

	// Tab 3 (Settings) MUST be the Single Source of Truth for CairnRoamingSvc maintenance controls.
	for _, requiredInSettings := range []string{
		`id="roamingServiceActionRow"`,
		`roaming-svc-block`,
		`id="roamingSvcStatusBadge"`,
		`id="btnInstallRoamingSvc"`,
		`id="btnUninstallRoamingSvc"`,
		`卸载服务`,
		`在路由器同一局域网内无需开启，仅外出离网使用时需要`,
	} {
		if !strings.Contains(settingsPane, requiredInSettings) {
			t.Fatalf("Tab 3 (#paneSettings) missing required single-source-of-truth element %q", requiredInSettings)
		}
	}
	if strings.Contains(html, `仅笔记本出差或休眠唤醒时需要，固定台式机无需开启`) {
		t.Fatalf("stale roaming service desktop/laptop copy must be replaced in v1.3.7")
	}

	// JS must use human-friendly connected subtitle and wire dismiss API.
	for _, mustJS := range []string{
		`已就绪，正常上网即可（关闭窗口会在右下角安静运行）`,
		`/api/roaming/away-prompt/dismiss`,
		`function updateRoamingCardVisibility()`,
		`function renderAwayAIPrompt(prompt)`,
	} {
		if !strings.Contains(html, mustJS) {
			t.Fatalf("panel JS missing expected v1.3.4 logic %q", mustJS)
		}
	}
}
