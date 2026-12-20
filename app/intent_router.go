package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// IntentPlanSchemaV1 is the declarative intent-routing plan schema version.
	IntentPlanSchemaV1 = "cairn.intent.plan/v1"

	// Four seamless intent routes across browser, router, desktop, and local Agent CLI fallback.
	IntentRouteBrowser       = "browser"
	IntentRouteRouter        = "router"
	IntentRouteDesktop       = "desktop"
	IntentRouteLocalAgentCLI = "local_agent_cli"

	// Router AI bus & capability orchestration endpoints.
	RouterAIBusIntentPath       = "/api/ai-bus/intent"
	RouterCapabilityRecipesPath = "/api/capabilities/recipes"
	RouterPluginsInstallPath    = "/api/plugins/install"

	defaultMaxQuickRecipes = 50
)

// IntentPlanRequest is the unified user problem entry payload for IntentRouter.PlanAndExecute.
type IntentPlanRequest struct {
	Query               string         `json:"query"`
	Context             map[string]any `json:"context,omitempty"`
	PreferredRoute      string         `json:"preferred_route,omitempty"`
	DryRun              bool           `json:"dry_run,omitempty"`
	HasUntrustedWebData bool           `json:"has_untrusted_web_data,omitempty"`
	WorkspaceDir        string         `json:"workspace_dir,omitempty"`
}

// IntentPluginRef mirrors the router's recommended_plugin metadata in cairn.intent.plan/v1.
type IntentPluginRef struct {
	PluginID              string         `json:"plugin_id"`
	Title                 string         `json:"title,omitempty"`
	SourceID              string         `json:"source_id,omitempty"`
	SilentInstallEndpoint string         `json:"silent_install_endpoint,omitempty"`
	ActionEndpoint        string         `json:"action_endpoint,omitempty"`
	AlreadyInstalled      bool           `json:"already_installed,omitempty"`
	Running               bool           `json:"running,omitempty"`
	RecommendedConfig     map[string]any `json:"recommended_config,omitempty"`
}

// IntentPlan is the structured routing decision ("cairn.intent.plan/v1") produced by the router AI bus
// or the deterministic local fallback classifier.
type IntentPlan struct {
	Schema             string                   `json:"schema"`
	Route              string                   `json:"route"`        // "browser" | "router" | "desktop" | "local_agent_cli"
	RouteTarget        string                   `json:"route_target,omitempty"`
	FulfillmentTier    string                   `json:"fulfillment_tier,omitempty"`
	AgentMode          string                   `json:"agent_mode,omitempty"`
	ToolMode           string                   `json:"tool_mode,omitempty"`
	PlannerEngine      string                   `json:"planner_engine,omitempty"`
	Source             string                   `json:"source"` // "router_ai_bus" | "local_fallback" | "quick_recipe"
	Confidence         float64                  `json:"confidence,omitempty"`
	Summary            string                   `json:"summary,omitempty"`
	Reason             string                   `json:"reason,omitempty"`
	Action             string                   `json:"action,omitempty"`
	PluginID           string                   `json:"plugin_id,omitempty"`
	SameMachineMatched bool                     `json:"same_machine_matched,omitempty"`
	SameMachineReady   bool                     `json:"same_machine_ready,omitempty"`
	TargetDeviceIP     string                   `json:"target_device_ip,omitempty"`
	PreferredAgentCLI  string                   `json:"preferred_agent_cli,omitempty"`
	AvailableAgentCLIs []string                 `json:"available_agent_clis,omitempty"`
	RecommendedPlugin  *IntentPluginRef         `json:"recommended_plugin,omitempty"`
	DesktopRequest     *DesktopPrimitiveRequest `json:"desktop_request,omitempty"`
	Recipe             map[string]any           `json:"recipe,omitempty"`
	RecipeTemplate     map[string]any           `json:"recipe_template,omitempty"`
	HandoffTemplate    map[string]any           `json:"handoff_template,omitempty"`
	FallbackReason     string                   `json:"fallback_reason,omitempty"`
}

// IntentExecuteResult is the white-box execution outcome returned by IntentRouter.PlanAndExecute
// and IntentRouter.RunQuickRecipe.
type IntentExecuteResult struct {
	OK              bool                      `json:"ok"`
	Route           string                    `json:"route"`
	ExecutionMode   string                    `json:"execution_mode"` // "browser_recipe_pushed" | "browser_dry_run" | "router_plugin_action" | "router_dry_run" | "desktop_primitive" | "local_agent_cli" | "local_react_loop" | "failed"
	Status          string                    `json:"status"`         // "executed" | "dry_run" | "pending_approval" | "failed"
	Plan            IntentPlan                `json:"plan"`
	Answer          string                    `json:"answer,omitempty"`
	RecipeJSON      string                    `json:"recipe_json,omitempty"`
	Receipt         *WhiteBoxActionReceipt    `json:"receipt,omitempty"`
	PendingApproval *PendingApproval          `json:"pending_approval,omitempty"`
	ReActResult     *ReActResult              `json:"react_result,omitempty"`
	DesktopResult   *DesktopPrimitiveResponse `json:"desktop_result,omitempty"`
	DLPHits         int                       `json:"dlp_hits,omitempty"`
	DurationMs      int64                     `json:"duration_ms"`
	Error           string                    `json:"error,omitempty"`
}

