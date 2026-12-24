package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

// initStage3Modules constructs and wires all Stage 3 (v1.8.0) subsystems on AppController.
func (a *AppController) initStage3Modules(settingsPath string) {
	dataDir := ""
	if strings.TrimSpace(settingsPath) != "" {
		dataDir = filepath.Dir(settingsPath)
	}
	joinData := func(name string) string {
		if dataDir == "" {
			return ""
		}
		return filepath.Join(dataDir, name)
	}

	routerClientFn := func() (*RouterClient, string, error) {
		_, _, creds := a.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return nil, "", errors.New("电脑助手尚未配对路由器，请先完成配对")
		}
		return NewRouterClientForCreds(*creds), strings.TrimSpace(creds.McpToken), nil
	}

	a.reactLoop = NewLocalReActLoop(a.desktopPrimitives, a.dlpShield, a.resolveRouterEndpointForAI)

	a.intentRouter = NewIntentRouter(a, joinData("quick_recipes.json"))
	a.intentRouter.SetRouterEndpointFunc(a.resolveRouterEndpointForAI)
	a.intentRouter.SetDesktopPrimitives(a.desktopPrimitives)
	a.intentRouter.SetLocalAIPool(a.aiPool)
	a.intentRouter.SetDLPShield(a.dlpShield)
	a.intentRouter.SetReActLoop(a.reactLoop)
	if a.compute != nil {
		a.intentRouter.SetEnginesFunc(a.compute.EnginesSnapshot)
	}

	assistantKB := NewAssistantKBStore(dataDir, nil)
	a.assistantEngine = NewAssistantEngine(assistantKB, a.resolveRouterEndpointForAI, a.dlpShield)
	if !isRunningUnderGoTest() {
		assistantKB.Start()
	}

	a.sandboxOffloader = NewRemoteSandboxOffloader(a.dlpShield, a.desktopPrimitives, a.resolveRouterEndpointForAI)
	a.sandboxRunner = NewEphemeralSandboxRunner(a.clientID, a.GetComputeShareScope)

	a.extTrustBridge = NewExtTrustBridge(func() (*RouterClient, string, string, int, error) {
		routerIP, routerPort, creds := a.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return nil, "", routerIP, routerPort, errors.New("电脑助手尚未配对路由器，请先完成配对")
		}
		return NewRouterClientForCreds(*creds), strings.TrimSpace(creds.McpToken), creds.RouterIP, creds.RouterPort, nil
	})
	a.extTrustBridge.SetOnPendingNotify(func(ap ExtTrustApproval) {
		label := strings.TrimSpace(ap.SourceLabel)
		if label == "" {
			label = "本机浏览器助手"
		}
		a.onFeedBalloon(AppNameCN+" · 扩展互信待确认", fmt.Sprintf("%s 请求继承路由器配对凭证，请在面板中确认允许或拒绝。", label))
	})
	SetExtTrustBridge(a, a.extTrustBridge)

	a.handoffReceiver = NewHandoffReceiver(a.desktopPrimitives, routerClientFn)
	a.handoffReceiver.SetClientID(a.clientID)
	SetHandoffReceiver(a, a.handoffReceiver)

	a.capabilitySync = NewCapabilitySyncManager(joinData("capability_recipes_cache.json"), routerClientFn)

	a.fixDistiller = NewFixDistiller(joinData("fix_rules.json"))

	a.hotkeyMgr = NewGlobalHotkeyManager(
		HotkeyConfig{
			Enabled: a.hotkeyEnabled,
			Combo:   firstNonEmptyStr(strings.TrimSpace(a.hotkeyCombo), DefaultGlobalHotkey),
		},
		a.dlpShield,
		func(payload HotkeyTriggerPayload) {
			cp := payload
			a.mu.Lock()
			a.lastHotkeyPayload = &cp
			a.mu.Unlock()
		},
	)
	a.hotkeyMgr.SetOpenWindowFunc(a.OpenPanel)
	a.hotkeyMgr.SetEnvSummaryFunc(func() string {
		if a.autopilot == nil {
			return ""
		}
		st := a.autopilot.Status()
		return strings.TrimSpace(st.SceneSummary)
	})

	a.toolOnboarding = NewToolOnboardingManager(joinData("tool_onboarding.json"), a.snapshotStore)
	a.toolOnboarding.SetMcpProvider(func() (string, string, string) {
		ip, port, creds := a.getRouterConnSnapshot()
		if creds == nil || strings.TrimSpace(creds.McpToken) == "" {
			return "", "", DefaultServerName
		}
		mcpURL := strings.TrimSpace(creds.McpURL)
		if mcpURL == "" {
			mcpURL = McpEndpointURL(ip, port, DefaultMcpPath)
		}
		return mcpURL, strings.TrimSpace(creds.McpToken), DefaultServerName
	})

	a.valueStats = NewValueStatsTracker(joinData("value_stats.json"))
	a.profileRoam = NewProfileRoamManager(a.fixDistiller)
}

// startStage3Services starts background Stage 3 services during AppController startup.
func (a *AppController) startStage3Services() {
	if a.hotkeyMgr != nil {
		_ = a.hotkeyMgr.Start()
	}
	if a.handoffReceiver != nil {
		a.handoffReceiver.Start(a.bgCtx)
	}
	if a.toolOnboarding != nil {
		a.runAsync(func(ctx context.Context) {
			if ctx.Err() != nil {
				return
			}
			_ = a.toolOnboarding.Scan()
		})
	}
	if a.valueStats != nil {
		a.runAsync(func(ctx context.Context) {
			ticker := time.NewTicker(1 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if a.isGuardingActiveForStats() {
						a.valueStats.AddGuardMinutes(1)
					}
				}
			}
		})
	}
}

// stopStage3Services cleanly stops background Stage 3 services during shutdown.
func (a *AppController) stopStage3Services() {
	if a.hotkeyMgr != nil {
		a.hotkeyMgr.Stop()
	}
	if a.handoffReceiver != nil {
		a.handoffReceiver.Stop()
	}
}

func (a *AppController) isGuardingActiveForStats() bool {
	a.mu.RLock()
	connected := a.busState == BusStateConnected
	a.mu.RUnlock()
	if connected {
		return true
	}
	return a.isOwnRoamingActive()
}

// runAutopilotDiagnosisWithStage3 coordinates FixDistiller 0-token fast-path matching,
// rule distillation after verified fixes, and ValueStatsTracker auto-heal counters.
func (a *AppController) runAutopilotDiagnosisWithStage3(ctx context.Context, trigger string, autoFix bool) AutopilotDiagResult {
	if a.autopilot == nil {
		return AutopilotDiagResult{OK: false, Diagnosis: "环境诊断引擎未就绪"}
	}
	snap := a.autopilot.CollectSnapshot()

	if autoFix && snap.IssueCount > 0 && a.fixDistiller != nil {
		if rule, ok := a.fixDistiller.MatchRule(snap); ok && len(rule.Actions) > 0 {
			res := a.autopilot.ExecuteSafeActions(ctx, rule.Actions)
			res.Trigger = trigger
			res.AISource = "distilled_rule"
			res.LadderLevel = LadderL0OfflineDeterministic
			res.LadderTrail = append([]string{"distilled_rule:" + rule.ID}, res.LadderTrail...)
			if res.FixedCount > 0 {
				if strings.TrimSpace(res.ReceiptMessage) == "" {
					res.ReceiptMessage = fmt.Sprintf("命中 0 Token 蒸馏规则（%s），已完成 %d 项安全修复", rule.SymptomSummary, res.FixedCount)
				}
				if a.valueStats != nil {
					a.valueStats.RecordAutoHeal(true)
				}
			}
			return res
		}
	}

	res := a.autopilot.RunDiagnosis(ctx, trigger, autoFix)
	if res.FixedCount > 0 {
		if a.fixDistiller != nil {
			_, _ = a.fixDistiller.DistillFromResult(snap, res)
		}
		if a.valueStats != nil {
			a.valueStats.RecordAutoHeal(false)
		}
	}
	return res
}