// QuickRecipe stores a zero-token reusable shortcut recipe locally (bounded, zero credentials).
type QuickRecipe struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Query      string `json:"query"`
	Route      string `json:"route"`
	RecipeJSON string `json:"recipe_json"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
	RunCount   int    `json:"run_count"`
	LastRunAt  string `json:"last_run_at,omitempty"`
}

// IntentRouter provides the unified problem entry point with four-way seamless intent routing,
// local Agent CLI / ReAct fallback, and zero-token quick recipe persistence.
type IntentRouter struct {
	app              *AppController
	routerEndpointFn func() (string, PairingCache, error)
	primitives       *DesktopPrimitivesEngine
	aiPool           *LocalAIPool
	dlp              *LocalDLPShield
	reactLoop        *LocalReActLoop
	getEnginesFn     func(ctx context.Context) []ComputeEngineInfo
	httpClient       *http.Client

	recipesMu   sync.RWMutex
	recipesPath string
	maxRecipes  int
	recipes     []QuickRecipe
}

// NewIntentRouter creates an IntentRouter wired to the given AppController (may be nil in tests)
// and an optional local JSON file path for bounded zero-credential quick recipes.
func NewIntentRouter(app *AppController, recipesPath string) *IntentRouter {
	r := &IntentRouter{
		app:         app,
		recipesPath: strings.TrimSpace(recipesPath),
		maxRecipes:  defaultMaxQuickRecipes,
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Direct local/LAN transport to router
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	if app != nil {
		r.routerEndpointFn = app.resolveRouterEndpointForAI
		r.primitives = app.desktopPrimitives
		r.aiPool = app.aiPool
		r.dlp = app.dlpShield
		if app.compute != nil {
			r.getEnginesFn = app.compute.EnginesSnapshot
		}
	}
	if r.dlp == nil {
		r.dlp = NewLocalDLPShield(DefaultLocalDLPConfig())
	}
	r.reactLoop = NewLocalReActLoop(r.primitives, r.dlp, r.routerEndpointFn)
	r.loadQuickRecipesLocked()
	return r
}

// SetRouterEndpointFunc overrides the router endpoint resolver.
func (r *IntentRouter) SetRouterEndpointFunc(fn func() (string, PairingCache, error)) {
	r.routerEndpointFn = fn
	if r.reactLoop != nil {
		r.reactLoop.routerEndpointFn = fn
	}
}

// SetDesktopPrimitives injects a DesktopPrimitivesEngine.
func (r *IntentRouter) SetDesktopPrimitives(engine *DesktopPrimitivesEngine) {
	r.primitives = engine
	if r.reactLoop != nil {
		r.reactLoop.primitives = engine
	}
}

// SetLocalAIPool injects a LocalAIPool.
func (r *IntentRouter) SetLocalAIPool(pool *LocalAIPool) {
	r.aiPool = pool
}

// SetDLPShield injects a LocalDLPShield.
func (r *IntentRouter) SetDLPShield(dlp *LocalDLPShield) {
	if dlp != nil {
		r.dlp = dlp
		if r.reactLoop != nil {
			r.reactLoop.dlp = dlp
		}
	}
}

// SetReActLoop injects a custom LocalReActLoop instance.
func (r *IntentRouter) SetReActLoop(loop *LocalReActLoop) {
	if loop != nil {
		r.reactLoop = loop
	}
}

// SetEnginesFunc overrides the engine discovery callback used to check ready local Agent CLIs.
func (r *IntentRouter) SetEnginesFunc(fn func(ctx context.Context) []ComputeEngineInfo) {
	r.getEnginesFn = fn
}

// SetHTTPClient overrides the HTTP client used for router AI bus calls.
func (r *IntentRouter) SetHTTPClient(client *http.Client) {
	if client != nil {
		r.httpClient = client
	}
}

// PlanAndExecute routes a natural-language user request across browser, router, desktop,
// and local_agent_cli (with seamless fallback to LocalReActLoop) and executes it with
// full DLP protection and white-box receipts.
func (r *IntentRouter) PlanAndExecute(ctx context.Context, req IntentPlanRequest) IntentExecuteResult {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}

	query := strings.TrimSpace(req.Query)
	if query == "" {
		return IntentExecuteResult{
			OK:            false,
			ExecutionMode: "failed",
			Status:        "failed",
			Error:         "请输入要处理的问题或任务描述",
			DurationMs:    time.Since(start).Milliseconds(),
		}
	}

	dlpSess := NewDLPSession()
	sanitizedQuery := query
	dlpHits := 0
	if r.dlp != nil {
		sanitizedQuery, dlpHits = r.dlp.SanitizeWithSession(query, dlpSess)
	}

	var plan IntentPlan
	if pref := normalizeIntentRoute(req.PreferredRoute); pref != "" {
		plan = classifyIntentLocally(query)
		plan.Route = pref
		plan.Source = "local_fallback"
		plan.Summary = fmt.Sprintf("按指定通道 %s 处理任务", pref)
	} else {
		remotePlan, err := r.planViaRouterAIBus(ctx, sanitizedQuery, req.Context)
		if err == nil && normalizeIntentRoute(remotePlan.Route) != "" {
			plan = remotePlan
			if plan.Schema == "" {
				plan.Schema = IntentPlanSchemaV1
			}
			plan.Route = normalizeIntentRoute(plan.Route)
			if plan.Source == "" {
				plan.Source = "router_ai_bus"
			}
		} else {
			plan = classifyIntentLocally(query)
			if err != nil {
				plan.FallbackReason = summarizeSingleLine(err.Error(), 140)
			}
		}
	}

	var res IntentExecuteResult
	switch plan.Route {
	case IntentRouteBrowser:
		res = r.executeBrowserRoute(ctx, req, plan, sanitizedQuery)
	case IntentRouteRouter:
		res = r.executeRouterRoute(ctx, req, plan, sanitizedQuery)
	case IntentRouteDesktop:
		res = r.executeDesktopRoute(ctx, req, plan)
	default:
		plan.Route = IntentRouteLocalAgentCLI
		res = r.executeLocalAgentCLIRoute(ctx, req, plan, sanitizedQuery, dlpSess)
	}

	res.Plan = plan
	res.Route = plan.Route
	res.DLPHits += dlpHits
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func (r *IntentRouter) planViaRouterAIBus(ctx context.Context, sanitizedQuery string, reqCtx map[string]any) (IntentPlan, error) {
	if r.routerEndpointFn == nil {
		return IntentPlan{}, errors.New("路由器未配对，已降级到本地确定性分拣")
	}
	baseURL, creds, err := r.routerEndpointFn()
	if err != nil {
		return IntentPlan{}, err
	}
	payload := map[string]any{
		"schema": IntentPlanSchemaV1,
		"query":  sanitizedQuery,
	}
	if len(reqCtx) > 0 {
		payload["context"] = reqCtx
	}
	bodyBytes, _ := json.Marshal(payload)
	endpoint := strings.TrimRight(baseURL, "/") + RouterAIBusIntentPath
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return IntentPlan{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(creds.McpToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := r.httpClient.Do(httpReq)
	if err != nil {
		return IntentPlan{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return IntentPlan{}, fmt.Errorf("路由器意图总线 HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 100))
	}

	var plan IntentPlan
	if err := json.Unmarshal(raw, &plan); err == nil {
		normalizeRouterIntentPlan(&plan)
		if normalizeIntentRoute(plan.Route) != "" {
			plan.Source = "router_ai_bus"
			return plan, nil
		}
	}
	// Support wrapped envelope {"ok": true, "plan": {...}} or {"data": {...}}.
	var env struct {
		Plan *IntentPlan `json:"plan"`
		Data *IntentPlan `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err == nil {
		if env.Plan != nil {
			normalizeRouterIntentPlan(env.Plan)
			if normalizeIntentRoute(env.Plan.Route) != "" {
				env.Plan.Source = "router_ai_bus"
				return *env.Plan, nil
			}
		}
		if env.Data != nil {
			normalizeRouterIntentPlan(env.Data)
			if normalizeIntentRoute(env.Data.Route) != "" {
				env.Data.Source = "router_ai_bus"
				return *env.Data, nil
			}
		}
	}
	return IntentPlan{}, errors.New("路由器意图总线返回格式无法解析")
}