// runAutopilotFixWithStage3 executes safe actions and records distilled rules + value stats.
func (a *AppController) runAutopilotFixWithStage3(ctx context.Context, actions []string) AutopilotDiagResult {
	if a.autopilot == nil {
		return AutopilotDiagResult{OK: false, Diagnosis: "环境诊断引擎未就绪"}
	}
	snap := a.autopilot.CollectSnapshot()
	res := a.autopilot.ExecuteSafeActions(ctx, actions)
	if res.FixedCount > 0 {
		if a.fixDistiller != nil {
			_, _ = a.fixDistiller.DistillFromResult(snap, res)
		}
		if a.valueStats != nil {
			a.valueStats.RecordAutoHeal(false)
		}
	}
	return res
}

// GetHotkeyStatus returns the current global hotkey status and last sanitized trigger payload.
func (a *AppController) GetHotkeyStatus() (HotkeyStatus, *HotkeyTriggerPayload) {
	var st HotkeyStatus
	if a.hotkeyMgr != nil {
		st = a.hotkeyMgr.Status()
	} else {
		a.mu.RLock()
		st = HotkeyStatus{
			Enabled: a.hotkeyEnabled,
			Combo:   firstNonEmptyStr(strings.TrimSpace(a.hotkeyCombo), DefaultGlobalHotkey),
		}
		a.mu.RUnlock()
	}
	a.mu.RLock()
	var payloadCopy *HotkeyTriggerPayload
	if a.lastHotkeyPayload != nil {
		cp := *a.lastHotkeyPayload
		payloadCopy = &cp
	}
	a.mu.RUnlock()
	return st, payloadCopy
}

// UpdateHotkeyConfig validates, applies, and persists the global hotkey settings.
func (a *AppController) UpdateHotkeyConfig(enabled *bool, combo string) (HotkeyStatus, error) {
	a.mu.RLock()
	nextEnabled := a.hotkeyEnabled
	nextCombo := firstNonEmptyStr(strings.TrimSpace(a.hotkeyCombo), DefaultGlobalHotkey)
	a.mu.RUnlock()

	if enabled != nil {
		nextEnabled = *enabled
	}
	if strings.TrimSpace(combo) != "" {
		_, _, norm, err := ParseHotkeyCombo(combo)
		if err != nil {
			return HotkeyStatus{}, err
		}
		nextCombo = norm
	} else if nextEnabled {
		_, _, norm, err := ParseHotkeyCombo(nextCombo)
		if err != nil {
			nextCombo = DefaultGlobalHotkey
		} else {
			nextCombo = norm
		}
	}

	var st HotkeyStatus
	if a.hotkeyMgr != nil {
		st = a.hotkeyMgr.UpdateConfig(HotkeyConfig{
			Enabled: nextEnabled,
			Combo:   nextCombo,
		})
	} else {
		st = HotkeyStatus{
			Enabled: nextEnabled,
			Combo:   nextCombo,
		}
	}

	a.mu.Lock()
	a.hotkeyEnabled = nextEnabled
	a.hotkeyCombo = nextCombo
	sPath := a.settingsPath
	settings := a.currentSettingsLocked()
	a.mu.Unlock()

	if strings.TrimSpace(sPath) != "" {
		if err := SaveHelperSettingsAt(sPath, settings); err != nil {
			return st, err
		}
	}
	return st, nil
}

// GetWeeklyValueStats returns live-synced weekly value statistics.
func (a *AppController) GetWeeklyValueStats() (WeeklyValueStats, *WeeklyValueStats) {
	if a.valueStats == nil {
		return WeeklyValueStats{WeekKey: ISOWeekKey(time.Now())}, nil
	}
	if a.dlpShield != nil {
		a.valueStats.SyncDLPInterceptions(a.dlpShield.InterceptedCount())
	}
	snap := a.valueStats.Snapshot()
	if a.computeGateway != nil {
		if gwTotal := a.computeGateway.Status(context.Background()).TotalRequests; gwTotal > snap.SharedCLISavedCalls {
			snap.SharedCLISavedCalls = gwTotal
		}
	}
	return snap, a.valueStats.PreviousWeekSnapshot()
}

func (a *AppController) collectRoamRecipeRefs() []RoamRecipeRef {
	if a.intentRouter == nil {
		return nil
	}
	qrs := a.intentRouter.ListQuickRecipes()
	if len(qrs) == 0 {
		return nil
	}
	refs := make([]RoamRecipeRef, 0, len(qrs))
	for _, r := range qrs {
		refs = append(refs, RoamRecipeRef{
			ID:          r.ID,
			Name:        r.Name,
			Description: summarizeSingleLine(r.Query, 80),
			Schema:      IntentPlanSchemaV1,
		})
	}
	return refs
}

func (a *AppController) applyRoamedSettings(updated HelperSettings, hotkey HotkeyConfig) error {
	a.mu.Lock()
	a.targetRegion = updated.TargetRegion
	a.preflightEnabled = updated.PreflightGuardEnabled
	a.procTelEnabled = updated.ProcessTelemetryEnabled
	a.autoPurityPatrol = updated.AutoPurityPatrolEnabled
	a.roamingAutoTunnel = updated.RoamingAutoTunnelEnabled
	a.roamingTunMode = updated.RoamingTunMode
	a.roamingSplitMode = NormalizeRoamingSplitMode(updated.RoamingSplitMode)
	a.roamingFailClosed = updated.RoamingFailClosedEnabled
	a.computeShareScope = NormalizeComputeShareScope(updated.ComputeShareScope, a.computeAuth)
	a.preferredEngine = NormalizePreferredComputeEngine(updated.PreferredComputeEngine)
	a.computeGwDisableTools = updated.ComputeGatewayDisableTools
	a.computeGwSessionCache = updated.ComputeGatewaySessionCache
	a.computeGwKeepAwake = updated.ComputeGatewayKeepAwake
	a.hotkeyEnabled = hotkey.Enabled
	a.hotkeyCombo = firstNonEmptyStr(strings.TrimSpace(hotkey.Combo), DefaultGlobalHotkey)
	sPath := a.settingsPath
	a.mu.Unlock()

	if a.dlpShield != nil {
		a.dlpShield.SetConfig(LocalDLPConfig{
			Enabled:           boolOrDefault(updated.LocalDLPEnabled, true),
			AlwaysMaskSecrets: boolOrDefault(updated.LocalDLPAlwaysMaskSecrets, true),
			MaskPII:           boolOrDefault(updated.LocalDLPMaskPII, true),
			MaskUserPaths:     boolOrDefault(updated.LocalDLPMaskUserPaths, true),
		})
	}
	if a.aiPool != nil {
		a.aiPool.SetQuotaConfig(LocalAIQuotaConfig{
			HostFirstEnabled:      boolOrDefault(updated.AIPoolHostFirstEnabled, true),
			DailyShareSoftLimit:   updated.AIPoolDailyShareSoftLimit,
			FastTierProtectStrong: boolOrDefault(updated.AIPoolFastTierProtectStrong, true),
		})
	}
	if a.hotkeyMgr != nil {
		_ = a.hotkeyMgr.UpdateConfig(HotkeyConfig{
			Enabled: hotkey.Enabled,
			Combo:   firstNonEmptyStr(strings.TrimSpace(hotkey.Combo), DefaultGlobalHotkey),
		})
	}

	a.mu.RLock()
	settings := a.currentSettingsLocked()
	a.mu.RUnlock()
	if strings.TrimSpace(sPath) != "" {
		return SaveHelperSettingsAt(sPath, settings)
	}
	return nil
}