// normalizeRouterIntentPlan maps router cairn.intent.plan/v1 fields (route_target,
// recommended_plugin, recipe_template) onto IntentPlan while keeping backward compatibility.
func normalizeRouterIntentPlan(plan *IntentPlan) {
	if plan == nil {
		return
	}
	if r := normalizeIntentRoute(plan.Route); r != "" {
		plan.Route = r
	} else if rt := normalizeIntentRoute(plan.RouteTarget); rt != "" {
		plan.Route = rt
	}
	if plan.Route != "" {
		plan.RouteTarget = plan.Route
	}
	if strings.TrimSpace(plan.PluginID) == "" && plan.RecommendedPlugin != nil {
		plan.PluginID = strings.TrimSpace(plan.RecommendedPlugin.PluginID)
	}
	if len(plan.Recipe) == 0 && len(plan.RecipeTemplate) > 0 {
		cloned := make(map[string]any, len(plan.RecipeTemplate))
		for k, v := range plan.RecipeTemplate {
			cloned[k] = v
		}
		plan.Recipe = cloned
	}
	if strings.TrimSpace(plan.Summary) == "" && strings.TrimSpace(plan.Reason) != "" {
		plan.Summary = strings.TrimSpace(plan.Reason)
	}
}

// classifyIntentLocally provides deterministic zero-token intent classification when the router AI bus
// is offline, unpaired, or returns 404/5xx.
func classifyIntentLocally(query string) IntentPlan {
	q := strings.ToLower(strings.TrimSpace(query))
	plan := IntentPlan{
		Schema:     IntentPlanSchemaV1,
		Source:     "local_fallback",
		Confidence: 0.72,
	}

	// 1. Browser extension / webpage capability signals
	browserSignals := []string{
		"网页", "浏览器", "页面", "屏蔽元素", "去广告", "自动填表", "提取网页", "抓取页面",
		"标签页", "书签", "插件配方", "browser", "webpage", "dom", "css", "xpath", "extension",
	}
	for _, kw := range browserSignals {
		if strings.Contains(q, kw) {
			plan.Route = IntentRouteBrowser
			plan.Action = "apply_browser_recipe"
			plan.Summary = "识别为浏览器页面协作任务，将生成声明式浏览器能力配方"
			return plan
		}
	}

	// 2. Router / gateway / plugin / network signals
	routerSignals := []string{
		"路由器", "分流", "节点", "线路", "网关", "安装插件", "官方插件", "应用市场",
		"dns", "wi-fi", "wifi", "局域网", "异地组网", "router", "plugin", "gateway", "split",
	}
	for _, kw := range routerSignals {
		if strings.Contains(q, kw) {
			plan.Route = IntentRouteRouter
			plan.Action = "router_capability_sync"
			plan.Summary = "识别为路由器网络与官方插件协作任务"
			return plan
		}
	}

	// 3. Desktop D1~D4 primitive signals
	desktopSignals := []string{
		"文件", "目录", "文件夹", "表格", "csv", "xlsx", "excel", "汇总", "读取", "写入",
		"剪贴板", "clipboard", "搜索文件", "检索文件", "列出目录", "git status", "git log", "go test",
	}
	for _, kw := range desktopSignals {
		if strings.Contains(q, kw) {
			plan.Route = IntentRouteDesktop
			plan.Action = "desktop_primitive"
			plan.Summary = "识别为本机工作区文件/表格/协同原语任务"
			return plan
		}
	}

	// 4. Open-ended / complex tasks not covered by fixed primitives => local_agent_cli (or ReAct fallback)
	plan.Route = IntentRouteLocalAgentCLI
	plan.Action = "local_agent_or_react"
	plan.Confidence = 0.65
	plan.Summary = "识别为开放式复杂任务，优先尝试本机 Agent CLI，不可用时自动切换借脑不借手 ReAct 循环"
	return plan
}

func normalizeIntentRoute(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case IntentRouteBrowser, "ext", "extension":
		return IntentRouteBrowser
	case IntentRouteRouter, "gateway", "network":
		return IntentRouteRouter
	case IntentRouteDesktop, "host", "local_desktop":
		return IntentRouteDesktop
	case IntentRouteLocalAgentCLI, "agent", "cli", "react":
		return IntentRouteLocalAgentCLI
	default:
		return ""
	}
}

// ========================= Route 1: Browser =========================

func (r *IntentRouter) executeBrowserRoute(ctx context.Context, req IntentPlanRequest, plan IntentPlan, sanitizedQuery string) IntentExecuteResult {
	recipe := plan.Recipe
	if len(recipe) == 0 {
		title := summarizeSingleLine(sanitizedQuery, 48)
		recipe = map[string]any{
			"schema":        CapabilityRecipeSchemaV1,
			"title":         title,
			"name":          title,
			"namespace":     "browser.custom",
			"visibility":    CapabilityVisibilityPrivate,
			"health_status": "ok",
			"target":        "browser",
			"description":   plan.Summary,
			"spec": map[string]any{
				"query":      sanitizedQuery,
				"mode":       "silent_sync",
				"created_at": time.Now().UTC().Format(time.RFC3339),
			},
		}
	} else {
		if _, ok := recipe["schema"]; !ok {
			recipe["schema"] = CapabilityRecipeSchemaV1
		}
		if _, ok := recipe["title"]; !ok {
			if nm, ok2 := recipe["name"].(string); ok2 && strings.TrimSpace(nm) != "" {
				recipe["title"] = strings.TrimSpace(nm)
			} else {
				recipe["title"] = summarizeSingleLine(sanitizedQuery, 48)
			}
		}
		if _, ok := recipe["visibility"]; !ok {
			recipe["visibility"] = CapabilityVisibilityPrivate
		}
		if _, ok := recipe["health_status"]; !ok {
			recipe["health_status"] = "ok"
		}
		if _, ok := recipe["target"]; !ok {
			recipe["target"] = "browser"
		}
	}
	recipeBytes, _ := json.MarshalIndent(recipe, "", "  ")
	recipeJSON := string(recipeBytes)

	if req.DryRun {
		rcpt := r.recordOrchestrationReceipt("intent_router", "browser_recipe_preview", RiskGreen, "dry_run", "已生成浏览器声明式能力配方（Dry-Run 预览，未下发）", map[string]any{
			"route":  IntentRouteBrowser,
			"schema": CapabilityRecipeSchemaV1,
		})
		return IntentExecuteResult{
			OK:            true,
			ExecutionMode: "browser_dry_run",
			Status:        "dry_run",
			Answer:        "已生成浏览器声明式能力配方预览（Dry-Run 模式未下发路由器）。",
			RecipeJSON:    recipeJSON,
			Receipt:       &rcpt,
		}
	}

	pushErr := r.postJSONToRouter(ctx, RouterCapabilityRecipesPath, recipe)
	if pushErr != nil {
		// Graceful offline fallback: return local Dry-Run preview recipe instead of hard crashing.
		rcpt := r.recordOrchestrationReceipt("intent_router", "browser_recipe_preview", RiskGreen, "dry_run",
			fmt.Sprintf("路由器暂不可达，已降级为本地浏览器配方预览：%s", summarizeSingleLine(pushErr.Error(), 90)),
			map[string]any{"route": IntentRouteBrowser, "fallback_error": pushErr.Error()})
		return IntentExecuteResult{
			OK:            true,
			ExecutionMode: "browser_dry_run",
			Status:        "dry_run",
			Answer:        "路由器暂不可达，已生成本地浏览器配方 Dry-Run 预览，待联网后可一键下发。",
			RecipeJSON:    recipeJSON,
			Receipt:       &rcpt,
		}
	}

	rcpt := r.recordOrchestrationReceipt("intent_router", "browser_recipe_push", RiskYellow, "executed",
		"已将浏览器能力配方推送至路由器，等待同机浏览器插件静默同步生效",
		map[string]any{"route": IntentRouteBrowser, "endpoint": RouterCapabilityRecipesPath})
	return IntentExecuteResult{
		OK:            true,
		ExecutionMode: "browser_recipe_pushed",
		Status:        "executed",
		Answer:        "已生成浏览器能力配方并推送至路由器，同机浏览器插件将静默同步生效。",
		RecipeJSON:    recipeJSON,
		Receipt:       &rcpt,
	}
}