// ========================= Stage 3 HTTP Handlers =========================

func (wp *WebPanelServer) handleIntentPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.intentRouter == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "意图分拣器未初始化"})
		return
	}
	var req IntentPlanRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()

	res := wp.app.intentRouter.PlanAndExecute(ctx, req)
	code := http.StatusOK
	if !res.OK && res.Status != "pending_approval" {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleIntentQuickRecipes(w http.ResponseWriter, r *http.Request) {
	if wp.app == nil || wp.app.intentRouter == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "意图分拣器未初始化"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		list := wp.app.intentRouter.ListQuickRecipes()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"recipes": list,
			"count":   len(list),
		})
	case http.MethodPost:
		var req struct {
			Name       string `json:"name"`
			Query      string `json:"query"`
			Route      string `json:"route"`
			RecipeJSON string `json:"recipe_json"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
			return
		}
		entry, err := wp.app.intentRouter.SaveQuickRecipe(req.Name, req.Query, req.Route, req.RecipeJSON)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"recipe":  entry,
			"recipes": wp.app.intentRouter.ListQuickRecipes(),
		})
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" && r.Body != nil {
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
			id = strings.TrimSpace(req.ID)
		}
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少配方 id"})
			return
		}
		deleted := wp.app.intentRouter.DeleteQuickRecipe(id)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      deleted,
			"deleted": deleted,
			"recipes": wp.app.intentRouter.ListQuickRecipes(),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (wp *WebPanelServer) handleIntentQuickRecipeRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.intentRouter == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "意图分拣器未初始化"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供有效的快捷配方 id"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 65*time.Second)
	defer cancel()
	res := wp.app.intentRouter.RunQuickRecipe(ctx, req.ID)
	code := http.StatusOK
	if !res.OK && res.Status != "pending_approval" {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleSandboxOffload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.sandboxOffloader == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "远端沙盒代工客户端未初始化"})
		return
	}
	var req OffloadTaskRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxSandboxTotalBytes+512*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), MaxSandboxExecTimeout+15*time.Second)
	defer cancel()
	res := wp.app.sandboxOffloader.OffloadToRemoteSandbox(ctx, req)
	code := http.StatusOK
	if !res.OK && res.Status != "pending_approval" {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleSandboxRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.sandboxRunner == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "临时沙盒执行器未初始化"})
		return
	}
	var req SandboxExecRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, MaxSandboxTotalBytes+512*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), MaxSandboxExecTimeout+5*time.Second)
	defer cancel()
	res := wp.app.sandboxRunner.RunEphemeral(ctx, req)
	code := http.StatusOK
	if !res.OK {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, res)
}

func (wp *WebPanelServer) handleCapabilitiesRecipes(w http.ResponseWriter, r *http.Request) {
	if wp.app == nil || wp.app.capabilitySync == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "团队能力库同步器未初始化"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	switch r.Method {
	case http.MethodGet:
		visibility := strings.TrimSpace(r.URL.Query().Get("visibility"))
		list, err := wp.app.capabilitySync.ListRecipes(ctx, visibility)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"offline": true,
				"recipes": list,
				"count":   len(list),
				"warning": err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"offline": false,
			"recipes": list,
			"count":   len(list),
		})
	case http.MethodPost:
		var recipe CapabilityRecipe
		if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&recipe); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "能力配方解析失败：" + err.Error()})
			return
		}
		var workspaces []string
		if wp.app.safetyGuard != nil {
			workspaces = wp.app.safetyGuard.Workspaces()
		}
		saved, err := wp.app.capabilitySync.UploadRecipe(ctx, recipe, workspaces)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"recipe": saved,
		})
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" && r.Body != nil {
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
			id = strings.TrimSpace(req.ID)
		}
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少配方 id"})
			return
		}
		if err := wp.app.capabilitySync.DeleteRecipe(ctx, id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted_id": id})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (wp *WebPanelServer) handleCapabilitiesSamples(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.capabilitySync == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"samples": DefaultPureWhiteSampleRecipes(),
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	samples, _ := wp.app.capabilitySync.ListSamples(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"samples": samples,
		"count":   len(samples),
	})
}

func (wp *WebPanelServer) handleCapabilitiesHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.capabilitySync == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "团队能力库同步器未初始化"})
		return
	}
	var req struct {
		RecipeID     string `json:"recipe_id"`
		HealthStatus string `json:"health_status"`
		Status       string `json:"status"`
		Detail       string `json:"detail"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求参数解析失败：" + err.Error()})
		return
	}
	st := firstNonEmptyStr(strings.TrimSpace(req.HealthStatus), strings.TrimSpace(req.Status))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := wp.app.capabilitySync.ReportHealth(ctx, req.RecipeID, st, req.Detail); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (wp *WebPanelServer) handleDistillerRules(w http.ResponseWriter, r *http.Request) {
	if wp.app == nil || wp.app.fixDistiller == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "修复蒸馏器未初始化"})
		return
	}
	switch r.Method {
	case http.MethodGet:
		rules := wp.app.fixDistiller.ListRules()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"rules": rules,
			"count": len(rules),
		})
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" && r.Body != nil {
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
			id = strings.TrimSpace(req.ID)
		}
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少规则 id"})
			return
		}
		deleted := wp.app.fixDistiller.DeleteRule(id)
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      deleted,
			"deleted": deleted,
			"rules":   wp.app.fixDistiller.ListRules(),
		})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
	}
}