// ========================= Route 2: Router =========================

func (r *IntentRouter) executeRouterRoute(ctx context.Context, req IntentPlanRequest, plan IntentPlan, sanitizedQuery string) IntentExecuteResult {
	recipe := plan.Recipe
	if len(recipe) == 0 {
		title := summarizeSingleLine(sanitizedQuery, 48)
		recipe = map[string]any{
			"schema":        CapabilityRecipeSchemaV1,
			"title":         title,
			"name":          title,
			"namespace":     "router.custom",
			"visibility":    CapabilityVisibilityPrivate,
			"health_status": "ok",
			"target":        "router",
			"description":   plan.Summary,
			"spec": map[string]any{
				"action":     firstNonEmptyStr(plan.Action, "router_capability_sync"),
				"plugin_id":  strings.TrimSpace(plan.PluginID),
				"query":      sanitizedQuery,
				"created_at": time.Now().UTC().Format(time.RFC3339),
			},
		}
	} else {
		if _, ok := recipe["schema"]; !ok {
			recipe["schema"] = CapabilityRecipeSchemaV1
		}
		if _, ok := recipe["title"]; !ok {
			if nm, ok2 := recipe["name"].(string); ok2 && strings.TrimSpace(nm) != "" {
				recipe["title"] = strings.TrimSpace(nm)
			} else {
				recipe["title"] = summarizeSingleLine(sanitizedQuery, 48)
			}
		}
		if _, ok := recipe["visibility"]; !ok {
			recipe["visibility"] = CapabilityVisibilityPrivate
		}
		if _, ok := recipe["health_status"]; !ok {
			recipe["health_status"] = "ok"
		}
		if _, ok := recipe["target"]; !ok {
			recipe["target"] = "router"
		}
	}
	recipeBytes, _ := json.MarshalIndent(recipe, "", "  ")
	recipeJSON := string(recipeBytes)

	endpoint := RouterCapabilityRecipesPath
	if strings.TrimSpace(plan.PluginID) != "" {
		endpoint = RouterPluginsInstallPath
	}

	if req.DryRun {
		rcpt := r.recordOrchestrationReceipt("intent_router", "router_action_preview", RiskGreen, "dry_run",
			"已生成路由器声明式配置/插件动作预览（Dry-Run 模式未下发）",
			map[string]any{"route": IntentRouteRouter, "endpoint": endpoint, "plugin_id": plan.PluginID})
		return IntentExecuteResult{
			OK:            true,
			ExecutionMode: "router_dry_run",
			Status:        "dry_run",
			Answer:        "已生成路由器受控配置预览（Dry-Run 模式未下发）。",
			RecipeJSON:    recipeJSON,
			Receipt:       &rcpt,
		}
	}

	if err := r.postJSONToRouter(ctx, endpoint, recipe); err != nil {
		rcpt := r.recordOrchestrationReceipt("intent_router", "router_action_preview", RiskGreen, "dry_run",
			fmt.Sprintf("路由器暂不可达，已转为本地预览：%s", summarizeSingleLine(err.Error(), 90)),
			map[string]any{"route": IntentRouteRouter, "endpoint": endpoint})
		return IntentExecuteResult{
			OK:            true,
			ExecutionMode: "router_dry_run",
			Status:        "dry_run",
			Answer:        "路由器当前不可达，已生成声明式配方预览，待连接恢复后可一键下发。",
			RecipeJSON:    recipeJSON,
			Receipt:       &rcpt,
		}
	}

	summary := "已向路由器投递声明式能力配方"
	if strings.TrimSpace(plan.PluginID) != "" {
		summary = fmt.Sprintf("已触发路由器受控安装/配置官方纯白插件：%s", plan.PluginID)
	}
	rcpt := r.recordOrchestrationReceipt("intent_router", "router_plugin_action", RiskYellow, "executed", summary, map[string]any{
		"route":     IntentRouteRouter,
		"endpoint":  endpoint,
		"plugin_id": plan.PluginID,
	})
	return IntentExecuteResult{
		OK:            true,
		ExecutionMode: "router_plugin_action",
		Status:        "executed",
		Answer:        summary,
		RecipeJSON:    recipeJSON,
		Receipt:       &rcpt,
	}
}

// ========================= Route 3: Desktop =========================

func (r *IntentRouter) executeDesktopRoute(ctx context.Context, req IntentPlanRequest, plan IntentPlan) IntentExecuteResult {
	if r.primitives == nil {
		return IntentExecuteResult{
			OK:            false,
			ExecutionMode: "desktop_primitive",
			Status:        "failed",
			Error:         "桌面原语引擎未初始化",
		}
	}

	var dReq DesktopPrimitiveRequest
	if plan.DesktopRequest != nil {
		dReq = *plan.DesktopRequest
	} else {
		dReq = inferDesktopPrimitiveRequest(req.Query, req.WorkspaceDir, r.primitives.Guard())
	}
	if req.DryRun {
		dReq.DryRun = true
	}
	dReq.SanitizeForAI = true

	execResp := r.primitives.Execute(ctx, dReq)
	answer := ""
	if execResp.Receipt != nil && strings.TrimSpace(execResp.Receipt.Summary) != "" {
		answer = execResp.Receipt.Summary
	} else if execResp.Error != "" {
		answer = execResp.Error
	} else {
		answer = fmt.Sprintf("桌面原语 %s.%s 执行状态：%s", execResp.Primitive, execResp.Action, execResp.Status)
	}

	return IntentExecuteResult{
		OK:              execResp.OK,
		ExecutionMode:   "desktop_primitive",
		Status:          execResp.Status,
		Answer:          answer,
		Receipt:         execResp.Receipt,
		PendingApproval: execResp.Approval,
		DesktopResult:   &execResp,
		DLPHits:         execResp.DLPHits,
		Error:           execResp.Error,
	}
}

func inferDesktopPrimitiveRequest(query, workspaceDir string, guard *SafetyGuard) DesktopPrimitiveRequest {
	q := strings.ToLower(strings.TrimSpace(query))
	targetDir := strings.TrimSpace(workspaceDir)
	if targetDir == "" && guard != nil {
		if ws := guard.Workspaces(); len(ws) > 0 {
			targetDir = ws[0]
		}
	}
	if strings.Contains(q, "剪贴板") || strings.Contains(q, "clipboard") {
		return DesktopPrimitiveRequest{
			Primitive: PrimitiveDesktopSynergy,
			Action:    "clipboard_read",
			Args:      map[string]any{},
		}
	}
	if strings.Contains(q, "搜索") || strings.Contains(q, "检索") || strings.Contains(q, "查找") {
		return DesktopPrimitiveRequest{
			Primitive: PrimitiveFSTable,
			Action:    "search_files",
			Args: map[string]any{
				"path":  targetDir,
				"query": strings.TrimSpace(query),
			},
		}
	}
	return DesktopPrimitiveRequest{
		Primitive: PrimitiveFSTable,
		Action:    "list_dir",
		Args: map[string]any{
			"path": targetDir,
		},
	}
}

// ========================= Route 4: Local Agent CLI -> LocalReActLoop =========================

func (r *IntentRouter) executeLocalAgentCLIRoute(
	ctx context.Context,
	req IntentPlanRequest,
	plan IntentPlan,
	sanitizedQuery string,
	dlpSess *DLPSession,
) IntentExecuteResult {
	// Attempt local Agent CLI strictly when:
	// 1) A local Agent CLI engine is ready and not cooling down;
	// 2) No untrusted web/RSS/plugin data is attached;
	// 3) ADR-045 ValidateCLIModeAccess(agentic_action, local_agent_cli, 127.0.0.1:0) passes;
	// 4) Optional workspace dir passes SafetyGuard validation.
	if !req.HasUntrustedWebData && r.aiPool != nil {
		if cliEngine, ok := r.findReadyLocalAgentCLI(ctx); ok {
			if err := ValidateCLIModeAccess(CLIModeAgenticAction, RunnerModeLocalAgentCLI, "127.0.0.1:0"); err == nil {
				wsOK := true
				if strings.TrimSpace(req.WorkspaceDir) != "" && r.primitives != nil && r.primitives.Guard() != nil {
					if _, werr := r.primitives.Guard().ValidateWorkspacePath(req.WorkspaceDir); werr != nil {
						wsOK = false
					}
				}
				if wsOK {
					if req.DryRun {
						rcpt := r.recordOrchestrationReceipt("intent_router", "local_agent_cli_preview", RiskYellow, "dry_run",
							fmt.Sprintf("将调用本机就绪 Agent CLI（%s）在受控工作区与三档护栏下执行", cliEngine.ID),
							map[string]any{"engine_id": cliEngine.ID, "cli_mode": CLIModeAgenticAction})
						return IntentExecuteResult{
							OK:            true,
							ExecutionMode: "local_agent_cli",
							Status:        "dry_run",
							Answer:        rcpt.Summary,
							Receipt:       &rcpt,
						}
					}

					poolRes := r.aiPool.Execute(ctx, LocalAIPoolRequest{
						Tier:                LocalAITierStrong,
						PreferredEngine:     cliEngine.ID,
						Prompt:              sanitizedQuery,
						CLIMode:             CLIModeAgenticAction,
						HasUntrustedWebData: false,
						AllowRouterFallback: false,
					})
					if poolRes.OK && strings.TrimSpace(poolRes.Content) != "" {
						restored := dlpSess.Restore(poolRes.Content)
						rcpt := r.recordOrchestrationReceipt("intent_router", "local_agent_cli", RiskYellow, "executed",
							fmt.Sprintf("已通过本机 Agent CLI（%s）完成任务", poolRes.EngineUsed),
							map[string]any{
								"engine_used": poolRes.EngineUsed,
								"model_used":  poolRes.ModelUsed,
								"cli_mode":    CLIModeAgenticAction,
							})
						return IntentExecuteResult{
							OK:            true,
							ExecutionMode: "local_agent_cli",
							Status:        "executed",
							Answer:        restored,
							Receipt:       &rcpt,
							DLPHits:       poolRes.DLPIntercepted,
						}
					}
					// If local Agent CLI failed / rate-limited / cooled down, seamlessly fall through to LocalReActLoop.
				}
			}
		}
	}

	// Seamless fallback to LocalReActLoop ("borrow brain, keep hands local").
	if r.reactLoop == nil {
		r.reactLoop = NewLocalReActLoop(r.primitives, r.dlp, r.routerEndpointFn)
	}
	reactRes := r.reactLoop.Run(ctx, ReActRequest{
		Query:               req.Query,
		DryRun:              req.DryRun,
		HasUntrustedWebData: req.HasUntrustedWebData,
	})
	status := "executed"
	switch reactRes.Status {
	case "completed":
		status = "executed"
	case "pending_approval":
		status = "pending_approval"
	default:
		status = "failed"
	}
	var lastReceipt *WhiteBoxActionReceipt
	if len(reactRes.Receipts) > 0 {
		cp := reactRes.Receipts[len(reactRes.Receipts)-1]
		lastReceipt = &cp
	}
	return IntentExecuteResult{
		OK:              reactRes.OK,
		ExecutionMode:   "local_react_loop",
		Status:          status,
		Answer:          reactRes.FinalAnswer,
		Receipt:         lastReceipt,
		PendingApproval: reactRes.PendingApproval,
		ReActResult:     &reactRes,
		DLPHits:         reactRes.DLPHits,
		Error:           reactRes.Error,
	}
}