func (wp *WebPanelServer) handleHotkeyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "应用控制器未初始化"})
		return
	}
	st, payload := wp.app.GetHotkeyStatus()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"status":       st,
		"last_payload": payload,
	})
}

func (wp *WebPanelServer) handleHotkeyConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "应用控制器未初始化"})
		return
	}
	var req struct {
		Enabled *bool  `json:"enabled"`
		Combo   string `json:"combo"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "热键配置解析失败：" + err.Error()})
		return
	}
	st, err := wp.app.UpdateHotkeyConfig(req.Enabled, req.Combo)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": st,
	})
}

func (wp *WebPanelServer) handleOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.toolOnboarding == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"status": ToolOnboardingStatus{NewTools: []OnboardingToolItem{}, KnownKeys: []string{}},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": wp.app.toolOnboarding.Status(),
	})
}

func (wp *WebPanelServer) handleOnboardingScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.toolOnboarding == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "新工具扫描器未初始化"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"status": wp.app.toolOnboarding.Scan(),
	})
}

func (wp *WebPanelServer) handleOnboardingAlign(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.toolOnboarding == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "新工具扫描器未初始化"})
		return
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil || strings.TrimSpace(req.Key) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请提供有效的工具 key"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	rcpt, err := wp.app.toolOnboarding.AlignTool(ctx, req.Key)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"receipt": rcpt,
		"status":  wp.app.toolOnboarding.Status(),
	})
}

func (wp *WebPanelServer) handleOnboardingDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.toolOnboarding == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "新工具扫描器未初始化"})
		return
	}
	var req struct {
		Key string `json:"key"`
		All bool   `json:"all"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req)
	if req.All {
		n := wp.app.toolOnboarding.DismissAll()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"dismissed": n,
			"status":    wp.app.toolOnboarding.Status(),
		})
		return
	}
	removed := wp.app.toolOnboarding.DismissTool(req.Key)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"removed": removed,
		"status":  wp.app.toolOnboarding.Status(),
	})
}

func (wp *WebPanelServer) handleValueStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "应用控制器未初始化"})
		return
	}
	cur, prev := wp.app.GetWeeklyValueStats()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"stats":         cur,
		"previous_week": prev,
	})
}

func (wp *WebPanelServer) handleProfileRoamExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.profileRoam == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "配置漫游管理器未初始化"})
		return
	}
	wp.app.mu.RLock()
	settings := wp.app.currentSettingsLocked()
	hk := HotkeyConfig{
		Enabled: wp.app.hotkeyEnabled,
		Combo:   firstNonEmptyStr(strings.TrimSpace(wp.app.hotkeyCombo), DefaultGlobalHotkey),
	}
	wp.app.mu.RUnlock()

	recipes := wp.app.collectRoamRecipeRefs()
	bundle, err := wp.app.profileRoam.BuildBundle(settings, hk, recipes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	raw, err := wp.app.profileRoam.ExportJSON(settings, hk, recipes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"bundle": bundle,
		"json":   string(raw),
	})
}

func (wp *WebPanelServer) handleProfileRoamBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.profileRoam == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "配置漫游管理器未初始化"})
		return
	}
	baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请先配对 AI 路由器后再备份漫游配置"})
		return
	}
	wp.app.mu.RLock()
	settings := wp.app.currentSettingsLocked()
	hk := HotkeyConfig{
		Enabled: wp.app.hotkeyEnabled,
		Combo:   firstNonEmptyStr(strings.TrimSpace(wp.app.hotkeyCombo), DefaultGlobalHotkey),
	}
	wp.app.mu.RUnlock()

	bundle, err := wp.app.profileRoam.BuildBundle(settings, hk, wp.app.collectRoamRecipeRefs())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	if err := wp.app.profileRoam.BackupToRouter(ctx, baseURL, creds.McpToken, bundle); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "已将纯白偏好与蒸馏规则同步备份至路由器（零密钥、零本机路径）",
		"bundle":  bundle,
	})
}

func (wp *WebPanelServer) handleProfileRoamRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return
	}
	if wp.app == nil || wp.app.profileRoam == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "配置漫游管理器未初始化"})
		return
	}
	var raw []byte
	if r.Body != nil {
		bodyBytes, _ := io.ReadAll(io.LimitReader(r.Body, maxRoamBundleBytes+16*1024))
		trimmed := strings.TrimSpace(string(bodyBytes))
		if trimmed != "" && trimmed != "{}" {
			var env struct {
				JSON   string          `json:"json"`
				Bundle json.RawMessage `json:"bundle"`
			}
			if err := json.Unmarshal(bodyBytes, &env); err == nil {
				if strings.TrimSpace(env.JSON) != "" {
					raw = []byte(env.JSON)
				} else if len(env.Bundle) > 0 && strings.TrimSpace(string(env.Bundle)) != "null" {
					raw = env.Bundle
				}
			}
			if len(raw) == 0 && strings.Contains(trimmed, RoamProfileSchemaV1) {
				raw = bodyBytes
			}
			if len(raw) == 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "漫游配置 JSON 格式无效或缺少 cairn.profile.roam/v1 协议头"})
				return
			}
		}
	}

	if len(raw) == 0 {
		baseURL, creds, err := wp.app.resolveRouterEndpointForAI()
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请先配对 AI 路由器或提供漫游配置 JSON"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		_, fetchedRaw, err := wp.app.profileRoam.RestoreFromRouter(ctx, baseURL, creds.McpToken)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		raw = fetchedRaw
	}

	wp.app.mu.RLock()
	curSettings := wp.app.currentSettingsLocked()
	wp.app.mu.RUnlock()

	updated, hk, bundle, err := wp.app.profileRoam.ImportJSON(raw, curSettings)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if err := wp.app.applyRoamedSettings(updated, hk); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存恢复的配置失败：" + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": fmt.Sprintf("已恢复纯白偏好与 %d 条蒸馏规则，已自动保留本机配对凭证", len(bundle.DistilledRules)),
		"bundle":  bundle,
		"hotkey":  hk,
	})
}