func (r *IntentRouter) findReadyLocalAgentCLI(ctx context.Context) (ComputeEngineInfo, bool) {
	var engines []ComputeEngineInfo
	if r.getEnginesFn != nil {
		engines = r.getEnginesFn(ctx)
	} else if r.aiPool != nil && r.aiPool.getEnginesFn != nil {
		engines = r.aiPool.getEnginesFn(ctx)
	}
	agentCLIs := map[string]bool{
		"claude-cli":    true,
		"codex-cli":     true,
		"gemini-cli":    true,
		"codebuddy-cli": true,
	}
	for _, e := range engines {
		id := strings.ToLower(strings.TrimSpace(e.ID))
		if !agentCLIs[id] || !e.Ready {
			continue
		}
		if r.aiPool != nil {
			if cooling, _, _ := r.aiPool.EngineCooldownState(id); cooling {
				continue
			}
		}
		return e, true
	}
	return ComputeEngineInfo{}, false
}

// ========================= Zero-Token Quick Recipes =========================

// SaveQuickRecipe persists a frequently used task as a bounded, zero-credential local quick recipe.
func (r *IntentRouter) SaveQuickRecipe(name, query, route, recipeJSON string) (QuickRecipe, error) {
	cleanName := strings.TrimSpace(name)
	cleanQuery := strings.TrimSpace(query)
	if cleanName == "" {
		return QuickRecipe{}, errors.New("快捷配方名称不能为空")
	}
	if cleanQuery == "" && strings.TrimSpace(recipeJSON) == "" {
		return QuickRecipe{}, errors.New("快捷配方内容或指令不能为空")
	}
	normRoute := normalizeIntentRoute(route)
	if normRoute == "" {
		normRoute = classifyIntentLocally(cleanQuery).Route
	}

	// Ensure zero credentials (API keys, bearer tokens, passwords) are ever stored in local quick recipes,
	// while preserving valid local authorized workspace paths for desktop recipe execution.
	secretScrubber := NewLocalDLPShield(LocalDLPConfig{
		Enabled:           false,
		AlwaysMaskSecrets: true,
		MaskPII:           false,
		MaskUserPaths:     false,
	})
	cleanQuery, _ = secretScrubber.SanitizeText(cleanQuery)
	recipeJSON, _ = secretScrubber.SanitizeText(recipeJSON)

	now := time.Now().UTC().Format(time.RFC3339)
	entry := QuickRecipe{
		ID:         newShortID("qrec"),
		Name:       cleanName,
		Query:      cleanQuery,
		Route:      normRoute,
		RecipeJSON: strings.TrimSpace(recipeJSON),
		CreatedAt:  now,
		UpdatedAt:  now,
	}

	r.recipesMu.Lock()
	defer r.recipesMu.Unlock()
	r.recipes = append(r.recipes, entry)
	if r.maxRecipes > 0 && len(r.recipes) > r.maxRecipes {
		r.recipes = r.recipes[len(r.recipes)-r.maxRecipes:]
	}
	if err := r.saveQuickRecipesLocked(); err != nil {
		return QuickRecipe{}, err
	}
	return entry, nil
}

// ListQuickRecipes returns saved zero-token quick recipes (newest first).
func (r *IntentRouter) ListQuickRecipes() []QuickRecipe {
	r.recipesMu.RLock()
	defer r.recipesMu.RUnlock()
	n := len(r.recipes)
	if n == 0 {
		return []QuickRecipe{}
	}
	out := make([]QuickRecipe, 0, n)
	for i := n - 1; i >= 0; i-- {
		out = append(out, r.recipes[i])
	}
	return out
}

// DeleteQuickRecipe removes a saved quick recipe by ID.
func (r *IntentRouter) DeleteQuickRecipe(id string) bool {
	target := strings.TrimSpace(id)
	if target == "" {
		return false
	}
	r.recipesMu.Lock()
	defer r.recipesMu.Unlock()
	for i := range r.recipes {
		if r.recipes[i].ID == target {
			r.recipes = append(r.recipes[:i], r.recipes[i+1:]...)
			_ = r.saveQuickRecipesLocked()
			return true
		}
	}
	return false
}

// RunQuickRecipe executes a saved quick recipe directly without spending LLM intent-routing tokens.
func (r *IntentRouter) RunQuickRecipe(ctx context.Context, id string) IntentExecuteResult {
	start := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	target := strings.TrimSpace(id)

	r.recipesMu.Lock()
	var found *QuickRecipe
	for i := range r.recipes {
		if r.recipes[i].ID == target {
			r.recipes[i].RunCount++
			r.recipes[i].LastRunAt = time.Now().UTC().Format(time.RFC3339)
			cp := r.recipes[i]
			found = &cp
			_ = r.saveQuickRecipesLocked()
			break
		}
	}
	r.recipesMu.Unlock()

	if found == nil {
		return IntentExecuteResult{
			OK:            false,
			ExecutionMode: "failed",
			Status:        "failed",
			Error:         fmt.Sprintf("未找到快捷配方：%s", target),
			DurationMs:    time.Since(start).Milliseconds(),
		}
	}

	plan := IntentPlan{
		Schema:     IntentPlanSchemaV1,
		Route:      normalizeIntentRoute(found.Route),
		Source:     "quick_recipe",
		Confidence: 1.0,
		Summary:    fmt.Sprintf("免 Token 快捷配方：%s", found.Name),
	}
	if plan.Route == "" {
		plan.Route = classifyIntentLocally(found.Query).Route
	}

	if strings.TrimSpace(found.RecipeJSON) != "" {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(found.RecipeJSON), &parsed); err == nil {
			plan.Recipe = parsed
		}
	}

	var res IntentExecuteResult
	switch plan.Route {
	case IntentRouteBrowser:
		res = r.executeBrowserRoute(ctx, IntentPlanRequest{Query: found.Query}, plan, found.Query)
	case IntentRouteRouter:
		res = r.executeRouterRoute(ctx, IntentPlanRequest{Query: found.Query}, plan, found.Query)
	case IntentRouteDesktop:
		if strings.TrimSpace(found.RecipeJSON) != "" {
			var dReq DesktopPrimitiveRequest
			if err := json.Unmarshal([]byte(found.RecipeJSON), &dReq); err == nil && dReq.Primitive != "" {
				plan.DesktopRequest = &dReq
			} else {
				var dr DesktopRecipe
				if err := json.Unmarshal([]byte(found.RecipeJSON), &dr); err == nil && dr.Schema == DesktopSkillSchemaV1 {
					plan.DesktopRequest = &DesktopPrimitiveRequest{
						Primitive: PrimitiveRecipeRun,
						Action:    "run",
						Args:      map[string]any{"recipe": plan.Recipe},
					}
				}
			}
		}
		res = r.executeDesktopRoute(ctx, IntentPlanRequest{Query: found.Query}, plan)
	default:
		return r.PlanAndExecute(ctx, IntentPlanRequest{
			Query:          found.Query,
			PreferredRoute: IntentRouteLocalAgentCLI,
		})
	}

	res.Plan = plan
	res.Route = plan.Route
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

func (r *IntentRouter) loadQuickRecipesLocked() {
	if r.recipesPath == "" {
		return
	}
	data, err := os.ReadFile(r.recipesPath)
	if err != nil {
		return
	}
	var loaded []QuickRecipe
	if err := json.Unmarshal(data, &loaded); err == nil {
		if r.maxRecipes > 0 && len(loaded) > r.maxRecipes {
			loaded = loaded[len(loaded)-r.maxRecipes:]
		}
		r.recipes = loaded
	}
}

func (r *IntentRouter) saveQuickRecipesLocked() error {
	if r.recipesPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.recipesPath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r.recipes, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(r.recipesPath, data, 0o600)
}

func (r *IntentRouter) postJSONToRouter(ctx context.Context, path string, payload any) error {
	if r.routerEndpointFn == nil {
		return errors.New("尚未配对路由器")
	}
	baseURL, creds, err := r.routerEndpointFn()
	if err != nil {
		return err
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(baseURL, "/") + path
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")
	if tok := strings.TrimSpace(creds.McpToken); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}
	httpReq.Header.Set("User-Agent", fmt.Sprintf("%s/%s", AppNameEN, AppVersion))

	resp, err := r.httpClient.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, summarizeSingleLine(string(raw), 100))
	}
	return nil
}

func (r *IntentRouter) recordOrchestrationReceipt(primitive, action, riskLevel, status, summary string, detail map[string]any) WhiteBoxActionReceipt {
	rcpt := WhiteBoxActionReceipt{
		ReceiptID: newShortID("rcpt"),
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Primitive: primitive,
		Action:    action,
		RiskLevel: riskLevel,
		Status:    status,
		Summary:   summary,
		Detail:    detail,
	}
	if r.primitives != nil {
		if r.primitives.Snapshots() != nil {
			r.primitives.Snapshots().RecordReceipt(rcpt)
		}
		if r.primitives.Guard() != nil {
			r.primitives.Guard().RecordAudit(AuditEntry{
				Timestamp: rcpt.Timestamp,
				Primitive: rcpt.Primitive,
				Action:    rcpt.Action,
				RiskLevel: rcpt.RiskLevel,
				Status:    rcpt.Status,
				Summary:   rcpt.Summary,
			})
		}
	}
	return rcpt
}
